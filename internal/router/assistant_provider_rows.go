// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"maps"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Only a validated HTTP(S) hostname is displayable. Never forward URL userinfo,
// port, path, query, fragment, or a failed parse's input.
var providerDNSLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

func assistantProviderHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if ip, err := netip.ParseAddr(host); err == nil && ip.Zone() == "" {
		return ip.String()
	}
	if len(host) > 253 {
		return ""
	}
	for _, label := range strings.Split(host, ".") {
		if !providerDNSLabel.MatchString(label) {
			return ""
		}
	}
	return host
}

type assistantProviderDocument struct {
	ID       string `json:"id"`
	Provider struct {
		BaseURL      string                   `json:"base_url"`
		Dialect      string                   `json:"dialect"`
		UpstreamKind string                   `json:"upstream_kind"`
		KeyPresent   *bool                    `json:"keyPresent"`
		KeySource    string                   `json:"keySource"`
		Models       map[string]ProviderModel `json:"models"`
	} `json:"provider"`
}

func assistantProviderRows(name string, data []byte) ([]byte, error) {
	var items []assistantProviderDocument
	if name == "listProviders" {
		var doc struct {
			Providers []assistantProviderDocument `json:"providers"`
		}
		if json.Unmarshal(data, &doc) != nil || doc.Providers == nil {
			return nil, errAssistantModel
		}
		items = doc.Providers
	} else {
		var doc assistantProviderDocument
		if json.Unmarshal(data, &doc) != nil {
			return nil, errAssistantModel
		}
		items = []assistantProviderDocument{doc}
	}
	rows := make([]map[string]any, 0, len(items))
	for _, item := range items {
		p := item.Provider
		if item.ID == "" || p.KeyPresent == nil || !slices.Contains([]string{"none", "environment", "configuration"}, p.KeySource) {
			return nil, errAssistantModel
		}
		base := map[string]any{"id": item.ID, "provider": map[string]string{"dialect": p.Dialect, "upstream_kind": p.UpstreamKind}, "keyPresent": *p.KeyPresent, "keySource": p.KeySource, "modelCount": len(p.Models)}
		if host := assistantProviderHost(p.BaseURL); host != "" {
			base["host"] = host
		}
		if len(p.Models) == 0 {
			rows = append(rows, base)
			continue
		}
		for _, ref := range sortedKeys(p.Models) {
			m := p.Models[ref]
			row := maps.Clone(base)
			row["model_ref"], row["upstreamModel"] = ref, m.Model
			row["modelDialect"] = defaultString(m.Dialect, p.Dialect)
			row["inputModalities"], row["outputModalities"] = strings.Join(m.InputModalities, ", "), strings.Join(m.OutputModalities, ", ")
			row["chatTools"], row["responsesTools"], row["messagesTools"], row["hostedTools"] = len(m.ToolSupport.OpenAIChat) > 0, len(m.ToolSupport.OpenAIResponses) > 0, len(m.ToolSupport.AnthropicMessages) > 0, len(m.ToolSupport.ProviderHosted) > 0
			row["reasoningSupported"], row["reasoningMode"], row["reasoningControl"] = m.Reasoning.Supported, m.Reasoning.Mode, m.Reasoning.Control
			if m.ContextTokens > 0 {
				row["contextTokens"] = m.ContextTokens
			}
			for key, price := range map[string]float64{"inputPricePerMillionUsd": m.InputPricePerMillionUSD, "outputPricePerMillionUsd": m.OutputPricePerMillionUSD, "imageInputPricePerMillionTokensUsd": m.ImageInputPricePerMillionTokensUSD, "imageInputPricePerImageUsd": m.ImageInputPricePerImageUSD} {
				if price != 0 {
					row[key] = price
				}
			}
			if m.CacheWritePricePerMillionUSD != nil {
				row["cacheWritePricePerMillionUsd"] = *m.CacheWritePricePerMillionUSD
			}
			if m.CachedInputPricePerMillionUSD != nil {
				row["cachedInputPricePerMillionUsd"] = *m.CachedInputPricePerMillionUSD
			}
			rows = append(rows, row)
		}
	}
	return json.Marshal(map[string]any{"rows": rows})
}
