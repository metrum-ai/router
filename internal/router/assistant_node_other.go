// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build !assistant_embed || !linux || !amd64

package router

import (
	"errors"
)

const hasEmbeddedNode = false

func embeddedNodeExecutable(string) (string, error) {
	return "", errors.New("embedded Node is available only in assistant_embed linux/amd64 builds")
}
