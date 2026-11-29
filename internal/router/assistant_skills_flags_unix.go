// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package router

import "syscall"

const skillOpenFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK
