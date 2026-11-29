// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build !assistant_embed

package router

import (
	"errors"
	"os"
	"path/filepath"
)

// Source builds use an explicitly configured, operator-owned development checkout.
func materializeAssistantRPC(_ string) (string, string, error) {
	dir := os.Getenv("ROUTER_ASSISTANT_DEV_DIR")
	if !filepath.IsAbs(dir) {
		return "", "", errors.New("set ROUTER_ASSISTANT_DEV_DIR to the absolute path of the prepared agent directory")
	}
	entry := filepath.Join(dir, filepath.FromSlash(assistantCLIEntry))
	extension := filepath.Join(dir, "router-extension.mjs")
	for _, file := range []string{entry, extension} {
		st, err := os.Stat(file)
		if err != nil {
			return "", "", err
		}
		if !st.Mode().IsRegular() {
			return "", "", errors.New("invalid development Pi installation")
		}
	}
	return entry, extension, nil
}
