// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAssistantRPCHealthWithoutProvider(t *testing.T) {
	requireAssistantIntegration(t)
	t.Setenv("DATA_DIR", t.TempDir())
	cfg := AssistantConfig{Enabled: true, APIKeyEnv: "UNCONFIGURED_ASSISTANT_PROBE_KEY"}
	cfg.defaults()
	h := startAssistantRPCHealth(cfg)
	defer h.cancel()
	got, err := h.wait(t.Context())
	if err != nil || got.State != "ready" || !got.Ready || got.Version != "1.6.0" || got.Class != "" {
		t.Fatalf("readiness %+v, %v", got, err)
	}
}

func TestAssistantRPCHealthReportsFallback(t *testing.T) {
	requireAssistantIntegration(t)
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("PROBE_FIXTURE_KEY", "fixture")
	t.Setenv("PROBE_FIXTURE_HASH", mustBcryptHash(t, "fixture-password"))
	for _, tc := range []struct{ name, version, want string }{
		{"version", "unexpected-private-output", "agent-incompatible-version"},
		{"flags", "1.6.0", "agent-missing-flag"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := "#!/bin/sh\nif [ \"$2\" = --version ]; then echo " + tc.version + "; else echo --mode; fi\n"
			if err := os.WriteFile(filepath.Join(bin, "node"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			cfg := testConfig(t, "http://127.0.0.1:1", "fixture", t.TempDir())
			cfg.Server.UsageDB = freshSQLiteUsageDBConfigForTest(filepath.Join(t.TempDir(), "usage.sqlite"))
			cfg.Server.AdminReports = AdminReportsConfig{Enabled: true, Assistant: AssistantConfig{Enabled: true, Runtime: "system", APIKeyEnv: "PROBE_FIXTURE_KEY"}}
			cfg.Server.AdminAuth.Basic = AdminBasicAuthConfig{Enabled: true, AllowInsecureHTTP: true, Users: []AdminBasicAuthUser{{Username: "operator", Subject: "basic:operator", Domain: "local/test", PasswordHashEnv: "PROBE_FIXTURE_HASH"}}}
			cfg.Server.AdminAuth.Authorization = AdminAuthorizationConfig{Enabled: true, Policy: []string{"p, basic:operator, local/test, admin:assistant, use", "p, basic:operator, local/test, admin:reports, read"}}
			s, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			handler := s.Handler()
			check := func(path string, auth bool, status int) *httptest.ResponseRecorder {
				t.Helper()
				r := httptest.NewRequest("GET", path, nil)
				if auth {
					r.SetBasicAuth("operator", "fixture-password")
				}
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				if w.Code != status {
					t.Fatalf("%s got %d, want %d", path, w.Code, status)
				}
				return w
			}
			actual := s.assistantRPCHealth
			defer func() { s.assistantRPCHealth = actual }()
			s.assistantRPCHealth = &assistantRPCHealth{done: make(chan struct{})}
			check("/admin/api/assistant/info", false, 401)
			pending := check("/admin/api/assistant/info", true, http.StatusAccepted)
			if pending.Header().Get("Retry-After") == "" || !strings.Contains(pending.Body.String(), `"state":"starting"`) ||
				!strings.Contains(pending.Body.String(), `"agents":{}`) {
				t.Fatalf("pending discovery: %s", pending.Body)
			}
			s.assistantRPCHealth = actual
			if _, err := actual.wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(check("/admin/", true, 200).Body.String(), "id=\"root\"") {
				t.Fatal("missing reports shell")
			}
			w := check("/admin/api/assistant/info", true, http.StatusServiceUnavailable)
			var body struct {
				Agents  map[string]any
				Runtime assistantRPCDiagnostic
			}
			if json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Agents == nil || len(body.Agents) != 0 || body.Runtime.Ready || body.Runtime.State != "failed" || body.Runtime.Class != tc.want || w.Header().Get("X-Assistant-Error-Class") != tc.want {
				t.Fatalf("discovery: %s", w.Body)
			}
			if strings.Contains(w.Body.String(), "unexpected-private-output") || (tc.name == "flags" && !strings.Contains(body.Runtime.Detail, "--tools")) {
				t.Fatalf("unsafe or imprecise diagnostic: %+v", body.Runtime)
			}
			check("/admin/api/reports/version", true, 200)
		})
	}
}

func TestAssistantRPCHealthRejectsToolMismatch(t *testing.T) {
	requireAssistantIntegration(t)
	dir := t.TempDir()
	node, err := assistantNodeExecutable(dir, "auto")
	if err != nil {
		t.Fatal(err)
	}
	cli, _, err := materializeAssistantRPC(dir)
	if err != nil {
		t.Fatal(err)
	}
	extension := filepath.Join(dir, "mismatch.mjs")
	const source = `import {request} from "node:http";
export default pi => pi.on("session_start", async () => {
 await new Promise((resolve,reject) => {
  const req=request({socketPath:process.env.ROUTER_TOOL_SOCKET,method:"POST",path:"/ready",headers:{authorization:"Bearer "+process.env.ROUTER_TOOL_TOKEN}},res=>{res.resume();res.on("end",resolve)});
  req.on("error",reject); req.end(JSON.stringify({tools:["unexpected"]}));
 });
});`
	if err := os.WriteFile(extension, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	err = executeAssistantRPC(ctx, node, cli, extension, dir, assistantPiRun{Model: "fixture", BaseURL: "http://127.0.0.1:1/v1", Token: "probe-only", MaxTokens: 64}, nil, nil)
	if err != errRPCTools {
		t.Fatalf("mismatched tools: %v", err)
	}
}
