// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import "encoding/json"

// Describe the join once for all rows. Dispatch resolves and authorizes the
// selected caller independently when the model follows the link.
func callerQuotaDetailLink(source string, available map[string]bool) json.RawMessage {
	if !available["getCallerQuota"] {
		return nil
	}
	switch source {
	case "listCallers":
		return json.RawMessage(`{"operation":"getCallerQuota","arguments_from_row":{"id":"id"}}`)
	case "getCallerQuotaPivot":
		return json.RawMessage(`{"operation":"getCallerQuota","arguments_from_row":{"id":"callerKey"}}`)
	default:
		return nil
	}
}
