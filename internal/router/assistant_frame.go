// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	_ "embed"
	"io"
	"net/http"
)

//go:embed assistantassets/frame.js
var assistantFrameBootstrap string

const assistantFramePolicy = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; font-src data:; connect-src 'none'; form-action 'none'; base-uri 'none'; frame-src 'none'; object-src 'none'"

// The frame navigates to its own document so the console can keep its strict
// script policy. No generated text, session data or URL enters this response.
func serveAssistantFrame(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", assistantFramePolicy+"; frame-ancestors 'self'; sandbox allow-scripts")
	io.WriteString(w, `<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="`+assistantFramePolicy+`"><script>`)
	io.WriteString(w, assistantFrameBootstrap)
	io.WriteString(w, `</script></head><body></body></html>`)
}
