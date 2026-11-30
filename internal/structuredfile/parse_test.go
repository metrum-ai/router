// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package structuredfile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"gopkg.in/yaml.v3"
	"reflect"
	"strings"
	"testing"
)

func TestTemplates(t *testing.T) {
	for _, kind := range []string{"ProviderCredentials", "CallerQuotas", "CallerKeys", "AdminCredentials"} {
		t.Run(kind, func(t *testing.T) {
			data, err := Template(kind)
			if err != nil {
				t.Fatal(err)
			}
			doc, err := Parse(bytes.NewReader(data), "json")
			if err != nil || doc.Kind != kind || len(doc.Records) == 0 {
				t.Fatalf("parse template: %v", err)
			}
			var v any
			if err = json.Unmarshal(data, &v); err != nil {
				t.Fatal(err)
			}
			y, err := yaml.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			other, err := Parse(bytes.NewReader(y), "yaml")
			if err != nil || !reflect.DeepEqual(doc, other) {
				t.Fatalf("YAML template differs: %v", err)
			}
		})
	}
	if _, err := Template("unknown"); err == nil {
		t.Fatal("unknown template accepted")
	}
}

func TestCSVParity(t *testing.T) {
	data, _ := Template("CallerQuotas")
	want, err := Parse(bytes.NewReader(data), "json")
	if err != nil {
		t.Fatal(err)
	}
	header := strings.Join(quotaColumns, ",") + "\n"
	csv := header + "example-update,100,10000,3000,300000,80\n"
	got, err := Parse(strings.NewReader(csv), "csv")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("CSV conversion: %v", err)
	}
	for _, id := range []string{".", "..", "a/b", "a%2fb", "a\\b", "a?b", "a#b", "a\tb", "a\x00b"} {
		reject(t, header+id+",1,2,3,4,80\n", "csv")
	}
}

func reject(t *testing.T, data, format string) {
	t.Helper()
	doc, err := Parse(strings.NewReader(data), format)
	if err == nil || doc.Records != nil || doc.Kind != "" || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatalf("expected redacted error and no records (%s)", format)
	}
}

func TestStrictImport(t *testing.T) {
	const record = `{"id":"user-project-prod","action":"update","body":{"api_key_env":"_EXAMPLE2"}}`
	const wrap = `{"apiVersion":"metrum.ai/router/v1","kind":"ProviderCredentials","records":[%s]}`
	for _, r := range []string{
		record + "," + record, strings.Replace(record, "_EXAMPLE2", "lowercase", 1),
		strings.Replace(record, `"_EXAMPLE2"`, `{"PRIVATE":1}`, 1),
		strings.Replace(record, `"update"`, `"rotate"`, 1),
		strings.Replace(record, `"id":`, `"id":"PRIVATE","id":`, 1),
		strings.Replace(record, `"body":`, `"PRIVATE":1,"body":`, 1),
		strings.Replace(record, `"api_key_env":`, `"PRIVATE":1,"api_key_env":`, 1),
		"", strings.Repeat(record+",", MaxRecords) + record,
	} {
		for _, f := range []string{"json", "yaml"} {
			reject(t, fmt.Sprintf(wrap, r), f)
		}
	}
	for _, id := range []string{".", "..", "a/b", "a%2Fb", "a\\b", "a?b", "a#b", "a\nb", "a\x00b"} {
		b, _ := json.Marshal(id)
		reject(t, fmt.Sprintf(wrap, strings.Replace(record, `"user-project-prod"`, string(b), 1)), "json")
	}
	valid := fmt.Sprintf(wrap, record)
	for _, f := range []string{"json", "yaml"} {
		reject(t, valid+strings.Repeat(" ", MaxFileBytes), f)
		reject(t, valid+"\n"+valid, f)
	}
	reject(t, valid+"\n---\n", "yaml")
	reject(t, strings.Replace(valid, `"_EXAMPLE2"`, `&x "_EXAMPLE2"`, 1), "yaml")
	reject(t, "{PRIVATE", "json")
	if _, err := Parse(strings.NewReader(valid), "json"); err != nil {
		t.Fatal(err)
	}
}

func TestIssuedDownloads(t *testing.T) {
	for kind, field := range map[string]string{"CallerKeys": "token", "AdminCredentials": "secret"} {
		data := fmt.Sprintf(`{"apiVersion":"metrum.ai/router/v1","kind":%q,"records":[{"id":"sample","action":"issued","body":{%q:"PRIVATE"}}]}`, kind, field)
		var raw any
		if err := json.Unmarshal([]byte(data), &raw); err != nil {
			t.Fatal(err)
		}
		if err := definitions[kind].validate(raw, "document"); err != nil {
			t.Fatal(err)
		}
		for _, format := range []string{"json", "yaml"} {
			reject(t, data, format)
		}
	}
}

func TestQuotaBoundsAndTypes(t *testing.T) {
	data, err := Template("CallerQuotas")
	if err != nil {
		t.Fatal(err)
	}
	for _, replacement := range []string{"101", "-1", "true", "null", `"80"`, "9223372036854775808"} {
		modified := strings.Replace(string(data), `"soft_pct": 80`, `"soft_pct": `+replacement, 1)
		for _, format := range []string{"json", "yaml"} {
			reject(t, modified, format)
		}
	}
}

func TestNoPartialImportOfIssuedRecords(t *testing.T) {
	const mixed = `{"apiVersion":"metrum.ai/router/v1","kind":"CallerKeys","records":[{"id":"a","action":"rotate","body":{}},{"id":"b","action":"issued","body":{"token":"PRIVATE"}}]}`
	reject(t, mixed, "json")
	reject(t, mixed, "yaml")
}
