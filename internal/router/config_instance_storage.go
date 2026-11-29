// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"path/filepath"
	"strings"
)

// resolveInstanceStoragePaths applies to a serving copy, after defaults are set.
// The canonical document keeps relative filenames for replicas with different bases.
func (c *Config) resolveInstanceStoragePaths() {
	base := c.InstanceBaseDir()
	if base == "" {
		return
	}
	resolve := func(path *string) {
		if *path != "" && !filepath.IsAbs(*path) {
			*path = filepath.Join(base, *path)
		}
	}
	resolve(&c.StatePath)
	resolve(&c.Server.Logging.Path)
	resolve(&c.Server.Security.Events.Path)
	resolve(&c.Server.AdminAuth.Authorization.PolicyFile)
	if driver := c.Server.UsageDB.Driver; driver == "" || strings.EqualFold(driver, "sqlite") {
		resolve(&c.Server.UsageDB.Path)
	}
	if driver := c.Server.ConfigSource.Driver; driver == "" || strings.EqualFold(driver, "sqlite") {
		resolve(&c.Server.ConfigSource.Path)
	}
}
