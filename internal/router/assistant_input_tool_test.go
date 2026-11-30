// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestAssistantInputToolMounted(t *testing.T) {
	s, _ := newMountedConsoleFixture(t)
	reg, err := AdminV1DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/agent/default/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.SetBasicAuth("other", "fixture")
	sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
	if !ok {
		t.Fatal("fixture authorization")
	}
	allowed := s.assistantInputOperations(r, sub, reg)
	if !reflect.DeepEqual(allowed, []string{"updateCallerQuota"}) {
		t.Fatalf("unexpected operations %v", allowed)
	}
	definition, err := json.Marshal(assistantInputDefinition(allowed))
	if err != nil || strings.Contains(string(definition), "issueCaller") || strings.Contains(string(definition), "putProvider") {
		t.Fatal("tool instructions included unauthorized operations")
	}
	args := json.RawMessage(`{"operation":"updateCallerQuota","params":{"id":"alice"},"fields":["quota.day.requests"]}`)
	ctx, cancel := context.WithTimeout(r.Context(), 7*time.Second)
	defer cancel()
	events := 0
	result, err := s.assistantRequestInput(r.WithContext(ctx), sub, allowed, args, func(kind string, fields map[string]any) {
		events++
		value, ok := fields["value"].(map[string]string)
		if kind != "CUSTOM" || len(fields) != 2 || fields["name"] != "request_input" || !ok || len(value) != 1 || value["form_id"] == "" {
			t.Fatal("event exposed more than the issued reference")
		}
	})
	if err != nil || ctx.Err() != nil || events != 1 || !reflect.DeepEqual(result, map[string]string{"status": "expired"}) {
		t.Fatalf("continuation %v, %v, %d events", result, err, events)
	}
	// The actual browser submission may contain operator values. Only its
	// terminal state can cross back into the model callback.
	result, err = s.assistantRequestInput(r, sub, allowed, args, func(_ string, fields map[string]any) {
		id := fields["value"].(map[string]string)["form_id"]
		login := httptest.NewRecorder()
		csrf := r.Clone(r.Context())
		csrf.Method = "GET"
		csrf.URL.Path = "/admin/api/assistant/csrf"
		s.Handler().ServeHTTP(login, csrf)
		body, _ := json.Marshal(map[string]any{"form_id": id, "values": map[string]int{"quota.day.requests": 743}})
		post := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/forms/submit", strings.NewReader(string(body)))
		post.SetBasicAuth("other", "fixture")
		post.RemoteAddr = r.RemoteAddr
		post.Header.Set("Origin", "http://localhost")
		for _, cookie := range login.Result().Cookies() {
			post.AddCookie(cookie)
			if cookie.Name == adminReportsCSRFCookie {
				post.Header.Set("X-CSRF-Token", cookie.Value)
			}
		}
		reply := httptest.NewRecorder()
		s.Handler().ServeHTTP(reply, post)
		if reply.Code != 200 {
			t.Fatalf("browser submit HTTP %d", reply.Code)
		}
	})
	if err != nil || !reflect.DeepEqual(result, map[string]string{"status": "submitted"}) {
		t.Fatalf("submit continuation: %v", err)
	}
	for _, bad := range []string{
		`{"operation":"updateCaller","params":{"id":"alice"},"fields":["labels"]}`,
		`{"operation":"updateCallerQuota","params":{"id":"alice"},"fields":["quota.day.requests"],"values":{"quota.day.requests":9}}`,
		`{"operation":"updateCallerQuota","params":{"id":"alice"},"fields":["quota.day.requests"],"suggestions":{"other":"unexpected"}}`,
	} {
		if _, err := s.assistantRequestInput(r, sub, allowed, json.RawMessage(bad), func(string, map[string]any) { t.Fatal("opened rejected form") }); err == nil {
			t.Fatal("accepted rejected input")
		}
	}
	r.Header.Set("X-API-Key", "synthetic")
	if len(s.assistantInputOperations(r, sub, reg)) != 0 {
		t.Fatal("exposed tool outside trusted session")
	}
}

func TestAssistantInputToolWait(t *testing.T) {
	for _, terminal := range []string{"submitted", "cancelled", "expired", "unrecognized"} {
		calls := 0
		result, err := waitAssistantInput(context.Background(), time.Millisecond, func() (string, error) {
			calls++
			if calls == 1 {
				return "", nil
			}
			return terminal, nil
		})
		if terminal == "unrecognized" {
			if err == nil || result != nil {
				t.Fatal("unexpected lifecycle value disclosed")
			}
		} else if err != nil || !reflect.DeepEqual(result, map[string]string{"status": terminal}) {
			t.Fatalf("terminal %q: %v", terminal, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	_, err := waitAssistantInput(ctx, time.Hour, func() (string, error) { cancel(); return "", nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestAssistantInputToolExpiryBudget(t *testing.T) {
	now := time.Now()
	end, err := assistantInputExpiry(context.Background(), now)
	if err != nil || end.Sub(now) != 5*time.Minute {
		t.Fatal("missing durable upper bound")
	}
	ctx, cancel := context.WithDeadline(context.Background(), now.Add(time.Second))
	defer cancel()
	if _, err := assistantInputExpiry(ctx, now); err == nil {
		t.Fatal("opened form without continuation budget")
	}
}
