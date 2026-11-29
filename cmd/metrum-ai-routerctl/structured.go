// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/metrum-ai/router/internal/smartrouterctl"
	"github.com/metrum-ai/router/internal/structuredfile"
)

type structuredCall struct {
	method, path string
	body         any
	secret       bool
}

func recordCall(kind string, r structuredfile.Record) (structuredCall, error) {
	id := url.PathEscape(r.ID)
	c := structuredCall{method: http.MethodPost, body: r.Body}
	switch kind {
	case "ProviderCredentials":
		c.method = http.MethodPut
		c.path = "/admin/v1/providers/" + id + "?reference_only=true"
	case "CallerQuotas":
		c.path = "/admin/v1/callers/" + id + "/quota"
	case "AdminCredentials":
		c.secret = true
		switch r.Action {
		case "issue":
			c.path = "/admin/v1/admin-keys"
		case "rotate":
			c.path = "/admin/v1/admin-keys/" + id + "/rotate"
		default:
			return c, errors.New("unsupported admin credential action")
		}
	case "CallerKeys":
		switch r.Action {
		case "issue":
			c.path = "/admin/v1/callers/issue"
			c.secret = true
		case "rotate":
			c.path = "/admin/v1/callers/" + id + "/" + r.Action
			c.body = nil
			c.secret = true
		default:
			return c, errors.New("unsupported caller action")
		}
	default:
		return c, errors.New("unsupported structured kind")
	}
	return c, nil
}

func structuredCommand(args []string, report io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: structured <template|validate|apply|export> --file FILE")
	}
	mode := args[0]
	flags := args[1:]
	if strings.HasPrefix(mode, "-") {
		mode = "validate"
		flags = args
	}
	fs, api := addAdminAPIFlags("structured " + mode)
	path := fs.String("file", "", "structured file path")
	kind := fs.String("kind", "", "template or export kind")
	schema := fs.Bool("schema", false, "write the template JSON Schema, including its examples")
	out := fs.String("out", "", "new private JSON file for issued credentials")
	confirm := fs.String("confirm", "", "type the confirmation shown by validate")
	fs.Parse(flags)
	if fs.NArg() != 0 || *path == "" {
		return errors.New("expected --file FILE")
	}
	if mode == "template" {
		data, err := structuredfile.Template(*kind)
		if err != nil {
			return err
		}
		if *schema {
			data, err = json.MarshalIndent(structuredfile.Schemas()[*kind], "", "  ")
			if err != nil {
				return err
			}
		}
		f, err := newStructuredOutput(*path)
		if err != nil {
			return err
		}
		_, err = f.Write(data)
		return errors.Join(err, f.Close())
	}
	if *schema {
		return errors.New("--schema requires template")
	}
	if mode == "export" {
		return structuredExport(api, *kind, *path)
	}
	if mode != "validate" && mode != "apply" {
		return errors.New("expected structured template, validate, apply or export")
	}
	f, err := os.Open(*path)
	if err != nil {
		return err
	}
	defer f.Close()
	format := filepath.Ext(*path)
	doc, err := structuredfile.Parse(f, format)
	if err != nil {
		return err
	}
	confirmation := doc.Confirmation()
	counts := map[string]int{}
	ids := make([]string, len(doc.Records))
	calls := make([]structuredCall, len(doc.Records))
	sensitive := false
	for i, r := range doc.Records {
		counts[r.Action]++
		ids[i] = r.ID
		if mode == "validate" {
			continue
		}
		calls[i], err = recordCall(doc.Kind, r)
		if err != nil {
			return err
		}
		sensitive = sensitive || calls[i].secret
	}
	enc := json.NewEncoder(report)
	if mode == "validate" {
		return enc.Encode(map[string]any{"kind": doc.Kind, "counts": counts, "ids": ids, "confirmation": confirmation})
	}
	if *confirm != confirmation {
		return errors.New("confirmation mismatch; run structured validate for the required text")
	}
	if sensitive && *out == "" {
		return errors.New("issued credentials require --out FILE")
	}
	client, err := smartrouterctl.NewAdminAPIClientWithSocket(*api.routerURL, *api.adminKeyFile, *api.socketPath)
	if err != nil {
		return err
	}
	var dest *os.File
	if sensitive {
		dest, err = newStructuredOutput(*out)
		if err != nil {
			return err
		}
		defer dest.Close()
	}
	var saved int
	if dest != nil {
		if _, err := fmt.Fprintf(dest, `{"apiVersion":"metrum.ai/router/v1","kind":%q,"records":[]}`, doc.Kind); err != nil {
			return err
		}
	}
	failed := false
	for i, c := range calls {
		r := doc.Records[i]
		headers := api.mutationHeaders()
		if *api.idempotencyKey != "" {
			headers["Idempotency-Key"] = fmt.Sprintf("%x", sha256.Sum256([]byte(*api.idempotencyKey+"\x00"+doc.Kind+"\x00"+r.Action+"\x00"+r.ID)))
		}
		status, outcome, credential := applyStructuredRecord(client, headers, c, doc.Kind, r)
		if credential != nil {
			if err := appendCredential(dest, saved, credential); err != nil {
				_ = enc.Encode(map[string]any{"id": r.ID, "action": r.Action, "status": status, "outcome": "applied_output_write_failed"})
				return err
			}
			saved++
		}
		failed = failed || outcome != "applied"
		if err := enc.Encode(map[string]any{"id": r.ID, "action": r.Action, "status": status, "outcome": outcome}); err != nil {
			return err
		}
	}
	if dest != nil && saved == 0 {
		// Failed batches have no credential download.
		created, err := dest.Stat()
		if err != nil {
			return err
		}
		current, err := os.Lstat(dest.Name())
		if err == nil && os.SameFile(created, current) {
			if err := os.Remove(dest.Name()); err != nil {
				return err
			}
		}
	}
	if failed {
		return errors.New("structured apply incomplete; review per-record results before retrying")
	}
	return nil
}

func newStructuredOutput(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
}

// Export only fields required to use the issued credential.
func exportCredential(kind string, r structuredfile.Record, data []byte) (map[string]any, bool) {
	var result struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
		Token  string `json:"token"`
		Caller struct {
			ID string `json:"id"`
		} `json:"caller"`
		CallerID string `json:"caller_id"`
	}
	if json.Unmarshal(data, &result) != nil {
		return nil, false
	}
	key, value, id := "token", result.Token, r.ID
	if kind == "CallerKeys" && r.Action == "issue" {
		id = result.Caller.ID
	} else if kind == "CallerKeys" && result.CallerID != "" {
		id = result.CallerID
	} else if result.ID != "" {
		id = result.ID
	}
	if kind == "AdminCredentials" {
		key, value = "secret", result.Secret
	}
	return map[string]any{"id": id, "action": "issued", "body": map[string]string{key: value}}, value != "" && id != ""
}

// Finish and sync the JSON envelope before issuing another one-time credential.
func appendCredential(dest *os.File, saved int, record map[string]any) error {
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if saved > 0 {
		raw = append([]byte{','}, raw...)
	}
	if _, err := dest.Seek(-2, io.SeekEnd); err != nil {
		return err
	}
	if _, err := dest.Write(append(raw, ']', '}')); err != nil {
		return err
	}
	return dest.Sync()
}

func applyStructuredRecord(client *smartrouterctl.AdminAPIClient, headers map[string]string, call structuredCall, kind string, r structuredfile.Record) (int, string, map[string]any) {
	if headers["If-Match"] == "" {
		etag, err := client.CurrentConfigETag()
		if err != nil {
			var apiErr *smartrouterctl.AdminAPIError
			if errors.As(err, &apiErr) {
				return apiErr.Status, "revision_unavailable", nil
			}
			return 0, "revision_unavailable", nil
		}
		headers["If-Match"] = etag
	}
	raw, status, err := client.Do(call.method, call.path, call.body, headers)
	if err != nil {
		if status == 0 || status < 300 {
			return status, "outcome_unknown", nil
		}
		return status, "failed", nil
	}
	if !call.secret {
		return status, "applied", nil
	}
	record, ok := exportCredential(kind, r, raw)
	if !ok {
		return status, "applied_credential_unavailable", nil
	}
	return status, "applied", record
}
