// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build assistant_embed

package router

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

const hasEmbeddedNode = true

//go:embed assistantassets/node-linux-x64/node.gz
var assistantNodeGzip []byte

//go:embed assistantassets/node-linux-x64/LICENSE
var assistantNodeLicense []byte

//go:embed assistantassets/node-linux-x64/lock.json
var assistantNodeLock []byte

type assistantNodePin struct {
	NodeBytes  int64  `json:"node_bytes"`
	NodeSHA    string `json:"node_sha256"`
	GzipSHA    string `json:"gzip_sha256"`
	LicenseSHA string `json:"license_sha256"`
}

func assistantRuntimeOwned(info os.FileInfo) bool {
	return info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

func embeddedNodeExecutable(dataDir string) (string, error) {
	var pin assistantNodePin
	if err := json.Unmarshal(assistantNodeLock, &pin); err != nil {
		return "", err
	}
	// The cache key includes the notices and lock metadata as well as the executable.
	key := fmt.Sprintf("node-%x", sha256.Sum256(assistantNodeLock))
	return publishAssistantAsset(dataDir, key, "node", func(dir string, extract bool) error {
		if extract {
			if fmt.Sprintf("%x", sha256.Sum256(assistantNodeGzip)) != pin.GzipSHA {
				return errors.New("invalid embedded Node archive")
			}
			r, err := gzip.NewReader(bytes.NewReader(assistantNodeGzip))
			if err != nil {
				return err
			}
			defer r.Close()
			if err := writeNodeFile(dir, "node", r, 0500, pin.NodeBytes, pin.NodeSHA); err != nil {
				return err
			}
			return writeNodeFile(dir, "LICENSE", bytes.NewReader(assistantNodeLicense), 0400, int64(len(assistantNodeLicense)), pin.LicenseSHA)
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !assistantRuntimeOwned(info) || !info.IsDir() || info.Mode().Perm() != 0700 {
			return errors.New("invalid Node runtime directory")
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		if len(entries) != 2 {
			return errors.New("unexpected Node runtime contents")
		}
		if err := verifyNodeFile(dir, "node", 0500, pin.NodeBytes, pin.NodeSHA); err != nil {
			return err
		}
		return verifyNodeFile(dir, "LICENSE", 0400, int64(len(assistantNodeLicense)), pin.LicenseSHA)
	})
}

func writeNodeFile(dir, name string, r io.Reader, mode os.FileMode, size int64, digest string) error {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	return errors.Join(copyNodeFile(r, f, size, digest), f.Close())
}

func verifyNodeFile(dir, name string, mode os.FileMode, size int64, digest string) error {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !assistantRuntimeOwned(st) || st.Sys().(*syscall.Stat_t).Nlink != 1 || st.Mode() != mode || st.Size() != size {
		return fmt.Errorf("invalid Node runtime file: %s", name)
	}
	return copyNodeFile(f, io.Discard, size, digest)
}

func copyNodeFile(src io.Reader, dst io.Writer, size int64, digest string) error {
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(src, size+1))
	if err != nil {
		return err
	}
	if n != size || hex.EncodeToString(h.Sum(nil)) != digest {
		return errors.New("Node runtime integrity check failed")
	}
	return nil
}
