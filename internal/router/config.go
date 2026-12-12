// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	"gopkg.in/yaml.v3"
)

type EligibilityConfig struct {
	// Nil preserves legacy behavior until the next minor release.
	ImplicitOpenAIToAnthropic *bool `yaml:"implicit_openai_to_anthropic"`
}

type TokenExchangeConfig struct {
	Enabled       bool                        `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	SigningKeyEnv string                      `yaml:"signing_key_env,omitempty" json:"signingKeyEnv,omitempty"`
	DefaultTTL    string                      `yaml:"default_ttl,omitempty" json:"defaultTtl,omitempty"`
	Issuers       []TokenExchangeIssuerConfig `yaml:"issuers,omitempty" json:"issuers,omitempty"`
}

type TokenExchangeIssuerConfig struct {
	IssuerURL           string                      `yaml:"issuer" json:"issuer"`
	Audience            string                      `yaml:"audience" json:"audience"`
	TaskClaim           string                      `yaml:"task_claim,omitempty" json:"taskClaim,omitempty"`
	Algorithms          []string                    `yaml:"algorithms,omitempty" json:"algorithms,omitempty"`
	AllowedJWKSHosts    []string                    `yaml:"allowed_jwks_hosts,omitempty" json:"allowedJwksHosts,omitempty"`
	AllowPrivateNetwork bool                        `yaml:"allow_private_network,omitempty" json:"allowPrivateNetwork,omitempty"`
	Subjects            []TokenExchangeSubjectGrant `yaml:"subjects" json:"subjects"`
}

type TokenExchangeSubjectGrant struct {
	Claim         string   `yaml:"claim" json:"claim"`
	Value         string   `yaml:"value" json:"value"`
	CallerID      string   `yaml:"caller_id" json:"callerId"`
	HumanOwner    string   `yaml:"human_owner" json:"humanOwner"`
	AllowedGroups []string `yaml:"allowed_groups" json:"allowedGroups"`
	MaxSpendUSD   float64  `yaml:"max_spend_usd" json:"maxSpendUsd"`
	MaxTokens     int      `yaml:"max_tokens" json:"maxTokens"`
	AllowedTools  []string `yaml:"allowed_tools,omitempty" json:"allowedTools,omitempty"`
	TaskID        string   `yaml:"task_id,omitempty" json:"taskId,omitempty"`
}

func (c EligibilityConfig) implicitEnabled() bool {
	return c.ImplicitOpenAIToAnthropic == nil || *c.ImplicitOpenAIToAnthropic
}

type Config struct {
	Eligibility EligibilityConfig    `yaml:"eligibility"`
	Security    RouterSecurityConfig `yaml:"security" json:"security,omitempty"`
	Server      ServerConfig         `yaml:"server"`
	// Admin is the control plane's own listener (#809). File configuration
	// enables it by default; explicit false keeps one listener.
	Admin              AdminPlaneConfig          `yaml:"admin" json:"admin"`
	Users              []UserConfig              `yaml:"users"`
	Projects           []ProjectConfig           `yaml:"projects"`
	ProjectMemberships []ProjectMembershipConfig `yaml:"project_memberships"`
	Provider           map[string]ProviderConfig `yaml:"providers"`
	Models             map[string]ModelGroup     `yaml:"models"`
	Callers            []CallerConfig            `yaml:"callers"`
	MCP                MCPGatewayConfig          `yaml:"mcp"`
	StatePath          string                    `yaml:"state_path"`
	baseDir            string
	declaredStatePath  string // Integrity identity used by existing signed quota files.
	// secretEnvRefs names the environment variables expanded into this
	// config (${NAME} references and env.json keys) so later errors can be
	// redacted by name. See secret_redaction.go.
	secretEnvRefs []string
}

// MCPGatewayConfig configures the caller-authenticated MCP gateway.
type MCPGatewayConfig struct {
	Enabled   bool                 `yaml:"enabled"`
	Path      string               `yaml:"path"`
	TimeoutMS int                  `yaml:"timeout_ms"`
	RPM       int                  `yaml:"rpm"`
	Servers   []MCPServerConfig    `yaml:"servers"`
	Policies  []MCPPolicyConfig    `yaml:"policies"`
	Limits    []MCPToolLimitConfig `yaml:"limits"`
}

// MCPServerConfig identifies one upstream MCP server and an optional static credential.
type MCPServerConfig struct {
	Name            string   `yaml:"name"`
	URL             string   `yaml:"url"`
	CredentialEnv   string   `yaml:"credential_env"`
	AllowHosts      []string `yaml:"allow_hosts"`
	AllowHTTP       bool     `yaml:"allow_http"`
	ProtocolVersion string   `yaml:"protocol_version"`
}

// MCPPolicyConfig limits selected callers, projects, or model groups to named tools.
type MCPPolicyConfig struct {
	Caller        string   `yaml:"caller"`
	Project       string   `yaml:"project"`
	ModelGroup    string   `yaml:"model_group"`
	Tools         []string `yaml:"tools"`
	DenyByDefault bool     `yaml:"deny_by_default"`
}

// MCPToolLimitConfig caps requests and estimated spend for one caller. An
// empty tool applies the spend ceiling to the caller across all MCP tools.
type MCPToolLimitConfig struct {
	Caller         string  `yaml:"caller"`
	Tool           string  `yaml:"tool"`
	RPM            int     `yaml:"rpm"`
	HourlyUSD      float64 `yaml:"hourly_usd"`
	DailyUSD       float64 `yaml:"daily_usd"`
	CostPerCallUSD float64 `yaml:"cost_per_call_usd"`
}

type RouterSecurityConfig struct {
	KeyHygiene    KeyHygieneConfig    `yaml:"key_hygiene" json:"keyHygiene,omitempty"`
	TokenExchange TokenExchangeConfig `yaml:"token_exchange,omitempty" json:"tokenExchange,omitempty"`
}

type KeyHygieneConfig struct {
	MinEntropyBits int  `yaml:"min_entropy_bits" json:"minEntropyBits,omitempty"`
	Enforce        bool `yaml:"enforce" json:"enforce,omitempty"`
}

const defaultMaxSSELineBytes = 8 << 20
const defaultMaxInflightSSELineBytes = 64 << 20
const minMaxSSELineBytes = 64 << 10
const maxMaxSSELineBytes = 32 << 20
const maxMaxInflightSSELineBytes = 1 << 30

type StreamingConfig struct {
	MaxSSELineBytes      int    `yaml:"max_sse_line_bytes" json:"maxSseLineBytes"`
	MaxInflightLineBytes int    `yaml:"max_inflight_line_bytes" json:"maxInflightLineBytes"`
	Translator           string `yaml:"translator" json:"translator"`
}

// Model identity modes for server.responses.model_identity. Upstream reports
// the selected provider model on caller-facing responses (the historical
// behavior); requested_group reports the router model group the caller asked
// for, while usage, attempts, logs and cache keys keep the upstream model.
const (
	ModelIdentityUpstream       = "upstream"
	ModelIdentityRequestedGroup = "requested_group"
)

type ResponsesConfig struct {
	ModelIdentity string `yaml:"model_identity" json:"model_identity"`
}

type ToolFirewallConfig struct {
	Mode                   string                     `yaml:"mode" json:"mode,omitempty"`
	URLAllowHosts          []string                   `yaml:"url_allow_hosts" json:"urlAllowHosts,omitempty"`
	BuiltInRules           map[string]bool            `yaml:"built_in_rules" json:"builtInRules,omitempty"`
	Deny                   []ToolFirewallDenyRule     `yaml:"deny" json:"deny,omitempty"`
	Sequences              []ToolFirewallSequenceRule `yaml:"sequences" json:"sequences,omitempty"`
	ApprovalTimeoutMS      int                        `yaml:"approval_timeout_ms" json:"approvalTimeoutMs,omitempty"`
	MaxPendingApprovals    int                        `yaml:"max_pending_approvals" json:"maxPendingApprovals,omitempty"`
	ConversationTTLSeconds int                        `yaml:"conversation_ttl_seconds" json:"conversationTtlSeconds,omitempty"`
	MaxConversations       int                        `yaml:"max_conversations" json:"maxConversations,omitempty"`
}

type ToolFirewallDenyRule struct {
	Tool           string `yaml:"tool" json:"tool,omitempty"`
	ToolRegex      string `yaml:"tool_regex" json:"toolRegex,omitempty"`
	ArgsRegex      string `yaml:"args_regex" json:"argsRegex,omitempty"`
	AnyArgContains string `yaml:"any_arg_contains" json:"anyArgContains,omitempty"`
}

type ToolFirewallSequenceRule struct {
	FirstTool      string `yaml:"first_tool" json:"firstTool"`
	FirstArgsRegex string `yaml:"first_args_regex" json:"firstArgsRegex,omitempty"`
	ThenTool       string `yaml:"then_tool" json:"thenTool"`
	WithinTurns    int    `yaml:"within_turns" json:"withinTurns"`
	Action         string `yaml:"action" json:"action"`
}

// ResolveInstanceBaseDir computes the same base for offline consumers of raw
// configuration files without rewriting their relative settings.
func ResolveInstanceBaseDir(configPath, dataDir string) (string, error) {
	if configPath == "" {
		return "", errors.New("config path is required")
	}
	dir, err := filepath.Abs(filepath.Dir(configPath))
	if err != nil {
		return "", fmt.Errorf("resolve config directory: %w", err)
	}
	return instanceBaseDir(dir, dataDir), nil
}

// InstanceBaseDir returns the absolute filesystem base of this instance.
// For database configurations the bootstrap file owns the base across reloads.
func (c *Config) InstanceBaseDir() string {
	if c == nil {
		return ""
	}
	return instanceBaseDir(c.baseDir, c.Server.DataDir)
}

func instanceBaseDir(configDir, dataDir string) string {
	if filepath.IsAbs(dataDir) {
		return filepath.Clean(dataDir)
	}
	if configDir == "" {
		return ""
	}
	return filepath.Join(configDir, dataDir)
}

type ServerConfig struct {
	QuotaDefaults   *QuotaConfig          `yaml:"quota_defaults,omitempty" json:"quota_defaults,omitempty"`
	DataDir         string                `yaml:"data_dir,omitempty" json:"data_dir,omitempty"`
	Detectors       []DetectorConfig      `yaml:"detectors,omitempty" json:"detectors,omitempty"`
	AutoContainment AutoContainmentConfig `yaml:"auto_containment,omitempty" json:"auto_containment,omitempty"`
	Streaming       StreamingConfig       `yaml:"streaming" json:"streaming"`
	// HTTP server deadlines (#759). Zero selects the default. The write
	// deadline is absolute, so it defaults above the upstream budget; event
	// streams additionally get a progress deadline (StreamIdleTimeoutMS).
	ReadTimeoutMS       int                       `yaml:"read_timeout_ms" json:"readTimeoutMs,omitempty"`
	WriteTimeoutMS      int                       `yaml:"write_timeout_ms" json:"writeTimeoutMs,omitempty"`
	IdleTimeoutMS       int                       `yaml:"idle_timeout_ms" json:"idleTimeoutMs,omitempty"`
	StreamIdleTimeoutMS int                       `yaml:"stream_idle_timeout_ms" json:"streamIdleTimeoutMs,omitempty"`
	Responses           ResponsesConfig           `yaml:"responses" json:"responses"`
	Identifiers         IdentifierConfig          `yaml:"identifiers"`
	Listen              string                    `yaml:"listen"`
	DefaultModelGroup   string                    `yaml:"default_model_group"`
	OpenAICompatibility OpenAICompatibilityConfig `yaml:"openai_compatibility" json:"openai_compatibility"`
	AdminAuth           AdminAuthConfig           `yaml:"admin_auth"`
	ContainmentWebhook  ContainmentWebhookConfig  `yaml:"containment_webhook" json:"containmentWebhook,omitempty"`
	// TLS configures the serving listener's own certificate (#810). The zero
	// value keeps the v4.7 plaintext listener.
	TLS          ServerTLSConfig      `yaml:"tls,omitempty"`
	AdminReports AdminReportsConfig   `yaml:"admin_reports"`
	Security     SecurityEventsConfig `yaml:"security" json:"security,omitempty"`
	// AdminAPI is the `admin.api` block of the /admin/v1 contract. The documented defaults
	// apply when it is absent.
	AdminAPI                    AdminAPIConfig                    `yaml:"admin_api" json:"admin_api"`
	ClientIP                    ClientIPConfig                    `yaml:"client_ip" json:"client_ip"`
	Cache                       CacheConfig                       `yaml:"cache"`
	Logging                     LoggingConfig                     `yaml:"logging"`
	UsageDB                     UsageDBConfig                     `yaml:"usage_db"`
	ProviderUsageReconciliation ProviderUsageReconciliationConfig `yaml:"provider_usage_reconciliation" json:"providerUsageReconciliation,omitempty"`
	ConfigSource                ConfigSourceConfig                `yaml:"config_source" json:"config_source"`
	Upstream                    UpstreamConfig                    `yaml:"upstream"`
	Diagnostics                 DiagnosticsConfig                 `yaml:"diagnostics"`
	ContentCapture              ContentCaptureConfig              `yaml:"content_capture"`
	Retention                   RetentionConfig                   `yaml:"retention"`
	DecisionTelemetry           DecisionTelemetryConfig           `yaml:"decision_telemetry"`
	TrafficShape                ServerTrafficShapeConfig          `yaml:"traffic_shape" json:"traffic_shape"`
	Trace                       TraceConfig                       `yaml:"trace" json:"trace,omitempty"`
	// ExperimentProfiles holds opt-in, scoped TTFT delay and delivered-token
	// pacing profiles for endpoint-bound agent studies (#379). They are off by
	// default, must be scoped to experiment callers/groups/targets, and never
	// change traffic that does not match a scope.
	ExperimentProfiles map[string]ExperimentProfileConfig `yaml:"experiment_profiles" json:"experimentProfiles,omitempty"`
	// ReasoningProvenance binds opaque provider reasoning history to the
	// provider account, model and dialect that minted it (#622).
	ReasoningProvenance ReasoningProvenanceConfig `yaml:"reasoning_provenance" json:"reasoningProvenance,omitempty"`
	// ResponsesAffinity enables owner-bound stored Responses affinity for
	// explicitly listed model groups (#533). It is off by default.
	ResponsesAffinity ResponsesAffinityConfig `yaml:"responses_affinity" json:"responsesAffinity,omitempty"`
	ToolFirewall      ToolFirewallConfig      `yaml:"tool_firewall" json:"toolFirewall,omitempty"`
	Hierarchy         HierarchyConfig         `yaml:"hierarchy" json:"hierarchy,omitempty"`
}

// TraceConfig controls which immediate network peers may establish inbound
// trace context. Outbound trace propagation is configured per provider.
type TraceConfig struct {
	TrustedParentCIDRs []string `yaml:"trusted_parent_cidrs" json:"trustedParentCidrs,omitempty"`
}

// AutoContainmentConfig maps enforce-mode detector signals to bounded key actions.
// It is off by default; shadow mode records proposed actions without changing admission.
type AutoContainmentConfig struct {
	Mode                   string                      `yaml:"mode" json:"mode,omitempty"`
	MaxActionsPerMinute    int                         `yaml:"max_actions_per_minute" json:"maxActionsPerMinute,omitempty"`
	UnlimitedThrottleLimit int                         `yaml:"unlimited_throttle_limit,omitempty" json:"unlimitedThrottleLimit,omitempty"`
	ExemptCallers          []string                    `yaml:"exempt_callers,omitempty" json:"exemptCallers,omitempty"`
	Rules                  []AutoContainmentRuleConfig `yaml:"rules,omitempty" json:"rules,omitempty"`
}

type AutoContainmentRuleConfig struct {
	DetectorID      string `yaml:"detector_id" json:"detectorId"`
	Severity        string `yaml:"severity" json:"severity"`
	Action          string `yaml:"action" json:"action"`
	TTLMS           int    `yaml:"ttl_ms" json:"ttlMs"`
	ThrottlePercent int    `yaml:"throttle_percent,omitempty" json:"throttlePercent,omitempty"`
}

// ContainmentWebhookConfig enables signed SOAR/EDR containment requests.
type ContainmentWebhookConfig struct {
	Enabled         bool   `yaml:"enabled" json:"enabled,omitempty"`
	SecretEnv       string `yaml:"secret_env" json:"secretEnv,omitempty"`
	TimestampWindow string `yaml:"timestamp_window" json:"timestampWindow,omitempty"`
}

// DetectorConfig configures one external or built-in security detector.
type DetectorConfig struct {
	ID              string   `yaml:"id" json:"id"`
	URL             string   `yaml:"url,omitempty" json:"url,omitempty"`
	AllowHosts      []string `yaml:"allow_hosts,omitempty" json:"allowHosts,omitempty"`
	AllowHTTP       bool     `yaml:"allow_http,omitempty" json:"allowHttp,omitempty"`
	Builtin         string   `yaml:"builtin,omitempty" json:"builtin,omitempty"`
	Mode            string   `yaml:"mode,omitempty" json:"mode,omitempty"`
	TimeoutMS       int      `yaml:"timeout_ms,omitempty" json:"timeoutMs,omitempty"`
	OnError         string   `yaml:"on_error,omitempty" json:"onError,omitempty"`
	SampleRate      float64  `yaml:"sample_rate,omitempty" json:"sampleRate,omitempty"`
	IncludeSegments []string `yaml:"include_segments,omitempty" json:"includeSegments,omitempty"`
}

// ReasoningProvenanceConfig controls opaque reasoning provenance binding.
// Mode is off by default, so no client-visible bytes change unless an operator
// enables observe or enforce.
type ReasoningProvenanceConfig struct {
	Mode   string `yaml:"mode" json:"mode"`
	KeyEnv string `yaml:"key_env" json:"keyEnv,omitempty"`
	KeyID  string `yaml:"key_id" json:"keyId,omitempty"`
	TTL    string `yaml:"ttl" json:"ttl,omitempty"`
}

type OpenAICompatibilityConfig struct {
	TolerateResponsesBodyOnChatEndpoint bool `yaml:"tolerate_responses_body_on_chat_endpoint" json:"tolerateResponsesBodyOnChatEndpoint"`
}

type AdminAuthConfig struct {
	Basic         AdminBasicAuthConfig     `yaml:"basic" json:"basic"`
	OIDC          AdminOIDCConfig          `yaml:"oidc" json:"oidc"`
	APIKeys       []AdminAPIKeyConfig      `yaml:"api_keys" json:"api_keys"`
	Sessions      AdminSessionConfig       `yaml:"sessions" json:"sessions"`
	Authorization AdminAuthorizationConfig `yaml:"authorization" json:"authorization"`
}

// AdminAPIKeyConfig is one dedicated admin API key (#350). The raw key is a
// bearer token of the form "rtr_admin_<key_id>_<secret>" shown to the
// operator once at generation time; the router stores only the
// PBKDF2-HMAC-SHA3-512 verifier named by KeyHashEnv. Admin keys authenticate
// /admin/* routes only and are never caller or provider credentials. Rotate
// by adding the replacement key, deploying, then removing or disabling the
// old key (status: disabled).
type AdminAPIKeyConfig struct {
	KeyID       string   `yaml:"key_id" json:"key_id"`
	KeyHashEnv  string   `yaml:"key_hash_env" json:"key_hash_env"`
	Subject     string   `yaml:"subject" json:"subject"`
	Domain      string   `yaml:"domain" json:"domain"`
	Permissions []string `yaml:"permissions" json:"permissions"`
	Status      string   `yaml:"status" json:"status"`
}

type AdminAuthorizationConfig struct {
	Enabled    bool     `yaml:"enabled" json:"enabled"`
	Source     string   `yaml:"source" json:"source"`
	PolicyFile string   `yaml:"policy_file" json:"policy_file"`
	Policy     []string `yaml:"policy" json:"policy"`
	// MaxStaleness bounds how old the last complete authoritative policy
	// synchronization may be before mutating administrator requests are
	// refused with 503 policy-stale. Empty keeps the 30s default; SQLite and
	// static policy sources are exempt. A non-positive or unparseable value is
	// a configuration error at startup, never a request error.
	MaxStaleness string `yaml:"max_staleness" json:"max_staleness"`
}

type AdminReportsConfig struct {
	Enabled        bool                        `yaml:"enabled" json:"enabled"`
	PathPrefix     string                      `yaml:"path_prefix" json:"path_prefix"`
	DefaultSince   string                      `yaml:"default_since" json:"default_since"`
	MaxRange       string                      `yaml:"max_range" json:"max_range"`
	MaxRows        int                         `yaml:"max_rows" json:"max_rows"`
	ExportMarkdown bool                        `yaml:"export_markdown" json:"export_markdown"`
	Baselines      []AdminReportBaselineConfig `yaml:"baselines" json:"baselines"`
	CFOTeams       map[string]string           `yaml:"cfo_teams" json:"cfo_teams,omitempty"`
	Security       AdminSecurityReportsConfig  `yaml:"security" json:"security"`
}

type AdminSecurityReportsConfig struct {
	Enabled       bool `yaml:"enabled" json:"enabled"`
	RetentionDays int  `yaml:"retention_days" json:"retention_days"`
}

// SecurityEventsConfig controls the opt-in OCSF JSON Lines event stream.
type SecurityEventsConfig struct {
	Events SecurityEventStreamConfig `yaml:"events" json:"events,omitempty"`
}

type SecurityEventStreamConfig struct {
	Enabled           bool     `yaml:"enabled" json:"enabled,omitempty"`
	Version           string   `yaml:"version" json:"version,omitempty"`
	Output            string   `yaml:"output" json:"output,omitempty"`
	Path              string   `yaml:"path" json:"path,omitempty"`
	WebhookURL        string   `yaml:"webhook_url" json:"webhookUrl,omitempty"`
	WebhookAllowHosts []string `yaml:"webhook_allow_hosts,omitempty" json:"webhookAllowHosts,omitempty"`
	WebhookSecretEnv  string   `yaml:"webhook_secret_env" json:"webhookSecretEnv,omitempty"`
}

type ClientIPConfig struct {
	TrustedProxyCIDRs []string          `yaml:"trusted_proxy_cidrs" json:"trusted_proxy_cidrs"`
	HeaderOrder       []string          `yaml:"header_order" json:"header_order"`
	StoreIP           *bool             `yaml:"store_ip" json:"store_ip"`
	ASNPrefixes       []ASNPrefixConfig `yaml:"asn_prefixes,omitempty" json:"asn_prefixes,omitempty"`
}

type ASNPrefixConfig struct {
	CIDR string `yaml:"cidr" json:"cidr"`
	ASN  uint32 `yaml:"asn" json:"asn"`
}

type CallerBindingConfig struct {
	Mode         string   `yaml:"mode,omitempty" json:"mode,omitempty"`
	AllowedCIDRs []string `yaml:"allowed_cidrs,omitempty" json:"allowed_cidrs,omitempty"`
	AllowedASNs  []uint32 `yaml:"allowed_asns,omitempty" json:"allowed_asns,omitempty"`
	MTLSSPIFFEID string   `yaml:"mtls_spiffe_id,omitempty" json:"mtls_spiffe_id,omitempty"`
	MTLSSubject  string   `yaml:"mtls_subject,omitempty" json:"mtls_subject,omitempty"`
}

type AdminReportBaselineConfig struct {
	ID                       string  `yaml:"id" json:"id"`
	Name                     string  `yaml:"name" json:"name"`
	PricingSource            string  `yaml:"pricing_source" json:"pricing_source"`
	PricingUpdatedAt         string  `yaml:"pricing_updated_at" json:"pricing_updated_at"`
	InputPricePerMillionUSD  float64 `yaml:"input_price_per_million_usd" json:"inputPricePerMillionUsd"`
	OutputPricePerMillionUSD float64 `yaml:"output_price_per_million_usd" json:"outputPricePerMillionUsd"`
	Notes                    string  `yaml:"notes" json:"notes"`
}

type AdminBasicAuthConfig struct {
	Enabled           bool                 `yaml:"enabled" json:"enabled"`
	Realm             string               `yaml:"realm" json:"realm"`
	AllowInsecureHTTP bool                 `yaml:"allow_insecure_http" json:"allowInsecureHttp"`
	TrustedProxyCIDRs []string             `yaml:"trusted_proxy_cidrs" json:"trustedProxyCidrs"`
	Users             []AdminBasicAuthUser `yaml:"users" json:"users"`
}

type AdminBasicAuthUser struct {
	Username        string   `yaml:"username" json:"username"`
	PasswordHashEnv string   `yaml:"password_hash_env" json:"passwordHashEnv,omitempty"`
	Subject         string   `yaml:"subject" json:"subject"`
	Domain          string   `yaml:"domain" json:"domain"`
	Permissions     []string `yaml:"permissions" json:"permissions,omitempty"`
}

type AdminOIDCConfig struct {
	Enabled         bool     `yaml:"enabled" json:"enabled"`
	IssuerURL       string   `yaml:"issuer_url" json:"issuerUrl"`
	ClientIDEnv     string   `yaml:"client_id_env" json:"clientIdEnv"`
	ClientSecretEnv string   `yaml:"client_secret_env" json:"clientSecretEnv"`
	RedirectURL     string   `yaml:"redirect_url" json:"redirectUrl"`
	Scopes          []string `yaml:"scopes" json:"scopes"`
	AllowedDomains  []string `yaml:"allowed_domains" json:"allowedDomains"`
	GroupsClaim     string   `yaml:"groups_claim" json:"groupsClaim"`
	EmailClaim      string   `yaml:"email_claim" json:"emailClaim"`
	SubjectClaim    string   `yaml:"subject_claim" json:"subjectClaim"`
	Domain          string   `yaml:"domain" json:"domain"`
}

type AdminSessionConfig struct {
	CookieName    string        `yaml:"cookie_name" json:"cookieName"`
	TTL           time.Duration `yaml:"ttl" json:"ttl"`
	SecureCookies *bool         `yaml:"secure_cookies" json:"secureCookies"`
	SameSite      string        `yaml:"same_site" json:"sameSite"`
}

type UpstreamTLSConfig struct {
	PostQuantum string `yaml:"post_quantum,omitempty" json:"postQuantum,omitempty"`
}

type UpstreamConfig struct {
	TLS                     UpstreamTLSConfig `yaml:"tls,omitempty" json:"tls,omitempty"`
	MaxRouterHops           int               `yaml:"max_router_hops"`
	TimeoutMS               int               `yaml:"timeout_ms"`
	DefaultAttemptTimeoutMS int               `yaml:"default_attempt_timeout_ms"`
	MaxResponseBytes        int               `yaml:"max_response_bytes"`
	AllowPrivateImageURLs   bool              `yaml:"allow_private_image_urls"`
}

type DiagnosticsConfig struct {
	Enabled                     *bool `yaml:"enabled"`
	RetentionDays               int   `yaml:"retention_days"`
	StoreSanitizedUpstreamError *bool `yaml:"store_sanitized_upstream_errors"`
	MaxErrorBytes               int   `yaml:"max_error_bytes"`
}

type ContentCaptureConfig struct {
	Enabled                 bool                           `yaml:"enabled" json:"enabled"`
	RetentionDays           int                            `yaml:"retention_days" json:"retention_days"`
	CaptureRequest          bool                           `yaml:"capture_request" json:"capture_request"`
	CaptureResponse         bool                           `yaml:"capture_response" json:"capture_response"`
	CaptureToolCalls        bool                           `yaml:"capture_tool_calls" json:"capture_tool_calls"`
	CaptureImages           bool                           `yaml:"capture_images" json:"capture_images"`
	CaptureUpstreamErrors   bool                           `yaml:"capture_upstream_errors" json:"capture_upstream_errors"`
	CaptureHeadersAllowlist []string                       `yaml:"capture_headers_allowlist" json:"capture_headers_allowlist"`
	RedactBeforeStorage     *bool                          `yaml:"redact_before_storage" json:"redact_before_storage"`
	RedactionPatterns       []ContentCaptureRedactionRule  `yaml:"redaction_patterns" json:"redaction_patterns"`
	MaxCaptureBytes         int                            `yaml:"max_capture_bytes" json:"max_capture_bytes"`
	Encryption              ContentCaptureEncryptionConfig `yaml:"encryption" json:"encryption"`
}

type ContentCaptureRedactionRule struct {
	Name       string `yaml:"name" json:"name"`
	Expression string `yaml:"expression" json:"expression"`
}

type ContentCaptureEncryptionConfig struct {
	Enabled    bool   `yaml:"enabled" json:"enabled"`
	LocalKeyID string `yaml:"local_key_id" json:"local_key_id"`
}

// UnmarshalYAML accepts local_key_id and the deprecated kms_key_id alias.
func (c *ContentCaptureEncryptionConfig) UnmarshalYAML(value *yaml.Node) error {
	var raw struct {
		Enabled    bool   `yaml:"enabled"`
		LocalKeyID string `yaml:"local_key_id"`
		KMSKeyID   string `yaml:"kms_key_id"` // deprecated alias for local_key_id
	}
	if err := value.Decode(&raw); err != nil {
		return err
	}
	c.Enabled = raw.Enabled
	c.LocalKeyID = strings.TrimSpace(raw.LocalKeyID)
	if c.LocalKeyID == "" {
		c.LocalKeyID = strings.TrimSpace(raw.KMSKeyID)
	}
	return nil
}

type RetentionConfig struct {
	Enabled          bool                   `yaml:"enabled" json:"enabled"`
	DryRun           *bool                  `yaml:"dry_run" json:"dry_run"`
	DefaultBatchSize int                    `yaml:"default_batch_size" json:"default_batch_size"`
	Classes          []RetentionClassConfig `yaml:"classes" json:"classes"`
}

type RetentionClassConfig struct {
	DataClass              string `yaml:"data_class" json:"data_class"`
	Enabled                *bool  `yaml:"enabled" json:"enabled"`
	RetentionDays          int    `yaml:"retention_days" json:"retention_days"`
	BatchSize              int    `yaml:"batch_size" json:"batch_size"`
	RequireFinalizedRollup bool   `yaml:"require_finalized_rollup" json:"require_finalized_rollup"`
}

type CacheConfig struct {
	Enabled            bool          `yaml:"enabled"`
	MaxBytes           int64         `yaml:"max_bytes"`
	DefaultTTL         time.Duration `yaml:"default_ttl"`
	UpstreamSaltKeyEnv string        `yaml:"upstream_salt_key_env,omitempty" json:"upstreamSaltKeyEnv,omitempty"`
}

type LoggingConfig struct {
	Path     string `yaml:"path"`
	RotateMB int64  `yaml:"rotate_mb"`
	Keep     int    `yaml:"keep"`
}

type UsageDBConfig struct {
	DrainTimeoutMS  int    `yaml:"drain_timeout_ms"`
	Driver          string `yaml:"driver"`
	Path            string `yaml:"path"`
	DSN             string `yaml:"dsn"`
	Enable          *bool  `yaml:"enabled"`
	MigrationPolicy string `yaml:"migration_policy"`
}

// ProviderUsageReconciliationConfig enables a bounded daily comparison with provider billing data.
type ProviderUsageReconciliationConfig struct {
	Enabled         bool                               `yaml:"enabled" json:"enabled,omitempty"`
	ThresholdUSD    float64                            `yaml:"threshold_usd" json:"thresholdUsd,omitempty"`
	TimeoutMS       int                                `yaml:"timeout_ms" json:"timeoutMs,omitempty"`
	MaxPages        int                                `yaml:"max_pages" json:"maxPages,omitempty"`
	ScheduleHourUTC *int                               `yaml:"schedule_hour_utc" json:"scheduleHourUtc,omitempty"`
	MaxCatchUpDays  int                                `yaml:"max_catch_up_days" json:"maxCatchUpDays,omitempty"`
	Providers       []ProviderUsageReconciliationEntry `yaml:"providers" json:"providers,omitempty"`
}

// ProviderUsageReconciliationEntry maps one router provider to its vendor billing identity.
type ProviderUsageReconciliationEntry struct {
	Provider      string `yaml:"provider" json:"provider"`
	Kind          string `yaml:"kind" json:"kind"`
	CredentialEnv string `yaml:"credential_env" json:"credentialEnv,omitempty"`
	ProviderKeyID string `yaml:"provider_key_id" json:"providerKeyId,omitempty"`
	AWSRegion     string `yaml:"aws_region" json:"awsRegion,omitempty"`
	AWSRoleARN    string `yaml:"aws_role_arn" json:"awsRoleArn,omitempty"`
}

// ConfigSourceConfig selects whether the router serves from a local YAML file
// or from the relational configuration control plane. Mode "yaml" (default)
// preserves today's file-owned installs. Mode "database" loads the active
// canonical YAML document for RuntimeScope from the control-plane database.
type ConfigSourceConfig struct {
	Mode              string `yaml:"mode" json:"mode"`
	RuntimeScope      string `yaml:"runtime_scope" json:"runtime_scope"`
	DSNEnv            string `yaml:"dsn_env" json:"dsn_env"`
	Driver            string `yaml:"driver" json:"driver"`
	Path              string `yaml:"path" json:"path"`
	RefreshIntervalMS int    `yaml:"refresh_interval_ms" json:"refresh_interval_ms"`
	// RequireValidationStatus, when set (for example "passed"), makes Admin
	// API group writes refuse targets whose validation.status does not match
	// unless the caller holds config:force and sets force (#395).
	RequireValidationStatus string `yaml:"require_validation_status" json:"require_validation_status"`
}

type DecisionTelemetryConfig struct {
	Enabled            bool  `yaml:"enabled" json:"enabled"`
	MaxCandidates      int   `yaml:"max_candidates" json:"max_candidates"`
	MaxFilterReasons   int   `yaml:"max_filter_reasons" json:"max_filter_reasons"`
	RecordCandidates   *bool `yaml:"record_candidates" json:"record_candidates"`
	RecordCacheReasons *bool `yaml:"record_cache_reasons" json:"record_cache_reasons"`
}

type ProviderConfig struct {
	BaseURL        string                     `yaml:"base_url"`
	Dialect        string                     `yaml:"dialect"`
	UpstreamKind   string                     `yaml:"upstream_kind" json:"upstreamKind,omitempty"`
	PropagateTrace *bool                      `yaml:"propagate_trace,omitempty" json:"propagate_trace,omitempty"`
	APIKey         string                     `yaml:"api_key"`
	APIKeyEnv      string                     `yaml:"api_key_env"`
	KeyID          string                     `yaml:"key_id"`
	AuthScheme     string                     `yaml:"auth_scheme"`
	Headers        map[string]string          `yaml:"headers"`
	TrafficShape   TrafficShapeConfig         `yaml:"traffic_shape" json:"trafficShape,omitempty"`
	SpendBreaker   ProviderSpendBreakerConfig `yaml:"spend_breaker" json:"spendBreaker,omitempty"`
	Models         map[string]ProviderModel   `yaml:"models"`
}

// ProviderSpendBreakerConfig caps estimated spend attributed to one provider.
type ProviderSpendBreakerConfig struct {
	HourlyUSD float64 `yaml:"hourly_usd" json:"hourlyUsd,omitempty"`
	DailyUSD  float64 `yaml:"daily_usd" json:"dailyUsd,omitempty"`
	OnTrip    string  `yaml:"on_trip" json:"onTrip,omitempty"`
}

type ProviderModel struct {
	CacheWritePricePerMillionUSD *float64 `yaml:"cache_write_price_per_million_usd" json:"cacheWritePricePerMillionUsd,omitempty"`
	AllowedBetas                 []string `yaml:"allowed_betas" json:"allowedBetas,omitempty"`
	Model                        string   `yaml:"model" json:"model"`
	Dialect                      string   `yaml:"dialect" json:"dialect,omitempty"`
	DisplayName                  string   `yaml:"display_name" json:"displayName,omitempty"`
	ContextTokens                int      `yaml:"context_tokens" json:"contextTokens,omitempty"`
	InputPricePerMillionUSD      float64  `yaml:"input_price_per_million_usd" json:"inputPricePerMillionUsd,omitempty"`
	OutputPricePerMillionUSD     float64  `yaml:"output_price_per_million_usd" json:"outputPricePerMillionUsd,omitempty"`
	// CachedInputPricePerMillionUSD is nil when unknown; a non-nil zero means known free cache reads.
	CachedInputPricePerMillionUSD      *float64              `yaml:"cached_input_price_per_million_usd" json:"cachedInputPricePerMillionUsd,omitempty"`
	ImageInputPricePerMillionTokensUSD float64               `yaml:"image_input_price_per_million_tokens_usd" json:"imageInputPricePerMillionTokensUsd,omitempty"`
	ImageInputPricePerImageUSD         float64               `yaml:"image_input_price_per_image_usd" json:"imageInputPricePerImageUsd,omitempty"`
	PricingSource                      string                `yaml:"pricing_source" json:"pricingSource,omitempty"`
	PricingUpdatedAt                   string                `yaml:"pricing_updated_at" json:"pricingUpdatedAt,omitempty"`
	PricingNotes                       string                `yaml:"pricing_notes" json:"pricingNotes,omitempty"`
	ToolSupport                        ToolSupport           `yaml:"tool_support" json:"toolSupport,omitempty"`
	Reasoning                          ReasoningSupport      `yaml:"reasoning" json:"reasoning,omitempty"`
	InputModalities                    []string              `yaml:"input_modalities" json:"inputModalities,omitempty"`
	OutputModalities                   []string              `yaml:"output_modalities" json:"outputModalities,omitempty"`
	EmbeddingSpace                     string                `yaml:"embedding_space" json:"embeddingSpace,omitempty"`
	EmbeddingDimensions                []int                 `yaml:"embedding_dimensions" json:"embeddingDimensions,omitempty"`
	DefaultEmbeddingDimensions         int                   `yaml:"default_embedding_dimensions" json:"defaultEmbeddingDimensions,omitempty"`
	HonorsMaxTokens                    *bool                 `yaml:"honors_max_tokens" json:"honorsMaxTokens,omitempty"`
	ForceStoreFalse                    bool                  `yaml:"force_store_false" json:"forceStoreFalse,omitempty"`
	OutputTokenField                   string                `yaml:"output_token_field" json:"outputTokenField,omitempty"`
	ActivationEvidence                 ActivationEvidence    `yaml:"activation_evidence" json:"activationEvidence,omitempty"`
	TrafficShape                       TrafficShapeConfig    `yaml:"traffic_shape" json:"trafficShape,omitempty"`
	RequestShapeSupport                RequestShapeSupport   `yaml:"request_shape_support" json:"requestShapeSupport,omitempty"`
	ResponsesToChat                    ResponsesToChatBridge `yaml:"responses_to_chat" json:"responsesToChat,omitempty"`
	Bridges                            BridgeSupport         `yaml:"bridges" json:"bridges,omitempty"`
	// Weight is accepted for legacy configs but intentionally ignored.
	// Routing weights are group-local and belong on ModelGroup targets.
	Weight int    `yaml:"weight" json:"weight,omitempty"`
	RPM    int    `yaml:"rpm" json:"rpm,omitempty"`
	Tier   string `yaml:"tier" json:"tier,omitempty"`
	Cost   int    `yaml:"cost" json:"cost,omitempty"`
}

type ToolSupport struct {
	OpenAIChat        []string `yaml:"openai_chat" json:"openaiChat,omitempty"`
	OpenAIResponses   []string `yaml:"openai_responses" json:"openaiResponses,omitempty"`
	AnthropicMessages []string `yaml:"anthropic_messages" json:"anthropicMessages,omitempty"`
	ProviderHosted    []string `yaml:"provider_hosted" json:"providerHosted,omitempty"`
}

// ActivationEvidence records the exact text-only provider and router stages
// required before a catalogued dialect may become an active group target.
type ActivationEvidence struct {
	ExactModel       string `yaml:"exact_model" json:"exactModel,omitempty"`
	Dialect          string `yaml:"dialect" json:"dialect,omitempty"`
	DirectTextPassed bool   `yaml:"direct_text_passed" json:"directTextPassed,omitempty"`
	RouterTextPassed bool   `yaml:"router_text_passed" json:"routerTextPassed,omitempty"`
	ValidatedAt      string `yaml:"validated_at" json:"validatedAt,omitempty"`
}

type ReasoningSupport struct {
	Supported                     bool   `yaml:"supported" json:"supported,omitempty"`
	Mode                          string `yaml:"mode" json:"mode,omitempty"`
	Control                       string `yaml:"control" json:"control,omitempty"`
	DefaultOn                     bool   `yaml:"default_on" json:"defaultOn,omitempty"`
	MinBudgetTokens               int    `yaml:"min_budget_tokens" json:"minBudgetTokens,omitempty"`
	MaxBudgetTokens               int    `yaml:"max_budget_tokens" json:"maxBudgetTokens,omitempty"`
	BudgetMustBeLessThanMaxTokens bool   `yaml:"budget_must_be_less_than_max_tokens" json:"budgetMustBeLessThanMaxTokens,omitempty"`
	StreamBlock                   string `yaml:"stream_block" json:"streamBlock,omitempty"`
	RejectsMaxTokens              bool   `yaml:"rejects_max_tokens" json:"rejectsMaxTokens,omitempty"`
	RejectsTemperature            bool   `yaml:"rejects_temperature" json:"rejectsTemperature,omitempty"`
	RejectsTopP                   bool   `yaml:"rejects_top_p" json:"rejectsTopP,omitempty"`
	SupportsSummaries             bool   `yaml:"supports_summaries" json:"supportsSummaries,omitempty"`
	// WithTools, when explicitly false, declares that this target's outbound
	// dialect rejects a reasoning control together with function tools, for
	// example OpenAI Chat reasoning_effort plus a tools array (#703). Unset
	// means "not declared as unsupported" and keeps the target eligible.
	WithTools *bool `yaml:"with_tools" json:"withTools,omitempty"`
}

type ModelGroup struct {
	Strategy           string                   `yaml:"strategy"`
	ExternalPolicy     ExternalPolicyConfig     `yaml:"external_policy"`
	IntelligentRouting IntelligentRoutingConfig `yaml:"intelligent_routing"`
	// ToolRouting opts a `tool_aware` group into tool-call validation telemetry.
	// It is inert (and rejected) on every other strategy.
	ToolRouting    ToolRoutingConfig    `yaml:"tool_routing" json:"toolRouting,omitempty"`
	RoutingPolicy  RoutingPolicyConfig  `yaml:"routing_policy"`
	Contract       *ModelGroupContract  `yaml:"contract" json:"contract,omitempty"`
	VirtualModel   *VirtualModelConfig  `yaml:"virtual_model" json:"virtualModel,omitempty"`
	PIIFilter      PIIFilterConfig      `yaml:"pii_filter"`
	ContentCapture ContentCaptureConfig `yaml:"content_capture"`
	Canary         *CanaryGroupConfig   `yaml:"canary,omitempty" json:"canary,omitempty"`
	// SpendCeiling optionally caps semantic/dynamic_score escalation for this group.
	// Weighted and other strategies ignore it. Merge with caller spend_ceiling when both set.
	SpendCeiling     SpendCeilingConfig `yaml:"spend_ceiling" json:"spend_ceiling,omitempty"`
	AttemptTimeoutMS int                `yaml:"attempt_timeout_ms"`
	Targets          []Target           `yaml:"targets"`
}

// VirtualModelConfig selects targets from measured, imported eval capability vectors.
type VirtualModelConfig struct {
	TaskFamily         string   `yaml:"task_family" json:"taskFamily"`
	MinQualityScore    *float64 `yaml:"min_quality_score" json:"minQualityScore,omitempty"`
	MinToolReliability *float64 `yaml:"min_tool_reliability" json:"minToolReliability,omitempty"`
	MinContextTokens   int      `yaml:"min_context_tokens" json:"minContextTokens,omitempty"`
	MaxP95LatencyMS    *float64 `yaml:"max_p95_latency_ms" json:"maxP95LatencyMs,omitempty"`
	MaxCostUSD         *float64 `yaml:"max_cost_usd" json:"maxCostUsd,omitempty"`
}

func validateVirtualModelConfig(group string, model ModelGroup) error {
	config := model.VirtualModel
	if config == nil {
		return nil
	}
	if strings.TrimSpace(config.TaskFamily) == "" {
		return fmt.Errorf("model group %s virtual_model.task_family is required", group)
	}
	if config.MinContextTokens < 0 {
		return fmt.Errorf("model group %s virtual_model.min_context_tokens cannot be negative", group)
	}
	for field, value := range map[string]*float64{
		"min_quality_score":    config.MinQualityScore,
		"min_tool_reliability": config.MinToolReliability,
	} {
		if err := validateOptionalUnitInterval(group, "virtual_model."+field, value); err != nil {
			return err
		}
	}
	for field, value := range map[string]*float64{
		"max_p95_latency_ms": config.MaxP95LatencyMS,
		"max_cost_usd":       config.MaxCostUSD,
	} {
		if err := validateOptionalNonNegative(group, "virtual_model."+field, value); err != nil {
			return err
		}
	}
	for _, target := range model.Targets {
		if target.Validation == nil {
			continue
		}
		for family, vector := range target.Validation.Capabilities {
			if !validCapabilityLabel(family, 80) || vector.TaskFamily != family || !validCapabilityLabel(vector.EvalRunID, 128) || len(vector.EvalReportSHA256) != 64 || !strings.EqualFold(target.Validation.Status, "passed") || target.Validation.Harness != "eval-infra" {
				return fmt.Errorf("model group %s target %s/%s has invalid capability provenance", group, target.Provider, target.Model)
			}
			if _, err := time.Parse("2006-01-02", vector.MeasuredAt); err != nil {
				return fmt.Errorf("model group %s target %s/%s has invalid capability measurement date", group, target.Provider, target.Model)
			}
			if _, err := hex.DecodeString(vector.EvalReportSHA256); err != nil {
				return fmt.Errorf("model group %s target %s/%s has invalid capability report digest", group, target.Provider, target.Model)
			}
			if err := validateOptionalUnitInterval(group, "target capability quality_score", &vector.QualityScore); err != nil {
				return err
			}
			if vector.ToolReliability != nil {
				if err := validateOptionalUnitInterval(group, "target capability tool_reliability", vector.ToolReliability); err != nil {
					return err
				}
			}
			if vector.ContextTokens < 0 || math.IsNaN(vector.P95LatencyMS) || math.IsInf(vector.P95LatencyMS, 0) || vector.P95LatencyMS < 0 || math.IsNaN(vector.MeanCostUSD) || math.IsInf(vector.MeanCostUSD, 0) || vector.MeanCostUSD < 0 {
				return fmt.Errorf("model group %s target %s/%s has invalid capability metrics", group, target.Provider, target.Model)
			}
		}
	}
	return nil
}

func validCapabilityLabel(value string, limit int) bool {
	if value == "" || len(value) > limit {
		return false
	}
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("._:-", r) {
			continue
		}
		return false
	}
	return true
}

// CanaryGroup makes a targetless model name visible to selected callers.
type CanaryGroupConfig struct {
	Callers []string `yaml:"callers" json:"callers"`
}

// SpendCeilingConfig limits which tiers/costs semantic and dynamic_score may select.
// It is opt-in entitlement: unset means escalation strategies may select any eligible target.
type SpendCeilingConfig struct {
	// MaxEstimatedCostUSD caps estimated request cost (input+output list prices).
	MaxEstimatedCostUSD *float64 `yaml:"max_estimated_cost_usd" json:"max_estimated_cost_usd,omitempty"`
	// MaxTier is the highest allowed target tier under escalation (cheap < standard < heavy).
	MaxTier string `yaml:"max_tier" json:"max_tier,omitempty"`
	// AllowedTiers, when set, restricts escalation to these exact tier names.
	AllowedTiers []string `yaml:"allowed_tiers" json:"allowed_tiers,omitempty"`
	// TierCeilings optionally caps estimated USD cost per target tier name.
	TierCeilings map[string]float64 `yaml:"tier_ceilings" json:"tier_ceilings,omitempty"`
}

type ModelGroupContract struct {
	DisplayName        string                       `yaml:"display_name" json:"displayName,omitempty"`
	CallerVisibleNotes string                       `yaml:"caller_visible_notes" json:"callerVisibleNotes,omitempty"`
	IntendedWorkloads  []string                     `yaml:"intended_workloads" json:"intendedWorkloads,omitempty"`
	SupportedAPIShapes []string                     `yaml:"supported_api_shapes" json:"supportedApiShapes,omitempty"`
	RequiredCaps       ContractRequiredCapabilities `yaml:"required_capabilities" json:"requiredCapabilities,omitempty"`
	QualityFloor       ContractQualityFloor         `yaml:"quality_floor" json:"qualityFloor,omitempty"`
	OperationalTargets ContractOperationalTargets   `yaml:"operational_targets" json:"operationalTargets,omitempty"`
	Reporting          ContractReporting            `yaml:"reporting" json:"reporting,omitempty"`
}

type ContractRequiredCapabilities struct {
	Tools                           bool     `yaml:"tools" json:"tools,omitempty"`
	ForcedToolChoice                bool     `yaml:"forced_tool_choice" json:"forcedToolChoice,omitempty"`
	StructuredOutputs               bool     `yaml:"structured_outputs" json:"structuredOutputs,omitempty"`
	Reasoning                       bool     `yaml:"reasoning" json:"reasoning,omitempty"`
	InputModalities                 []string `yaml:"input_modalities" json:"inputModalities,omitempty"`
	OutputModalities                []string `yaml:"output_modalities" json:"outputModalities,omitempty"`
	MinContextTokens                int      `yaml:"min_context_tokens" json:"minContextTokens,omitempty"`
	HonorsMaxTokensWhenCallerCapped bool     `yaml:"honors_max_tokens_when_caller_capped" json:"honorsMaxTokensWhenCallerCapped,omitempty"`
}

type ContractQualityFloor struct {
	RequireTags             []string `yaml:"require_tags" json:"requireTags,omitempty"`
	MinEvalQualityScore     *float64 `yaml:"min_eval_quality_score" json:"minEvalQualityScore,omitempty"`
	MinEvalPassRate         *float64 `yaml:"min_eval_pass_rate" json:"minEvalPassRate,omitempty"`
	MaxEvalAgeDays          int      `yaml:"max_eval_age_days" json:"maxEvalAgeDays,omitempty"`
	AllowedValidationStatus []string `yaml:"allowed_validation_status" json:"allowedValidationStatus,omitempty"`
}

type ContractOperationalTargets struct {
	MaxP95LatencyMS          *float64 `yaml:"max_p95_latency_ms" json:"maxP95LatencyMs,omitempty"`
	MaxErrorRate             *float64 `yaml:"max_error_rate" json:"maxErrorRate,omitempty"`
	MaxTimeoutRate           *float64 `yaml:"max_timeout_rate" json:"maxTimeoutRate,omitempty"`
	MinOutputTokensPerSecond *float64 `yaml:"min_output_tokens_per_second" json:"minOutputTokensPerSecond,omitempty"`
}

type ContractReporting struct {
	ExposeWorkloadLabels     bool `yaml:"expose_workload_labels" json:"exposeWorkloadLabels,omitempty"`
	ExposeQualityFloorBucket bool `yaml:"expose_quality_floor_bucket" json:"exposeQualityFloorBucket,omitempty"`
}

type RoutingPolicyConfig struct {
	DynamicScore DynamicScoreConfig `yaml:"dynamic_score" json:"dynamicScore,omitempty"`
}

type DynamicScoreConfig struct {
	ColdStartPolicy           string                     `yaml:"cold_start_policy" json:"coldStartPolicy,omitempty"`
	MinObservations           int                        `yaml:"min_observations" json:"minObservations,omitempty"`
	ObservationWindowSeconds  int                        `yaml:"observation_window_seconds" json:"observationWindowSeconds,omitempty"`
	MaxScoreAdjustmentPercent float64                    `yaml:"max_score_adjustment_percent" json:"maxScoreAdjustmentPercent,omitempty"`
	LowConfidenceFallback     string                     `yaml:"low_confidence_fallback" json:"lowConfidenceFallback,omitempty"`
	Affinity                  DynamicScoreAffinityConfig `yaml:"affinity" json:"affinity,omitempty"`
	HardFilters               DynamicScoreHardFilters    `yaml:"hard_filters" json:"hardFilters,omitempty"`
	Signals                   DynamicScoreSignals        `yaml:"signals" json:"signals,omitempty"`
	ScoreTerms                []DynamicScoreTerm         `yaml:"score_terms" json:"scoreTerms,omitempty"`
	Thresholds                DynamicScoreThresholds     `yaml:"thresholds" json:"thresholds,omitempty"`
	EvaluationMetadata        []DynamicEvaluationTarget  `yaml:"evaluation_metadata" json:"evaluationMetadata,omitempty"`
}

type DynamicScoreAffinityConfig struct {
	Enabled    *bool `yaml:"enabled" json:"enabled,omitempty"`
	TTLSeconds int   `yaml:"ttl_seconds" json:"ttlSeconds,omitempty"`
	MaxEntries int   `yaml:"max_entries" json:"maxEntries,omitempty"`
}

type DynamicScoreHardFilters struct {
	RequireRequestedAPISkin                bool `yaml:"require_requested_api_skin" json:"requireRequestedApiSkin,omitempty"`
	RequireInputModalities                 bool `yaml:"require_input_modalities" json:"requireInputModalities,omitempty"`
	RequireToolSupportWhenToolsPresent     bool `yaml:"require_tool_support_when_tools_present" json:"requireToolSupportWhenToolsPresent,omitempty"`
	RequireForcedToolChoiceSupport         bool `yaml:"require_forced_tool_choice_support" json:"requireForcedToolChoiceSupport,omitempty"`
	RequireStructuredOutputSupport         bool `yaml:"require_structured_output_support" json:"requireStructuredOutputSupport,omitempty"`
	RequireReasoningSupportWhenRequested   bool `yaml:"require_reasoning_support_when_requested" json:"requireReasoningSupportWhenRequested,omitempty"`
	RequireHonorsMaxTokensWhenCallerCapped bool `yaml:"require_honors_max_tokens_when_caller_capped" json:"requireHonorsMaxTokensWhenCallerCapped,omitempty"`
}

type DynamicScoreSignals struct {
	RequestShape        DynamicSignalRequestShape        `yaml:"request_shape" json:"requestShape,omitempty"`
	PromptFeatures      DynamicSignalPromptFeatures      `yaml:"prompt_features" json:"promptFeatures,omitempty"`
	Complexity          DynamicSignalComplexity          `yaml:"complexity" json:"complexity,omitempty"`
	ObservedPerformance DynamicSignalObservedPerformance `yaml:"observed_performance" json:"observedPerformance,omitempty"`
	Cost                DynamicSignalNamedFields         `yaml:"cost" json:"cost,omitempty"`
	BudgetPressure      DynamicSignalBudgetPressure      `yaml:"budget_pressure" json:"budgetPressure,omitempty"`
	EvaluationMetadata  DynamicSignalEvaluationMetadata  `yaml:"evaluation_metadata" json:"evaluationMetadata,omitempty"`
	RecentPenalties     DynamicSignalRecentPenalties     `yaml:"recent_penalties" json:"recentPenalties,omitempty"`
}

type DynamicSignalRequestShape struct {
	Enabled bool     `yaml:"enabled" json:"enabled,omitempty"`
	Fields  []string `yaml:"fields" json:"fields,omitempty"`
}

type DynamicSignalPromptFeatures struct {
	Enabled      bool     `yaml:"enabled" json:"enabled,omitempty"`
	MaxScanBytes int      `yaml:"max_scan_bytes" json:"maxScanBytes,omitempty"`
	Features     []string `yaml:"features" json:"features,omitempty"`
}

type DynamicSignalComplexity struct {
	Enabled bool               `yaml:"enabled" json:"enabled,omitempty"`
	Weights map[string]float64 `yaml:"weights" json:"weights,omitempty"`
}

type DynamicSignalObservedPerformance struct {
	Enabled bool     `yaml:"enabled" json:"enabled,omitempty"`
	Fields  []string `yaml:"fields" json:"fields,omitempty"`
}

type DynamicSignalNamedFields struct {
	Enabled bool     `yaml:"enabled" json:"enabled,omitempty"`
	Fields  []string `yaml:"fields" json:"fields,omitempty"`
}

type DynamicSignalBudgetPressure struct {
	Enabled bool     `yaml:"enabled" json:"enabled,omitempty"`
	Buckets []string `yaml:"buckets" json:"buckets,omitempty"`
}

type DynamicSignalEvaluationMetadata struct {
	Enabled    bool     `yaml:"enabled" json:"enabled,omitempty"`
	MaxAgeDays int      `yaml:"max_age_days" json:"maxAgeDays,omitempty"`
	Fields     []string `yaml:"fields" json:"fields,omitempty"`
}

type DynamicSignalRecentPenalties struct {
	Enabled    bool     `yaml:"enabled" json:"enabled,omitempty"`
	TTLSeconds int      `yaml:"ttl_seconds" json:"ttlSeconds,omitempty"`
	Reasons    []string `yaml:"reasons" json:"reasons,omitempty"`
}

type DynamicScoreTerm struct {
	Name        string             `yaml:"name" json:"name,omitempty"`
	When        map[string]any     `yaml:"when" json:"when,omitempty"`
	RequireTags []string           `yaml:"require_tags" json:"requireTags,omitempty"`
	PreferTags  []string           `yaml:"prefer_tags" json:"preferTags,omitempty"`
	Expression  string             `yaml:"expression" json:"expression,omitempty"`
	Weights     map[string]float64 `yaml:"weights" json:"weights,omitempty"`
}

type DynamicScoreThresholds struct {
	MaxErrorRate             *float64 `yaml:"max_error_rate" json:"maxErrorRate,omitempty"`
	MaxTimeoutRate           *float64 `yaml:"max_timeout_rate" json:"maxTimeoutRate,omitempty"`
	MaxP95LatencyMS          *float64 `yaml:"max_p95_latency_ms" json:"maxP95LatencyMs,omitempty"`
	MaxTTFBMS                *float64 `yaml:"max_ttfb_ms" json:"maxTtfbMs,omitempty"`
	MinOutputTokensPerSecond *float64 `yaml:"min_output_tokens_per_second" json:"minOutputTokensPerSecond,omitempty"`
}

type DynamicEvaluationTarget struct {
	Provider       string   `yaml:"provider" json:"provider,omitempty"`
	Model          string   `yaml:"model" json:"model,omitempty"`
	QualityScore   float64  `yaml:"quality_score" json:"qualityScore,omitempty"`
	PassRate       float64  `yaml:"pass_rate" json:"passRate,omitempty"`
	Workload       string   `yaml:"workload" json:"workload,omitempty"`
	ValidationDate string   `yaml:"validation_date" json:"validationDate,omitempty"`
	Tags           []string `yaml:"tags" json:"tags,omitempty"`
}

type PIIFilterConfig struct {
	Enabled                   bool             `yaml:"enabled" json:"enabled"`
	SecretsEnabled            bool             `yaml:"secrets_enabled" json:"secretsEnabled"`
	Mode                      string           `yaml:"mode" json:"mode"`
	FailOnMatch               bool             `yaml:"fail_on_match" json:"failOnMatch"`
	ApplyTo                   PIIFilterApplyTo `yaml:"apply_to" json:"applyTo"`
	RestoreResponse           *bool            `yaml:"restore_response" json:"restoreResponse"`
	MaxReplacementsPerRequest int              `yaml:"max_replacements_per_request" json:"maxReplacementsPerRequest"`
	Rules                     []PIIFilterRule  `yaml:"rules" json:"rules"`
}

type PIIFilterApplyTo struct {
	System         *bool `yaml:"system" json:"system"`
	Messages       *bool `yaml:"messages" json:"messages"`
	ResponsesInput *bool `yaml:"responses_input" json:"responsesInput"`
	ToolResults    *bool `yaml:"tool_results" json:"toolResults"`
	ImageURLs      bool  `yaml:"image_urls" json:"imageUrls"`
}

type PIIFilterRule struct {
	Name              string `yaml:"name" json:"name"`
	Expression        string `yaml:"expression" json:"expression"`
	PlaceholderPrefix string `yaml:"placeholder_prefix" json:"placeholderPrefix"`
}

type ExternalPolicyConfig struct {
	URL              string                              `yaml:"url" json:"url"`
	Method           string                              `yaml:"method" json:"method"`
	Mode             string                              `yaml:"mode" json:"mode"`
	AllowHosts       []string                            `yaml:"allow_hosts" json:"allowHosts"`
	AllowHTTP        bool                                `yaml:"allow_http" json:"allowHttp"`
	TimeoutMS        int                                 `yaml:"timeout_ms" json:"timeoutMs"`
	MaxResponseBytes int64                               `yaml:"max_response_bytes" json:"maxResponseBytes"`
	Headers          map[string]string                   `yaml:"headers" json:"headers"`
	OnError          string                              `yaml:"on_error" json:"onError"`
	IncludeRequest   bool                                `yaml:"include_request" json:"includeRequest"`
	ConversationKey  ExternalPolicyConversationKeyConfig `yaml:"conversation_key" json:"conversationKey"`
	Feedback         ExternalPolicyFeedbackConfig        `yaml:"feedback" json:"feedback"`
	VerifierHints    ExternalPolicyVerifierHintsConfig   `yaml:"verifier_hints" json:"verifierHints"`
}

// ExternalPolicyConversationKeyConfig controls pseudonymous conversationKey derivation.
// Keys are always emitted on external-policy requests; salt is optional.
type ExternalPolicyConversationKeyConfig struct {
	Salt string `yaml:"salt" json:"salt"`
}

// ExternalPolicyFeedbackConfig enables an authenticated post-completion callback.
// Disabled by default. Payloads contain only safe scalars (request ID, target,
// status, usage/cost/latency) and never prompts, tools, credentials, or config.
type ExternalPolicyFeedbackConfig struct {
	Enabled           bool              `yaml:"enabled" json:"enabled"`
	URL               string            `yaml:"url" json:"url"`
	AllowHosts        []string          `yaml:"allow_hosts" json:"allowHosts"`
	AllowHTTP         bool              `yaml:"allow_http" json:"allowHttp"`
	TimeoutMS         int               `yaml:"timeout_ms" json:"timeoutMs"`
	MaxRetries        int               `yaml:"max_retries" json:"maxRetries"`
	RetryBackoffMS    int               `yaml:"retry_backoff_ms" json:"retryBackoffMs"`
	MaxRequestBytes   int64             `yaml:"max_request_bytes" json:"maxRequestBytes"`
	Headers           map[string]string `yaml:"headers" json:"headers"`
	OnDeliveryFailure string            `yaml:"on_delivery_failure" json:"onDeliveryFailure"`
}

// ExternalPolicyVerifierHintsConfig authorizes bounded caller verifier metadata.
// Hints are never treated as executable commands; pytest/shell kinds are rejected.
type ExternalPolicyVerifierHintsConfig struct {
	Enabled       bool     `yaml:"enabled" json:"enabled"`
	AllowedKinds  []string `yaml:"allowed_kinds" json:"allowedKinds"`
	MaxSpecBytes  int      `yaml:"max_spec_bytes" json:"maxSpecBytes"`
	MaxVersionLen int      `yaml:"max_version_len" json:"maxVersionLen"`
}

// IntelligentRoutingConfig is intentionally limited to the configuration
// contract for the built-in selector. Runtime decision-model invocation and
// decision-overhead persistence are added in later increments. Keeping this
// shape explicit prevents an intelligent group from borrowing a serving
// target, provider credentials, or an arbitrary policy endpoint.
type IntelligentRoutingConfig struct {
	Mode                string                   `yaml:"mode" json:"mode"`
	DecisionModel       IntelligentDecisionModel `yaml:"decision_model" json:"decisionModel"`
	TimeoutMS           int                      `yaml:"timeout_ms" json:"timeoutMs"`
	MaxOutputTokens     int                      `yaml:"max_output_tokens" json:"maxOutputTokens"`
	MaxRetries          int                      `yaml:"max_retries" json:"maxRetries"`
	MaxConcurrent       int                      `yaml:"max_concurrent" json:"maxConcurrent"`
	MaxDecisionCostUSD  float64                  `yaml:"max_decision_cost_usd" json:"maxDecisionCostUsd"`
	ConfidenceThreshold float64                  `yaml:"confidence_threshold" json:"confidenceThreshold"`
	ContextMode         string                   `yaml:"context_mode" json:"contextMode"`
	OnError             string                   `yaml:"on_error" json:"onError"`
	SchemaVersion       string                   `yaml:"schema_version" json:"schemaVersion"`
}

// IntelligentDecisionModel names a catalogued upstream model. It is not a
// model-group reference, so an intelligent decision cannot recursively route
// through another group.
type IntelligentDecisionModel struct {
	Provider string `yaml:"provider" json:"provider"`
	ModelRef string `yaml:"model_ref" json:"modelRef"`
	Dialect  string `yaml:"dialect" json:"dialect"`
}

// ToolRoutingConfig is the opt-in policy for `strategy: tool_aware`. The zero
// value means "not configured", so no group changes behaviour by default.
//
// This release ships observe mode only: validation results are recorded in the
// request log, and routing order stays the configured weight order. Scoring,
// retries and escalation arrive with their own reviewed change (#436 slice C).
type ToolRoutingConfig struct {
	Mode          string                     `yaml:"mode" json:"mode,omitempty"`
	ColdStart     string                     `yaml:"cold_start" json:"coldStart,omitempty"`
	MinSamples    int                        `yaml:"min_samples" json:"minSamples,omitempty"`
	WindowSeconds int                        `yaml:"window_seconds" json:"windowSeconds,omitempty"`
	Validate      ToolRoutingValidateConfig  `yaml:"validate" json:"validate,omitempty"`
	Recovery      ToolRoutingRecoveryConfig  `yaml:"recovery" json:"recovery,omitempty"`
	Streaming     ToolRoutingStreamingConfig `yaml:"streaming" json:"streaming,omitempty"`
}

// ToolRoutingRecoveryConfig bounds same-target retries and escalation to the
// next eligible target. Both are hard caps, never unbounded retry loops.
type ToolRoutingRecoveryConfig struct {
	MaxRetriesSameTarget int    `yaml:"max_retries_same_target" json:"maxRetriesSameTarget,omitempty"`
	MaxEscalations       int    `yaml:"max_escalations" json:"maxEscalations,omitempty"`
	OnExhausted          string `yaml:"on_exhausted" json:"onExhausted,omitempty"`
}

type ToolRoutingStreamingConfig struct {
	HoldUntilValidated bool `yaml:"hold_until_validated" json:"holdUntilValidated,omitempty"`
	HoldTimeoutMS      int  `yaml:"hold_timeout_ms" json:"holdTimeoutMs,omitempty"`
	HoldMaxBytes       int  `yaml:"hold_max_bytes" json:"holdMaxBytes,omitempty"`
}

// ToolRoutingValidateConfig selects which checks run on a decoded response.
// Pointers keep "unset" distinct from an explicit false so defaults can change
// without silently flipping a deployment.
type ToolRoutingValidateConfig struct {
	ArgumentsJSON     *bool  `yaml:"arguments_json" json:"argumentsJson,omitempty"`
	Schema            string `yaml:"schema" json:"schema,omitempty"`
	NameMustBeOffered *bool  `yaml:"name_must_be_offered" json:"nameMustBeOffered,omitempty"`
}

const (
	toolRoutingModeObserve   = "observe"
	toolRoutingModeEnforce   = "enforce"
	toolRoutingColdStart     = "configured_weight"
	toolRoutingDefaultMinObs = 20
	toolRoutingMaxMinObs     = 1000
	toolRoutingMaxWindowSec  = 86400
)

func toolRoutingEmpty(c ToolRoutingConfig) bool {
	return c.Mode == "" && c.ColdStart == "" && c.MinSamples == 0 && c.WindowSeconds == 0 &&
		c.Validate.ArgumentsJSON == nil && c.Validate.Schema == "" && c.Validate.NameMustBeOffered == nil &&
		c.Recovery.MaxRetriesSameTarget == 0 && c.Recovery.MaxEscalations == 0 &&
		c.Recovery.OnExhausted == "" && !c.Streaming.HoldUntilValidated && c.Streaming.HoldTimeoutMS == 0 && c.Streaming.HoldMaxBytes == 0
}

const (
	toolRoutingOnExhaustedDeliverLast = "deliver_last"
	toolRoutingMaxSameTargetRetries   = 2
)

func (c ToolRoutingConfig) onExhausted() string {
	if c.Recovery.OnExhausted == "" {
		return toolRoutingOnExhaustedDeliverLast
	}
	return strings.ToLower(strings.TrimSpace(c.Recovery.OnExhausted))
}

// configured reports whether a group opted in. Callers use it as the single
// guard on the tool-aware path.
func (c ToolRoutingConfig) configured() bool {
	return !toolRoutingEmpty(c)
}

// mode returns the effective mode: observe unless configured otherwise.
func (c ToolRoutingConfig) mode() string {
	if c.Mode == "" {
		return toolRoutingModeObserve
	}
	return strings.ToLower(strings.TrimSpace(c.Mode))
}

func (c ToolRoutingConfig) minSamples() int {
	if c.MinSamples <= 0 {
		return toolRoutingDefaultMinObs
	}
	return c.MinSamples
}

func (c ToolRoutingConfig) windowSeconds() int {
	if c.WindowSeconds <= 0 {
		return defaultToolRoutingWindowSeconds
	}
	return c.WindowSeconds
}

func (c ToolRoutingConfig) validationOptions() toolValidationOptions {
	options := toolValidationOptions{ArgumentsJSON: true, Schema: toolSchemaModeBasic, NameMustBeOffered: true}
	if c.Validate.ArgumentsJSON != nil {
		options.ArgumentsJSON = *c.Validate.ArgumentsJSON
	}
	if schema := strings.ToLower(strings.TrimSpace(c.Validate.Schema)); schema != "" {
		options.Schema = schema
	}
	if c.Validate.NameMustBeOffered != nil {
		options.NameMustBeOffered = *c.Validate.NameMustBeOffered
	}
	return options
}

func validateToolRouting(name, strategy string, c ToolRoutingConfig, targetCount int) error {
	if !c.configured() {
		if strings.EqualFold(strategy, "tool_aware") {
			return fmt.Errorf("model group %s uses tool_aware strategy but has no tool_routing block", name)
		}
		return nil
	}
	if !strings.EqualFold(strategy, "tool_aware") {
		return fmt.Errorf("model group %s configures tool_routing but does not use tool_aware strategy", name)
	}
	switch c.mode() {
	case toolRoutingModeObserve:
		if c.Recovery.MaxRetriesSameTarget != 0 || c.Recovery.MaxEscalations != 0 {
			return fmt.Errorf("model group %s configures tool_routing.recovery without mode enforce", name)
		}
	case toolRoutingModeEnforce:
		if c.Recovery.MaxRetriesSameTarget == 0 && c.Recovery.MaxEscalations == 0 {
			return fmt.Errorf("model group %s uses tool_routing mode enforce without a recovery budget (set max_retries_same_target or max_escalations)", name)
		}
	default:
		return fmt.Errorf("model group %s tool_routing mode must be observe or enforce", name)
	}
	if c.Recovery.MaxRetriesSameTarget < 0 || c.Recovery.MaxRetriesSameTarget > toolRoutingMaxSameTargetRetries {
		return fmt.Errorf("model group %s tool_routing recovery.max_retries_same_target must be between 0 and %d", name, toolRoutingMaxSameTargetRetries)
	}
	if c.Recovery.MaxEscalations < 0 {
		return fmt.Errorf("model group %s tool_routing recovery.max_escalations must not be negative", name)
	}
	if c.Recovery.MaxEscalations > targetCount-1 {
		return fmt.Errorf("model group %s tool_routing recovery.max_escalations must be at most %d (eligible targets minus one)", name, targetCount-1)
	}
	if c.onExhausted() != toolRoutingOnExhaustedDeliverLast {
		return fmt.Errorf("model group %s tool_routing recovery.on_exhausted must be %s", name, toolRoutingOnExhaustedDeliverLast)
	}
	if c.Streaming.HoldUntilValidated {
		if c.Streaming.HoldTimeoutMS <= 0 || c.Streaming.HoldTimeoutMS > 60000 {
			return fmt.Errorf("model group %s tool_routing streaming.hold_timeout_ms must be between 1 and 60000 when hold_until_validated is enabled", name)
		}
		if c.Streaming.HoldMaxBytes <= 0 || c.Streaming.HoldMaxBytes > 32<<20 {
			return fmt.Errorf("model group %s tool_routing streaming.hold_max_bytes must be between 1 and 33554432 when hold_until_validated is enabled", name)
		}
	} else if c.Streaming.HoldTimeoutMS != 0 || c.Streaming.HoldMaxBytes != 0 {
		return fmt.Errorf("model group %s tool_routing streaming hold limits require hold_until_validated", name)
	}
	switch strings.ToLower(strings.TrimSpace(c.ColdStart)) {
	case "", toolRoutingColdStart:
	default:
		return fmt.Errorf("model group %s tool_routing cold_start must be %s", name, toolRoutingColdStart)
	}
	if c.MinSamples < 0 || c.MinSamples > toolRoutingMaxMinObs {
		return fmt.Errorf("model group %s tool_routing min_samples must be between 0 and %d", name, toolRoutingMaxMinObs)
	}
	if c.WindowSeconds < 0 || c.WindowSeconds > toolRoutingMaxWindowSec {
		return fmt.Errorf("model group %s tool_routing window_seconds must be between 0 and %d", name, toolRoutingMaxWindowSec)
	}
	switch strings.ToLower(strings.TrimSpace(c.Validate.Schema)) {
	case "", toolSchemaModeOff, toolSchemaModeBasic:
	default:
		return fmt.Errorf("model group %s tool_routing validate.schema must be off or basic", name)
	}
	return nil
}

type Target struct {
	TieredKVCache                bool           `yaml:"tiered_kv_cache" json:"tieredKvCache,omitempty"`
	CacheWritePricePerMillionUSD *float64       `yaml:"cache_write_price_per_million_usd" json:"cacheWritePricePerMillionUsd,omitempty"`
	AllowedBetas                 []string       `yaml:"allowed_betas" json:"allowedBetas,omitempty"`
	Modalities                   []string       `yaml:"modalities,omitempty" json:"modalities,omitempty"`
	StructuredOutput             bool           `yaml:"structured_output" json:"structuredOutput,omitempty"`
	Provider                     string         `yaml:"provider" json:"provider"`
	Model                        string         `yaml:"model" json:"model"`
	ModelRef                     string         `yaml:"model_ref" json:"modelRef,omitempty"`
	Dialect                      string         `yaml:"dialect" json:"dialect"`
	Region                       string         `yaml:"region" json:"region,omitempty"`
	DisplayName                  string         `yaml:"display_name" json:"displayName,omitempty"`
	ContextTokens                int            `yaml:"context_tokens" json:"contextTokens,omitempty"`
	ToolOnly                     bool           `yaml:"tool_only" json:"toolOnly,omitempty"`
	TimeoutMS                    int            `yaml:"timeout_ms" json:"timeoutMs,omitempty"`
	DefaultThinking              map[string]any `yaml:"default_thinking" json:"defaultThinking,omitempty"`
	DefaultOpenAIChatThinking    map[string]any `yaml:"default_openai_chat_thinking" json:"defaultOpenaiChatThinking,omitempty"`
	Tags                         []string       `yaml:"tags" json:"tags,omitempty"`
	Weight                       int            `yaml:"weight" json:"weight"`
	RPM                          int            `yaml:"rpm" json:"rpm"`
	Tier                         string         `yaml:"tier" json:"tier"`
	Cost                         int            `yaml:"cost" json:"cost"`
	InputPricePerMillionUSD      float64        `yaml:"input_price_per_million_usd" json:"inputPricePerMillionUsd,omitempty"`
	OutputPricePerMillionUSD     float64        `yaml:"output_price_per_million_usd" json:"outputPricePerMillionUsd,omitempty"`
	// CachedInputPricePerMillionUSD is nil when unknown/inherit; a non-nil zero means known free cache reads.
	CachedInputPricePerMillionUSD      *float64         `yaml:"cached_input_price_per_million_usd" json:"cachedInputPricePerMillionUsd,omitempty"`
	ImageInputPricePerMillionTokensUSD float64          `yaml:"image_input_price_per_million_tokens_usd" json:"imageInputPricePerMillionTokensUsd,omitempty"`
	ImageInputPricePerImageUSD         float64          `yaml:"image_input_price_per_image_usd" json:"imageInputPricePerImageUsd,omitempty"`
	PricingSource                      string           `yaml:"pricing_source" json:"pricingSource,omitempty"`
	PricingUpdatedAt                   string           `yaml:"pricing_updated_at" json:"pricingUpdatedAt,omitempty"`
	PricingNotes                       string           `yaml:"pricing_notes" json:"pricingNotes,omitempty"`
	ToolSupport                        ToolSupport      `yaml:"tool_support" json:"toolSupport,omitempty"`
	Reasoning                          ReasoningSupport `yaml:"reasoning" json:"reasoning,omitempty"`
	InputModalities                    []string         `yaml:"input_modalities" json:"inputModalities,omitempty"`
	OutputModalities                   []string         `yaml:"output_modalities" json:"outputModalities,omitempty"`
	// EmbeddingSpace names the vector space a target produces. Every target in an
	// embeddings model group must declare the same space; the router never mixes
	// spaces or dimensions across routing attempts.
	EmbeddingSpace string `yaml:"embedding_space" json:"embeddingSpace,omitempty"`
	// EmbeddingDimensions lists the output dimensions this target serves. A
	// request for a dimension outside this list is never routed to the target.
	EmbeddingDimensions []int `yaml:"embedding_dimensions" json:"embeddingDimensions,omitempty"`
	// DefaultEmbeddingDimensions applies when a request omits dimensions. Zero
	// means there is no default and such requests fail closed.
	DefaultEmbeddingDimensions int   `yaml:"default_embedding_dimensions" json:"defaultEmbeddingDimensions,omitempty"`
	HonorsMaxTokens            *bool `yaml:"honors_max_tokens" json:"honorsMaxTokens,omitempty"`
	// CountTokens, when explicitly false, declares that the upstream
	// implements no Anthropic count_tokens endpoint (common for gateways that
	// serve Messages only). The router then answers from its local estimate.
	CountTokens         *bool                 `yaml:"count_tokens" json:"countTokens,omitempty"`
	ForceStoreFalse     bool                  `yaml:"force_store_false" json:"forceStoreFalse,omitempty"`
	OutputTokenField    string                `yaml:"output_token_field" json:"outputTokenField,omitempty"`
	ActivationEvidence  ActivationEvidence    `yaml:"activation_evidence" json:"activationEvidence,omitempty"`
	Validation          *TargetValidation     `yaml:"validation" json:"validation,omitempty"`
	TrafficShape        TrafficShapeConfig    `yaml:"traffic_shape" json:"trafficShape,omitempty"`
	RequestShapeSupport RequestShapeSupport   `yaml:"request_shape_support" json:"requestShapeSupport,omitempty"`
	ResponsesToChat     ResponsesToChatBridge `yaml:"responses_to_chat" json:"responsesToChat,omitempty"`
	Bridges             BridgeSupport         `yaml:"bridges" json:"bridges,omitempty"`
}

type ResponsesToChatBridge struct {
	Enabled           bool   `yaml:"enabled" json:"enabled,omitempty"`
	Text              bool   `yaml:"text" json:"text,omitempty"`
	FunctionTools     bool   `yaml:"function_tools" json:"functionTools,omitempty"`
	ToolChoice        bool   `yaml:"tool_choice" json:"toolChoice,omitempty"`
	StructuredOutputs bool   `yaml:"structured_outputs" json:"structuredOutputs,omitempty"`
	Reasoning         bool   `yaml:"reasoning" json:"reasoning,omitempty"`
	Images            bool   `yaml:"images" json:"images,omitempty"`
	Streaming         bool   `yaml:"streaming" json:"streaming,omitempty"`
	ValidationStatus  string `yaml:"validation_status" json:"validationStatus,omitempty"`
	ValidationNotes   string `yaml:"validation_notes" json:"validationNotes,omitempty"`
}

type BridgeSupport struct {
	ChatToResponses DialectBridgeSupport `yaml:"chat_to_responses" json:"chatToResponses,omitempty"`
	ResponsesToChat DialectBridgeSupport `yaml:"responses_to_chat" json:"responsesToChat,omitempty"`
}

type DialectBridgeSupport struct {
	Enabled           bool                         `yaml:"enabled" json:"enabled,omitempty"`
	Text              *bool                        `yaml:"text" json:"text,omitempty"`
	Tools             bool                         `yaml:"tools" json:"tools,omitempty"`
	ToolChoice        bool                         `yaml:"tool_choice" json:"toolChoice,omitempty"`
	ParallelToolCalls bool                         `yaml:"parallel_tool_calls" json:"parallelToolCalls,omitempty"`
	StructuredOutputs bool                         `yaml:"structured_outputs" json:"structuredOutputs,omitempty"`
	Images            bool                         `yaml:"images" json:"images,omitempty"`
	Reasoning         bool                         `yaml:"reasoning" json:"reasoning,omitempty"`
	Streaming         bool                         `yaml:"streaming" json:"streaming,omitempty"`
	StatefulSessions  BridgeStatefulSessionsConfig `yaml:"stateful_sessions" json:"statefulSessions,omitempty"`
}

type BridgeStatefulSessionsConfig struct {
	Enabled       bool                              `yaml:"enabled" json:"enabled,omitempty"`
	Backend       string                            `yaml:"backend" json:"backend,omitempty"`
	SessionHeader string                            `yaml:"session_header" json:"sessionHeader,omitempty"`
	TTLSeconds    int                               `yaml:"ttl_seconds" json:"ttlSeconds,omitempty"`
	MaxEntries    int                               `yaml:"max_entries" json:"maxEntries,omitempty"`
	Redis         BridgeStatefulSessionsRedisConfig `yaml:"redis" json:"redis,omitempty"`
}

type BridgeStatefulSessionsRedisConfig struct {
	Address          string                               `yaml:"address" json:"address,omitempty"`
	Namespace        string                               `yaml:"namespace" json:"namespace,omitempty"`
	DB               int                                  `yaml:"db" json:"db,omitempty"`
	UsernameEnv      string                               `yaml:"username_env" json:"usernameEnv,omitempty"`
	PasswordEnv      string                               `yaml:"password_env" json:"passwordEnv,omitempty"`
	Username         string                               `yaml:"username" json:"-"`
	Password         string                               `yaml:"password" json:"-"`
	TLS              BridgeStatefulSessionsRedisTLSConfig `yaml:"tls" json:"tls,omitempty"`
	ConnectTimeoutMS int                                  `yaml:"connect_timeout_ms" json:"connectTimeoutMs,omitempty"`
	ReadTimeoutMS    int                                  `yaml:"read_timeout_ms" json:"readTimeoutMs,omitempty"`
	WriteTimeoutMS   int                                  `yaml:"write_timeout_ms" json:"writeTimeoutMs,omitempty"`
	PoolSize         int                                  `yaml:"pool_size" json:"poolSize,omitempty"`
}

type BridgeStatefulSessionsRedisTLSConfig struct {
	Enabled            bool   `yaml:"enabled" json:"enabled,omitempty"`
	ServerName         string `yaml:"server_name" json:"serverName,omitempty"`
	InsecureSkipVerify bool   `yaml:"insecure_skip_verify" json:"insecureSkipVerify,omitempty"`
}

type TrafficShapeConfig struct {
	Enabled                       *bool                   `yaml:"enabled" json:"enabled,omitempty"`
	RequestStartPerSec            float64                 `yaml:"request_start_per_sec" json:"requestStartPerSec,omitempty"`
	RequestBurst                  int                     `yaml:"request_burst" json:"requestBurst,omitempty"`
	InputTokensPerSec             float64                 `yaml:"input_tokens_per_sec" json:"inputTokensPerSec,omitempty"`
	InputTokenBurst               int                     `yaml:"input_token_burst" json:"inputTokenBurst,omitempty"`
	OutputReservationTokensPerSec float64                 `yaml:"output_reservation_tokens_per_sec" json:"outputReservationTokensPerSec,omitempty"`
	OutputReservationTokenBurst   int                     `yaml:"output_reservation_token_burst" json:"outputReservationTokenBurst,omitempty"`
	TotalReservedTokensPerSec     float64                 `yaml:"total_reserved_tokens_per_sec" json:"totalReservedTokensPerSec,omitempty"`
	TotalReservedTokenBurst       int                     `yaml:"total_reserved_token_burst" json:"totalReservedTokenBurst,omitempty"`
	Queue                         TrafficShapeQueueConfig `yaml:"queue" json:"queue,omitempty"`
	Upstream429Backoff            TrafficBackoffConfig    `yaml:"upstream_429_backoff" json:"upstream429Backoff,omitempty"`
	UpstreamQuotaBackoff          TrafficBackoffConfig    `yaml:"upstream_quota_backoff" json:"upstreamQuotaBackoff,omitempty"`
}

type TrafficBackoffConfig struct {
	Enabled         *bool   `yaml:"enabled" json:"enabled,omitempty"`
	MinBackoffMS    int     `yaml:"min_backoff_ms" json:"minBackoffMs,omitempty"`
	MaxBackoffMS    int     `yaml:"max_backoff_ms" json:"maxBackoffMs,omitempty"`
	Multiplier      float64 `yaml:"multiplier" json:"multiplier,omitempty"`
	HonorRetryAfter *bool   `yaml:"honor_retry_after" json:"honorRetryAfter,omitempty"`
}

type RequestShapeSupport struct {
	RequiredInputModalities          []string `yaml:"required_input_modalities" json:"requiredInputModalities,omitempty"`
	MaxRequestBytes                  int      `yaml:"max_request_bytes" json:"maxRequestBytes,omitempty"`
	MaxEstimatedInputTokens          int      `yaml:"max_estimated_input_tokens" json:"maxEstimatedInputTokens,omitempty"`
	MinRequestedOutputTokens         int      `yaml:"min_requested_output_tokens" json:"minRequestedOutputTokens,omitempty"`
	MaxRequestedOutputTokens         int      `yaml:"max_requested_output_tokens" json:"maxRequestedOutputTokens,omitempty"`
	MaxToolSchemaBytes               int      `yaml:"max_tool_schema_bytes" json:"maxToolSchemaBytes,omitempty"`
	SupportsLargeCodingAgentPayloads *bool    `yaml:"supports_large_coding_agent_payloads" json:"supportsLargeCodingAgentPayloads,omitempty"`
	SupportedInboundDialects         []string `yaml:"supported_inbound_dialects" json:"supportedInboundDialects,omitempty"`
	UnsupportedRequestFeatures       []string `yaml:"unsupported_request_features" json:"unsupportedRequestFeatures,omitempty"`
	ValidationStatus                 string   `yaml:"validation_status" json:"validationStatus,omitempty"`
	ValidationNotes                  string   `yaml:"validation_notes" json:"validationNotes,omitempty"`
}

type TargetValidation struct {
	Status       string                            `yaml:"status" json:"status,omitempty"`
	Workload     string                            `yaml:"workload" json:"workload,omitempty"`
	ValidatedAt  string                            `yaml:"validated_at" json:"validatedAt,omitempty"`
	QualityScore float64                           `yaml:"quality_score" json:"qualityScore,omitempty"`
	PassRate     float64                           `yaml:"pass_rate" json:"passRate,omitempty"`
	Harness      string                            `yaml:"harness" json:"harness,omitempty"`
	Notes        string                            `yaml:"notes" json:"notes,omitempty"`
	Capabilities map[string]TargetCapabilityVector `yaml:"capabilities,omitempty" json:"capabilities,omitempty"`
}

// TargetCapabilityVector is derived from task-level results in a reproducible eval report.
type TargetCapabilityVector struct {
	QualityScore     float64  `yaml:"quality_score" json:"qualityScore"`
	ToolReliability  *float64 `yaml:"tool_reliability,omitempty" json:"toolReliability,omitempty"`
	ContextTokens    int      `yaml:"context_tokens" json:"contextTokens"`
	P95LatencyMS     float64  `yaml:"p95_latency_ms" json:"p95LatencyMs"`
	MeanCostUSD      float64  `yaml:"mean_cost_usd" json:"meanCostUsd"`
	EvalRunID        string   `yaml:"eval_run_id" json:"evalRunId"`
	EvalReportSHA256 string   `yaml:"eval_report_sha256" json:"evalReportSha256"`
	TaskFamily       string   `yaml:"task_family" json:"taskFamily"`
	MeasuredAt       string   `yaml:"measured_at" json:"measuredAt"`
}

type CallerConfig struct {
	ID                   string `yaml:"id" json:"id"`
	OwnerUser            string `yaml:"owner_user" json:"owner_user"`
	User                 string `yaml:"user" json:"user"`
	Project              string `yaml:"project" json:"project"`
	Environment          string `yaml:"environment" json:"environment"`
	Status               string `yaml:"status" json:"status"`
	ContainmentExpiresAt string `yaml:"containment_expires_at,omitempty" json:"containment_expires_at,omitempty"`
	ContainmentSource    string `yaml:"containment_source,omitempty" json:"containment_source,omitempty"`
	// TokenHash is the caller token verifier,
	// "pbkdf2-sha3-512:i=<iterations>:<salt>:<key>". It requires TokenID.
	TokenHash string `yaml:"token_hash,omitempty" json:"token_hash,omitempty"`
	// TokenSHA256 is decoded only so load can report v4 migration guidance.
	TokenSHA256        string               `yaml:"token_sha256,omitempty" json:"token_sha256,omitempty"`
	TokenID            string               `yaml:"token_id" json:"token_id"`
	TokenFormatVersion int                  `yaml:"token_format_version,omitempty" json:"token_format_version,omitempty"`
	TokenEntropyBits   int                  `yaml:"token_entropy_bits,omitempty" json:"token_entropy_bits,omitempty"`
	RevokedTokenHash   string               `yaml:"revoked_token_hash,omitempty" json:"revoked_token_hash,omitempty"`
	Allow              []string             `yaml:"allow" json:"allow"`
	MetricsAdmin       bool                 `yaml:"metrics_admin" json:"metrics_admin"`
	TrustTraceparent   bool                 `yaml:"trust_traceparent" json:"trust_traceparent,omitempty"`
	ContentAdmin       bool                 `yaml:"content_admin" json:"content_admin"`
	ContentCapture     ContentCaptureConfig `yaml:"content_capture" json:"content_capture"`
	// SpendCeiling is the caller's opt-in entitlement for semantic/dynamic_score escalation.
	SpendCeiling SpendCeilingConfig  `yaml:"spend_ceiling" json:"spend_ceiling"`
	Rate         RateConfig          `yaml:"rate" json:"rate"`
	TrafficShape TrafficShapeConfig  `yaml:"traffic_shape" json:"traffic_shape"`
	Quota        QuotaConfig         `yaml:"quota,omitempty" json:"quota"`
	Key          KeyConfig           `yaml:"key,omitempty" json:"key"`
	Binding      CallerBindingConfig `yaml:"binding,omitempty" json:"binding,omitempty"`
	// TokenIssuedAt is the UTC RFC3339 issuance time used by posture checks.
	TokenIssuedAt string            `yaml:"token_issued_at,omitempty" json:"token_issued_at,omitempty"`
	Honeytoken    *HoneytokenConfig `yaml:"honeytoken,omitempty" json:"honeytoken,omitempty"`

	// Labels are descriptive metadata and do not participate in authorization.
	Labels map[string]string `yaml:"labels,omitempty" json:"labels,omitempty"`
}

// HoneytokenConfig marks a decoy caller key. Label records where operators planted it.
type HoneytokenConfig struct {
	Label     string `yaml:"label" json:"label"`
	PlantedAt string `yaml:"planted_at,omitempty" json:"planted_at,omitempty"`
}

type UserConfig struct {
	ID          string `yaml:"id" json:"id"`
	Name        string `yaml:"name" json:"name"`
	Email       string `yaml:"email" json:"email"`
	Type        string `yaml:"type" json:"type"`
	Status      string `yaml:"status" json:"status"`
	Description string `yaml:"description" json:"description"`
}

type ProjectConfig struct {
	QuotaDefaults           *QuotaConfig               `yaml:"quota_defaults,omitempty" json:"quota_defaults,omitempty"`
	ID                      string                     `yaml:"id" json:"id"`
	Name                    string                     `yaml:"name" json:"name"`
	Status                  string                     `yaml:"status" json:"status"`
	Description             string                     `yaml:"description" json:"description"`
	Environments            []ProjectEnvironmentConfig `yaml:"environments,omitempty" json:"environments,omitempty"`
	Budget                  ProjectBudgetConfig        `yaml:"budget,omitempty" json:"budget,omitempty"`
	ShareCacheWithinProject bool                       `yaml:"share_cache_within_project,omitempty" json:"shareCacheWithinProject,omitempty"`
	ForbidLongLivedKeys     bool                       `yaml:"forbid_long_lived_keys,omitempty" json:"forbidLongLivedKeys,omitempty"`
}

type ProjectBudgetConfig struct {
	DailyUSD        float64 `yaml:"daily_usd,omitempty" json:"daily_usd,omitempty"`
	MonthlyUSD      float64 `yaml:"monthly_usd,omitempty" json:"monthly_usd,omitempty"`
	AlertThresholds []int   `yaml:"alert_thresholds,omitempty" json:"alert_thresholds,omitempty"`
}

type ProjectEnvironmentConfig struct {
	QuotaDefaults *QuotaConfig `yaml:"quota_defaults,omitempty" json:"quota_defaults,omitempty"`
	ID            string       `yaml:"id" json:"id"`
	Name          string       `yaml:"name" json:"name"`
	Status        string       `yaml:"status" json:"status"`
	Description   string       `yaml:"description" json:"description"`
}

type ProjectMembershipConfig struct {
	UserID      string `yaml:"user_id" json:"user_id"`
	Project     string `yaml:"project" json:"project"`
	Environment string `yaml:"environment,omitempty" json:"environment,omitempty"`
	Role        string `yaml:"role" json:"role"`
	Status      string `yaml:"status" json:"status"`
	Source      string `yaml:"source" json:"source"`
	JoinedAt    string `yaml:"joined_at" json:"joined_at"`
}

type RateConfig struct {
	RPM        int `yaml:"rpm" json:"rpm"`
	TPM        int `yaml:"tpm" json:"tpm"`
	Concurrent int `yaml:"concurrent" json:"concurrent"`
}

type ServerTrafficShapeConfig struct {
	Enabled       bool               `yaml:"enabled" json:"enabled"`
	DefaultCaller TrafficShapeConfig `yaml:"default_caller" json:"default_caller"`
}

type TrafficShapeQueueConfig struct {
	Enabled   bool `yaml:"enabled" json:"enabled"`
	MaxWaitMS int  `yaml:"max_wait_ms" json:"max_wait_ms"`
	MaxDepth  int  `yaml:"max_depth" json:"max_depth"`
}

type QuotaConfig struct {
	Unlimited      bool         `yaml:"unlimited,omitempty" json:"unlimited,omitempty"`
	LifetimeTokens int64        `yaml:"lifetime_tokens,omitempty" json:"lifetime_tokens,omitempty"`
	KeySoftPct     int          `yaml:"key_soft_pct,omitempty" json:"key_soft_pct,omitempty"`
	Day            BudgetConfig `yaml:"day" json:"day"`
	Month          BudgetConfig `yaml:"month" json:"month"`
	SoftPct        int          `yaml:"soft_pct" json:"soft_pct"`
}

type BudgetConfig struct {
	Requests int64 `yaml:"requests" json:"requests"`
	Tokens   int64 `yaml:"tokens" json:"tokens"`
}

type KeyConfig struct {
	LifetimeTokens int64  `yaml:"lifetime_tokens" json:"lifetime_tokens"`
	SoftPct        int    `yaml:"soft_pct" json:"soft_pct"`
	OnExhaust      string `yaml:"on_exhaust" json:"on_exhaust"`
}

// LoadConfig reads, expands and validates the YAML config at path. Errors
// never carry the value of an expanded environment variable or a literal
// credential field; those values are replaced with a label naming the
// variable or field.
func LoadConfig(path string) (*Config, error) {
	redactor := newSecretRedactor()
	cfg, err := loadConfigFile(path, redactor)
	if err != nil {
		redactor.addConfig(cfg)
		return cfg, redactConfigError(err, redactor)
	}
	warnDetectorSegmentOptIn(cfg.Server.Detectors)
	return cfg, nil
}

func warnDetectorSegmentOptIn(configs []DetectorConfig) {
	for _, detector := range configs {
		if len(detector.IncludeSegments) > 0 && detector.Mode != "off" {
			log.Printf("WARNING: detector %s is configured to send only selected tool_result/document text to its allowlisted endpoint; prompts and user messages are never sent", detector.ID)
		}
	}
}

func loadConfigFile(path string, redactor *secretRedactor) (*Config, error) {
	var envRefs []string
	envJSONKeys, err := loadEnvJSONKeys(filepath.Join(filepath.Dir(path), "env.json"))
	envRefs = append(envRefs, envJSONKeys...)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- The loader reads the operator-selected configuration or environment mapping file.
	if err != nil {
		return nil, err
	}
	envRefs = append(envRefs, envReferenceNames(raw)...)
	for _, name := range envRefs {
		redactor.addEnv(name)
	}
	expanded := os.ExpandEnv(string(raw))
	cleaned, hadDeprecatedLicense, err := discardDeprecatedServerLicenseYAML([]byte(expanded))
	if err != nil {
		return nil, err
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
		return nil, err
	}
	if err := applyV5AdminConfig(cleaned, &cfg); err != nil {
		return nil, err
	}
	cfg.setDefaults()
	cfg.baseDir, err = filepath.Abs(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("resolve config directory: %w", err)
	}
	cfg.setTLSInstanceBase(cfg.InstanceBaseDir())
	cfg.secretEnvRefs = envRefs
	return &cfg, cfg.Validate()
}

func applyV5AdminConfig(raw []byte, cfg *Config) error {
	adminEnabledSet, err := validateV5AdminConfig(raw)
	if err != nil {
		return err
	}
	if cfg != nil {
		cfg.Admin.enabledSet = adminEnabledSet
	}
	return nil
}

// validateV5AdminConfig rejects removed v4.8 admin settings and reports
// whether admin.enabled was explicitly set. Omission enables the listener.
func validateV5AdminConfig(raw []byte) (bool, error) {
	var root map[string]any
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return false, err
	}
	if err := validatePostQuantumKeys(root); err != nil {
		return false, err
	}
	admin, ok := root["admin"].(map[string]any)
	if !ok {
		return false, nil
	}
	for _, key := range []string{"legacy_routes_on_serving_port", "legacy_sunset"} {
		if _, exists := admin[key]; exists {
			return false, fmt.Errorf("config key admin.%s was removed in v5.0.0; remove it from file configuration, or run `metrum-ai-router-migrate --scope router-config --action apply` followed by `metrum-ai-router-migrate --scope router-config --action maintenance --backup-evidence-ref <backup-reference>` for stored configurations; use /admin/v1 on the admin listener", key)
		}
	}
	_, enabledSet := admin["enabled"]
	return enabledSet, nil
}

func validateRemovedScriptConfig(raw []byte) error {
	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return err
	}
	if root.Kind != yaml.DocumentNode || len(root.Content) == 0 || root.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(root.Content[0].Content); i += 2 {
		if root.Content[0].Content[i].Value != "models" || root.Content[0].Content[i+1].Kind != yaml.MappingNode {
			continue
		}
		for j := 0; j+1 < len(root.Content[0].Content[i+1].Content); j += 2 {
			group := root.Content[0].Content[i+1].Content[j+1]
			if group.Kind != yaml.MappingNode {
				continue
			}
			for k := 0; k+1 < len(group.Content); k += 2 {
				key, value := group.Content[k].Value, group.Content[k+1]
				if key == "strategy" && strings.EqualFold(strings.TrimSpace(value.Value), "script") {
					return fmt.Errorf("strategy: script was removed in v5.0.0; migrate to strategy: external and configure external_policy")
				}
				switch key {
				case "script", "script_max_concurrent", "script_http":
					if yamlNodeHasNonZeroValue(value) {
						return fmt.Errorf("config key models.<group>.%s was removed in v5.0.0; migrate to strategy: external and external_policy", key)
					}
				}
			}
		}
	}
	return nil
}

// ValidateCallerTokenConfigCompatibility rejects removed caller-token fields
// before local tooling decodes a configuration that the router cannot load.
func ValidateCallerTokenConfigCompatibility(raw []byte) error {
	return validateRemovedCallerTokenSHA256(raw)
}

func validateRemovedCallerTokenSHA256(raw []byte) error {
	// Decode into typed values so YAML aliases and merge keys are included.
	var decoded struct {
		Callers []struct {
			ID          string `yaml:"id"`
			TokenSHA256 string `yaml:"token_sha256"`
		} `yaml:"callers"`
	}
	if err := yaml.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	for _, caller := range decoded.Callers {
		if strings.TrimSpace(caller.TokenSHA256) != "" {
			return removedCallerTokenSHA256Error(caller.ID)
		}
	}
	return nil
}

func removedCallerTokenSHA256Error(callerID string) error {
	if strings.TrimSpace(callerID) == "" {
		callerID = "<unknown>"
	}
	return fmt.Errorf("caller %s uses removed callers[].token_sha256; with the v5 routerctl migrate an active caller using `callers migrate-legacy --config <config.yaml> --id <caller-id> --token-file <private-file>|-` or rotate it using `callers rotate --config <config.yaml> --id <caller-id> --token-out <private-file>`; remove a disabled or revoked caller using `callers migrate-legacy --config <config.yaml> --id <caller-id> --remove-disabled`; add `--reactivate` only to explicitly restore access", callerID)
}

func validSHA256Hex(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == 32
}

func yamlNodeHasNonZeroValue(node *yaml.Node) bool {
	if node == nil {
		return false
	}
	switch node.Kind {
	case yaml.MappingNode:
		for i := 1; i < len(node.Content); i += 2 {
			if yamlNodeHasNonZeroValue(node.Content[i]) {
				return true
			}
		}
		return false
	case yaml.SequenceNode:
		for _, child := range node.Content {
			if yamlNodeHasNonZeroValue(child) {
				return true
			}
		}
		return false
	case yaml.ScalarNode:
		value := strings.ToLower(strings.TrimSpace(node.Value))
		return value != "" && value != "null" && value != "~" && value != "false" && value != "0" && value != "0.0"
	default:
		return false
	}
}

func stripEmptyRemovedScriptFields(raw []byte) ([]byte, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	if root.Kind != yaml.DocumentNode || len(root.Content) == 0 || root.Content[0].Kind != yaml.MappingNode {
		return raw, nil
	}
	changed := false
	for i := 0; i+1 < len(root.Content[0].Content); i += 2 {
		if root.Content[0].Content[i].Value != "models" || root.Content[0].Content[i+1].Kind != yaml.MappingNode {
			continue
		}
		for _, group := range root.Content[0].Content[i+1].Content {
			if group.Kind != yaml.MappingNode {
				continue
			}
			filtered := make([]*yaml.Node, 0, len(group.Content))
			for j := 0; j+1 < len(group.Content); j += 2 {
				key, value := group.Content[j], group.Content[j+1]
				if (key.Value == "script" || key.Value == "script_max_concurrent" || key.Value == "script_http") && !yamlNodeHasNonZeroValue(value) {
					changed = true
					continue
				}
				filtered = append(filtered, key, value)
			}
			group.Content = filtered
		}
	}
	if !changed {
		return raw, nil
	}
	cleaned, err := yaml.Marshal(&root)
	if err != nil {
		return nil, err
	}
	return cleaned, nil
}

// discardDeprecatedServerLicenseYAML reports a legacy server.license mapping.
// LoadConfig rejects that key in 4.0.0. Detection never opens paths named
// inside the block.
func discardDeprecatedServerLicenseYAML(raw []byte) ([]byte, bool, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return nil, false, err
	}
	doc := &root
	if root.Kind == yaml.DocumentNode {
		if len(root.Content) == 0 {
			return raw, false, nil
		}
		doc = root.Content[0]
	}
	if doc.Kind != yaml.MappingNode {
		return raw, false, nil
	}
	had := false
	for i := 0; i+1 < len(doc.Content); i += 2 {
		if doc.Content[i].Value != "server" || doc.Content[i+1].Kind != yaml.MappingNode {
			continue
		}
		server := doc.Content[i+1]
		kept := make([]*yaml.Node, 0, len(server.Content))
		for j := 0; j+1 < len(server.Content); j += 2 {
			if server.Content[j].Value == "license" {
				had = true
				continue
			}
			kept = append(kept, server.Content[j], server.Content[j+1])
		}
		server.Content = kept
	}
	if !had {
		return raw, false, nil
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		return nil, true, err
	}
	return out, true, nil
}

func loadEnvJSON(path string) error {
	_, err := loadEnvJSONKeys(path)
	return err
}

// loadEnvJSONKeys applies env.json and returns its valid keys, which are
// treated as secret references for error redaction.
func loadEnvJSONKeys(path string) ([]string, error) {
	raw, err := os.ReadFile(path) // #nosec G304,G703 -- The loader reads the operator-selected configuration or environment mapping file.
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	env := map[string]string{}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("load %s: %w", path, err)
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		if validEnvName(k) {
			keys = append(keys, k)
		}
	}
	for k, v := range env {
		if !validEnvName(k) {
			return keys, fmt.Errorf("load %s: invalid env key %q", path, k)
		}
		if _, exists := os.LookupEnv(k); !exists {
			os.Setenv(k, v)
		}
	}
	return keys, nil
}

func validEnvName(k string) bool {
	if k == "" {
		return false
	}
	for i, r := range k {
		if r == '_' || ('A' <= r && r <= 'Z') || (i > 0 && '0' <= r && r <= '9') {
			continue
		}
		return false
	}
	return true
}

// attemptChainBudgetMS is the worst-case wall-clock budget of one request's
// attempt chain: for each model group, the largest attempt budget (per-target
// timeout_ms, group attempt_timeout_ms, or default_attempt_timeout_ms, at least
// the upstream timeout) times the number of targets that can be tried, with the
// upstream timeout as the floor. The server write deadline defaults above it so
// attempts, not the HTTP server, decide when a slow generation is given up.
func (c *Config) attemptChainBudgetMS() int {
	upstream := c.Server.Upstream.TimeoutMS
	if upstream <= 0 {
		upstream = int((10 * time.Minute).Milliseconds())
	}
	budget := upstream
	for _, group := range c.Models {
		perAttempt := group.AttemptTimeoutMS
		if perAttempt <= 0 {
			perAttempt = c.Server.Upstream.DefaultAttemptTimeoutMS
		}
		if perAttempt <= 0 {
			perAttempt = upstream
		}
		for _, target := range group.Targets {
			if target.TimeoutMS > perAttempt {
				perAttempt = target.TimeoutMS
			}
		}
		attempts := len(group.Targets)
		if attempts < 1 {
			attempts = 1
		}
		if chain := perAttempt * attempts; chain > budget {
			budget = chain
		}
	}
	// Stay inside the same 24-hour ceiling the explicit values use, so a group
	// with a very large target count cannot derive a default that validation
	// would then reject.
	const maxServerTimeoutMS = 24 * 60 * 60 * 1000
	margin := int((60 * time.Second).Milliseconds())
	if budget > maxServerTimeoutMS-2*margin {
		budget = maxServerTimeoutMS - 2*margin
	}
	return budget
}

func (c *Config) setDefaults() {
	if !c.Admin.enabledSet {
		c.Admin.Enabled = true
	}
	defaultAdminPlaneConfig(&c.Admin)
	for i := range c.Server.Detectors {
		detector := &c.Server.Detectors[i]
		if detector.Mode == "" {
			detector.Mode = "report"
		}
		if detector.TimeoutMS == 0 {
			detector.TimeoutMS = 500
		}
		if detector.OnError == "" {
			detector.OnError = "fallback"
		}
		if detector.SampleRate == 0 {
			detector.SampleRate = 1
		}
	}
	if c.Server.Streaming.MaxSSELineBytes == 0 {
		c.Server.Streaming.MaxSSELineBytes = defaultMaxSSELineBytes
	}
	if c.Server.Streaming.MaxInflightLineBytes == 0 {
		c.Server.Streaming.MaxInflightLineBytes = defaultMaxInflightSSELineBytes
	}
	if c.Server.Streaming.Translator == "" {
		c.Server.Streaming.Translator = "incremental"
	}
	if c.Security.TokenExchange.DefaultTTL == "" {
		c.Security.TokenExchange.DefaultTTL = "15m"
	}
	if c.Server.Responses.ModelIdentity == "" {
		c.Server.Responses.ModelIdentity = ModelIdentityUpstream
	}
	if c.Server.Identifiers.Mode == "" {
		c.Server.Identifiers.Mode = "rewrite"
	}
	if c.Server.Listen == "" {
		c.Server.Listen = ":8080"
	}
	if c.Server.AdminAuth.Basic.Realm == "" {
		c.Server.AdminAuth.Basic.Realm = "Metrum AI Router Admin"
	}
	if c.Server.AdminAuth.OIDC.GroupsClaim == "" {
		c.Server.AdminAuth.OIDC.GroupsClaim = "groups"
	}
	if c.Server.AdminAuth.OIDC.EmailClaim == "" {
		c.Server.AdminAuth.OIDC.EmailClaim = "email"
	}
	if c.Server.AdminAuth.OIDC.SubjectClaim == "" {
		c.Server.AdminAuth.OIDC.SubjectClaim = "email"
	}
	if c.Server.AdminAuth.OIDC.Domain == "" {
		c.Server.AdminAuth.OIDC.Domain = "default"
	}
	if c.Server.AdminAuth.Sessions.CookieName == "" {
		c.Server.AdminAuth.Sessions.CookieName = "smart_router_admin_session"
	}
	if c.Server.AdminAuth.Sessions.TTL == 0 {
		c.Server.AdminAuth.Sessions.TTL = 8 * time.Hour
	}
	if c.Server.AdminAuth.Sessions.SameSite == "" {
		c.Server.AdminAuth.Sessions.SameSite = "strict"
	}
	if c.Server.AdminAuth.Sessions.SecureCookies == nil {
		secure := true
		c.Server.AdminAuth.Sessions.SecureCookies = &secure
	}
	if c.Server.AdminReports.PathPrefix == "" {
		c.Server.AdminReports.PathPrefix = "/admin/reports"
	}
	if c.Server.AdminReports.DefaultSince == "" {
		c.Server.AdminReports.DefaultSince = "24h"
	}
	if c.Server.AdminReports.MaxRange == "" {
		c.Server.AdminReports.MaxRange = "31d"
	}
	if c.Server.AdminReports.MaxRows == 0 {
		c.Server.AdminReports.MaxRows = 500
	}
	if c.Server.AdminReports.Security.RetentionDays == 0 {
		c.Server.AdminReports.Security.RetentionDays = 90
	}
	if len(c.Server.AdminReports.Baselines) == 0 {
		c.Server.AdminReports.Baselines = defaultAdminReportBaselines()
	}
	if len(c.Server.ClientIP.HeaderOrder) == 0 {
		c.Server.ClientIP.HeaderOrder = []string{"X-Forwarded-For", "X-Real-IP"}
	}
	if c.Server.ClientIP.StoreIP == nil {
		storeIP := true
		c.Server.ClientIP.StoreIP = &storeIP
	}
	if c.Server.Cache.MaxBytes == 0 {
		c.Server.Cache.MaxBytes = 128 << 20
	}
	if c.Server.Cache.DefaultTTL == 0 {
		c.Server.Cache.DefaultTTL = 15 * time.Minute
	}
	if c.StatePath == "" {
		c.StatePath = "router-state.json"
	}
	if c.Server.Logging.Path == "" {
		c.Server.Logging.Path = "requests.jsonl"
	}
	if c.Server.Logging.RotateMB == 0 {
		c.Server.Logging.RotateMB = 256
	}
	if c.Server.Logging.Keep == 0 {
		c.Server.Logging.Keep = 14
	}
	if c.Server.UsageDB.Driver == "" {
		c.Server.UsageDB.Driver = "sqlite"
	}
	if c.Server.UsageDB.MigrationPolicy == "" {
		// Serving binaries validate only. A non-serving router-migrate deployment
		// job owns fresh-install and upgrade DDL.
		c.Server.UsageDB.MigrationPolicy = usageDBMigrationPolicyDeploymentJob
	}
	if c.Server.UsageDB.Path == "" && c.Server.UsageDB.DSN == "" && strings.EqualFold(c.Server.UsageDB.Driver, "sqlite") {
		dir := filepath.Dir(c.StatePath)
		if dir == "." {
			c.Server.UsageDB.Path = "usage.sqlite"
		} else {
			c.Server.UsageDB.Path = filepath.Join(dir, "usage.sqlite")
		}
	}
	if strings.TrimSpace(c.Server.ConfigSource.Mode) == "" {
		c.Server.ConfigSource.Mode = "yaml"
	}
	if c.Server.ConfigSource.RefreshIntervalMS == 0 {
		c.Server.ConfigSource.RefreshIntervalMS = 1000
	}
	if strings.TrimSpace(c.Server.ConfigSource.Driver) == "" {
		c.Server.ConfigSource.Driver = c.Server.UsageDB.Driver
	}
	if c.Server.Upstream.MaxRouterHops == 0 {
		c.Server.Upstream.MaxRouterHops = 16
	}
	if c.Server.Upstream.TimeoutMS == 0 {
		c.Server.Upstream.TimeoutMS = int((10 * time.Minute).Milliseconds())
	}
	if c.Server.ReadTimeoutMS == 0 {
		c.Server.ReadTimeoutMS = int((60 * time.Second).Milliseconds())
	}
	if budget := c.attemptChainBudgetMS(); c.Server.WriteTimeoutMS == 0 {
		// The absolute write deadline must not decide when a slow generation is
		// given up on (#759). Default it above the worst-case attempt chain —
		// the largest attempt budget times the most targets a request can try,
		// which covers per-group, per-target and fallback budgets — plus a
		// minute of margin for response writing (#760 review item 2).
		c.Server.WriteTimeoutMS = budget + int((60 * time.Second).Milliseconds())
	} else if c.Server.WriteTimeoutMS < budget {
		log.Printf("WARNING: server.write_timeout_ms=%d is below the configured attempt chain budget %d; a slow attempt or a fallback chain can be cut by the HTTP server (see docs-site/docs/reference/architecture-limitations.md)", c.Server.WriteTimeoutMS, budget)
	}
	if c.Server.IdleTimeoutMS == 0 {
		c.Server.IdleTimeoutMS = int((120 * time.Second).Milliseconds())
	}
	if c.Server.StreamIdleTimeoutMS == 0 {
		// Progress deadline for event streams: a stream that keeps writing is
		// extended on every write, a stalled stream ends after this window.
		c.Server.StreamIdleTimeoutMS = int((120 * time.Second).Milliseconds())
	}
	if c.Server.Upstream.MaxResponseBytes == 0 {
		c.Server.Upstream.MaxResponseBytes = 32 << 20
	}
	if c.Server.Diagnostics.RetentionDays == 0 {
		c.Server.Diagnostics.RetentionDays = 30
	}
	if c.Server.Diagnostics.MaxErrorBytes == 0 {
		c.Server.Diagnostics.MaxErrorBytes = 2048
	}
	if c.Server.Diagnostics.StoreSanitizedUpstreamError == nil {
		store := true
		c.Server.Diagnostics.StoreSanitizedUpstreamError = &store
	}
	if c.Server.DecisionTelemetry.MaxCandidates == 0 {
		c.Server.DecisionTelemetry.MaxCandidates = 64
	}
	if c.Server.DecisionTelemetry.MaxFilterReasons == 0 {
		c.Server.DecisionTelemetry.MaxFilterReasons = 256
	}
	if c.Server.DecisionTelemetry.RecordCandidates == nil {
		record := true
		c.Server.DecisionTelemetry.RecordCandidates = &record
	}
	if c.Server.DecisionTelemetry.RecordCacheReasons == nil {
		record := true
		c.Server.DecisionTelemetry.RecordCacheReasons = &record
	}
	defaultContentCaptureConfig(&c.Server.ContentCapture)
	defaultRetentionConfig(&c.Server.Retention)
	for i := range c.Users {
		c.Users[i].ID = normalizeAccountID(c.Users[i].ID)
		c.Users[i].Status = normalizeStatusDefault(c.Users[i].Status)
		c.Users[i].Type = normalizeUserTypeDefault(c.Users[i].Type)
	}
	for i := range c.Projects {
		c.Projects[i].ID = normalizeAccountID(c.Projects[i].ID)
		c.Projects[i].Status = normalizeStatusDefault(c.Projects[i].Status)
		for j := range c.Projects[i].Environments {
			c.Projects[i].Environments[j].ID = normalizeAccountID(c.Projects[i].Environments[j].ID)
			c.Projects[i].Environments[j].Status = normalizeStatusDefault(c.Projects[i].Environments[j].Status)
		}
	}
	for i := range c.ProjectMemberships {
		c.ProjectMemberships[i].UserID = normalizeAccountID(c.ProjectMemberships[i].UserID)
		c.ProjectMemberships[i].Project = normalizeAccountID(c.ProjectMemberships[i].Project)
		c.ProjectMemberships[i].Environment = normalizeAccountID(c.ProjectMemberships[i].Environment)
		c.ProjectMemberships[i].Status = normalizeStatusDefault(c.ProjectMemberships[i].Status)
		c.ProjectMemberships[i].Role = normalizeRoleDefault(c.ProjectMemberships[i].Role)
	}
	for i := range c.Callers {
		if c.Callers[i].OwnerUser == "" {
			c.Callers[i].OwnerUser = c.Callers[i].User
		}
		c.Callers[i].OwnerUser = normalizeAccountID(c.Callers[i].OwnerUser)
		c.Callers[i].Project = normalizeAccountID(c.Callers[i].Project)
		c.Callers[i].Environment = normalizeAccountID(c.Callers[i].Environment)
		c.Callers[i].Status = normalizeStatusDefault(c.Callers[i].Status)
		defaultContentCaptureConfig(&c.Callers[i].ContentCapture)
	}
	for name, group := range c.Models {
		defaultContentCaptureConfig(&group.ContentCapture)
		c.Models[name] = group
	}
	if c.Server.ResponsesAffinity.enabled() && c.Server.ResponsesAffinity.RetentionDays == 0 {
		c.Server.ResponsesAffinity.RetentionDays = responsesAffinityDefaultRetentionDays
	}
	// Stored-response affinity metadata must follow the operator's retention
	// policy. When the feature is enabled and retention is on, add the class if
	// the operator did not configure it explicitly; an explicit entry wins.
	if c.Server.ResponsesAffinity.enabled() && c.Server.Retention.Enabled {
		seen := false
		for _, class := range c.Server.Retention.Classes {
			if class.DataClass == retentionDataClassResponsesAffinity {
				seen = true
				break
			}
		}
		if !seen {
			c.Server.Retention.Classes = append(c.Server.Retention.Classes, RetentionClassConfig{
				DataClass:     retentionDataClassResponsesAffinity,
				RetentionDays: c.Server.ResponsesAffinity.RetentionDays,
				BatchSize:     c.Server.Retention.DefaultBatchSize,
			})
		}
	}
	if c.MCP.Enabled && c.MCP.RPM == 0 {
		c.MCP.RPM = 60
	}
}

func (c *Config) Validate() error {
	return c.validate(true)
}

// ValidateForImport validates a canonical document that stays unexpanded at
// rest: admin key_hash_env references are checked for shape but not resolved,
// because the importing operator need not hold the deployment's secrets.
// Serving still fails closed: LoadConfig/LoadConfigForServe use Validate, and
// an unresolved verifier never authenticates.
func (c *Config) ValidateForImport() error {
	return c.validate(false)
}

func (c *Config) validate(requireAdminKeyEnv bool) error {
	if err := validatePostQuantum(c.Server.Upstream.TLS.PostQuantum, "server.upstream.tls"); err != nil {
		return err
	}
	if c.Server.Upstream.TLS.PostQuantum == "required" {
		for name, provider := range c.Provider {
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(provider.BaseURL)), "http://") {
				return fmt.Errorf("providers.%s.base_url requires HTTPS with server.upstream.tls.post_quantum required", name)
			}
		}
	}
	if err := validateDetectorConfigs(c.Server.Detectors); err != nil {
		return err
	}
	if err := validateAutoContainment(c.Server.AutoContainment); err != nil {
		return err
	}
	if c.Server.AutoContainment.Mode == "enforce" && c.Server.ConfigSource.Mode != "database" {
		for _, rule := range c.Server.AutoContainment.Rules {
			if rule.Action == "suspend" {
				return errors.New("server.auto_containment suspend rules require server.config_source.mode database so containment can be resumed")
			}
		}
	}
	if c.Security.KeyHygiene.MinEntropyBits < 0 || c.Security.KeyHygiene.MinEntropyBits > 256 {
		return fmt.Errorf("security.key_hygiene.min_entropy_bits must be 0 (default) or between 1 and 256")
	}
	entropyFloor := c.Security.KeyHygiene.MinEntropyBits
	if entropyFloor == 0 {
		entropyFloor = 128
	}

	if n := c.Server.Streaming.MaxSSELineBytes; n != 0 && (n < minMaxSSELineBytes || n > maxMaxSSELineBytes) {
		return fmt.Errorf("server.streaming.max_sse_line_bytes must be between %d and %d (zero selects %d)", minMaxSSELineBytes, maxMaxSSELineBytes, defaultMaxSSELineBytes)
	}
	if n := c.Server.Streaming.MaxInflightLineBytes; n != 0 && (n < minMaxSSELineBytes || n > maxMaxInflightSSELineBytes) {
		return fmt.Errorf("server.streaming.max_inflight_line_bytes must be between %d and %d (zero selects %d)", minMaxSSELineBytes, maxMaxInflightSSELineBytes, defaultMaxInflightSSELineBytes)
	}
	switch c.Server.Streaming.Translator {
	case "", "incremental", "synthesized":
	default:
		return fmt.Errorf("server.streaming.translator must be incremental or synthesized")
	}
	switch c.Server.Responses.ModelIdentity {
	case "", ModelIdentityUpstream, ModelIdentityRequestedGroup:
	default:
		return fmt.Errorf("server.responses.model_identity must be upstream or requested_group")
	}
	if _, err := newIdentifierTransform(c.Server.Identifiers); err != nil {
		return err
	}
	if len(c.Provider) == 0 {
		return fmt.Errorf("at least one provider is required")
	}
	if c.Server.Upstream.MaxRouterHops < 0 || c.Server.Upstream.MaxRouterHops > 128 {
		return fmt.Errorf("server upstream max_router_hops must be between 1 and 128")
	}
	if c.Server.Upstream.TimeoutMS < 0 {
		return fmt.Errorf("server upstream timeout_ms cannot be negative")
	}
	for _, timeout := range []struct {
		name  string
		value int
	}{
		{"read_timeout_ms", c.Server.ReadTimeoutMS},
		{"write_timeout_ms", c.Server.WriteTimeoutMS},
		{"idle_timeout_ms", c.Server.IdleTimeoutMS},
		{"stream_idle_timeout_ms", c.Server.StreamIdleTimeoutMS},
	} {
		if timeout.value < 0 {
			return fmt.Errorf("server %s cannot be negative", timeout.name)
		}
		if timeout.value > 24*60*60*1000 {
			return fmt.Errorf("server %s cannot exceed 24 hours", timeout.name)
		}
	}
	if c.Server.Upstream.DefaultAttemptTimeoutMS < 0 {
		return fmt.Errorf("server upstream default_attempt_timeout_ms cannot be negative")
	}
	if c.Server.Upstream.MaxResponseBytes < 0 {
		return fmt.Errorf("server upstream max_response_bytes cannot be negative")
	}
	if c.Server.Diagnostics.RetentionDays < 0 {
		return fmt.Errorf("server diagnostics retention_days cannot be negative")
	}
	if c.Server.Diagnostics.MaxErrorBytes < 0 {
		return fmt.Errorf("server diagnostics max_error_bytes cannot be negative")
	}
	if c.Server.DecisionTelemetry.MaxCandidates < 0 || c.Server.DecisionTelemetry.MaxCandidates > 1000 {
		return fmt.Errorf("server decision_telemetry max_candidates must be between 1 and 1000 when set")
	}
	if c.Server.DecisionTelemetry.MaxFilterReasons < 0 || c.Server.DecisionTelemetry.MaxFilterReasons > 10000 {
		return fmt.Errorf("server decision_telemetry max_filter_reasons must be between 1 and 10000 when set")
	}
	if c.Server.DecisionTelemetry.Enabled && c.Server.UsageDB.Enable != nil && !*c.Server.UsageDB.Enable {
		return fmt.Errorf("server decision_telemetry requires usage_db enabled")
	}
	if c.Server.UsageDB.MigrationPolicy != "" && !validUsageDBMigrationPolicy(c.Server.UsageDB.MigrationPolicy) {
		return fmt.Errorf("server usage_db migration_policy must be one of %q, %q, or %q", usageDBMigrationPolicyValidate, usageDBMigrationPolicyAutoSafe, usageDBMigrationPolicyDeploymentJob)
	}
	if err := validateConfigSource(c.Server.ConfigSource); err != nil {
		return err
	}
	if err := validateServerTLS(c.Server.TLS); err != nil {
		return err
	}
	if err := validateAdminAuthMode(c.Server.AdminAuth, c.Server.UsageDB, requireAdminKeyEnv); err != nil {
		return err
	}
	if err := validateContainmentWebhook(c.Server.ContainmentWebhook); err != nil {
		return err
	}
	if c.Server.ContainmentWebhook.Enabled && !c.Admin.Enabled {
		return fmt.Errorf("server containment_webhook requires admin.enabled")
	}
	if c.Server.ContainmentWebhook.Enabled && !strings.EqualFold(strings.TrimSpace(c.Server.ConfigSource.Mode), "database") {
		return fmt.Errorf("server containment_webhook requires server.config_source.mode database")
	}
	if err := validateAdminReports(c.Server.AdminReports, c.Server.AdminAuth, c.Server.UsageDB); err != nil {
		return err
	}
	if err := validateProviderUsageReconciliation(c.Server.ProviderUsageReconciliation, c.Provider, c.Server.UsageDB, c.Server.AdminReports.Security.Enabled, requireAdminKeyEnv); err != nil {
		return err
	}
	if err := validateMCPGateway(c.MCP, requireAdminKeyEnv); err != nil {
		return err
	}
	if c.MCP.Enabled && c.Server.UsageDB.Enable != nil && !*c.Server.UsageDB.Enable {
		return fmt.Errorf("mcp.enabled requires usage_db enabled for invocation audit")
	}
	if err := validateSecurityEvents(c.Server.Security.Events); err != nil {
		return err
	}
	if err := validateClientIP(c.Server.ClientIP); err != nil {
		return err
	}
	if err := validateHierarchyConfig(c.Server.Hierarchy); err != nil {
		return err
	}
	if err := validateTraceConfig(c.Server.Trace); err != nil {
		return err
	}
	if err := validateASNPrefixes(c.Server.ClientIP.ASNPrefixes); err != nil {
		return err
	}
	if err := validateContentCapture("server content_capture", c.Server.ContentCapture); err != nil {
		return err
	}
	if c.contentCaptureEnabled() && c.Server.UsageDB.Enable != nil && !*c.Server.UsageDB.Enable {
		return fmt.Errorf("content_capture requires usage_db enabled")
	}
	if err := validateRetentionConfig(c.Server.Retention); err != nil {
		return err
	}
	if c.Server.Retention.Enabled && c.Server.UsageDB.Enable != nil && !*c.Server.UsageDB.Enable {
		return fmt.Errorf("server retention requires usage_db enabled")
	}
	if err := validateServerTrafficShape(c.Server.TrafficShape); err != nil {
		return err
	}
	if err := validateAdminPlanePaths(&c.Admin, true); err != nil {
		return err
	}
	if err := validateExperimentProfiles(c.Server.ExperimentProfiles); err != nil {
		return err
	}
	if err := validateReasoningProvenanceConfig(c.Server.ReasoningProvenance); err != nil {
		return err
	}
	if err := validateResponsesAffinityConfig(c.Server.ResponsesAffinity, c.Models, c.Provider, c.Server.UsageDB); err != nil {
		return err
	}
	if err := validateToolFirewallConfig(c.Server.ToolFirewall, c.Admin.Enabled); err != nil {
		return err
	}
	if c.Server.ResponsesAffinity.enabled() {
		if !c.Server.Retention.Enabled {
			return fmt.Errorf("server responses_affinity requires server retention enabled with a %q class", retentionDataClassResponsesAffinity)
		}
		found := false
		for _, class := range c.Server.Retention.Classes {
			if class.DataClass == retentionDataClassResponsesAffinity {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("server responses_affinity requires a %q retention class", retentionDataClassResponsesAffinity)
		}
	}
	if _, err := c.validateAccounts(); err != nil {
		return err
	}
	if err := validateMCPPolicyReferences(c.MCP, c.Callers, c.Projects, c.Models); err != nil {
		return err
	}
	cacheSaltProviderConfigured := false
	unsupportedCacheSaltProviderConfigured := false
	for name, p := range c.Provider {
		breaker := p.SpendBreaker
		if breaker.HourlyUSD < 0 || breaker.DailyUSD < 0 || math.IsNaN(breaker.HourlyUSD) || math.IsNaN(breaker.DailyUSD) || math.IsInf(breaker.HourlyUSD, 0) || math.IsInf(breaker.DailyUSD, 0) {
			return fmt.Errorf("provider %s spend_breaker ceilings must be finite and non-negative", name)
		}
		if breaker.OnTrip != "" && breaker.OnTrip != "failover" && breaker.OnTrip != "stop" {
			return fmt.Errorf("provider %s spend_breaker on_trip must be failover or stop", name)
		}
		if p.BaseURL == "" {
			return fmt.Errorf("provider %s missing base_url", name)
		}
		if normalizeDialect(p.Dialect) == "" {
			return fmt.Errorf("provider %s has unsupported dialect %q", name, p.Dialect)
		}
		if p.UpstreamKind != "" && p.UpstreamKind != "router" && p.UpstreamKind != "vllm" && p.UpstreamKind != "sglang" {
			return fmt.Errorf("provider %s has unsupported upstream_kind %q", name, p.UpstreamKind)
		}
		if p.UpstreamKind == "vllm" {
			cacheSaltProviderConfigured = true
			dialect := normalizeDialect(p.Dialect)
			if dialect != "openai-chat" && dialect != "openai-responses" {
				return fmt.Errorf("provider %s cache salting requires an OpenAI-compatible dialect", name)
			}
		}
		if p.UpstreamKind == "sglang" {
			unsupportedCacheSaltProviderConfigured = true
		}
		if p.UpstreamKind == "router" && isBedrock(p) {
			return fmt.Errorf("provider %s cannot use upstream_kind router with bedrock", name)
		}
		if isBedrock(p) && normalizeDialect(p.Dialect) != "openai-chat" {
			return fmt.Errorf("provider %s bedrock requires dialect openai-chat for internal bridges", name)
		}
		if p.AuthScheme != "" && normalizeAuthScheme(p.AuthScheme) == "" {
			return fmt.Errorf("provider %s has unsupported auth_scheme %q", name, p.AuthScheme)
		}
		if err := validateTrafficShape("provider "+name+" traffic_shape", p.TrafficShape); err != nil {
			return err
		}
		for ref, model := range p.Models {
			if model.Model == "" {
				return fmt.Errorf("provider %s model %s missing model", name, ref)
			}
			if err := validateTrafficShape("provider "+name+" model "+ref+" traffic_shape", model.TrafficShape); err != nil {
				return err
			}
			if model.Dialect != "" && normalizeDialect(model.Dialect) == "" {
				return fmt.Errorf("provider %s model %s has unsupported dialect %q", name, ref, model.Dialect)
			}
			if model.ContextTokens < 0 {
				return fmt.Errorf("provider %s model %s has negative context_tokens", name, ref)
			}
			if model.InputPricePerMillionUSD < 0 {
				return fmt.Errorf("provider %s model %s has negative input_price_per_million_usd", name, ref)
			}
			if model.OutputPricePerMillionUSD < 0 {
				return fmt.Errorf("provider %s model %s has negative output_price_per_million_usd", name, ref)
			}
			if model.CacheWritePricePerMillionUSD != nil && *model.CacheWritePricePerMillionUSD < 0 {
				return fmt.Errorf("negative cache write price")
			}
			if model.CachedInputPricePerMillionUSD != nil && *model.CachedInputPricePerMillionUSD < 0 {
				return fmt.Errorf("provider %s model %s has negative cached_input_price_per_million_usd", name, ref)
			}
			if model.ImageInputPricePerMillionTokensUSD < 0 {
				return fmt.Errorf("provider %s model %s has negative image_input_price_per_million_tokens_usd", name, ref)
			}
			if model.ImageInputPricePerImageUSD < 0 {
				return fmt.Errorf("provider %s model %s has negative image_input_price_per_image_usd", name, ref)
			}
			if err := validateToolSupport(model.ToolSupport); err != nil {
				return fmt.Errorf("provider %s model %s has invalid tool_support: %w", name, ref, err)
			}
			if err := validateReasoningSupport(model.Reasoning); err != nil {
				return fmt.Errorf("provider %s model %s has invalid reasoning: %w", name, ref, err)
			}
			if err := validateInputModalities(model.InputModalities); err != nil {
				return fmt.Errorf("provider %s model %s has invalid input_modalities: %w", name, ref, err)
			}
			if err := validateModalities(model.OutputModalities); err != nil {
				return fmt.Errorf("provider %s model %s has invalid output_modalities: %w", name, ref, err)
			}
			if err := validateOutputTokenField(model.OutputTokenField); err != nil {
				return fmt.Errorf("provider %s model %s has invalid output_token_field: %w", name, ref, err)
			}
			if err := validateActivationEvidence(fmt.Sprintf("provider %s model %s", name, ref), model.ActivationEvidence, model.Model, model.Dialect, p.Dialect, false); err != nil {
				return err
			}
			if err := validateRequestShapeSupport(fmt.Sprintf("provider %s model %s", name, ref), model.RequestShapeSupport); err != nil {
				return err
			}
			if err := validateBridgeSupport(fmt.Sprintf("provider %s model %s", name, ref), model.Bridges); err != nil {
				return err
			}
			if err := validateResponsesToChatBridge(fmt.Sprintf("provider %s model %s", name, ref), model.ResponsesToChat); err != nil {
				return err
			}
		}
	}
	if unsupportedCacheSaltProviderConfigured && c.Server.Cache.UpstreamSaltKeyEnv != "" {
		return fmt.Errorf("server.cache.upstream_salt_key_env supports vllm only; SGLang prefix-cache isolation is not supported")
	}
	if cacheSaltProviderConfigured && !validEnvName(c.Server.Cache.UpstreamSaltKeyEnv) {
		return fmt.Errorf("server.cache.upstream_salt_key_env is required for vllm providers")
	}
	if !cacheSaltProviderConfigured && c.Server.Cache.UpstreamSaltKeyEnv != "" && !validEnvName(c.Server.Cache.UpstreamSaltKeyEnv) {
		return fmt.Errorf("server.cache.upstream_salt_key_env must name an environment variable")
	}
	if len(c.Models) == 0 {
		return fmt.Errorf("at least one model group is required")
	}
	if c.Server.DefaultModelGroup != "" {
		if _, ok := c.Models[c.Server.DefaultModelGroup]; !ok {
			return fmt.Errorf("server default_model_group references unknown model group %s", c.Server.DefaultModelGroup)
		}
	}
	for name, m := range c.Models {
		if m.Canary != nil && (strings.TrimSpace(m.Strategy) != "static" || len(m.Targets) != 0 || len(m.Canary.Callers) == 0) {
			return fmt.Errorf("model group %s canary must use static strategy, have no targets, and list callers", name)
		}
		if m.Strategy == "" {
			return fmt.Errorf("model group %s missing strategy", name)
		}
		if normalizeModelStrategy(m.Strategy) == "" {
			if strings.EqualFold(strings.TrimSpace(m.Strategy), "script") {
				return fmt.Errorf("strategy: script was removed in v5.0.0; migrate to strategy: external and configure external_policy")
			}
			return fmt.Errorf("model group %s has unsupported strategy %q", name, m.Strategy)
		}
		if strings.EqualFold(m.Strategy, "external") {
			if strings.TrimSpace(m.ExternalPolicy.URL) == "" {
				return fmt.Errorf("model group %s uses external strategy but has no external_policy.url", name)
			}
			if len(m.ExternalPolicy.AllowHosts) == 0 {
				return fmt.Errorf("model group %s uses external strategy but has no external_policy.allow_hosts", name)
			}
			policyURL, err := url.Parse(m.ExternalPolicy.URL)
			if err != nil || policyURL.Hostname() == "" {
				return fmt.Errorf("model group %s external_policy.url is invalid", name)
			}
			if policyURL.Scheme != "http" && policyURL.Scheme != "https" {
				return fmt.Errorf("model group %s external_policy.url scheme must be http or https", name)
			}
			if !externalPolicyHostAllowed(policyURL.Hostname(), m.ExternalPolicy.AllowHosts) {
				return fmt.Errorf("model group %s external_policy.url host %s is not in allow_hosts", name, policyURL.Hostname())
			}
			if policyURL.Scheme == "http" && !m.ExternalPolicy.AllowHTTP && !egressHostIsTrustedLocal(policyURL.Hostname()) {
				return fmt.Errorf("model group %s external_policy.url uses http; set external_policy.allow_http for non-local plaintext policy services", name)
			}
			if m.ExternalPolicy.Method != "" && strings.ToUpper(strings.TrimSpace(m.ExternalPolicy.Method)) != http.MethodGet && strings.ToUpper(strings.TrimSpace(m.ExternalPolicy.Method)) != http.MethodPost {
				return fmt.Errorf("model group %s external_policy method must be GET or POST", name)
			}
			switch strings.ToLower(strings.TrimSpace(m.ExternalPolicy.Mode)) {
			case "", "enforce", "shadow", "baseline":
			default:
				return fmt.Errorf("model group %s external_policy mode must be enforce, shadow, or baseline", name)
			}
			if m.ExternalPolicy.TimeoutMS < 0 {
				return fmt.Errorf("model group %s has negative external_policy timeout_ms", name)
			}
			if m.ExternalPolicy.TimeoutMS > 5000 {
				return fmt.Errorf("model group %s external_policy timeout_ms must be <= 5000", name)
			}
			if m.ExternalPolicy.MaxResponseBytes < 0 {
				return fmt.Errorf("model group %s has negative external_policy max_response_bytes", name)
			}
			switch strings.ToLower(strings.TrimSpace(m.ExternalPolicy.OnError)) {
			case "", "fail_closed", "fallback":
			default:
				return fmt.Errorf("model group %s external_policy on_error must be fail_closed or fallback", name)
			}
			for header := range m.ExternalPolicy.Headers {
				if !externalPolicyConfigHeaderAllowed(header) {
					return fmt.Errorf("model group %s external_policy header %s is not allowed", name, header)
				}
			}
			if err := validateExternalPolicyConversationKey(name, m.ExternalPolicy.ConversationKey); err != nil {
				return err
			}
			if err := validateExternalPolicyFeedback(name, m.ExternalPolicy); err != nil {
				return err
			}
			if err := validateExternalPolicyVerifierHints(name, m.ExternalPolicy.VerifierHints); err != nil {
				return err
			}
		} else if !externalPolicyEmpty(m.ExternalPolicy) {
			return fmt.Errorf("model group %s configures external_policy but does not use external strategy", name)
		}
		if m.AttemptTimeoutMS < 0 {
			return fmt.Errorf("model group %s attempt_timeout_ms cannot be negative", name)
		}
		if strings.EqualFold(m.Strategy, "dynamic_score") {
			if err := validateDynamicScorePolicy(name, m.RoutingPolicy.DynamicScore); err != nil {
				return err
			}
		}
		if err := validateToolRouting(name, m.Strategy, m.ToolRouting, len(m.Targets)); err != nil {
			return err
		}
		if strings.EqualFold(m.Strategy, "intelligent") {
			if err := validateIntelligentRoutingPolicy(name, m.IntelligentRouting, c.Provider); err != nil {
				return err
			}
		} else if !intelligentRoutingEmpty(m.IntelligentRouting) {
			return fmt.Errorf("model group %s configures intelligent_routing but does not use intelligent strategy", name)
		}
		if err := validatePIIFilter(name, m.PIIFilter); err != nil {
			return err
		}
		if err := validateContentCapture("model group "+name+" content_capture", m.ContentCapture); err != nil {
			return err
		}
		if len(m.Targets) == 0 && m.Canary == nil {
			return fmt.Errorf("model group %s has no targets", name)
		}
		for i, t := range m.Targets {
			resolved, err := c.resolveTarget(name, t)
			if err != nil {
				return err
			}
			m.Targets[i] = resolved
			if _, ok := c.Provider[resolved.Provider]; !ok {
				return fmt.Errorf("model group %s references unknown provider %s", name, t.Provider)
			}
			if resolved.InputPricePerMillionUSD < 0 {
				return fmt.Errorf("model group %s target %s has negative input_price_per_million_usd", name, resolved.Model)
			}
			if resolved.OutputPricePerMillionUSD < 0 {
				return fmt.Errorf("model group %s target %s has negative output_price_per_million_usd", name, resolved.Model)
			}
			if resolved.CacheWritePricePerMillionUSD != nil && *resolved.CacheWritePricePerMillionUSD < 0 {
				return fmt.Errorf("negative cache write price")
			}
			if resolved.CachedInputPricePerMillionUSD != nil && *resolved.CachedInputPricePerMillionUSD < 0 {
				return fmt.Errorf("model group %s target %s has negative cached_input_price_per_million_usd", name, resolved.Model)
			}
			if resolved.ImageInputPricePerMillionTokensUSD < 0 {
				return fmt.Errorf("model group %s target %s has negative image_input_price_per_million_tokens_usd", name, resolved.Model)
			}
			if resolved.ImageInputPricePerImageUSD < 0 {
				return fmt.Errorf("model group %s target %s has negative image_input_price_per_image_usd", name, resolved.Model)
			}
			if resolved.TimeoutMS < 0 {
				return fmt.Errorf("model group %s target %s timeout_ms cannot be negative", name, resolved.Model)
			}
			if resolved.ContextTokens < 0 {
				return fmt.Errorf("model group %s target %s context_tokens cannot be negative", name, resolved.Model)
			}
			if err := validateTargetRegion(resolved.Region); err != nil {
				return fmt.Errorf("model group %s target %s has invalid region: %w", name, resolved.Model, err)
			}
			if err := validateToolSupport(resolved.ToolSupport); err != nil {
				return fmt.Errorf("model group %s target %s has invalid tool_support: %w", name, resolved.Model, err)
			}
			if err := validateReasoningSupport(resolved.Reasoning); err != nil {
				return fmt.Errorf("model group %s target %s has invalid reasoning: %w", name, resolved.Model, err)
			}
			for _, modality := range resolved.Modalities {
				if !stringSliceContains([]string{"text", "image", "document", "audio"}, modality) {
					return fmt.Errorf("target modalities contains unsupported modality %q", modality)
				}
			}
			if err := validateInputModalities(resolved.InputModalities); err != nil {
				return fmt.Errorf("model group %s target %s has invalid input_modalities: %w", name, resolved.Model, err)
			}
			if err := validateModalities(resolved.OutputModalities); err != nil {
				return fmt.Errorf("model group %s target %s has invalid output_modalities: %w", name, resolved.Model, err)
			}
			if err := validateOutputTokenField(resolved.OutputTokenField); err != nil {
				return fmt.Errorf("model group %s target %s has invalid output_token_field: %w", name, resolved.Model, err)
			}
			if err := validateActivationEvidence(fmt.Sprintf("model group %s target %s", name, resolved.Model), resolved.ActivationEvidence, resolved.Model, resolved.Dialect, c.Provider[resolved.Provider].Dialect, normalizeDialect(targetDialect(c.Provider[resolved.Provider], resolved)) == "gemini-generate-content"); err != nil {
				return err
			}
			if err := validateRequestShapeSupport(fmt.Sprintf("model group %s target %s", name, resolved.Model), resolved.RequestShapeSupport); err != nil {
				return err
			}
			if err := validateBridgeSupport(fmt.Sprintf("model group %s target %s", name, resolved.Model), resolved.Bridges); err != nil {
				return err
			}
			if err := validateResponsesToChatBridge(fmt.Sprintf("model group %s target %s", name, resolved.Model), resolved.ResponsesToChat); err != nil {
				return err
			}
			resolved.InputModalities = defaultModalities(resolved.InputModalities)
			resolved.OutputModalities = defaultModalities(resolved.OutputModalities)
			if err := validateTargetValidation(name, resolved); err != nil {
				return err
			}
			if err := validateTrafficShape("model group "+name+" target "+resolved.Model+" traffic_shape", resolved.TrafficShape); err != nil {
				return err
			}
			m.Targets[i] = resolved
		}
		if err := validateEmbeddingGroup(name, m); err != nil {
			return err
		}
		if err := c.validateModelGroupContract(name, m); err != nil {
			return err
		}
		if err := validateVirtualModelConfig(name, m); err != nil {
			return err
		}
		c.Models[name] = m
	}
	knownTiers := c.knownSpendCeilingTiers()
	for name, m := range c.Models {
		if err := validateSpendCeiling("model group "+name+" spend_ceiling", m.SpendCeiling, knownTiers); err != nil {
			return err
		}
	}
	callerIDs := map[string]string{}
	callerTokenHashes := map[string]string{}
	hashedCallerTokenIDs := map[string]string{}
	callerTokenIDs := map[string]string{}
	for _, caller := range c.Callers {
		if caller.ID == "" {
			return fmt.Errorf("caller missing id")
		}
		if err := validateCallerBinding(caller.Binding, caller.ID, c.Server.TLS, c.Server.ClientIP); err != nil {
			return err
		}
		ownerUser, err := callerOwnerUser(caller)
		if err != nil {
			return err
		}
		if previousCallerID, ok := callerIDs[caller.ID]; ok {
			return fmt.Errorf("duplicate caller id %q for callers %s and %s", caller.ID, previousCallerID, caller.ID)
		}
		callerIDs[caller.ID] = caller.ID
		status := normalizeStatusDefault(caller.Status)
		entropyBits := caller.TokenEntropyBits
		if caller.TokenFormatVersion != 0 && caller.TokenFormatVersion != 2 {
			return fmt.Errorf("caller %s token_format_version must be 2 when set", caller.ID)
		}
		if entropyBits < 0 || entropyBits > 256 {
			return fmt.Errorf("caller %s token_entropy_bits must be between 1 and 256", caller.ID)
		}
		if caller.TokenFormatVersion == 2 && !strings.HasPrefix(caller.TokenID, tokenPrefixName+"_") {
			return fmt.Errorf("caller %s token_format_version requires a structured token_id", caller.ID)
		}
		if entropyBits > 0 && caller.TokenFormatVersion != 2 {
			return fmt.Errorf("caller %s token_entropy_bits requires token_format_version 2", caller.ID)
		}
		devKey := callerHasDevelopmentToken(caller)
		if entropyBits < entropyFloor && status != "disabled" {
			if c.Security.KeyHygiene.Enforce {
				return fmt.Errorf("caller %s token entropy is below security.key_hygiene.min_entropy_bits", caller.ID)
			}
			log.Printf("WARNING: caller %q token entropy is unknown or below configured floor; rotate to a checksummed v2 token with at least %d bits", caller.ID, entropyFloor)
		}
		if devKey && status != "disabled" {
			if c.Security.KeyHygiene.Enforce {
				return fmt.Errorf("caller %s uses a development environment token", caller.ID)
			}
			log.Printf("WARNING: caller %q uses a development environment token", caller.ID)
		}
		if ownerUser == "" && (caller.Project != "" || caller.User != "" || caller.OwnerUser != "") {
			return fmt.Errorf("caller %s has invalid owner_user", caller.ID)
		}
		if caller.Project != "" && slugify(caller.Project) == "" {
			return fmt.Errorf("caller %s has invalid project", caller.ID)
		}
		if caller.Honeytoken != nil {
			if !safeHoneytokenLabel(caller.Honeytoken.Label) {
				return fmt.Errorf("caller %s has invalid honeytoken label", caller.ID)
			}
			if caller.Honeytoken.PlantedAt != "" {
				if _, err := time.Parse(time.RFC3339, caller.Honeytoken.PlantedAt); err != nil {
					return fmt.Errorf("caller %s has invalid honeytoken planted_at", caller.ID)
				}
			}
			if caller.MetricsAdmin || caller.ContentAdmin {
				return fmt.Errorf("caller %s honeytoken cannot have admin permissions", caller.ID)
			}
			if err := validateHoneytokenAllowedGroups([]CallerConfig{caller}, c.Models); err != nil {
				return err
			}
		}
		if caller.Environment != "" && slugify(caller.Environment) == "" {
			return fmt.Errorf("caller %s has invalid environment", caller.ID)
		}
		if !validCallerKeyStatus(status) {
			return fmt.Errorf("caller %s has invalid status %q", caller.ID, caller.Status)
		}
		if strings.TrimSpace(caller.TokenHash) != "" {
			if strings.TrimSpace(caller.TokenSHA256) != "" {
				return removedCallerTokenSHA256Error(caller.ID)
			}
			if err := ValidateCallerTokenHash(caller.TokenHash); err != nil {
				return fmt.Errorf("caller %s has invalid token_hash: %w", caller.ID, err)
			}
			tokenID := strings.TrimSpace(caller.TokenID)
			if tokenID == "" {
				return fmt.Errorf("caller %s token_hash requires token_id", caller.ID)
			}
			for otherID, otherCallerID := range hashedCallerTokenIDs {
				if callerTokenIDPrefixConflict(tokenID, otherID) {
					return fmt.Errorf("caller token_id values for callers %s and %s overlap; one must not be an underscore-delimited prefix of the other", otherCallerID, caller.ID)
				}
			}
			hashedCallerTokenIDs[tokenID] = caller.ID
			tokenHashKey := strings.TrimSpace(caller.TokenHash)
			if previousCallerID, ok := callerTokenHashes[tokenHashKey]; ok {
				return fmt.Errorf("duplicate caller token_hash for callers %s and %s", previousCallerID, caller.ID)
			}
			callerTokenHashes[tokenHashKey] = caller.ID
		} else {
			if strings.TrimSpace(caller.TokenSHA256) != "" {
				return removedCallerTokenSHA256Error(caller.ID)
			}
			if status != "disabled" {
				return fmt.Errorf("caller %s requires token_hash", caller.ID)
			}
		}
		if caller.RevokedTokenHash != "" && caller.TokenHash != "" && caller.RevokedTokenHash != caller.TokenHash && !strings.EqualFold(caller.RevokedTokenHash, caller.TokenSHA256) && !validSHA256Hex(caller.RevokedTokenHash) {
			return fmt.Errorf("caller %s revoked_token_hash must match its stored token verifier", caller.ID)
		}
		if caller.TokenID != "" {
			if previousCallerID, ok := callerTokenIDs[caller.TokenID]; ok {
				return fmt.Errorf("duplicate caller token_id for callers %s and %s", previousCallerID, caller.ID)
			}
			callerTokenIDs[caller.TokenID] = caller.ID
		}
		for _, group := range caller.Allow {
			if _, ok := c.Models[group]; !ok {
				return fmt.Errorf("caller %s allows unknown model group %s", caller.ID, group)
			}
		}
		if err := validateContentCapture("caller "+caller.ID+" content_capture", caller.ContentCapture); err != nil {
			return err
		}
		if trafficShapeConfigSet(caller.TrafficShape) {
			requireActive := !trafficShapeExplicitlyDisabled(caller.TrafficShape)
			if err := validateTrafficShapeConfig("caller "+caller.ID+" traffic_shape", caller.TrafficShape, requireActive); err != nil {
				return err
			}
		}
		if err := validateSpendCeiling("caller "+caller.ID+" spend_ceiling", caller.SpendCeiling, knownTiers); err != nil {
			return err
		}
	}
	if err := validateTokenExchange(c); err != nil {
		return err
	}
	for name, group := range c.Models {
		if group.Canary == nil {
			continue
		}
		if c.Server.DefaultModelGroup == name {
			return fmt.Errorf("canary model group %s cannot be the default model group", name)
		}
		seen := map[string]bool{}
		for _, callerID := range group.Canary.Callers {
			if seen[callerID] {
				return fmt.Errorf("model group %s canary has duplicate caller %s", name, callerID)
			}
			seen[callerID] = true
			found := false
			for _, caller := range c.Callers {
				if caller.ID == callerID {
					found = true
					if !stringSliceContains(caller.Allow, name) {
						return fmt.Errorf("caller %s must allow canary model group %s", caller.ID, name)
					}
				}
			}
			if !found {
				return fmt.Errorf("model group %s canary references unknown caller %s", name, callerID)
			}
		}
	}
	policies, err := c.resolveCallerQuotas()
	if err != nil {
		return err
	}
	effective := make([]CallerConfig, 0, len(c.Callers))
	for _, caller := range c.Callers {
		effective = append(effective, policies[caller.ID].apply(caller))
	}
	if err := validateHierarchyCallers(c.Server.Hierarchy, effective); err != nil {
		return err
	}
	return nil
}

func validateAutoContainment(cfg AutoContainmentConfig) error {
	if cfg.Mode != "" && cfg.Mode != "off" && cfg.Mode != "shadow" && cfg.Mode != "enforce" {
		return errors.New("server.auto_containment.mode must be off, shadow, or enforce")
	}
	if cfg.MaxActionsPerMinute < 0 || cfg.MaxActionsPerMinute > 60 {
		return errors.New("server.auto_containment.max_actions_per_minute must be between 1 and 60 when set")
	}
	if cfg.Mode != "" && cfg.Mode != "off" && (cfg.MaxActionsPerMinute == 0 || len(cfg.Rules) == 0) {
		return errors.New("server.auto_containment requires max_actions_per_minute and rules when enabled")
	}
	if cfg.UnlimitedThrottleLimit < 0 || cfg.UnlimitedThrottleLimit > 1000000 {
		return errors.New("server.auto_containment.unlimited_throttle_limit must be between 0 and 1000000")
	}
	if len(cfg.Rules) > 64 || len(cfg.ExemptCallers) > 256 {
		return errors.New("server.auto_containment exceeds bounded rule or exemption limits")
	}
	seen := map[string]bool{}
	for i, rule := range cfg.Rules {
		if !safeDetectorID(rule.DetectorID) || (rule.Severity != "low" && rule.Severity != "medium" && rule.Severity != "high" && rule.Severity != "critical") {
			return fmt.Errorf("server.auto_containment.rules[%d] has invalid detector_id or severity", i)
		}
		if rule.Action != "throttle" && rule.Action != "suspend" {
			return fmt.Errorf("server.auto_containment.rules[%d].action must be throttle or suspend", i)
		}
		if rule.TTLMS < 1000 || rule.TTLMS > 24*60*60*1000 {
			return fmt.Errorf("server.auto_containment.rules[%d].ttl_ms must be between 1000 and 86400000", i)
		}
		if rule.Action == "throttle" && (rule.ThrottlePercent < 1 || rule.ThrottlePercent > 100) {
			return fmt.Errorf("server.auto_containment.rules[%d].throttle_percent must be between 1 and 100", i)
		}
		if rule.Action == "throttle" && cfg.UnlimitedThrottleLimit < 1 {
			return errors.New("server.auto_containment.unlimited_throttle_limit is required for throttle rules")
		}
		if rule.Action == "suspend" && rule.ThrottlePercent != 0 {
			return fmt.Errorf("server.auto_containment.rules[%d] suspend cannot set throttle_percent", i)
		}
		key := rule.DetectorID + ":" + rule.Severity
		if seen[key] {
			return fmt.Errorf("server.auto_containment has duplicate rule %s", key)
		}
		seen[key] = true
	}
	for _, caller := range cfg.ExemptCallers {
		if !safeDetectorID(caller) {
			return errors.New("server.auto_containment.exempt_callers contains invalid caller id")
		}
	}
	return nil
}

func validateDetectorConfigs(configs []DetectorConfig) error {
	seen := map[string]bool{}
	for _, config := range configs {
		id := strings.TrimSpace(config.ID)
		if !safeDetectorID(id) || seen[id] {
			return fmt.Errorf("detector id %q is invalid or duplicated", id)
		}
		seen[id] = true
		if config.Mode != "off" && config.Mode != "report" && config.Mode != "enforce" {
			return fmt.Errorf("detector %s mode must be off, report, or enforce", id)
		}
		if config.TimeoutMS < 1 || config.TimeoutMS > 5000 {
			return fmt.Errorf("detector %s timeout_ms must be between 1 and 5000", id)
		}
		if math.IsNaN(config.SampleRate) || math.IsInf(config.SampleRate, 0) || config.SampleRate <= 0 || config.SampleRate > 1 {
			return fmt.Errorf("detector %s sample_rate must be greater than 0 and at most 1", id)
		}
		if config.OnError != "fail_closed" && config.OnError != "fallback" {
			return fmt.Errorf("detector %s on_error must be fail_closed or fallback", id)
		}
		seenSegments := map[string]bool{}
		for _, kind := range config.IncludeSegments {
			if (kind != "tool_result" && kind != "document") || seenSegments[kind] {
				return fmt.Errorf("detector %s include_segments supports unique tool_result and document entries", id)
			}
			seenSegments[kind] = true
		}
		if config.Builtin != "" {
			if config.Builtin != "honeytoken" && config.Builtin != "spend_breaker" {
				return fmt.Errorf("detector %s builtin must be honeytoken or spend_breaker", id)
			}
			if id != config.Builtin {
				return fmt.Errorf("detector %s id must match builtin name %s", id, config.Builtin)
			}
			if config.URL != "" || len(config.AllowHosts) != 0 || config.AllowHTTP || len(config.IncludeSegments) != 0 {
				return fmt.Errorf("detector %s built-in configuration cannot set URL, allow_hosts, allow_http, or include_segments", id)
			}
			continue
		}
		u, err := url.Parse(config.URL)
		if err != nil || u.Path != "/v1/detect" || u.Hostname() == "" || len(config.AllowHosts) == 0 {
			return fmt.Errorf("detector %s requires a URL ending in /v1/detect and allow_hosts", id)
		}
		if err := validateEgressURL(u, config.AllowHosts, config.AllowHTTP, "detector "+id); err != nil {
			return err
		}
	}
	return nil
}

func safeDetectorID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_.:-", r)) {
			return false
		}
	}
	return true
}

func validateHoneytokenAllowedGroups(callers []CallerConfig, models map[string]ModelGroup) error {
	for _, caller := range callers {
		if caller.Honeytoken == nil {
			continue
		}
		for _, groupName := range caller.Allow {
			group, ok := models[groupName]
			if !ok || group.Canary == nil {
				return fmt.Errorf("honeytoken caller %s may only allow canary model groups (got %s)", caller.ID, groupName)
			}
		}
	}
	return nil
}

func safeHoneytokenLabel(label string) bool {
	label = strings.TrimSpace(label)
	if label == "" || len(label) > 128 {
		return false
	}
	for _, r := range label {
		if r < 0x20 || r > 0x7e {
			return false
		}
	}
	return true
}

func (c *Config) knownSpendCeilingTiers() map[string]bool {
	known := map[string]bool{
		"cheap":    true,
		"standard": true,
		"heavy":    true,
	}
	if c == nil {
		return known
	}
	for _, group := range c.Models {
		for _, target := range group.Targets {
			tier := strings.ToLower(strings.TrimSpace(target.Tier))
			if tier != "" {
				known[tier] = true
			}
		}
	}
	return known
}

func validateSpendCeiling(label string, cfg SpendCeilingConfig, knownTiers map[string]bool) error {
	if !cfg.configured() {
		return nil
	}
	if cfg.MaxEstimatedCostUSD != nil && *cfg.MaxEstimatedCostUSD < 0 {
		return fmt.Errorf("%s max_estimated_cost_usd cannot be negative", label)
	}
	if maxTier := strings.ToLower(strings.TrimSpace(cfg.MaxTier)); maxTier != "" {
		if !knownTiers[maxTier] {
			return fmt.Errorf("%s max_tier %q is unknown", label, cfg.MaxTier)
		}
	}
	for _, tier := range cfg.AllowedTiers {
		normalized := strings.ToLower(strings.TrimSpace(tier))
		if normalized == "" {
			return fmt.Errorf("%s allowed_tiers contains an empty value", label)
		}
		if !knownTiers[normalized] {
			return fmt.Errorf("%s allowed_tiers contains unknown tier %q", label, tier)
		}
	}
	for tier, ceiling := range cfg.TierCeilings {
		normalized := strings.ToLower(strings.TrimSpace(tier))
		if normalized == "" {
			return fmt.Errorf("%s tier_ceilings contains an empty tier name", label)
		}
		if !knownTiers[normalized] {
			return fmt.Errorf("%s tier_ceilings contains unknown tier %q", label, tier)
		}
		if ceiling < 0 {
			return fmt.Errorf("%s tier_ceilings[%s] cannot be negative", label, tier)
		}
	}
	return nil
}

func (c SpendCeilingConfig) configured() bool {
	return c.MaxEstimatedCostUSD != nil ||
		strings.TrimSpace(c.MaxTier) != "" ||
		len(c.AllowedTiers) > 0 ||
		len(c.TierCeilings) > 0
}

func validateTrafficShape(label string, cfg TrafficShapeConfig) error {
	if cfg.RequestStartPerSec < 0 {
		return fmt.Errorf("%s request_start_per_sec cannot be negative", label)
	}
	if cfg.RequestBurst < 0 {
		return fmt.Errorf("%s request_burst cannot be negative", label)
	}
	if cfg.InputTokensPerSec < 0 {
		return fmt.Errorf("%s input_tokens_per_sec cannot be negative", label)
	}
	if cfg.InputTokenBurst < 0 {
		return fmt.Errorf("%s input_token_burst cannot be negative", label)
	}
	if cfg.OutputReservationTokensPerSec < 0 {
		return fmt.Errorf("%s output_reservation_tokens_per_sec cannot be negative", label)
	}
	if cfg.OutputReservationTokenBurst < 0 {
		return fmt.Errorf("%s output_reservation_token_burst cannot be negative", label)
	}
	if cfg.TotalReservedTokensPerSec < 0 {
		return fmt.Errorf("%s total_reserved_tokens_per_sec cannot be negative", label)
	}
	if cfg.TotalReservedTokenBurst < 0 {
		return fmt.Errorf("%s total_reserved_token_burst cannot be negative", label)
	}
	if cfg.Queue.MaxWaitMS < 0 {
		return fmt.Errorf("%s queue max_wait_ms cannot be negative", label)
	}
	if cfg.Queue.MaxDepth < 0 {
		return fmt.Errorf("%s queue max_depth cannot be negative", label)
	}
	for name, backoff := range map[string]TrafficBackoffConfig{
		"upstream_429_backoff":   cfg.Upstream429Backoff,
		"upstream_quota_backoff": cfg.UpstreamQuotaBackoff,
	} {
		if backoff.MinBackoffMS < 0 {
			return fmt.Errorf("%s %s min_backoff_ms cannot be negative", label, name)
		}
		if backoff.MaxBackoffMS < 0 {
			return fmt.Errorf("%s %s max_backoff_ms cannot be negative", label, name)
		}
		if backoff.Multiplier < 0 {
			return fmt.Errorf("%s %s multiplier cannot be negative", label, name)
		}
		if backoff.MaxBackoffMS > 0 && backoff.MinBackoffMS > backoff.MaxBackoffMS {
			return fmt.Errorf("%s %s min_backoff_ms cannot exceed max_backoff_ms", label, name)
		}
		if trafficBackoffConfigured(backoff) && !trafficShapeConfigured(cfg) {
			return fmt.Errorf("%s %s requires traffic_shape enabled or at least one traffic limit", label, name)
		}
	}
	if cfg.Enabled != nil && !*cfg.Enabled {
		return nil
	}
	if cfg.RequestStartPerSec > 0 && cfg.RequestBurst == 0 {
		return fmt.Errorf("%s request_burst is required when request_start_per_sec is set", label)
	}
	if cfg.InputTokensPerSec > 0 && cfg.InputTokenBurst == 0 {
		return fmt.Errorf("%s input_token_burst is required when input_tokens_per_sec is set", label)
	}
	if cfg.OutputReservationTokensPerSec > 0 && cfg.OutputReservationTokenBurst == 0 {
		return fmt.Errorf("%s output_reservation_token_burst is required when output_reservation_tokens_per_sec is set", label)
	}
	if cfg.TotalReservedTokensPerSec > 0 && cfg.TotalReservedTokenBurst == 0 {
		return fmt.Errorf("%s total_reserved_token_burst is required when total_reserved_tokens_per_sec is set", label)
	}
	if cfg.Queue.Enabled && (cfg.Queue.MaxWaitMS <= 0 || cfg.Queue.MaxDepth <= 0) {
		return fmt.Errorf("%s queue enabled requires positive max_wait_ms and max_depth", label)
	}
	return nil
}

func trafficShapeConfigured(cfg TrafficShapeConfig) bool {
	return cfg.Enabled != nil ||
		cfg.RequestStartPerSec != 0 ||
		cfg.RequestBurst != 0 ||
		cfg.InputTokensPerSec != 0 ||
		cfg.InputTokenBurst != 0 ||
		cfg.OutputReservationTokensPerSec != 0 ||
		cfg.OutputReservationTokenBurst != 0 ||
		cfg.TotalReservedTokensPerSec != 0 ||
		cfg.TotalReservedTokenBurst != 0 ||
		cfg.Queue.Enabled ||
		cfg.Queue.MaxWaitMS != 0 ||
		cfg.Queue.MaxDepth != 0 ||
		trafficBackoffConfigured(cfg.Upstream429Backoff) ||
		trafficBackoffConfigured(cfg.UpstreamQuotaBackoff)
}

func trafficShapeEnabled(cfg TrafficShapeConfig) bool {
	if cfg.Enabled != nil {
		return *cfg.Enabled
	}
	return trafficShapeConfigured(cfg)
}

func trafficBackoffConfigured(cfg TrafficBackoffConfig) bool {
	return cfg.Enabled != nil || cfg.MinBackoffMS != 0 || cfg.MaxBackoffMS != 0 || cfg.Multiplier != 0 || cfg.HonorRetryAfter != nil
}

func trafficBackoffEnabled(cfg TrafficBackoffConfig) bool {
	if cfg.Enabled != nil {
		return *cfg.Enabled
	}
	return trafficBackoffConfigured(cfg)
}

func validateAdminAuth(cfg AdminAuthConfig, usage UsageDBConfig) error {
	return validateAdminAuthMode(cfg, usage, true)
}

func validateContainmentWebhook(cfg ContainmentWebhookConfig) error {
	if !cfg.Enabled {
		if strings.TrimSpace(cfg.SecretEnv) != "" || strings.TrimSpace(cfg.TimestampWindow) != "" {
			return fmt.Errorf("server containment_webhook settings require enabled")
		}
		return nil
	}
	envName := strings.TrimSpace(cfg.SecretEnv)
	if !validEnvName(envName) {
		return fmt.Errorf("server containment_webhook secret_env is required and must be a valid environment variable name")
	}
	secret, ok := os.LookupEnv(envName)
	if !ok || len(secret) < 32 {
		return fmt.Errorf("server containment_webhook secret_env %s must contain at least 32 bytes", envName)
	}
	if cfg.TimestampWindow != "" {
		window, err := time.ParseDuration(strings.TrimSpace(cfg.TimestampWindow))
		if err != nil || window <= 0 || window > 10*time.Minute {
			return fmt.Errorf("server containment_webhook timestamp_window must be greater than zero and at most 10m")
		}
	}
	return nil
}

func validateAdminAuthMode(cfg AdminAuthConfig, usage UsageDBConfig, requireAdminKeyEnv bool) error {
	if err := validateAdminAuthorization(cfg.Authorization, usage); err != nil {
		return err
	}
	if err := validateAdminBasicAuth(cfg.Basic); err != nil {
		return err
	}
	if err := validateAdminOIDC(cfg.OIDC); err != nil {
		return err
	}
	if err := validateAdminSessions(cfg.Sessions, cfg.OIDC.Enabled); err != nil {
		return err
	}
	if err := validateAdminAPIKeys(cfg.APIKeys, requireAdminKeyEnv); err != nil {
		return err
	}
	return nil
}

// validateAdminAPIKeys fails closed on malformed admin key configuration so a
// typo can never widen or silently drop administrative access. Active keys
// require a resolvable key_hash_env holding a well-formed token_hash
// verifier; the raw key is never present in configuration.
func validateAdminAPIKeys(keys []AdminAPIKeyConfig, requireEnv bool) error {
	keyIDs := map[string]bool{}
	subjects := map[string]bool{}
	for i, key := range keys {
		label := fmt.Sprintf("server admin_auth.api_keys[%d]", i)
		keyID := strings.TrimSpace(key.KeyID)
		if !validAdminKeyID(keyID) {
			return fmt.Errorf("%s key_id %q is invalid: use 1-64 of [a-z0-9-]", label, key.KeyID)
		}
		if keyIDs[keyID] {
			return fmt.Errorf("server admin_auth.api_keys duplicate key_id %q", keyID)
		}
		keyIDs[keyID] = true
		status := strings.ToLower(strings.TrimSpace(key.Status))
		switch status {
		case "", "active", "disabled":
		default:
			return fmt.Errorf("%s status must be active or disabled", label)
		}
		envName := strings.TrimSpace(key.KeyHashEnv)
		if envName == "" {
			return fmt.Errorf("%s requires key_hash_env", label)
		}
		if !validEnvName(envName) {
			return fmt.Errorf("%s key_hash_env is invalid", label)
		}
		subject := strings.TrimSpace(key.Subject)
		if subject == "" {
			subject = "adminkey:" + keyID
		}
		if !strings.HasPrefix(subject, "adminkey:") {
			//lint:ignore ST1005 The trailing colon is part of the required subject prefix.
			return fmt.Errorf("%s subject must start with adminkey:", label)
		}
		if strings.ContainsAny(subject, "\r\n") {
			return fmt.Errorf("%s subject contains unsupported characters", label)
		}
		if subjects[subject] {
			return fmt.Errorf("server admin_auth.api_keys duplicate subject %q", subject)
		}
		subjects[subject] = true
		if strings.TrimSpace(key.Domain) == "" {
			return fmt.Errorf("%s domain is required", label)
		}
		if len(key.Permissions) == 0 {
			return fmt.Errorf("%s requires at least one permission", label)
		}
		for _, permission := range key.Permissions {
			trimmed := strings.TrimSpace(permission)
			if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n") {
				return fmt.Errorf("%s permissions contains an invalid value", label)
			}
			if !knownAdminKeyPermissions[trimmed] {
				return fmt.Errorf("%s permission %q is not a recognized admin permission", label, trimmed)
			}
		}
		if status == "disabled" || !requireEnv {
			continue
		}
		hash, ok := os.LookupEnv(envName)
		hash = strings.TrimSpace(hash)
		if !ok || hash == "" {
			return fmt.Errorf("%s key_hash_env %s is not set", label, envName)
		}
		if err := ValidateCallerTokenHash(hash); err != nil {
			return fmt.Errorf("%s key_hash_env %s must hold a %s verifier: %w", label, envName, CallerTokenHashScheme, err)
		}
	}
	return nil
}

func validateAdminBasicAuth(basic AdminBasicAuthConfig) error {
	if !basic.Enabled {
		if len(basic.Users) > 0 {
			return fmt.Errorf("server admin_auth.basic users configured but basic auth is disabled")
		}
		return nil
	}
	realm := strings.TrimSpace(basic.Realm)
	if realm == "" {
		realm = "Metrum AI Router Admin"
	}
	if strings.ContainsAny(realm, "\"\\\r\n") {
		return fmt.Errorf("server admin_auth.basic realm contains unsupported characters")
	}
	if len(basic.Users) == 0 {
		return fmt.Errorf("server admin_auth.basic requires at least one user when enabled")
	}
	for _, cidr := range basic.TrustedProxyCIDRs {
		trimmed := strings.TrimSpace(cidr)
		if trimmed == "" {
			return fmt.Errorf("server admin_auth.basic trusted_proxy_cidrs contains an empty value")
		}
		if _, _, err := net.ParseCIDR(trimmed); err != nil {
			return fmt.Errorf("server admin_auth.basic trusted_proxy_cidrs contains invalid CIDR %q: %w", trimmed, err)
		}
	}
	usernames := map[string]bool{}
	subjects := map[string]bool{}
	for i, user := range basic.Users {
		label := fmt.Sprintf("server admin_auth.basic users[%d]", i)
		username := strings.TrimSpace(user.Username)
		if username == "" {
			return fmt.Errorf("%s username is required", label)
		}
		if strings.ContainsAny(username, ":\r\n") {
			return fmt.Errorf("%s username contains unsupported characters", label)
		}
		if usernames[username] {
			return fmt.Errorf("server admin_auth.basic duplicate username %q", username)
		}
		usernames[username] = true
		envName := strings.TrimSpace(user.PasswordHashEnv)
		if envName == "" {
			return fmt.Errorf("%s requires password_hash_env", label)
		}
		if !validEnvName(envName) {
			return fmt.Errorf("%s password_hash_env is invalid", label)
		}
		hash, ok := os.LookupEnv(envName)
		hash = strings.TrimSpace(hash)
		if !ok || hash == "" {
			return fmt.Errorf("%s password_hash_env %s is not set", label, envName)
		}
		if _, err := bcrypt.Cost([]byte(hash)); err != nil {
			return fmt.Errorf("%s password hash must be bcrypt: %w", label, err)
		}
		subject := strings.TrimSpace(user.Subject)
		if subject == "" {
			subject = "basic:" + username
		}
		if !strings.HasPrefix(subject, "basic:") {
			//lint:ignore ST1005 The trailing colon is part of the required subject prefix.
			return fmt.Errorf("%s subject must start with basic:", label)
		}
		if strings.ContainsAny(subject, "\r\n") {
			return fmt.Errorf("%s subject contains unsupported characters", label)
		}
		if subjects[subject] {
			return fmt.Errorf("server admin_auth.basic duplicate subject %q", subject)
		}
		subjects[subject] = true
		if strings.TrimSpace(user.Domain) == "" {
			return fmt.Errorf("%s domain is required", label)
		}
		for _, permission := range user.Permissions {
			if strings.TrimSpace(permission) == "" {
				return fmt.Errorf("%s permissions contains an empty value", label)
			}
			if strings.ContainsAny(permission, " \t\r\n") {
				return fmt.Errorf("%s permission %q contains whitespace", label, permission)
			}
		}
	}
	return nil
}

func validateAdminOIDC(oidc AdminOIDCConfig) error {
	if !oidc.Enabled {
		return nil
	}
	if strings.TrimSpace(oidc.GroupsClaim) == "" {
		oidc.GroupsClaim = "groups"
	}
	if strings.TrimSpace(oidc.EmailClaim) == "" {
		oidc.EmailClaim = "email"
	}
	if strings.TrimSpace(oidc.SubjectClaim) == "" {
		oidc.SubjectClaim = "email"
	}
	if strings.TrimSpace(oidc.Domain) == "" {
		oidc.Domain = "default"
	}
	issuer, err := url.Parse(strings.TrimSpace(oidc.IssuerURL))
	if err != nil || issuer.Host == "" || issuer.RawQuery != "" || issuer.Fragment != "" {
		return fmt.Errorf("server admin_auth.oidc issuer_url must be an absolute URL without query or fragment")
	}
	if issuer.Scheme != "https" && !(issuer.Scheme == "http" && isLocalhostHost(issuer.Hostname())) {
		return fmt.Errorf("server admin_auth.oidc issuer_url must use https except for localhost development")
	}
	clientIDEnv := strings.TrimSpace(oidc.ClientIDEnv)
	if clientIDEnv == "" {
		return fmt.Errorf("server admin_auth.oidc requires client_id_env when enabled")
	}
	if !validEnvName(clientIDEnv) {
		return fmt.Errorf("server admin_auth.oidc client_id_env is invalid")
	}
	if strings.TrimSpace(os.Getenv(clientIDEnv)) == "" {
		return fmt.Errorf("server admin_auth.oidc client_id_env %s is not set", clientIDEnv)
	}
	clientSecretEnv := strings.TrimSpace(oidc.ClientSecretEnv)
	if clientSecretEnv == "" {
		return fmt.Errorf("server admin_auth.oidc requires client_secret_env when enabled")
	}
	if !validEnvName(clientSecretEnv) {
		return fmt.Errorf("server admin_auth.oidc client_secret_env is invalid")
	}
	if strings.TrimSpace(os.Getenv(clientSecretEnv)) == "" {
		return fmt.Errorf("server admin_auth.oidc client_secret_env %s is not set", clientSecretEnv)
	}
	redirect, err := url.Parse(strings.TrimSpace(oidc.RedirectURL))
	if err != nil || redirect.Host == "" || redirect.RawQuery != "" || redirect.Fragment != "" {
		return fmt.Errorf("server admin_auth.oidc redirect_url must be an absolute URL without query or fragment")
	}
	if redirect.Scheme != "https" && !(redirect.Scheme == "http" && isLocalhostHost(redirect.Hostname())) {
		return fmt.Errorf("server admin_auth.oidc redirect_url must use https except for localhost development")
	}
	if strings.TrimSpace(oidc.Domain) == "" {
		return fmt.Errorf("server admin_auth.oidc domain is required")
	}
	for _, claim := range []struct {
		name  string
		value string
	}{
		{name: "groups_claim", value: oidc.GroupsClaim},
		{name: "email_claim", value: oidc.EmailClaim},
		{name: "subject_claim", value: oidc.SubjectClaim},
	} {
		if strings.TrimSpace(claim.value) == "" {
			return fmt.Errorf("server admin_auth.oidc %s is required", claim.name)
		}
		if !validOIDCClaimName(claim.value) {
			return fmt.Errorf("server admin_auth.oidc %s contains unsupported characters", claim.name)
		}
	}
	seenDomains := map[string]bool{}
	for _, domain := range oidc.AllowedDomains {
		trimmed := strings.ToLower(strings.TrimSpace(domain))
		if trimmed == "" {
			return fmt.Errorf("server admin_auth.oidc allowed_domains contains an empty value")
		}
		if strings.ContainsAny(trimmed, "@:/\\ \t\r\n") {
			return fmt.Errorf("server admin_auth.oidc allowed domain %q is invalid", domain)
		}
		if seenDomains[trimmed] {
			return fmt.Errorf("server admin_auth.oidc duplicate allowed domain %q", trimmed)
		}
		seenDomains[trimmed] = true
	}
	for _, scope := range oidc.Scopes {
		trimmed := strings.TrimSpace(scope)
		if trimmed == "" {
			return fmt.Errorf("server admin_auth.oidc scopes contains an empty value")
		}
		if strings.ContainsAny(trimmed, "\r\n") {
			return fmt.Errorf("server admin_auth.oidc scope %q contains unsupported characters", scope)
		}
	}
	return nil
}

func validateAdminSessions(cfg AdminSessionConfig, oidcEnabled bool) error {
	configured := strings.TrimSpace(cfg.CookieName) != "" || cfg.TTL != 0 || strings.TrimSpace(cfg.SameSite) != "" || cfg.SecureCookies != nil
	if !oidcEnabled && !configured {
		return nil
	}
	name := strings.TrimSpace(cfg.CookieName)
	if name == "" {
		name = "smart_router_admin_session"
	}
	if !validCookieName(name) {
		return fmt.Errorf("server admin_auth.sessions cookie_name is invalid")
	}
	ttl := cfg.TTL
	if ttl == 0 {
		ttl = 8 * time.Hour
	}
	if ttl < time.Minute || ttl > 24*time.Hour {
		return fmt.Errorf("server admin_auth.sessions ttl must be between 1m and 24h")
	}
	sameSite := strings.ToLower(strings.TrimSpace(cfg.SameSite))
	if sameSite == "" {
		sameSite = "strict"
	}
	switch sameSite {
	case "strict", "lax":
	case "none":
		if cfg.SecureCookies != nil && !*cfg.SecureCookies {
			return fmt.Errorf("server admin_auth.sessions same_site none requires secure_cookies")
		}
	default:
		return fmt.Errorf("server admin_auth.sessions same_site must be strict, lax, or none")
	}
	return nil
}

func isLocalhostHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func validOIDCClaimName(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	for _, r := range name {
		if r == '_' || r == '-' || r == '.' || ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z') || ('0' <= r && r <= '9') {
			continue
		}
		return false
	}
	return true
}

func validCookieName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if r <= 0x20 || r >= 0x7f || strings.ContainsRune("()<>@,;:\\\"/[]?={}", r) {
			return false
		}
	}
	return true
}

func validateAdminAuthorization(cfg AdminAuthorizationConfig, usage UsageDBConfig) error {
	if _, err := adminPolicyMaxStaleness(cfg); err != nil {
		return fmt.Errorf("server admin_auth.authorization max_staleness: %w", err)
	}
	source := strings.ToLower(strings.TrimSpace(cfg.Source))
	if source == "" {
		source = "static"
	}
	switch source {
	case "static", "db":
	default:
		return fmt.Errorf("server admin_auth.authorization source must be static or db")
	}
	if !cfg.Enabled {
		if len(cfg.Policy) > 0 || strings.TrimSpace(cfg.PolicyFile) != "" || source == "db" {
			return fmt.Errorf("server admin_auth.authorization policy configured but authorization is disabled")
		}
		return nil
	}
	if strings.ContainsAny(cfg.PolicyFile, "\r\n") {
		return fmt.Errorf("server admin_auth.authorization policy_file contains unsupported characters")
	}
	if source == "db" {
		if len(cfg.Policy) > 0 || strings.TrimSpace(cfg.PolicyFile) != "" {
			return fmt.Errorf("server admin_auth.authorization source db cannot combine inline policy or policy_file")
		}
		if usage.Enable != nil && !*usage.Enable {
			return fmt.Errorf("server admin_auth.authorization source db requires usage_db enabled")
		}
		return nil
	}
	if len(cfg.Policy) == 0 && strings.TrimSpace(cfg.PolicyFile) == "" {
		return fmt.Errorf("server admin_auth.authorization requires policy or policy_file when enabled")
	}
	for i, line := range cfg.Policy {
		fields, err := parseCasbinPolicyLine(line)
		if err != nil {
			return fmt.Errorf("server admin_auth.authorization policy[%d] is invalid: %w", i, err)
		}
		if err := validateCasbinPolicyFields(fields, fmt.Sprintf("server admin_auth.authorization policy[%d]", i)); err != nil {
			return err
		}
	}
	return nil
}

func validateConfigSource(cfg ConfigSourceConfig) error {
	if err := validateConfigSourceValidationPolicy(cfg.RequireValidationStatus); err != nil {
		return err
	}
	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	if mode == "" {
		mode = "yaml"
	}
	switch mode {
	case "yaml":
		return nil
	case "database":
		if strings.TrimSpace(cfg.RuntimeScope) == "" {
			return fmt.Errorf("server config_source.runtime_scope is required when mode is database")
		}
		driver := strings.ToLower(strings.TrimSpace(cfg.Driver))
		if driver == "" {
			driver = "sqlite"
		}
		switch driver {
		case "sqlite":
			if strings.TrimSpace(cfg.Path) == "" && strings.TrimSpace(cfg.DSNEnv) == "" {
				return fmt.Errorf("server config_source.path or dsn_env is required for sqlite database mode")
			}
		case "postgres":
			if strings.TrimSpace(cfg.DSNEnv) == "" {
				return fmt.Errorf("server config_source.dsn_env is required for postgres database mode")
			}
		default:
			return fmt.Errorf("server config_source.driver must be sqlite or postgres")
		}
		if cfg.RefreshIntervalMS < 0 {
			return fmt.Errorf("server config_source.refresh_interval_ms cannot be negative")
		}
		return nil
	default:
		return fmt.Errorf("server config_source.mode must be yaml or database")
	}
}

func validateConfigSourceValidationPolicy(status string) error {
	status = strings.ToLower(strings.TrimSpace(status))
	switch status {
	case "", "passed":
		return nil
	default:
		return fmt.Errorf("server config_source.require_validation_status must be empty or passed")
	}
}

func validateAdminReports(cfg AdminReportsConfig, auth AdminAuthConfig, usage UsageDBConfig) error {
	if strings.TrimSpace(cfg.PathPrefix) == "" {
		cfg.PathPrefix = "/admin/reports"
	}
	if strings.TrimSpace(cfg.DefaultSince) == "" {
		cfg.DefaultSince = "24h"
	}
	if strings.TrimSpace(cfg.MaxRange) == "" {
		cfg.MaxRange = "31d"
	}
	if cfg.MaxRows == 0 {
		cfg.MaxRows = 500
	}
	if strings.TrimSpace(cfg.PathPrefix) == "" {
		return fmt.Errorf("server admin_reports path_prefix is required")
	}
	prefix := cleanAdminReportsPrefix(cfg.PathPrefix)
	if prefix == "" || (prefix != "/admin/reports" && !strings.HasPrefix(prefix, "/admin/reports/")) {
		return fmt.Errorf("server admin_reports path_prefix must be /admin/reports or a child path")
	}
	defaultSince, err := parseReportDuration(cfg.DefaultSince)
	if err != nil || defaultSince <= 0 {
		return fmt.Errorf("server admin_reports default_since is invalid")
	}
	maxRange, err := parseReportDuration(cfg.MaxRange)
	if err != nil || maxRange <= 0 {
		return fmt.Errorf("server admin_reports max_range is invalid")
	}
	if defaultSince > maxRange {
		return fmt.Errorf("server admin_reports default_since cannot exceed max_range")
	}
	if maxRange > 366*24*time.Hour {
		return fmt.Errorf("server admin_reports max_range must be <= 366d")
	}
	if cfg.MaxRows <= 0 || cfg.MaxRows > 10000 {
		return fmt.Errorf("server admin_reports max_rows must be between 1 and 10000")
	}
	if len(cfg.CFOTeams) > 500 {
		return fmt.Errorf("server admin_reports cfo_teams allows at most 500 projects")
	}
	teams := make(map[string]bool)
	for project, team := range cfg.CFOTeams {
		if project == "" || team == "" || len(project) > 128 || len(team) > 128 || strings.TrimSpace(project) != project || strings.TrimSpace(team) != team || strings.ContainsAny(project+team, "\x00\r\n\t") {
			return fmt.Errorf("server admin_reports cfo_teams requires nonempty, trimmed project and team names of at most 128 bytes")
		}
		if slugify(project) != project {
			return fmt.Errorf("server admin_reports cfo_teams project keys must be canonical caller project IDs")
		}
		teams[team] = true
	}
	if len(teams) > 64 {
		return fmt.Errorf("server admin_reports cfo_teams allows at most 64 teams")
	}
	if cfg.Security.RetentionDays == 0 {
		cfg.Security.RetentionDays = 90
	}
	if cfg.Security.RetentionDays < 1 || cfg.Security.RetentionDays > 3660 {
		return fmt.Errorf("server admin_reports security retention_days must be between 1 and 3660")
	}
	if len(cfg.Baselines) == 0 {
		cfg.Baselines = defaultAdminReportBaselines()
	}
	seenBaselines := map[string]bool{}
	for i, baseline := range cfg.Baselines {
		id := strings.TrimSpace(baseline.ID)
		if id == "" {
			return fmt.Errorf("server admin_reports baselines[%d] id is required", i)
		}
		if seenBaselines[id] {
			return fmt.Errorf("server admin_reports baselines[%d] id %q is duplicated", i, id)
		}
		seenBaselines[id] = true
		if strings.TrimSpace(baseline.Name) == "" {
			return fmt.Errorf("server admin_reports baselines[%d] name is required", i)
		}
		if strings.TrimSpace(baseline.PricingSource) == "" || strings.TrimSpace(baseline.PricingUpdatedAt) == "" {
			return fmt.Errorf("server admin_reports baselines[%d] pricing_source and pricing_updated_at are required", i)
		}
		if baseline.InputPricePerMillionUSD < 0 || baseline.OutputPricePerMillionUSD < 0 {
			return fmt.Errorf("server admin_reports baselines[%d] prices must be nonnegative", i)
		}
		if baseline.InputPricePerMillionUSD > 100000 || baseline.OutputPricePerMillionUSD > 100000 {
			return fmt.Errorf("server admin_reports baselines[%d] prices are unreasonably high", i)
		}
	}
	if !cfg.Enabled {
		return nil
	}
	if usage.Enable != nil && !*usage.Enable {
		return fmt.Errorf("server admin_reports requires usage_db enabled")
	}
	if !auth.Basic.Enabled && !auth.OIDC.Enabled {
		return fmt.Errorf("server admin_reports requires server.admin_auth.basic or server.admin_auth.oidc enabled")
	}
	if !auth.Authorization.Enabled {
		return fmt.Errorf("server admin_reports requires server.admin_auth.authorization enabled")
	}
	return nil
}

func validateClientIP(cfg ClientIPConfig) error {
	for i, cidr := range cfg.TrustedProxyCIDRs {
		if _, _, err := net.ParseCIDR(strings.TrimSpace(cidr)); err != nil {
			return fmt.Errorf("server client_ip trusted_proxy_cidrs[%d] is invalid", i)
		}
	}
	for i, header := range cfg.HeaderOrder {
		switch strings.ToLower(strings.TrimSpace(header)) {
		case "x-forwarded-for", "x-real-ip":
		case "":
			return fmt.Errorf("server client_ip header_order[%d] is empty", i)
		default:
			return fmt.Errorf("server client_ip header_order[%d] must be X-Forwarded-For or X-Real-IP", i)
		}
	}
	return nil
}

func defaultAdminReportBaselines() []AdminReportBaselineConfig {
	return []AdminReportBaselineConfig{
		{
			ID:                       "gpt-5.5",
			Name:                     "GPT-5.5",
			PricingSource:            "https://developers.openai.com/api/docs/pricing",
			PricingUpdatedAt:         "2026-06-25",
			InputPricePerMillionUSD:  5.00,
			OutputPricePerMillionUSD: 30.00,
			Notes:                    "OpenAI API standard text token pricing checked on 2026-06-25.",
		},
		{
			ID:                       "claude-opus-4.8",
			Name:                     "Claude Opus 4.8",
			PricingSource:            "https://docs.anthropic.com/en/docs/about-claude/pricing",
			PricingUpdatedAt:         "2026-06-25",
			InputPricePerMillionUSD:  5.00,
			OutputPricePerMillionUSD: 25.00,
			Notes:                    "Anthropic Claude API standard token pricing checked on 2026-06-25; fast mode and batch pricing are separate.",
		},
	}
}

// cleanAdminReportsPrefix normalises the admin reports path prefix, which is
// also used as a redirect target. It returns "" for any value that is not a
// plain local path: protocol-relative ("//host") and backslash ("/\host")
// forms, schemes, percent-encoding, query or fragment markers, and control
// characters are rejected rather than cleaned into something that looks
// local.
func cleanAdminReportsPrefix(prefix string) string {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return "/admin/reports"
	}
	if strings.ContainsAny(prefix, "\\%?#:") || strings.IndexFunc(prefix, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return ""
	}
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	if len(prefix) > 1 && (prefix[1] == '/' || prefix[1] == '\\') {
		return ""
	}
	prefix = path.Clean(prefix)
	if prefix == "." {
		return "/admin/reports"
	}
	return prefix
}

func parseReportDuration(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(strings.ToLower(raw))
	if raw == "" {
		return 0, fmt.Errorf("empty duration")
	}
	if strings.HasSuffix(raw, "d") {
		days, err := strconv.Atoi(strings.TrimSuffix(raw, "d"))
		if err != nil {
			return 0, err
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	return time.ParseDuration(raw)
}

func defaultContentCaptureConfig(cfg *ContentCaptureConfig) {
	if cfg == nil {
		return
	}
	if cfg.RetentionDays == 0 {
		cfg.RetentionDays = 30
	}
	if cfg.MaxCaptureBytes == 0 {
		cfg.MaxCaptureBytes = 64 << 10
	}
	if cfg.RedactBeforeStorage == nil {
		v := true
		cfg.RedactBeforeStorage = &v
	}
}

const (
	retentionDataClassUsageDiagnostics  = "usage_diagnostics"
	retentionDataClassSecurityAccess    = "security_access_events"
	retentionDataClassContentCapture    = "content_capture"
	retentionDataClassDecisionTelemetry = "decision_telemetry"
	retentionDataClassUsageDetail       = "usage_detail"
	retentionDataClassResponsesAffinity = "responses_affinity"
)

func defaultRetentionConfig(cfg *RetentionConfig) {
	if cfg == nil {
		return
	}
	if cfg.DryRun == nil {
		v := true
		cfg.DryRun = &v
	}
	if cfg.DefaultBatchSize == 0 {
		cfg.DefaultBatchSize = 500
	}
	if len(cfg.Classes) == 0 {
		cfg.Classes = []RetentionClassConfig{
			{DataClass: retentionDataClassUsageDiagnostics, RetentionDays: 30},
			{DataClass: retentionDataClassDecisionTelemetry, RetentionDays: 30},
			{DataClass: retentionDataClassSecurityAccess, RetentionDays: 90},
			{DataClass: retentionDataClassContentCapture, RetentionDays: 30},
			{DataClass: retentionDataClassUsageDetail, Enabled: boolPtr(false), RetentionDays: 365, RequireFinalizedRollup: true},
		}
	}
	for i := range cfg.Classes {
		cfg.Classes[i].DataClass = normalizeRetentionDataClass(cfg.Classes[i].DataClass)
		if cfg.Classes[i].BatchSize == 0 {
			cfg.Classes[i].BatchSize = cfg.DefaultBatchSize
		}
		if cfg.Classes[i].DataClass == retentionDataClassUsageDetail {
			cfg.Classes[i].RequireFinalizedRollup = true
		}
	}
}

func boolPtr(v bool) *bool {
	return &v
}

func (c *Config) contentCaptureEnabled() bool {
	if c == nil {
		return false
	}
	if c.Server.ContentCapture.Enabled {
		return true
	}
	for _, caller := range c.Callers {
		if caller.ContentCapture.Enabled {
			return true
		}
	}
	for _, group := range c.Models {
		if group.ContentCapture.Enabled {
			return true
		}
	}
	return false
}

func validateContentCapture(label string, cfg ContentCaptureConfig) error {
	if cfg.RetentionDays < 0 {
		return fmt.Errorf("%s retention_days cannot be negative", label)
	}
	if cfg.MaxCaptureBytes < 0 {
		return fmt.Errorf("%s max_capture_bytes cannot be negative", label)
	}
	if cfg.RedactBeforeStorage != nil && !*cfg.RedactBeforeStorage {
		return fmt.Errorf("%s redact_before_storage must remain true", label)
	}
	if cfg.Enabled && !cfg.CaptureRequest && !cfg.CaptureResponse && !cfg.CaptureUpstreamErrors {
		return fmt.Errorf("%s enables content capture but no capture scope is enabled", label)
	}
	if cfg.Enabled && !cfg.Encryption.Enabled {
		return fmt.Errorf("%s encryption.enabled must be true when content capture is enabled", label)
	}
	if cfg.Enabled && strings.TrimSpace(cfg.Encryption.LocalKeyID) == "" {
		return fmt.Errorf("%s encryption.local_key_id is required when content capture is enabled", label)
	}
	for _, header := range cfg.CaptureHeadersAllowlist {
		if !contentCaptureHeaderAllowed(header) {
			return fmt.Errorf("%s capture_headers_allowlist contains forbidden header %q", label, header)
		}
	}
	for _, rule := range cfg.RedactionPatterns {
		if strings.TrimSpace(rule.Name) == "" {
			return fmt.Errorf("%s redaction_patterns contains a rule without name", label)
		}
		if strings.TrimSpace(rule.Expression) == "" {
			return fmt.Errorf("%s redaction pattern %s missing expression", label, rule.Name)
		}
		if _, err := regexp.Compile(rule.Expression); err != nil {
			return fmt.Errorf("%s redaction pattern %s is invalid: %w", label, rule.Name, err)
		}
	}
	return nil
}

func validateRetentionConfig(cfg RetentionConfig) error {
	if !cfg.Enabled && cfg.DryRun == nil && cfg.DefaultBatchSize == 0 && len(cfg.Classes) == 0 {
		return nil
	}
	if cfg.DefaultBatchSize <= 0 {
		return fmt.Errorf("server retention default_batch_size must be positive")
	}
	seen := map[string]bool{}
	for i, class := range cfg.Classes {
		label := fmt.Sprintf("server retention classes[%d]", i)
		dataClass := normalizeRetentionDataClass(class.DataClass)
		if !knownRetentionDataClass(dataClass) {
			return fmt.Errorf("%s has unknown data_class %q", label, class.DataClass)
		}
		if seen[dataClass] {
			return fmt.Errorf("%s duplicates data_class %q", label, dataClass)
		}
		seen[dataClass] = true
		if class.RetentionDays <= 0 {
			return fmt.Errorf("%s retention_days must be positive", label)
		}
		if class.RetentionDays > 36500 {
			return fmt.Errorf("%s retention_days must not exceed 36500", label)
		}
		if class.BatchSize <= 0 {
			return fmt.Errorf("%s batch_size must be positive", label)
		}
		if dataClass == retentionDataClassUsageDetail && !class.RequireFinalizedRollup {
			return fmt.Errorf("%s usage_detail requires finalized rollup before delete", label)
		}
	}
	if cfg.Enabled && len(cfg.Classes) == 0 {
		return fmt.Errorf("server retention requires at least one class")
	}
	return nil
}

func normalizeRetentionDataClass(v string) string {
	return strings.ToLower(strings.TrimSpace(v))
}

func knownRetentionDataClass(v string) bool {
	switch v {
	case retentionDataClassUsageDiagnostics, retentionDataClassDecisionTelemetry, retentionDataClassSecurityAccess, retentionDataClassContentCapture, retentionDataClassUsageDetail, retentionDataClassResponsesAffinity:
		return true
	default:
		return false
	}
}

func contentCaptureHeaderAllowed(header string) bool {
	name := strings.ToLower(strings.TrimSpace(header))
	if name == "" {
		return false
	}
	switch name {
	case "authorization", "proxy-authorization", "x-api-key", "api-key", "openai-api-key", "anthropic-api-key", "cookie", "set-cookie":
		return false
	}
	return !strings.Contains(name, "token") && !strings.Contains(name, "secret") && !strings.Contains(name, "key")
}

func validatePIIFilter(group string, cfg PIIFilterConfig) error {
	if cfg.Enabled && (normalizePIIFilterMode(cfg) == "redact_and_restore" || (cfg.RestoreResponse != nil && *cfg.RestoreResponse)) {
		return fmt.Errorf("F-011: pii-filter-redact-and-restore-unsupported: model group %s", group)
	}
	if !cfg.Enabled {
		if cfg.SecretsEnabled || cfg.Mode != "" || cfg.FailOnMatch || cfg.RestoreResponse != nil || cfg.MaxReplacementsPerRequest != 0 || len(cfg.Rules) > 0 {
			return fmt.Errorf("model group %s configures pii_filter but pii_filter.enabled is false", group)
		}
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Mode)) {
	case "", "redact_only", "redact_and_restore", "fail_on_match":
	default:
		return fmt.Errorf("model group %s pii_filter mode must be redact_only, redact_and_restore, or fail_on_match", group)
	}
	if cfg.MaxReplacementsPerRequest < 0 {
		return fmt.Errorf("model group %s pii_filter max_replacements_per_request cannot be negative", group)
	}
	if len(cfg.Rules) == 0 && !cfg.SecretsEnabled {
		return fmt.Errorf("model group %s pii_filter requires at least one rule", group)
	}
	seen := map[string]bool{}
	if cfg.SecretsEnabled {
		for _, rule := range builtinSecretRules() {
			seen[rule.Name] = true
		}
	}
	for i, rule := range cfg.Rules {
		name := strings.TrimSpace(rule.Name)
		if name == "" {
			return fmt.Errorf("model group %s pii_filter rule %d missing name", group, i)
		}
		if seen[name] {
			return fmt.Errorf("model group %s pii_filter contains duplicate rule %q", group, name)
		}
		seen[name] = true
		if strings.TrimSpace(rule.Expression) == "" {
			return fmt.Errorf("model group %s pii_filter rule %s missing expression", group, name)
		}
		if _, err := regexp.Compile(rule.Expression); err != nil {
			return fmt.Errorf("model group %s pii_filter rule %s has invalid expression: %w", group, name, err)
		}
		if normalizePlaceholderPrefix(rule.PlaceholderPrefix) == "" {
			return fmt.Errorf("model group %s pii_filter rule %s missing placeholder_prefix", group, name)
		}
	}
	return nil
}

func validateDynamicScorePolicy(group string, cfg DynamicScoreConfig) error {
	switch strings.ToLower(strings.TrimSpace(cfg.ColdStartPolicy)) {
	case "", "configured_weight":
	default:
		return fmt.Errorf("model group %s dynamic_score cold_start_policy must be configured_weight", group)
	}
	if cfg.MinObservations < 0 {
		return fmt.Errorf("model group %s dynamic_score min_observations cannot be negative", group)
	}
	if cfg.ObservationWindowSeconds < 0 {
		return fmt.Errorf("model group %s dynamic_score observation_window_seconds cannot be negative", group)
	}
	if cfg.MaxScoreAdjustmentPercent < 0 || cfg.MaxScoreAdjustmentPercent > 100 {
		return fmt.Errorf("model group %s dynamic_score max_score_adjustment_percent must be between 0 and 100", group)
	}
	if cfg.Affinity.TTLSeconds < 0 {
		return fmt.Errorf("model group %s dynamic_score affinity.ttl_seconds cannot be negative", group)
	}
	if cfg.Affinity.MaxEntries < 0 {
		return fmt.Errorf("model group %s dynamic_score affinity.max_entries cannot be negative", group)
	}
	switch strings.ToLower(strings.TrimSpace(cfg.LowConfidenceFallback)) {
	case "", "configured_weight", "weighted":
	default:
		return fmt.Errorf("model group %s dynamic_score low_confidence_fallback must be configured_weight or weighted", group)
	}
	if cfg.Signals.PromptFeatures.MaxScanBytes < 0 {
		return fmt.Errorf("model group %s dynamic_score prompt_features.max_scan_bytes cannot be negative", group)
	}
	if cfg.Signals.PromptFeatures.MaxScanBytes > 65536 {
		return fmt.Errorf("model group %s dynamic_score prompt_features.max_scan_bytes must be <= 65536", group)
	}
	if cfg.Signals.RecentPenalties.TTLSeconds < 0 {
		return fmt.Errorf("model group %s dynamic_score recent_penalties.ttl_seconds cannot be negative", group)
	}
	if cfg.Signals.EvaluationMetadata.MaxAgeDays < 0 {
		return fmt.Errorf("model group %s dynamic_score evaluation_metadata.max_age_days cannot be negative", group)
	}
	for _, threshold := range []struct {
		name  string
		value *float64
	}{
		{"max_error_rate", cfg.Thresholds.MaxErrorRate},
		{"max_timeout_rate", cfg.Thresholds.MaxTimeoutRate},
	} {
		if threshold.value != nil && (*threshold.value < 0 || *threshold.value > 1) {
			return fmt.Errorf("model group %s dynamic_score threshold %s must be between 0 and 1", group, threshold.name)
		}
	}
	for _, threshold := range []struct {
		name  string
		value *float64
	}{
		{"max_p95_latency_ms", cfg.Thresholds.MaxP95LatencyMS},
		{"max_ttfb_ms", cfg.Thresholds.MaxTTFBMS},
		{"min_output_tokens_per_second", cfg.Thresholds.MinOutputTokensPerSecond},
	} {
		if threshold.value != nil && *threshold.value < 0 {
			return fmt.Errorf("model group %s dynamic_score threshold %s cannot be negative", group, threshold.name)
		}
	}
	for _, term := range cfg.ScoreTerms {
		if strings.TrimSpace(term.Expression) == "" && len(term.Weights) == 0 && len(term.RequireTags) == 0 && len(term.PreferTags) == 0 {
			return fmt.Errorf("model group %s dynamic_score score term %s has no expression, weights, or tag preference", group, term.Name)
		}
	}
	for _, eval := range cfg.EvaluationMetadata {
		if strings.TrimSpace(eval.Provider) == "" || strings.TrimSpace(eval.Model) == "" {
			return fmt.Errorf("model group %s dynamic_score evaluation_metadata entries require provider and model", group)
		}
		if eval.QualityScore < 0 || eval.QualityScore > 1 || eval.PassRate < 0 || eval.PassRate > 1 {
			return fmt.Errorf("model group %s dynamic_score evaluation scores must be between 0 and 1", group)
		}
	}
	return nil
}

func validateIntelligentRoutingPolicy(group string, cfg IntelligentRoutingConfig, providers map[string]ProviderConfig) error {
	switch strings.ToLower(strings.TrimSpace(cfg.Mode)) {
	case "shadow", "simulate":
	default:
		return fmt.Errorf("model group %s intelligent_routing mode must be shadow or simulate until enforce is implemented", group)
	}
	if strings.TrimSpace(cfg.DecisionModel.Provider) == "" || strings.TrimSpace(cfg.DecisionModel.ModelRef) == "" {
		return fmt.Errorf("model group %s intelligent_routing decision_model requires provider and model_ref", group)
	}
	provider, ok := providers[cfg.DecisionModel.Provider]
	if !ok {
		return fmt.Errorf("model group %s intelligent_routing decision_model references unknown provider %s", group, cfg.DecisionModel.Provider)
	}
	model, ok := provider.Models[cfg.DecisionModel.ModelRef]
	if !ok || strings.TrimSpace(model.Model) == "" {
		return fmt.Errorf("model group %s intelligent_routing decision_model references unknown model_ref %s for provider %s", group, cfg.DecisionModel.ModelRef, cfg.DecisionModel.Provider)
	}
	dialect := cfg.DecisionModel.Dialect
	if dialect == "" {
		dialect = model.Dialect
	}
	if dialect == "" {
		dialect = provider.Dialect
	}
	if normalizeDialect(dialect) == "" {
		return fmt.Errorf("model group %s intelligent_routing decision_model has unsupported dialect %q", group, dialect)
	}
	if cfg.TimeoutMS <= 0 || cfg.TimeoutMS > 5000 {
		return fmt.Errorf("model group %s intelligent_routing timeout_ms must be between 1 and 5000", group)
	}
	if cfg.MaxOutputTokens <= 0 || cfg.MaxOutputTokens > 1024 {
		return fmt.Errorf("model group %s intelligent_routing max_output_tokens must be between 1 and 1024", group)
	}
	if cfg.MaxRetries < 0 || cfg.MaxRetries > 2 {
		return fmt.Errorf("model group %s intelligent_routing max_retries must be between 0 and 2", group)
	}
	if cfg.MaxConcurrent <= 0 || cfg.MaxConcurrent > 1024 {
		return fmt.Errorf("model group %s intelligent_routing max_concurrent must be between 1 and 1024", group)
	}
	if cfg.MaxDecisionCostUSD <= 0 {
		return fmt.Errorf("model group %s intelligent_routing max_decision_cost_usd must be positive", group)
	}
	if cfg.ConfidenceThreshold < 0 || cfg.ConfidenceThreshold > 1 {
		return fmt.Errorf("model group %s intelligent_routing confidence_threshold must be between 0 and 1", group)
	}
	switch strings.ToLower(strings.TrimSpace(cfg.ContextMode)) {
	case "scalar_only":
	case "redacted_text":
	default:
		return fmt.Errorf("model group %s intelligent_routing context_mode must be scalar_only or redacted_text", group)
	}
	switch strings.ToLower(strings.TrimSpace(cfg.OnError)) {
	case "fallback", "fail_closed":
	default:
		return fmt.Errorf("model group %s intelligent_routing on_error must be fallback or fail_closed", group)
	}
	if strings.TrimSpace(cfg.SchemaVersion) == "" {
		return fmt.Errorf("model group %s intelligent_routing schema_version is required", group)
	}
	return nil
}

func normalizeAuthScheme(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "default":
		return "default"
	case "bedrock":
		return "bedrock"
	case "bearer", "authorization-bearer":
		return "bearer"
	case "x-api-key", "anthropic":
		return "x-api-key"
	default:
		return ""
	}
}

func (c *Config) resolveTarget(group string, target Target) (Target, error) {
	provider, ok := c.Provider[target.Provider]
	if !ok {
		return target, fmt.Errorf("model group %s references unknown provider %s", group, target.Provider)
	}
	var catalog ProviderModel
	directModel := target.ModelRef == ""
	if directModel {
		if target.Model == "" {
			return target, fmt.Errorf("model group %s target for provider %s missing model or model_ref", group, target.Provider)
		}
		catalog, ok = providerModelByID(provider.Models, target.Model, target.Dialect, provider.Dialect)
		if !ok {
			// Preserve direct-model targets that are not represented in the provider catalog.
			return target, nil
		}
		return mergeTargetCapabilities(target, catalog), nil
	} else {
		catalog, ok = provider.Models[target.ModelRef]
		if !ok {
			return target, fmt.Errorf("model group %s target references unknown model_ref %s for provider %s", group, target.ModelRef, target.Provider)
		}
		if target.Model == "" {
			target.Model = catalog.Model
		}
	}
	if target.Dialect == "" {
		target.Dialect = catalog.Dialect
	}
	if target.DisplayName == "" {
		target.DisplayName = catalog.DisplayName
	}
	if target.ContextTokens == 0 {
		target.ContextTokens = catalog.ContextTokens
	}
	if target.RPM == 0 {
		target.RPM = catalog.RPM
	}
	if target.Tier == "" {
		target.Tier = catalog.Tier
	}
	if target.Cost == 0 {
		target.Cost = catalog.Cost
	}
	if target.InputPricePerMillionUSD == 0 {
		target.InputPricePerMillionUSD = catalog.InputPricePerMillionUSD
	}
	if target.OutputPricePerMillionUSD == 0 {
		target.OutputPricePerMillionUSD = catalog.OutputPricePerMillionUSD
	}
	if target.CacheWritePricePerMillionUSD == nil {
		target.CacheWritePricePerMillionUSD = catalog.CacheWritePricePerMillionUSD
	}
	if target.CachedInputPricePerMillionUSD == nil {
		target.CachedInputPricePerMillionUSD = catalog.CachedInputPricePerMillionUSD
	}
	if target.ImageInputPricePerMillionTokensUSD == 0 {
		target.ImageInputPricePerMillionTokensUSD = catalog.ImageInputPricePerMillionTokensUSD
	}
	if target.ImageInputPricePerImageUSD == 0 {
		target.ImageInputPricePerImageUSD = catalog.ImageInputPricePerImageUSD
	}
	if target.PricingSource == "" {
		target.PricingSource = catalog.PricingSource
	}
	if target.PricingUpdatedAt == "" {
		target.PricingUpdatedAt = catalog.PricingUpdatedAt
	}
	if target.PricingNotes == "" {
		target.PricingNotes = catalog.PricingNotes
	}
	if toolSupportEmpty(target.ToolSupport) {
		target.ToolSupport = catalog.ToolSupport
	}
	if reasoningSupportEmpty(target.Reasoning) {
		target.Reasoning = catalog.Reasoning
	}
	if len(target.InputModalities) == 0 {
		target.InputModalities = catalog.InputModalities
	}
	if len(target.OutputModalities) == 0 {
		target.OutputModalities = catalog.OutputModalities
	}
	if target.EmbeddingSpace == "" {
		target.EmbeddingSpace = catalog.EmbeddingSpace
	}
	if len(target.EmbeddingDimensions) == 0 {
		target.EmbeddingDimensions = catalog.EmbeddingDimensions
	}
	if target.DefaultEmbeddingDimensions == 0 {
		target.DefaultEmbeddingDimensions = catalog.DefaultEmbeddingDimensions
	}
	if target.HonorsMaxTokens == nil {
		target.HonorsMaxTokens = catalog.HonorsMaxTokens
	}
	if !target.ForceStoreFalse {
		target.ForceStoreFalse = catalog.ForceStoreFalse
	}
	if target.OutputTokenField == "" {
		target.OutputTokenField = catalog.OutputTokenField
	}
	if activationEvidenceEmpty(target.ActivationEvidence) {
		target.ActivationEvidence = catalog.ActivationEvidence
	}
	if target.AllowedBetas == nil {
		target.AllowedBetas = catalog.AllowedBetas
	}
	target.Bridges = mergeBridgeSupport(catalog.Bridges, target.Bridges)
	target.RequestShapeSupport = mergeRequestShapeSupport(catalog.RequestShapeSupport, target.RequestShapeSupport)
	target.ResponsesToChat = mergeResponsesToChatBridge(catalog.ResponsesToChat, target.ResponsesToChat)
	if target.Model == "" {
		return target, fmt.Errorf("model group %s target model_ref %s for provider %s resolved without model", group, target.ModelRef, target.Provider)
	}
	return target, nil
}

// providerModelByID finds the unique catalog entry for a direct model target.
// When multiple entries describe the same provider-facing ID, only a matching
// target/provider dialect disambiguates them; otherwise no metadata is inherited.
func providerModelByID(models map[string]ProviderModel, modelID, targetDialect, providerDialect string) (ProviderModel, bool) {
	var matches []ProviderModel
	for key, catalog := range models {
		if key == modelID || catalog.Model == modelID {
			matches = append(matches, catalog)
		}
	}
	if len(matches) == 0 {
		return ProviderModel{}, false
	}
	wantDialect := normalizeDialect(targetDialect)
	if wantDialect == "" {
		wantDialect = normalizeDialect(providerDialect)
	}
	if wantDialect != "" {
		var dialectMatches []ProviderModel
		for _, catalog := range matches {
			if normalizeDialect(catalog.Dialect) == wantDialect {
				dialectMatches = append(dialectMatches, catalog)
			}
		}
		if len(dialectMatches) == 1 {
			return dialectMatches[0], true
		}
	}
	if len(matches) == 1 {
		return matches[0], true
	}
	return ProviderModel{}, false
}

// Direct model IDs have historically kept their explicitly configured routing,
// dialect and pricing values. Only inherit capabilities needed for eligibility.
func mergeTargetCapabilities(target Target, catalog ProviderModel) Target {
	if toolSupportEmpty(target.ToolSupport) {
		target.ToolSupport = catalog.ToolSupport
	}
	if reasoningSupportEmpty(target.Reasoning) {
		target.Reasoning = catalog.Reasoning
	}
	if len(target.InputModalities) == 0 {
		target.InputModalities = catalog.InputModalities
	}
	if len(target.OutputModalities) == 0 {
		target.OutputModalities = catalog.OutputModalities
	}
	if target.EmbeddingSpace == "" {
		target.EmbeddingSpace = catalog.EmbeddingSpace
	}
	if len(target.EmbeddingDimensions) == 0 {
		target.EmbeddingDimensions = catalog.EmbeddingDimensions
	}
	if target.DefaultEmbeddingDimensions == 0 {
		target.DefaultEmbeddingDimensions = catalog.DefaultEmbeddingDimensions
	}
	if target.HonorsMaxTokens == nil {
		target.HonorsMaxTokens = catalog.HonorsMaxTokens
	}
	target.Bridges = mergeBridgeSupport(catalog.Bridges, target.Bridges)
	target.RequestShapeSupport = mergeRequestShapeSupport(catalog.RequestShapeSupport, target.RequestShapeSupport)
	target.ResponsesToChat = mergeResponsesToChatBridge(catalog.ResponsesToChat, target.ResponsesToChat)
	return target
}

func mergeBridgeSupport(base, override BridgeSupport) BridgeSupport {
	return BridgeSupport{
		ChatToResponses: mergeDialectBridgeSupport(base.ChatToResponses, override.ChatToResponses),
		ResponsesToChat: mergeDialectBridgeSupport(base.ResponsesToChat, override.ResponsesToChat),
	}
}

func mergeDialectBridgeSupport(base, override DialectBridgeSupport) DialectBridgeSupport {
	out := base
	if override.Enabled {
		out.Enabled = true
	}
	if override.Text != nil {
		out.Text = override.Text
	}
	if override.Tools {
		out.Tools = true
	}
	if override.ToolChoice {
		out.ToolChoice = true
	}
	if override.ParallelToolCalls {
		out.ParallelToolCalls = true
	}
	if override.StructuredOutputs {
		out.StructuredOutputs = true
	}
	if override.Images {
		out.Images = true
	}
	if override.Reasoning {
		out.Reasoning = true
	}
	if override.Streaming {
		out.Streaming = true
	}
	out.StatefulSessions = mergeBridgeStatefulSessions(base.StatefulSessions, override.StatefulSessions)
	return out
}

func mergeBridgeStatefulSessions(base, override BridgeStatefulSessionsConfig) BridgeStatefulSessionsConfig {
	out := base
	if override.Enabled {
		out.Enabled = true
	}
	if strings.TrimSpace(override.Backend) != "" {
		out.Backend = override.Backend
	}
	if strings.TrimSpace(override.SessionHeader) != "" {
		out.SessionHeader = override.SessionHeader
	}
	if override.TTLSeconds != 0 {
		out.TTLSeconds = override.TTLSeconds
	}
	if override.MaxEntries != 0 {
		out.MaxEntries = override.MaxEntries
	}
	if !bridgeStatefulSessionsRedisConfigEmpty(override.Redis) {
		out.Redis = mergeBridgeStatefulSessionsRedis(base.Redis, override.Redis)
	}
	return out
}

func mergeBridgeStatefulSessionsRedis(base, override BridgeStatefulSessionsRedisConfig) BridgeStatefulSessionsRedisConfig {
	out := base
	if strings.TrimSpace(override.Address) != "" {
		out.Address = override.Address
	}
	if strings.TrimSpace(override.Namespace) != "" {
		out.Namespace = override.Namespace
	}
	if override.DB != 0 {
		out.DB = override.DB
	}
	if strings.TrimSpace(override.UsernameEnv) != "" {
		out.UsernameEnv = override.UsernameEnv
	}
	if strings.TrimSpace(override.PasswordEnv) != "" {
		out.PasswordEnv = override.PasswordEnv
	}
	if strings.TrimSpace(override.Username) != "" {
		out.Username = override.Username
	}
	if strings.TrimSpace(override.Password) != "" {
		out.Password = override.Password
	}
	if override.TLS.Enabled || strings.TrimSpace(override.TLS.ServerName) != "" || override.TLS.InsecureSkipVerify {
		out.TLS = override.TLS
	}
	if override.ConnectTimeoutMS != 0 {
		out.ConnectTimeoutMS = override.ConnectTimeoutMS
	}
	if override.ReadTimeoutMS != 0 {
		out.ReadTimeoutMS = override.ReadTimeoutMS
	}
	if override.WriteTimeoutMS != 0 {
		out.WriteTimeoutMS = override.WriteTimeoutMS
	}
	if override.PoolSize != 0 {
		out.PoolSize = override.PoolSize
	}
	return out
}

func validateOutputTokenField(value string) error {
	switch strings.TrimSpace(value) {
	case "", "max_tokens", "max_completion_tokens":
		return nil
	default:
		return fmt.Errorf("must be max_tokens or max_completion_tokens")
	}
}

func mergeRequestShapeSupport(base, override RequestShapeSupport) RequestShapeSupport {
	out := base
	if len(override.RequiredInputModalities) > 0 {
		out.RequiredInputModalities = append([]string(nil), override.RequiredInputModalities...)
	}
	if override.MaxRequestBytes != 0 {
		out.MaxRequestBytes = override.MaxRequestBytes
	}
	if override.MaxEstimatedInputTokens != 0 {
		out.MaxEstimatedInputTokens = override.MaxEstimatedInputTokens
	}
	if override.MinRequestedOutputTokens != 0 {
		out.MinRequestedOutputTokens = override.MinRequestedOutputTokens
	}
	if override.MaxRequestedOutputTokens != 0 {
		out.MaxRequestedOutputTokens = override.MaxRequestedOutputTokens
	}
	if override.MaxToolSchemaBytes != 0 {
		out.MaxToolSchemaBytes = override.MaxToolSchemaBytes
	}
	if override.SupportsLargeCodingAgentPayloads != nil {
		out.SupportsLargeCodingAgentPayloads = override.SupportsLargeCodingAgentPayloads
	}
	if len(override.SupportedInboundDialects) > 0 {
		out.SupportedInboundDialects = append([]string(nil), override.SupportedInboundDialects...)
	}
	if len(override.UnsupportedRequestFeatures) > 0 {
		out.UnsupportedRequestFeatures = append([]string(nil), override.UnsupportedRequestFeatures...)
	}
	if override.ValidationStatus != "" {
		out.ValidationStatus = override.ValidationStatus
	}
	if override.ValidationNotes != "" {
		out.ValidationNotes = override.ValidationNotes
	}
	return out
}

func mergeResponsesToChatBridge(base, override ResponsesToChatBridge) ResponsesToChatBridge {
	out := base
	if override.Enabled {
		out.Enabled = true
	}
	if override.Text {
		out.Text = true
	}
	if override.FunctionTools {
		out.FunctionTools = true
	}
	if override.ToolChoice {
		out.ToolChoice = true
	}
	if override.StructuredOutputs {
		out.StructuredOutputs = true
	}
	if override.Reasoning {
		out.Reasoning = true
	}
	if override.Images {
		out.Images = true
	}
	if override.Streaming {
		out.Streaming = true
	}
	if override.ValidationStatus != "" {
		out.ValidationStatus = override.ValidationStatus
	}
	if override.ValidationNotes != "" {
		out.ValidationNotes = override.ValidationNotes
	}
	return out
}

func validateResponsesToChatBridge(prefix string, bridge ResponsesToChatBridge) error {
	status := strings.ToLower(strings.TrimSpace(bridge.ValidationStatus))
	switch status {
	case "", "unknown", "limited", "passed", "failed":
	default:
		return fmt.Errorf("%s responses_to_chat.validation_status %q is unsupported", prefix, bridge.ValidationStatus)
	}
	if !bridge.Enabled {
		return nil
	}
	if !bridge.Text && !bridge.FunctionTools && !bridge.ToolChoice && !bridge.StructuredOutputs && !bridge.Reasoning && !bridge.Images && !bridge.Streaming {
		return fmt.Errorf("%s responses_to_chat.enabled requires at least one supported shape flag", prefix)
	}
	if bridge.ToolChoice && !bridge.FunctionTools {
		return fmt.Errorf("%s responses_to_chat.tool_choice requires function_tools", prefix)
	}
	return nil
}

func validateBridgeSupport(prefix string, bridges BridgeSupport) error {
	if err := validateDialectBridgeSupport(prefix+" bridges.chat_to_responses", bridges.ChatToResponses, true); err != nil {
		return err
	}
	if err := validateDialectBridgeSupport(prefix+" bridges.responses_to_chat", bridges.ResponsesToChat, false); err != nil {
		return err
	}
	return nil
}

func validateDialectBridgeSupport(prefix string, bridge DialectBridgeSupport, allowStatefulSessions bool) error {
	cfg := bridge.StatefulSessions
	if !cfg.Enabled && strings.TrimSpace(cfg.Backend) == "" && strings.TrimSpace(cfg.SessionHeader) == "" && cfg.TTLSeconds == 0 && cfg.MaxEntries == 0 {
		return nil
	}
	if !bridge.Enabled {
		return fmt.Errorf("%s stateful_sessions requires enabled bridge", prefix)
	}
	if cfg.Enabled && !allowStatefulSessions {
		return fmt.Errorf("%s stateful_sessions is only supported for chat_to_responses", prefix)
	}
	backend := strings.ToLower(strings.TrimSpace(cfg.Backend))
	if backend == "" {
		backend = defaultBridgeStatefulSessionBackend
	}
	switch backend {
	case "memory":
		if !bridgeStatefulSessionsRedisConfigEmpty(cfg.Redis) {
			return fmt.Errorf("%s stateful_sessions.redis requires backend redis", prefix)
		}
	case "redis":
		if err := validateBridgeStatefulSessionsRedis(prefix+" stateful_sessions.redis", cfg.Redis); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%s stateful_sessions backend must be memory or redis", prefix)
	}
	header := bridgeStatefulSessionHeader(cfg)
	if header == "" {
		return fmt.Errorf("%s stateful_sessions session_header cannot be empty", prefix)
	}
	if !validHTTPHeaderName(header) {
		return fmt.Errorf("%s stateful_sessions session_header %q is invalid", prefix, cfg.SessionHeader)
	}
	if cfg.TTLSeconds < 0 {
		return fmt.Errorf("%s stateful_sessions ttl_seconds cannot be negative", prefix)
	}
	if cfg.TTLSeconds > 0 && cfg.TTLSeconds < 10 {
		return fmt.Errorf("%s stateful_sessions ttl_seconds must be at least 10 when set", prefix)
	}
	if cfg.MaxEntries < 0 {
		return fmt.Errorf("%s stateful_sessions max_entries cannot be negative", prefix)
	}
	return nil
}

func validateBridgeStatefulSessionsRedis(prefix string, cfg BridgeStatefulSessionsRedisConfig) error {
	cfg = bridgeStatefulSessionRedisConfig(cfg)
	address := strings.TrimSpace(cfg.Address)
	if address == "" {
		return fmt.Errorf("%s address is required", prefix)
	}
	if strings.Contains(address, "://") || strings.Contains(address, "@") {
		return fmt.Errorf("%s address must be host:port without URL scheme or credentials; use username_env/password_env for credentials", prefix)
	}
	if strings.TrimSpace(cfg.Username) != "" {
		return fmt.Errorf("%s username must use username_env, not an inline value", prefix)
	}
	if strings.TrimSpace(cfg.Password) != "" {
		return fmt.Errorf("%s password must use password_env, not an inline value", prefix)
	}
	if strings.TrimSpace(cfg.UsernameEnv) != "" && !validEnvName(cfg.UsernameEnv) {
		return fmt.Errorf("%s username_env %q is invalid", prefix, cfg.UsernameEnv)
	}
	if strings.TrimSpace(cfg.PasswordEnv) != "" && !validEnvName(cfg.PasswordEnv) {
		return fmt.Errorf("%s password_env %q is invalid", prefix, cfg.PasswordEnv)
	}
	if !validBridgeSessionRedisNamespace(cfg.Namespace) {
		return fmt.Errorf("%s namespace %q is invalid", prefix, cfg.Namespace)
	}
	if cfg.DB < 0 {
		return fmt.Errorf("%s db cannot be negative", prefix)
	}
	if !cfg.TLS.Enabled && strings.TrimSpace(cfg.TLS.ServerName) != "" {
		return fmt.Errorf("%s tls.server_name requires tls.enabled", prefix)
	}
	if !cfg.TLS.Enabled && cfg.TLS.InsecureSkipVerify {
		return fmt.Errorf("%s tls.insecure_skip_verify requires tls.enabled", prefix)
	}
	if cfg.ConnectTimeoutMS < 0 {
		return fmt.Errorf("%s connect_timeout_ms cannot be negative", prefix)
	}
	if cfg.ReadTimeoutMS < 0 {
		return fmt.Errorf("%s read_timeout_ms cannot be negative", prefix)
	}
	if cfg.WriteTimeoutMS < 0 {
		return fmt.Errorf("%s write_timeout_ms cannot be negative", prefix)
	}
	if cfg.PoolSize < 0 {
		return fmt.Errorf("%s pool_size cannot be negative", prefix)
	}
	return nil
}

func bridgeStatefulSessionsRedisConfigEmpty(cfg BridgeStatefulSessionsRedisConfig) bool {
	return strings.TrimSpace(cfg.Address) == "" &&
		strings.TrimSpace(cfg.Namespace) == "" &&
		cfg.DB == 0 &&
		strings.TrimSpace(cfg.UsernameEnv) == "" &&
		strings.TrimSpace(cfg.PasswordEnv) == "" &&
		strings.TrimSpace(cfg.Username) == "" &&
		strings.TrimSpace(cfg.Password) == "" &&
		!cfg.TLS.Enabled &&
		strings.TrimSpace(cfg.TLS.ServerName) == "" &&
		!cfg.TLS.InsecureSkipVerify &&
		cfg.ConnectTimeoutMS == 0 &&
		cfg.ReadTimeoutMS == 0 &&
		cfg.WriteTimeoutMS == 0 &&
		cfg.PoolSize == 0
}

func validBridgeSessionRedisNamespace(namespace string) bool {
	namespace = strings.TrimSpace(namespace)
	if namespace == "" || len(namespace) > 128 {
		return false
	}
	for _, r := range namespace {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '-' || r == '_' || r == '.' || r == ':':
		default:
			return false
		}
	}
	return true
}

func validateRequestShapeSupport(prefix string, support RequestShapeSupport) error {
	for _, modality := range support.RequiredInputModalities {
		if !requestShapeInputModalityAllowed(modality) {
			return fmt.Errorf("%s request_shape_support.required_input_modalities contains unsupported modality %q", prefix, modality)
		}
	}
	if support.MaxRequestBytes < 0 {
		return fmt.Errorf("%s request_shape_support.max_request_bytes cannot be negative", prefix)
	}
	if support.MaxEstimatedInputTokens < 0 {
		return fmt.Errorf("%s request_shape_support.max_estimated_input_tokens cannot be negative", prefix)
	}
	if support.MinRequestedOutputTokens < 0 {
		return fmt.Errorf("%s request_shape_support.min_requested_output_tokens cannot be negative", prefix)
	}
	if support.MaxRequestedOutputTokens < 0 {
		return fmt.Errorf("%s request_shape_support.max_requested_output_tokens cannot be negative", prefix)
	}
	if support.MinRequestedOutputTokens > 0 && support.MaxRequestedOutputTokens > 0 && support.MinRequestedOutputTokens > support.MaxRequestedOutputTokens {
		return fmt.Errorf("%s request_shape_support.min_requested_output_tokens cannot exceed max_requested_output_tokens", prefix)
	}
	if support.MaxToolSchemaBytes < 0 {
		return fmt.Errorf("%s request_shape_support.max_tool_schema_bytes cannot be negative", prefix)
	}
	for _, dialect := range support.SupportedInboundDialects {
		if normalizeDialect(dialect) == "" {
			return fmt.Errorf("%s request_shape_support.supported_inbound_dialects contains unsupported dialect %q", prefix, dialect)
		}
	}
	for _, feature := range support.UnsupportedRequestFeatures {
		if !requestShapeFeatureAllowed(feature) {
			return fmt.Errorf("%s request_shape_support.unsupported_request_features contains unsupported feature %q", prefix, feature)
		}
	}
	status := strings.ToLower(strings.TrimSpace(support.ValidationStatus))
	switch status {
	case "", "unknown", "limited", "passed", "failed":
	default:
		return fmt.Errorf("%s request_shape_support.validation_status %q is unsupported", prefix, support.ValidationStatus)
	}
	return nil
}

func requestShapeInputModalityAllowed(modality string) bool {
	switch strings.ToLower(strings.TrimSpace(modality)) {
	case "text", "image", "audio", "video", "document":
		return true
	default:
		return false
	}
}

func requestShapeFeatureAllowed(feature string) bool {
	switch strings.ToLower(strings.TrimSpace(feature)) {
	case "tools", "tool_choice", "forced_tool_choice", "structured_output", "response_format",
		"previous_response_id", "function_call_output", "tool_result", "include", "truncation",
		"metadata", "store", "reasoning", "image", "audio", "video", "stream", "stream_options", "temperature", "top_p":
		return true
	default:
		return false
	}
}

func validateToolSupport(ts ToolSupport) error {
	for surface, values := range map[string][]string{
		"openai_chat":        ts.OpenAIChat,
		"openai_responses":   ts.OpenAIResponses,
		"anthropic_messages": ts.AnthropicMessages,
		"provider_hosted":    ts.ProviderHosted,
	} {
		seen := map[string]bool{}
		for _, v := range values {
			trimmed := strings.TrimSpace(v)
			if trimmed == "" {
				return fmt.Errorf("%s contains empty capability", surface)
			}
			if seen[trimmed] {
				return fmt.Errorf("%s contains duplicate capability %q", surface, trimmed)
			}
			seen[trimmed] = true
		}
	}
	return nil
}

func validateTargetValidation(group string, target Target) error {
	if target.Validation == nil {
		return nil
	}
	v := target.Validation
	status := strings.ToLower(strings.TrimSpace(v.Status))
	if status != "" && !validTargetValidationStatus(status) {
		return fmt.Errorf("model group %s target %s validation.status %q is unsupported", group, target.Model, v.Status)
	}
	if v.QualityScore < 0 || v.QualityScore > 1 {
		return fmt.Errorf("model group %s target %s validation.quality_score must be between 0 and 1", group, target.Model)
	}
	if v.PassRate < 0 || v.PassRate > 1 {
		return fmt.Errorf("model group %s target %s validation.pass_rate must be between 0 and 1", group, target.Model)
	}
	if strings.TrimSpace(v.ValidatedAt) != "" {
		if _, err := time.Parse("2006-01-02", strings.TrimSpace(v.ValidatedAt)); err != nil {
			return fmt.Errorf("model group %s target %s validation.validated_at must be YYYY-MM-DD", group, target.Model)
		}
	}
	if strings.TrimSpace(v.Workload) == "" && (strings.TrimSpace(v.Status) != "" || strings.TrimSpace(v.Harness) != "" || strings.TrimSpace(v.ValidatedAt) != "" || v.QualityScore != 0 || v.PassRate != 0) {
		return fmt.Errorf("model group %s target %s validation.workload is required when validation metadata is configured", group, target.Model)
	}
	return nil
}

func validTargetValidationStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "passed", "failed", "pending", "stale", "expired", "skipped":
		return true
	default:
		return false
	}
}

func activationEvidenceEmpty(evidence ActivationEvidence) bool {
	return strings.TrimSpace(evidence.ExactModel) == "" &&
		strings.TrimSpace(evidence.Dialect) == "" &&
		!evidence.DirectTextPassed &&
		!evidence.RouterTextPassed &&
		strings.TrimSpace(evidence.ValidatedAt) == ""
}

func validateActivationEvidence(prefix string, evidence ActivationEvidence, model, modelDialect, providerDialect string, required bool) error {
	if activationEvidenceEmpty(evidence) {
		if required {
			return fmt.Errorf("%s requires activation_evidence with exact passing direct and router text stages", prefix)
		}
		return nil
	}
	dialect := modelDialect
	if strings.TrimSpace(dialect) == "" {
		dialect = providerDialect
	}
	if strings.TrimSpace(evidence.ExactModel) != strings.TrimSpace(model) {
		return fmt.Errorf("%s activation_evidence.exact_model must match the active model", prefix)
	}
	if normalizeDialect(evidence.Dialect) != normalizeDialect(dialect) {
		return fmt.Errorf("%s activation_evidence.dialect must match the active dialect", prefix)
	}
	if strings.TrimSpace(evidence.ValidatedAt) == "" {
		return fmt.Errorf("%s activation_evidence.validated_at is required", prefix)
	}
	if _, err := time.Parse("2006-01-02", strings.TrimSpace(evidence.ValidatedAt)); err != nil {
		return fmt.Errorf("%s activation_evidence.validated_at must be YYYY-MM-DD", prefix)
	}
	if required && (!evidence.DirectTextPassed || !evidence.RouterTextPassed) {
		return fmt.Errorf("%s requires activation_evidence direct_text_passed and router_text_passed", prefix)
	}
	return nil
}

func (c *Config) validateModelGroupContract(group string, model ModelGroup) error {
	contract := model.Contract
	if contract == nil {
		return nil
	}
	for _, shape := range contract.SupportedAPIShapes {
		if normalizeContractAPIShape(shape) == "" {
			return fmt.Errorf("model group %s contract.supported_api_shapes contains unsupported API shape %q", group, shape)
		}
		if !modelGroupHasAPIShapeTarget(c, model, normalizeContractAPIShape(shape)) {
			return fmt.Errorf("model group %s contract.supported_api_shapes %q is not served by any target", group, shape)
		}
	}
	if err := validateInputModalities(contract.RequiredCaps.InputModalities); err != nil {
		return fmt.Errorf("model group %s contract.required_capabilities.input_modalities is invalid: %w", group, err)
	}
	if err := validateModalities(contract.RequiredCaps.OutputModalities); err != nil {
		return fmt.Errorf("model group %s contract.required_capabilities.output_modalities is invalid: %w", group, err)
	}
	if contract.RequiredCaps.MinContextTokens < 0 {
		return fmt.Errorf("model group %s contract.required_capabilities.min_context_tokens cannot be negative", group)
	}
	if err := validateOptionalUnitInterval(group, "contract.quality_floor.min_eval_quality_score", contract.QualityFloor.MinEvalQualityScore); err != nil {
		return err
	}
	if err := validateOptionalUnitInterval(group, "contract.quality_floor.min_eval_pass_rate", contract.QualityFloor.MinEvalPassRate); err != nil {
		return err
	}
	if contract.QualityFloor.MaxEvalAgeDays < 0 {
		return fmt.Errorf("model group %s contract.quality_floor.max_eval_age_days cannot be negative", group)
	}
	for _, status := range contract.QualityFloor.AllowedValidationStatus {
		if !validTargetValidationStatus(status) {
			return fmt.Errorf("model group %s contract.quality_floor.allowed_validation_status contains unsupported status %q", group, status)
		}
	}
	if err := validateOptionalNonNegative(group, "contract.operational_targets.max_p95_latency_ms", contract.OperationalTargets.MaxP95LatencyMS); err != nil {
		return err
	}
	if err := validateOptionalUnitInterval(group, "contract.operational_targets.max_error_rate", contract.OperationalTargets.MaxErrorRate); err != nil {
		return err
	}
	if err := validateOptionalUnitInterval(group, "contract.operational_targets.max_timeout_rate", contract.OperationalTargets.MaxTimeoutRate); err != nil {
		return err
	}
	if err := validateOptionalNonNegative(group, "contract.operational_targets.min_output_tokens_per_second", contract.OperationalTargets.MinOutputTokensPerSecond); err != nil {
		return err
	}
	for _, tag := range contract.QualityFloor.RequireTags {
		if strings.TrimSpace(tag) == "" {
			return fmt.Errorf("model group %s contract.quality_floor.require_tags contains empty tag", group)
		}
	}
	if !contractCanBeSatisfied(c, model, "openai-chat", nil) {
		return fmt.Errorf("model group %s contract cannot be satisfied by any configured target", group)
	}
	for _, tag := range contract.QualityFloor.RequireTags {
		found := false
		for _, target := range model.Targets {
			if targetHasTag(target, tag) {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("model group %s contract.quality_floor.require_tags tag %q is not present on any target", group, tag)
		}
	}
	return nil
}

func validateOptionalUnitInterval(group, field string, value *float64) error {
	if value == nil {
		return nil
	}
	if *value < 0 || *value > 1 {
		return fmt.Errorf("model group %s %s must be between 0 and 1", group, field)
	}
	return nil
}

func validateOptionalNonNegative(group, field string, value *float64) error {
	if value == nil {
		return nil
	}
	if *value < 0 {
		return fmt.Errorf("model group %s %s cannot be negative", group, field)
	}
	return nil
}

func normalizeContractAPIShape(shape string) string {
	switch strings.ToLower(strings.TrimSpace(shape)) {
	case "openai_chat", "openai-chat", "chat":
		return "openai-chat"
	case "openai_responses", "openai-responses", "responses":
		return "openai-responses"
	case "anthropic_messages", "anthropic", "anthropic-messages":
		return "anthropic"
	default:
		return ""
	}
}

func contractCanBeSatisfied(c *Config, model ModelGroup, callerDialect string, req *IRRequest) bool {
	for _, target := range model.Targets {
		provider := c.Provider[target.Provider]
		outDialect := targetDialect(provider, target)
		if model.Contract == nil || targetPassesContract(model.Contract, target, outDialect, callerDialect, req, dynamicStats{}, time.Now().UTC()) == "" {
			return true
		}
	}
	return false
}

func modelGroupHasAPIShapeTarget(c *Config, model ModelGroup, dialect string) bool {
	req := &IRRequest{}
	for _, target := range model.Targets {
		outDialect := targetDialect(c.Provider[target.Provider], target)
		if !target.ToolOnly &&
			targetSupportsInputModalities(target, requestInputModalities(req)) &&
			targetSupportsStructuredOutput(target, dialect, outDialect, requestHasStructuredOutput(req)) &&
			targetHonorsExplicitMaxTokens(target, req) {
			return true
		}
	}
	return false
}

func toolSupportEmpty(ts ToolSupport) bool {
	return len(ts.OpenAIChat) == 0 &&
		len(ts.OpenAIResponses) == 0 &&
		len(ts.AnthropicMessages) == 0 &&
		len(ts.ProviderHosted) == 0
}

func externalPolicyEmpty(cfg ExternalPolicyConfig) bool {
	return strings.TrimSpace(cfg.URL) == "" &&
		strings.TrimSpace(cfg.Method) == "" &&
		strings.TrimSpace(cfg.Mode) == "" &&
		len(cfg.AllowHosts) == 0 &&
		!cfg.AllowHTTP &&
		cfg.TimeoutMS == 0 &&
		cfg.MaxResponseBytes == 0 &&
		len(cfg.Headers) == 0 &&
		strings.TrimSpace(cfg.OnError) == "" &&
		!cfg.IncludeRequest &&
		strings.TrimSpace(cfg.ConversationKey.Salt) == "" &&
		!cfg.Feedback.Enabled &&
		strings.TrimSpace(cfg.Feedback.URL) == "" &&
		len(cfg.Feedback.AllowHosts) == 0 &&
		!cfg.Feedback.AllowHTTP &&
		cfg.Feedback.TimeoutMS == 0 &&
		cfg.Feedback.MaxRetries == 0 &&
		cfg.Feedback.RetryBackoffMS == 0 &&
		cfg.Feedback.MaxRequestBytes == 0 &&
		len(cfg.Feedback.Headers) == 0 &&
		strings.TrimSpace(cfg.Feedback.OnDeliveryFailure) == "" &&
		!cfg.VerifierHints.Enabled &&
		len(cfg.VerifierHints.AllowedKinds) == 0 &&
		cfg.VerifierHints.MaxSpecBytes == 0 &&
		cfg.VerifierHints.MaxVersionLen == 0
}

func validateExternalPolicyConversationKey(group string, cfg ExternalPolicyConversationKeyConfig) error {
	salt := strings.TrimSpace(cfg.Salt)
	if salt == "" {
		return nil
	}
	if salt != cfg.Salt || len(salt) > 128 {
		return fmt.Errorf("model group %s external_policy.conversation_key.salt must be 1-128 trimmed characters", group)
	}
	for _, r := range salt {
		if r < 33 || r > 126 {
			return fmt.Errorf("model group %s external_policy.conversation_key.salt must be printable ASCII without spaces", group)
		}
	}
	return nil
}

func validateExternalPolicyFeedback(group string, policy ExternalPolicyConfig) error {
	cfg := policy.Feedback
	if !cfg.Enabled &&
		strings.TrimSpace(cfg.URL) == "" &&
		len(cfg.AllowHosts) == 0 &&
		!cfg.AllowHTTP &&
		cfg.TimeoutMS == 0 &&
		cfg.MaxRetries == 0 &&
		cfg.RetryBackoffMS == 0 &&
		cfg.MaxRequestBytes == 0 &&
		len(cfg.Headers) == 0 &&
		strings.TrimSpace(cfg.OnDeliveryFailure) == "" {
		return nil
	}
	if !cfg.Enabled {
		return fmt.Errorf("model group %s configures external_policy.feedback but feedback.enabled is false", group)
	}
	feedbackURL := strings.TrimSpace(cfg.URL)
	if feedbackURL == "" {
		feedbackURL = defaultExternalPolicyFeedbackURL(policy.URL)
	}
	parsed, err := url.Parse(feedbackURL)
	if err != nil || parsed.Hostname() == "" {
		return fmt.Errorf("model group %s external_policy.feedback.url is invalid", group)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("model group %s external_policy.feedback.url scheme must be http or https", group)
	}
	allowHosts := cfg.AllowHosts
	if len(allowHosts) == 0 {
		allowHosts = policy.AllowHosts
	}
	if len(allowHosts) == 0 {
		return fmt.Errorf("model group %s external_policy.feedback requires allow_hosts", group)
	}
	if !externalPolicyHostAllowed(parsed.Hostname(), allowHosts) {
		return fmt.Errorf("model group %s external_policy.feedback.url host %s is not in allow_hosts", group, parsed.Hostname())
	}
	allowHTTP := cfg.AllowHTTP || policy.AllowHTTP
	if parsed.Scheme == "http" && !allowHTTP && !egressHostIsTrustedLocal(parsed.Hostname()) {
		return fmt.Errorf("model group %s external_policy.feedback.url uses http; set feedback.allow_http or external_policy.allow_http for non-local plaintext callbacks", group)
	}
	if cfg.TimeoutMS < 0 {
		return fmt.Errorf("model group %s has negative external_policy.feedback timeout_ms", group)
	}
	if cfg.TimeoutMS > 5000 {
		return fmt.Errorf("model group %s external_policy.feedback timeout_ms must be <= 5000", group)
	}
	if cfg.MaxRetries < 0 || cfg.MaxRetries > 5 {
		return fmt.Errorf("model group %s external_policy.feedback max_retries must be between 0 and 5", group)
	}
	if cfg.RetryBackoffMS < 0 || cfg.RetryBackoffMS > 5000 {
		return fmt.Errorf("model group %s external_policy.feedback retry_backoff_ms must be between 0 and 5000", group)
	}
	if cfg.MaxRequestBytes < 0 {
		return fmt.Errorf("model group %s has negative external_policy.feedback max_request_bytes", group)
	}
	switch strings.ToLower(strings.TrimSpace(cfg.OnDeliveryFailure)) {
	case "", "log", "ignore":
	default:
		return fmt.Errorf("model group %s external_policy.feedback on_delivery_failure must be log or ignore", group)
	}
	for header := range cfg.Headers {
		if !externalPolicyConfigHeaderAllowed(header) {
			return fmt.Errorf("model group %s external_policy.feedback header %s is not allowed", group, header)
		}
	}
	return nil
}

func validateExternalPolicyVerifierHints(group string, cfg ExternalPolicyVerifierHintsConfig) error {
	if !cfg.Enabled && len(cfg.AllowedKinds) == 0 && cfg.MaxSpecBytes == 0 && cfg.MaxVersionLen == 0 {
		return nil
	}
	if !cfg.Enabled {
		return fmt.Errorf("model group %s configures external_policy.verifier_hints but verifier_hints.enabled is false", group)
	}
	if cfg.MaxSpecBytes < 0 || cfg.MaxSpecBytes > 65536 {
		return fmt.Errorf("model group %s external_policy.verifier_hints max_spec_bytes must be between 0 and 65536", group)
	}
	if cfg.MaxVersionLen < 0 || cfg.MaxVersionLen > 128 {
		return fmt.Errorf("model group %s external_policy.verifier_hints max_version_len must be between 0 and 128", group)
	}
	for _, kind := range cfg.AllowedKinds {
		normalized := strings.ToLower(strings.TrimSpace(kind))
		if !externalPolicyVerifierKindAllowed(normalized) {
			return fmt.Errorf("model group %s external_policy.verifier_hints allowed_kinds contains unsupported or executable kind %q", group, kind)
		}
	}
	return nil
}

func externalPolicyVerifierKindAllowed(kind string) bool {
	switch kind {
	case "none", "exact", "regex", "json_schema":
		return true
	default:
		return false
	}
}

func defaultExternalPolicyFeedbackURL(policyURL string) string {
	u, err := url.Parse(strings.TrimSpace(policyURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	path := strings.TrimSuffix(u.Path, "/")
	if strings.HasSuffix(path, "/route") {
		path = strings.TrimSuffix(path, "/route") + "/feedback"
	} else if path == "" {
		path = "/feedback"
	} else {
		path = path + "/feedback"
	}
	u.Path = path
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

var targetRegionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,63}$`)

func validateTargetRegion(region string) error {
	if region == "" {
		return nil
	}
	if region != strings.TrimSpace(region) || !targetRegionPattern.MatchString(region) {
		return fmt.Errorf("must be a 1-64 character deployment-defined scalar using letters, numbers, '.', '_', ':', '/', or '-'")
	}
	return nil
}

func intelligentRoutingEmpty(cfg IntelligentRoutingConfig) bool {
	return strings.TrimSpace(cfg.Mode) == "" &&
		strings.TrimSpace(cfg.DecisionModel.Provider) == "" &&
		strings.TrimSpace(cfg.DecisionModel.ModelRef) == "" &&
		strings.TrimSpace(cfg.DecisionModel.Dialect) == "" &&
		cfg.TimeoutMS == 0 && cfg.MaxOutputTokens == 0 && cfg.MaxRetries == 0 && cfg.MaxConcurrent == 0 &&
		cfg.MaxDecisionCostUSD == 0 && cfg.ConfidenceThreshold == 0 && strings.TrimSpace(cfg.ContextMode) == "" &&
		strings.TrimSpace(cfg.OnError) == "" && strings.TrimSpace(cfg.SchemaVersion) == ""
}

func validateInputModalities(values []string) error {
	return validateModalitiesForDirection(values, true)
}

func validateModalities(values []string) error {
	return validateModalitiesForDirection(values, false)
}

func validateModalitiesForDirection(values []string, input bool) error {
	allowed := map[string]bool{
		"text":       true,
		"image":      true,
		"video":      true,
		"audio":      true,
		"pdf":        true,
		"file":       true,
		"embeddings": true,
	}
	if input {
		allowed["document"] = true
	}
	seen := map[string]bool{}
	for _, v := range values {
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return fmt.Errorf("contains empty modality")
		}
		if !allowed[trimmed] {
			return fmt.Errorf("contains unsupported modality %q", trimmed)
		}
		if seen[trimmed] {
			return fmt.Errorf("contains duplicate modality %q", trimmed)
		}
		seen[trimmed] = true
	}
	return nil
}

func defaultModalities(values []string) []string {
	if len(values) == 0 {
		return []string{"text"}
	}
	return values
}

func normalizeDialect(d string) string {
	switch strings.ToLower(strings.TrimSpace(d)) {
	case "anthropic":
		return "anthropic"
	case "openai", "openai-chat", "chat":
		return "openai-chat"
	case "openai-responses", "responses":
		return "openai-responses"
	case "replicate":
		return "replicate"
	case "gemini", "gemini-generate-content", "generate-content":
		return "gemini-generate-content"
	default:
		return ""
	}
}

func validateSecurityEvents(cfg SecurityEventStreamConfig) error {
	if !cfg.Enabled {
		if cfg.Version != "" || cfg.Output != "" || cfg.Path != "" || cfg.WebhookURL != "" || len(cfg.WebhookAllowHosts) != 0 || cfg.WebhookSecretEnv != "" {
			return fmt.Errorf("server.security.events settings require enabled: true")
		}
		return nil
	}
	if cfg.Version != "1.4.0" {
		return fmt.Errorf("server.security.events.version must be 1.4.0")
	}
	output := strings.ToLower(strings.TrimSpace(cfg.Output))
	if output != "stdout" && output != "file" {
		return fmt.Errorf("server.security.events.output must be stdout or file")
	}
	if output == "file" && strings.TrimSpace(cfg.Path) == "" {
		return fmt.Errorf("server.security.events.path is required for file output")
	}
	if output == "stdout" && strings.TrimSpace(cfg.Path) != "" {
		return fmt.Errorf("server.security.events.path is only valid with file output")
	}
	if cfg.WebhookURL == "" && cfg.WebhookSecretEnv != "" {
		return fmt.Errorf("server.security.events.webhook_secret_env requires webhook_url")
	}
	if cfg.WebhookURL == "" && len(cfg.WebhookAllowHosts) != 0 {
		return fmt.Errorf("server.security.events.webhook_allow_hosts requires webhook_url")
	}
	if cfg.WebhookURL != "" {
		u, err := url.Parse(cfg.WebhookURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
			return fmt.Errorf("server.security.events.webhook_url must be an https URL without userinfo or fragment")
		}
		if !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(cfg.WebhookSecretEnv) {
			return fmt.Errorf("server.security.events.webhook_secret_env must name an environment variable")
		}
		if len(cfg.WebhookAllowHosts) == 0 {
			return fmt.Errorf("server.security.events.webhook_allow_hosts must allow the webhook host")
		}
		if err := validateSecurityEventWebhookURL(u, cfg.WebhookAllowHosts); err != nil {
			return fmt.Errorf("server.security.events.webhook_url: %w", err)
		}
	}
	return nil
}
