// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestAssistantRPCToolsScopeAndParity(t *testing.T) {
	// Use a short socket path even when the test runner has a long TMPDIR.
	dir, err := os.MkdirTemp("", "rt-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	allowedCalls := 0
	run := assistantPiRun{MaxToolCalls: 3, Tools: assistantReadToolDefinitions()}
	endpoint, err := startAssistantRPCTools(t.Context(), dir, run, func(name string, args json.RawMessage) (any, error) {
		allowedCalls++
		if name != "chart_metrics" {
			t.Fatalf("unexpected callback %s", name)
		}
		return map[string]string{"result": "ok"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer endpoint.server.Close()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", endpoint.socket)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	send := func(path, token, body string, status int) string {
		t.Helper()
		method := "POST"
		if path == "/tools" {
			method = "GET"
		}
		r, err := http.NewRequestWithContext(t.Context(), method, "http://router"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+token)
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != status {
			t.Fatalf("%s status %d err %v", path, res.StatusCode, err)
		}
		return string(b)
	}
	send("/tools", "unrelated", "", 404)
	if !strings.Contains(send("/tools", endpoint.token, "", 200), "chart_metrics") {
		t.Fatal("missing scoped tool definition")
	}
	handshake, _ := json.Marshal(map[string]any{"tools": endpoint.names})
	if !strings.Contains(send("/call", endpoint.token, `{"name":"chart_metrics","arguments":{}}`, 200), "unavailable") {
		t.Fatal("call admitted before handshake")
	}
	send("/ready", endpoint.token, string(handshake), 204)
	if err := <-endpoint.ready; err != nil {
		t.Fatal(err)
	}
	send("/ready", endpoint.token, string(handshake), 409)
	if !strings.Contains(send("/call", endpoint.token, `{"name":"unknown","arguments":{}}`, 200), "forbidden") {
		t.Fatal("unknown tool accepted")
	}
	if !strings.Contains(send("/call", endpoint.token, `{"name":"chart_metrics","arguments":null}`, 200), "invalid-arguments") {
		t.Fatal("invalid arguments accepted")
	}
	if !strings.Contains(send("/call", endpoint.token, `{"name":"chart_metrics","arguments":{}}`, 200), `"result":"ok"`) {
		t.Fatal("valid tool did not return data")
	}
	if allowedCalls != 1 {
		t.Fatalf("%d callbacks", allowedCalls)
	}
}
