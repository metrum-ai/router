// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
package router

import (
	"encoding/json"
	"testing"
)

func TestPreviousReportContext(t *testing.T) {
	raw := json.RawMessage(`{"previousReportPeriod":{"from":"2026-11-29T10:01:02.123456789+01:00","to":"2026-11-29T12:01:02.123456789+01:00"},"extra":"ignored"}`)
	want := "\n\nPrevious report interval: from=2026-11-29T09:01:02.123456789Z, to=2026-11-29T11:01:02.123456789Z."
	if got := previousReportContext(raw); got != want {
		t.Fatalf("unexpected report context %q", got)
	}
	for _, invalid := range []string{"null", "[]", "{}", `{"previousReportPeriod":{"from":"free text","to":"2026-11-29T00:00:00Z"}}`, `{"previousReportPeriod":{"from":"2026-11-29T00:00:00Z","to":"2026-11-28T00:00:00Z"}}`} {
		if got := previousReportContext(json.RawMessage(invalid)); got != "" {
			t.Errorf("unexpected context from invalid bounds %q", got)
		}
	}
}
