// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

// Package agent provides the router-owned RPC extension to external Pi processes.
package agent

import _ "embed"

//go:embed router-extension.mjs
var RouterExtension string
