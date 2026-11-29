// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package router

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdminUnixSocketListenerRejectsUnsafeParent(t *testing.T) {
	for _, mode := range []os.FileMode{0755, 0770, 0777, os.ModeSticky | 0777} {
		t.Run(fmt.Sprintf("%o", mode), func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Chmod(dir, mode); err != nil {
				t.Fatal(err)
			}
			if _, err := listenAdminUnixSocket(filepath.Join(dir, "admin.sock")); err == nil || !strings.Contains(err.Error(), "0700") {
				t.Fatalf("listener in parent with mode %o: %v", mode, err)
			}
		})
	}
}
