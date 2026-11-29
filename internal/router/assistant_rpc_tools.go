// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"
)

// One listener and credential belong to one authenticated run. The callback
// closes over its principal, domain and audit policy.
type assistantRPCTools struct {
	socket, token string
	names         []string
	ready         chan error
	server        *http.Server
}

func startAssistantRPCTools(ctx context.Context, dir string, run assistantPiRun, call func(string, json.RawMessage) (any, error)) (*assistantRPCTools, error) {
	t := &assistantRPCTools{socket: filepath.Join(dir, "rpc.sock"), ready: make(chan error, 1)}
	allowed := make(map[string]bool, len(run.Tools))
	for _, tool := range run.Tools {
		fn, _ := tool["function"].(map[string]any)
		name, _ := fn["name"].(string)
		if name == "" || allowed[name] {
			return nil, errPiProtocol
		}
		allowed[name] = true
		t.names = append(t.names, name)
	}
	sort.Strings(t.names)
	var credential [32]byte
	rand.Read(credential[:])
	t.token = base64.RawURLEncoding.EncodeToString(credential[:])
	l, err := net.Listen("unix", t.socket)
	if err != nil {
		return nil, errPiUnavailable
	}
	if err := os.Chmod(t.socket, 0600); err != nil {
		l.Close()
		return nil, errPiUnavailable
	}

	var mu sync.Mutex
	var attempted, acknowledged bool
	count := 0
	handler := func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+t.token)) != 1 {
			http.NotFound(w, r)
			return
		}
		decode := func(v any) bool {
			d := json.NewDecoder(http.MaxBytesReader(w, r.Body, assistantModelBytes))
			d.DisallowUnknownFields()
			return d.Decode(v) == nil && d.Decode(&struct{}{}) == io.EOF
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/tools":
			writeJSON(w, 200, run.Tools)
		case r.Method == "POST" && r.URL.Path == "/ready":
			var req struct {
				Tools []string `json:"tools"`
			}
			if !decode(&req) {
				http.Error(w, "invalid handshake", 400)
				return
			}
			sort.Strings(req.Tools)
			mu.Lock()
			defer mu.Unlock()
			if attempted {
				http.Error(w, "duplicate handshake", 409)
				return
			}
			attempted = true
			if !slices.Equal(req.Tools, t.names) {
				t.ready <- errPiProtocol
				http.Error(w, "unexpected tools", 403)
				return
			}
			acknowledged = true
			t.ready <- nil
			w.WriteHeader(204)
		case r.Method == "POST" && r.URL.Path == "/call":
			var req struct {
				Name string          `json:"name"`
				Args json.RawMessage `json:"arguments"`
			}
			if !decode(&req) {
				http.Error(w, "invalid tool request", 400)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if !acknowledged || count >= run.MaxToolCalls {
				name := req.Name
				if !allowed[name] {
					name = "unknown"
				}
				slog.Warn("assistant_tool_failed", "tool", name, "class", unavailableTool.Class)
				writeJSON(w, 200, map[string]any{"error": unavailableTool})
				return
			}
			count++
			// Keep callbacks serialized while they publish events and update audit state.
			var buf bytes.Buffer
			if err := assistantPiToolResult(&buf, "rpc", req.Name, req.Args, allowed[req.Name], call); err != nil {
				writeJSON(w, 200, map[string]any{"error": internalToolError})
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(buf.Bytes())
		default:
			http.NotFound(w, r)
		}
	}
	t.server = &http.Server{Handler: http.HandlerFunc(handler), BaseContext: func(net.Listener) context.Context { return ctx }, ReadHeaderTimeout: 3 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 8192}
	go t.server.Serve(l)
	return t, nil
}
