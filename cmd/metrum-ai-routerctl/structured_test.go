// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestStructuredPreflightAndReferenceOnly(t *testing.T) {
	t.Setenv("ROUTER_ADMIN_KEY", "test")
	dir := t.TempDir()
	input := filepath.Join(dir, "providers.json")
	if err := structuredCommand([]string{"template", "--file", input, "--kind", "ProviderCredentials"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := structuredCommand([]string{"template", "--file", input, "--kind", "CallerKeys"}, io.Discard); err == nil {
		t.Fatal("replaced existing template")
	}
	var preview bytes.Buffer
	if err := structuredCommand([]string{"validate", "--file", input}, &preview); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(preview.String(), "EXAMPLE_PROVIDER_KEY") || !strings.Contains(preview.String(), "APPLY 1 ProviderCredentials") {
		t.Fatal("unsafe or incomplete preview")
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/admin/v1/config/status" {
			w.Header().Set("ETag", `"rev"`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if r.Method != "PUT" || r.URL.RequestURI() != "/admin/v1/providers/example-update?reference_only=true" || string(body) != `{"api_key_env":"EXAMPLE_PROVIDER_KEY"}` || r.Header.Get("If-Match") != `"rev"` || r.Header.Get("Idempotency-Key") == "" {
			t.Error("incorrect provider mutation")
		}
	}))
	defer srv.Close()
	args := []string{"apply", "--file", input, "--router-url", srv.URL, "--confirm"}
	if err := structuredCommand(append(args, "yes"), io.Discard); err == nil || calls.Load() != 0 {
		t.Fatal("confirmation bypass")
	}
	if err := structuredCommand(append(args, "APPLY 1 ProviderCredentials"), io.Discard); err != nil || calls.Load() != 2 {
		t.Fatalf("apply: %v", err)
	}
	csv := filepath.Join(dir, "quota.csv")
	if err := os.WriteFile(csv, []byte("id,day_requests,day_tokens,month_requests,month_tokens,soft_pct\na,1,2,3,4,5\nb,1,2,3,4,private-invalid-value\n"), 0600); err != nil {
		t.Fatal(err)
	}
	err := structuredCommand([]string{"apply", "--file", csv, "--router-url", srv.URL, "--confirm", "APPLY 2 CallerQuotas"}, io.Discard)
	if err == nil || strings.Contains(err.Error(), "private-invalid-value") || calls.Load() != 2 {
		t.Fatal("invalid trailing record bypassed validation or leaked")
	}
}

func TestStructuredPartialCredentials(t *testing.T) {
	binary := buildRouterctlWithTimeout(t, "250ms")
	dir := t.TempDir()
	input, out := filepath.Join(dir, "input.yaml"), filepath.Join(dir, "keys.json")
	var doc strings.Builder
	doc.WriteString("apiVersion: metrum.ai/router/v1\nkind: AdminCredentials\nrecords:\n")
	doc.WriteString("  - id: issue-row\n    action: issue\n    body: {expires_at: '2030-01-01T00:00:00Z'}\n")
	for _, id := range []string{"denied", "short", "timeout", "missing", "last"} {
		fmt.Fprintf(&doc, "  - id: %s\n    action: rotate\n    body: {}\n", id)
	}
	if err := os.WriteFile(input, []byte(doc.String()), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--file", input}, {"--file=" + input}} {
		preview, err := exec.Command(binary, args...).CombinedOutput()
		if err != nil || !bytes.Contains(preview, []byte("APPLY 6 AdminCredentials")) || bytes.Contains(preview, []byte("expires_at")) {
			t.Fatal("top-level --file must produce a redacted local preview")
		}
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" || r.Header.Get("If-Match") != `"rev"` || r.Header.Get("Authorization") != "Bearer test" {
			t.Error("invalid machine request")
		}
		switch r.URL.Path {
		case "/admin/v1/admin-keys":
			var body map[string]string
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["expires_at"] != "2030-01-01T00:00:00Z" {
				t.Error("invalid admin issue request")
			}
			fmt.Fprint(w, `{"id":"generated-id","secret":"test-sensitive-value"}`)
		case "/admin/v1/admin-keys/last/rotate":
			fmt.Fprint(w, `{"secret":"test-sensitive-value","ignored":"private-field"}`)
		case "/admin/v1/admin-keys/denied/rotate":
			http.Error(w, "private-field", 403)
		case "/admin/v1/admin-keys/short/rotate":
			w.Header().Set("Content-Length", "100")
			fmt.Fprint(w, `{"secret":"private-field`)
		case "/admin/v1/admin-keys/timeout/rotate":
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case "/admin/v1/admin-keys/missing/rotate":
			fmt.Fprint(w, `{"message":"private-field"}`)
		default:
			t.Error("wrong route")
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	run := func() (string, error) {
		cmd := exec.Command(binary, "structured", "apply", "--file", input, "--out", out, "--router-url", srv.URL, "--confirm", "APPLY 6 AdminCredentials", "--if-match", `"rev"`)
		cmd.Env = envWithoutDatabaseCredentials("test")
		raw, err := cmd.CombinedOutput()
		return string(raw), err
	}
	report, err := run()
	if err == nil || calls.Load() != 6 || strings.Count(report, "outcome_unknown") != 2 || !strings.Contains(report, "applied_credential_unavailable") || !strings.Contains(report, `"status":403`) || strings.Contains(report, "test-sensitive-value") || strings.Contains(report, "private-field") {
		t.Fatalf("unexpected report %q, err %v", report, err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Kind    string
		Records []struct {
			ID, Action string
			Body       map[string]string
		}
	}
	if json.Unmarshal(raw, &result) != nil || result.Kind != "AdminCredentials" || len(result.Records) != 2 || result.Records[0].ID != "generated-id" || result.Records[1].ID != "last" {
		t.Fatal("incorrect partial output")
	}
	for _, rec := range result.Records {
		if rec.Action != "issued" || len(rec.Body) != 1 || rec.Body["secret"] != "test-sensitive-value" {
			t.Fatal("incorrect credential output")
		}
	}
	info, err := os.Stat(out)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("output permissions")
	}
	if _, err := run(); err == nil || calls.Load() != 6 {
		t.Fatal("existing output accepted")
	}
	after, err := os.ReadFile(out)
	if err != nil || !bytes.Equal(after, raw) {
		t.Fatal("existing output changed")
	}
}

func TestStructuredCallerKeys(t *testing.T) {
	t.Setenv("ROUTER_ADMIN_KEY", "test")
	dir := t.TempDir()
	path := filepath.Join(dir, "callers.json")
	if err := structuredCommand([]string{"template", "--kind", "CallerKeys", "--file", path}, io.Discard); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	keys := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		keys <- r.Header.Get("Idempotency-Key")
		switch r.URL.Path {
		case "/admin/v1/callers/issue":
			var req map[string]any
			if json.NewDecoder(r.Body).Decode(&req) != nil || req["owner_user"] != "example" {
				t.Error("invalid caller issue body")
			}
			fmt.Fprint(w, `{"caller":{"id":"new-caller"},"token":"caller-issued-secret"}`)
		case "/admin/v1/callers/example-rotate/rotate":
			fmt.Fprint(w, `{"caller_id":"example-rotate","token":"caller-rotated-secret"}`)
		default:
			t.Error("unexpected caller path")
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	args := []string{"apply", "--file", path, "--router-url", server.URL, "--confirm", "APPLY 2 CallerKeys", "--if-match", `"revision"`, "--idempotency-key", "batch-1"}
	if err := structuredCommand(args, io.Discard); err == nil || calls.Load() != 0 {
		t.Fatal("issued keys without output destination")
	}
	var report bytes.Buffer
	out := filepath.Join(dir, "issued.json")
	if err := structuredCommand(append(args, "--out", out), &report); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || strings.Contains(report.String(), "secret") {
		t.Fatalf("unexpected caller report %s", report.String())
	}
	first, second := <-keys, <-keys
	if first == "" || first == second {
		t.Fatal("missing per-record idempotency keys")
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Records []struct {
			ID, Action string
			Body       map[string]string
		}
	}
	if json.Unmarshal(raw, &envelope) != nil || len(envelope.Records) != 2 {
		t.Fatal("invalid caller output")
	}
	for i, row := range envelope.Records {
		if row.Action != "issued" || len(row.Body) != 1 || row.Body["token"] != []string{"caller-issued-secret", "caller-rotated-secret"}[i] || row.ID != []string{"new-caller", "example-rotate"}[i] {
			t.Fatal("caller output schema mismatch")
		}
	}
}

func TestStructuredQuotaCSV(t *testing.T) {
	t.Setenv("ROUTER_ADMIN_KEY", "test")
	file := filepath.Join(t.TempDir(), "quotas.csv")
	data := "id,day_requests,day_tokens,month_requests,month_tokens,soft_pct\ncaller-a,10,20,30,40,50\n"
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	var report bytes.Buffer
	if err := structuredCommand([]string{"--file", file}, &report); err != nil || !strings.Contains(report.String(), "APPLY 1 CallerQuotas") {
		t.Fatalf("preview %s: %v", report.String(), err)
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var req struct {
			Quota struct {
				Day, Month struct{ Requests, Tokens int }
				SoftPct    int `json:"soft_pct"`
			}
		}
		if r.Method != "POST" || r.URL.Path != "/admin/v1/callers/caller-a/quota" || json.NewDecoder(r.Body).Decode(&req) != nil ||
			req.Quota.Day.Requests != 10 || req.Quota.Day.Tokens != 20 || req.Quota.Month.Requests != 30 || req.Quota.Month.Tokens != 40 || req.Quota.SoftPct != 50 {
			t.Error("invalid quota request")
		}
	}))
	defer server.Close()
	if err := structuredCommand([]string{"apply", "--file", file, "--confirm", "APPLY 1 CallerQuotas", "--router-url", server.URL, "--if-match", `"rev"`}, io.Discard); err != nil || requests.Load() != 1 {
		t.Fatalf("quota apply: %v", err)
	}
}
