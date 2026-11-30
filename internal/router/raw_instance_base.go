// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"os"
	"path/filepath"
	"strings"
)

// ResolveRawInstanceBaseDir expands the data directory of an unexpanded YAML
// document for offline I/O without rewriting the operator's configuration.
func ResolveRawInstanceBaseDir(configPath, dataDir string) (string, error) {
	if strings.Contains(dataDir, "$") {
		if err := loadEnvJSON(filepath.Join(filepath.Dir(configPath), "env.json")); err != nil {
			return "", err
		}
		dataDir = os.ExpandEnv(dataDir)
	}
	return ResolveInstanceBaseDir(configPath, dataDir)
}
