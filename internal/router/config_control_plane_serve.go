// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
	"gorm.io/gorm"
)

// LoadActiveCanonicalConfig loads the active canonical YAML document for
// runtimeScope, expands environment references into memory only, validates,
// and returns the serving Config. The stored document is never rewritten.
// Errors are redacted: expanded environment values and literal credentials
// are replaced with a label naming the variable or field.
func LoadActiveCanonicalConfig(db *gorm.DB, runtimeScope string, identifiers ...IdentifierConfig) (*Config, error) {
	redactor := newSecretRedactor()
	cfg, err := loadActiveCanonicalConfig(db, runtimeScope, redactor, identifiers...)
	if err != nil {
		redactor.addConfig(cfg)
		return nil, redactConfigError(err, redactor)
	}
	return cfg, nil
}

func loadActiveCanonicalConfig(db *gorm.DB, runtimeScope string, redactor *secretRedactor, identifiers ...IdentifierConfig) (*Config, error) {
	raw, err := LoadActiveCanonicalYAML(db, runtimeScope)
	if err != nil {
		return nil, err
	}
	envRefs := envReferenceNames(raw)
	for _, name := range envRefs {
		redactor.addEnv(name)
	}
	expanded := os.ExpandEnv(string(raw))
	cleaned, hadDeprecatedLicense, err := discardDeprecatedServerLicenseYAML([]byte(expanded))
	if err != nil {
		return nil, fmt.Errorf("parse active canonical YAML: %w", err)
	}
	if hadDeprecatedLicense {
		return nil, fmt.Errorf("config key server.license is rejected in 4.0.0; remove the server.license block")
	}
	if err := validateRemovedScriptConfig(cleaned); err != nil {
		return nil, err
	}
	if err := validateRemovedCallerTokenSHA256(cleaned); err != nil {
		return nil, err
	}
	var cfg Config
	if err := yaml.Unmarshal(cleaned, &cfg); err != nil {
		return nil, fmt.Errorf("parse active canonical YAML: %w", err)
	}
	if err := applyV5AdminConfig(cleaned, &cfg); err != nil {
		return nil, fmt.Errorf("parse active canonical YAML: %w", err)
	}
	if len(identifiers) > 1 {
		return nil, fmt.Errorf("only one identifier configuration is allowed")
	}
	if len(identifiers) == 1 {
		cfg.Server.Identifiers = identifiers[0]
	}
	// Resolve references after decoding so deployment values cannot affect YAML structure.
	// Existing canonical documents with explicit api_key retain their original behavior.
	for name, provider := range cfg.Provider {
		if provider.APIKey != "" || provider.APIKeyEnv == "" {
			continue
		}
		key, err := resolveControlPlaneProviderAPIKey(name, provider.APIKeyEnv)
		if err != nil {
			return nil, err
		}
		redactor.addEnv(provider.APIKeyEnv)
		provider.APIKey = key
		cfg.Provider[name] = provider
	}
	cfg.setDefaults()
	warnDetectorSegmentOptIn(cfg.Server.Detectors)
	cfg.secretEnvRefs = envRefs
	if err := cfg.Validate(); err != nil {
		return &cfg, fmt.Errorf("validate active canonical config: %w", err)
	}
	return &cfg, nil
}

// ResolveConfigSourceDB builds a UsageDBConfig for the control-plane database
// from ConfigSourceConfig. DSNEnv values are resolved from the process
// environment; unresolved postgres DSNs fail closed.
func ResolveConfigSourceDB(cfg ConfigSourceConfig) (UsageDBConfig, error) {
	driver := strings.ToLower(strings.TrimSpace(cfg.Driver))
	if driver == "" {
		driver = "sqlite"
	}
	out := UsageDBConfig{Driver: driver, Path: strings.TrimSpace(cfg.Path)}
	if envName := strings.TrimSpace(cfg.DSNEnv); envName != "" {
		dsn, ok := os.LookupEnv(envName)
		if !ok || strings.TrimSpace(dsn) == "" {
			return UsageDBConfig{}, fmt.Errorf("config_source dsn_env %q is unset", envName)
		}
		out.DSN = dsn
	}
	return out, nil
}

// LoadConfigForServe loads the bootstrap YAML file, then when
// server.config_source.mode is database replaces it with the active
// canonical document from the control-plane database.
//
// LoadConfig and LoadActiveCanonicalConfig already redact their own errors;
// the remaining bootstrap-stage errors (config_source DSN resolution and the
// database open) are redacted here against the bootstrap config's secrets.
func LoadConfigForServe(path string) (*Config, error) {
	bootstrap, err := LoadConfig(path)
	if err != nil {
		return nil, err
	}
	cfg, err := loadConfigForServeFromBootstrap(bootstrap)
	if err == nil {
		err = validateAdminPlane(&cfg.Admin)
	}
	if err != nil {
		redactor := newSecretRedactor()
		redactor.addConfig(bootstrap)
		return nil, redactConfigError(err, redactor)
	}
	return cfg, nil
}

func loadConfigForServeFromBootstrap(bootstrap *Config) (*Config, error) {
	bootstrap.resolveInstanceStoragePaths()
	mode := strings.ToLower(strings.TrimSpace(bootstrap.Server.ConfigSource.Mode))
	if mode == "" || mode == "yaml" {
		return bootstrap, nil
	}
	if mode != "database" {
		return nil, fmt.Errorf("server config_source.mode must be yaml or database")
	}
	dbCfg, err := ResolveConfigSourceDB(bootstrap.Server.ConfigSource)
	if err != nil {
		return nil, err
	}
	db, closer, err := OpenConfigControlPlaneDB(dbCfg)
	if err != nil {
		return nil, fmt.Errorf("open config control-plane database: %w", err)
	}
	defer func() { _ = closer() }()
	cfg, err := LoadActiveCanonicalConfig(db, bootstrap.Server.ConfigSource.RuntimeScope, bootstrap.Server.Identifiers)
	if err != nil {
		return nil, err
	}
	// Preserve the bootstrap config_source block so runtime refresh keeps the
	// same database coordinates without requiring them inside the document.
	cfg.Server.ConfigSource = bootstrap.Server.ConfigSource
	cfg.inheritBootstrapPaths(bootstrap)
	return cfg, nil
}

func (c *Config) inheritBootstrapPaths(bootstrap *Config) {
	c.baseDir = bootstrap.baseDir
	c.Server.DataDir = bootstrap.Server.DataDir
	c.setTLSInstanceBase(c.InstanceBaseDir())
	c.resolveInstanceStoragePaths()
}
