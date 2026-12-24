// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPostQuantumUpstream(t *testing.T) {
	for _, tc := range []struct {
		policy             string
		classical, success bool
	}{
		{"", false, true}, {"preferred", true, true}, {"required", false, true}, {"required", true, false},
	} {
		t.Run(fmt.Sprintf("%s/classical=%v", tc.policy, tc.classical), func(t *testing.T) {
			peers := make(chan tls.ConnectionState, 2)
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				peers <- *r.TLS
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"id":"response","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
			}))
			server.TLS = &tls.Config{}
			if tc.classical {
				server.TLS.CurvePreferences = []tls.CurveID{tls.X25519, tls.CurveP256}
			}
			server.StartTLS()
			t.Cleanup(server.Close)
			cfg := testConfig(t, server.URL, "", t.TempDir())
			cfg.Server.Upstream.TLS.PostQuantum = tc.policy
			cfg.Callers[0].MetricsAdmin = true
			svc, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(svc.Close)
			roots := x509.NewCertPool()
			roots.AddCert(server.Certificate())
			svc.httpClient.Transport.(*providerTLSTransport).TLSClientConfig.RootCAs = roots
			req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"default","messages":[{"role":"user","content":"hello"}]}`))
			req.Header.Set("Authorization", "Bearer "+testToken)
			w := httptest.NewRecorder()
			svc.Handler().ServeHTTP(w, req)
			if (w.Code == 200) != tc.success {
				t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
			}
			if !tc.success {
				if len(peers) != 0 || len(svc.handshakes.groups()) != 0 {
					t.Fatal("classical handshake admitted")
				}
				return
			}
			select {
			case cs := <-peers:
				want := tls.X25519MLKEM768
				if tc.classical {
					want = tls.X25519
				}
				if cs.Version != tls.VersionTLS13 || cs.CurveID != want {
					t.Fatalf("version=%d group=%v", cs.Version, cs.CurveID)
				}
				if svc.handshakes.groups()["upstream"] != want.String() {
					t.Fatal("missing console group")
				}
				metrics := httptest.NewRecorder()
				scrape := httptest.NewRequest("GET", "/metrics", nil)
				scrape.Header.Set("Authorization", "Bearer "+testToken)
				svc.Handler().ServeHTTP(metrics, scrape)
				if !strings.Contains(metrics.Body.String(), fmt.Sprintf("path=\"upstream\",group=%q} 1", want.String())) {
					t.Fatal(metrics.Body.String())
				}
			default:
				t.Fatal("upstream handler was not reached")
			}
		})
	}
}

func TestPostQuantumAdminListener(t *testing.T) {
	ca := newAdminTestCA(t)
	cert, key := ca.issue(t, "admin.test", []string{"admin.test"}, nil, true)
	dir := t.TempDir()
	cfg := testConfig(t, "http://127.0.0.1:1", "", dir)
	cfg.Admin.Enabled = true
	cfg.Admin.Listen = "127.0.0.1:0"
	cfg.Admin.TLS.ListenerTLSConfig = ListenerTLSConfig{Mode: "router", CertFile: writeTestPEM(t, dir, "server.crt", cert), KeyFile: writeTestKey(t, dir, "server.key", key), PostQuantum: "required"}
	plane, err := NewAdminPlane(&cfg.Admin, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	if err := plane.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = plane.Shutdown(ctx)
	}()
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	client := &tls.Config{RootCAs: roots, ServerName: "admin.test"}
	conn, err := tls.Dial("tcp", plane.Addr(), client)
	if err != nil {
		t.Fatal(err)
	}
	state := conn.ConnectionState()
	conn.Close()
	if state.CurveID != tls.X25519MLKEM768 || state.Version != tls.VersionTLS13 {
		t.Fatal(state.CurveID)
	}
	client.CurvePreferences = []tls.CurveID{tls.X25519, tls.CurveP256}
	if conn, err := tls.Dial("tcp", plane.Addr(), client); err == nil {
		conn.Close()
		t.Fatal("admin admitted a classical-only peer")
	}
}

func TestPostQuantumValidation(t *testing.T) {
	cfg := testConfig(t, "http://127.0.0.1:1", "", t.TempDir())
	cfg.Server.Upstream.TLS.PostQuantum = "required"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "providers.mock.base_url") {
		t.Fatalf("got %v", err)
	}
	for _, key := range []string{"max_version", "curve_preferences", "curves"} {
		raw := []byte("server:\n  tls:\n    post_quantum: required\n    " + key + ": invalid\n")
		if _, err := validateV5AdminConfig(raw); err == nil || !strings.Contains(err.Error(), key) {
			t.Fatalf("%s: %v", key, err)
		}
	}
	cfg.Server.TLS = ServerTLSConfig{ListenerTLSConfig: ListenerTLSConfig{Mode: "router", PostQuantum: "required", MinVersion: "1.2"}}
	if err := validateServerTLS(cfg.Server.TLS); err == nil || !strings.Contains(err.Error(), "min_version") {
		t.Fatal(err)
	}
}

func TestPostQuantumPreservesVerification(t *testing.T) {
	denied := errors.New("verification rejected peer")
	cfg := &tls.Config{VerifyConnection: func(tls.ConnectionState) error { return denied }}
	var h tlsHandshakes
	observeOutboundTLS(cfg, &h, tlsPathUpstream)
	if !errors.Is(cfg.VerifyConnection(tls.ConnectionState{}), denied) || len(h.groups()) != 0 {
		t.Fatal("verification failure lost")
	}
}

func TestPostQuantumConsoleAndReuse(t *testing.T) {
	svc := newAdminReportPaginationTestService(t, true)
	t.Cleanup(svc.Close)
	server := httptest.NewUnstartedServer(svc.Handler())
	server.Config.ConnState = svc.TLSConnState("serving")
	server.StartTLS()
	t.Cleanup(server.Close)
	client := server.Client()
	for range 2 {
		req, err := http.NewRequest("GET", server.URL+"/admin/reports/api/security/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("admin", "yell-yell-yum")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var report struct{ TLSGroups map[string]string }
		err = json.NewDecoder(resp.Body).Decode(&report)
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if err != nil || report.TLSGroups["serving"] != "X25519MLKEM768" {
			t.Fatalf("security report: HTTP %d groups=%v error=%v", resp.StatusCode, report.TLSGroups, err)
		}
	}
	var metrics strings.Builder
	svc.handshakes.writeMetrics(&metrics)
	if !strings.Contains(metrics.String(), `router_tls_handshakes_total{path="serving",group="X25519MLKEM768"} 1`) {
		t.Fatal(metrics.String())
	}
}

func TestPostQuantumHandshakeDeadline(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	cfg := testConfig(t, "https://"+listener.Addr().String(), "", t.TempDir())
	cfg.Server.Upstream.TLS.PostQuantum = "required"
	cfg.Server.Upstream.TimeoutMS = 100
	svc, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	_, err = svc.httpClient.Get("https://" + listener.Addr().String())
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("expected handshake deadline, got %v", err)
	}
	if len(svc.handshakes.groups()) != 0 {
		t.Fatal("timeout recorded as successful handshake")
	}
}
