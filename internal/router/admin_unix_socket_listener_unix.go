// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package router

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

func listenAdminUnixSocket(path string) (*net.UnixListener, error) {
	parent := filepath.Dir(path)
	dir, err := os.Lstat(parent)
	if err != nil {
		return nil, fmt.Errorf("admin unix socket parent: %w", err)
	}
	if !dir.IsDir() {
		return nil, fmt.Errorf("admin unix socket parent is not a directory")
	}
	// The private parent prevents other users reaching the socket until
	// AdminPlane applies the configured permissions before Serve.
	if dir.Mode().Perm() != 0700 || dir.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, fmt.Errorf("admin unix socket parent must be owned by the service user with mode 0700")
	}

	ln, listenErr := net.Listen("unix", path)
	if listenErr == nil {
		return ln.(*net.UnixListener), nil
	}
	if !isAddressInUse(listenErr) {
		return nil, listenErr
	}
	current, statErr := os.Lstat(path)
	if statErr != nil || current.Mode()&os.ModeSocket == 0 {
		return nil, listenErr
	}
	conn, dialErr := net.DialTimeout("unix", path, 250*time.Millisecond)
	if dialErr == nil {
		_ = conn.Close()
		return nil, fmt.Errorf("another process owns this path: admin unix socket %q", path)
	}
	if !isConnectionRefused(dialErr) {
		return nil, fmt.Errorf("admin unix socket path %q exists and could not be verified stale: %w", path, dialErr)
	}
	if latest, err := os.Lstat(path); err != nil || latest.Mode()&os.ModeSocket == 0 || !os.SameFile(current, latest) {
		return nil, fmt.Errorf("admin unix socket path changed while checking stale socket")
	}
	if err := os.Remove(path); err != nil {
		return nil, fmt.Errorf("remove stale admin unix socket %q: %w", path, err)
	}
	ln, listenErr = net.Listen("unix", path)
	if listenErr != nil {
		return nil, fmt.Errorf("rebind stale admin unix socket %q: %w", path, listenErr)
	}
	return ln.(*net.UnixListener), nil
}

func isAddressInUse(err error) bool {
	return err != nil && (os.IsExist(err) || containsErrno(err, syscall.EADDRINUSE))
}

func isConnectionRefused(err error) bool {
	return err != nil && containsErrno(err, syscall.ECONNREFUSED)
}

func containsErrno(err error, target syscall.Errno) bool {
	for err != nil {
		if errno, ok := err.(syscall.Errno); ok && errno == target {
			return true
		}
		unwrapped, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = unwrapped.Unwrap()
	}
	return false
}
