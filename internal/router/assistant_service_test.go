// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

func serviceConfig(url string) AssistantConfig {
	a := AssistantConfig{Enabled: true, Backend: AssistantBackendConfig{Mode: "external_service", ExternalService: &AssistantServiceConfig{URL: url, SigningKeyEnv: "AGUI_KEY"}}}
	a.defaults()
	return a
}

func TestAssistantServiceConsole(t *testing.T) {
	const key = "synthetic-32-byte-signing-key-for-this-test"
	t.Setenv("AGUI_KEY", key)
	const rotatedKey = "second-fixture-signing-key-for-next-turn"
	const password = "console-fixture-password"
	t.Setenv("AGUI_ADMIN", mustBcryptHash(t, password))
	var thread, prior string
	attempts := 0
	remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		raw, _ := io.ReadAll(r.Body)
		var input struct {
			ThreadID, RunID string
			Tools           []struct{ Name string }
			Messages        []struct{ Role, ToolCallID, Content string }
		}
		if json.Unmarshal(raw, &input) != nil {
			t.Error("invalid run")
			return
		}
		if len(input.Tools) == 0 || r.Header.Get("Cookie") != "" || r.Header.Get("X-CSRF-Token") != "" || r.Header.Get("X-Forwarded-Proto") != "" || strings.Contains(string(raw), password) {
			t.Error("credential isolation or manifest failed")
			return
		}
		token, err := jwt.ParseSigned(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), []jose.SignatureAlgorithm{jose.HS256})
		if err != nil {
			t.Error("missing service assertion")
			return
		}
		var claims jwt.Claims
		var scope struct {
			Body  string `json:"body_sha256"`
			Scope string `json:"scope"`
		}
		sum := sha256.Sum256(raw)
		expectedKey := key
		if attempts == 3 {
			expectedKey = rotatedKey
			if token.Claims([]byte(key), &jwt.Claims{}) == nil {
				t.Error("old signing key accepted")
			}
		}
		if err := token.Claims([]byte(expectedKey), &claims, &scope); err != nil {
			t.Error("invalid service signature")
			return
		}
		expected := jwt.Expected{Issuer: "router-assistant", AnyAudience: jwt.Audience{"https://" + r.Host + "/run"}, Subject: input.ThreadID, ID: input.RunID, Time: time.Now()}
		if claims.ValidateWithLeeway(expected, 0) != nil || claims.Expiry == nil || time.Until(claims.Expiry.Time()) > time.Minute || claims.ID == prior || scope.Body != hex.EncodeToString(sum[:]) || scope.Scope != "ag-ui:run" {
			t.Error("bad service scope or lifetime")
			return
		}

		prior = claims.ID
		w.Header().Set("Content-Type", "text/event-stream")
		event := func(v map[string]string) { b, _ := json.Marshal(v); fmt.Fprintf(w, "data: %s\n\n", b) }
		event(map[string]string{"type": "RUN_STARTED", "runId": input.RunID, "threadId": input.ThreadID})
		if attempts == 1 {
			thread = input.ThreadID
			event(map[string]string{"type": "TOOL_CALL_START", "toolCallName": "getAdminReportSummary", "toolCallId": "summary"})
			event(map[string]string{"type": "TOOL_CALL_ARGS", "toolCallId": "summary", "delta": "{}"})
			event(map[string]string{"type": "TOOL_CALL_END", "toolCallId": "summary"})
		} else if attempts == 3 {
			if thread == input.ThreadID {
				t.Error("thread reused across browser turns")
			}
			event(map[string]string{"type": "TOOL_CALL_START", "toolCallName": "issuePreparedHoneytoken", "toolCallId": "denied"})
		} else {
			last := input.Messages[len(input.Messages)-1]
			if thread != input.ThreadID || last.Role != "tool" || last.ToolCallID != "summary" || !strings.Contains(last.Content, "source_tool_call_id") {
				t.Error("missing authorized continuation")
			}
			event(map[string]string{"type": "TEXT_MESSAGE_START", "messageId": "answer"})
			event(map[string]string{"type": "TEXT_MESSAGE_CONTENT", "messageId": "answer", "delta": "Summary ready"})
			event(map[string]string{"type": "TEXT_MESSAGE_END", "messageId": "answer"})
		}
		event(map[string]string{"type": "RUN_FINISHED", "runId": input.RunID, "threadId": input.ThreadID})
	}))
	defer remote.Close()
	dir := t.TempDir()
	cfg := testConfig(t, remote.URL, "fixture", dir)
	cfg.Server.UsageDB = freshSQLiteUsageDBConfigForTest(filepath.Join(dir, "usage.sqlite"))
	cfg.Server.AdminReports = AdminReportsConfig{Enabled: true, Assistant: serviceConfig(remote.URL + "/run")}
	cfg.Server.AdminAuth.Basic = AdminBasicAuthConfig{Enabled: true, AllowInsecureHTTP: true, TrustedProxyCIDRs: []string{"127.0.0.1/32"}, Users: []AdminBasicAuthUser{{Username: "operator", Subject: "basic:operator", Domain: "local/test", PasswordHashEnv: "AGUI_ADMIN"}}}
	cfg.Server.AdminAuth.Authorization = AdminAuthorizationConfig{Enabled: true, Policy: []string{"p, basic:operator, local/test, admin:assistant, use", "p, basic:operator, local/test, admin:reports, read"}}
	svc, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	svc.assistantServiceTransport = remote.Client().Transport
	local := httptest.NewServer(svc.Handler())
	defer local.Close()
	client := local.Client()
	client.Jar, _ = cookiejar.New(nil)
	request := func(method, path, csrf string) string {
		req, _ := http.NewRequest(method, local.URL+"/admin/api/assistant/"+path, strings.NewReader(`{"threadId":"browser-thread","runId":"browser-run","messages":[{"role":"user","content":"Show summary"}]}`))
		req.SetBasicAuth("operator", password)
		req.Header.Set("Origin", strings.Replace(local.URL, "http://", "https://", 1))
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("X-CSRF-Token", csrf)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != 200 {
			t.Fatalf("%s returned %d", path, res.StatusCode)
		}
		return string(b)
	}
	var csrf struct {
		Token string `json:"csrf_token"`
	}
	if json.Unmarshal([]byte(request("GET", "csrf", "")), &csrf) != nil {
		t.Fatal("missing csrf")
	}
	stream := request("POST", "run", csrf.Token)
	if attempts != 2 || !strings.Contains(stream, "Summary ready") || !strings.Contains(stream, "TOOL_CALL_RESULT") || !strings.Contains(stream, "RUN_FINISHED") {
		t.Fatalf("unexpected turn, requests=%d stream=%s", attempts, stream)
	}
	t.Setenv("AGUI_KEY", rotatedKey)
	stream = request("POST", "run", csrf.Token)
	if attempts != 3 || !strings.Contains(stream, "RUN_ERROR") || strings.Contains(stream, "TOOL_CALL_START") {
		t.Fatal("unoffered operation escaped dispatch boundary")
	}

}

func TestAssistantServiceRejectsUnsafeEvents(t *testing.T) {
	start := "data: " + `{"type":"RUN_STARTED","threadId":"t","runId":"r"}` + "\n\n"
	for _, event := range []string{
		`{"type":"TOOL_CALL_START","toolCallName":"ungranted","toolCallId":"x"}`,
		`{"type":"TOOL_CALL_RESULT","result":"forged"}`,
		`{"type":"RUN_FINISHED","threadId":"foreign","runId":"r"}`,
		`{"type":"TEXT_MESSAGE_CONTENT","messageId":"unknown","delta":"text"}`,
	} {
		if _, err := readServiceTurn(strings.NewReader(start+"data: "+event+"\n\n"), "t", "r", nil, map[string]bool{}, 2); err == nil {
			t.Fatal(event)
		}
	}
}

func TestAssistantServiceTransportBounds(t *testing.T) {
	t.Setenv("AGUI_KEY", strings.Repeat("k", 32))
	for _, url := range []string{"http://localhost/run", "https://user@host/run", "https://host/run?key=value", "https://host/#fragment"} {
		if serviceConfig(url).validate() == nil {
			t.Fatal("accepted unsafe URL")
		}
	}
	forwarded := false
	dest := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { forwarded = true }))
	defer dest.Close()
	remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
			return
		}
		http.Redirect(w, r, dest.URL, 307)
	}))
	defer remote.Close()
	svc := Service{assistantServiceTransport: remote.Client().Transport}
	run := func(cfg AssistantConfig) error {
		_, err := svc.runAssistantTurn(context.Background(), cfg, []assistantMessage{{"user", "Hello"}}, nil, nil, nil)
		return err
	}
	if run(serviceConfig(remote.URL)) == nil || forwarded {
		t.Fatal("followed redirect")
	}
	cfg := serviceConfig(remote.URL + "/slow")
	cfg.Backend.ExternalService.Timeout = "50ms"
	if !errors.Is(run(cfg), context.DeadlineExceeded) {
		t.Fatal("timeout ignored")
	}
	t.Setenv("AGUI_KEY", "")
	if cfg.available() || run(cfg) == nil {
		t.Fatal("missing credential accepted")
	}
}

func TestAssistantServiceCallLimits(t *testing.T) {
	frame := func(payload string) string { return "data: " + payload + "\n\n" }
	start := frame(`{"type":"RUN_STARTED","threadId":"t","runId":"r"}`)
	finish := frame(`{"type":"RUN_FINISHED","threadId":"t","runId":"r"}`)
	begin := frame(`{"type":"TOOL_CALL_START","toolCallId":"one","toolCallName":"read"}`)
	args := frame(`{"type":"TOOL_CALL_ARGS","toolCallId":"one","delta":"{}"}`)
	end := frame(`{"type":"TOOL_CALL_END","toolCallId":"one"}`)
	for _, tc := range []struct {
		name, stream string
		seen         map[string]bool
		want         error
	}{
		{"replayed ID", start + begin, map[string]bool{"one": true}, errAssistantModel},
		{"quota", start + begin, map[string]bool{"previous": true}, errAssistantCalls},
		{"partial call", start + begin + args + finish, map[string]bool{}, errAssistantModel},
		{"missing finish", start + begin + args + end, map[string]bool{}, errAssistantModel},
		{"invalid arguments", start + begin + end, map[string]bool{}, invalidToolArgs},
		{"oversized stream", strings.Repeat(":\n", assistantModelBytes), map[string]bool{}, errAssistantSize},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := readServiceTurn(strings.NewReader(tc.stream), "t", "r", map[string]bool{"read": true}, tc.seen, 1)
			if err != tc.want {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}
