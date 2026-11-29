// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func allowVisualTestSource(string) bool { return true }

func visualTestArgs(layout string) json.RawMessage {
	data, _ := json.Marshal(map[string]string{"html": layout})
	return data
}

func TestAssistantVisualEvents(t *testing.T) {
	layout := `<section><h2>Usage overview</h2><div data-source="getMetricSeries" data-args='{"step":"1h","metric":"requests"}'/><div data-source="getReportSummary"/><div data-source="listRequests" data-args='{"limit":10}'/><div data-source="getRequest" data-args='{"request_id":"req-123"}'/><div data-source="getSecurityEvents" data-args='{"since":"24h"}'/></section>`
	var events []string
	err := emitAssistantVisual(visualTestArgs(layout), "message-123", allowVisualTestSource, func(kind string, e map[string]any) {
		events = append(events, kind)
		if e["messageId"] != "message-123" || e["activityType"] != "open-generative-ui" {
			t.Fatal("activity lost identity")
		}
		switch kind {
		case "ACTIVITY_SNAPSHOT":
			if !reflect.DeepEqual(e["content"], map[string]any{"generating": true, "initialHeight": 240}) {
				t.Fatal("unexpected initial content")
			}
		case "ACTIVITY_DELTA":
			patch := e["patch"].([]map[string]any)
			if len(patch) != 3 || patch[0]["path"] != "/html" || patch[0]["op"] != "add" {
				t.Fatal("expected one atomic layout patch")
			}
			chunks := patch[0]["value"].([]string)
			if len(chunks) != 1 || strings.Count(chunks[0], "data-source=") != 5 || !strings.Contains(chunks[0], `data-args="{&#34;metric&#34;:&#34;requests&#34;,&#34;step&#34;:&#34;1h&#34;}"`) {
				t.Fatalf("unexpected layout %v", chunks)
			}
			if !reflect.DeepEqual(patch[1:], []map[string]any{{"op": "add", "path": "/htmlComplete", "value": true},
				{"op": "replace", "path": "/generating", "value": false}}) {
				t.Fatal("incomplete final content")
			}
		}
	})
	if err != nil || !reflect.DeepEqual(events, []string{"ACTIVITY_SNAPSHOT", "ACTIVITY_DELTA"}) {
		t.Fatalf("events %v, err %v", events, err)
	}
}

func TestAssistantVisualRejectsBeforeEmission(t *testing.T) {
	const source = `<div data-source="getReportSummary"></div>`
	for _, layout := range []string{
		"", "<section></section>", source + "<script></script>", source + "<style></style>", source + "<img/>", source + `<div href="https://example.invalid"/>`, source + `<section style="color:red"/>`, source + `<div onclick="anything"/>`, source + "<h2>Cost: &#49;</h2>", source + "<p>One million</p>", source + "<!--comment-->", source + "<!DOCTYPE html>", source + "<?other?>", source + "<section><p></section>", source + `<div xmlns="urn:test"/>`, source + `<div xml:lang="en"/>`, source + "<h2><div/></h2>",
		`<div data-source="getReportSummary">Summary</div>`, `<div data-source="listRequests"><div/></div>`, `<div data-source="getReportSummary" data-source="getRequest"/>`, `<div data-args="{}"/>`, `<div data-source="unknown"/>`,
		strings.Repeat("<div>", 8) + source + strings.Repeat("</div>", 8), strings.Repeat(source, 9), strings.Repeat("<p/>", 64) + source, strings.Repeat(" ", visualHTMLLimit) + source,
	} {
		if err := emitAssistantVisual(visualTestArgs(layout), "msg", allowVisualTestSource, func(string, map[string]any) { t.Fatal("emitted rejected layout") }); err == nil {
			t.Errorf("accepted invalid layout %.120q", layout)
		}
	}
	for _, args := range []string{`{}`, `{"html":null}`, `{"html":"x","html":"y"}`, `{"html":"<div data-source='getReportSummary'/>","jsFunctions":"x"}`, `{"html":"<div data-source='getReportSummary'/>"}{}`} {
		if err := emitAssistantVisual(json.RawMessage(args), "msg", allowVisualTestSource, func(string, map[string]any) { t.Fatal("emitted rejected arguments") }); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
}

func TestAssistantVisualSourceValidation(t *testing.T) {
	for _, tc := range []struct{ source, args string }{
		{"getRequest", `{}`}, {"getRequest", `{"request_id":"a/b"}`}, {"getRequest", `{"request_id":".."}`}, {"getRequest", `{"request_id":"req","since":"1h"}`},
		{"listRequests", `{"limit":0}`}, {"getSecurityEvents", `{"limit":101}`}, {"listRequests", `{"limit":"2"}`}, {"listRequests", `{"limit":2,"limit":3}`}, {"getReportSummary", `{"limit":2}`}, {"getReportSummary", `{"domain":"other"}`}, {"getReportSummary", `{"since":"1h","from":"2026-01-01T00:00:00Z"}`}, {"getReportSummary", `{"to":"invalid"}`}, {"getReportSummary", `{"since":"0d"}`}, {"getReportSummary", `{"from":"2026-01-02T00:00:00Z","to":"2026-01-01T00:00:00Z"}`},
		{"getMetricSeries", `{"metric":"queries"}`}, {"getMetricSeries", `{"metric":"tokens","group_by":"time"}`}, {"getMetricSeries", `{"step":"1h"}`}, {"getMetricSeries", `{"metric":"cost","step":"1s"}`}, {"getSecurityEvents", `null`}, {"getReportSummary", strings.Repeat(" ", 513) + "{}"},
	} {
		if _, err := visualSourceArgs(tc.source, tc.args); err == nil {
			t.Errorf("accepted %s %.80q", tc.source, tc.args)
		}
	}
}

func TestAssistantVisualDefinition(t *testing.T) {
	definition := assistantVisualDefinition()
	fn := definition["function"].(map[string]any)
	params := fn["parameters"].(map[string]any)
	props := params["properties"].(map[string]any)
	if definition["type"] != "function" || fn["name"] != "generateSandboxedUi" || params["additionalProperties"] != false || !reflect.DeepEqual(params["required"], []string{"html"}) || len(props) != 1 || props["html"].(map[string]any)["maxLength"] != visualHTMLLimit {
		t.Fatal("incorrect visual tool contract")
	}
}

func TestAssistantVisualBounds(t *testing.T) {
	const source = `<div data-source="getReportSummary"/>`
	for _, layout := range []string{
		strings.Repeat("<section>", 7) + source + strings.Repeat("</section>", 7),
		strings.Repeat(source, 8),
		strings.Repeat("<p/>", 63) + source,
		strings.Repeat(" ", visualHTMLLimit-len(source)) + source,
	} {
		if _, err := assistantVisualHTML(layout, allowVisualTestSource); err != nil {
			t.Fatalf("rejected layout at limit: %v", err)
		}
	}
	for _, id := range []string{"", strings.Repeat("x", 257)} {
		if err := emitAssistantVisual(visualTestArgs(source), id, allowVisualTestSource, func(string, map[string]any) { t.Fatal("unexpected activity") }); err == nil {
			t.Error("accepted invalid message ID")
		}
	}
}

// Recorded layout shape from gpt-6-luna on preview ec49ce7a.
func TestAssistantProviderTokensVisual(t *testing.T) {
	const layout = `<section><h2>Token usage by provider</h2><div data-source="getMetricSeries" data-args='{"metric":"tokens","group_by":"provider"}'></div></section>`
	if _, err := assistantVisualHTML(layout, allowVisualTestSource); err != nil {
		t.Fatal(err)
	}
}

func TestAssistantVisualSourceGrants(t *testing.T) {
	s := newAdminReportPaginationTestService(t, true)
	defer s.Close()
	setSandboxTestGrants(t, s, []string{
		"p, basic:viewer, local/test, " + authzObjectAdminReports + ", read",
		"p, basic:viewer, *, " + authzObjectAdminProjects + ", read",
		"p, basic:viewer, local/test, " + authzObjectAdminQuotas + ", read",
		"p, basic:admin, local/test, " + authzObjectAdminReports + ", read",
		"p, basic:admin, local/test, " + authzObjectSecurityReports + ", read",
	})
	r := httptest.NewRequest("POST", "/", nil)
	for _, tc := range []struct {
		role, source string
		allowed      bool
	}{
		{"viewer", "getSecurityEvents", false},
		{"admin", "getSecurityEvents", true},
		{"viewer", "getCallerQuotaPivot", false},
		{"viewer", "listProjects", false},
	} {
		t.Run(tc.role+"/"+tc.source, func(t *testing.T) {
			sub := adminAuthSubject{subject: "basic:" + tc.role, domain: "local/test", source: "basic"}
			layout := visualTestArgs(`<section><div data-source="getReportSummary"/><div data-source="` + tc.source + `"/></section>`)
			var events []string
			err := s.emitAuthorizedVisual(r, sub, layout, "activity", func(kind string, _ map[string]any) {
				events = append(events, kind)
			})
			if tc.allowed {
				if err != nil || !reflect.DeepEqual(events, []string{"ACTIVITY_SNAPSHOT", "ACTIVITY_DELTA"}) {
					t.Fatalf("authorized layout: %v %v", events, err)
				}
			} else if err != forbiddenTool || len(events) != 0 {
				t.Fatalf("denied layout: %v %v", events, err)
			}
		})
	}
}
