// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/metrum-ai/router/internal/stream"
)

func proxyResponsesSSE(ctx context.Context, w http.ResponseWriter, body io.Reader, dialect, model string, maxBytes int64, rc *requestContext, transforms ...IdentifierTransform) (nativeStreamResult, error) {
	t := &stream.Responses{PublicModel: rc.publicModel()}
	if len(transforms) > 0 {
		t.IDs = transforms[0]
	}
	defer func() {
		if rc != nil {
			rc.rec.StreamUnknownEvents += t.UnknownEvents
		}
	}()
	return runResponsesStream(ctx, w, body, model, maxBytes, rc, t)
}

// runResponsesStream owns the lifecycle, including panic recovery and exactly one Finish.
func runResponsesStream(ctx context.Context, w http.ResponseWriter, body io.Reader, model string, maxBytes int64, rc *requestContext, t stream.StreamTranslator) (result nativeStreamResult, retErr error) {
	result.Response = &IRResponse{Model: model, Streamed: true}
	if rc != nil {
		body = &firstByteReader{reader: body, onFirst: func() {
			rc.trace("upstream_first_byte", "", Target{}, 0, 0, "", false, durationMillis(time.Since(rc.start)))
		}}
	}
	if rc != nil && rc.affinityCapture != nil {
		if native, ok := t.(*stream.Responses); ok {
			native.OnResponseID = rc.affinityCapture
		}
	}
	f := stream.NewFramer(body, maxBytes, rc.sseLineLimit())
	f.SetLineBufferBudget(rc.sseLineBudget())
	reason := stream.StopError
	var started time.Time
	emit := func(events []stream.Event) error {
		for _, incoming := range events {
			if err := ctx.Err(); err != nil {
				return err
			}
			toWrite := []stream.Event{incoming}
			if rc != nil && rc.streamToolCallHold != nil {
				var err error
				toWrite, err = rc.streamToolCallHold.apply(incoming)
				if err != nil {
					return err
				}
			}
			if rc != nil && rc.secretStreamDLP != nil {
				var err error
				toWrite, err = rc.secretStreamDLP.filterEvents(toWrite)
				if err != nil {
					return upstreamError{Class: "secret_dlp_stream_filter_error", Message: "stream secret inspection failed", Retryable: !result.Committed, Fallbackable: !result.Committed, Committed: result.Committed, Err: err}
				}
			}
			for _, e := range toWrite {
				// Only terminal metadata is retained, never deltas or complete output items.
				if e.Type == "response.completed" || e.Type == "response.failed" || e.Type == "response.incomplete" {
					accumulateNativeSSE(result.Response, "openai-responses", e.Frame())
					if rc.publicModel() != "" {
						// Caller frames carry the public group; keep the upstream
						// model on the IR response for usage and diagnostics.
						result.Response.Model = model
					}
				}
				if !result.Committed {
					w.Header().Set("Content-Type", "text/event-stream")
					w.Header().Set("Cache-Control", "no-cache")
					w.Header().Set("X-Accel-Buffering", "no")
				}
				// A failed/partial Write can still put bytes on the wire: forbid fallback.
				result.Committed = true
				// Opaque reasoning provenance (#622): bind provider-owned values to
				// the target that minted them before the caller sees them.
				if rc != nil && rc.wrapStreamFrame != nil {
					e.Data = rc.wrapStreamFrame(e.Data)
				}
				// This handler writes protocol frames with the text/event-stream content type.
				// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter
				if _, err := w.Write(e.Frame()); err != nil {
					return upstreamError{Class: "downstream_write_error", Message: "downstream stream write failed", Canceled: true, Committed: true, Err: err}
				}
				if err := http.NewResponseController(w).Flush(); err != nil {
					return upstreamError{Class: "downstream_write_error", Message: "downstream stream flush failed", Canceled: true, Committed: true, Err: err}
				}
				if started.IsZero() {
					started = time.Now()
					if rc != nil {
						ms := durationMillis(time.Since(rc.start))
						rc.rec.TTFBMS = &ms
						rc.trace("downstream_first_frame", "", Target{}, 0, 0, "", false, ms)
					}
				}
			}
			if rc != nil && rc.streamToolCallHold != nil {
				rc.streamToolCallHold.releaseEmitted()
			}
		}
		return nil
	}
	defer func() {
		if recover() != nil {
			retErr = upstreamError{Class: "stream_translator_error", Message: "stream translator panicked", Committed: result.Committed}
		}
		if ctx.Err() != nil {
			reason = stream.StopCancel
		}
		var events []stream.Event
		var finishErr error
		func() {
			defer func() {
				if recover() != nil {
					finishErr = upstreamError{Class: "stream_translator_error", Message: "stream translator Finish panicked"}
				}
			}()
			u := result.Response.Usage
			events, finishErr = t.Finish(reason, stream.Usage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, TotalTokens: u.TotalTokens, ReasoningTokens: u.ReasoningTokens, CachedInputTokens: u.CachedInputTokens, CacheWriteInputTokens: u.CacheWriteInputTokens})
		}()
		if finishErr == nil && ctx.Err() == nil {
			finishErr = emit(events)
		}
		if finishErr == nil && rc != nil && rc.streamToolCallHold != nil && rc.streamToolCallHold.pending() {
			finishErr = upstreamError{Class: "tool_call_hold_incomplete", Message: "stream translator finished with an incomplete held tool call", Committed: result.Committed, Fallbackable: false}
		}
		if retErr == nil {
			retErr = finishErr
		}
		result.Bytes = f.Bytes
		if retErr != nil {
			var ue upstreamError
			if !errors.As(retErr, &ue) {
				ue = classifyContextOrNetworkError(ctx, ctx, retErr)
			}
			ue.Committed = result.Committed
			retErr = ue
		}
		if rc != nil && !started.IsZero() {
			ms := durationMillis(time.Since(started))
			rc.rec.DownstreamMS = &ms
		}
		// Finish may emit the terminal tool-use event that releases a held call.
		// Keep reservations through that write; reset also releases reservations
		// when that final write fails or the translator leaves data held.
		if rc != nil && rc.streamToolCallHold != nil {
			rc.streamToolCallHold.reset()
		}
	}()
	estimate := stream.TokenEstimate{}
	if rc != nil && rc.rec.TokenEstimate != nil {
		u := rc.rec.TokenEstimate
		estimate = stream.TokenEstimate{InputTokens: u.EstimatedTotalInputTokens, TotalReserved: u.TotalReservedTokens, OutputCapTokens: u.RequestedOutputCapTokens, ToolSchemaTokens: u.EstimatedToolSchemaTokens, ImageTokens: u.EstimatedImageTokens}
	}
	events, err := t.Begin(estimate)
	if err != nil {
		return result, err
	}
	if err = emit(events); err != nil {
		return result, err
	}
	for {
		if err = ctx.Err(); err != nil {
			return result, err
		}
		var up stream.Event
		up, err = f.Next()
		if err != nil {
			if errors.Is(err, stream.ErrFrameTooLarge) {
				return result, upstreamError{Class: "upstream_frame_too_large", Message: "upstream SSE line exceeds configured max_sse_line_bytes", Retryable: !result.Committed, Committed: result.Committed}
			}
			if errors.Is(err, stream.ErrLineBufferBudget) {
				return result, upstreamError{Class: "upstream_stream_buffer_limit", Message: "process-wide SSE line buffer budget exhausted", Retryable: !result.Committed, Committed: result.Committed}
			}
			if errors.Is(err, stream.ErrLimit) {
				return result, upstreamError{Class: "upstream_response_too_large", Message: "upstream response exceeded configured size limit"}
			}
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				if rc != nil && rc.streamToolCallHold != nil && rc.streamToolCallHold.pending() {
					return result, upstreamError{Class: "tool_call_hold_incomplete", Message: "Responses stream ended before a tool-call inspection terminal", Retryable: !result.Committed, Fallbackable: false, Committed: result.Committed}
				}
				class := "empty_stream"
				if result.Committed {
					class = "stream_interrupted"
				}
				return result, upstreamError{Class: class, Message: "upstream stream ended before terminal event", Retryable: true}
			}
			return result, err
		}
		var events []stream.Event
		func() {
			// The framer transfers its line reservation to the event. Keep it
			// through translation and downstream emission, and release on every
			// return path (including translator and client write errors).
			defer up.ReleaseLineBufferBudget()
			events, err = t.Next(up)
			if accounting, ok := t.(interface{ UsageSnapshot() stream.Usage }); ok {
				u := accounting.UsageSnapshot()
				mergeStreamUsage(&result.Response.Usage, Usage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, TotalTokens: u.TotalTokens, ReasoningTokens: u.ReasoningTokens, CachedInputTokens: u.CachedInputTokens, CacheWriteInputTokens: u.CacheWriteInputTokens})
			}
			if err != nil && !errors.Is(err, stream.ErrTerminal) {
				if rc != nil && rc.affinity != nil && rc.affinity.failed {
					err = upstreamError{Class: "response_affinity_store_failed", Message: "stored response affinity could not be persisted", Retryable: false, Fallbackable: false, Err: err}
				} else {
					err = upstreamError{Class: "stream_translator_error", Message: "invalid upstream stream event", Err: err}
				}
				return
			}
			if writeErr := emit(events); writeErr != nil {
				err = writeErr
			}
		}()
		if err != nil && !errors.Is(err, stream.ErrTerminal) {
			return result, err
		}
		if errors.Is(err, stream.ErrTerminal) {
			result.Done = true
			result.Terminal = true
			reason = stream.StopComplete
			state := "completed"
			for _, e := range events {
				switch e.Type {
				case "error", "response.failed":
					reason = stream.StopError
					state = "failed"
				case "response.incomplete":
					state = "incomplete"
				}
			}
			if rc != nil && rc.affinityTerminal != nil {
				rc.affinityTerminal(state)
			}
			return result, nil
		}
	}
}

func proxyChatUpstreamToResponsesCallerSSE(ctx context.Context, w http.ResponseWriter, body io.Reader, dialect, model string, maxBytes int64, rc *requestContext, transforms ...IdentifierTransform) (nativeStreamResult, error) {
	t := &stream.ChatUpstreamToResponsesCaller{ResponseID: "resp_" + requestID(), Model: model, PublicModel: rc.publicModel(), CreatedAt: time.Now().Unix()}
	if len(transforms) > 0 {
		t.IDs = transforms[0]
	}
	return runResponsesStream(ctx, w, body, model, maxBytes, rc, t)
}

func proxyResponsesUpstreamToChatCallerSSE(ctx context.Context, w http.ResponseWriter, body io.Reader, dialect, model string, maxBytes int64, rc *requestContext, transforms ...IdentifierTransform) (nativeStreamResult, error) {
	t := &stream.ResponsesUpstreamToChatCaller{Model: model, PublicModel: rc.publicModel()}
	if len(transforms) > 0 {
		t.IDs = transforms[0]
	}
	result, err := runResponsesStream(ctx, w, body, model, maxBytes, rc, t)
	result.Response.ID = t.ResponseID
	return result, err
}
