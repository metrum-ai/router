// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/metrum-ai/router/internal/stream"
)

func nativeStreamEligible(req *IRRequest, callerDialect, upstreamDialect string) bool {
	if req == nil || !req.Stream || normalizeDialect(callerDialect) != normalizeDialect(upstreamDialect) {
		return false
	}
	switch normalizeDialect(upstreamDialect) {
	case "openai-chat", "openai-responses", "anthropic":
		return true
	default:
		return false
	}
}

func enableNativeUpstreamStream(raw []byte, req *IRRequest, dialect string, disableUsage ...bool) ([]byte, error) {
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	body["stream"] = true
	if normalizeDialect(dialect) == "openai-chat" {
		if req != nil && req.Raw != nil {
			if streamOptions, ok := req.Raw["stream_options"]; ok {
				body["stream_options"] = streamOptions
				return json.Marshal(body)
			}
		}
		if len(disableUsage) == 0 || !disableUsage[0] {
			body["stream_options"] = map[string]any{"include_usage": true}
		}
	}
	return json.Marshal(body)
}

// firstByteReader records when bytes are first returned by the upstream body.
// This is a router observation, not the provider's generation timestamp.
type firstByteReader struct {
	reader  io.Reader
	onFirst func()
}

func (r *firstByteReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if n > 0 && r.onFirst != nil {
		r.onFirst()
		r.onFirst = nil
	}
	return n, err
}

type nativeStreamResult struct {
	Response  *IRResponse
	Committed bool
	Done      bool
	Terminal  bool
	Bytes     int64
}

func proxyNativeSSE(ctx context.Context, w http.ResponseWriter, body io.Reader, dialect, model string, maxBytes int64, rc *requestContext, transforms ...IdentifierTransform) (nativeStreamResult, error) {
	result := nativeStreamResult{Response: &IRResponse{Model: model, Streamed: true}}
	rewriter := nativeIDRewriter{model: rc.publicModel()}
	if len(transforms) > 0 {
		rewriter.transform = transforms[0]
	}
	var downstreamStart time.Time
	defer func() {
		if rc != nil && rc.streamToolCallHold != nil {
			rc.streamToolCallHold.reset()
		}
		if rc != nil && !downstreamStart.IsZero() {
			duration := durationMillis(time.Since(downstreamStart))
			rc.rec.DownstreamMS = &duration
		}
	}()
	if maxBytes > 0 {
		body = io.LimitReader(body, maxBytes+1)
	}
	if rc != nil {
		body = &firstByteReader{reader: body, onFirst: func() {
			rc.trace("upstream_first_byte", "", Target{}, 0, 0, "", false, durationMillis(time.Since(rc.start)))
		}}
	}
	reader := bufio.NewReaderSize(body, 64<<10)
	var frame bytes.Buffer
	// Reservations move from each parsed line to the in-progress frame. Keep
	// them until the frame is emitted or discarded; every early return releases
	// any still-owned frame capacity. A downstream hold such as #929 acquires
	// its own reservation through stream.LineBufferBudget and releases it when
	// held data is emitted or discarded on timeout, cancellation, or error.
	var frameReserved int64
	defer func() { rc.releaseSSELineBuffer(frameReserved) }()
	for {
		if err := ctx.Err(); err != nil {
			upErr := classifyContextError(err)
			upErr.Committed = result.Committed
			return result, upErr
		}
		line, reserved, err := readNativeSSELine(reader, rc.sseLineLimit(), rc.sseLineBudget())
		if errors.Is(err, errNativeSSELineTooLarge) {
			return result, upstreamError{Class: "upstream_frame_too_large", Message: "upstream SSE line exceeds configured max_sse_line_bytes", Retryable: !result.Committed, Committed: result.Committed}
		}
		if errors.Is(err, errNativeSSELineBudget) {
			return result, upstreamError{Class: "upstream_stream_buffer_limit", Message: "process-wide SSE line buffer budget exhausted", Retryable: !result.Committed, Committed: result.Committed}
		}
		frameReserved += reserved
		if len(line) > 0 {
			result.Bytes += int64(len(line))
			if maxBytes > 0 && result.Bytes > maxBytes {
				return result, upstreamError{Class: "upstream_response_too_large", Message: "upstream response exceeded configured size limit", Committed: result.Committed, ResponseLen: result.Bytes}
			}
			// A small line can be returned directly from bufio.Reader without a
			// line-buffer reservation. The frame retains a copy of every appended
			// line, so reserve that growth separately and hold it until emission.
			if budget := rc.sseLineBudget(); budget != nil {
				if !budget.TryAcquire(int64(len(line))) {
					return result, upstreamError{Class: "upstream_stream_buffer_limit", Message: "process-wide SSE line buffer budget exhausted", Retryable: !result.Committed, Committed: result.Committed}
				}
				frameReserved += int64(len(line))
			}
			_, _ = frame.Write(line)
		}
		frameComplete := isSSEBlankLine(line)
		if frameComplete || (err == io.EOF && frame.Len() > 0) {
			rawFrame := append([]byte(nil), frame.Bytes()...)
			frame.Reset()
			done, terminal := accumulateNativeSSE(result.Response, dialect, rawFrame)
			if done {
				result.Done = true
			}
			if terminal {
				result.Terminal = true
			}
			if done && rc != nil && rc.streamToolCallHold != nil && rc.streamToolCallHold.pending() {
				return result, upstreamError{Class: "tool_call_hold_incomplete", Message: "upstream stream ended before a tool-call inspection terminal", Committed: result.Committed, Fallbackable: false}
			}
			// Meter upstream usage even when it was requested by the router, but
			// do not expose the usage-only chunk unless the caller opted in.
			if normalizeDialect(dialect) == "openai-chat" && rc != nil && !rc.chatStreamIncludeUsage && isChatUsageOnlyFrame(rawFrame) {
				rc.releaseSSELineBuffer(frameReserved)
				frameReserved = 0
				continue
			}
			frames := [][]byte{rawFrame}
			if rc != nil && rc.streamToolCallHold != nil {
				incoming := nativeStreamEvent(rawFrame)
				gated, gateErr := rc.streamToolCallHold.apply(incoming)
				if gateErr != nil {
					return result, gateErr
				}
				if len(gated) == 1 && gated[0].Name == incoming.Name && gated[0].Type == incoming.Type && bytes.Equal(gated[0].Data, incoming.Data) {
					// Comments, keep-alive frames and all other untouched SSE events
					// retain their exact wire representation (including id/retry).
					frames = [][]byte{rawFrame}
				} else {
					frames = frames[:0]
					for _, event := range gated {
						frames = append(frames, event.Frame())
					}
				}
			}
			if rc != nil && rc.secretStreamDLP != nil {
				filteredFrames := make([][]byte, 0, len(frames))
				for _, frame := range frames {
					filtered, filterErr := filterNativeSecretStreamFrame(frame, rc.secretStreamDLP)
					if filterErr != nil {
						return result, upstreamError{Class: "secret_dlp_stream_filter_error", Message: "stream secret inspection failed", Retryable: !result.Committed, Fallbackable: !result.Committed, Committed: result.Committed, Err: filterErr}
					}
					filteredFrames = append(filteredFrames, filtered...)
				}
				frames = filteredFrames
			}
			for _, outputFrame := range frames {
				firstFrame := !result.Committed
				if firstFrame {
					w.Header().Set("Content-Type", "text/event-stream")
					w.Header().Set("Cache-Control", "no-cache")
					w.Header().Set("X-Accel-Buffering", "no")
					w.Header().Set("Connection", "keep-alive")
					w.WriteHeader(http.StatusOK)
					result.Committed = true
					downstreamStart = time.Now()
				}
				outputFrame = rewriter.rewrite(outputFrame, dialect)
				if rc != nil && rc.wrapStreamFrame != nil {
					outputFrame = rc.wrapStreamFrame(outputFrame)
				}
				// This handler writes protocol frames with the text/event-stream content type.
				// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter
				if _, writeErr := w.Write(outputFrame); writeErr != nil {
					return result, upstreamError{Class: "downstream_write_error", Message: "downstream stream write failed", Canceled: true, Committed: true, Err: writeErr}
				}
				if flusher, ok := w.(http.Flusher); ok {
					flusher.Flush()
				}
				if firstFrame && rc != nil {
					ttfb := durationMillis(time.Since(rc.start))
					rc.rec.TTFBMS = &ttfb
					rc.trace("downstream_first_frame", "", Target{}, 0, 0, "", false, ttfb)
				}
			}
			if rc != nil && rc.streamToolCallHold != nil {
				rc.streamToolCallHold.releaseEmitted()
			}
			rc.releaseSSELineBuffer(frameReserved)
			frameReserved = 0
			if result.Done {
				return result, nil
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if rc != nil && rc.streamToolCallHold != nil && rc.streamToolCallHold.pending() {
					return result, upstreamError{Class: "tool_call_hold_incomplete", Message: "upstream stream ended before a tool-call inspection terminal", Committed: result.Committed, Fallbackable: false}
				}
				if !result.Committed {
					return result, upstreamError{Class: "empty_stream", Message: "upstream stream ended before an event", Retryable: true}
				}
				if !result.Done && !result.Terminal {
					return result, upstreamError{Class: "stream_interrupted", Message: "upstream stream ended before terminal event", Retryable: true, Committed: true}
				}
				return result, nil
			}
			upErr := classifyContextOrNetworkError(ctx, ctx, err)
			upErr.Committed = result.Committed
			return result, upErr
		}
	}
}

func nativeStreamEvent(frame []byte) stream.Event {
	event := stream.Event{Data: sseFrameData(frame)}
	for _, line := range bytes.Split(frame, []byte{'\n'}) {
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if bytes.HasPrefix(line, []byte("event:")) {
			event.Name = strings.TrimSpace(string(line[len("event:"):]))
		}
	}
	return event
}

func isChatUsageOnlyFrame(frame []byte) bool {
	var payload map[string]any
	if json.Unmarshal(sseFrameData(frame), &payload) != nil || payload["usage"] == nil {
		return false
	}
	choices, ok := payload["choices"].([]any)
	return ok && len(choices) == 0
}

func isSSEBlankLine(line []byte) bool {
	return len(bytes.TrimRight(line, "\r\n")) == 0 && len(line) > 0
}

func accumulateNativeSSE(resp *IRResponse, dialect string, frame []byte) (done, terminal bool) {
	if resp == nil {
		return false, false
	}
	data := sseFrameData(frame)
	if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
		isChat := normalizeDialect(dialect) == "openai-chat"
		return isChat, isChat
	}
	if len(data) == 0 {
		return false, false
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		return false, false
	}
	if id := strings.TrimSpace(stringValue(payload["id"])); id != "" {
		resp.ID = id
	}
	if upstreamModel := strings.TrimSpace(stringValue(payload["model"])); upstreamModel != "" {
		resp.Model = upstreamModel
	}
	switch normalizeDialect(dialect) {
	case "openai-chat":
		mergeStreamUsage(&resp.Usage, usageFromMap(payload["usage"]))
		for _, choiceValue := range valueAsSlice(payload["choices"]) {
			choice, _ := choiceValue.(map[string]any)
			if choice == nil {
				continue
			}
			if delta, ok := choice["delta"].(map[string]any); ok {
				resp.Text += contentToText(delta["content"])
			}
			if finishReason := stringValue(choice["finish_reason"]); finishReason != "" {
				resp.StopReason = finishReason
				terminal = true
			}
		}
	case "openai-responses":
		switch stringValue(payload["type"]) {
		case "response.output_text.delta":
			resp.Text += stringValue(payload["delta"])
		case "response.completed", "response.failed", "response.incomplete":
			if response, ok := payload["response"].(map[string]any); ok {
				if id := stringValue(response["id"]); id != "" {
					resp.ID = id
				}
				if upstreamModel := stringValue(response["model"]); upstreamModel != "" {
					resp.Model = upstreamModel
				}
				if status := stringValue(response["status"]); status != "" {
					resp.StopReason = status
				}
				mergeStreamUsage(&resp.Usage, usageFromMap(response["usage"]))
			}
			return true, true
		}
	case "anthropic":
		switch stringValue(payload["type"]) {
		case "message_start":
			if message, ok := payload["message"].(map[string]any); ok {
				if id := stringValue(message["id"]); id != "" {
					resp.ID = id
				}
				if upstreamModel := stringValue(message["model"]); upstreamModel != "" {
					resp.Model = upstreamModel
				}
				mergeAnthropicStreamUsage(resp, message["usage"])
			}
		case "content_block_delta":
			if delta, ok := payload["delta"].(map[string]any); ok && stringValue(delta["type"]) == "text_delta" {
				resp.Text += stringValue(delta["text"])
			}
		case "message_delta":
			if delta, ok := payload["delta"].(map[string]any); ok {
				resp.StopReason = stringValue(delta["stop_reason"])
			}
			mergeAnthropicStreamUsage(resp, payload["usage"])
		case "message_stop":
			return true, true
		}
	}
	return false, terminal
}

func sseFrameData(frame []byte) []byte {
	var lines []string
	for _, rawLine := range bytes.Split(frame, []byte{'\n'}) {
		line := strings.TrimSuffix(string(rawLine), "\r")
		if strings.HasPrefix(line, "data:") {
			lines = append(lines, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	return []byte(strings.Join(lines, "\n"))
}

func mergeAnthropicStreamUsage(resp *IRResponse, v any) {
	if resp.anthropicStreamUsage == nil {
		resp.anthropicStreamUsage = map[string]any{}
	}
	if m, ok := v.(map[string]any); ok {
		if _, breakdown := m["cache_creation"]; breakdown {
			if _, aggregate := m["cache_creation_input_tokens"]; !aggregate {
				delete(resp.anthropicStreamUsage, "cache_creation_input_tokens")
			}
		}
		for key, value := range m {
			resp.anthropicStreamUsage[key] = value
		}
	}
	resp.Usage = usageFromMap(resp.anthropicStreamUsage)
}

func mergeStreamUsage(dst *Usage, src Usage) {
	if dst == nil {
		return
	}
	if src.InputTokens != 0 {
		dst.InputTokens = src.InputTokens
	}
	if src.OutputTokens != 0 {
		dst.OutputTokens = src.OutputTokens
	}
	if src.TotalTokens != 0 {
		dst.TotalTokens = src.TotalTokens
	}
	if src.ReasoningTokens != nil {
		dst.ReasoningTokens = src.ReasoningTokens
	}
	if src.CacheWriteInputTokens != nil {
		dst.CacheWriteInputTokens = src.CacheWriteInputTokens
	}
	if src.CachedInputTokens != nil {
		dst.CachedInputTokens = src.CachedInputTokens
	}
	if src.InputImageTokens != 0 {
		dst.InputImageTokens = src.InputImageTokens
	}
	dst.Warnings = append(dst.Warnings, src.Warnings...)
	if dst.TotalTokens == 0 {
		dst.TotalTokens = dst.InputTokens + dst.OutputTokens
	}
}

func committedStreamError(err error) bool {
	var upstream upstreamError
	return errors.As(err, &upstream) && upstream.Committed
}

func streamErrorCode(err error) string {
	var upstream upstreamError
	if errors.As(err, &upstream) {
		if upstream.Canceled {
			return "client-canceled"
		}
		if upstream.Class != "" {
			return upstream.Class
		}
	}
	return fmt.Sprintf("%T", err)
}

// A fixed read buffer avoids allocating the configured ceiling for small streams.
// Check each fragment before copying it into the bounded line buffer.
var errNativeSSELineTooLarge = errors.New("upstream SSE line exceeds configured limit")

func (rc *requestContext) sseLineLimit() int {
	if rc != nil && rc.maxSSELineBytes > 0 {
		return rc.maxSSELineBytes
	}
	return defaultMaxSSELineBytes
}

func (rc *requestContext) sseLineBudget() *lineBufferBudget {
	if rc == nil {
		return nil
	}
	return rc.lineBufferBudget
}

func (rc *requestContext) releaseSSELineBuffer(reserved int64) {
	if rc != nil && rc.lineBufferBudget != nil && reserved > 0 {
		rc.lineBufferBudget.Release(reserved)
	}
}

func readNativeSSELine(reader *bufio.Reader, limit int, budget ...*lineBufferBudget) ([]byte, int64, error) {
	var lineBudget *lineBufferBudget
	if len(budget) > 0 {
		lineBudget = budget[0]
	}
	var line []byte
	var reserved int64
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(fragment) > limit-len(line) {
			if lineBudget != nil {
				lineBudget.Release(reserved)
			}
			return nil, 0, errNativeSSELineTooLarge
		}
		if len(line) == 0 && !errors.Is(err, bufio.ErrBufferFull) {
			return fragment, 0, err
		}
		need := len(line) + len(fragment)
		if need > cap(line) {
			newCap := cap(line) * 2
			if newCap < 256 {
				newCap = 256
			}
			if newCap < need {
				newCap = need
			}
			if newCap > limit {
				newCap = limit
			}
			if lineBudget != nil && !lineBudget.TryAcquire(int64(newCap)) {
				lineBudget.Release(reserved)
				return nil, 0, errNativeSSELineBudget
			}
			grown := make([]byte, len(line), newCap)
			copy(grown, line)
			if lineBudget != nil {
				lineBudget.Release(reserved)
			}
			reserved = int64(newCap)
			line = grown
		}
		line = append(line, fragment...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, reserved, err
		}
	}
}

var errNativeSSELineBudget = errors.New("process-wide SSE line buffer budget exhausted")
