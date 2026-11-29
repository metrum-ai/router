// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"

	"github.com/metrum-ai/router/internal/smartrouterctl"
	"github.com/metrum-ai/router/internal/structuredfile"
)

const structuredMediaType = "application/vnd.metrum.router.structured+json"

func structuredExport(api *adminAPIFlags, kind, destination string) error {
	var route, accept string
	switch kind {
	case "ReportSummary":
		route, accept = "/admin/v1/reports/export.md", structuredMediaType
	case "ProviderConfiguration":
		route, accept = "/admin/v1/providers", "application/json"
	default:
		return errors.New("export requires --kind ReportSummary or ProviderConfiguration")
	}
	if _, err := os.Lstat(destination); err == nil {
		return errors.New("export destination already exists")
	} else if !os.IsNotExist(err) {
		return err
	}
	client, err := smartrouterctl.NewAdminAPIClientWithSocket(*api.routerURL, *api.adminKeyFile, *api.socketPath)
	if err != nil {
		return err
	}
	raw, status, headers, err := client.DoWithHeadersLimit(http.MethodGet, route, nil, map[string]string{"Accept": accept}, structuredfile.MaxFileBytes)
	if err != nil || status != http.StatusOK {
		if status >= 300 {
			return fmt.Errorf("export request failed (HTTP %d)", status)
		}
		return errors.New("export response unavailable or incomplete")
	}
	if len(raw) > structuredfile.MaxFileBytes {
		return errors.New("export source exceeds file size limit")
	}
	if kind == "ProviderConfiguration" {
		raw, err = structuredfile.Export(kind, raw)
		if err != nil {
			return errors.New("invalid provider configuration response")
		}
	} else {
		media, _, err := mime.ParseMediaType(headers.Get("Content-Type"))
		if err != nil || media != structuredMediaType {
			return errors.New("server did not negotiate structured report export")
		}
		if structuredfile.ValidateExport(kind, raw) != nil {
			return errors.New("invalid structured report response")
		}
	}
	if len(raw) > structuredfile.MaxFileBytes {
		return errors.New("export exceeds file size limit")
	}
	// Link a complete private file into place. A competing creator always wins.
	f, err := os.CreateTemp(filepath.Dir(destination), ".routerctl-export-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(raw)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return os.Link(f.Name(), destination)
}
