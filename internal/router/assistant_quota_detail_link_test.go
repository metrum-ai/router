// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"testing"
)

func TestCallerQuotaDetailLink(t *testing.T) {
	for source, field := range map[string]string{"listCallers": "id", "getCallerQuotaPivot": "callerKey"} {
		raw := callerQuotaDetailLink(source, map[string]bool{"getCallerQuota": true})
		var link struct {
			Operation string
			Arguments map[string]string `json:"arguments_from_row"`
		}
		if err := json.Unmarshal(raw, &link); err != nil || link.Operation != "getCallerQuota" || len(link.Arguments) != 1 || link.Arguments["id"] != field {
			t.Fatalf("%s detail link: %s (%v)", source, raw, err)
		}
		if callerQuotaDetailLink(source, nil) != nil {
			t.Fatalf("%s exposed an unavailable operation", source)
		}
	}
	for _, source := range []string{"getCallerQuota", "listAdminClients"} {
		if callerQuotaDetailLink(source, map[string]bool{"getCallerQuota": true}) != nil {
			t.Fatalf("unexpected quota detail link on %s", source)
		}
	}
}
