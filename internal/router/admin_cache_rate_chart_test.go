// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import "testing"

func TestCacheRateChartShowsOnlyMeasuredPercentages(t *testing.T) {
	rows := []adminReportSeries{
		{TimeUTC: "2026-11-29T00:00:00Z", CacheBypass: 3, CacheHitRatePct: ratioPct(0, 0)},
		{TimeUTC: "2026-11-29T01:00:00Z", CacheMisses: 4, CacheHitRatePct: ratioPct(0, 4)},
		{TimeUTC: "2026-11-29T02:00:00Z", CacheHits: 1, CacheMisses: 3, CacheHitRatePct: ratioPct(1, 4)},
	}
	for _, tt := range []struct {
		rows []adminReportSeries
		want int
	}{{rows, 2}, {rows[:1], 0}} {
		found := false
		for _, chart := range adminChartsFromSeries(adminReportFilters{}, "", tt.rows, nil, false) {
			if chart.ChartID != "cache_hit_rate" {
				continue
			}
			found = true
			points := chart.Series[0].Points
			if points == nil || len(points) != tt.want {
				t.Fatalf("measured points = %#v, want %d", points, tt.want)
			}
			for i, point := range points {
				want := rows[i+1]
				if point.X != want.TimeUTC || point.Y != want.CacheHitRatePct {
					t.Errorf("point = %#v, want %s at %v%%", point, want.TimeUTC, want.CacheHitRatePct)
				}
			}
		}
		if !found {
			t.Fatal("missing cache hit rate chart")
		}
	}
}
