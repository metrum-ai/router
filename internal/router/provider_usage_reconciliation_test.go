// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

type fixedProviderUsageSource struct {
	cost float64
	err  error
}

type mappedProviderUsageSource map[string]fixedProviderUsageSource

func (s mappedProviderUsageSource) ProviderCost(_ context.Context, provider string, _, _ time.Time) (float64, error) {
	result := s[provider]
	return result.cost, result.err
}

type deadlineProviderUsageSource struct{ deadline time.Time }

func (s *deadlineProviderUsageSource) ProviderCost(ctx context.Context, _ string, _, _ time.Time) (float64, error) {
	var ok bool
	s.deadline, ok = ctx.Deadline()
	if !ok {
		return 0, errors.New("provider deadline missing")
	}
	return 0, nil
}

type blockingProviderUsageSource struct{}

func (blockingProviderUsageSource) ProviderCost(ctx context.Context, _ string, _, _ time.Time) (float64, error) {
	<-ctx.Done()
	return 0, errors.New("provider-admin-secret timeout response")
}

func TestProviderUsageDailyJobAppliesConfiguredProviderTimeout(t *testing.T) {
	store, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	service := &Service{usage: store, cfg: &Config{Server: ServerConfig{
		AdminReports:                AdminReportsConfig{Security: AdminSecurityReportsConfig{Enabled: true}},
		ProviderUsageReconciliation: ProviderUsageReconciliationConfig{Enabled: true, TimeoutMS: 250, Providers: []ProviderUsageReconciliationEntry{{Provider: "primary"}}},
	}}}
	source := &deadlineProviderUsageSource{}
	if err := service.runProviderUsageReconciliation(context.Background(), source, time.Now()); err != nil {
		t.Fatal(err)
	}
	if remaining := time.Until(source.deadline); remaining <= 0 || remaining > 250*time.Millisecond {
		t.Fatalf("provider deadline remaining = %s, want at most 250ms and in the future", remaining)
	}
}

func TestProviderUsageDailyJobRecordsSafeTimeoutStatus(t *testing.T) {
	store, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	service := &Service{usage: store, cfg: &Config{Server: ServerConfig{
		AdminReports:                AdminReportsConfig{Security: AdminSecurityReportsConfig{Enabled: true}},
		ProviderUsageReconciliation: ProviderUsageReconciliationConfig{Enabled: true, TimeoutMS: 5, Providers: []ProviderUsageReconciliationEntry{{Provider: "primary"}}},
	}}}
	if err := service.runProviderUsageReconciliation(context.Background(), blockingProviderUsageSource{}, time.Now()); err == nil {
		t.Fatal("expected provider timeout")
	}
	var event securityAccessEventRecord
	if err := store.db.Where("event_type = ?", "provider_usage_failure").First(&event).Error; err != nil {
		t.Fatal(err)
	}
	if event.StatusCode != 504 || event.ReasonCode != "provider_usage_timeout" || event.Outcome != "failed" {
		t.Fatalf("unexpected timeout event: %+v", event)
	}
	if serialized := fmt.Sprintf("%+v", event); strings.Contains(serialized, "provider-admin-secret") || strings.Contains(serialized, "timeout response") {
		t.Fatalf("provider timeout event leaked details: %s", serialized)
	}
}

type authFailureProviderUsageSource struct{ calls int }

func (s *authFailureProviderUsageSource) ProviderCost(context.Context, string, time.Time, time.Time) (float64, error) {
	s.calls++
	return 0, errProviderUsageAuthFailed
}

func TestProviderUsageAuthFailureDoesNotRetryAndIsClassified(t *testing.T) {
	store, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	service := &Service{usage: store, cfg: &Config{Server: ServerConfig{AdminReports: AdminReportsConfig{Security: AdminSecurityReportsConfig{Enabled: true}}, ProviderUsageReconciliation: ProviderUsageReconciliationConfig{Enabled: true, Providers: []ProviderUsageReconciliationEntry{{Provider: "primary"}}}}}}
	source := &authFailureProviderUsageSource{}
	if err := service.runProviderUsageReconciliation(context.Background(), source, time.Date(2026, 11, 16, 6, 0, 0, 0, time.UTC)); !errors.Is(err, errProviderUsageAuthFailed) {
		t.Fatalf("run error = %v, want auth failure", err)
	}
	if source.calls != 1 {
		t.Fatalf("authentication failure attempts = %d, want 1", source.calls)
	}
	var event securityAccessEventRecord
	if err := store.db.Where("event_type = ? AND reason_code = ?", "provider_usage_failure", "provider_usage_auth_error").First(&event).Error; err != nil {
		t.Fatalf("auth failure event missing: %v", err)
	}
	if event.StatusCode != http.StatusForbidden || event.Outcome != "failed" {
		t.Fatalf("auth failure event = %+v", event)
	}
}

func TestBedrockUsageAndSTSClientsUseDirectAllowListedEgress(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "test-access-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret-key")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("HTTPS_PROXY", "http://proxy.invalid:8080")
	cfg, err := loadProviderUsageAWSConfig(context.Background(), "us-east-1", outboundTLSPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	cloudWatchClient := cloudwatch.NewFromConfig(cfg)
	stsClient := sts.NewFromConfig(cfg)
	if cloudWatchClient.Options().HTTPClient != cfg.HTTPClient || stsClient.Options().HTTPClient != cfg.HTTPClient {
		t.Fatal("CloudWatch and STS clients did not receive the configured router egress client")
	}
	httpClient, ok := cfg.HTTPClient.(*http.Client)
	if !ok {
		t.Fatalf("AWS HTTP client = %T, want *http.Client", cfg.HTTPClient)
	}
	transport, ok := httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("AWS transport = %T, want egress transport", httpClient.Transport)
	}
	proxy, err := transport.Proxy(httptest.NewRequest(http.MethodGet, "https://monitoring.us-east-1.amazonaws.com", nil))
	if err != nil || proxy != nil {
		t.Fatalf("AWS egress proxy = %v, err=%v; want direct connection", proxy, err)
	}
	hosts, err := providerUsageAWSHosts("us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"monitoring.us-east-1.amazonaws.com", "sts.us-east-1.amazonaws.com"} {
		if err := validateEgressURL(mustParseURL("https://"+host), hosts, false, "provider usage AWS"); err != nil {
			t.Fatalf("AWS endpoint %s rejected: %v", host, err)
		}
	}
	if err := validateEgressURL(mustParseURL("https://169.254.169.254/latest/meta-data"), hosts, false, "provider usage AWS"); err == nil {
		t.Fatal("metadata endpoint passed Bedrock egress policy")
	}
}

func mustParseURL(value string) *url.URL {
	parsed, err := url.Parse(value)
	if err != nil {
		panic(err)
	}
	return parsed
}

func TestProviderUsageDailyJobLogDoesNotExposeCredential(t *testing.T) {
	store, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	service := &Service{usage: store, cfg: &Config{Server: ServerConfig{
		AdminReports:                AdminReportsConfig{Security: AdminSecurityReportsConfig{Enabled: true}},
		ProviderUsageReconciliation: ProviderUsageReconciliationConfig{Enabled: true, Providers: []ProviderUsageReconciliationEntry{{Provider: "primary"}}},
	}}}
	var captured bytes.Buffer
	previousWriter := log.Writer()
	log.SetOutput(&captured)
	defer log.SetOutput(previousWriter)
	service.runProviderUsageReconciliationScheduled(context.Background(), fixedProviderUsageSource{err: errors.New("provider-admin-secret-and-response-body")}, time.Now())
	if strings.Contains(captured.String(), "provider-admin-secret") || strings.Contains(captured.String(), "response-body") {
		t.Fatalf("provider usage log leaked source details: %q", captured.String())
	}
}

func TestProviderUsageClientsFilterKeyAndBoundPagination(t *testing.T) {
	t.Setenv("ROUTER_PROVIDER_USAGE_TEST_TOKEN", "admin-secret-token")
	var openAICalls, anthropicCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer admin-secret-token" {
			openAICalls++
			if got := r.URL.Query().Get("api_key_ids[]"); got != "key-123" {
				t.Errorf("OpenAI API-key filter = %q", got)
			}
			if openAICalls == 1 {
				_, _ = w.Write([]byte(`{"data_refreshed_at":"2026-11-17T00:00:00Z","data":[{"results":[{"amount":{"value":1.25,"currency":"usd"}}]}],"has_more":true,"next_page":"page-2"}`))
				return
			}
			if r.URL.Query().Get("page") != "page-2" {
				t.Errorf("OpenAI cursor = %q", r.URL.Query().Get("page"))
			}
			_, _ = w.Write([]byte(`{"data_refreshed_at":"2026-11-18T00:00:00Z","data":[{"results":[{"amount":{"value":2.5,"currency":"usd"}}]}],"has_more":false}`))
			return
		}
		if r.Header.Get("x-api-key") != "admin-secret-token" {
			t.Errorf("Anthropic credential header missing")
		}
		anthropicCalls++
		if got := r.URL.Query().Get("api_key_ids[]"); got != "key-123" {
			t.Errorf("Anthropic API-key filter = %q", got)
		}
		_, _ = w.Write([]byte(`{"data_refreshed_at":"2026-11-18T00:00:00Z","data":[{"cost":{"amount":"250.5","currency":"USD"}}],"has_more":false}`))
	}))
	defer server.Close()
	client := newProviderUsageClient(ProviderUsageReconciliationConfig{
		MaxPages:  2,
		Providers: []ProviderUsageReconciliationEntry{{Provider: "openai", Kind: "openai", CredentialEnv: "ROUTER_PROVIDER_USAGE_TEST_TOKEN", ProviderKeyID: "key-123"}, {Provider: "anthropic", Kind: "anthropic", CredentialEnv: "ROUTER_PROVIDER_USAGE_TEST_TOKEN", ProviderKeyID: "key-123"}},
	}, nil, server.Client(), outboundTLSPolicy{})
	endpoint, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client.openAIEndpoint, client.anthropicEndpoint = endpoint.String(), endpoint.String()
	from := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	openAIResult, err := client.ProviderCostWithWatermark(context.Background(), "openai", from, from.Add(24*time.Hour))
	if err != nil || openAIResult.CostUSD != 3.75 || openAIResult.DataRefreshedAt.Format(time.RFC3339) != "2026-11-17T00:00:00Z" || openAICalls != 2 {
		t.Fatalf("OpenAI result=%+v calls=%d err=%v", openAIResult, openAICalls, err)
	}
	anthropicResult, err := client.ProviderCostWithWatermark(context.Background(), "anthropic", from, from.Add(24*time.Hour))
	if err != nil || anthropicResult.CostUSD != 2.505 || anthropicResult.DataRefreshedAt.IsZero() || anthropicCalls != 1 {
		t.Fatalf("Anthropic result=%+v calls=%d err=%v", anthropicResult, anthropicCalls, err)
	}
}

func TestProviderUsageClientDoesNotExposeHTTPErrorBody(t *testing.T) {
	t.Setenv("ROUTER_PROVIDER_USAGE_TEST_TOKEN", "admin-secret-token")
	status := http.StatusForbidden
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte("admin-secret-token internal response details"))
	}))
	defer server.Close()
	from := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		status = code
		client := newProviderUsageClient(ProviderUsageReconciliationConfig{Providers: []ProviderUsageReconciliationEntry{{Provider: "openai", Kind: "openai", CredentialEnv: "ROUTER_PROVIDER_USAGE_TEST_TOKEN", ProviderKeyID: "key-123"}}}, nil, server.Client(), outboundTLSPolicy{})
		client.openAIEndpoint = server.URL
		_, err := client.ProviderCost(context.Background(), "openai", from, from.Add(24*time.Hour))
		if !errors.Is(err, errProviderUsageAuthFailed) || providerUsageAuthStatus(err) != code || strings.Contains(err.Error(), "admin-secret-token") || strings.Contains(err.Error(), "internal response details") {
			t.Fatalf("provider API status %d error = %v, want safe auth failure", code, err)
		}
	}
}

func TestProviderUsageClientTimeoutDoesNotExposeCredential(t *testing.T) {
	t.Setenv("ROUTER_PROVIDER_USAGE_TEST_TOKEN", "admin-secret-token")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()
	client := newProviderUsageClient(ProviderUsageReconciliationConfig{Providers: []ProviderUsageReconciliationEntry{{Provider: "openai", Kind: "openai", CredentialEnv: "ROUTER_PROVIDER_USAGE_TEST_TOKEN", ProviderKeyID: "key-123"}}}, nil, &http.Client{Timeout: 5 * time.Millisecond}, outboundTLSPolicy{})
	client.openAIEndpoint = server.URL
	from := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	_, err := client.ProviderCost(context.Background(), "openai", from, from.Add(24*time.Hour))
	if err == nil || strings.Contains(err.Error(), "admin-secret-token") || strings.Contains(err.Error(), "context deadline exceeded") {
		t.Fatalf("provider API timeout error leaked details: %v", err)
	}
}

type fakeBedrockCloudWatch struct {
	calls int
}

func (f *fakeBedrockCloudWatch) GetMetricData(_ context.Context, input *cloudwatch.GetMetricDataInput, _ ...func(*cloudwatch.Options)) (*cloudwatch.GetMetricDataOutput, error) {
	f.calls++
	if input.StartTime == nil || input.EndTime == nil || len(input.MetricDataQueries) != 2 {
		return nil, fmt.Errorf("unexpected metric input")
	}
	results := make([]cwtypes.MetricDataResult, 0, len(input.MetricDataQueries))
	for _, query := range input.MetricDataQueries {
		if query.MetricStat == nil || query.MetricStat.Period == nil || *query.MetricStat.Period != 86400 || query.MetricStat.Metric == nil || len(query.MetricStat.Metric.Dimensions) != 1 || aws.ToString(query.MetricStat.Metric.Dimensions[0].Value) != "anthropic.claude-3" {
			return nil, fmt.Errorf("unexpected Bedrock metric query")
		}
		value := 1_000_000.0
		if aws.ToString(query.MetricStat.Metric.MetricName) == "OutputTokenCount" {
			value = 500_000
		}
		results = append(results, cwtypes.MetricDataResult{Id: query.Id, StatusCode: cwtypes.StatusCodeComplete, Values: []float64{value}})
	}
	return &cloudwatch.GetMetricDataOutput{MetricDataResults: results}, nil
}

func TestProviderUsageBedrockCloudWatchEstimatesAccountSpend(t *testing.T) {
	from := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	fake := &fakeBedrockCloudWatch{}
	provider := ProviderConfig{Models: map[string]ProviderModel{"claude": {Model: "anthropic.claude-3", InputPricePerMillionUSD: 2, OutputPricePerMillionUSD: 4}}}
	client := newProviderUsageClient(ProviderUsageReconciliationConfig{MaxPages: 2, Providers: []ProviderUsageReconciliationEntry{{Provider: "primary", Kind: "bedrock", AWSRegion: "us-east-1", AWSRoleARN: "arn:aws:iam::123456789012:role/reconciliation"}}}, map[string]ProviderConfig{"primary": provider}, nil, outboundTLSPolicy{})
	client.cloudWatchFactory = func(_ context.Context, entry ProviderUsageReconciliationEntry) (cloudWatchGetMetricDataAPI, error) {
		if entry.AWSRegion != "us-east-1" || entry.AWSRoleARN == "" {
			return nil, fmt.Errorf("Bedrock AWS identity missing")
		}
		return fake, nil
	}
	got, err := client.ProviderCost(context.Background(), "primary", from, to)
	if err != nil || got != 4 || fake.calls != 1 {
		t.Fatalf("Bedrock estimated cost=%v calls=%d err=%v", got, fake.calls, err)
	}
}

type blockingBedrockCloudWatch struct{}

func (blockingBedrockCloudWatch) GetMetricData(ctx context.Context, _ *cloudwatch.GetMetricDataInput, _ ...func(*cloudwatch.Options)) (*cloudwatch.GetMetricDataOutput, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestProviderUsageBedrockCloudWatchTimeoutIsSafe(t *testing.T) {
	client := newProviderUsageClient(ProviderUsageReconciliationConfig{
		MaxPages:  1,
		Providers: []ProviderUsageReconciliationEntry{{Provider: "primary", Kind: "bedrock", AWSRegion: "us-east-1"}},
	}, map[string]ProviderConfig{"primary": {Models: map[string]ProviderModel{"claude": {Model: "anthropic.claude-3", InputPricePerMillionUSD: 2, OutputPricePerMillionUSD: 4}}}}, nil, outboundTLSPolicy{})
	client.cloudWatchFactory = func(context.Context, ProviderUsageReconciliationEntry) (cloudWatchGetMetricDataAPI, error) {
		return blockingBedrockCloudWatch{}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	from := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	_, err := client.ProviderCost(ctx, "primary", from, from.Add(24*time.Hour))
	if err == nil || strings.Contains(err.Error(), "deadline") || strings.Contains(err.Error(), "context canceled") {
		t.Fatalf("Bedrock timeout error leaked details: %v", err)
	}
}

func (s fixedProviderUsageSource) ProviderCost(context.Context, string, time.Time, time.Time) (float64, error) {
	return s.cost, s.err
}

func TestProviderUsageDailyJobReportsGapAndContinuesAfterProviderFailure(t *testing.T) {
	store, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	dayStart := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	store.Emit(logRecord{RequestID: "daily-reconcile-router-row", TS: formatUsageTime(dayStart.Add(time.Hour)), TargetProvider: "provider-b", TotalCostUSD: 1, Status: 200})
	svc := &Service{
		usage: store,
		cfg: &Config{Server: ServerConfig{
			AdminReports:                AdminReportsConfig{Security: AdminSecurityReportsConfig{Enabled: true}},
			ProviderUsageReconciliation: ProviderUsageReconciliationConfig{Enabled: true, ThresholdUSD: 1, Providers: []ProviderUsageReconciliationEntry{{Provider: "provider-a"}, {Provider: "provider-b"}}},
		}},
	}
	source := mappedProviderUsageSource{
		"provider-a": {err: errors.New("credential secret and response body")},
		"provider-b": {cost: 10},
	}
	if err := svc.runProviderUsageReconciliation(context.Background(), source, now); err == nil {
		t.Fatal("expected first provider failure to be returned")
	}
	var events []securityAccessEventRecord
	if err := store.db.Where("event_type = ?", "provider_usage_gap").Find(&events).Error; err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Object != "provider-b" || events[0].StatusCode != 0 {
		t.Fatalf("events after provider failure = %+v", events)
	}
	var failure securityAccessEventRecord
	if err := store.db.Where("event_type = ? AND object = ?", "provider_usage_failure", "provider-a").First(&failure).Error; err != nil {
		t.Fatalf("provider failure status event missing: %v", err)
	}
	if failure.StatusCode != 502 || failure.ReasonCode != "provider_usage_source_failed" || failure.Outcome != "failed" {
		t.Fatalf("unexpected provider failure status event: %+v", failure)
	}
	serialized := fmt.Sprintf("%+v", events[0])
	if strings.Contains(serialized, "credential secret") || strings.Contains(serialized, "response body") {
		t.Fatalf("event contains source details or amounts: %s", serialized)
	}
}

func TestProviderUsageReconciliationReportsSyntheticGap(t *testing.T) {
	store, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	from := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	store.Emit(logRecord{RequestID: "reconcile-router-row", TS: formatUsageTime(from.Add(time.Hour)), TargetProvider: "openai-key-a", TotalCostUSD: 1.25, Status: 200})
	var signals []providerUsageGap
	reconciler := providerUsageReconciler{
		usage: store, source: fixedProviderUsageSource{cost: 10}, threshold: 2,
		onGap: func(gap providerUsageGap) error { signals = append(signals, gap); return nil },
	}
	reported, err := reconciler.reconcile(context.Background(), "openai-key-a", from, to)
	if err != nil || !reported {
		t.Fatalf("reconcile reported=%t err=%v", reported, err)
	}
	if len(signals) != 1 || signals[0].Provider != "openai-key-a" || signals[0].RouterUSD != 1.25 || signals[0].ProviderUSD != 10 || signals[0].GapUSD != 8.75 {
		t.Fatalf("unexpected synthetic gap signal: %+v", signals)
	}
}

func TestProviderUsageReconciliationNoSignalBelowThreshold(t *testing.T) {
	store, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var called bool
	reconciler := providerUsageReconciler{
		usage: store, source: fixedProviderUsageSource{cost: 1}, threshold: 1,
		onGap: func(providerUsageGap) error { called = true; return nil },
	}
	from := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	reported, err := reconciler.reconcile(context.Background(), "provider", from, from.Add(24*time.Hour))
	if err != nil || reported || called {
		t.Fatalf("reconcile reported=%t callback=%t err=%v", reported, called, err)
	}
}

func TestProviderUsageReconciliationFailureDoesNotLeakSourceError(t *testing.T) {
	store, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	reconciler := providerUsageReconciler{usage: store, source: fixedProviderUsageSource{err: errors.New("secret-admin-key response body")}}
	from := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	_, err = reconciler.reconcile(context.Background(), "provider", from, from.Add(24*time.Hour))
	if err == nil || strings.Contains(err.Error(), "secret-admin-key") || strings.Contains(err.Error(), "response body") {
		t.Fatalf("unsafe provider error: %v", err)
	}
}

func TestProviderUsageCredentialIsNotPersisted(t *testing.T) {
	const secret = "provider-admin-secret-test-value"
	t.Setenv("ROUTER_PROVIDER_USAGE_ADMIN_TEST", secret)
	store, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			t.Errorf("provider usage credential missing")
		}
		_, _ = w.Write([]byte(`{"data":[{"results":[{"amount":{"value":10,"currency":"usd"}}]}]}`))
	}))
	defer server.Close()
	entry := ProviderUsageReconciliationEntry{Provider: "openai-primary", Kind: "openai", CredentialEnv: "ROUTER_PROVIDER_USAGE_ADMIN_TEST", ProviderKeyID: "key-123"}
	reconciliation := ProviderUsageReconciliationConfig{Enabled: true, ThresholdUSD: 1, Providers: []ProviderUsageReconciliationEntry{entry}}
	client := newProviderUsageClient(reconciliation, nil, server.Client(), outboundTLSPolicy{})
	client.openAIEndpoint = server.URL
	store.Emit(logRecord{RequestID: "credential-redaction-router-row", TS: "2026-11-15T12:00:00Z", TargetProvider: entry.Provider, TotalCostUSD: 1, Status: 200})
	svc := &Service{usage: store, cfg: &Config{Provider: map[string]ProviderConfig{}, Server: ServerConfig{ProviderUsageReconciliation: reconciliation}}}
	if err := svc.runProviderUsageReconciliation(context.Background(), client, time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("reconciliation failed: %v", err)
	}
	var events []securityAccessEventRecord
	if err := store.db.Find(&events).Error; err != nil {
		t.Fatal(err)
	}
	var rows []usageRecord
	if err := store.db.Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if serialized := fmt.Sprintf("%+v %+v", events, rows); strings.Contains(serialized, secret) {
		t.Fatal("provider usage credential was persisted")
	}
}

func TestProviderUsageGapWritesSecuritySignalWithoutAmounts(t *testing.T) {
	store, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := &Service{usage: store, cfg: &Config{Server: ServerConfig{AdminReports: AdminReportsConfig{Security: AdminSecurityReportsConfig{Enabled: true}}}}}
	from := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	if err := svc.recordProviderUsageGap(providerUsageGap{Provider: "provider", WindowFrom: from, WindowTo: from.Add(24 * time.Hour), RouterUSD: 1, ProviderUSD: 9, GapUSD: 8}); err != nil {
		t.Fatal(err)
	}
	var event securityAccessEventRecord
	if err := store.db.Where("event_type = ?", "provider_usage_gap").First(&event).Error; err != nil {
		t.Fatalf("provider usage signal missing: %v", err)
	}
	if event.Object != "provider" || event.OperationID == "" || event.StatusCode != 0 || event.ReasonCode != "provider_usage_above_router_usage" || event.ModelGroup != "" || event.RequestedModel != "" {
		t.Fatalf("unexpected or sensitive provider usage signal: %+v", event)
	}
}

type watermarkProviderUsageSource struct {
	result ProviderUsageResult
	err    error
}

func (s watermarkProviderUsageSource) ProviderCost(context.Context, string, time.Time, time.Time) (float64, error) {
	return s.result.CostUSD, s.err
}
func (s watermarkProviderUsageSource) ProviderCostWithWatermark(context.Context, string, time.Time, time.Time) (ProviderUsageResult, error) {
	return s.result, s.err
}

func TestProviderUsagePartialWatermarkDoesNotAdvanceCheckpoint(t *testing.T) {
	store, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	service := &Service{usage: store, cfg: &Config{Server: ServerConfig{AdminReports: AdminReportsConfig{Security: AdminSecurityReportsConfig{Enabled: true}}, ProviderUsageReconciliation: ProviderUsageReconciliationConfig{Enabled: true, MaxCatchUpDays: 1, Providers: []ProviderUsageReconciliationEntry{{Provider: "primary"}}}}}}
	day := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	source := watermarkProviderUsageSource{result: ProviderUsageResult{CostUSD: 20, DataRefreshedAt: day.Add(23 * time.Hour)}}
	if err := service.runProviderUsageReconciliation(context.Background(), source, day.Add(24*time.Hour)); !errors.Is(err, errProviderUsagePartialData) {
		t.Fatalf("run error = %v, want partial data", err)
	}
	var count int64
	store.db.Model(&securityAccessEventRecord{}).Where("event_type = ?", "provider_usage_reconciled").Count(&count)
	if count != 0 {
		t.Fatalf("partial day was checkpointed: %d", count)
	}
	if err := store.db.Where("event_type = ?", "provider_usage_partial").First(&securityAccessEventRecord{}).Error; err != nil {
		t.Fatalf("partial-data event missing: %v", err)
	}
}

type firstWindowRetrySource struct {
	calls int
	from  []time.Time
}

func (s *firstWindowRetrySource) ProviderCost(_ context.Context, _ string, from, _ time.Time) (float64, error) {
	s.calls++
	s.from = append(s.from, from.UTC())
	if s.calls <= 3 {
		return 0, errors.New("temporary provider failure")
	}
	return 0, nil
}

func TestProviderUsageReconciliationRetriesEarliestUncheckpointedWindow(t *testing.T) {
	store, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	service := &Service{usage: store, cfg: &Config{Server: ServerConfig{
		AdminReports:                AdminReportsConfig{Security: AdminSecurityReportsConfig{Enabled: true}},
		ProviderUsageReconciliation: ProviderUsageReconciliationConfig{Enabled: true, Providers: []ProviderUsageReconciliationEntry{{Provider: "primary"}}},
	}}}
	source := &firstWindowRetrySource{}
	firstRun := time.Date(2026, 11, 16, 6, 0, 0, 0, time.UTC)
	if err := service.runProviderUsageReconciliation(context.Background(), source, firstRun); err == nil {
		t.Fatal("first run should fail before recording a checkpoint")
	}
	firstWindow := firstRun.UTC().Truncate(24 * time.Hour).Add(-24 * time.Hour)
	secondRun := firstRun.Add(24 * time.Hour)
	if err := service.runProviderUsageReconciliation(context.Background(), source, secondRun); err != nil {
		t.Fatalf("second run should recover: %v", err)
	}
	if len(source.from) < 4 || !source.from[0].Equal(firstWindow) || !source.from[3].Equal(firstWindow) {
		t.Fatalf("first window starts = %v; first retry should repeat %s", source.from, firstWindow)
	}
	var checkpoint securityAccessEventRecord
	if err := store.db.Where("event_type = ? AND object = ?", "provider_usage_reconciled", "primary").Order("operation_id ASC").First(&checkpoint).Error; err != nil {
		t.Fatalf("recovered window checkpoint missing: %v", err)
	}
	if checkpoint.OperationID != firstWindow.Format("2006-01-02") {
		t.Fatalf("first checkpoint = %q, want recovered window %s", checkpoint.OperationID, firstWindow.Format("2006-01-02"))
	}
}

type windowRecordingProviderUsageSource struct {
	from []time.Time
}

func (s *windowRecordingProviderUsageSource) ProviderCost(_ context.Context, _ string, from, _ time.Time) (float64, error) {
	s.from = append(s.from, from.UTC())
	return 0, nil
}

func TestProviderUsagePendingWindowCannotExceedCatchUpFloor(t *testing.T) {
	store, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	service := &Service{usage: store, cfg: &Config{Server: ServerConfig{
		AdminReports: AdminReportsConfig{Security: AdminSecurityReportsConfig{Enabled: true}},
		ProviderUsageReconciliation: ProviderUsageReconciliationConfig{
			Enabled: true, MaxCatchUpDays: 2,
			Providers: []ProviderUsageReconciliationEntry{{Provider: "primary"}},
		},
	}}}
	checkpoint := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	if err := service.recordProviderUsageCheckpoint("primary", checkpoint); err != nil {
		t.Fatal(err)
	}
	pending := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	if err := service.recordProviderUsageFailure("primary", pending, pending.Add(24*time.Hour), 502, "provider_usage_source_failed"); err != nil {
		t.Fatal(err)
	}
	source := &windowRecordingProviderUsageSource{}
	now := time.Date(2026, 11, 16, 6, 0, 0, 0, time.UTC)
	if err := service.runProviderUsageReconciliation(context.Background(), source, now); err != nil {
		t.Fatal(err)
	}
	floor := now.UTC().Truncate(24 * time.Hour).Add(-48 * time.Hour)
	if len(source.from) != 2 || !source.from[0].Equal(floor) || !source.from[1].Equal(floor.Add(24*time.Hour)) {
		t.Fatalf("provider windows = %v; want %s and %s", source.from, floor, floor.Add(24*time.Hour))
	}
}

func TestProviderUsageScheduleDelayAndCatchUpCheckpoint(t *testing.T) {
	got := nextProviderUsageRun(time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC), providerUsageDefaultScheduleHour)
	if !got.Equal(time.Date(2026, 11, 16, 6, 0, 0, 0, time.UTC)) {
		t.Fatalf("next run = %s", got)
	}
	store, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	service := &Service{usage: store, cfg: &Config{Server: ServerConfig{AdminReports: AdminReportsConfig{Security: AdminSecurityReportsConfig{Enabled: true}}, ProviderUsageReconciliation: ProviderUsageReconciliationConfig{Enabled: true, Providers: []ProviderUsageReconciliationEntry{{Provider: "primary"}}}}}}
	start := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	if err := service.recordProviderUsageCheckpoint("primary", start); err != nil {
		t.Fatal(err)
	}
	source := &countingProviderUsageSource{}
	if err := service.runProviderUsageReconciliation(context.Background(), source, time.Date(2026, 11, 16, 6, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if source.calls != 3 {
		t.Fatalf("catch-up calls = %d, want 3 missed completed days", source.calls)
	}
}

type countingProviderUsageSource struct{ calls int }

func (s *countingProviderUsageSource) ProviderCost(context.Context, string, time.Time, time.Time) (float64, error) {
	s.calls++
	return 0, nil
}

type transientProviderUsageSource struct{ calls int }

func (s *transientProviderUsageSource) ProviderCost(context.Context, string, time.Time, time.Time) (float64, error) {
	s.calls++
	if s.calls < 3 {
		return 0, errors.New("transient provider response")
	}
	return 0, nil
}

func TestProviderUsageRetriesTransientFailuresWithBoundedAttempts(t *testing.T) {
	store, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	service := &Service{usage: store, cfg: &Config{Server: ServerConfig{AdminReports: AdminReportsConfig{Security: AdminSecurityReportsConfig{Enabled: true}}, ProviderUsageReconciliation: ProviderUsageReconciliationConfig{Enabled: true, Providers: []ProviderUsageReconciliationEntry{{Provider: "primary"}}}}}}
	source := &transientProviderUsageSource{}
	if err := service.runProviderUsageReconciliation(context.Background(), source, time.Date(2026, 11, 16, 6, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if source.calls != 3 {
		t.Fatalf("retry calls = %d, want bounded retries then success", source.calls)
	}
}

func TestProviderUsageDefaultClientUsesAllowListedDirectEgress(t *testing.T) {
	client := newProviderUsageClient(ProviderUsageReconciliationConfig{}, nil, nil, outboundTLSPolicy{})
	transport, ok := client.httpClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("provider client transport=%T, want direct egress transport", client.httpClient.Transport)
	}
	proxy, err := transport.Proxy(httptest.NewRequest(http.MethodGet, "https://api.openai.com", nil))
	if err != nil || proxy != nil {
		t.Fatalf("provider client proxy=%v err=%v, want direct egress", proxy, err)
	}
	t.Setenv("ROUTER_PROVIDER_USAGE_TEST_TOKEN", "secret")
	client.entries["openai"] = ProviderUsageReconciliationEntry{Provider: "openai", Kind: "openai", CredentialEnv: "ROUTER_PROVIDER_USAGE_TEST_TOKEN", ProviderKeyID: "key_example"}
	client.openAIEndpoint = "http://127.0.0.1/v1/costs"
	_, err = client.ProviderCost(context.Background(), "openai", time.Now().Add(-24*time.Hour), time.Now())
	if err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("cleartext endpoint error = %v, want HTTPS rejection", err)
	}
	client.openAIEndpoint = "https://not-allowed.invalid/v1/costs"
	_, err = client.ProviderCost(context.Background(), "openai", time.Now().Add(-24*time.Hour), time.Now())
	if err == nil {
		t.Fatal("non-allowlisted provider API host was accepted")
	}
}

func TestProviderUsageGapReachesSecurityEventStream(t *testing.T) {
	store, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	path := filepath.Join(t.TempDir(), "security.jsonl")
	stream, err := newSecurityEventStream(SecurityEventStreamConfig{Output: "file", Path: path}, os.Getenv, outboundTLSPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{securityEventStream: stream, usage: store, cfg: &Config{Server: ServerConfig{AdminReports: AdminReportsConfig{Security: AdminSecurityReportsConfig{Enabled: true}}}}}
	from := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	service.recordProviderUsageGap(providerUsageGap{Provider: "provider-a", WindowFrom: from, WindowTo: from.Add(24 * time.Hour), GapUSD: 5})
	stream.close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var event map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(data), &event); err != nil {
		t.Fatal(err)
	}
	if event["class_uid"] != float64(2004) {
		t.Fatalf("security stream class = %v", event["class_uid"])
	}
	unmapped, ok := event["unmapped"].(map[string]any)
	if !ok || unmapped["provider"] != "provider-a" || unmapped["window"] != formatUsageTime(from)+"/"+formatUsageTime(from.Add(24*time.Hour)) {
		t.Fatalf("stream missing provider/window fields: %#v", event["unmapped"])
	}
}
