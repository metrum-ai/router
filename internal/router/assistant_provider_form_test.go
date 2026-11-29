// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
)

func providerFormGrants(config string) string {
	return strings.Replace(config, "        - \"p, basic:admin, *, admin:projects, write\"", "        - \"p, basic:admin, *, admin:projects, write\"\n        - \"p, basic:admin, *, admin:providers, read|write\"", 1)
}

func TestMountedProviderReferenceForm(t *testing.T) {
	s, cfg := newMountedConsoleFixtureWithConfig(t, func(config string) string {
		config = strings.Replace(config, "    api_key_env: ALPHA_API_KEY", "    api_key_env: ALPHA_API_KEY\n    headers: {X-Title: preserved}\n    spend_breaker: {hourly_usd: 12, on_trip: stop}\n    propagate_trace: false", 1)
		return providerFormGrants(config)
	})
	const reference = "FORM_PROVIDER_API_KEY"
	t.Setenv(reference, "synthetic-provider-value-for-test")
	open := func(user, provider string, fields []string, suggestions map[string]json.RawMessage) (string, error) {
		r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
		r.RemoteAddr = "127.0.0.1:1234"
		r.SetBasicAuth(user, "fixture")
		sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
		if !ok {
			t.Fatal("login")
		}
		return s.openAssistantInputForm(r, sub, assistantInputRequest{Operation: "putProvider", Params: map[string]string{"provider": provider}, Fields: fields, Suggestions: suggestions})
	}
	fields := []string{"base_url", "dialect", "api_key_env"}
	if _, err := open("other", "gamma", fields, nil); err == nil {
		t.Fatal("missing grant accepted")
	}
	if _, err := open("admin", "gamma", []string{"api_key", "api_key_env"}, nil); err == nil {
		t.Fatal("raw credential field accepted")
	}
	if _, err := open("admin", "gamma", fields, map[string]json.RawMessage{"api_key_env": json.RawMessage(`"SUGGESTED"`)}); err == nil {
		t.Fatal("model supplied credential reference")
	}
	load := func() map[string]ProviderConfig {
		cfg, err := LoadActiveCanonicalConfig(s.configControlPlane, "prod")
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Provider
	}
	before := load()
	for _, provider := range []string{"gamma", "alpha"} {
		selected := fields
		values := map[string]string{"api_key_env": reference}
		if provider == "gamma" {
			values["base_url"] = "https://gamma.example/v1"
			values["dialect"] = "openai"
		} else {
			selected = []string{"api_key_env"}
		}
		id, err := open("admin", provider, selected, nil)
		if err != nil {
			t.Fatal(err)
		}
		submit := func(values map[string]string) *httptest.ResponseRecorder {
			b, _ := json.Marshal(map[string]any{"form_id": id, "values": values})
			return mountedInputDevice(t, s, "admin", "POST", "forms/submit", string(b), true)
		}
		for _, bad := range []string{"sk-fixture-invalid", "KEY=value", "${KEY}", "key with spaces"} {
			values["api_key_env"] = bad
			w := submit(values)
			if w.Code != 422 || strings.Contains(w.Body.String(), bad) {
				t.Fatalf("invalid reference status %d", w.Code)
			}
		}
		values["api_key_env"] = reference
		if provider == "gamma" {
			values["base_url"] = "https://user:fixture@gamma.example/v1"
			if w := submit(values); w.Code != 422 {
				t.Fatalf("URL credentials accepted %d", w.Code)
			}
			values["base_url"] = "https://gamma.example/v1"
		}
		w := submit(values)
		var reply struct{ Proposal consoleWriteProposal }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Proposal.ID == "" {
			t.Fatalf("submit %d", w.Code)
		}
		if strings.Contains(w.Body.String(), "synthetic-provider-value-for-test") || strings.Contains(w.Body.String(), "a-one") {
			t.Fatal("proposal exposed unrelated provider configuration")
		}
		apply := `{"proposal_id":"` + reply.Proposal.ID + `","confirmation":""}`
		if w := mountedInputDevice(t, s, "admin", "POST", "apply", apply, false); w.Code != 403 {
			t.Fatalf("csrf %d", w.Code)
		}
		if w := mountedInputDevice(t, s, "admin", "POST", "apply", apply, true); w.Code != 200 || w.Body.Len() != 0 {
			t.Fatalf("apply %d", w.Code)
		}
	}
	after := load()
	if after["gamma"].BaseURL != "https://gamma.example/v1" || after["gamma"].APIKeyEnv != reference || after["alpha"].APIKeyEnv != reference {
		t.Fatal("reference was not saved")
	}
	expected := before["alpha"]
	expected.APIKeyEnv = reference
	expected.APIKey = after["alpha"].APIKey
	for name, want := range map[string]ProviderConfig{"alpha": expected, "beta": before["beta"]} {
		a, b := reflect.ValueOf(want), reflect.ValueOf(after[name])
		for i := 0; i < a.NumField(); i++ {
			if !reflect.DeepEqual(a.Field(i).Interface(), b.Field(i).Interface()) {
				t.Errorf("unexpected change to %s.%s", name, a.Type().Field(i).Name)
			}
		}
	}
	for _, suffix := range []string{"", "-wal", "-journal"} {
		data, err := os.ReadFile(cfg.Server.UsageDB.Path + suffix)
		if suffix != "" && os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal("could not inspect usage database")
		}
		for _, value := range []string{"sk-fixture-invalid", "synthetic-provider-value-for-test", "user:fixture@gamma.example"} {
			if bytes.Contains(data, []byte(value)) {
				t.Fatal("credential material reached usage database")
			}
		}
	}

}
