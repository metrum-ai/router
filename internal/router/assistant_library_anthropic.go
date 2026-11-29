// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/metrum-ai/router/internal/stream"
	"io"
	"net/http"
)

func relayLibraryAnthropic(w http.ResponseWriter, r io.Reader, cap int) (Usage, error) {
	resp := IRResponse{}
	err := stream.VisitBoundedEvents(r, assistantModelBytes, func(data []byte) (bool, error) {
		var e struct {
			Type    string
			Message struct{ Usage map[string]any }
			Usage   map[string]any
		}
		if json.Unmarshal(data, &e) != nil {
			return false, errAssistantModel
		}
		switch e.Type {
		case "message_start":
			mergeAnthropicStreamUsage(&resp, e.Message.Usage)
		case "message_delta":
			mergeAnthropicStreamUsage(&resp, e.Usage)
		case "error":
			return false, errAssistantModel
		case "message_stop":
			if resp.Usage.OutputTokens > cap {
				return false, errAssistantTokens
			}
		}
		compact := new(bytes.Buffer)
		if json.Compact(compact, data) != nil {
			return false, errAssistantModel
		}
		if _, err := io.WriteString(w, "data: "+compact.String()+"\n\n"); err != nil {
			return false, errAssistantNetwork
		}
		if e.Type == "message_stop" {
			return true, nil
		}
		_ = http.NewResponseController(w).Flush()
		return false, nil
	})
	if errors.Is(err, stream.ErrLimit) || errors.Is(err, stream.ErrFrameTooLarge) {
		err = errAssistantSize
	} else if err != nil {
		var failure assistantFailure
		if !errors.As(err, &failure) {
			err = errAssistantModel
		}
	}
	u := resp.Usage
	if err != nil || u.OutputTokens <= 0 || u.TotalTokens < u.OutputTokens {
		u.OutputTokens = cap
		u.TotalTokens = cap
	}
	u.TotalTokens = min(u.TotalTokens, assistantModelBytes*2)
	return u, err
}
