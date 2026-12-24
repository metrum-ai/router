// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package tlsacme

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/metrum-ai/router/internal/tlsacme/dns"
)

func TestTransportPolicyReachesACMEAndDNSClients(t *testing.T) {
	t.Setenv("CF_DNS_API_TOKEN", "test-token")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_MAX_ATTEMPTS", "1")
	creds := dns.Credentials{APIToken: "token", Token: "token", AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "secret"}
	for _, destination := range []string{DestinationACME, ProviderCloudflare, ProviderDigitalOcean, ProviderRoute53} {
		for _, kind := range []string{"hybrid", "classical", "plaintext"} {
			t.Run(fmt.Sprintf("%s/%s", destination, kind), func(t *testing.T) {
				var requests atomic.Int32
				groups := make(chan tls.CurveID, 8)
				server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					if r.TLS != nil {
						groups <- r.TLS.CurveID
					}
					w.WriteHeader(http.StatusBadRequest)
				}))
				if kind == "classical" {
					server.TLS = &tls.Config{CurvePreferences: []tls.CurveID{tls.X25519, tls.CurveP256}}
				}
				if kind == "plaintext" {
					server.Start()
				} else {
					server.StartTLS()
				}
				t.Cleanup(server.Close)
				want := DestinationDNS
				if destination == DestinationACME {
					want = DestinationACME
				}
				policy := func(got string, transport *http.Transport) {
					if got != DestinationACME && got != DestinationDNS {
						t.Errorf("destination %q", got)
					}
					if transport.TLSClientConfig == nil {
						transport.TLSClientConfig = &tls.Config{}
					}
					if server.Certificate() != nil {
						transport.TLSClientConfig.RootCAs = x509.NewCertPool()
						transport.TLSClientConfig.RootCAs.AddCert(server.Certificate())
					}
					// Only the destination under test is restricted, so a mix-up
					// between the two would admit the classical server.
					if got == want {
						RequirePostQuantum(transport.TLSClientConfig)
						transport.Proxy = func(r *http.Request) (*url.URL, error) {
							if r.URL.Scheme != "https" {
								return nil, errors.New("plaintext refused")
							}
							return nil, nil
						}
					}
				}
				cfg := validACMEConfig()
				cfg.CacheDir = filepath.Join(t.TempDir(), "tls")
				manager, err := New(cfg, WithTransportPolicy(policy))
				if err != nil {
					t.Fatal(err)
				}
				if destination == DestinationACME {
					if manager.certifier.(*acmeCertifier).httpClient != manager.ari.httpClient {
						t.Fatal("ACME and renewal information use different clients")
					}
					err = manager.ari.getJSON(context.Background(), server.URL, &struct{}{})
				} else {
					options := manager.providerOptions()
					options.Endpoint = server.URL
					provider, buildErr := dns.New(context.Background(), destination, creds, options)
					if buildErr != nil {
						t.Fatal(buildErr)
					}
					_, err = provider.Zones(context.Background())
				}
				if err == nil {
					t.Fatal("the 400 response was accepted")
				}
				if kind != "hybrid" {
					if requests.Load() != 0 {
						t.Fatalf("%s server received a request", kind)
					}
					return
				}
				if requests.Load() == 0 {
					t.Fatalf("hybrid server not reached: %v", err)
				}
				if group := <-groups; group != tls.X25519MLKEM768 {
					t.Fatalf("group=%v", group)
				}
			})
		}
	}
}
