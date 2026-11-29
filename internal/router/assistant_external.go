// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type AssistantBackendConfig struct {
	ExternalService *AssistantServiceConfig         `yaml:"external_service,omitempty" json:"external_service,omitempty"`
	Mode            string                          `yaml:"mode,omitempty" json:"mode,omitempty"`
	ExternalProcess *AssistantExternalProcessConfig `yaml:"external_process,omitempty" json:"external_process,omitempty"`
}

type AssistantExternalProcessConfig struct {
	Executable string   `yaml:"executable" json:"executable"`
	AgentDir   string   `yaml:"agent_dir,omitempty" json:"agent_dir,omitempty"`
	SessionDir string   `yaml:"session_dir,omitempty" json:"session_dir,omitempty"`
	PassEnv    []string `yaml:"pass_env,omitempty" json:"pass_env,omitempty"`
	SkillDirs  []string `yaml:"skill_dirs,omitempty" json:"skill_dirs,omitempty"`
}

var externalEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (b AssistantBackendConfig) validate() error {
	if b.Mode == "external_service" {
		if b.ExternalProcess != nil || b.ExternalService == nil {
			return errors.New("external_service requires only external_service configuration")
		}
		return b.ExternalService.validate()
	}
	if b.ExternalService != nil {
		return errors.New("external_service requires external_service mode")
	}
	switch b.Mode {
	case "", "embedded":
		if b.ExternalProcess != nil {
			return errors.New("assistant.backend.external_process requires external_process mode")
		}
		return nil
	case "external_process":
	default:
		return errors.New("invalid assistant.backend.mode")
	}
	c := b.ExternalProcess
	if c == nil || !filepath.IsAbs(c.Executable) {
		return errors.New("assistant external executable must be absolute")
	}
	for _, d := range []string{c.AgentDir, c.SessionDir} {
		if d != "" && !filepath.IsAbs(d) {
			return errors.New("assistant external directory must be absolute")
		}
	}
	for _, d := range c.SkillDirs {
		if !filepath.IsAbs(d) {
			return errors.New("assistant external skill directory must be absolute")
		}
	}
	for _, name := range c.PassEnv {
		if !externalEnvName.MatchString(name) {
			return errors.New("invalid assistant external pass_env name")
		}
		key := strings.ToUpper(name)
		switch key {
		case "PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR":
			continue
		case "NODE_OPTIONS", "NODE_PATH", "BASH_ENV", "ENV", "HOME", "USERPROFILE", "TMP", "TMPDIR", "TEMP", "SHELLOPTS", "BASHOPTS":
			return errors.New("reserved assistant external pass_env name")
		}
		for _, prefix := range []string{"PI_", "ROUTER_", "LD_", "DYLD_"} {
			if strings.HasPrefix(key, prefix) {
				return errors.New("reserved assistant external pass_env name")
			}
		}
	}
	return nil
}

// Resolve directory variables separately so typed settings win without adding
// duplicate environment names. Each conversation still gets a private session.
func (c *AssistantExternalProcessConfig) environment(agent, sessions string) (string, string, []string, error) {
	var env []string
	for _, name := range c.PassEnv {
		v, ok := os.LookupEnv(name)
		if !ok {
			continue
		}
		switch name {
		case "PI_CODING_AGENT_DIR":
			agent = v
		case "PI_CODING_AGENT_SESSION_DIR":
			sessions = v
		default:
			env = append(env, name+"="+v)
		}
	}
	if c.AgentDir != "" {
		agent = c.AgentDir
	}
	if c.SessionDir != "" {
		sessions = c.SessionDir
	}
	if !filepath.IsAbs(agent) || !filepath.IsAbs(sessions) {
		return "", "", nil, errors.New("external Pi directories must resolve to absolute paths")
	}
	return agent, sessions, env, nil
}

// assistantExplicitSkillArgs selects individual skill directories in operator
// order. The appended file makes the instructions available without a read tool.
func assistantExplicitSkillArgs(dirs []string) ([]string, error) {
	var args []string
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) {
			return nil, errPiUnavailable
		}
		path, err := filepath.EvalSymlinks(filepath.Join(dir, "SKILL.md"))
		if err != nil {
			return nil, errPiUnavailable
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return nil, errPiUnavailable
		}
		args = append(args, "--skill", dir, "--append-system-prompt", path)
	}
	return args, nil
}
