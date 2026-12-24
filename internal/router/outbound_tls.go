// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/metrum-ai/router/internal/tlsacme"
)

// Path labels of router_tls_handshakes_total. The set is fixed: a label never
// carries a host name or an operator-supplied identifier.
const (
	tlsPathServing       = "serving"
	tlsPathAdmin         = "admin"
	tlsPathUpstream      = "upstream"
	tlsPathIdentity      = "identity"
	tlsPathPolicy        = "policy"
	tlsPathDetector      = "detector"
	tlsPathMCP           = "mcp"
	tlsPathWebhook       = "webhook"
	tlsPathProviderUsage = "provider_usage"
	tlsPathHierarchy     = "hierarchy"
	tlsPathACME          = tlsacme.DestinationACME
	tlsPathDNS           = tlsacme.DestinationDNS
)

// outboundTLSPaths are the destination types server.outbound.tls covers, and
// also the keys of its overrides block.
var outboundTLSPaths = []string{
	tlsPathIdentity, tlsPathPolicy, tlsPathDetector, tlsPathMCP, tlsPathWebhook,
	tlsPathProviderUsage, tlsPathHierarchy, tlsPathACME, tlsPathDNS,
}

func knownTLSPath(path string) bool {
	return path == tlsPathServing || path == tlsPathAdmin || path == tlsPathUpstream || slices.Contains(outboundTLSPaths, path)
}

// OutboundConfig configures connections the router opens to services other than
// model providers, which use server.upstream.
type OutboundConfig struct {
	TLS OutboundTLSConfig `yaml:"tls,omitempty" json:"tls,omitempty"`
}

// OutboundTLSConfig is the key-exchange policy of those connections.
type OutboundTLSConfig struct {
	// PostQuantum is preferred (default) or required.
	PostQuantum string `yaml:"post_quantum,omitempty" json:"postQuantum,omitempty"`
	// Overrides replaces PostQuantum for one destination type.
	Overrides OutboundTLSOverrides `yaml:"overrides,omitempty" json:"overrides,omitempty"`
}

// OutboundTLSOverrides holds one optional policy per destination type. An empty
// value inherits OutboundTLSConfig.PostQuantum.
type OutboundTLSOverrides struct {
	Identity      string `yaml:"identity,omitempty" json:"identity,omitempty"`
	Policy        string `yaml:"policy,omitempty" json:"policy,omitempty"`
	Detector      string `yaml:"detector,omitempty" json:"detector,omitempty"`
	MCP           string `yaml:"mcp,omitempty" json:"mcp,omitempty"`
	Webhook       string `yaml:"webhook,omitempty" json:"webhook,omitempty"`
	ProviderUsage string `yaml:"provider_usage,omitempty" json:"providerUsage,omitempty"`
	Hierarchy     string `yaml:"hierarchy,omitempty" json:"hierarchy,omitempty"`
	ACME          string `yaml:"acme,omitempty" json:"acme,omitempty"`
	DNS           string `yaml:"dns,omitempty" json:"dns,omitempty"`
}

func (o OutboundTLSOverrides) value(path string) string {
	switch path {
	case tlsPathIdentity:
		return o.Identity
	case tlsPathPolicy:
		return o.Policy
	case tlsPathDetector:
		return o.Detector
	case tlsPathMCP:
		return o.MCP
	case tlsPathWebhook:
		return o.Webhook
	case tlsPathProviderUsage:
		return o.ProviderUsage
	case tlsPathHierarchy:
		return o.Hierarchy
	case tlsPathACME:
		return o.ACME
	case tlsPathDNS:
		return o.DNS
	}
	return ""
}

func (c OutboundTLSConfig) required(path string) bool {
	if override := c.Overrides.value(path); override != "" {
		return override == "required"
	}
	return c.PostQuantum == "required"
}

// Summary lists the effective policy of every destination type for the startup log.
func (c OutboundTLSConfig) Summary() string {
	parts := make([]string, 0, len(outboundTLSPaths))
	for _, path := range outboundTLSPaths {
		policy := "preferred"
		if c.required(path) {
			policy = "required"
		}
		parts = append(parts, path+"="+policy)
	}
	return strings.Join(parts, " ")
}

// outboundTLSPolicies resolves the startup configuration for each destination
// type. It is fixed for the process lifetime: clients rebuilt by a config
// reload keep the policy the router started with.
type outboundTLSPolicies struct {
	cfg        OutboundTLSConfig
	handshakes *tlsHandshakes
}

func (p outboundTLSPolicies) forPath(path string) outboundTLSPolicy {
	return outboundTLSPolicy{path: path, required: p.cfg.required(path), handshakes: p.handshakes}
}

// managerOption applies the ACME and DNS policies to a certificate manager.
func (p outboundTLSPolicies) managerOption() tlsacme.Option {
	return tlsacme.WithTransportPolicy(func(destination string, transport *http.Transport) {
		p.forPath(destination).apply(transport)
	})
}

// outboundTLSPolicy is the policy of one destination type. The zero value is
// preferred and records no handshakes.
type outboundTLSPolicy struct {
	path       string
	required   bool
	handshakes *tlsHandshakes
}

// apply installs the policy on a transport that is not yet in use. Call it
// after the transport's Proxy is final, and once per transport: each call adds
// a handshake observer.
func (p outboundTLSPolicy) apply(transport *http.Transport) {
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	if p.required {
		tlsacme.RequirePostQuantum(transport.TLSClientConfig)
		transport.Proxy = p.refusePlaintext(transport.Proxy)
	}
	if p.path != "" {
		observeOutboundTLS(transport.TLSClientConfig, p.handshakes, p.path)
	}
}

// refusePlaintext rejects http:// requests, redirects included. http.Transport
// consults Proxy for every plaintext request before it dials, so the check
// needs no wrapper that would hide the *http.Transport from its owners.
func (p outboundTLSPolicy) refusePlaintext(next func(*http.Request) (*url.URL, error)) func(*http.Request) (*url.URL, error) {
	return func(req *http.Request) (*url.URL, error) {
		if !strings.EqualFold(req.URL.Scheme, "https") {
			return nil, &egressPolicyError{label: "outbound " + p.path, msg: "post_quantum required needs HTTPS"}
		}
		if next == nil {
			return nil, nil
		}
		return next(req)
	}
}

// newTransport clones the default transport with the policy applied.
func (p outboundTLSPolicy) newTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	p.apply(transport)
	return transport
}

// validateOutboundTLSKeys rejects unknown keys. Permissive YAML decoding would
// otherwise turn a misspelled override into a silent downgrade.
func validateOutboundTLSKeys(server map[string]any) error {
	outbound, _ := server["outbound"].(map[string]any)
	block, _ := outbound["tls"].(map[string]any)
	overrides, _ := block["overrides"].(map[string]any)
	for _, section := range []struct {
		path    string
		values  map[string]any
		allowed []string
	}{
		{"server.outbound", outbound, []string{"tls"}},
		{"server.outbound.tls", block, []string{"post_quantum", "overrides"}},
		{"server.outbound.tls.overrides", overrides, outboundTLSPaths},
	} {
		for key := range section.values {
			if !slices.Contains(section.allowed, key) {
				return fmt.Errorf("%s.%s is not supported; use one of %s", section.path, key, strings.Join(section.allowed, ", "))
			}
		}
	}
	return nil
}

func (c *Config) validateOutboundTLS() error {
	policy := c.Server.Outbound.TLS
	if err := validatePostQuantum(policy.PostQuantum, "server.outbound.tls"); err != nil {
		return err
	}
	for _, path := range outboundTLSPaths {
		switch policy.Overrides.value(path) {
		case "", "preferred", "required":
		default:
			return fmt.Errorf("server.outbound.tls.overrides.%s must be preferred or required", path)
		}
	}
	requireHTTPS := func(path, key, endpoint string) error {
		if policy.required(path) && strings.HasPrefix(strings.ToLower(strings.TrimSpace(endpoint)), "http://") {
			return fmt.Errorf("%s requires HTTPS with server.outbound.tls post_quantum required for %s", key, path)
		}
		return nil
	}
	type endpoint struct{ path, key, url string }
	endpoints := []endpoint{
		{tlsPathWebhook, "server.security.events.webhook_url", c.Server.Security.Events.WebhookURL},
		{tlsPathHierarchy, "server.hierarchy.child.parent_url", c.Server.Hierarchy.Child.ParentURL},
		{tlsPathACME, "server.tls.acme.directory_url", c.Server.TLS.ACME.DirectoryURL},
		{tlsPathACME, "admin.tls.acme.directory_url", c.Admin.TLS.ACME.DirectoryURL},
	}
	if c.Server.AdminAuth.OIDC.Enabled {
		endpoints = append(endpoints, endpoint{tlsPathIdentity, "server.admin_auth.oidc.issuer_url", c.Server.AdminAuth.OIDC.IssuerURL})
	}
	for _, detector := range c.Server.Detectors {
		endpoints = append(endpoints, endpoint{tlsPathDetector, "server.detectors " + detector.ID + " url", detector.URL})
	}
	if c.MCP.Enabled {
		for _, server := range c.MCP.Servers {
			endpoints = append(endpoints, endpoint{tlsPathMCP, "mcp.servers " + server.Name + " url", server.URL})
		}
	}
	for name, group := range c.Models {
		if !strings.EqualFold(group.Strategy, "external") {
			continue
		}
		endpoints = append(endpoints, endpoint{tlsPathPolicy, "models." + name + ".external_policy.url", group.ExternalPolicy.URL})
		if group.ExternalPolicy.Feedback.Enabled {
			endpoints = append(endpoints, endpoint{tlsPathPolicy, "models." + name + ".external_policy.feedback.url", group.ExternalPolicy.Feedback.URL})
		}
	}
	for _, e := range endpoints {
		if err := requireHTTPS(e.path, e.key, e.url); err != nil {
			return err
		}
	}
	return nil
}
