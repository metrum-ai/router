// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"errors"
	"net/http"
)

// Only these host-defined messages may cross the tool boundary.
type assistantToolError struct {
	Class   string `json:"class"`
	Message string `json:"message"`
}

func (e assistantToolError) Error() string { return e.Message }

var (
	invalidToolArgs   = assistantToolError{"invalid-arguments", "Check the tool schema and retry with valid arguments."}
	forbiddenTool     = assistantToolError{"forbidden", "This session cannot access the requested data. Explain the missing access; do not retry through another tool."}
	missingToolData   = assistantToolError{"not-found", "The requested operation or report data was not found."}
	unavailableTool   = assistantToolError{"unavailable", "The report service is unavailable. Tell the user which read could not be completed, or retry that read later."}
	internalToolError = assistantToolError{"internal", "The router could not complete the read."}
)

func classifyAssistantToolError(err error) assistantToolError {
	var classified assistantToolError
	if errors.As(err, &classified) {
		return classified
	}
	if errors.Is(err, ErrAdminForbidden) {
		return forbiddenTool
	}
	if errors.Is(err, errVisualLayout) {
		return assistantToolError{"invalid-arguments", "The custom layout was rejected. Correct its markup or use render_chart with the original authorized read. If its fields cannot express the request, explain the limitation and ask before showing another chart."}
	}
	return internalToolError
}
func assistantToolHTTPError(status int) assistantToolError {
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return invalidToolArgs
	case http.StatusUnauthorized, http.StatusForbidden:
		return forbiddenTool
	case http.StatusNotFound:
		return missingToolData
	case http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return unavailableTool
	default:
		return internalToolError
	}
}
