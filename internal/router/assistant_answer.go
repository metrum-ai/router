// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"unicode"
	"unicode/utf8"
)

// Hold the unfinished sentence until the next boundary or a successful end.
// A period at a transport chunk boundary may still be part of a decimal or ID.
type assistantAnswer struct {
	pending  bytes.Buffer
	emit     func(string)
	size     int
	readable bool
	overflow bool
}

func sentenceEnd(p []byte) bool {
	for len(p) > 0 {
		r, n := utf8.DecodeLastRune(p)
		switch r {
		case '.', '!', '?', '。', '！', '？':
			return true
		case '"', '\'', '”', '’', ')', ']', '*', '_', '`':
			p = p[:len(p)-n]
		default:
			return false
		}
	}
	return false
}

func readableSentence(p []byte) bool {
	return bytes.IndexFunc(p, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) >= 0
}

func (a *assistantAnswer) write(s string) {
	if a.overflow {
		return
	}
	if len(s) > assistantModelBytes-a.size {
		a.overflow = true
		return
	}
	a.size += len(s)
	for _, r := range s {
		if unicode.IsSpace(r) && sentenceEnd(a.pending.Bytes()) && readableSentence(a.pending.Bytes()) {
			a.commit()
		}
		a.pending.WriteRune(r)
	}
}

func (a *assistantAnswer) commit() {
	if a.pending.Len() == 0 {
		return
	}
	s := a.pending.String()
	if readableSentence(a.pending.Bytes()) {
		a.readable = true
	}
	a.pending.Reset()
	a.emit(s)
}

// Called on the ordered text stream before a reserved final attempt, and
// again on a verified length terminal. Never join two interrupted fragments.
func (a *assistantAnswer) interrupt() {
	if sentenceEnd(bytes.TrimSpace(a.pending.Bytes())) && readableSentence(a.pending.Bytes()) {
		a.commit()
	}
	a.pending.Reset()
	if a.readable {
		a.pending.WriteString("\n\n")
	}
}

type assistantAnswerInterruptKey struct{}
