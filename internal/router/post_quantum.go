// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"crypto/tls"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"sync"
)

type tlsHandshakes struct {
	mu     sync.Mutex
	counts map[[2]string]uint64
	latest map[string]string
}

func (h *tlsHandshakes) observe(path string, state tls.ConnectionState) {
	if h == nil {
		return
	}
	if !knownTLSPath(path) {
		path = "other"
	}
	group := "other"
	switch state.CurveID {
	case 0:
		group = "none"
	case tls.MLKEM1024, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024, tls.X25519MLKEM768, tls.X25519, tls.CurveP256, tls.CurveP384, tls.CurveP521:
		group = state.CurveID.String()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.counts == nil {
		h.counts = make(map[[2]string]uint64)
		h.latest = make(map[string]string)
	}
	h.counts[[2]string{path, group}]++
	h.latest[path] = group
}

func (h *tlsHandshakes) groups() map[string]string {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Clone(h.latest)
}

func (h *tlsHandshakes) writeMetrics(w io.Writer) {
	if h == nil {
		return
	}
	h.mu.Lock()
	counts := maps.Clone(h.counts)
	h.mu.Unlock()
	if len(counts) == 0 {
		return
	}
	fmt.Fprintln(w, "# TYPE router_tls_handshakes_total counter")
	for pair, n := range counts {
		fmt.Fprintf(w, "router_tls_handshakes_total{path=%q,group=%q} %d\n", pair[0], pair[1], n)
	}
}

// TLSConnState counts each completed handshake once, including a connection
// closed by its peer before an HTTP request. Entries live only while connected.
func (s *Service) TLSConnState(path string) func(net.Conn, http.ConnState) {
	var seen sync.Map
	return func(conn net.Conn, state http.ConnState) {
		c, ok := conn.(*tls.Conn)
		if !ok || state == http.StateNew {
			return
		}
		if state == http.StateClosed || state == http.StateHijacked {
			defer seen.Delete(conn)
		}
		if _, ok := seen.Load(conn); ok {
			return
		}
		cs := c.ConnectionState()
		if cs.HandshakeComplete {
			seen.Store(conn, true)
			s.handshakes.observe(path, cs)
		}
	}
}

// AdminTLSObservation connects the admin listener to the service metrics and
// gives its certificate manager the outbound ACME and DNS policies.
func (s *Service) AdminTLSObservation() AdminPlaneOption {
	return func(p *AdminPlane) {
		p.connState = s.TLSConnState(tlsPathAdmin)
		p.managerOptions = append(p.managerOptions, s.outboundTLS.managerOption())
	}
}

// An active transport survives config reload until restart. Enforce HTTPS even
// if a later configuration introduces a plaintext destination.
type providerTLSTransport struct {
	*http.Transport
	required bool
}

func (t *providerTLSTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.required && req.URL.Scheme != "https" {
		return nil, fmt.Errorf("upstream post_quantum required needs HTTPS")
	}
	return t.Transport.RoundTrip(req)
}

func observeOutboundTLS(cfg *tls.Config, h *tlsHandshakes, path string) {
	verify := cfg.VerifyConnection
	cfg.VerifyConnection = func(state tls.ConnectionState) error {
		if verify != nil {
			if err := verify(state); err != nil {
				return err
			}
		}
		h.observe(path, state)
		return nil
	}
}
