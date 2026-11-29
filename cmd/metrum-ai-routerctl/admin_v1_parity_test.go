// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestOnlineCommandsUseAdminV1WithoutDatabaseCredentials(t *testing.T) {
	const token = "rtr_admin_test_only_parity_key"
	var requests []string
	var revisionReads int
	discoveryStatus := http.StatusOK
	allowed := map[string]bool{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		if key == "GET /admin/v1/config/status" {
			revisionReads++
			if discoveryStatus != http.StatusOK {
				w.WriteHeader(discoveryStatus)
				return
			}
			if r.Header.Get("Authorization") != "Bearer "+token {
				t.Error("revision discovery lacked admin authentication")
			}
			w.Header().Set("ETag", "\"rev-7\"")
			w.Write([]byte(`{"revision":7}`))
			return
		}
		if !allowed[key] {
			http.Error(w, "unexpected route", http.StatusNotFound)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			t.Errorf("Authorization = %q, want admin bearer credential", got)
		}
		if r.Method != http.MethodGet && !strings.Contains(r.URL.Path, "policy-sets") && r.Header.Get("If-Match") != `"rev-7"` {
			t.Errorf("%s missing discovered revision", key)
		}
		requests = append(requests, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if key == "DELETE /admin/v1/callers/alice" && r.Header.Get("Idempotency-Key") != "retire-alice" {
			t.Error("missing caller delete idempotency key")
		}
		if key == "PATCH /admin/v1/callers/alice" {
			var patch struct{ Rate struct{ Remove []string } }
			if err := json.NewDecoder(r.Body).Decode(&patch); err != nil || len(patch.Rate.Remove) != 1 || patch.Rate.Remove[0] != "tpm" {
				t.Error("CLI lost explicit removal")
			}
			_, _ = w.Write([]byte(`{"caller_id":"alice","revision":8,"removed_rate_limits":["tpm"]}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	dir := t.TempDir()
	binary := filepath.Join(dir, "metrum-ai-routerctl")
	if output, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build routerctl: %v: %s", err, output)
	}
	yamlPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(yamlPath, []byte("state_path: state.json\nproviders: {}\nmodels: {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	policyPath := filepath.Join(dir, "policy.json")
	if err := os.WriteFile(policyPath, []byte(`{"policy_set":{"name":"demo"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	patchPath := filepath.Join(dir, "caller.json")
	if err := os.WriteFile(patchPath, []byte(`{"rate":{"rpm":10,"remove":["tpm"]}}`), 0600); err != nil {
		t.Fatal(err)
	}
	commands := [][]string{
		{"callers", "delete", "--router-url", server.URL, "--idempotency-key", "retire-alice", "alice"},
		{"admin-resource", "GET", "--router-url", server.URL, "--path", "/admin/v1/projects/demo/memberships"},
		{"admin-resource", "POST", "--router-url", server.URL, "--path", "/admin/v1/projects/demo/memberships", "--body", `{"user_id":"alice"}`},
		{"admin-resource", "DELETE", "--router-url", server.URL, "--path", "/admin/v1/projects/demo/memberships/alice"},
		{"callers", "update", "--router-url", server.URL, "--file", patchPath, "alice"},
		{"config", "diff", "--api", "--router-url", server.URL},
		{"config", "import", "--router-url", server.URL, "--yaml", yamlPath, "--name", "demo"},
		{"config", "export", "--router-url", server.URL},
		{"config", "activate", "--router-url", server.URL, "--set-id", "set-1"},
		{"config", "rollback", "--router-url", server.URL, "--set-id", "set-1"},
		{"groups", "list", "--router-url", server.URL},
		{"groups", "show", "--router-url", server.URL, "default"},
		{"groups", "put", "--router-url", server.URL, "--strategy", "static", "--target", "openai/model", "default"},
		{"groups", "delete", "--router-url", server.URL, "default"},
		{"groups", "history", "--router-url", server.URL, "default"},
		{"groups", "set-targets", "--router-url", server.URL, "--target", "openai/model", "default"},
		{"groups", "add-target", "--router-url", server.URL, "--target", "openai/model", "default"},
		{"groups", "remove-target", "--router-url", server.URL, "--target", "openai/model", "default"},
		{"groups", "rollback", "--router-url", server.URL, "default"},
		{"groups", "shadow", "start", "--router-url", server.URL, "--target", "openai/model", "default"},
		{"groups", "shadow", "status", "--router-url", server.URL, "default"},
		{"groups", "shadow", "promote", "--router-url", server.URL, "default"},
		{"groups", "shadow", "stop", "--router-url", server.URL, "default"},
		{"reports", "cfo", "--router-url", server.URL},
		{"reports", "cfo", "--router-url", server.URL, "--format", "csv"},
		{"reports", "cfo", "--router-url", server.URL, "--format", "markdown"},
	}
	want := []string{
		"DELETE /admin/v1/callers/alice",
		"GET /admin/v1/projects/demo/memberships", "POST /admin/v1/projects/demo/memberships", "DELETE /admin/v1/projects/demo/memberships/alice",
		"PATCH /admin/v1/callers/alice",
		"GET /admin/v1/config/diff", "POST /admin/v1/config/sets", "GET /admin/v1/config/sets/active",
		"POST /admin/v1/config/sets/set-1/activate", "POST /admin/v1/config/rollback",
		"GET /admin/v1/config/groups", "GET /admin/v1/config/groups/default",
		"PUT /admin/v1/config/groups/default", "DELETE /admin/v1/config/groups/default",
		"GET /admin/v1/config/groups/default/history", "PUT /admin/v1/config/groups/default/targets",
		"POST /admin/v1/config/groups/default/targets", "DELETE /admin/v1/config/groups/default/targets/openai/model",
		"POST /admin/v1/config/groups/default/rollback", "POST /admin/v1/config/groups/default/shadow",
		"GET /admin/v1/config/groups/default/shadow", "POST /admin/v1/config/groups/default/shadow/promote",
		"DELETE /admin/v1/config/groups/default/shadow", "GET /admin/v1/reports/cfo",
		"GET /admin/v1/reports/cfo/export.csv", "GET /admin/v1/reports/cfo/export.md",
	}
	commands = append(commands,
		[]string{"admin-resource", "POST", "--router-url", server.URL, "--path", "/admin/v1/containment", "--body", `{"caller_id":"caller-1","action":"suspend","reason":"test"}`},
		[]string{"contain", "--router-url", server.URL, "--caller-id", "caller-1", "--reason", "test"},
		[]string{"release", "--router-url", server.URL, "--caller-id", "caller-1", "--reason", "test"},
		[]string{"policies", "list", "--router-url", server.URL},
		[]string{"policies", "get", "--router-url", server.URL, "--set-id", "set-1"},
		[]string{"policies", "draft", "--router-url", server.URL, "--file", policyPath, "--if-match", `"rev-1"`},
		[]string{"policies", "validate", "--router-url", server.URL, "--set-id", "set-1"},
		[]string{"policies", "diff", "--router-url", server.URL, "--set-id", "set-1", "--against", "base"},
		[]string{"policies", "activate", "--router-url", server.URL, "--set-id", "set-1", "--if-match", `"rev-1"`},
		[]string{"policies", "rollback", "--router-url", server.URL, "--set-id", "set-1", "--if-match", `"rev-1"`},
		[]string{"policies", "replace", "--router-url", server.URL, "--set-id", "set-1", "--file", policyPath, "--if-match", `"rev-1"`},
		[]string{"policies", "delete", "--router-url", server.URL, "--set-id", "set-1", "--if-match", `"rev-1"`},
	)
	want = append(want,
		"POST /admin/v1/containment", "POST /admin/v1/containment", "POST /admin/v1/containment",
		"GET /admin/v1/policy-sets", "GET /admin/v1/policy-sets/set-1", "POST /admin/v1/policy-sets",
		"POST /admin/v1/policy-sets/set-1/validate", "GET /admin/v1/policy-sets/set-1/diff",
		"POST /admin/v1/policy-sets/set-1/activate", "POST /admin/v1/policy-sets/set-1/rollback",
		"PUT /admin/v1/policy-sets/set-1", "DELETE /admin/v1/policy-sets/set-1",
	)
	for _, route := range want {
		allowed[route] = true
	}
	unknown, err := server.Client().Get(server.URL + "/admin/v1/config/groups/default/history/extra")
	if err != nil {
		t.Fatal(err)
	}
	unknown.Body.Close()
	if unknown.StatusCode != http.StatusNotFound {
		t.Fatalf("stub accepted an extra path segment: status=%d", unknown.StatusCode)
	}
	for _, args := range commands {
		cmd := exec.Command(binary, args...)
		cmd.Dir = dir
		cmd.Env = envWithoutDatabaseCredentials(token)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		output, err := cmd.Output()
		if err != nil {
			t.Fatalf("routerctl %v: %v", args, err)
		}
		if args[0] == "callers" && args[1] == "update" {
			var receipt struct {
				Removed []string `json:"removed_rate_limits"`
			}
			if json.Unmarshal(output, &receipt) != nil || len(receipt.Removed) != 1 || receipt.Removed[0] != "tpm" {
				t.Fatal("removed rate limit missing from CLI output")
			}
		}
		if bytes.Contains(output, []byte(token)) || strings.Contains(stderr.String(), token) {
			t.Fatalf("routerctl %v leaked admin credential", args)
		}
	}
	for _, status := range []int{http.StatusForbidden, http.StatusServiceUnavailable} {
		discoveryStatus = status
		before := len(requests)
		cmd := exec.Command(binary, "release", "--router-url", server.URL, "--caller-id", "caller-1", "--reason", "test")
		cmd.Env = envWithoutDatabaseCredentials(token)
		if output, err := cmd.CombinedOutput(); err == nil || strings.Contains(string(output), token) {
			t.Fatalf("discovery failure status=%d err=%v", status, err)
		}
		if len(requests) != before {
			t.Fatal("mutation sent after failed revision discovery")
		}
	}

	if revisionReads == 0 {
		t.Fatal("revision-guarded commands did not discover the current ETag")
	}
	if len(requests) != len(want) {
		t.Fatalf("got %d online requests, want %d: %v", len(requests), len(want), requests)
	}
	for i := range want {
		if requests[i] != want[i] {
			t.Errorf("request %d = %q, want %q", i, requests[i], want[i])
		}
	}
	requestCount := len(requests)
	offline := exec.Command(binary, "config", "export", "--offline", "--db", filepath.Join(dir, "offline.sqlite"), "--set-id", "missing", "--router-url", server.URL)
	offline.Dir = dir
	offline.Env = envWithoutDatabaseCredentials(token)
	if output, err := offline.CombinedOutput(); err == nil {
		t.Fatalf("offline export unexpectedly succeeded: %s", output)
	}
	if len(requests) != requestCount {
		t.Fatalf("offline export made an API request: %v", requests[requestCount:])
	}
}

func envWithoutDatabaseCredentials(token string) []string {
	env := make([]string, 0, len(os.Environ())+2)
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(item, "=")
		upper := strings.ToUpper(key)
		if strings.Contains(upper, "DSN") || strings.Contains(upper, "DATABASE_URL") || strings.Contains(upper, "DB_PASSWORD") {
			continue
		}
		env = append(env, item)
	}
	return append(env, "ROUTER_ADMIN_KEY="+token, "ROUTER_URL=")
}
