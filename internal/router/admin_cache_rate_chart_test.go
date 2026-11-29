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

func TestThroughputChartKeepsIndependentMeasurements(t *testing.T) {
	const first = "2026-11-29T01:00:00Z"
	const second = "2026-11-29T02:00:00Z"
	rows := []adminReportSeries{
		{TimeUTC: first, UpstreamOutputTPS: -1, UpstreamTotalTPS: 40, DownstreamOutputTPS: 0, DownstreamTotalTPS: -1},
		{TimeUTC: second, UpstreamOutputTPS: 8, UpstreamTotalTPS: -1, DownstreamOutputTPS: -1, DownstreamTotalTPS: 24},
	}
	want := map[string]struct {
		x string
		y float64
	}{
		"Upstream output": {second, 8}, "Upstream total": {first, 40},
		"Downstream output": {first, 0}, "Downstream total": {second, 24},
	}
	for _, chart := range adminChartsFromSeries(adminReportFilters{}, "", rows, nil, false) {
		if chart.ChartID != "throughput" {
			continue
		}
		for _, s := range chart.Series {
			w, ok := want[s.Name]
			if !ok || len(s.Points) != 1 || s.Points[0].X != w.x || s.Points[0].Y != w.y {
				t.Fatalf("%s points = %#v, want %+v", s.Name, s.Points, w)
			}
			delete(want, s.Name)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing series: %v", want)
	}
}
