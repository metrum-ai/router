// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

var errRouterRestarting = assistantFailure{class: "router-restarting", reason: "The router restarted while answering. Ask again."}

type assistantDrain struct {
	ordinary atomic.Int64
	mu       sync.Mutex
	stopping bool
	active   map[*context.CancelCauseFunc]struct{}
	empty    chan struct{}
}

func (d *assistantDrain) begin(parent context.Context) (context.Context, func(), bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopping {
		return nil, nil, false
	}
	if state, ok := parent.Value(servingRequestKey{}).(*servingRequest); ok {
		if state.assistant.CompareAndSwap(false, true) {
			d.ordinary.Add(-1)
		}
	}
	ctx, cancel := context.WithCancelCause(parent)
	if len(d.active) == 0 {
		d.active = make(map[*context.CancelCauseFunc]struct{})
		d.empty = make(chan struct{})
	}
	d.active[&cancel] = struct{}{}
	return ctx, func() {
		cancel(nil)
		d.mu.Lock()
		defer d.mu.Unlock()
		delete(d.active, &cancel)
		if len(d.active) == 0 {
			close(d.empty)
		}
	}, true
}

// BeginAssistantShutdown closes admission synchronously. Existing handlers own
// their response writers until the terminal event has been flushed.
func (s *Service) BeginAssistantShutdown() <-chan struct{} {
	d := &s.assistantDrain
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopping = true
	if len(d.active) == 0 {
		done := make(chan struct{})
		close(done)
		return done
	}
	empty := d.empty
	grace, _ := time.ParseDuration(s.cfg.Server.AdminReports.Assistant.ShutdownGrace)
	go func() {
		timer := time.NewTimer(grace)
		defer timer.Stop()
		select {
		case <-empty:
			return
		case <-timer.C:
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		for cancel := range d.active {
			(*cancel)(errRouterRestarting)
		}
	}()
	return empty
}

// servingRequest marks requests governed by the independent assistant deadline.
type servingRequest struct{ assistant atomic.Bool }
type servingRequestKey struct{}

func (s *Service) ServingHandlerUntil(inferenceDeadline context.Context) http.Handler {
	next := s.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state := new(servingRequest)
		s.assistantDrain.ordinary.Add(1)
		defer func() {
			if !state.assistant.Load() {
				s.assistantDrain.ordinary.Add(-1)
			}
		}()
		ctx, cancel := context.WithCancel(context.WithValue(r.Context(), servingRequestKey{}, state))
		defer cancel()
		stop := context.AfterFunc(inferenceDeadline, func() {
			if !state.assistant.Load() {
				cancel()
			}
		})
		defer stop()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// HasOrdinaryServingRequests reports whether the original serving drain timed out on non-assistant work.
func (s *Service) HasOrdinaryServingRequests() bool { return s.assistantDrain.ordinary.Load() > 0 }
