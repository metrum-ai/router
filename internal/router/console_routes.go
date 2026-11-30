// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// Classify browser paths before ServeMux can normalize them into a redirect.
func (s *Service) consoleHandler(next http.Handler) http.Handler {
	if s.cfg == nil {
		return next
	}
	root := cleanAdminReportsPrefix(s.cfg.Server.AdminReports.PathPrefix)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if root != "" && (p == root || strings.HasPrefix(p, root+"/")) && !strings.HasPrefix(p, "/admin/auth/") {
			s.handleConsole(w, r, root)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func consoleStaticFile(rel string) bool {
	if !strings.HasPrefix(rel, "/static/") || !fs.ValidPath(rel[1:]) {
		return false
	}
	info, err := fs.Stat(embeddedAdminReports, "admindist"+rel)
	return err == nil && info.Mode().IsRegular()
}

func consolePage(path string) bool {
	switch path {
	case "/", "/reports", "/reports/usage", "/reports/cfo", "/security":
		return true
	}
	if id, ok := strings.CutPrefix(path, "/requests/"); ok {
		return id != "" && !strings.Contains(id, "/")
	}
	return false
}

func reportAPI(path string) bool {
	switch path {
	case "/api/version", "/api/quota-status", "/api/summary", "/api/overview", "/api/savings", "/api/cfo", "/api/retention-status", "/api/provider-catalog-status", "/api/migrations", "/api/requests", "/api/request-evidence":
		return true
	}
	if id, ok := strings.CutPrefix(path, "/api/request/"); ok {
		return id != "" && !strings.Contains(id, "/")
	}
	_, ok := adminScalarEndpointSpecs(path)
	return ok
}

func securityAPI(path, method string) bool {
	if method == http.MethodPost {
		return path == "/api/security/containment"
	}
	switch path {
	case "/api/security/events", "/api/security/overview", "/api/security/csrf-token", "/api/security/containment-status", "/api/security/posture/latest":
		return true
	}
	return false
}

func (s *Service) handleConsole(w http.ResponseWriter, r *http.Request, root string) {
	rel := strings.TrimPrefix(r.URL.Path, root)
	nonCanonical := path.Clean(r.URL.Path) != strings.TrimSuffix(r.URL.Path, "/")
	if !s.cfg.Server.AdminReports.Enabled || nonCanonical || strings.Contains(strings.ToLower(r.URL.EscapedPath()), "%2f") {
		http.NotFound(w, r)
		return
	}
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	var route, redirect string
	legacy := rel
	if root == "/admin" {
		legacy = ""
		if strings.HasPrefix(rel, "/reports/") {
			legacy = strings.TrimPrefix(rel, "/reports")
		}
	}
	switch {
	case read && rel == "":
		route, redirect = "/", root+"/"
	case (r.Method == http.MethodGet && rel == "/api/assistant/forms") || (r.Method == http.MethodPost && (rel == "/api/assistant/forms/submit" || rel == "/api/assistant/forms/cancel")):
		route = rel
	case (rel == "/api/assistant/thread" || rel == "/api/assistant/approvals") && (r.Method == http.MethodGet || r.Method == http.MethodDelete):
		route = rel
	case read && (rel == "/api/assistant/info" || rel == "/api/assistant/csrf"), r.Method == http.MethodPost && (rel == "/api/assistant/apply" || rel == "/api/assistant/run" || rel == "/api/assistant/agent/default/run"):
		route = rel
	case read && consolePage(rel):
		route = rel
	case read && consoleStaticFile(rel):
		route = rel
	case read && strings.HasPrefix(rel, "/api/reports/"):
		tail := strings.TrimPrefix(rel, "/api/reports")
		switch tail {
		case "/export.md", "/cfo/export.md", "/cfo/export.csv":
			route = tail
		default:
			if reportAPI("/api" + tail) {
				route = "/api" + tail
			}
		}
	case read && (rel == "/api/security/export.md" || rel == "/api/security/export.csv" || rel == "/api/security/export.json"):
		route = strings.TrimPrefix(rel, "/api")
	case (read || r.Method == http.MethodPost) && securityAPI(rel, r.Method):
		route = rel
	case legacy != "":
		switch {
		case read && reportAPI(legacy), (read || r.Method == http.MethodPost) && securityAPI(legacy, r.Method):
			route = legacy
			w.Header().Set("Deprecation", "true")
		case read:
			switch legacy {
			case "/":
				route, redirect = "/reports", root+"/reports"
			case "/assistant":
				if root == "/admin" {
					route, redirect = "/", root+"/"
				}
			case "/usage":
				route, redirect = "/reports/usage", root+"/reports/usage"
			case "/export.md", "/cfo/export.csv", "/cfo/export.md", "/security/export.csv", "/security/export.md", "/security/export.json":
				route = legacy
				w.Header().Set("Deprecation", "true")
			}
		}
	}
	if route == "" {
		http.NotFound(w, r)
		return
	}
	s.dispatchAdminReport(w, r, root, route, redirect)
}
