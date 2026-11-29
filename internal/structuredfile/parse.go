// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package structuredfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

type Document struct {
	Kind    string
	Records []Record
}

// Confirmation is the exact phrase displayed by both trusted clients.
func (d Document) Confirmation() string {
	return fmt.Sprintf("APPLY %d %s", len(d.Records), d.Kind)
}

type Record struct {
	ID, Action string
	Body       map[string]any
}

var invalid = errors.New("invalid structured file")

// Parse validates the entire import before returning any records. The published
// schemas also describe issued credential records for downloads. Parse rejects
// the output-only "issued" action, including files mixing it with import actions.
func Parse(input io.Reader, format string) (Document, error) {
	format = strings.ToLower(strings.TrimPrefix(format, "."))
	if input == nil {
		return Document{}, invalid
	}
	if format == "csv" {
		return parseCSV(input)
	}
	data, err := io.ReadAll(io.LimitReader(input, MaxFileBytes+1))
	if err != nil || len(data) > MaxFileBytes || !utf8.Valid(data) {
		return Document{}, invalid
	}
	var raw any
	switch format {
	case "json":
		if !json.Valid(data) {
			return Document{}, invalid
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		raw, err = jsonValue(decoder, 0)
	case "yaml", "yml":
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		var root, extra yaml.Node
		if decoder.Decode(&root) != nil || len(root.Content) != 1 || decoder.Decode(&extra) != io.EOF {
			return Document{}, invalid
		}
		raw, err = yamlValue(root.Content[0], 0)
	default:
		return Document{}, errors.New("unsupported file format")
	}
	if err != nil {
		return Document{}, invalid
	}
	envelope, _ := raw.(map[string]any)
	kind, _ := envelope["kind"].(string)
	s := definitions[kind]
	if s == nil {
		return Document{}, errors.New("invalid kind")
	}
	if s.ReadOnly {
		return Document{}, errors.New("output-only kind")
	}
	if err := s.validate(raw, "document"); err != nil {
		return Document{}, err
	}
	doc := Document{Kind: kind}
	seen := map[string]bool{}
	for i, item := range envelope["records"].([]any) {
		rec := item.(map[string]any)
		if rec["action"] == "issued" {
			return Document{}, fmt.Errorf("record %d: output-only action", i+1)
		}
		id := rec["id"].(string)
		if seen[id] {
			return Document{}, fmt.Errorf("record %d: invalid or duplicate id", i+1)
		}
		seen[id] = true
		doc.Records = append(doc.Records, Record{id, rec["action"].(string), rec["body"].(map[string]any)})
	}
	return doc, nil
}

func parseCSV(input io.Reader) (Document, error) {
	rows, err := ParseQuotaCSV(input)
	if err != nil {
		return Document{}, err
	}
	doc := Document{Kind: "CallerQuotas"}
	for _, r := range rows {
		quota := map[string]any{
			"day":      map[string]any{"requests": r.DayRequests, "tokens": r.DayTokens},
			"month":    map[string]any{"requests": r.MonthRequests, "tokens": r.MonthTokens},
			"soft_pct": r.SoftPct,
		}
		doc.Records = append(doc.Records, Record{r.ID, "update", map[string]any{"quota": quota}})
	}
	return doc, nil
}

// Read tokens so repeated JSON object members cannot overwrite earlier values.
func jsonValue(d *json.Decoder, depth int) (any, error) {
	if depth > 32 {
		return nil, invalid
	}
	tok, err := d.Token()
	if err != nil {
		return nil, invalid
	}
	switch tok := tok.(type) {
	case json.Number:
		if n, err := tok.Int64(); err == nil {
			return n, nil
		}
		return tok, nil
	case json.Delim:
		var value any
		switch tok {
		case '{':
			m := map[string]any{}
			for d.More() {
				key, err := d.Token()
				k, ok := key.(string)
				if err != nil || !ok {
					return nil, invalid
				}
				if _, dup := m[k]; dup {
					return nil, invalid
				}
				m[k], err = jsonValue(d, depth+1)
				if err != nil {
					return nil, err
				}
			}
			value = m
		case '[':
			a := []any{}
			for d.More() {
				v, err := jsonValue(d, depth+1)
				if err != nil {
					return nil, err
				}
				a = append(a, v)
			}
			value = a
		default:
			return nil, invalid
		}
		_, err = d.Token()
		return value, err
	default:
		return tok, nil
	}
}

func yamlValue(n *yaml.Node, depth int) (any, error) {
	if depth > 32 || n.Anchor != "" || n.Style&yaml.TaggedStyle != 0 {
		return nil, invalid
	}
	switch n.Kind {
	case yaml.MappingNode:
		m := map[string]any{}
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || k.ShortTag() != "!!str" || k.Anchor != "" || k.Style&yaml.TaggedStyle != 0 {
				return nil, invalid
			}
			if _, dup := m[k.Value]; dup {
				return nil, invalid
			}
			v, err := yamlValue(n.Content[i+1], depth+1)
			if err != nil {
				return nil, err
			}
			m[k.Value] = v
		}
		return m, nil
	case yaml.SequenceNode:
		a := make([]any, 0, len(n.Content))
		for _, item := range n.Content {
			v, err := yamlValue(item, depth+1)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		return a, nil
	case yaml.ScalarNode:
		switch n.ShortTag() {
		case "!!str", "!!timestamp":
			return n.Value, nil
		case "!!int":
			var value int64
			if err := n.Decode(&value); err != nil {
				return nil, invalid
			}
			return value, nil
		case "!!bool":
			return strconv.ParseBool(strings.ToLower(n.Value))
		}
	}
	return nil, invalid
}
