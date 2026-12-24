// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package dns

import (
	"context"
	"crypto/fips140"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The AWS SDK drops to classical curves when the Go FIPS module is active. The
// module is chosen at process start, so each mode runs in a child process.
func TestRoute53NegotiatesHybridInFIPSMode(t *testing.T) {
	const child = "ROUTE53_FIPS_TEST_MODE"
	if os.Getenv(child) == "" {
		for _, mode := range []string{"on", "only"} {
			t.Run(mode, func(t *testing.T) {
				cmd := exec.Command(os.Args[0], "-test.run=^TestRoute53NegotiatesHybridInFIPSMode$", "-test.v")
				cmd.Env = append(os.Environ(), "GODEBUG=fips140="+mode, child+"="+mode)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
			})
		}
		return
	}
	if !fips140.Enabled() {
		t.Fatal("FIPS mode is not active")
	}
	t.Setenv("AWS_REGION", "us-east-1")
	groups := make(chan tls.CurveID, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		groups <- r.TLS.CurveID
		(&route53Fake{t: t}).handle(requestLog{method: r.Method, path: r.URL.Path}, w)
	}))
	defer server.Close()
	provider, err := NewRoute53(context.Background(), Route53Credentials{AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: strings.Repeat("s", 40)}, Options{
		Endpoint: server.URL,
		ConfigureTransport: func(transport *http.Transport) {
			transport.TLSClientConfig.RootCAs = x509.NewCertPool()
			transport.TLSClientConfig.RootCAs.AddCert(server.Certificate())
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Zones(context.Background()); err != nil {
		t.Fatal(err)
	}
	if group := <-groups; group != tls.X25519MLKEM768 {
		t.Fatalf("group=%v", group)
	}
}

func TestRoute53PlaintextRefusalExemptsOnlyInstanceMetadata(t *testing.T) {
	refuse := func(transport *http.Transport) {
		transport.Proxy = func(r *http.Request) (*url.URL, error) {
			if r.URL.Scheme != "https" {
				return nil, errors.New("plaintext refused")
			}
			return nil, nil
		}
	}
	for _, tc := range []struct {
		target           string
		ambient, allowed bool
	}{
		{"http://169.254.169.254/latest/meta-data", true, true},
		{"http://[fd00:ec2::254]/latest/meta-data", true, true},
		{"http://169.254.170.2/v2/credentials", true, true},
		{"http://169.254.170.23/v1/credentials", true, true},
		{"http://169.254.169.254/latest/meta-data", false, false},
		{"http://169.254.169.254:8080/", true, false},
		{"http://169.254.169.254.example.com/", true, false},
		{"http://127.0.0.1/", true, false},
		{"http://route53.amazonaws.com/", true, false},
		{"https://route53.amazonaws.com/", true, true},
	} {
		transport := route53HTTPClient(tc.ambient, refuse).GetTransport()
		_, err := transport.Proxy(httptest.NewRequest("GET", tc.target, nil))
		if (err == nil) != tc.allowed {
			t.Errorf("%s ambient=%v: err=%v", tc.target, tc.ambient, err)
		}
	}
}
