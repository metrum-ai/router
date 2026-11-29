// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"gopkg.in/yaml.v3"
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

func TestMountedProviderReferenceGeneratedCatalog(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("preview generator uses Unix sockets and fcntl")
	}
	work := t.TempDir()
	example, err := filepath.Abs("../../examples/admin-assistant")
	if err != nil {
		t.Fatal(err)
	}
	// Run the same two generators as preview.initialize. The generated caller
	// credentials stay inside the generator process.
	generate := exec.CommandContext(t.Context(), "python3", "-B", "-c", "from pathlib import Path; import preview, sys; preview.configure(Path(sys.argv[1]), 19080)", work)
	generate.Dir = example
	t.Setenv("ASSISTANT_EVAL", "0")
	if err := generate.Run(); err != nil {
		t.Fatal("generate preview", err)
	}
	file := filepath.Join(work, "preview.yaml")
	catalog := exec.CommandContext(t.Context(), "go", "run", "./seed-client", "prepare-catalog", file, "catalog.yaml", filepath.Join(work, "admin.sock"))
	catalog.Dir = example
	if err := catalog.Run(); err != nil {
		t.Fatal("prepare catalog", err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	server := doc["server"].(map[string]any)
	server["data_dir"] = work
	doc["state_path"] = filepath.Join(work, "state.json")
	server["logging"].(map[string]any)["path"] = filepath.Join(work, "requests.jsonl")
	server["usage_db"].(map[string]any)["path"] = filepath.Join(work, "usage.sqlite")
	server["admin_reports"].(map[string]any)["assistant"].(map[string]any)["allow_console_writes"] = true
	auth := server["admin_auth"].(map[string]any)["authorization"].(map[string]any)
	auth["policy"] = append(auth["policy"].([]any), "p, basic:admin, *, admin:providers, write")
	before, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ROUTER_ADMIN_PASSWORD_HASH", mustBcryptHash(t, "fixture"))
	t.Setenv("OPENAI_API_KEY", "test-provider")
	s, _ := mountTestConsoleDocument(t, work, string(before))
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.SetBasicAuth("admin", "fixture")
	sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
	if !ok {
		t.Fatal("login")
	}
	id, err := s.openAssistantInputForm(r, sub, assistantInputRequest{Operation: "putProvider", Params: map[string]string{"provider": "anthropic"}, Fields: []string{"api_key_env"}})
	if err != nil {
		t.Fatal(err)
	}
	submit := mountedInputDevice(t, s, "admin", "POST", "forms/submit", `{"form_id":"`+id+`","values":{"api_key_env":"CATALOG_PROVIDER_KEY"}}`, true)
	var reply struct{ Proposal consoleWriteProposal }
	if submit.Code != 200 || json.Unmarshal(submit.Body.Bytes(), &reply) != nil || reply.Proposal.ID == "" {
		t.Fatalf("submit status %d", submit.Code)
	}
	apply := mountedInputDevice(t, s, "admin", "POST", "apply", `{"proposal_id":"`+reply.Proposal.ID+`","confirmation":""}`, true)
	if apply.Code != 200 {
		t.Fatalf("confirm status %d", apply.Code)
	}
	actual, err := LoadActiveCanonicalYAML(s.configControlPlane, "prod")
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := yaml.Unmarshal(actual, &got); err != nil {
		t.Fatal(err)
	}
	doc["providers"].(map[string]any)["anthropic"].(map[string]any)["api_key_env"] = "CATALOG_PROVIDER_KEY"
	if !reflect.DeepEqual(doc, got) {
		t.Fatal("confirmation changed fields outside the provider reference")
	}
}

func TestProviderReferenceFirstProvider(t *testing.T) {
	for _, providers := range []string{"", "providers: null\n", "providers: {}\n"} {
		raw := "server: {identifiers: {mode: passthrough}}\n" + providers + "models: {demo: {strategy: static, targets: [{provider: first, model: demo}]}}\n"
		patch, cfg, err := patchProviderReference([]byte(raw), "first", adminProviderWriteRequest{BaseURL: "https://first.example/v1", Dialect: "openai", APIKeyEnv: "FIRST_KEY"})
		if err != nil || cfg.Provider["first"].APIKeyEnv != "FIRST_KEY" {
			t.Fatalf("first provider: %v", err)
		}
		var doc map[string]any
		if yaml.Unmarshal(patch, &doc) != nil || len(doc) != 3 {
			t.Fatal("validation defaults persisted")
		}
	}
}
