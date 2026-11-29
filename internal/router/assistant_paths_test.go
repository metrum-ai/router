// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstanceBaseDir(t *testing.T) {
	launch := t.TempDir()
	t.Chdir(launch)
	for _, tc := range []struct{ name, setting, want string }{
		{"default", "", ""}, {"relative", "private/data", "private/data"}, {"absolute", filepath.Join(launch, "explicit"), filepath.Join(launch, "explicit")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Mkdir(tc.name, 0700); err != nil {
				t.Fatal(err)
			}
			doc := configAdminTestYAML
			if tc.setting != "" {
				doc = strings.Replace(doc, "server:\n", "server:\n  data_dir: "+tc.setting+"\n", 1)
			}
			path := filepath.Join(tc.name, "instance.yaml")
			if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadConfigForServe(path)
			if err != nil {
				t.Fatal(err)
			}
			want := tc.want
			if !filepath.IsAbs(want) {
				want = filepath.Join(launch, tc.name, want)
			}
			t.Chdir(t.TempDir())
			if got := cfg.InstanceBaseDir(); got != want {
				t.Fatalf("base %q, want %q", got, want)
			}
		})
	}
}

func TestAssistantInstanceDirPermissions(t *testing.T) {
	base := t.TempDir()
	other := t.TempDir()
	if err := os.Symlink(other, filepath.Join(base, "agent")); err != nil {
		t.Skip(err)
	}
	if _, err := assistantAgentRoot(base); err == nil {
		t.Fatal("accepted symlink instead of instance agent directory")
	}
	if err := os.Remove(filepath.Join(base, "agent")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(base, "agent"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := assistantAgentRoot(base); err == nil {
		t.Fatal("accepted readable agent directory")
	}
	unrelated := filepath.Join(base, "sessions")
	if err := os.Mkdir(unrelated, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unrelated, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := privateAssistantDir(base, "sessions"); err == nil {
		t.Fatal("repaired an unrelated directory")
	}
	st, err := os.Lstat(unrelated)
	if err != nil || st.Mode() != os.ModeDir|0600 {
		t.Fatalf("unrelated directory mode changed: %v", err)
	}
	if _, err := assistantAgentRoot(""); err == nil {
		t.Fatal("accepted empty instance base")
	}
}
