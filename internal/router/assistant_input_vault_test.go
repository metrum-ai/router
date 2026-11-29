// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAssistantInputVaultPrivateDispatch(t *testing.T) {
	s, _ := newMountedConsoleFixture(t)
	schema := assistantFormSchema{Fields: []assistantFormField{{Name: "credential", Type: "secret"}}}
	const op = "testOnlyCredentialConsumer"
	const field = "credential"
	if s.inputVaultAllowed(op, schema) {
		t.Fatal("unregistered credential handler accepted")
	}
	s.consoleWrites.secretFields = map[string]map[string]bool{op: {field: true}}
	t.Setenv("ROUTER_ASSISTANT_INPUT_VAULT_KEY", "")
	if s.inputVaultAllowed(op, schema) {
		t.Fatal("missing vault key accepted")
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ROUTER_ASSISTANT_INPUT_VAULT_KEY", base64.StdEncoding.EncodeToString(key))
	values := map[string]json.RawMessage{field: json.RawMessage(`"private-test-value"`)}
	private, invalid := isolateInputSecrets(schema, values)
	if len(invalid) > 0 || string(values[field]) != `"assistant-vault:credential"` {
		t.Fatal("secret not isolated")
	}
	if !bodyContainsInputSecret(json.RawMessage(`{"labels":{"memo":"prefix private-test-value"}}`), private) {
		t.Fatal("secret repeated in public data")
	}
	if bodyContainsInputSecret(json.RawMessage(`{"credential":"assistant-vault:credential"}`), private) {
		t.Fatal("opaque reference rejected")
	}
	owner := consoleWriteBinding{subject: "admin", source: "basic", domain: "alpha/dev"}
	p := consoleWriteProposal{ID: consoleRandomID(), Operation: op, Path: "/admin/v1/example", Method: "PUT", ETag: "revision"}
	r := httptest.NewRequest("POST", "/", nil)
	if err := s.saveApproval(r, owner, owner.domain, p); err != nil {
		t.Fatal(err)
	}
	row := assistantInputRecord{ID: consoleRandomID(), Scope: s.cfg.Server.ConfigSource.RuntimeScope, Subject: owner.subject, Domain: owner.domain, Source: owner.source, TargetDomain: owner.domain, Revision: p.ETag, State: "submitted", Expires: time.Now().Add(5 * time.Minute).UnixMilli(), Request: "original descriptor", ProposalID: p.ID}
	encrypted, err := sealInputSecrets(row, private)
	if err != nil || bytes.Contains(encrypted, []byte("private-test-value")) {
		t.Fatal("seal failed", err)
	}
	row.Vault = encrypted
	if err := s.usage.db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(r.Context(), consoleDispatchKey{}, consoleDispatch{svc: s, proposalID: p.ID, method: p.Method, path: p.Path, targetDomain: row.TargetDomain, actor: Principal{Kind: "console", Subject: row.Subject, Issuer: row.Source, consoleDomain: row.Domain}})
	if _, err := s.confirmedInputSecret(ctx, op, field); err == nil {
		t.Fatal("pending approval redeemed")
	}
	if claimed, err := s.claimApproval(r, owner, p.ID); err != nil || !claimed {
		t.Fatal("claim", err)
	}
	if _, err := s.confirmedInputSecret(r.Context(), op, field); err == nil {
		t.Fatal("browser redeemed credential")
	}
	secret, err := s.confirmedInputSecret(ctx, op, field)
	if err != nil || string(secret) != "private-test-value" {
		t.Fatal("private redemption failed", err)
	}
	clear(secret)
	if err := s.usage.db.Model(&row).Update("request", "different descriptor").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.confirmedInputSecret(ctx, op, field); err == nil {
		t.Fatal("tampered envelope accepted")
	}
	if err := s.usage.db.Model(&row).Update("request", "original descriptor").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.usage.db.Model(&consoleApproval{}).Where("id = ?", p.ID).Update("expires", time.Now().Add(-time.Second).UnixMilli()).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.confirmedInputSecret(ctx, op, field); err == nil {
		t.Fatal("expired approval redeemed")
	}
	if n, err := s.pruneInputForms(time.Now()); err != nil || n != 1 {
		t.Fatal("expired envelope cleanup", n, err)
	}
	var remaining int64
	if err := s.usage.db.Model(&assistantInputRecord{}).Where("id = ? AND vault IS NOT NULL", row.ID).Count(&remaining).Error; err != nil || remaining != 0 {
		t.Fatal("expired credential retained", err)
	}
}
