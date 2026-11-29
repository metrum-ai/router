// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestMountedTrainingOutcomeForm(t *testing.T) {
	enc := testContentCaptureEncryption(t)
	s, _ := newMountedConsoleFixtureWithConfig(t, func(cfg string) string {
		cfg = strings.Replace(cfg, "    path_prefix: /admin", "    security: {enabled: true}\n    path_prefix: /admin", 1)
		return strings.Replace(cfg, "  identifiers:", `        - "p, basic:admin, *, content:training, label"
  identifiers:`, 1)
	})
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	login := func(user string) adminAuthSubject {
		r.SetBasicAuth(user, "fixture")
		sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
		if !ok {
			t.Fatal("login")
		}
		return sub
	}
	const secret = "private capture sentinel"
	ciphertext, nonce, err := encryptContentCaptureValue(s.contentCaptureKeys, enc.LocalKeyID, secret)
	if err != nil {
		t.Fatal(err)
	}
	capture := contentCaptureRecord{RequestID: "sample-request", Scope: contentCaptureScopeRequest, Encrypted: true, EncryptionLocalKeyID: enc.LocalKeyID, EncryptionNonce: nonce, ContentText: ciphertext, RetentionUntil: formatUsageTime(time.Now().Add(time.Hour))}
	if err := s.usage.db.Create(&capture).Error; err != nil {
		t.Fatal(err)
	}
	in := assistantInputRequest{Operation: "labelTrainingOutcome", Params: map[string]string{"request_id": capture.RequestID}, Fields: []string{"task_hash", "task_success", "schema_valid", "quality"}}
	if _, err := s.openAssistantInputForm(r, login("other"), in); err == nil {
		t.Fatal("unauthorized form")
	}
	sub := login("admin")
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]any{"task_hash": strings.Repeat("a", 64), "task_success": true, "schema_valid": false, "quality": 0.5}
	post := func(user, path string, body any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		return mountedInputDevice(t, s, user, "POST", path, string(b), true)
	}
	proposal := func(id string) string {
		values["expected_calls"] = []string{"free text"}
		if w := post("admin", "forms/submit", map[string]any{"form_id": id, "values": values}); w.Code != 422 {
			t.Fatalf("unbounded field HTTP %d", w.Code)
		}
		delete(values, "expected_calls")
		w := post("admin", "forms/submit", map[string]any{"form_id": id, "values": values})
		var reply struct{ Proposal consoleWriteProposal }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Proposal.ID == "" || strings.Contains(w.Body.String(), secret) || strings.Contains(w.Body.String(), ciphertext) {
			t.Fatalf("proposal HTTP %d", w.Code)
		}
		return reply.Proposal.ID
	}
	open := func() string {
		id, err := s.openAssistantInputForm(r, sub, in)
		if err != nil {
			t.Fatal(err)
		}
		return proposal(id)
	}
	stale := open()
	if err := s.usage.db.Model(&capture).Update("deletion_requested", true).Error; err != nil {
		t.Fatal(err)
	}
	apply := func(user, id string) *httptest.ResponseRecorder {
		return post(user, "apply", map[string]string{"proposal_id": id, "confirmation": ""})
	}
	if w := apply("admin", stale); w.Code != 403 {
		t.Fatalf("withdrawn consent HTTP %d", w.Code)
	}
	if _, err := s.openAssistantInputForm(r, sub, in); err == nil {
		t.Fatal("opened withdrawn capture")
	}
	if err := s.usage.db.Model(&capture).Update("deletion_requested", false).Error; err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(in)
	var first string
	result, err := s.assistantRequestInput(r, sub, s.assistantInputOperations(r, sub, reg), args, func(_ string, fields map[string]any) {
		first = proposal(fields["value"].(map[string]string)["form_id"])
	})
	if err != nil || !reflect.DeepEqual(result, map[string]string{"status": "submitted"}) {
		t.Fatalf("model result %v error %v", result, err)
	}
	second := open()
	if w := apply("other", first); w.Code != 404 && w.Code != 403 {
		t.Fatalf("other actor HTTP %d", w.Code)
	}
	type outcome struct {
		id string
		w  *httptest.ResponseRecorder
	}
	results := make(chan outcome, 2)
	for _, id := range []string{first, second} {
		go func() { results <- outcome{id, apply("admin", id)} }()
	}
	statuses := map[int]int{}
	for range 2 {
		out := <-results
		statuses[out.w.Code]++
		if out.w.Body.Len() != 0 {
			t.Fatal("apply returned body")
		}
		if out.w.Code == 201 {
			w := apply("admin", out.id)
			if w.Code != 201 || w.Body.Len() != 0 {
				t.Fatalf("replay HTTP %d", w.Code)
			}
		}
	}
	if statuses[201] != 1 || statuses[409] != 1 {
		t.Fatalf("competing approvals %v", statuses)
	}
	var labels []contentCaptureRecord
	if err := s.usage.db.Where("scope = ?", "training_outcome_v1").Find(&labels).Error; err != nil || len(labels) != 1 {
		t.Fatalf("labels %d, error %v", len(labels), err)
	}
	label := labels[0]
	plain := testContentCapturePlaintext(t, label.ContentText, label.EncryptionNonce, label.EncryptionLocalKeyID)
	if !strings.Contains(plain, strings.Repeat("a", 64)) || strings.Contains(plain, secret) {
		t.Fatal("encrypted outcome payload")
	}
}
