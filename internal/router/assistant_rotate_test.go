// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestMountedTrustedCallerRotation(t *testing.T) {
	const grant = "update|revoke|rotate"
	s, cfg := newMountedConsoleFixtureWithConfig(t, func(c string) string {
		c = strings.Replace(c, "basic:elsewhere, search/prod, admin:assistant, use\"", "basic:elsewhere, search/prod, admin:assistant, use\"\n        - \"p, basic:elsewhere, search/prod, admin:callers, rotate\"", 1)
		return strings.Replace(c, "update|revoke", grant, 1)
	})
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.SetBasicAuth("admin", "fixture")
	sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
	if !ok {
		t.Fatal("authentication")
	}
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	allowed := s.assistantRegistryProposals(r, sub, reg)
	if !slices.Contains(allowed, "rotateCaller") {
		t.Fatal("rotation missing")
	}
	args := json.RawMessage(`{"operation":"rotateCaller","params":{"id":"alice"}}`)
	propose := func() consoleWriteProposal {
		p, err := s.prepareRegistryProposal(r, sub, allowed, args)
		if err != nil || !p.Destructive || p.Phrase != "POST /admin/v1/callers/alice/rotate" || len(p.Body) != 0 {
			t.Fatal("typed rotation proposal missing", err)
		}
		return p
	}
	foreign := r.Clone(r.Context())
	foreign.SetBasicAuth("elsewhere", "fixture")
	outside, ok := s.authenticateAdminSubject(httptest.NewRecorder(), foreign)
	if !ok {
		t.Fatal("cross-domain login")
	}
	outsideOps := s.assistantRegistryProposals(foreign, outside, reg)
	if !slices.Contains(outsideOps, "rotateCaller") {
		t.Fatal("cross-domain fixture lacks its local grant")
	}
	if _, err := s.prepareRegistryProposal(foreign, outside, outsideOps, args); err == nil {
		t.Fatal("cross-domain rotation proposal")
	}
	p, stale := propose(), propose()
	apply := func(p consoleWriteProposal, user, phrase string, csrf bool) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"proposal_id": p.ID, "confirmation": phrase})
		return mountedInputDevice(t, s, user, "POST", "apply", string(body), csrf)
	}
	if w := apply(p, "other", p.Phrase, true); w.Code != 404 {
		t.Fatalf("foreign session %d", w.Code)
	}
	if w := apply(p, "admin", p.Phrase, false); w.Code != 403 {
		t.Fatalf("csrf %d", w.Code)
	}
	if w := apply(p, "admin", "", true); w.Code != 400 {
		t.Fatalf("confirmation %d", w.Code)
	}
	loadHash := func() string {
		active, err := LoadActiveCanonicalConfig(s.configControlPlane, "prod")
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range active.Callers {
			if c.ID == "alice" {
				return c.TokenHash
			}
		}
		t.Fatal("caller missing")
		return ""
	}
	if ok, _ := VerifyCallerTokenHash(loadHash(), configAdminTestToken); !ok {
		t.Fatal("caller changed before confirmation")
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { responses <- apply(p, "admin", p.Phrase, true) }()
	}
	w, other := <-responses, <-responses
	if w.Body.Len() == 0 {
		w, other = other, w
	}
	if other.Body.Len() != 0 {
		t.Fatal("concurrent confirmation returned a second body")
	}
	var response map[string]string
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response) != 1 || response["token"] == "" {
		t.Fatalf("rotation delivery status %d", w.Code)
	}
	token := response["token"]
	hash := loadHash()
	if ok, _ := VerifyCallerTokenHash(hash, token); !ok {
		t.Fatal("replacement credential invalid")
	}
	if ok, _ := VerifyCallerTokenHash(hash, configAdminTestToken); ok {
		t.Fatal("previous credential still valid")
	}
	if w := apply(p, "admin", p.Phrase, true); w.Code != 200 || w.Body.Len() != 0 {
		t.Fatal("rotation replay exposed a body")
	}
	if w := apply(stale, "admin", stale.Phrase, true); w.Code != 412 || w.Body.Len() != 0 {
		t.Fatalf("stale approval %d", w.Code)
	}
	for _, path := range []string{"forms", "approvals"} {
		w := mountedInputDevice(t, s, "admin", "GET", path, "", false)
		if w.Code != 200 || strings.Contains(w.Body.String(), token) {
			t.Fatal("unexpected restore response")
		}
	}
	for _, suffix := range []string{"", "-wal", "-journal"} {
		data, err := os.ReadFile(cfg.Server.UsageDB.Path + suffix)
		if suffix != "" && os.IsNotExist(err) {
			continue
		}
		if err != nil || bytes.Contains(data, []byte(token)) {
			t.Fatal("usage database credential check failed")
		}
	}
	pending := propose()
	raw, err := LoadActiveCanonicalYAML(s.configControlPlane, "prod")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), grant) != 1 {
		t.Fatal("fixture grant missing")
	}
	id, err := ImportCanonicalYAML(s.configControlPlane, "prod", "remove-rotation", []byte(strings.Replace(string(raw), grant, "update|revoke", 1)), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := ActivateConfigSet(s.configControlPlane, "prod", id, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := s.reloadActiveConfigFromDB(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.prepareRegistryProposal(r, sub, allowed, args); err == nil {
		t.Fatal("run retained revoked grant")
	}
	if w := apply(pending, "admin", pending.Phrase, true); w.Code != 403 || w.Body.Len() != 0 {
		t.Fatalf("revoked apply %d", w.Code)
	}
	if loadHash() != hash {
		t.Fatal("rotation repeated")
	}
}
