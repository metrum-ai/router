// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package smartrouterctl

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/metrum-ai/router/internal/router"
)

// InstanceFile resolves an offline operation's path against the selected instance.
func InstanceFile(cfg *router.Config, path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(cfg.InstanceBaseDir(), path)
}

func LoadInstanceUsageConfig(path string) (*router.Config, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("--config or ROUTER_CONFIG is required")
	}
	cfg, err := router.LoadConfigForServe(path)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(cfg.Server.UsageDB.Driver, "sqlite") {
		cfg.Server.UsageDB.Path = InstanceFile(cfg, cfg.Server.UsageDB.Path)
	}
	return cfg, nil
}
