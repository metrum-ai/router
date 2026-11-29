// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build !unix

package router

import (
	"errors"
	"os"
)

func repairAssistantDir(string, os.FileInfo) error {
	return errors.New("unsupported assistant directory mode")
}
