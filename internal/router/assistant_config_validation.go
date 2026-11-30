// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"strings"
)

func validCatalogSegment(value string) bool {
	return consoleResourceID.MatchString(value) && !strings.HasPrefix(value, "sk-") && !strings.HasPrefix(value, "rtr_") && !jsonContainsSecretShape(value)
}
