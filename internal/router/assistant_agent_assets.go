// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build assistant_embed

package router

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

//go:generate python3 ../../scripts/package_assistant_agent.py
//go:embed assistantassets/pi-agent.tar.gz
var assistantAgentArchive []byte

func assistantRuntimeRoot(dataDir string) (string, error) {
	if dataDir == "" {
		return "", errors.New("assistant data directory is required")
	}
	root, err := filepath.Abs(dataDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	st, err := os.Lstat(root)
	if err != nil {
		return "", err
	}
	if !assistantRuntimeOwned(st) || !st.IsDir() || st.Mode().Perm()&0022 != 0 {
		return "", errors.New("assistant data directory must be a directory writable only by its owner")
	}
	for _, part := range []string{"agent", "runtime"} {
		root = filepath.Join(root, part)
		if err := os.Mkdir(root, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		st, err := os.Lstat(root)
		if err != nil {
			return "", err
		}
		if st.Mode() == os.ModeDir|0600 {
			if err := repairAssistantDir(root, st); err != nil {
				return "", err
			}
		} else if !assistantRuntimeOwned(st) || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
			return "", fmt.Errorf("assistant runtime directory must be private: %s", root)
		}
	}
	return root, nil
}

func materializeAssistantRPC(dataDir string) (cli, extension string, err error) {
	digest := sha256.Sum256(assistantAgentArchive)
	extension, err = publishAssistantAsset(dataDir, fmt.Sprintf("%x", digest), "router-extension.mjs", processAssistantArchive)
	if err != nil {
		return "", "", err
	}
	return filepath.Join(filepath.Dir(extension), filepath.FromSlash(assistantCLIEntry)), extension, nil
}

func materializeAssistantAgent(dataDir string) (string, error) {
	cli, _, err := materializeAssistantRPC(dataDir)
	return cli, err
}

// Publish a complete tree by atomic rename; concurrent starters verify the winner.
func publishAssistantAsset(dataDir, key, name string, process func(string, bool) error) (string, error) {
	root, err := assistantRuntimeRoot(dataDir)
	if err != nil {
		return "", err
	}
	target := filepath.Join(root, key)
	entry := filepath.Join(target, name)
	verified := func() (string, error) {
		if err := process(target, false); err != nil {
			return "", fmt.Errorf("verify assistant runtime: %w", err)
		}
		return entry, nil
	}
	if _, err := os.Lstat(target); err == nil {
		return verified()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	stage, err := os.MkdirTemp(root, ".extract-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	if err := process(stage, true); err != nil {
		return "", err
	}
	if err := os.Rename(stage, target); err != nil {
		if _, statErr := os.Lstat(target); statErr == nil {
			return verified()
		}
		return "", err
	}
	return entry, nil
}

// On reuse, reject extra files as well as changes to expected files. Node's
// package resolution can be affected by an extra package.json or node_modules.
func processAssistantArchive(root string, extract bool) error {
	existing := map[string]bool{}
	if !extract {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if !info.IsDir() && !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
				return fmt.Errorf("invalid runtime file mode at %s", path)
			}
			if path != root {
				existing[path] = true
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	gz, err := gzip.NewReader(bytes.NewReader(assistantAgentArchive))
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Localize(h.Name)
		if err != nil || !filepath.IsLocal(rel) || h.Typeflag != tar.TypeReg {
			return errors.New("invalid embedded assistant runtime entry")
		}
		path := filepath.Join(root, rel)
		if extract {
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return err
			}
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				return err
			}
			_, err = io.CopyN(f, tr, h.Size)
			if err := errors.Join(err, f.Close()); err != nil {
				return err
			}
			continue
		}
		if !existing[path] {
			return fmt.Errorf("missing runtime file: %s", rel)
		}
		for p := path; p != root; p = filepath.Dir(p) {
			delete(existing, p)
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		actual := sha256.New()
		size, err := io.Copy(actual, io.LimitReader(f, h.Size+1))
		if err := errors.Join(err, f.Close()); err != nil {
			return err
		}
		expected := sha256.New()
		if _, err := io.CopyN(expected, tr, h.Size); err != nil {
			return err
		}
		if size != h.Size || !bytes.Equal(actual.Sum(nil), expected.Sum(nil)) {
			return fmt.Errorf("runtime file content mismatch: %s", rel)
		}
	}
	if len(existing) != 0 {
		return errors.New("unexpected file in assistant runtime")
	}
	return nil
}
