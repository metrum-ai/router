// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	assets "github.com/metrum-ai/router/agent"
	"gopkg.in/yaml.v3"
)

const maxSkillBytes = 64 << 10

var skillName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

type skillSummary struct {
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description" json:"description"`
}
type assistantSkills struct {
	index     []skillSummary
	documents map[string]io.ReaderAt
	files     []io.Closer
}

func (c *assistantSkills) close() {
	for _, f := range c.files {
		f.Close()
	}
}

// Read just the bounded YAML header for discovery. Keep the same file open for
// the lifetime of the run so replacement of an operator path cannot redirect a read.
func (c *assistantSkills) add(f fs.File) error {
	c.files = append(c.files, f)
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxSkillBytes {
		return errAssistantConfig
	}
	src, ok := f.(io.ReaderAt)
	if !ok {
		return errAssistantConfig
	}
	scan := bufio.NewScanner(io.NewSectionReader(src, 0, 8192))
	if !scan.Scan() || scan.Text() != "---" {
		return errAssistantConfig
	}
	var header strings.Builder
	for scan.Scan() {
		if header.Len()+len(scan.Text())+1 >= 8192 {
			return errAssistantConfig
		}
		if scan.Text() == "---" {
			var item skillSummary
			if yaml.Unmarshal([]byte(header.String()), &item) != nil || len(item.Name) > 64 || !skillName.MatchString(item.Name) || c.documents[item.Name] != nil {
				return errAssistantConfig
			}
			item.Description = strings.Join(strings.Fields(item.Description), " ")
			if len(item.Description) == 0 || len(item.Description) > 512 || strings.ContainsFunc(item.Description, unicode.IsControl) {
				return errAssistantConfig
			}
			c.index = append(c.index, item)
			c.documents[item.Name] = src
			return nil
		}
		header.WriteString(scan.Text())
		header.WriteByte('\n')
	}
	return errAssistantConfig
}

func loadAssistantSkills(external *AssistantExternalProcessConfig) (catalog *assistantSkills, err error) {
	c := &assistantSkills{documents: make(map[string]io.ReaderAt)}
	defer func() {
		if err != nil {
			c.close()
		}
	}()
	if external == nil {
		paths, err := fs.Glob(assets.Skills, "skills/*/SKILL.md")
		if err != nil {
			return nil, errAssistantConfig
		}
		for _, p := range paths {
			f, err := assets.Skills.Open(p)
			if err != nil {
				return nil, errAssistantConfig
			}
			if err := c.add(f); err != nil {
				return nil, err
			}
		}
	} else {
		if len(external.SkillDirs) > 64 {
			return nil, errAssistantConfig
		}
		for _, dir := range external.SkillDirs {
			f, err := openAssistantSkill(dir)
			if err != nil {
				return nil, errAssistantConfig
			}
			if err := c.add(f); err != nil {
				return nil, err
			}
		}
	}
	return c, nil
}

// Walk from the filesystem root using pinned directory handles. Reject links
// even in an ancestor of the configured directory. Check the opened inode
// against the inspected entry to close replacement races.
func openAssistantSkill(dir string) (*os.File, error) {
	if !filepath.IsAbs(dir) || slices.Contains(strings.Split(filepath.ToSlash(dir), "/"), "..") {
		return nil, errAssistantConfig
	}
	dir = filepath.Clean(dir)
	volumeRoot := filepath.VolumeName(dir) + string(filepath.Separator)
	root, err := os.OpenRoot(volumeRoot)
	if err != nil {
		return nil, err
	}
	defer func() { root.Close() }()
	rel, err := filepath.Rel(volumeRoot, dir)
	if err != nil {
		return nil, err
	}
	if rel != "." {
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			info, err := root.Lstat(part)
			if err != nil || !info.IsDir() {
				return nil, errAssistantConfig
			}
			next, err := root.OpenRoot(part)
			if err != nil {
				return nil, err
			}
			opened, err := next.Stat(".")
			if err != nil || !os.SameFile(info, opened) {
				next.Close()
				return nil, errAssistantConfig
			}
			root.Close()
			root = next
		}
	}
	info, err := root.Lstat("SKILL.md")
	if err != nil || !info.Mode().IsRegular() {
		return nil, errAssistantConfig
	}
	f, err := root.OpenFile("SKILL.md", os.O_RDONLY|skillOpenFlags, 0)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		f.Close()
		return nil, errAssistantConfig
	}
	return f, nil
}

func (c *assistantSkills) read(args json.RawMessage) (any, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil || fields == nil {
		return nil, invalidToolArgs
	}
	if len(fields) == 0 {
		return map[string]any{"skills": c.index}, nil
	}
	var name string
	if len(fields) != 1 || json.Unmarshal(fields["name"], &name) != nil || len(name) > 64 || !skillName.MatchString(name) {
		return nil, invalidToolArgs
	}
	src, ok := c.documents[name]
	if !ok {
		return nil, missingToolData
	}
	data, err := io.ReadAll(io.NewSectionReader(src, 0, maxSkillBytes+1))
	if err != nil || len(data) > maxSkillBytes || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, unavailableTool
	}
	return map[string]string{"name": name, "content": string(data)}, nil
}

func (c *assistantSkills) bind(defs []map[string]any, call func(string, json.RawMessage) (any, error)) (string, []map[string]any, func(string, json.RawMessage) (any, error), error) {
	if len(c.index) == 0 {
		return assistantRPCPrompt, defs, call, nil
	}
	if len(defs) >= 128 {
		return "", nil, nil, errAssistantConfig
	}
	for _, def := range defs {
		fn, _ := def["function"].(map[string]any)
		if fn["name"] == "read_skill" {
			return "", nil, nil, errAssistantConfig
		}
	}
	var instruction strings.Builder
	instruction.WriteString(assistantRPCPrompt + "\n\nAvailable skills (use read_skill with a listed name to read its instructions):")
	for _, item := range c.index {
		instruction.WriteString("\n" + item.Name + ": " + item.Description)
	}
	tool := map[string]any{"type": "function", "function": map[string]any{
		"name": "read_skill", "description": "List available skill names and descriptions, or read one skill by name.",
		"parameters": map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"name": map[string]any{"type": "string"}}},
	}}
	return instruction.String(), append(slices.Clone(defs), tool), func(name string, args json.RawMessage) (any, error) {
		if name == "read_skill" {
			return c.read(args)
		}
		if call == nil {
			return nil, forbiddenTool
		}
		return call(name, args)
	}, nil
}
