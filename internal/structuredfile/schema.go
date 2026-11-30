// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package structuredfile

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

//go:embed schemas/*.json
var files embed.FS

type schema struct {
	ReadOnly                      bool
	Type                          string
	Const                         string
	Properties                    map[string]*schema
	Required                      []string
	Items                         *schema
	OneOf                         []*schema
	MinItems, MaxItems, MinLength int
	Minimum, Maximum              int64
	Pattern                       string
	Format                        string
	Examples                      []json.RawMessage
	re                            *regexp.Regexp
}

var schemaFiles = func() map[string][]byte {
	entries, err := files.ReadDir("schemas")
	if err != nil {
		panic(err)
	}
	out := make(map[string][]byte, len(entries))
	for _, entry := range entries {
		data, err := files.ReadFile("schemas/" + entry.Name())
		if err != nil {
			panic(err)
		}
		out[strings.TrimSuffix(entry.Name(), ".json")] = data
	}
	return out
}()

var definitions = func() map[string]*schema {
	out := make(map[string]*schema, len(schemaFiles))
	for kind, data := range schemaFiles {
		var s schema
		if err := json.Unmarshal(data, &s); err != nil {
			panic(err)
		}
		s.compile()
		out[kind] = &s
	}
	return out
}()

func (s *schema) compile() {
	if s.Pattern != "" {
		s.re = regexp.MustCompile(s.Pattern)
	}
	for _, p := range s.Properties {
		p.compile()
	}
	if s.Items != nil {
		s.Items.compile()
	}
	for _, p := range s.OneOf {
		p.compile()
	}
}

// Schemas returns independent copies of the published schemas keyed by kind.
func Schemas() map[string]any {
	out := make(map[string]any, len(schemaFiles))
	for kind, data := range schemaFiles {
		d := json.NewDecoder(bytes.NewReader(data))
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil {
			panic(err)
		}
		out[kind] = v
	}
	return out
}

// Template returns a valid JSON upload using the schema's placeholder example.
func Template(kind string) ([]byte, error) {
	s := definitions[kind]
	if s == nil {
		return nil, errors.New("unknown kind")
	}
	if s.ReadOnly {
		return nil, errors.New("output-only kind has no upload template")
	}
	return json.MarshalIndent(s.Examples[0], "", "  ")
}

// validate implements the keywords used by the embedded closed-object schemas.
// Paths contain only schema-owned field names and one-based array positions.
func (s *schema) validate(v any, path string) error {
	bad := func() error { return fmt.Errorf("%s: invalid value", path) }
	if s.Const != "" {
		if v != s.Const {
			return bad()
		}
		return nil
	}
	if len(s.OneOf) > 0 {
		rec, _ := v.(map[string]any)
		for _, variant := range s.OneOf {
			if rec["action"] == variant.Properties["action"].Const {
				return variant.validate(v, path)
			}
		}
		return fmt.Errorf("%s.action: invalid action", path)
	}
	switch s.Type {
	case "object":
		m, ok := v.(map[string]any)
		if !ok {
			return bad()
		}
		for _, k := range s.Required {
			if _, ok := m[k]; !ok {
				return fmt.Errorf("%s.%s: required", path, k)
			}
		}
		for k, val := range m {
			p := s.Properties[k]
			if p == nil {
				return fmt.Errorf("%s: unknown field", path)
			}
			if err := p.validate(val, path+"."+k); err != nil {
				return err
			}
		}
	case "array":
		a, ok := v.([]any)
		if !ok || len(a) < s.MinItems || (s.MaxItems > 0 && len(a) > s.MaxItems) {
			return bad()
		}
		for i, item := range a {
			if err := s.Items.validate(item, fmt.Sprintf("%s[%d]", path, i+1)); err != nil {
				return err
			}
		}
	case "integer":
		n, ok := v.(int64)
		if !ok || n < s.Minimum || n > s.Maximum {
			return bad()
		}
	case "string":
		str, ok := v.(string)
		if !ok || len(str) < s.MinLength || (s.re != nil && !s.re.MatchString(str)) {
			return bad()
		}
		if s.Format == "date-time" {
			if _, err := time.Parse(time.RFC3339, str); err != nil {
				return bad()
			}
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return bad()
		}
	default:
		panic("unsupported schema type")
	}
	return nil
}
