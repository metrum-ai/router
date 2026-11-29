// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package router

import (
	"errors"
	"os"
	"syscall"
)

// repairAssistantDir restores owner traversal on agent/ or runtime/ left by a
// concurrent socket bind in older releases. Chmod the verified descriptor.
func repairAssistantDir(path string, observed os.FileInfo) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	owner, ok := st.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != uint32(os.Geteuid()) || !os.SameFile(observed, st) {
		return errors.New("assistant directory owner or identity changed")
	}
	if st.Mode() == os.ModeDir|0700 {
		return nil
	} // A concurrent starter already repaired it.
	if st.Mode() != os.ModeDir|0600 {
		return errors.New("unexpected assistant directory mode")
	}
	return f.Chmod(0700)
}
