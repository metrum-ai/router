// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"net"
	"sync"
)

// assistantPipeListener keeps the embedded model's streaming HTTP relay inside the process.
type assistantPipeListener struct {
	connections chan net.Conn
	closed      chan struct{}
	once        sync.Once
}

func newAssistantPipeListener() *assistantPipeListener {
	return &assistantPipeListener{connections: make(chan net.Conn), closed: make(chan struct{})}
}

func (p *assistantPipeListener) Addr() net.Addr { return assistantPipeAddress{} }

type assistantPipeAddress struct{}

func (assistantPipeAddress) Network() string { return "pipe" }
func (assistantPipeAddress) String() string  { return "assistant-relay.invalid" }

func (p *assistantPipeListener) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}
func (p *assistantPipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-p.connections:
		return c, nil
	case <-p.closed:
		return nil, net.ErrClosed
	}
}
func (p *assistantPipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case p.connections <- server:
		return client, nil
	case <-ctx.Done():
	case <-p.closed:
	}
	client.Close()
	server.Close()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, net.ErrClosed
}
