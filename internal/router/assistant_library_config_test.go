// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import "testing"

func TestLibraryAgentNamedProvider(t *testing.T) {
	providers := map[string]ProviderConfig{"upstream": {BaseURL: "https://provider.example/v1", APIKeyEnv: "UPSTREAM_TOKEN", Dialect: "openai-chat", Models: map[string]ProviderModel{"alias": {Model: "actual", Dialect: "openai-responses"}}}}
	a := AssistantConfig{Enabled: true, Provider: "upstream", Model: "alias"}
	a.inheritProvider(providers)
	a.defaults()
	if a.API != "openai-responses" || a.Model != "actual" || a.BaseURL != providers["upstream"].BaseURL || a.APIKeyEnv != "UPSTREAM_TOKEN" {
		t.Fatal("named provider model or credential reference lost")
	}
	for _, a := range []AssistantConfig{{Enabled: true, Provider: "upstream", BaseURL: "https://different.example/v1"}, {Enabled: true, Provider: "upstream", Backend: AssistantBackendConfig{Mode: "external_process"}}} {
		a.inheritProvider(providers)
		if a.APIKeyEnv != "" {
			t.Fatal("inherited provider credential outside configured endpoint")
		}
	}
}
