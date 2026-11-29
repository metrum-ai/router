// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

func assistantAgentRoot(base string) (string, error) {
	if !filepath.IsAbs(base) {
		return "", errors.New("assistant requires an absolute instance base")
	}
	if err := os.MkdirAll(base, 0700); err != nil {
		return "", err
	}
	st, err := os.Lstat(base)
	if err != nil {
		return "", err
	}
	if !st.IsDir() || !assistantRuntimeOwned(st) || st.Mode().Perm()&0022 != 0 {
		return "", errors.New("assistant instance base must be writable only by its owner")
	}
	return privateAssistantDir(base, "agent")
}

func privateAssistantDir(parent, name string) (string, error) {
	path := filepath.Join(parent, name)
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	st, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if (name == "agent" || name == "runtime") && st.Mode() == os.ModeDir|0600 {
		if err := repairAssistantDir(path, st); err != nil {
			return "", err
		}
		return path, nil
	}
	if !st.IsDir() || !assistantRuntimeOwned(st) || st.Mode().Perm() != 0700 {
		return "", errors.New("assistant directory must be private and service-owned")
	}
	return path, nil
}
