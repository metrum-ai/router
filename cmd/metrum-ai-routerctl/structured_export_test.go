// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/metrum-ai/router/internal/structuredfile"
)

const reportExportFixture = `{"apiVersion":"metrum.ai/router/v1","kind":"ReportSummary","records":[{"id":"summary","action":"export","body":{"requests":42}}]}`

func TestStructuredExport(t *testing.T) {
	t.Setenv("ROUTER_ADMIN_KEY", "test")
	for _, tc := range []struct{ kind, path, accept, source, want string }{
		{"ReportSummary", "/admin/v1/reports/export.md", structuredMediaType, reportExportFixture, reportExportFixture},
		{"ProviderConfiguration", "/admin/v1/providers", "application/json", `{"providers":[{"id":"alpha","provider":{"dialect":"openai","base_url":"private-marker","models":{"private-marker":{}},"api_key":"private-marker"}}]}`, `{"apiVersion":"metrum.ai/router/v1","kind":"ProviderConfiguration","records":[{"action":"export","body":{"dialect":"openai","model_count":1},"id":"alpha"}]}`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "GET" || r.URL.RequestURI() != tc.path || r.Header.Get("Accept") != tc.accept || r.Header.Get("Authorization") != "Bearer test" {
					t.Error("unexpected export request")
				}
				w.Header().Set("Content-Type", tc.accept+"; charset=utf-8")
				io.WriteString(w, tc.source)
			}))
			defer server.Close()
			path := filepath.Join(t.TempDir(), "export.json")
			args := []string{"export", "--kind", tc.kind, "--file", path, "--router-url", server.URL}
			var report bytes.Buffer
			if err := structuredCommand(args, &report); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(path)
			if err != nil || string(raw) != tc.want || report.Len() != 0 {
				t.Fatal("incorrect export")
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatal("incorrect file permissions")
			}
			if err := structuredCommand(args, &report); err == nil || calls.Load() != 1 {
				t.Fatal("existing destination accepted or extra API calls made")
			}
		})
	}
}

func TestStructuredExportRejectsUnsafeResponses(t *testing.T) {
	t.Setenv("ROUTER_ADMIN_KEY", "test")
	for _, tc := range []struct {
		name, kind, media, body string
		status                  int
	}{
		{"legacy", "ReportSummary", "text/markdown", reportExportFixture, 200},
		{"generic-json", "ReportSummary", "application/json", reportExportFixture, 200},
		{"denied", "ReportSummary", structuredMediaType, `{"error":{"type":"private-marker","message":"private-marker"}}`, 403},
		{"unexpected-field", "ReportSummary", structuredMediaType, strings.Replace(reportExportFixture, `"requests":42`, `"requests":42,"private-marker":123`, 1), 200},
		{"truncated-json", "ReportSummary", structuredMediaType, `{"private-marker"`, 200},
		{"oversize", "ReportSummary", structuredMediaType, reportExportFixture + strings.Repeat(" ", structuredfile.MaxFileBytes), 200},
		{"invalid-provider", "ProviderConfiguration", "application/json", `{"providers":"private-marker"}`, 200},
		{"oversize-provider", "ProviderConfiguration", "application/json", `{"providers":[]}` + strings.Repeat(" ", structuredfile.MaxFileBytes), 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", tc.media)
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer server.Close()
			dir := t.TempDir()
			var report bytes.Buffer
			err := structuredCommand([]string{"export", "--kind", tc.kind, "--file", filepath.Join(dir, "report.json"), "--router-url", server.URL}, &report)
			if err == nil || strings.Contains(err.Error(), "private-marker") || report.Len() != 0 || calls.Load() != 1 {
				t.Fatal("unsafe export failure")
			}
			if tc.status == 403 && !strings.Contains(err.Error(), "403") {
				t.Fatal("missing denial status")
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 0 {
				t.Fatal("failed export left files")
			}
		})
	}
}

func TestStructuredExportConcurrentDestination(t *testing.T) {
	t.Setenv("ROUTER_ADMIN_KEY", "test")
	dir := t.TempDir()
	path := filepath.Join(dir, "report.json")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := os.WriteFile(path, []byte("existing"), 0600); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", structuredMediaType)
		fmt.Fprint(w, reportExportFixture)
	}))
	defer server.Close()
	err := structuredCommand([]string{"export", "--kind", "ReportSummary", "--file", path, "--router-url", server.URL}, io.Discard)
	raw, readErr := os.ReadFile(path)
	entries, listErr := os.ReadDir(dir)
	if err == nil || readErr != nil || string(raw) != "existing" || listErr != nil || len(entries) != 1 {
		t.Fatal("destination collision mishandled")
	}
}
