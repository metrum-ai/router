// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestAssistantProviderMetadata(t *testing.T) {
	s := newAdminReportPaginationTestService(t, true)
	defer s.Close()
	setSandboxTestGrants(t, s, []string{"p, basic:reviewer, local/test, admin:assistant, use", "p, basic:reviewer, *, admin:providers, read", "p, basic:local, local/test, admin:assistant, use", "p, basic:local, local/test, admin:providers, read"})
	free := 0.0
	cfg := *s.configSnapshot.Load()
	cfg.Provider = map[string]ProviderConfig{
		"catalog": {BaseURL: "https://user:private-password@UPSTREAM.example:8443/private-path?signature=private-query#private-fragment", Dialect: "openai-chat", UpstreamKind: "service", APIKey: "private-value", APIKeyEnv: "PRIVATE_ENV", KeyID: "private-id", Headers: map[string]string{"Authorization": "private-header"}, Models: map[string]ProviderModel{
			"z": {Model: "remote-z", Dialect: "openai-responses", ContextTokens: 32768, InputModalities: []string{"text", "image"}, OutputModalities: []string{"text"}, ToolSupport: ToolSupport{OpenAIResponses: []string{"function"}}, Reasoning: ReasoningSupport{Supported: true, Mode: "effort", Control: "reasoning_effort"}, InputPricePerMillionUSD: 0.015, OutputPricePerMillionUSD: 2.5, CachedInputPricePerMillionUSD: &free, PricingNotes: "private-note"},
			"a": {Model: "remote-a"},
		}},
		"empty": {BaseURL: "https://empty.example", APIKeyEnv: "PRIVATE_UNRESOLVED"},
	}
	s.configSnapshot.Store(&cfg)
	r := httptest.NewRequest("POST", "/?provider=empty", nil)
	sub := adminAuthSubject{source: "basic", domain: "local/test", subject: "basic:reviewer"}
	get := func(name, args string) []map[string]any {
		t.Helper()
		got, err := s.assistantRegistryRead(r, sub, name, json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(got)
		for _, forbidden := range []string{"private-", "PRIVATE_", "8443", "https://", "signature", "Authorization", "base_url", "key_id", "api_key"} {
			if strings.Contains(string(raw), forbidden) {
				t.Fatalf("%s leaked %q", name, forbidden)
			}
		}
		return got.(assistantRegistryRows).Rows
	}
	list := get("listProviders", "{}")
	detail := get("getProvider", `{"provider":"catalog"}`)
	if len(list) != 3 || len(detail) != 2 || !reflect.DeepEqual(list[:2], detail) {
		t.Fatalf("list/detail mismatch: %v", list)
	}
	if list[0]["model_ref"] != "a" || list[0]["modelDialect"] != "openai-chat" || list[0]["inputPricePerMillionUsd"] != nil {
		t.Fatal(list[0])
	}
	for key, want := range map[string]any{"host": "upstream.example", "keySource": "environment", "keyPresent": true, "modelCount": json.Number("2"), "model_ref": "z", "upstreamModel": "remote-z", "modelDialect": "openai-responses", "responsesTools": true, "chatTools": false, "inputModalities": "text, image", "reasoningSupported": true, "reasoningMode": "effort", "reasoningControl": "reasoning_effort", "inputPricePerMillionUsd": json.Number("0.015"), "outputPricePerMillionUsd": json.Number("2.5"), "cachedInputPricePerMillionUsd": json.Number("0")} {
		if list[1][key] != want {
			t.Fatalf("%s: got %v want %v", key, list[1][key], want)
		}
	}
	if list[2]["keySource"] != "environment" || list[2]["keyPresent"] != false || list[2]["modelCount"] != json.Number("0") || list[2]["model_ref"] != nil {
		t.Fatal(list[2])
	}
	sub.subject = "basic:local"
	for name, args := range map[string]string{"getProvider": `{"provider":"catalog"}`, "listProviders": "{}"} {
		if _, err := s.assistantRegistryRead(r, sub, name, json.RawMessage(args)); err != forbiddenTool {
			t.Fatalf("domain-local %s: %v", name, err)
		}
	}
}

func TestAssistantProviderHostAndKeyClassification(t *testing.T) {
	for raw, want := range map[string]string{"relative/path": "", "ftp://name.example": "", "https://bad_host": "", "https://[::1]:443/path": "::1", "https://[fe80::1%25private-zone]/": "", "https://localhost:8181": "localhost"} {
		if host := assistantProviderHost(raw); host != want {
			t.Errorf("%s: %q", raw, host)
		}
	}
	for _, tc := range []struct {
		p       ProviderConfig
		source  string
		present bool
	}{{ProviderConfig{}, "none", false}, {ProviderConfig{KeyID: "only-an-id"}, "none", false}, {ProviderConfig{APIKey: "private-value"}, "configuration", true}, {ProviderConfig{APIKeyEnv: "PRIVATE_NAME"}, "environment", false}} {
		got := adminProviderReadView(tc.p)
		if got["keySource"] != tc.source || got["keyPresent"] != tc.present {
			t.Fatal("incorrect API key classification")
		}
	}
}
