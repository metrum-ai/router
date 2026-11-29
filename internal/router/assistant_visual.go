// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"html"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	visualHTMLLimit    = 8192
	visualActivityType = "open-generative-ui"
)

var errVisualLayout = errors.New("invalid assistant visual layout")

func assistantVisualDefinition() map[string]any {
	return map[string]any{"type": "function", "function": map[string]any{
		"name":        "generateSandboxedUi",
		"description": `For an explicitly requested custom report layout, build a read-only layout with section and div containers. For a chart, use render_chart with a source tool call ID and an encoding over its fields. chart_metrics reads time series and getUsageBreakdown reads grouped usage. Put an empty div with data-source and optional data-args (a JSON object) wherever authorized data should appear. Use getMetricSeries (metric, optional group_by and step), getReportSummary, listRequests, getRequest (request_id), or getSecurityEvents. For inventory use listCallers, getCallerQuota (id), getCallerQuotaPivot, listAdminClients, getAdminClient (client), getAdminClientAccessReview or listPolicySets. For scoped usage use usageByCaller or usageByKey. Other authorized registry reads such as getProvider, listConfigGroups and getConfigGroup use their tool name and declared parameters. Time filters are since or from/to; list reads also accept limit (1–100). Use h2, h3, p or span for short labels such as Requests or Security events. Provide no measurements or code. Example: <section><h2>Requests</h2><div data-source="getMetricSeries" data-args='{"metric":"requests"}'></div></section>`,
		"parameters":  map[string]any{"type": "object", "additionalProperties": false, "required": []string{"html"}, "properties": map[string]any{"html": map[string]any{"type": "string", "minLength": 1, "maxLength": visualHTMLLimit}}},
	}}
}

// Reject duplicate fields and trailing values before dispatch or serialization.
func visualObject(raw []byte) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, errVisualLayout
	}
	fields := map[string]json.RawMessage{}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || len(fields) >= 8 || fields[name] != nil {
			return nil, errVisualLayout
		}
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			return nil, errVisualLayout
		}
		fields[name] = v
	}
	if _, err := d.Token(); err != nil {
		return nil, errVisualLayout
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errVisualLayout
	}
	return fields, nil
}

var visualSince = regexp.MustCompile(`^[1-9][0-9]{0,3}[mhd]$`)
var visualRequestID = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,128}$`)
var visualTimestamp = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?(Z|[+-][0-9]{2}:[0-9]{2})$`)

func visualSourceArgs(source, raw string) (string, error) {
	if len(raw) > 512 {
		return "", errVisualLayout
	}
	if _, _, ok := sandboxPermission(source); !ok {
		return "", errVisualLayout
	}
	if projection, ok := assistantReadProjections[source]; ok {
		if _, _, err := projection.arguments(json.RawMessage(raw)); err != nil {
			return "", errVisualLayout
		}
		fields, err := visualObject([]byte(raw))
		if err != nil {
			return "", err
		}
		canonical, err := json.Marshal(fields)
		return string(canonical), err
	}
	if assistantKeyOperation(source) || source == "getCallerQuotaPivot" {
		contract, _ := assistantKeyContractFor(source)
		id, err := contract.parseArgs(json.RawMessage(raw))
		if err != nil || (id != "" && (!visualRequestID.MatchString(id) || id == "." || id == "..")) {
			return "", errVisualLayout
		}
		fields, err := visualObject([]byte(raw))
		if err != nil {
			return "", err
		}
		canonical, err := json.Marshal(fields)
		return string(canonical), err
	}
	switch source {
	case "getMetricSeries", "getReportSummary", "listRequests", "getRequest", "getSecurityEvents":
	default:
		return "", errVisualLayout
	}
	fields, err := visualObject([]byte(raw))
	if err != nil {
		return "", err
	}
	var from, to time.Time
	var metric, group string
	for k, v := range fields {
		if k == "limit" && (source == "listRequests" || source == "getSecurityEvents") {
			var n int
			if json.Unmarshal(v, &n) != nil || n < 1 || n > 100 {
				return "", errVisualLayout
			}
			continue
		}
		var val string
		if json.Unmarshal(v, &val) != nil || val == "" || len(val) > 128 {
			return "", errVisualLayout
		}
		switch k {
		case "request_id":
			if source != "getRequest" || !visualRequestID.MatchString(val) || val == "." || val == ".." {
				return "", errVisualLayout
			}
		case "from", "to":
			ts, err := time.Parse(time.RFC3339, val)
			if !visualTimestamp.MatchString(val) || err != nil || source == "getRequest" {
				return "", errVisualLayout
			}
			if k == "from" {
				from = ts
			} else {
				to = ts
			}
		case "since":
			if source == "getRequest" || !visualSince.MatchString(val) || fields["from"] != nil {
				return "", errVisualLayout
			}
		case "metric":
			if source != "getMetricSeries" || !slices.Contains(assistantMetrics, val) {
				return "", errVisualLayout
			}
			metric = val
		case "group_by":
			if source != "getMetricSeries" {
				return "", errVisualLayout
			}
			group = val
		case "step":
			if source != "getMetricSeries" || (val != "1h" && val != "1d") {
				return "", errVisualLayout
			}
		default:
			return "", errVisualLayout
		}
	}
	if source == "getRequest" && fields["request_id"] == nil || source == "getMetricSeries" && metric == "" {
		return "", errVisualLayout
	}
	if fields["from"] != nil && fields["to"] != nil && from.UnixMilli() >= to.UnixMilli() {
		return "", errVisualLayout
	}
	if group != "" && !(metric == "tokens" && group == "provider" || metric != "tokens" && group == "time") {
		return "", errVisualLayout
	}
	encoded, err := json.Marshal(fields)
	return string(encoded), err
}

// Only host-bound placeholders can display values. Static text is limited to
// report labels, including when the input spells a character as an entity.
func visualLabel(text string) bool {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "", "overview", "summary", "usage", "usage overview", "report summary", "metrics", "requests", "recent requests", "request details", "security", "security events", "cost", "latency", "throughput", "cache", "tokens", "token usage by provider", "errors", "savings", "keys", "quotas", "policies", "clients", "usage by key", "usage by caller":
		return true
	}
	return false
}

func assistantVisualHTML(layout string, allowed func(string) bool) (string, error) {
	if len(layout) == 0 || len(layout) > visualHTMLLimit || strings.Contains(layout, "<!") {
		return "", errVisualLayout
	}
	decoder := xml.NewDecoder(strings.NewReader(layout))
	var output strings.Builder
	type element struct {
		name  string
		bound bool
	}
	var stack []element
	nodes, sources := 0, 0
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", errVisualLayout
		}
		switch v := token.(type) {
		case xml.StartElement:
			name := v.Name.Local
			if v.Name.Space != "" || len(stack) >= 8 || nodes >= 64 {
				return "", errVisualLayout
			}
			if len(stack) > 0 {
				parent := stack[len(stack)-1]
				if parent.bound || parent.name != "section" && parent.name != "div" {
					return "", errVisualLayout
				}
			}
			switch name {
			case "section", "div", "h2", "h3", "p", "span":
			default:
				return "", errVisualLayout
			}
			source, args := "", "{}"
			seen := map[string]bool{}
			for _, attr := range v.Attr {
				k := attr.Name.Local
				if attr.Name.Space != "" || seen[k] || name != "div" {
					return "", errVisualLayout
				}
				seen[k] = true
				switch k {
				case "data-source":
					source = attr.Value
				case "data-args":
					args = attr.Value
				default:
					return "", errVisualLayout
				}
			}
			output.WriteString("<" + name)
			if len(seen) > 0 {
				canonical, err := visualSourceArgs(source, args)
				if err != nil || sources >= 8 {
					return "", errVisualLayout
				}
				if allowed == nil || !allowed(source) {
					return "", forbiddenTool
				}
				sources++
				output.WriteString(` data-source="` + source + `" data-args="` + html.EscapeString(canonical) + `"`)
			}
			output.WriteByte('>')
			stack = append(stack, element{name, source != ""})
			nodes++
		case xml.EndElement:
			// Token verifies that every end tag matches its start tag.
			output.WriteString("</" + v.Name.Local + ">")
			stack = stack[:len(stack)-1]
		case xml.CharData:
			label := strings.TrimSpace(string(v))
			if label != "" {
				if len(stack) == 0 || stack[len(stack)-1].bound || !visualLabel(label) {
					return "", errVisualLayout
				}
				output.WriteString(html.EscapeString(label))
			}
		default:
			return "", errVisualLayout
		}
	}
	if len(stack) != 0 || sources == 0 || output.Len() > visualHTMLLimit {
		return "", errVisualLayout
	}
	return output.String(), nil
}

func (s *Service) emitAuthorizedVisual(r *http.Request, subject adminAuthSubject, args json.RawMessage, messageID string, emit func(string, map[string]any)) error {
	return emitAssistantVisual(args, messageID, func(source string) bool {
		_, status := s.sandboxSourceAccess(r, subject, source)
		return status == http.StatusOK
	}, emit)
}

func emitAssistantVisual(args json.RawMessage, messageID string, allowed func(string) bool, emit func(string, map[string]any)) error {
	if len(args) > 8*visualHTMLLimit || !utf8.Valid(args) || len(messageID) > 256 || strings.TrimSpace(messageID) == "" || emit == nil {
		return errVisualLayout
	}
	if !json.Valid(args) {
		return errVisualLayout
	}
	fields, err := visualObject(args)
	if err != nil || len(fields) != 1 {
		return errVisualLayout
	}
	var layout string
	if json.Unmarshal(fields["html"], &layout) != nil {
		return errVisualLayout
	}
	validated, err := assistantVisualHTML(layout, allowed)
	if err != nil {
		return err
	}
	emit("ACTIVITY_SNAPSHOT", map[string]any{"messageId": messageID, "activityType": visualActivityType, "content": map[string]any{"generating": true, "initialHeight": 240}})
	// Deliver the complete layout and completion flags in a single JSON Patch.
	emit("ACTIVITY_DELTA", map[string]any{"messageId": messageID, "activityType": visualActivityType, "patch": []map[string]any{
		{"op": "add", "path": "/html", "value": []string{validated}},
		{"op": "add", "path": "/htmlComplete", "value": true},
		{"op": "replace", "path": "/generating", "value": false},
	}})
	return nil
}
