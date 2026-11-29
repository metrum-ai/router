// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

// Package embeddedagent adapts the in-process agent library to router-owned capabilities.
package embeddedagent

import (
	"errors"
	"github.com/cloudwego/eino/adk"
	"net/http"
)

type Config struct {
	CheckpointStore                          adk.CheckPointStore
	CheckpointID                             string
	Model, API, ReasoningEffort, Instruction string
	MaxRounds, MaxToolCalls                  int
	Interrupted                              func()
	EncodeAnthropic                          func(map[string]any) ([]byte, error)
}
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}
type Relay struct {
	Transport    http.RoundTripper
	URL, Token   string
	Usage        func() int
	Failure      func() error
	Final        func() bool
	FinalPending func() bool
}

const assistantModelBytes = 256 << 10

var (
	ErrConfig  = errors.New("invalid embedded agent configuration")
	ErrSize    = errors.New("embedded message exceeds size limit")
	ErrModel   = errors.New("invalid model response")
	ErrTokens  = errors.New("model token limit reached")
	ErrNetwork = errors.New("provider connection failed")
)
