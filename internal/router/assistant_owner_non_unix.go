// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build !unix

package router

import (
	"os"
)

func assistantRuntimeOwned(info os.FileInfo) bool { return true }
