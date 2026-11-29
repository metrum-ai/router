// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAssistantSkillsReadByName(t *testing.T) {
	c, err := loadAssistantSkills(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	instruction, defs, call, err := c.bind(nil, nil)
	if err != nil || len(defs) != 1 {
		t.Fatal("missing scoped reader", err)
	}
	index, err := call("read_skill", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	listed, _ := json.Marshal(index)
	for _, skill := range c.index {
		doc, err := call("read_skill", json.RawMessage(`{"name":"`+skill.Name+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		content := doc.(map[string]string)["content"]
		_, body, ok := strings.Cut(content, "\n---\n")
		if !ok || strings.TrimSpace(body) == "" || strings.Contains(instruction, strings.TrimSpace(body)) || strings.Contains(string(listed), strings.TrimSpace(body)) || !strings.Contains(instruction, skill.Description) {
			t.Fatalf("invalid projection for %s", skill.Name)
		}
	}
	for _, args := range []string{`{"name":"../reports"}`, `{"name":"/etc/passwd"}`, `{"path":"SKILL.md"}`, `{"name":"reports","path":"elsewhere"}`, `{"name":null}`, `{"name":"unconfigured"}`, `null`} {
		if _, err := call("read_skill", json.RawMessage(args)); err == nil {
			t.Fatalf("accepted %s", args)
		}
	}
	if _, _, _, err = c.bind(defs, nil); err == nil {
		t.Fatal("accepted duplicate tool")
	}
}

func TestAssistantSkillsExternalBoundary(t *testing.T) {
	base := t.TempDir()
	create := func(name, content string) string {
		dir := filepath.Join(base, name)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	none, err := loadAssistantSkills(&AssistantExternalProcessConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer none.close()
	if len(none.documents) != 0 {
		t.Fatal("empty operator configuration inherited skills")
	}
	const approved = "---\nname: allowed\ndescription: Allowed document.\n---\nPrivate body."
	dir := create("approved", approved)
	outside := create("outside", "---\nname: other\ndescription: Another document.\n---\nOutside body.")
	load := func(dirs ...string) (*assistantSkills, error) {
		return loadAssistantSkills(&AssistantExternalProcessConfig{SkillDirs: dirs})
	}
	reject := func(dirs ...string) {
		t.Helper()
		if c, err := load(dirs...); err == nil {
			c.close()
			t.Fatal("accepted invalid catalog")
		}
	}
	reject(dir, dir)
	reject(dir + string(filepath.Separator) + ".." + string(filepath.Separator) + "outside")
	reject(create("large", approved+strings.Repeat("x", maxSkillBytes)))
	reject(create("invalid", "---\nname: ../escape\ndescription: Invalid name.\n---\n"))
	reject(create("no-header", "Document without metadata."))
	c, err := load(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	link := filepath.Join(base, "linked")
	if err := os.Symlink(base, link); err != nil {
		t.Skip("directory symlinks unavailable")
	}
	reject(filepath.Join(link, "approved"))
	name := filepath.Join(dir, "SKILL.md")
	if err := os.Rename(name, name+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "SKILL.md"), name); err != nil {
		t.Fatal(err)
	}
	reject(dir)
	value, err := c.read(json.RawMessage(`{"name":"allowed"}`))
	if err != nil || value.(map[string]string)["content"] != approved {
		t.Fatal("path replacement redirected read", err)
	}
	if _, err := c.read(json.RawMessage(`{"name":"other"}`)); err == nil {
		t.Fatal("read outside catalog")
	}
}
