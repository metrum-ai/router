// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"math"
	"testing"
	"time"
)

func TestQuotaUsageRecommendation(t *testing.T) {
	now := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	var rows []QuotaUsageDay
	for i := 1; i <= 10; i++ {
		rows = append(rows, QuotaUsageDay{now.AddDate(0, 0, -i).Format(time.DateOnly), int64(i), int64(i * 2)})
	}
	plan, err := (QuotaMigrationRequest{Usage: rows}).proposal(now)
	if err != nil || plan.Defaults.Day.Requests != 13 || plan.Defaults.Day.Tokens != 25 || plan.SampleDays != 10 || plan.P99.Requests != 10 || plan.Defaults.Unlimited {
		t.Fatalf("unexpected recommendation %+v: %v", plan, err)
	}
	for _, bad := range []QuotaMigrationRequest{{Usage: rows[:6]}, {Usage: append(rows, rows[0])}, {Usage: rows, HeadroomPercent: 99}, {Defaults: &QuotaConfig{Unlimited: true, LifetimeTokens: 20}}, {Defaults: &QuotaConfig{}}} {
		if _, err := bad.proposal(now); err == nil {
			t.Fatal("accepted insufficient or invalid evidence")
		}
	}
	rows[0].Tokens = math.MaxInt64
	if _, err := (QuotaMigrationRequest{Usage: rows}).proposal(now); err == nil {
		t.Fatal("accepted overflowing recommendation")
	}
}
