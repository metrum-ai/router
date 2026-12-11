// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadAdminSource(t *testing.T) {
	key := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(key, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	const endpoint = "http://127.0.0.1:1"
	for _, tc := range []struct {
		name, url, key string
		args           []string
		online         bool
	}{
		{"local", "", "", nil, false}, {"URL only", endpoint, "", nil, false},
		{"env", endpoint, key, nil, true}, {"explicit", "", "", []string{"--router-url", endpoint, "--admin-key-file", key}, true},
		{"offline overrides env", endpoint, key, []string{"--offline"}, false}, {"config overrides env", endpoint, key, []string{"--config", "fixture.yaml"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ROUTER_URL", tc.url)
			t.Setenv("ROUTER_ADMIN_KEY_FILE", tc.key)
			t.Setenv("ROUTER_ADMIN_KEY", "")
			_, client := readAdminSource("test", tc.args)
			if (client != nil) != tc.online {
				t.Errorf("online = %t, want %t", client != nil, tc.online)
			}
		})
	}
}
