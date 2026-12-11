// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// This legacy active document predates quota defaults.
const legacyQuotaMigrationConfig = `server:
  default_model_group: local
  identifiers:
    mode: passthrough
providers:
  local:
    dialect: openai-chat
    base_url: http://localhost:8081/v1
    models:
      test:
        model: test
models:
  local:
    strategy: static
    targets:
      - provider: local
        model_ref: test
# custom preservation
x-preserved: retained
`

func TestAdminQuotaDefaultsMigration(t *testing.T) {
	db := configAdminTestDBWithYAML(t, legacyQuotaMigrationConfig)
	reloads := 0
	h := adminResourceTestHandlerWithReload(db, func() error { reloads++; return nil })
	read := adminHeaders("adminkey:read", adminPermissionConfigRead)
	write := adminHeaders("adminkey:writer", adminPermissionConfigActivate)
	input := map[string]any{"defaults": map[string]any{"month": map[string]any{"tokens": 7000}}}
	call := func(handler http.HandlerFunc, method string, headers map[string]string, want int) quotaMigrationResponse {
		t.Helper()
		rr := invokeAdminResource(t, h, method, input, headers, handler)
		if rr.Code != want {
			t.Fatalf("status %d want %d: %s", rr.Code, want, rr.Body.String())
		}
		var v quotaMigrationResponse
		if want == 200 {
			if err := json.Unmarshal(rr.Body.Bytes(), &v); err != nil {
				t.Fatal(err)
			}
		}
		return v
	}
	proposal := call(h.handleQuotaDefaultsPlan, "POST", read, 200)
	if !proposal.Plan.Changed || !strings.Contains(proposal.Plan.Description, "No daily request limit") || !strings.Contains(proposal.Plan.Description, "7000 tokens/month") {
		t.Fatalf("incorrect finite proposal: %+v", proposal)
	}
	call(h.handleQuotaDefaultsApply, "PUT", read, 403)
	call(h.handleQuotaDefaultsApply, "PUT", write, 428)
	write["If-Match"] = strconv.FormatInt(proposal.Revision, 10)
	res := call(h.handleQuotaDefaultsApply, "PUT", write, 200)
	if res.Revision != proposal.Revision+1 || reloads != 1 {
		t.Fatalf("revision %d reloads %d", res.Revision, reloads)
	}
	call(h.handleQuotaDefaultsApply, "PUT", write, 409)
	write["If-Match"] = strconv.FormatInt(res.Revision, 10)
	same := call(h.handleQuotaDefaultsApply, "PUT", write, 200)
	if same.Revision != res.Revision || same.Plan.Changed || reloads != 1 {
		t.Fatal("idempotent apply created another revision")
	}
	raw, err := LoadActiveCanonicalYAML(db, "prod")
	if err != nil || !strings.Contains(string(raw), "# custom preservation") {
		t.Fatalf("lost canonical document: %v", err)
	}
	input["defaults"] = map[string]any{"unlimited": true}
	call(h.handleQuotaDefaultsApply, "PUT", write, 422)
}
