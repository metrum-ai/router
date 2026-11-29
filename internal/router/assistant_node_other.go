// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build !assistant_embed || !linux || !amd64

package router

import (
	"errors"
	"os"
)

const hasEmbeddedNode = false

func assistantRuntimeOwned(os.FileInfo) bool { return true }

func embeddedNodeExecutable(string) (string, error) {
	return "", errors.New("embedded Node is available only in assistant_embed linux/amd64 builds")
}
