// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package agent

import "embed"

// Skills contains the same reviewed Markdown sources that operators can install for Pi.
//
//go:embed skills/*/SKILL.md
var Skills embed.FS
