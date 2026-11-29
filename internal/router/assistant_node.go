// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"errors"
	"os/exec"
	"path/filepath"
)

func assistantNodeExecutable(dataDir, mode string) (string, error) {
	switch mode {
	case "", "auto":
		if hasEmbeddedNode {
			return embeddedNodeExecutable(dataDir)
		}
	case "embedded":
		return embeddedNodeExecutable(dataDir)
	case "system":
	default:
		return "", errors.New("unknown assistant runtime")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(node) {
		return "", errors.New("system Node path must be absolute")
	}
	return node, nil
}
