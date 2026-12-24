// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type outboundTestServer struct {
	*httptest.Server
	requests atomic.Int32
}

func newOutboundTestServer(t *testing.T, kind string, handler http.HandlerFunc) *outboundTestServer {
	t.Helper()
	s := &outboundTestServer{}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		if handler != nil {
			handler(w, r)
		}
	}))
	switch kind {
	case "plaintext":
		s.Start()
	case "classical":
		s.TLS = &tls.Config{CurvePreferences: []tls.CurveID{tls.X25519, tls.CurveP256}}
		s.StartTLS()
	default:
		s.StartTLS()
	}
	t.Cleanup(s.Close)
	return s
}

func (s *outboundTestServer) roots() *x509.CertPool {
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	return roots
}

// trustByDefault makes clients cloned from the default transport trust s.
func (s *outboundTestServer) trustByDefault(t *testing.T) {
	t.Helper()
	previous := http.DefaultTransport
	transport := previous.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: s.roots()}
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = previous })
}

// Every production constructor must honour the policy it is given.
func TestOutboundPostQuantumClients(t *testing.T) {
	t.Setenv("OUTBOUND_TLS_TEST_CREDENTIAL", strings.Repeat("s", 32))
	local := []string{"127.0.0.1"}
	for name, build := range map[string]struct {
		path   string
		client func(*testing.T, outboundTLSPolicy) *http.Client
	}{
		"oidc": {tlsPathIdentity, func(_ *testing.T, p outboundTLSPolicy) *http.Client {
			client := newUpstreamHTTPClient(UpstreamConfig{TimeoutMS: 5000})
			client.Transport = p.newTransport()
			return client
		}},
		"machine JWT": {tlsPathIdentity, func(t *testing.T, p outboundTLSPolicy) *http.Client {
			client, err := newMachineJWTHTTPClient(adminMachineJWTConfig{AllowPrivateNetwork: true, outboundTLS: p}, nil)
			if err != nil {
				t.Fatal(err)
			}
			return client
		}},
		"external policy": {tlsPathPolicy, func(t *testing.T, p outboundTLSPolicy) *http.Client {
			strategy := newExternalPolicyStrategy(ExternalPolicyConfig{AllowHosts: local, TimeoutMS: 5000}, p)
			t.Cleanup(strategy.Close)
			return strategy.client
		}},
		"external policy feedback": {tlsPathPolicy, func(t *testing.T, p outboundTLSPolicy) *http.Client {
			strategy := newExternalPolicyStrategy(ExternalPolicyConfig{AllowHosts: local, Feedback: ExternalPolicyFeedbackConfig{Enabled: true, TimeoutMS: 5000}}, p)
			t.Cleanup(strategy.Close)
			return strategy.feedbackClient
		}},
		"detector": {tlsPathDetector, func(t *testing.T, p outboundTLSPolicy) *http.Client {
			detector, err := newExternalDetector("https://127.0.0.1/v1/detect", local, false, 5*time.Second, p)
			if err != nil {
				t.Fatal(err)
			}
			return detector.client
		}},
		"MCP": {tlsPathMCP, func(_ *testing.T, p outboundTLSPolicy) *http.Client {
			return newMCPHTTPClient(5*time.Second, MCPServerConfig{Name: "docs", AllowHosts: local}, p)
		}},
		"security webhook": {tlsPathWebhook, func(t *testing.T, p outboundTLSPolicy) *http.Client {
			stream, err := newSecurityEventStream(SecurityEventStreamConfig{
				Output: "file", Path: t.TempDir() + "/events.jsonl", WebhookURL: "https://siem.example/events",
				WebhookAllowHosts: []string{"siem.example", "127.0.0.1"}, WebhookSecretEnv: "KEY",
			}, func(string) string { return strings.Repeat("s", 32) }, p)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { stream.close() })
			return stream.client
		}},
		"provider usage": {tlsPathProviderUsage, func(_ *testing.T, p outboundTLSPolicy) *http.Client {
			return newProviderUsageClient(ProviderUsageReconciliationConfig{}, nil, nil, p).httpClient
		}},
		"provider usage AWS": {tlsPathProviderUsage, func(t *testing.T, p outboundTLSPolicy) *http.Client {
			cfg, err := loadProviderUsageAWSConfig(context.Background(), "us-east-1", p)
			if err != nil {
				t.Fatal(err)
			}
			return cfg.HTTPClient.(*http.Client)
		}},
		"hierarchy": {tlsPathHierarchy, func(t *testing.T, p outboundTLSPolicy) *http.Client {
			runtime, err := newHierarchyPolicyRuntime(HierarchyChildConfig{ID: "team", ParentURL: "https://127.0.0.1", CredentialEnv: "OUTBOUND_TLS_TEST_CREDENTIAL"}, p)
			if err != nil {
				t.Fatal(err)
			}
			return runtime.client
		}},
	} {
		for _, tc := range []struct {
			server   string
			required bool
			group    string // empty: refused
		}{
			{"hybrid", false, "X25519MLKEM768"},
			{"hybrid", true, "X25519MLKEM768"},
			{"classical", false, "X25519"},
			{"classical", true, ""},
			{"plaintext", true, ""},
		} {
			t.Run(fmt.Sprintf("%s/%s/required=%v", name, tc.server, tc.required), func(t *testing.T) {
				server := newOutboundTestServer(t, tc.server, nil)
				var handshakes tlsHandshakes
				client := build.client(t, outboundTLSPolicy{path: build.path, required: tc.required, handshakes: &handshakes})
				transport := client.Transport.(*http.Transport)
				if tc.server != "plaintext" {
					transport.TLSClientConfig.RootCAs = server.roots()
				}
				target := server.URL
				if build.path == tlsPathProviderUsage {
					// These clients reach fixed public hosts only; route the
					// name to the test server below the egress checks.
					target = strings.Replace(target, server.Listener.Addr().String(), "api.openai.com", 1)
					transport.TLSClientConfig.ServerName = "example.com"
					transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
						return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
					}
				}
				resp, err := client.Get(target)
				if err == nil {
					resp.Body.Close()
				}
				if tc.group == "" {
					if err == nil || server.requests.Load() != 0 || len(handshakes.groups()) != 0 {
						t.Fatalf("peer admitted: err=%v requests=%d groups=%v", err, server.requests.Load(), handshakes.groups())
					}
					if tc.server == "plaintext" && !strings.Contains(err.Error(), "needs HTTPS") {
						t.Fatalf("plaintext failed for another reason: %v", err)
					}
					return
				}
				if err != nil || server.requests.Load() != 1 {
					t.Fatalf("err=%v requests=%d", err, server.requests.Load())
				}
				if want := map[[2]string]uint64{{build.path, tc.group}: 1}; !maps.Equal(handshakes.counts, want) {
					t.Fatalf("handshakes=%v want %v", handshakes.counts, want)
				}
			})
		}
	}
}

// The policy adds a check; it must not replace address or redirect checks.
func TestOutboundPostQuantumKeepsEgressProtections(t *testing.T) {
	policy := outboundTLSPolicy{path: tlsPathPolicy, required: true}
	var location string
	server := newOutboundTestServer(t, "hybrid", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, location, http.StatusTemporaryRedirect)
	})
	plaintext := newOutboundTestServer(t, "plaintext", nil)
	newClient := func() *http.Client {
		client := newEgressHTTPClient(5*time.Second, []string{"127.0.0.1", "internal.example"}, true, "test", policy)
		client.Transport.(*http.Transport).TLSClientConfig.RootCAs = server.roots()
		return client
	}
	for name, tc := range map[string]struct{ location, want string }{
		"plaintext redirect": {plaintext.URL, "needs HTTPS"},
		"host allowlist":     {"https://other.example/", "is not allowed"},
	} {
		t.Run(name, func(t *testing.T) {
			location = tc.location
			resp, err := newClient().Get(server.URL)
			if err == nil {
				resp.Body.Close()
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || plaintext.requests.Load() != 0 {
				t.Fatalf("err=%v plaintext requests=%d", err, plaintext.requests.Load())
			}
		})
	}
	t.Run("private address", func(t *testing.T) {
		client := newEgressHTTPClientWithOptions(egressHTTPClientOptions{
			Timeout: 5 * time.Second, AllowHosts: []string{"internal.example"}, Label: "test", TLS: policy,
			LookupIP: func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("10.0.0.1")}, nil },
		})
		if _, err := client.Get("https://internal.example/"); err == nil || !strings.Contains(err.Error(), "destination IP is not allowed") {
			t.Fatal(err)
		}
	})
	t.Run("machine JWT", func(t *testing.T) {
		client, err := newMachineJWTHTTPClient(adminMachineJWTConfig{outboundTLS: policy}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Get(server.URL); err == nil || !strings.Contains(err.Error(), errMachineJWTNetworkDestination.Error()) {
			t.Fatal(err)
		}
		t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
		if proxy, err := client.Transport.(*http.Transport).Proxy(httptest.NewRequest("GET", "https://issuer.example", nil)); proxy != nil || err != nil {
			t.Fatalf("proxy=%v err=%v", proxy, err)
		}
	})
}

func outboundClientRequired(t *testing.T, client *http.Client) bool {
	t.Helper()
	transport := client.Transport.(*http.Transport)
	hybridOnly := slices.Equal(transport.TLSClientConfig.CurvePreferences, []tls.CurveID{tls.X25519MLKEM768})
	refused := false
	if transport.Proxy != nil {
		_, err := transport.Proxy(httptest.NewRequest("GET", "http://plain.example", nil))
		refused = err != nil
	}
	if hybridOnly != refused {
		t.Fatalf("half-applied policy: hybrid only=%v plaintext refused=%v", hybridOnly, refused)
	}
	return hybridOnly
}

// New must hand each client the policy of its own destination type.
func TestOutboundPostQuantumServiceWiring(t *testing.T) {
	t.Setenv("OUTBOUND_TLS_TEST_CREDENTIAL", strings.Repeat("s", 32))
	for _, exempt := range []string{"", tlsPathIdentity, tlsPathPolicy, tlsPathDetector, tlsPathWebhook, tlsPathHierarchy} {
		t.Run("preferred="+exempt, func(t *testing.T) {
			dir := t.TempDir()
			cfg := testConfig(t, "http://127.0.0.1:1", "", dir)
			outbound := &cfg.Server.Outbound.TLS
			outbound.PostQuantum = "required"
			switch exempt {
			case tlsPathIdentity:
				outbound.Overrides.Identity = "preferred"
			case tlsPathPolicy:
				outbound.Overrides.Policy = "preferred"
			case tlsPathDetector:
				outbound.Overrides.Detector = "preferred"
			case tlsPathWebhook:
				outbound.Overrides.Webhook = "preferred"
			case tlsPathHierarchy:
				outbound.Overrides.Hierarchy = "preferred"
			}
			group := cfg.Models["default"]
			group.Strategy = "external"
			group.ExternalPolicy = ExternalPolicyConfig{URL: "https://policy.example/route", AllowHosts: []string{"policy.example"}}
			cfg.Models["default"] = group
			cfg.Server.Detectors = []DetectorConfig{{ID: "scan", URL: "https://detector.example/v1/detect", AllowHosts: []string{"detector.example"}, Mode: "report"}}
			cfg.Server.Security.Events = SecurityEventStreamConfig{
				Enabled: true, Version: "1.4.0", Output: "file", Path: dir + "/events.jsonl",
				WebhookURL: "https://siem.example/events", WebhookAllowHosts: []string{"siem.example"}, WebhookSecretEnv: "OUTBOUND_TLS_TEST_CREDENTIAL",
			}
			cfg.Server.Hierarchy.Child = HierarchyChildConfig{ID: "team", ParentURL: "https://parent.example", CredentialEnv: "OUTBOUND_TLS_TEST_CREDENTIAL"}
			svc, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(svc.Close)
			for path, client := range map[string]*http.Client{
				tlsPathPolicy:    svc.externalPolicies["default"].client,
				tlsPathDetector:  svc.detectors[0].implementation.(*externalDetector).client,
				tlsPathWebhook:   svc.securityEventStream.client,
				tlsPathHierarchy: svc.hierarchyPolicy.Load().client,
			} {
				if got := outboundClientRequired(t, client); got == (path == exempt) {
					t.Errorf("%s required=%v", path, got)
				}
			}
			// A reload rebuilds detectors; they keep the startup policy.
			if err := svc.replaceDetectorConfig(cfg.Server.Detectors); err != nil {
				t.Fatal(err)
			}
			if got := outboundClientRequired(t, svc.detectors[0].implementation.(*externalDetector).client); got == (exempt == tlsPathDetector) {
				t.Errorf("reloaded detector required=%v", got)
			}
		})
	}
}

func TestOutboundPostQuantumOIDCDiscovery(t *testing.T) {
	t.Setenv("OUTBOUND_TLS_TEST_CREDENTIAL", strings.Repeat("s", 32))
	for _, kind := range []string{"hybrid", "classical"} {
		t.Run(kind, func(t *testing.T) {
			var issuer *outboundTestServer
			issuer = newOutboundTestServer(t, kind, func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"issuer":%q,"authorization_endpoint":"https://a.example","token_endpoint":"https://t.example","jwks_uri":"https://k.example"}`, issuer.URL)
			})
			issuer.trustByDefault(t)
			cfg := testConfig(t, "http://127.0.0.1:1", "", t.TempDir())
			cfg.Server.Outbound.TLS.Overrides.Identity = "required"
			cfg.Server.AdminAuth.OIDC = AdminOIDCConfig{Enabled: true, IssuerURL: issuer.URL, ClientIDEnv: "OUTBOUND_TLS_TEST_CREDENTIAL",
				ClientSecretEnv: "OUTBOUND_TLS_TEST_CREDENTIAL", RedirectURL: "https://router.example/admin/auth/callback", Domain: "example"}
			svc, err := New(cfg)
			if kind == "classical" {
				if err == nil {
					svc.Close()
				}
				if err == nil || !strings.Contains(err.Error(), "handshake failure") || issuer.requests.Load() != 0 {
					t.Fatalf("err=%v requests=%d", err, issuer.requests.Load())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Close()
			if got := svc.handshakes.groups()[tlsPathIdentity]; got != "X25519MLKEM768" {
				t.Fatalf("group=%q", got)
			}
		})
	}
}

// Token exchange and admin JWT build their client per issuer.
func TestOutboundPostQuantumIssuerDiscovery(t *testing.T) {
	for _, kind := range []string{"hybrid", "classical"} {
		t.Run(kind, func(t *testing.T) {
			issuer := newOutboundTestServer(t, kind, nil)
			issuer.trustByDefault(t)
			var handshakes tlsHandshakes
			policy := outboundTLSPolicy{path: tlsPathIdentity, required: true, handshakes: &handshakes}
			runtime, err := newTokenExchangeRuntime(TokenExchangeConfig{
				Enabled: true, SigningKeyEnv: "KEY", DefaultTTL: "5m",
				Issuers: []TokenExchangeIssuerConfig{{IssuerURL: issuer.URL, Audience: "router", AllowPrivateNetwork: true,
					Subjects: []TokenExchangeSubjectGrant{{Claim: "sub", Value: "agent", CallerID: "caller"}}}},
			}, nil, func(string) (string, bool) { return strings.Repeat("k", 32), true }, newUpstreamHTTPClient(UpstreamConfig{}), policy)
			if err != nil {
				t.Fatal(err)
			}
			// The empty discovery document is invalid; only the handshake matters.
			if _, err := runtime.currentIssuer(issuer.URL).getAuthenticator(context.Background()); err == nil {
				t.Fatal("empty discovery document accepted")
			}
			admitted := issuer.requests.Load() == 1 && handshakes.counts[[2]string{tlsPathIdentity, "X25519MLKEM768"}] == 1
			if admitted != (kind == "hybrid") || kind == "classical" && issuer.requests.Load() != 0 {
				t.Fatalf("requests=%d handshakes=%v", issuer.requests.Load(), handshakes.counts)
			}
		})
	}
}

// The admin machine runtime and the MCP gateway build their clients from the
// service, after New returns.
func TestOutboundPostQuantumLateClients(t *testing.T) {
	for _, kind := range []string{"hybrid", "classical"} {
		t.Run(kind, func(t *testing.T) {
			server := newOutboundTestServer(t, kind, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
			server.trustByDefault(t)
			cfg := testConfig(t, "http://127.0.0.1:1", "", t.TempDir())
			cfg.Server.Outbound.TLS.PostQuantum = "required"
			svc, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(svc.Close)
			// Egress clients do not use the default transport, so this test cannot
			// make them trust the server. A certificate error means the key
			// exchange was accepted.
			want := "certificate signed by unknown authority"
			if kind == "classical" {
				want = "handshake failure"
			}
			mcp := MCPServerConfig{Name: "docs", URL: server.URL, AllowHosts: []string{"127.0.0.1"}}
			if err := svc.mcpPost(context.Background(), cfg, mcp, map[string]any{}, nil, nil, ""); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("MCP error %v, want %s", err, want)
			}

			svc.cfg.Admin.Enabled = true
			cfg.Admin.Authentication.Issuers = []AdminMachineIssuerConfig{{
				IssuerURL: server.URL, Audience: "router-admin", AllowPrivateNetwork: true,
				Subjects: []AdminMachineJWTSubjectConfig{{Claim: "sub", Value: "automation", Subject: "workload:automation"}},
			}}
			if err := svc.initAdminMachineRuntime(); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.machineGenerationBuilder(cfg, &authorizer{}); err == nil {
				t.Fatal("404 discovery accepted")
			}
			group := svc.handshakes.groups()[tlsPathIdentity]
			if admitted := group == "X25519MLKEM768" && server.requests.Load() > 0; admitted != (kind == "hybrid") {
				t.Fatalf("admin JWT group=%q requests=%d", group, server.requests.Load())
			}
		})
	}
}

// Both listeners' certificate managers contact the CA under the acme policy.
func TestOutboundPostQuantumACME(t *testing.T) {
	t.Setenv("OUTBOUND_TLS_TEST_CREDENTIAL", strings.Repeat("s", 32))
	for _, listener := range []string{tlsPathServing, tlsPathAdmin} {
		for _, kind := range []string{"hybrid", "classical"} {
			t.Run(listener+"/"+kind, func(t *testing.T) {
				directory := newOutboundTestServer(t, kind, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
				directory.trustByDefault(t)
				cfg := testConfig(t, "http://127.0.0.1:1", "", t.TempDir())
				cfg.Server.Outbound.TLS.Overrides.ACME = "required"
				acme := ListenerTLSConfig{Mode: "router", CertificateSource: "acme", ACME: TLSACMEServerConfig{
					Domains: []string{"router.example.com"}, DirectoryURL: directory.URL, AcceptTOS: true, CacheDir: t.TempDir() + "/tls",
					DNS: TLSDNSConfig{Provider: "cloudflare", Zone: "example.com", Credentials: TLSDNSCredentialsConfig{APITokenEnv: "OUTBOUND_TLS_TEST_CREDENTIAL"}},
				}}
				if listener == tlsPathServing {
					cfg.Server.TLS.ListenerTLSConfig = acme
				} else {
					cfg.Admin.Enabled, cfg.Admin.Listen, cfg.Admin.TLS.ListenerTLSConfig = true, "127.0.0.1:0", acme
				}
				svc, err := New(cfg)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(svc.Close)
				manager := svc.TLSManager()
				if listener == tlsPathAdmin {
					plane, err := NewAdminPlane(&cfg.Admin, http.NotFoundHandler(), svc.AdminTLSObservation())
					if err != nil {
						t.Fatal(err)
					}
					manager = plane.acme
				}
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if err := manager.EnsureCertificate(ctx); err == nil {
					t.Fatal("certificate issued by a CA that answers 404")
				}
				want := ""
				if kind == "hybrid" {
					want = "X25519MLKEM768"
				}
				if got := svc.handshakes.groups()[tlsPathACME]; got != want || (directory.requests.Load() > 0) != (want != "") {
					t.Fatalf("group=%q requests=%d", got, directory.requests.Load())
				}
			})
		}
	}
}

func TestOutboundPostQuantumValidation(t *testing.T) {
	for name, tc := range map[string]struct {
		yaml, want string
	}{
		"valid":            {"tls: {post_quantum: required, overrides: {detector: preferred, dns: preferred}}", ""},
		"unknown override": {"tls: {overrides: {identiy: required}}", "server.outbound.tls.overrides.identiy"},
		"curves":           {"tls: {post_quantum: required, curves: [x25519]}", "server.outbound.tls.curves"},
		"misplaced policy": {"post_quantum: required", "server.outbound.post_quantum"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := validateV5AdminConfig([]byte("server:\n  outbound: {" + tc.yaml + "}\n"))
			if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Fatal(err)
			}
		})
	}
	for name, tc := range map[string]struct {
		change func(*Config)
		want   string
	}{
		"policy value":   {func(c *Config) { c.Server.Outbound.TLS.PostQuantum = "always" }, "server.outbound.tls.post_quantum"},
		"override value": {func(c *Config) { c.Server.Outbound.TLS.Overrides.MCP = "off" }, "server.outbound.tls.overrides.mcp"},
		"OIDC": {func(c *Config) {
			c.Server.AdminAuth.OIDC = AdminOIDCConfig{Enabled: true, IssuerURL: "http://127.0.0.1:1"}
		}, "issuer_url requires HTTPS"},
		"detector": {func(c *Config) { c.Server.Detectors = []DetectorConfig{{ID: "scan", URL: "HTTP://127.0.0.1:1"}} }, "server.detectors scan url requires HTTPS"},
		"MCP": {func(c *Config) {
			c.MCP = MCPGatewayConfig{Enabled: true, Servers: []MCPServerConfig{{Name: "docs", URL: "http://127.0.0.1:1"}}}
		}, "mcp.servers docs url requires HTTPS"},
		"hierarchy": {func(c *Config) { c.Server.Hierarchy.Child.ParentURL = "http://127.0.0.1:1" }, "parent_url requires HTTPS"},
		"ACME":      {func(c *Config) { c.Server.TLS.ACME.DirectoryURL = "http://127.0.0.1:1" }, "directory_url requires HTTPS"},
		"external policy": {func(c *Config) {
			c.Models["default"] = ModelGroup{Strategy: "external", ExternalPolicy: ExternalPolicyConfig{URL: "http://127.0.0.1:1"}}
		}, "external_policy.url requires HTTPS"},
		"external policy feedback": {func(c *Config) {
			c.Models["default"] = ModelGroup{Strategy: "external", ExternalPolicy: ExternalPolicyConfig{Feedback: ExternalPolicyFeedbackConfig{Enabled: true, URL: "http://127.0.0.1:1"}}}
		}, "feedback.url requires HTTPS"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := testConfig(t, "http://127.0.0.1:1", "", t.TempDir())
			cfg.Server.Outbound.TLS.PostQuantum = "required"
			tc.change(cfg)
			if err := cfg.validateOutboundTLS(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

// Overrides, metric labels and the committed inventory share one fixed set.
func TestOutboundTLSPathsAreFixed(t *testing.T) {
	for _, path := range outboundTLSPaths {
		if _, ok := configApplyModeInventory["server.outbound.tls.overrides."+path]; !ok {
			t.Errorf("%s has no override", path)
		}
	}
	var handshakes tlsHandshakes
	handshakes.observe("https://tenant.example", tls.ConnectionState{CurveID: tls.X25519MLKEM768})
	if got := handshakes.groups(); len(got) != 1 || got["other"] == "" {
		t.Fatalf("unknown path created a label: %v", got)
	}
	all := OutboundTLSConfig{PostQuantum: "required", Overrides: OutboundTLSOverrides{
		Identity: "preferred", Policy: "preferred", Detector: "preferred", MCP: "preferred", Webhook: "preferred",
		ProviderUsage: "preferred", Hierarchy: "preferred", ACME: "preferred", DNS: "preferred",
	}}
	if summary := all.Summary(); strings.Contains(summary, "required") {
		t.Fatalf("an override was ignored: %s", summary)
	}
}

func TestOutboundPlaintextRefusalKeepsProxy(t *testing.T) {
	proxyURL := &url.URL{Scheme: "http", Host: "proxy.example:3128"}
	transport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	outboundTLSPolicy{path: tlsPathPolicy, required: true}.apply(transport)
	if got, err := transport.Proxy(httptest.NewRequest("GET", "https://policy.example", nil)); err != nil || got != proxyURL {
		t.Fatalf("proxy=%v err=%v", got, err)
	}
}
