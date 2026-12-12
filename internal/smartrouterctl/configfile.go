// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package smartrouterctl

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/metrum-ai/router/internal/router"
	"gopkg.in/yaml.v3"
)

// LoadConfigRaw reads router YAML without expanding environment expressions so
// ${ENV} placeholders survive file-owned edits.
func LoadConfigRaw(path string) (*router.Config, error) {
	cfg, err := loadConfigRaw(path)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- The configuration command reads the local file selected for inspection or replacement.
	if err != nil {
		return nil, err
	}
	if err := router.ValidateCallerTokenConfigCompatibility(raw); err != nil {
		return nil, err
	}
	return cfg, nil
}

// LoadConfigRawForCallerMigration decodes a legacy caller verifier so callers
// rotate/migrate-legacy can replace it before the router reloads the config.
func LoadConfigRawForCallerMigration(path string) (*router.Config, error) {
	return loadConfigRaw(path)
}

func loadConfigRaw(path string) (*router.Config, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("config is required")
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- The configuration command reads the local file selected for inspection or replacement.
	if err != nil {
		return nil, err
	}
	var cfg router.Config
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", router.RedactConfigError(err, &cfg))
	}
	if cfg.Provider == nil {
		cfg.Provider = map[string]router.ProviderConfig{}
	}
	if cfg.Models == nil {
		cfg.Models = map[string]router.ModelGroup{}
	}
	return &cfg, nil
}

// ErrConfigReplaced indicates the rename succeeded before verification failed.
var ErrConfigReplaced = errors.New("written config failed parse")

// WriteConfigAtomic writes cfg to path after a timestamped sibling backup, then
// validates YAML types without expanding environment expressions. The migration
// decoder allows other legacy caller rows to remain until each is migrated.
func WriteConfigAtomic(path string, cfg *router.Config) (backupPath string, err error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("config is required")
	}
	if cfg == nil {
		return "", fmt.Errorf("config value is required")
	}
	if strings.EqualFold(strings.TrimSpace(cfg.Server.ConfigSource.Mode), "database") {
		return "", fmt.Errorf("database-owned configuration requires the configuration control plane")
	}
	base, err := router.ResolveRawInstanceBaseDir(path, cfg.Server.DataDir)
	if err != nil {
		return "", err
	}
	body, err := yaml.Marshal(cfg)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(path); err == nil {
		existing, readErr := os.ReadFile(path) // #nosec G304 -- The configuration command reads the local file selected for inspection or replacement.
		if readErr != nil {
			return "", readErr
		}
		// The backup is best effort: a configuration bind-mounted as a single
		// read-only file (the reference tiers and the edge bundle do exactly that)
		// has no writable sibling, and that must not stop a caller from being added.
		// ROUTER_CONFIG_BACKUP_DIR moves backups off the mount entirely.
		written, backupErr := writeConfigBackup(path, base, existing)
		if backupErr != nil {
			fmt.Fprintf(os.Stderr, "write config: no backup could be written: %v\n", backupErr)
		}
		backupPath = written
	}
	tmp, err := writeUniquePrivateFile(filepath.Dir(path), filepath.Base(path)+".tmp.*", body)
	if err != nil {
		return backupPath, fmt.Errorf("config directory %s is not writable (%w): run this step with the configuration mounted read-write "+
			"(for the bundled deployments: ROUTER_CONFIG_MOUNT_MODE=rw)", filepath.Dir(path), err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return backupPath, err
	}
	// Re-parse without env expansion so ${ENV} placeholders remain intact.
	// Full router.LoadConfig validation remains the `config validate` gate once
	// adjacent env.json and concrete token hashes are present.
	if _, err := LoadConfigRawForCallerMigration(path); err != nil {
		return backupPath, fmt.Errorf("%w: %w", ErrConfigReplaced, err)
	}
	return backupPath, nil
}

// writeConfigBackup writes a timestamped copy under the instance base, using
// ROUTER_CONFIG_BACKUP_DIR first when set. There is no
// further fallback: a backup left in an ephemeral container's /tmp is useless, and
// silently writing configuration copies to a shared temp directory is worse than the
// warning the caller prints.
func writeConfigBackup(path, base string, data []byte) (string, error) {
	name := filepath.Base(path) + ".bak." + time.Now().UTC().Format("20060102T150405Z")
	var tried []string
	for _, dir := range configBackupDirs(base) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			tried = append(tried, dir+": "+err.Error())
			continue
		}
		candidate, err := writeUniquePrivateFile(dir, name+".*", data)
		if err == nil {
			return candidate, nil
		} else {
			tried = append(tried, dir+": "+err.Error())
		}
	}
	return "", fmt.Errorf("no writable backup location (%s)", strings.Join(tried, "; "))
}

func writeUniquePrivateFile(dir, pattern string, data []byte) (string, error) {
	file, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(file.Name())
		if writeErr != nil {
			return "", writeErr
		}
		return "", closeErr
	}
	return file.Name(), nil
}

// configBackupDirs lists the directories to try, in order.
func configBackupDirs(base string) []string {
	dirs := make([]string, 0, 3)
	if configured := strings.TrimSpace(os.Getenv("ROUTER_CONFIG_BACKUP_DIR")); configured != "" {
		if !filepath.IsAbs(configured) {
			configured = filepath.Join(base, configured)
		}
		dirs = append(dirs, configured)
	}
	dirs = append(dirs, base)
	return dirs
}

// UpsertProvider inserts or replaces a provider entry.
func UpsertProvider(cfg *router.Config, name string, provider router.ProviderConfig) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("provider name is required")
	}
	if strings.TrimSpace(provider.BaseURL) == "" {
		return fmt.Errorf("base_url is required")
	}
	if strings.TrimSpace(provider.Dialect) == "" {
		provider.Dialect = "openai-chat"
	}
	if cfg.Provider == nil {
		cfg.Provider = map[string]router.ProviderConfig{}
	}
	cfg.Provider[name] = provider
	return nil
}

// RemoveProvider deletes a provider by name.
func RemoveProvider(cfg *router.Config, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("provider name is required")
	}
	if _, ok := cfg.Provider[name]; !ok {
		return fmt.Errorf("provider %q not found", name)
	}
	delete(cfg.Provider, name)
	return nil
}

// UpsertModelGroup inserts or replaces a static model group.
func UpsertModelGroup(cfg *router.Config, name, strategy string, targets []router.Target) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("model group name is required")
	}
	if strategy == "" {
		strategy = "static"
	}
	if strategy != "static" && strategy != "weighted" {
		return fmt.Errorf("strategy must be static or weighted for file-owned upsert")
	}
	if len(targets) == 0 {
		return fmt.Errorf("at least one target is required")
	}
	for i, target := range targets {
		if strings.TrimSpace(target.Provider) == "" {
			return fmt.Errorf("targets[%d].provider is required", i)
		}
		if strings.TrimSpace(target.ModelRef) == "" && strings.TrimSpace(target.Model) == "" {
			return fmt.Errorf("targets[%d].model_ref is required", i)
		}
		if target.Weight <= 0 {
			targets[i].Weight = 100
		}
	}
	if cfg.Models == nil {
		cfg.Models = map[string]router.ModelGroup{}
	}
	cfg.Models[name] = router.ModelGroup{Strategy: strategy, Targets: targets}
	return nil
}

// MergeCaller appends a caller whose ID is not present and refuses to touch an
// existing one. Callers are credentials: replacing a caller silently would
// invalidate a token another process already holds (issue #755). Use
// UpsertCaller for an explicit replacement.
func MergeCaller(cfg *router.Config, caller router.CallerConfig) error {
	if cfg == nil {
		return fmt.Errorf("config is required")
	}
	if strings.TrimSpace(caller.ID) == "" {
		return fmt.Errorf("caller id is required")
	}
	for _, existing := range cfg.Callers {
		if existing.ID == caller.ID {
			return fmt.Errorf("caller %q already exists; pass --replace to replace that caller", caller.ID)
		}
	}
	cfg.Callers = append(cfg.Callers, caller)
	return nil
}

// UpsertCaller inserts or replaces a caller by ID and leaves every other caller
// untouched. Callers that replace an existing entry are an explicit operator
// choice, so only the named entry changes.
func UpsertCaller(cfg *router.Config, caller router.CallerConfig) (replaced bool, err error) {
	if cfg == nil {
		return false, fmt.Errorf("config is required")
	}
	if strings.TrimSpace(caller.ID) == "" {
		return false, fmt.Errorf("caller id is required")
	}
	for i, existing := range cfg.Callers {
		if existing.ID == caller.ID {
			cfg.Callers[i] = caller
			return true, nil
		}
	}
	cfg.Callers = append(cfg.Callers, caller)
	return false, nil
}

// RevokeCaller sets caller status to disabled.
func RevokeCaller(cfg *router.Config, callerID string) error {
	callerID = strings.TrimSpace(callerID)
	if callerID == "" {
		return fmt.Errorf("caller id is required")
	}
	for i, existing := range cfg.Callers {
		if existing.ID == callerID {
			cfg.Callers[i].Status = "disabled"
			return nil
		}
	}
	return fmt.Errorf("caller %q not found", callerID)
}

// RotateCallerTokenHash replaces token_hash and token_id without changing caller
// status or revocation metadata. Re-enabling access is a separate explicit action.
func RotateCallerTokenHash(cfg *router.Config, callerID, tokenHash, tokenID string) error {
	if err := router.ValidateCallerTokenHash(tokenHash); err != nil {
		return fmt.Errorf("invalid token_hash: %w", err)
	}
	if strings.TrimSpace(tokenID) == "" {
		return fmt.Errorf("token_hash requires token_id")
	}
	callerID = strings.TrimSpace(callerID)
	if callerID == "" {
		return fmt.Errorf("caller id is required")
	}
	for i, existing := range cfg.Callers {
		if existing.ID == callerID {
			if strings.TrimSpace(existing.RevokedTokenHash) != "" {
				cfg.Callers[i].Status = "disabled"
			}
			cfg.Callers[i].TokenHash = tokenHash
			cfg.Callers[i].TokenSHA256 = ""
			if strings.TrimSpace(tokenID) != "" {
				cfg.Callers[i].TokenID = tokenID
			}
			if tokenHash != "" {
				cfg.Callers[i].TokenFormatVersion = 2
				cfg.Callers[i].TokenEntropyBits = 256
			} else {
				cfg.Callers[i].TokenFormatVersion = 0
				cfg.Callers[i].TokenEntropyBits = 0
			}
			return nil
		}
	}
	return fmt.Errorf("caller %q not found", callerID)
}

// MigrateLegacyCallerTokenHash replaces an active caller's v4 verifier while
// preserving its unknown entropy metadata. Disabled and revoked callers must
// be removed explicitly to keep the migrated file readable by v4.8.
func MigrateLegacyCallerTokenHash(cfg *router.Config, callerID, tokenHash, tokenID string) (bool, error) {
	callerID = strings.TrimSpace(callerID)
	if callerID == "" {
		return false, fmt.Errorf("caller id is required")
	}
	for i := range cfg.Callers {
		caller := &cfg.Callers[i]
		if caller.ID != callerID {
			continue
		}
		if normalizeCallerStatus(caller.Status) == "disabled" || caller.RevokedTokenHash != "" {
			return false, fmt.Errorf("caller %q is disabled or revoked; use --remove-disabled to delete it for v4.8 compatibility", callerID)
		}
		if err := router.ValidateCallerTokenHash(tokenHash); err != nil {
			return false, fmt.Errorf("invalid token_hash: %w", err)
		}
		if strings.TrimSpace(tokenID) == "" {
			return false, fmt.Errorf("token_hash requires token_id")
		}
		caller.TokenHash = tokenHash
		caller.TokenSHA256 = ""
		caller.TokenID = tokenID
		caller.TokenFormatVersion = 0
		caller.TokenEntropyBits = 0
		return true, nil
	}
	return false, fmt.Errorf("caller %q not found", callerID)
}

// RemoveDisabledLegacyCaller deletes a disabled or revoked legacy caller so
// v4.8 can still validate every remaining caller during rollback.
func RemoveDisabledLegacyCaller(cfg *router.Config, callerID string) error {
	callerID = strings.TrimSpace(callerID)
	if callerID == "" {
		return fmt.Errorf("caller id is required")
	}
	for i, caller := range cfg.Callers {
		if caller.ID != callerID {
			continue
		}
		if normalizeCallerStatus(caller.Status) != "disabled" && strings.TrimSpace(caller.RevokedTokenHash) == "" {
			return fmt.Errorf("caller %q is active; --remove-disabled applies only to disabled or revoked callers", callerID)
		}
		cfg.Callers = append(cfg.Callers[:i], cfg.Callers[i+1:]...)
		return nil
	}
	return fmt.Errorf("caller %q not found", callerID)
}

// ReactivateCaller is the explicit recovery path after rotating a disabled or
// revoked caller. The caller's old verifier has already been replaced.
func ReactivateCaller(cfg *router.Config, callerID string) error {
	for i := range cfg.Callers {
		if cfg.Callers[i].ID == callerID {
			cfg.Callers[i].Status = "active"
			cfg.Callers[i].RevokedTokenHash = ""
			return nil
		}
	}
	return fmt.Errorf("caller %q not found", callerID)
}

func normalizeCallerStatus(status string) string {
	status = strings.ToLower(strings.TrimSpace(status))
	if status == "" {
		return "active"
	}
	return status
}

// EnsureAccountDirectory creates minimal user/project/membership rows when missing.
func EnsureAccountDirectory(cfg *router.Config, ownerUser, project string) {
	ownerUser = strings.TrimSpace(ownerUser)
	project = strings.TrimSpace(project)
	if ownerUser == "" || project == "" {
		return
	}
	hasUser := false
	for _, user := range cfg.Users {
		if user.ID == ownerUser {
			hasUser = true
			break
		}
	}
	if !hasUser {
		cfg.Users = append(cfg.Users, router.UserConfig{
			ID: ownerUser, Name: ownerUser, Type: "service_account", Status: "active",
		})
	}
	hasProject := false
	for _, p := range cfg.Projects {
		if p.ID == project {
			hasProject = true
			break
		}
	}
	if !hasProject {
		cfg.Projects = append(cfg.Projects, router.ProjectConfig{
			ID: project, Name: project, Status: "active",
		})
	}
	hasMembership := false
	for _, m := range cfg.ProjectMemberships {
		if m.UserID == ownerUser && m.Project == project {
			hasMembership = true
			break
		}
	}
	if !hasMembership {
		cfg.ProjectMemberships = append(cfg.ProjectMemberships, router.ProjectMembershipConfig{
			UserID: ownerUser, Project: project, Role: "member", Status: "active",
		})
	}
}

// SiblingBackupPath returns a UTC timestamped backup path next to path.
func SiblingBackupPath(path string) string {
	return path + ".bak." + time.Now().UTC().Format("20060102T150405Z")
}

// ConfigDir is a convenience for adjacent env.json discovery.
func ConfigDir(path string) string {
	return filepath.Dir(path)
}
