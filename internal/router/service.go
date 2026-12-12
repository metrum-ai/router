// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"container/list"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"math/big"
	"mime"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/metrum-ai/router/internal/buildinfo"
	detect "github.com/metrum-ai/router/internal/security/detect"
	"github.com/metrum-ai/router/internal/tlsacme"
	"github.com/metrum-ai/router/pkg/detector"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

// Production image-URL checks fail closed quickly. Tests raise this in
// service_test.go because the self-hosted runner resolver is often slower
// than 500ms under parallel load.
var defaultImageURLDNSTimeout = 500 * time.Millisecond

// configControlPlaneReloadInterval is the poll interval used by the SQLite
// revision poller when server.config_source.mode is database. PostgreSQL
// deployments use LISTEN/NOTIFY (see StartConfigRevisionNotifier) and do not
// poll.
const configControlPlaneReloadInterval = 2 * time.Second

// defaultImageURLLookup resolves image-URL hostnames for admission checks.
// Tests may replace it without changing egress policy DNS.
var defaultImageURLLookup egressLookupIPFunc = func(ctx context.Context, host string) ([]net.IP, error) {
	return defaultEgressLookupIP(ctx, host)
}

type Service struct {
	handshakes         *tlsHandshakes
	identifiers        IdentifierTransform
	cfg                *Config
	mux                *http.ServeMux
	httpClient         *http.Client
	externalPolicies   map[string]*externalPolicyStrategy
	imageURLLookup     egressLookupIPFunc
	imageURLDNSTimeout time.Duration
	callerAuth         *callerAuthState
	cacheSaltKey       []byte
	tokenExchange      *tokenExchangeRuntime
	adminBasic         map[string]adminBasicRuntime
	adminAPIKeys       map[string]*adminAPIKeyRuntime
	adminOIDC          *adminOIDCRuntime
	adminSession       *adminSessionStore
	authorizer         *authorizer // immutable bootstrap fallback
	authorizerSnapshot atomic.Pointer[authorizer]
	machineGeneration  atomic.Pointer[adminMachineGeneration]
	// #815 API-issued admin keys live in the authoritative control-plane DB.
	adminKeys                    *adminKeyStore
	adminClients                 *adminClientStore
	adminKeyCfgMaxLifetime       time.Duration
	adminKeyCfgDefaultOverlap    time.Duration
	adminKeyCfgDefaultOverlapSet bool
	adminKeyCfgMaxOverlap        time.Duration
	// machinePublicationMu is the ONLY lock in the machine-plane publication
	// path. Every publisher (startup, policy synchronization, configuration
	// reload, CA reload) prepares and installs its replacement while holding it,
	// so a generation is always built from the inputs published at that moment
	// and an older publication can never follow a newer one. Requests never take
	// it: they capture the published generation exactly once.
	machinePublicationMu     sync.Mutex
	machineCAHooks           []adminMachineCAHook
	machineGenerationBuilder func(*Config, *authorizer) (*adminMachineGeneration, error)
	policyFreshness          *policyFreshnessState
	authorizationAudit       authorizationDecisionAudit
	quota                    *quotaStore
	mcpAuditKey              [32]byte
	cache                    *responseCache
	logger                   *requestLogger
	usage                    *usageStore
	migrationStatusFn        func() (MigrationStatus, error)
	metrics                  *metricsStore
	lineBufferBudget         *lineBufferBudget
	// Admin-plane state: its own metrics registry, the audit/observation sinks, the
	// Idempotency-Key store and the freshness source. They are separate from the serving path.
	adminMetricsStore    *adminMetricsStore
	adminMetricsOnce     sync.Once
	adminFreshnessSource AdminFreshnessSource
	adminAuditSink       func(AdminAuditEvent)
	// adminAuthorizeFn is the authorization seam the admin listener installs; the reports
	// surface uses it so its per-domain decisions carry the request context.
	adminAuthorizeFn       func(context.Context, Principal, string, string, string) error
	adminIdempotency       atomic.Value
	trafficShape           *trafficShapeManager
	bridgeSessions         *bridgeSessionBackends
	observations           *dynamicObservationStore
	toolReliability        *toolReliabilityStore
	toolFirewall           *toolFirewallRuntime
	toolApprovals          *toolApprovalRuntime
	affinity               *dynamicAffinityStore
	responsesAffinity      *responsesAffinities
	detectorDispatcher     *detect.Dispatcher
	detectors              []detectorRuntime
	detectorMu             sync.RWMutex
	detectorDropped        atomic.Uint64
	detectorInvalidDropped atomic.Uint64
	detectorMetricsEnabled atomic.Bool
	securityEventStream    *securityEventStream
	detectorResultConsumer func(detect.Result)
	honeytokenEventMu      sync.Mutex
	honeytokenEventLast    map[string]honeytokenEventEntry
	honeytokenEventLRU     *list.List
	honeytokenEventDrops   atomic.Uint64
	shaping                *upstreamShapeManager
	providerSpend          *providerSpendBreaker
	hierarchyPolicy        atomic.Pointer[hierarchyPolicyRuntime]
	contentCaptureKeys     contentCaptureKeyResolver
	reportCursor           [32]byte
	tlsManager             *tlsacme.Manager
	configControlPlane     *gorm.DB
	configSnapshot         *ConfigSnapshot
	configDBCloser         func() error
	configRuntimeLock      *os.File
	configPostgresUnlock   func() error
	// adminAuditJanitorStop stops the retention purge jobs at shutdown, and
	// adminAuditJanitorDone reports when each janitor goroutine has exited.
	adminAuditJanitorStop           chan struct{}
	adminAuditJanitorDone           []<-chan struct{}
	adminCredentialAuditFlushMu     sync.Mutex
	adminCredentialAuditFlushStop   chan struct{}
	adminCredentialAuditFlushDone   chan struct{}
	adminCredentialAuditReplicaIDMu sync.Mutex
	adminCredentialAuditReplicaID   string
	adminClientMonitorStop          chan struct{}
	adminClientMonitorDone          chan struct{}
	configReloadStop                func()
	configNotifyStop                func()
	autoContainmentStop             func()
	autoContainmentMu               sync.Mutex
	policySyncStop                  func()
	policyNotifyStop                func()
	providerUsageStop               func()
	configInstanceID                string
	configLoaded                    atomic.Value // configLoadedState
	shadows                         *shadowRuntime
	// provenance binds opaque provider reasoning history to its origin (#622).
	// It is off unless configured, and off changes no behaviour.
	provenance reasoningProvenanceBinding

	// Admin listener state (#809). adminMux is the admin listener's route
	// registry; it is nil unless admin.enabled is true, so the serving surface
	// is unchanged by default. adminCASource is the client-CA source from #814,
	// installed before the plane starts so the handshake verifies against the
	// current trust snapshot, and adminAuthenticate is the machine auth chain.
	adminMux          *AdminMux
	adminCASourceMu   sync.Mutex
	adminCASource     AdminClientCASource
	adminAuthMu       sync.Mutex
	adminAuthenticate Authenticator
	projectBudgets    *projectBudgetManager
}

// configLoadedState records which control-plane revision this replica
// currently serves, surfaced by GET /admin/config/status (#395).
type configLoadedState struct {
	Revision int64
	SetID    string
	At       time.Time
}

type adminBasicRuntime struct {
	username    string
	hash        []byte
	subject     string
	domain      string
	permissions map[string]bool
}

type decision struct {
	Target                Target
	Fallbacks             []Target
	ShadowRecommended     *Target
	ClassLabel            *string
	Strategy              string
	GroupName             string
	TargetIndex           int
	DecisionTrace         string
	ToolReliabilitySource string
	RoutingSignals        []routingSignalLogRecord
	DynamicScoreTerms     []dynamicScoreTermLogRecord
	PolicyExecutions      []policyExecutionLogRecord
	ConversationKey       string
	AffinityKey           string
	AffinityConfig        DynamicScoreAffinityConfig
}

type routingEligibilityError struct {
	Model              string
	Dialect            string
	Requirements       []string
	ContractPresent    bool
	ContractReason     string
	CapabilityMismatch bool
	MismatchCode       string
	MismatchParam      string
	ErrorCode          string
	StatusCode         int
}

func (e routingEligibilityError) Error() string {
	return fmt.Sprintf("no eligible targets for model group %q", e.Model)
}

type requestContext struct {
	s           *Service
	id          string
	start       time.Time
	correlation requestTraceContext
	// receiveAt is the router receive clock used for router-added latency
	// (receive to outbound WroteRequest). Prefer this over start when deriving
	// issue #159 router-added latency from request_trace_events.
	receiveAt              time.Time
	ctx                    context.Context
	caller                 *callerRuntime
	mission                *missionTokenClaims
	missionAdmitted        bool
	missionSettled         bool
	missionReservedTokens  int
	missionReservedSpend   float64
	dialect                string
	client                 string
	clientIP               clientIPInfo
	method                 string
	pathTemplate           string
	rec                    logRecord
	bridgeSessionHeaders   map[string]string
	via                    []string
	securityRecorded       bool
	securityReason         string
	secretStreamDLP        *secretStreamDLP
	pacedUpstreamStream    bool
	maxSSELineBytes        int
	lineBufferBudget       *lineBufferBudget
	chatStreamIncludeUsage bool
	streamToolCallHold     *streamToolCallHold
	detectorTinyRequest    bool
	traceSeq               int
	// wrapStreamFrame binds opaque reasoning values in streamed frames (#622).
	wrapStreamFrame func([]byte) []byte
	// provenanceStats accumulates bounded value-free provenance diagnostics.
	provenanceStats      reasoningProvenanceStats
	sanitizeTraceMessage func(string, string) string
	conversationKey      string
	// modelIdentity is server.responses.model_identity captured at request
	// start; see publicModel.
	modelIdentity string
	// affinity is set only when owner-bound stored Responses affinity is
	// enabled for the requested group (#533). It never changes bytes otherwise.
	affinity *responsesAffinityRequest
	// affinityCapture stores the upstream id before it is exposed to the
	// caller; it is nil unless affinity storage is in effect for this request.
	affinityCapture func(upstreamID string) error
	// affinityTerminal records the final lifecycle state of a streamed stored
	// response, once its id has been captured.
	affinityTerminal func(state string)
	detectorSegments []detector.Segment
}

type upstreamError struct {
	Class                   string
	Message                 string
	StatusCode              int
	Retryable               bool
	Fallbackable            bool
	TimedOut                bool
	Canceled                bool
	Committed               bool
	PartialUsage            *Usage
	PartialText             string
	ResponseLen             int64
	RetryAfter              time.Duration
	TrustedRouterRateLimit  bool
	TrustedRetryAfterHeader string
	Details                 []upstreamErrorDetailLogRecord
	Err                     error
}

func (e upstreamError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return e.Class
}

func (e upstreamError) Unwrap() error {
	return e.Err
}

// New builds a Service from cfg. Initialization errors are redacted so the
// resolved value of any *_env secret, literal credential or expanded env
// reference in cfg never appears in the returned error text.
func New(cfg *Config) (*Service, error) {
	svc, err := newService(cfg)
	if err != nil {
		redactor := newSecretRedactor()
		redactor.addConfig(cfg)
		return nil, redactConfigError(err, redactor)
	}
	return svc, nil
}

func newService(cfg *Config) (*Service, error) {
	return newServiceWithUsageStore(cfg, newUsageStore)
}

// newServiceWithUsageStore permits isolated test fixtures to provide a store;
// production always uses newUsageStore and its full startup validation.
func newServiceWithUsageStore(cfg *Config, openUsageStore func(UsageDBConfig) (*usageStore, error)) (*Service, error) {
	cfg.setDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	cacheSaltKey, err := resolveCacheSaltKey(cfg.Server.Cache, os.LookupEnv)
	if err != nil {
		return nil, err
	}
	reliabilitySeed, err := loadCompatibilityToolReliabilitySeed()
	if err != nil {
		return nil, fmt.Errorf("load compatibility tool reliability seed: %w", err)
	}
	tlsManager, err := NewListenerTLSManager(cfg.Server.TLS.ListenerTLSConfig, tlsacme.ListenerServing, "server.tls")
	if err != nil {
		return nil, err
	}
	if cfg.Eligibility.implicitEnabled() {
		for group, model := range cfg.Models {
			for _, target := range model.Targets {
				dialects := target.RequestShapeSupport.SupportedInboundDialects
				relies := len(dialects) == 0 || ((!strings.EqualFold(strings.TrimSpace(target.RequestShapeSupport.ValidationStatus), "passed")) && (stringSliceContainsNormalizedDialect(dialects, "openai-chat") || stringSliceContainsNormalizedDialect(dialects, "openai-responses")))
				if normalizeDialect(targetDialect(cfg.Provider[target.Provider], target)) == "anthropic" && relies {
					log.Printf("WARNING: target %s/%s/%s relies on eligibility.implicit_openai_to_anthropic; default flips to false next minor", group, target.Provider, target.Model)
				}
			}
		}
	}
	identifiers, err := newIdentifierTransform(cfg.Server.Identifiers)
	if err != nil {
		return nil, err
	}
	if cfg.Server.Identifiers.passthrough() {
		log.Print("WARNING: identifier passthrough enabled; upstream identifiers are exposed")
	}
	contentCaptureKeys := contentCaptureKeyResolver(envContentCaptureKeyResolver{})
	if cfg.contentCaptureEnabled() {
		if _, err := contentCaptureKeys.ResolveContentCaptureKey(configuredContentCaptureLocalKeyID(cfg)); err != nil {
			return nil, fmt.Errorf("initialize content capture encryption: %w", err)
		}
	}
	quota, err := newQuotaStore(cfg.StatePath, cfg)
	if err != nil {
		return nil, err
	}
	logger, err := newRequestLogger(cfg.Server.Logging.Path)
	if err != nil {
		return nil, err
	}
	usage, err := openUsageStore(cfg.Server.UsageDB)
	if err != nil {
		_ = quota.Close()
		_ = logger.Close()
		return nil, err
	}
	bridgeSessions, err := newBridgeSessionBackends(context.Background(), cfg)
	if err != nil {
		_ = quota.Close()
		_ = logger.Close()
		_ = usage.Close()
		return nil, err
	}
	provenance, err := newReasoningProvenanceBinding(cfg.Server.ReasoningProvenance, os.Getenv)
	if err != nil {
		_ = quota.Close()
		_ = logger.Close()
		_ = usage.Close()
		return nil, err
	}
	responsesAffinity, err := newResponsesAffinities(cfg.Server.ResponsesAffinity, usage, os.Getenv)
	if err != nil {
		_ = quota.Close()
		_ = logger.Close()
		_ = usage.Close()
		return nil, err
	}
	handshakes := &tlsHandshakes{}
	httpClient := newUpstreamHTTPClient(cfg.Server.Upstream)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	if cfg.Server.Upstream.TLS.PostQuantum == "required" {
		tlsacme.RequirePostQuantum(transport.TLSClientConfig)
	}
	observeUpstreamTLS(transport.TLSClientConfig, handshakes)
	httpClient.Transport = &providerTLSTransport{Transport: transport, required: cfg.Server.Upstream.TLS.PostQuantum == "required"}
	identityClient := newUpstreamHTTPClient(cfg.Server.Upstream)
	tokenExchange, err := newTokenExchangeRuntime(cfg.Security.TokenExchange, nil, os.LookupEnv, identityClient)
	if err != nil {
		httpClient.CloseIdleConnections()
		_ = quota.Close()
		_ = logger.Close()
		_ = usage.Close()
		bridgeSessions.Close()
		return nil, err
	}
	if tokenExchange != nil {
		tokenExchange.quota = quota
	}
	s := &Service{
		identifiers:        identifiers,
		cfg:                cfg,
		mux:                http.NewServeMux(),
		httpClient:         httpClient,
		handshakes:         handshakes,
		externalPolicies:   map[string]*externalPolicyStrategy{},
		imageURLLookup:     defaultImageURLLookup,
		imageURLDNSTimeout: defaultImageURLDNSTimeout,
		callerAuth:         newCallerAuthState(),
		cacheSaltKey:       cacheSaltKey,
		tokenExchange:      tokenExchange,
		adminBasic:         map[string]adminBasicRuntime{},
		adminSession:       newAdminSessionStore(cfg.Server.AdminAuth.Sessions),
		quota:              quota,
		cache:              newCache(cfg.Server.Cache),
		logger:             logger,
		usage:              usage,
		metrics:            newMetricsStore(),
		trafficShape:       newTrafficShapeManager(),
		bridgeSessions:     bridgeSessions,
		observations:       newDynamicObservationStore(),
		toolReliability:    newToolReliabilityStore(reliabilitySeed.Targets...),
		toolFirewall:       newToolFirewallRuntime(cfg.Server.ToolFirewall),
		toolApprovals:      newToolApprovalRuntime(cfg.Server.ToolFirewall.MaxPendingApprovals),
		affinity:           newDynamicAffinityStore(),
		shaping:            newUpstreamShapeManager(),
		providerSpend:      newProviderSpendBreaker(),
		projectBudgets:     newProjectBudgetManager(),
		contentCaptureKeys: contentCaptureKeys,
		configSnapshot:     NewConfigSnapshot(),
		configInstanceID:   newConfigAdminInstanceID(),
		shadows:            newShadowRuntime(),
		provenance:         provenance,
		responsesAffinity:  responsesAffinity,
		tlsManager:         tlsManager,
	}
	if !hierarchyChildConfigEmpty(cfg.Server.Hierarchy.Child) {
		hierarchyPolicy, hierarchyErr := newHierarchyPolicyRuntime(cfg.Server.Hierarchy.Child)
		if hierarchyErr != nil {
			_ = quota.Close()
			_ = logger.Close()
			_ = usage.Close()
			bridgeSessions.Close()
			return nil, hierarchyErr
		}
		s.hierarchyPolicy.Store(hierarchyPolicy)
	}
	s.configSnapshot.Store(cfg)
	s.lineBufferBudget = newLineBufferBudget(int64(cfg.Server.Streaming.MaxInflightLineBytes), s.metrics)
	s.policyFreshness = newPolicyFreshnessState(defaultPolicyMaxStaleness)
	s.providerSpend.emit = s.recordProviderSpendEvent
	// The operator's configured window applies at CONSTRUCTION, before the first
	// control-plane reload: a file-config deployment, or any process that has not
	// reloaded yet, must not silently run with the default.
	if err := s.applyAdminPolicyFreshness(cfg); err != nil {
		_ = quota.Close()
		_ = logger.Close()
		_ = usage.Close()
		bridgeSessions.Close()
		return nil, fmt.Errorf("admin policy freshness: %w", err)
	}
	if err := s.initConfigControlPlane(); err != nil {
		_ = quota.Close()
		_ = logger.Close()
		_ = usage.Close()
		bridgeSessions.Close()
		return nil, err
	}
	if _, err := rand.Read(s.reportCursor[:]); err != nil {
		_ = quota.Close()
		_ = logger.Close()
		_ = usage.Close()
		bridgeSessions.Close()
		return nil, fmt.Errorf("generate admin report cursor key: %w", err)
	}
	if _, err := rand.Read(s.mcpAuditKey[:]); err != nil {
		s.Close()
		return nil, fmt.Errorf("generate MCP audit key: %w", err)
	}
	s.adminAPIKeys = buildAdminAPIKeyRuntimes(cfg, os.LookupEnv)
	s.authorizer, err = newAuthorizer(cfg.Server.AdminAuth.Authorization, quota.callers, usage, cfg.Server.AdminAuth)
	if err != nil {
		_ = quota.Close()
		_ = logger.Close()
		_ = usage.Close()
		bridgeSessions.Close()
		return nil, err
	}
	// The factory needs the bootstrap authorizer, so it is installed here; the
	// control plane is opened earlier but its workers only run after this point.
	if err := s.initAdminKeys(); err != nil {
		s.Close()
		return nil, err
	}
	if err := s.initAdminClients(); err != nil {
		s.Close()
		return nil, err
	}
	if err := s.initAdminMachineRuntime(); err != nil {
		s.Close()
		return nil, err
	}
	if cfg.Server.AdminAuth.OIDC.Enabled {
		s.adminOIDC, err = newAdminOIDCRuntime(context.Background(), cfg.Server.AdminAuth.OIDC, identityClient)
		if err != nil {
			_ = quota.Close()
			_ = logger.Close()
			_ = usage.Close()
			bridgeSessions.Close()
			return nil, err
		}
	}
	s.loadExternalPolicies()
	if err := s.initDetectors(); err != nil {
		s.Close()
		return nil, err
	}
	if err := s.configureAutomaticContainment(context.Background()); err != nil {
		s.Close()
		return nil, err
	}
	revokedCallerTokens, err := loadRevokedCallerTokenHashes(s.configControlPlane)
	if err != nil {
		s.Close()
		return nil, fmt.Errorf("load revoked caller tokens: %w", err)
	}
	s.callerAuth.rebuild(callerRuntimesInConfigOrder(cfg, quota.callers), revokedCallerTokens)
	for _, user := range cfg.Server.AdminAuth.Basic.Users {
		subject := strings.TrimSpace(user.Subject)
		if subject == "" {
			subject = "basic:" + strings.TrimSpace(user.Username)
		}
		hash := strings.TrimSpace(os.Getenv(strings.TrimSpace(user.PasswordHashEnv)))
		perms := map[string]bool{}
		for _, permission := range user.Permissions {
			perms[strings.TrimSpace(permission)] = true
		}
		s.adminBasic[strings.TrimSpace(user.Username)] = adminBasicRuntime{
			username:    strings.TrimSpace(user.Username),
			hash:        []byte(hash),
			subject:     subject,
			domain:      strings.TrimSpace(user.Domain),
			permissions: perms,
		}
	}
	if s.usage != nil && s.usage.db != nil {
		stop, err := s.startPolicySynchronization(context.Background(), defaultPolicyPollInterval)
		if err != nil {
			s.Close()
			return nil, err
		}
		s.policySyncStop = stop
		if cfg.Server.AdminAuth.Authorization.Enabled && strings.EqualFold(strings.TrimSpace(cfg.Server.AdminAuth.Authorization.Source), "db") {
			notifyCtx, cancelNotify := context.WithCancel(context.Background())
			stopNotify, err := StartConfigRevisionNotifier(notifyCtx, s.usage.db, policyNotificationScope, func() { _ = s.syncPolicyAuthorization(notifyCtx) })
			if err != nil {
				cancelNotify()
				log.Printf("admin policy notifier unavailable; authoritative polling remains enabled")
			} else {
				s.policyNotifyStop = func() { cancelNotify(); stopNotify() }
			}
		}
	}
	// The initial machine generation is published only AFTER the first
	// authoritative policy synchronization above: the first admin request must
	// never authenticate against a generation pinned to authority that the
	// deployment's policy already superseded. File-mode deployments have no
	// synchronization, so this publishes the bootstrap generation directly.
	if err := s.startAdminMachineGeneration(); err != nil {
		s.Close()
		return nil, err
	}
	if cfg.Server.Security.Events.Enabled {
		stream, err := newSecurityEventStream(cfg.Server.Security.Events, os.Getenv)
		if err != nil {
			s.Close()
			return nil, err
		}
		s.securityEventStream = stream
	}
	s.routes()
	s.registerAdminReportsContainmentRoute()
	s.initAdminPlane()
	// Admin v1 is mounted only after machine auth has been initialized. A
	// listener with no configured authenticator remains health-only and fails
	// closed instead of making otherwise valid non-admin service configs fail
	// during construction.
	if s.adminPlaneEnabled() && s.AdminAuthenticator() != nil {
		var mountErr error
		s.RegisterAdminRoutes(func(m *AdminMux) {
			mountErr = s.MountAdminV1(m, s.AdminAuthenticator(), s.Authorize)
		})
		if mountErr != nil {
			s.Close()
			return nil, fmt.Errorf("mount admin v1: %w", mountErr)
		}
	}
	// Admin audit retention runs once per database that holds admin audit tables, and stops
	// with the service.
	s.StartAdminAuditJanitors()
	if cfg.Server.ProviderUsageReconciliation.Enabled {
		s.startProviderUsageReconciliation()
	}
	return s, nil
}

func newUpstreamHTTPClient(cfg UpstreamConfig) *http.Client {
	return &http.Client{
		Timeout: time.Duration(cfg.TimeoutMS) * time.Millisecond,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (s *Service) Handler() http.Handler {
	// Event streams get a progress deadline instead of the server's absolute
	// write deadline; unary responses are untouched (#759).
	var h http.Handler = s.withStreamProgressDeadline(s.mux)
	h = s.withMissionTokenRouteAllowList(h)
	return h
}

// TLSManager returns the serving listener's TLS manager, or nil when
// server.tls is off (the v4.7 behaviour). The caller runs EnsureCertificate
// before binding and Run for renewals, and sets srv.TLSConfig from TLSConfig.
func (s *Service) TLSManager() *tlsacme.Manager {
	if s == nil {
		return nil
	}
	return s.tlsManager
}

func (s *Service) Close() {
	if s.httpClient != nil {
		s.httpClient.CloseIdleConnections()
	}
	s.closeAdminCredentialAuditCounters()
	if s.adminClientMonitorStop != nil {
		close(s.adminClientMonitorStop)
		s.adminClientMonitorStop = nil
		if s.adminClientMonitorDone != nil {
			<-s.adminClientMonitorDone
		}
	}
	if s.providerUsageStop != nil {
		s.providerUsageStop()
		s.providerUsageStop = nil
	}
	if s.securityEventStream != nil {
		s.securityEventStream.close()
	}
	if s.adminAuditJanitorStop != nil {
		close(s.adminAuditJanitorStop)
		s.adminAuditJanitorStop = nil
	}
	if s.configNotifyStop != nil {
		s.configNotifyStop()
		s.configNotifyStop = nil
	}
	if s.configReloadStop != nil {
		s.configReloadStop()
		s.configReloadStop = nil
	}
	s.stopAutomaticContainment()
	if s.policyNotifyStop != nil {
		s.policyNotifyStop()
		s.policyNotifyStop = nil
	}
	if s.policySyncStop != nil {
		s.policySyncStop()
		s.policySyncStop = nil
	}
	s.detectorMu.Lock()
	detectorDispatcher := s.detectorDispatcher
	s.detectorDispatcher = nil
	s.detectors = nil
	s.detectorMu.Unlock()
	if detectorDispatcher != nil {
		detectorDispatcher.Close()
	}
	_ = s.quota.Close()
	_ = s.logger.Close()
	if err := s.usage.Close(); err != nil {
		log.Printf("usage writer shutdown did not complete cleanly (see usage_write_dropped_total)")
	}
	s.bridgeSessions.Close()
	for _, policy := range s.externalPolicies {
		policy.Close()
	}
	if s.configDBCloser != nil {
		_ = s.configDBCloser()
	}
	if s.configRuntimeLock != nil {
		_ = s.configRuntimeLock.Close()
	}
	if s.configPostgresUnlock != nil {
		_ = s.configPostgresUnlock()
	}
}

func (s *Service) initConfigControlPlane() error {
	if s == nil || s.cfg == nil {
		return nil
	}
	mode := strings.ToLower(strings.TrimSpace(s.cfg.Server.ConfigSource.Mode))
	if mode != "database" {
		return nil
	}
	dbCfg, err := ResolveConfigSourceDB(s.cfg.Server.ConfigSource)
	if err != nil {
		return err
	}
	var runtimeLock *os.File
	if usageDBUsesSQLite(dbCfg) {
		runtimeLock, err = AcquireUsageRuntimeLock(dbCfg.Path, false)
		if err != nil {
			return fmt.Errorf("lock config control-plane database: %w", err)
		}
	}
	db, closer, err := OpenConfigControlPlaneDB(dbCfg)
	if err != nil {
		if runtimeLock != nil {
			_ = runtimeLock.Close()
		}
		return fmt.Errorf("open config control-plane database: %w", err)
	}
	var pgUnlock func() error
	if !usageDBUsesSQLite(dbCfg) {
		pgUnlock, err = AcquirePostgresConfigRuntimeLock(db, true)
		if err != nil {
			_ = closer()
			return fmt.Errorf("lock config control-plane database: %w", err)
		}
	}
	var usageDB *gorm.DB
	if s.usage != nil {
		usageDB = s.usage.db
	}
	if err := consumeOfflineConfigMaintenance(db, usageDB); err != nil {
		_ = closer()
		if runtimeLock != nil {
			_ = runtimeLock.Close()
		}
		if pgUnlock != nil {
			_ = pgUnlock()
		}
		return fmt.Errorf("audit offline config operations: %w", err)
	}
	s.configControlPlane = db
	s.configDBCloser = closer
	s.configRuntimeLock = runtimeLock
	s.configPostgresUnlock = pgUnlock
	scope := strings.TrimSpace(s.cfg.Server.ConfigSource.RuntimeScope)
	if scope != "" {
		reload := func() {
			if err := s.reloadActiveConfigFromDB(); err != nil {
				// Never log the underlying error: Validate/Load paths can
				// include env-backed credential identifiers.
				log.Printf("config control-plane reload failed for scope %q", scope)
			}
		}
		stop, err := StartConfigRevisionPoller(context.Background(), db, scope, configControlPlaneReloadInterval, reload)
		if err != nil {
			return fmt.Errorf("start config control-plane revision poller: %w", err)
		}
		s.configReloadStop = stop
		stopNotify, err := StartConfigRevisionNotifier(context.Background(), db, scope, reload)
		if err != nil {
			// The notifier is an optimization: LISTEN/NOTIFY converges
			// replicas in about a second, but a listener failure must not
			// stop startup — the poller above remains the fallback (#411).
			log.Printf("config control-plane notifier unavailable for scope %q; polling remains the refresh path", scope)
		} else {
			s.configNotifyStop = stopNotify
		}
		// The bootstrap already loaded the active document; record which
		// revision this replica is serving for the status endpoint, and load
		// any active shadow runs.
		s.recordLoadedConfigRevision()
		s.loadShadowRunsFromDB()
	}
	return nil
}

// reloadActiveConfigFromDB reloads the active canonical configuration from
// the control-plane database and rebuilds the in-memory state used by the
// service. The ConfigSource block is preserved so runtime refresh keeps the
// same database coordinates without requiring them inside the document.
// Caller runtimes are rebuilt from the new configuration while preserving
// quota state for caller IDs that survive the reload. The authorizer is
// rebuilt so admin policies reflect the new caller directory. Returns an
// error when the active canonical document cannot be loaded or validated; in
// that case the existing in-memory state is left unchanged.
func (s *Service) reloadActiveConfigFromDB() error {
	if s == nil {
		return nil
	}
	if s.configControlPlane == nil {
		return nil
	}
	if s.usage != nil {
		s.usage.policyMutationMu.Lock()
		defer s.usage.policyMutationMu.Unlock()
	}
	if s.cfg == nil {
		return fmt.Errorf("reload active config: service has no current configuration")
	}
	previousSecurityEvents := s.cfg.Server.Security.Events
	scope := strings.TrimSpace(s.cfg.Server.ConfigSource.RuntimeScope)
	if scope == "" {
		return fmt.Errorf("reload active config: runtime scope is required")
	}
	newCfg, err := LoadActiveCanonicalConfig(s.configControlPlane, scope)
	if err != nil {
		return fmt.Errorf("reload active config: %w", err)
	}
	// Preserve the bootstrap config_source block so runtime refresh keeps the
	// same database coordinates without requiring them inside the document.
	newCfg.Server.ConfigSource = s.cfg.Server.ConfigSource
	newCfg.inheritBootstrapPaths(s.cfg)
	if err := newCfg.Validate(); err != nil {
		return fmt.Errorf("reload active config: validate: %w", err)
	}
	revokedCallerTokens, err := loadRevokedCallerTokenHashes(s.configControlPlane)
	if err != nil {
		return fmt.Errorf("reload active config: load revoked caller tokens: %w", err)
	}
	// Rebuild quota caller runtimes before swapping the config so any
	// validation failure leaves the existing state untouched.
	if s.quota == nil {
		return fmt.Errorf("reload active config: quota store is required")
	}
	// Prepare callers detached so any later failure leaves the live directory
	// and persistent accounting untouched.
	preparedCallers, err := prepareQuotaCallers(newCfg)
	if err != nil {
		return fmt.Errorf("reload active config: rebuild callers: %w", err)
	}
	// The authoritative policy snapshot is PREPARED here, not published. The
	// singleton read, the authorizer build and everything the reload derives from
	// them happen before anything becomes visible, so a rejection at any point
	// below leaves the published authorizer, credential generation, caller
	// directory and configuration exactly as they were. The reload never stores an
	// authorizer of its own: the one publisher below installs this snapshot, which
	// is also the only place the machine authorizer can be replaced.
	preparedPolicy, err := s.preparePolicyAuthorizationLocked(context.Background(), newCfg, preparedCallers)
	if err != nil {
		return fmt.Errorf("reload active config: synchronized authorizer: %w", err)
	}
	if preparedPolicy == nil || preparedPolicy.authorizer == nil {
		return fmt.Errorf("reload active config: synchronized authorizer: %w", ErrAuthorizationUnavailable)
	}
	// The cross-store reverse guard runs INSIDE the publication, against the
	// candidate machine generation: it must answer for the administrators this
	// reload would actually install, not for the ones still published (a reload
	// that removes the last admin key or mTLS/oauth mapping otherwise passes
	// because the old generation still has it). The guard only applies when the
	// reloaded configuration uses the authoritative policy store: static/SQLite
	// authority has no policy plane to lock out, and refusing those reloads would
	// break unrelated control-plane work.
	guardPolicy := preparedPolicy.authoritative && s.usage != nil && s.usage.db != nil
	// Resolve the reload's own freshness window before publication: it is a
	// configuration error, and a configuration error must not follow a partial
	// publication.
	maxStaleness, err := adminPolicyMaxStaleness(newCfg.Server.AdminAuth.Authorization)
	if err != nil {
		return fmt.Errorf("reload active config: freshness: %w", err)
	}
	newAdminKeys := buildAdminAPIKeyRuntimes(newCfg, os.LookupEnv)
	var newHierarchyPolicy *hierarchyPolicyRuntime
	if !hierarchyChildConfigEmpty(newCfg.Server.Hierarchy.Child) {
		newHierarchyPolicy, err = newHierarchyPolicyRuntime(newCfg.Server.Hierarchy.Child)
		if err != nil {
			return fmt.Errorf("reload active config: hierarchy policy: %w", err)
		}
	}
	// ONE publication installs the whole reload or none of it: the synchronized
	// authorizer and its freshness acknowledgement, the prepared caller
	// directory, the serving-port key catalogue, the configuration, and the
	// machine generation prepared exactly once from that authorizer and
	// configuration. Preparation runs inside the publication lock, so the
	// generation is built from the configuration being published and cannot be
	// built from a superseded one. A preparation failure publishes nothing; the
	// commit after it cannot fail.
	if err := s.publishMachinePlane(func(machinePlaneSnapshot) (*machinePlanePublication, error) {
		generation, prepErr := s.prepareAdminMachineConfigGeneration(newCfg, preparedPolicy.authorizer)
		if prepErr != nil {
			return nil, fmt.Errorf("reload active config: prepare machine generation: %w", prepErr)
		}
		if guardPolicy {
			// The inventory of the CANDIDATE: the generation this publication is
			// about to install, or - when the reloaded configuration has no machine
			// plane - the configured machine credentials of the candidate document.
			// Using the published generation here would let a reload remove the last
			// administrator, because the old generation still has it.
			var inventory policyAdminInventory = configuredPolicyAdminInventory{}
			if generation != nil {
				inventory = generationInventory{generation: generation}
			}
			if guardErr := s.guardPolicyAdministrationLockoutAgainst(s.policyAuthorizerView(preparedPolicy.authorizer), newCfg, inventory); guardErr != nil {
				if metrics := s.adminMetrics(); metrics != nil {
					metrics.RecordPolicyGuardRefusal()
				}
				log.Printf("config control-plane reload refused for scope %q: policy administrator lockout guard", scope)
				return nil, guardErr
			}
		}
		return &machinePlanePublication{
			Generation:         generation,
			Authorizer:         preparedPolicy.authorizer,
			Config:             newCfg,
			Callers:            preparedCallers,
			RevokedTokens:      revokedCallerTokens,
			APIKeys:            newAdminKeys,
			MaxStaleness:       maxStaleness,
			Policy:             preparedPolicy.observation,
			HierarchyPolicy:    newHierarchyPolicy,
			SetHierarchyPolicy: true,
		}, nil
	}); err != nil {
		return fmt.Errorf("reload active config: publish machine plane: %w", err)
	}
	s.recordLoadedConfigRevision()
	s.loadShadowRunsFromDB()
	if err := s.replaceDetectorConfig(newCfg.Server.Detectors); err != nil {
		return fmt.Errorf("reload active config: rebuild detectors: %w", err)
	}
	if err := s.configureAutomaticContainment(context.Background()); err != nil {
		return fmt.Errorf("reload active config: configure automatic containment: %w", err)
	}
	if !sameSecurityEventConfig(previousSecurityEvents, newCfg.Server.Security.Events) {
		log.Printf("config control-plane reload: server.security.events changed; restart required for security event stream settings to take effect")
	}
	if adminListenerSettingsDiffer(s.cfg.Admin, newCfg.Admin) {
		// The admin listener binds once; a reload cannot rebind it. Say so
		// instead of leaving a half-applied control plane.
		log.Printf("config control-plane reload: admin listener settings changed; restart required for admin.listen, admin.tls and admin.limits to take effect")
	}
	log.Printf("config control-plane reload applied: scope=%q callers=%d", scope, len(newCfg.Callers))
	return nil
}

// usageDBHandle exposes the usage store handle for admin read paths (shadow
// comparison baseline). Nil when the usage store is disabled.
func (s *Service) usageDBHandle() *gorm.DB {
	if s == nil || s.usage == nil {
		return nil
	}
	return s.usage.db
}

// newConfigAdminInstanceID returns a random non-secret replica identifier for
// the Admin API status surface.
func newConfigAdminInstanceID() string {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return "unknown"
	}
	return "replica-" + hex.EncodeToString(raw)
}

// recordLoadedConfigRevision stores the revision this replica serves after a
// successful load or reload. Read failures leave the previous state.
func (s *Service) recordLoadedConfigRevision() {
	if s == nil || s.configControlPlane == nil {
		return
	}
	scope := strings.TrimSpace(s.cfg.Server.ConfigSource.RuntimeScope)
	revision, err := currentRevisionForScope(s.configControlPlane, scope)
	if err != nil {
		return
	}
	var rows []configControlPlaneRuntimeRow
	if err := s.configControlPlane.Where("runtime_scope = ?", scope).Limit(1).Find(&rows).Error; err != nil || len(rows) != 1 {
		return
	}
	s.configLoaded.Store(configLoadedState{Revision: revision, SetID: rows[0].ActiveSetID, At: time.Now().UTC()})
}

// loadedConfigRevision reports the revision this replica currently serves.
func (s *Service) loadedConfigRevision() (int64, string, time.Time) {
	if s == nil {
		return 0, "", time.Time{}
	}
	if state, ok := s.configLoaded.Load().(configLoadedState); ok {
		return state.Revision, state.SetID, state.At
	}
	return 0, "", time.Time{}
}

func (s *Service) routes() {
	// The handler reads the atomically published config so database reloads can
	// enable or disable the MCP endpoint without a serving restart.
	s.mux.HandleFunc("POST /mcp", s.handleMCP)
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, healthPayload(true, ""))
	})
	s.mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.cfg.Validate(); err != nil || !s.identifiersAvailable() {
			// Never echo Validate() text: it can include caller IDs, paths, and other config detail.
			writeJSON(w, http.StatusServiceUnavailable, healthPayload(false, "not-ready"))
			return
		}
		writeJSON(w, http.StatusOK, healthPayload(true, ""))
	})
	s.mux.HandleFunc("GET /version", func(w http.ResponseWriter, r *http.Request) {
		info := buildinfo.Current()
		writeJSON(w, http.StatusOK, info)
	})
	if s.tokenExchange != nil {
		s.mux.HandleFunc("POST /oauth/token", s.handleTokenExchange)
	}
	s.mux.HandleFunc("GET /v1/models", s.handleModels)
	s.mux.HandleFunc("GET /v1/models/{model...}", s.handleModelGet)
	s.mux.HandleFunc("GET /v1/codex/models.json", s.handleCodexModels)
	s.mux.HandleFunc("GET /v1/usage", s.handleUsage)
	if s.configControlPlane != nil {
		// Self-revocation is available only when caller credentials are stored in
		// the shared configuration control plane and can propagate to replicas.
		s.mux.HandleFunc("POST /v1/security/leaked-keys", s.handleLeakedKeySelfRevoke)
	}
	// ACP-007: /metrics stays on the serving port with v4.7 caller-token
	// authorization until the admin listener serves it. Moving it earlier would
	// leave monitoring with no exposition, so validation refuses that config.
	if s.cfg.Admin.metricsOnServingPort() {
		s.mux.HandleFunc("GET /metrics", s.handleMetrics)
	}
	s.mux.HandleFunc("GET /admin/auth/login", s.handleAdminOIDCLogin)
	s.mux.HandleFunc("GET /admin/auth/callback", s.handleAdminOIDCCallback)
	s.mux.HandleFunc("POST /admin/auth/logout", s.handleAdminOIDCLogout)
	s.mux.HandleFunc("GET /admin/auth/me", s.handleAdminAuthMe)
	s.mux.HandleFunc("GET /admin/auth/check", s.handleAdminAuthCheck)
	s.mux.HandleFunc("GET /admin/reports", s.handleAdminReports)
	s.mux.HandleFunc("GET /admin/reports/", s.handleAdminReports)
	s.mux.HandleFunc("DELETE /v1/content-captures/{request_id}", s.handleContentCaptureDelete)
	s.mux.HandleFunc("POST /v1/content-captures/purge-expired", s.handleContentCapturePurgeExpired)
	s.mux.HandleFunc("POST /anthropic/v1/messages/count_tokens", s.handleCountTokens)
	s.mux.HandleFunc("POST /anthropic/v1/messages", func(w http.ResponseWriter, r *http.Request) { s.handleLLM(w, r, "anthropic") })
	s.mux.HandleFunc("POST /v1/messages/count_tokens", s.handleCountTokens)
	s.mux.HandleFunc("POST /v1/messages", func(w http.ResponseWriter, r *http.Request) { s.handleLLM(w, r, "anthropic") })
	s.mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) { s.handleLLM(w, r, "openai-chat") })
	s.mux.HandleFunc("POST /v1/responses", func(w http.ResponseWriter, r *http.Request) { s.handleLLM(w, r, "openai-responses") })
	s.mux.HandleFunc("POST /v1/responses/input_tokens", s.handleResponsesInputTokens)
	s.mux.HandleFunc("POST /v1/responses/compact", func(w http.ResponseWriter, r *http.Request) { s.handleLLM(w, r, "openai-responses") })
	s.mux.HandleFunc("GET /v1/responses/{id}", s.handleStoredResponseGet)
	s.mux.HandleFunc("DELETE /v1/responses/{id}", s.handleStoredResponseDelete)
	s.mux.HandleFunc("GET /v1/responses/{id}/input_items", s.handleStoredResponseInputItems)
	s.mux.HandleFunc("POST /v1/responses/{id}/cancel", s.handleStoredResponseCancel)
	s.mux.HandleFunc("POST /v1/embeddings", s.handleEmbeddings)
	for _, pattern := range []string{
		"POST /v1/completions", "POST /v1/moderations", "POST /v1/content_provenance_checks",
	} {
		s.mux.HandleFunc(pattern, s.handleUnsupportedOpenAIEndpoint)
	}
	for _, prefix := range []string{"/v1", "/anthropic/v1"} {
		for _, suffix := range []string{
			"POST /complete", "GET /messages/batches", "POST /messages/batches",
			"GET /messages/batches/{id}", "DELETE /messages/batches/{id}",
			"GET /messages/batches/{id}/results", "POST /messages/batches/{id}/cancel",
		} {
			method, path, _ := strings.Cut(suffix, " ")
			s.mux.HandleFunc(method+" "+prefix+path, s.handleUnsupportedOpenAIEndpoint)
		}
		for _, path := range []string{"/skills", "/skills/"} {
			for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
				s.mux.HandleFunc(method+" "+prefix+path, s.handleUnsupportedOpenAIEndpoint)
			}
		}
	}
	for _, path := range []string{
		"/v1/files", "/v1/files/", "/anthropic/v1/files", "/anthropic/v1/files/", "/v1/uploads", "/v1/uploads/",
		"/v1/batches", "/v1/batches/", "/v1/images", "/v1/images/",
		"/v1/audio", "/v1/audio/", "/v1/vector_stores", "/v1/vector_stores/",
		"/v1/assistants", "/v1/assistants/", "/v1/threads", "/v1/threads/",
		"/v1/fine_tuning", "/v1/fine_tuning/", "/v1/realtime", "/v1/realtime/",
		"/v1/videos", "/v1/videos/", "/v1/containers", "/v1/containers/",
		"/v1/conversations", "/v1/conversations/", "/v1/agents", "/v1/agents/",
		"/v1/chatkit/threads", "/v1/chatkit/threads/",
	} {
		for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
			s.mux.HandleFunc(method+" "+path, s.handleUnsupportedOpenAIEndpoint)
		}
	}
	s.mux.HandleFunc("GET /.well-known/security.txt", securityTextHandler)
	s.mux.HandleFunc("GET "+hierarchyPolicyPath, s.handleHierarchyPolicy)
	docs := docsHandler()
	s.mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/admin/") {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		docs.ServeHTTP(w, r)
	}))
}

func healthPayload(ok bool, errorText string) map[string]any {
	info := buildinfo.Current()
	payload := map[string]any{
		"ok":         ok,
		"version":    info.Version,
		"commit":     info.Commit,
		"build_date": info.BuildDate,
	}
	if errorText != "" {
		payload["error"] = errorText
	}
	return payload
}

type discardAdminAuthWriter struct {
	header http.Header
	status int
	body   []byte
}

func (w *discardAdminAuthWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *discardAdminAuthWriter) Write(b []byte) (int, error) {
	w.body = append(w.body, b...)
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return len(b), nil
}

func (w *discardAdminAuthWriter) WriteHeader(statusCode int) {
	w.status = statusCode
}

func (s *Service) handleUnsupportedOpenAIEndpoint(w http.ResponseWriter, r *http.Request) {
	anthropicHeader := r.Header.Get("Anthropic-Version") != "" || (r.Header.Get("X-API-Key") != "" && r.Header.Get("Authorization") == "")
	anthropic := anthropicHeader || strings.HasPrefix(r.URL.Path, "/anthropic/") || strings.HasPrefix(r.URL.Path, "/v1/messages/batches") || r.URL.Path == "/v1/complete"
	dialect := "openai-chat"
	if anthropic {
		dialect = "anthropic"
	}
	rc, ok := s.begin(w, r, dialect)
	if !ok {
		return
	}
	s.writeUnsupportedEndpoint(w, r, rc, anthropic)
}

func (s *Service) writeUnsupportedEndpoint(w http.ResponseWriter, r *http.Request, rc *requestContext, anthropic bool) {
	code := "unsupported_endpoint"
	rc.trace("request_error", code, Target{}, 0, http.StatusNotImplemented, code, false, 0)
	rc.rec.Status = http.StatusNotImplemented
	rc.rec.Error = &code
	rc.rec.ErrorClass = code
	rc.rec.ErrorMessage = code
	s.finish(rc, http.StatusNotImplemented, &code)
	message := fmt.Sprintf("%s %s is not supported by this router. See https://llm-api.apps.metrum.ai/docs/reference/api-compatibility.", r.Method, r.URL.Path)
	if anthropic {
		w.Header().Set("Request-Id", rc.id)
		writeJSON(w, http.StatusNotImplemented, map[string]any{"type": "error", "request_id": rc.id, "error": map[string]any{"type": "invalid_request_error", "message": message}})
		return
	}
	writeJSON(w, http.StatusNotImplemented, map[string]any{"error": map[string]any{
		"type": "invalid_request_error", "code": code, "param": nil, "message": message,
	}})
}

func (s *Service) handleModels(w http.ResponseWriter, r *http.Request) {
	rc, ok := s.begin(w, r, "models")
	if !ok {
		return
	}
	if isAnthropicModelRequest(r) {
		s.writeAnthropicModelList(w, r, rc)
		return
	}
	defer s.finish(rc, http.StatusOK, nil)
	data, err := s.filterHierarchyModelMetadata(r.Context(), rc.caller, rc.filterMissionModelMetadata(s.callerModelMetadata(rc.caller)))
	if err != nil {
		s.writeError(w, rc, http.StatusServiceUnavailable, hierarchyPolicyErrorCode(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "mode": "default", "data": data, "models": data})
}

// handleModelGet returns only models visible to the authenticated caller.
func (s *Service) handleModelGet(w http.ResponseWriter, r *http.Request) {
	rc, ok := s.begin(w, r, "models")
	if !ok {
		return
	}
	models, err := s.filterHierarchyModelMetadata(r.Context(), rc.caller, rc.filterMissionModelMetadata(s.callerModelMetadata(rc.caller)))
	if err != nil {
		s.writeError(w, rc, http.StatusServiceUnavailable, hierarchyPolicyErrorCode(err))
		return
	}
	for _, model := range models {
		if model["id"] == r.PathValue("model") {
			defer s.finish(rc, http.StatusOK, nil)
			if isAnthropicModelRequest(r) {
				writeJSON(w, http.StatusOK, anthropicModel(model))
			} else {
				writeJSON(w, http.StatusOK, model)
			}
			return
		}
	}
	if isAnthropicModelRequest(r) {
		reason := "unknown-model"
		if _, exists := s.cfg.Models[r.PathValue("model")]; exists {
			reason = "model-not-allowed"
		}
		s.writeAnthropicModelNotFound(w, rc, reason)
		return
	}
	modelID := r.PathValue("model")
	reason := "unknown-model"
	if _, exists := s.cfg.Models[modelID]; exists {
		reason = "model-not-allowed"
	}
	s.writeModelNotFound(w, rc, modelID, reason)
}

// handleCodexModels returns the local model catalog file shape consumed by Codex
// for deployment-defined model-group names. It intentionally exposes only the
// safe, caller-filtered projection also used by /v1/models.
func (s *Service) handleCodexModels(w http.ResponseWriter, r *http.Request) {
	rc, ok := s.begin(w, r, "models")
	if !ok {
		return
	}
	models, err := s.filterHierarchyModelMetadata(r.Context(), rc.caller, rc.filterMissionModelMetadata(s.codexModelMetadata(rc.caller)))
	if err != nil {
		s.writeError(w, rc, http.StatusServiceUnavailable, hierarchyPolicyErrorCode(err))
		return
	}
	defer s.finish(rc, http.StatusOK, nil)
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

func (s *Service) filterHierarchyModelMetadata(ctx context.Context, caller *callerRuntime, models []map[string]any) ([]map[string]any, error) {
	policy, err := s.effectiveHierarchyPolicy(ctx, caller)
	if err != nil || policy == nil {
		return models, err
	}
	filtered := make([]map[string]any, 0, len(models))
	for _, model := range models {
		name, _ := model["id"].(string)
		if group, ok := s.cfg.Models[name]; ok && group.Canary != nil {
			filtered = append(filtered, model)
			continue
		}
		if hierarchyPolicyAllowsGroup(policy, name) {
			filtered = append(filtered, model)
		}
	}
	return filtered, nil
}

func (s *Service) callerModelMetadata(caller *callerRuntime) []map[string]any {
	return s.modelMetadata(caller, false)
}

// codexModelMetadata is deliberately narrower than /v1/models. Codex sends
// OpenAI Responses requests, so a group is cataloged only when its ordinary
// text shape is eligible for that surface. Capability fields use the same
// surface-specific request filtering; a Chat target contributes only through
// a validated Responses-to-Chat bridge.
func (s *Service) codexModelMetadata(caller *callerRuntime) []map[string]any {
	return s.modelMetadata(caller, true)
}

func (s *Service) modelMetadata(caller *callerRuntime, codexResponsesOnly bool) []map[string]any {
	data := []map[string]any{}
	if caller == nil {
		return data
	}
	visibleGroups := caller.allow
	if caller.cfg.Honeytoken != nil {
		// A decoy key should look like an ordinary router credential when a
		// client enumerates models. Requests remain sinkholed by handleLLM.
		visibleGroups = make(map[string]bool, len(s.cfg.Models))
		for name := range s.cfg.Models {
			visibleGroups[name] = true
		}
	}
	for name := range visibleGroups {
		group := s.cfg.Models[name]
		if caller.cfg.Honeytoken == nil && group.Canary != nil && !canaryAllowsCaller(group.Canary, caller.cfg.ID) {
			continue
		}
		if codexResponsesOnly && group.Canary == nil && len(s.codexTargetsForGroup(name, &IRRequest{Input: "catalog"})) == 0 {
			continue
		}
		internalModalities := s.supportedInputModalitiesForGroup(name)
		if codexResponsesOnly {
			internalModalities = s.codexInputModalitiesForGroup(name)
		}
		publicModalities := publicModelInputModalities(internalModalities)
		hasImage := stringSliceContains(internalModalities, "image")
		reasoningLevels, reasoningSummaries, defaultReasoningLevel := s.reasoningMetadataForGroup(name)
		if codexResponsesOnly {
			reasoningLevels, reasoningSummaries, defaultReasoningLevel = s.codexReasoningMetadataForGroup(name)
		}
		maxContextWindow := s.contextWindowForGroup(name)
		if codexResponsesOnly {
			maxContextWindow = s.codexContextWindowForGroup(name)
		}
		supportsTools := len(s.supportedToolsForGroup(name)) > 0
		if codexResponsesOnly {
			supportsTools = len(s.codexTargetsForGroup(name, &IRRequest{Tools: []map[string]any{{"type": "function", "name": "catalog_tool"}}})) > 0
		}
		displayName := name
		description := "Metrum AI Router model group " + name
		if group.Contract != nil {
			if strings.TrimSpace(group.Contract.DisplayName) != "" {
				displayName = group.Contract.DisplayName
			}
			if strings.TrimSpace(group.Contract.CallerVisibleNotes) != "" {
				description = group.Contract.CallerVisibleNotes
			}
		}
		model := map[string]any{
			"id":                               name,
			"slug":                             name,
			"name":                             name,
			"display_name":                     displayName,
			"description":                      description,
			"mode":                             "default",
			"base_instructions":                "Use Metrum AI Router as the model gateway.",
			"context_window":                   maxContextWindow * 95 / 100,
			"max_context_window":               maxContextWindow,
			"effective_context_window_percent": 95,
			"default_verbosity":                "low",
			"supports_parallel_tool_calls":     supportsTools,
			"supports_search_tool":             false,
			"supports_image_detail_original":   hasImage,
			"support_verbosity":                true,
			"apply_patch_tool_type":            "freeform",
			"additional_speed_tiers":           []string{},
			"service_tiers":                    []map[string]any{{"id": "default", "name": "Default", "description": "Default Metrum AI Router service tier"}},
			"experimental_supported_tools":     codexSupportedTools(supportsTools),
			"input_modalities":                 publicModalities,
			"model_messages":                   map[string]any{"instructions_template": "", "instructions_variables": map[string]any{}},
			"truncation_policy":                map[string]any{"mode": "tokens", "limit": 10000},
			"auto_compact_token_limit":         maxContextWindow * 90 / 100,
			"shell_type":                       "shell_command",
			"visibility":                       "list",
			"minimal_client_version":           "0.0.0",
			"supported_in_api":                 true,
			"supported_reasoning_levels":       []map[string]string{},
			"supports_reasoning_summaries":     false,
			"availability_nux":                 nil,
			"upgrade":                          nil,
			"priority":                         1000,
			"object":                           "model",
			"created":                          0,
			"owned_by":                         "metrum-ai-router",
			"use_responses_lite":               false,
		}
		if len(reasoningLevels) > 0 {
			model["default_reasoning_summary"] = "none"
			model["supported_reasoning_levels"] = reasoningLevelPresets(reasoningLevels)
			model["supports_reasoning_summaries"] = reasoningSummaries
		}
		if defaultReasoningLevel != "" && defaultReasoningLevel != "none" {
			model["default_reasoning_level"] = defaultReasoningLevel
		}
		data = append(data, model)
	}
	sort.Slice(data, func(i, j int) bool { return data[i]["id"].(string) < data[j]["id"].(string) })
	return data
}

func codexSupportedTools(supported bool) []string {
	if !supported {
		return []string{}
	}
	return []string{"local_shell", "apply_patch"}
}

func (s *Service) codexTargetsForGroup(name string, req *IRRequest) []Target {
	group, ok := s.cfg.Models[name]
	if !ok {
		return nil
	}
	// Do not rely on the generic cross-dialect fallback here. The Codex catalog
	// is a promise about its Responses wire API, so only a native Responses
	// target or the named, opt-in inverse bridge can contribute to it.
	candidates := make([]Target, 0, len(group.Targets))
	for _, target := range group.Targets {
		outDialect := targetDialect(s.cfg.Provider[target.Provider], target)
		if normalizeDialect(outDialect) == "openai-responses" || isResponsesToChatBridge("openai-responses", outDialect, target) {
			candidates = append(candidates, target)
		}
	}
	return s.targetsForRequest(nil, candidates, req, "openai-responses")
}

func (s *Service) codexContextWindowForGroup(name string) int {
	const fallbackContextWindow = 131072
	minContextWindow := 0
	for _, target := range s.codexTargetsForGroup(name, &IRRequest{Input: "catalog"}) {
		if target.ContextTokens > 0 && (minContextWindow == 0 || target.ContextTokens < minContextWindow) {
			minContextWindow = target.ContextTokens
		}
	}
	if minContextWindow == 0 {
		return fallbackContextWindow
	}
	return minContextWindow
}

func (s *Service) codexInputModalitiesForGroup(name string) []string {
	seen := map[string]bool{"text": true}
	for _, target := range s.codexTargetsForGroup(name, &IRRequest{Input: "catalog"}) {
		for _, modality := range defaultModalities(target.InputModalities) {
			// Image is a request-shape capability, not a property inherited from
			// ordinary Responses text eligibility. An inverse bridge can admit
			// text while rejecting images, and request-shape metadata can reject
			// image inputs for this exact target.
			if modality != "image" {
				seen[modality] = true
			}
		}
	}
	if len(s.codexImageTargetsForGroup(name)) > 0 {
		seen["image"] = true
	}
	out := []string{"text"}
	for _, modality := range []string{"image", "video", "audio", "pdf", "file", "embeddings"} {
		if seen[modality] {
			out = append(out, modality)
		}
	}
	return out
}

// codexImageTargetsForGroup uses the same Responses candidate filtering as
// routing with an ordinary mixed text/image input. Keep this probe separate
// from the text catalog probe so a caller-visible image claim has an exact
// eligible native Responses target or enabled Responses-to-Chat bridge path.
func (s *Service) codexImageTargetsForGroup(name string) []Target {
	return s.codexTargetsForGroup(name, &IRRequest{
		Input:      "catalog image",
		InputParts: []IRContentPart{{Type: "image", ImageURL: "data:image/png;base64,AA=="}},
	})
}

func (s *Service) codexReasoningMetadataForGroup(name string) ([]string, bool, string) {
	levels := map[string]bool{}
	summaries := false
	defaultOn := false
	request := &IRRequest{Input: "catalog", Reasoning: ReasoningIntent{Requested: true, Kind: "effort", Effort: "medium"}}
	for _, target := range s.codexTargetsForGroup(name, request) {
		if !targetSupportsReasoning(target) {
			continue
		}
		if target.Reasoning.Control == reasoningControlEffortEnum || target.Reasoning.Control == reasoningControlTokenBudget {
			levels["low"] = true
			levels["medium"] = true
			levels["high"] = true
		}
		if target.Reasoning.SupportsSummaries {
			summaries = true
		}
		if target.Reasoning.DefaultOn {
			defaultOn = true
		}
	}
	out := make([]string, 0, len(levels))
	for _, level := range []string{"low", "medium", "high"} {
		if levels[level] {
			out = append(out, level)
		}
	}
	defaultLevel := "none"
	if defaultOn && len(out) > 0 {
		defaultLevel = "medium"
	}
	return out, summaries, defaultLevel
}

func (s *Service) contextWindowForGroup(name string) int {
	const fallbackContextWindow = 131072
	group, ok := s.cfg.Models[name]
	if !ok {
		return fallbackContextWindow
	}
	minContextWindow := 0
	for _, target := range group.Targets {
		if target.ContextTokens <= 0 {
			continue
		}
		if minContextWindow == 0 || target.ContextTokens < minContextWindow {
			minContextWindow = target.ContextTokens
		}
	}
	if minContextWindow == 0 {
		return fallbackContextWindow
	}
	return minContextWindow
}

func reasoningLevelPresets(levels []string) []map[string]string {
	presets := make([]map[string]string, 0, len(levels))
	for _, level := range levels {
		switch level {
		case "low":
			presets = append(presets, map[string]string{"effort": "low", "description": "Fast responses with lighter reasoning"})
		case "medium":
			presets = append(presets, map[string]string{"effort": "medium", "description": "Balances speed and reasoning depth for everyday tasks"})
		case "high":
			presets = append(presets, map[string]string{"effort": "high", "description": "Greater reasoning depth for complex problems"})
		case "xhigh":
			presets = append(presets, map[string]string{"effort": "xhigh", "description": "Extra high reasoning depth for complex problems"})
		default:
			if strings.TrimSpace(level) != "" {
				presets = append(presets, map[string]string{"effort": level, "description": "Deployment-defined reasoning depth"})
			}
		}
	}
	return presets
}

func (s *Service) handleUsage(w http.ResponseWriter, r *http.Request) {
	rc, ok := s.begin(w, r, "usage")
	if !ok {
		return
	}
	defer s.finish(rc, http.StatusOK, nil)
	writeJSON(w, http.StatusOK, s.quota.Usage(rc.caller))
}

func (s *Service) handleMetrics(w http.ResponseWriter, r *http.Request) {
	rc, ok := s.begin(w, r, "metrics")
	if !ok {
		return
	}
	if !s.authorizeCaller(rc.caller, authzObjectMetrics, authzActionRead, s.PinAuthorization(r.Context())) {
		code := "metrics-forbidden"
		s.writeError(w, rc, http.StatusForbidden, code)
		return
	}
	defer s.finish(rc, http.StatusOK, nil)
	s.writeMetricsPayload(w, r, rc)
}

// ServeAdminPlaneMetrics serves the admin listener's metrics scrape, including its
// unversioned /metrics alias, so both spellings render the same payload.
func (s *Service) ServeAdminPlaneMetrics(w http.ResponseWriter, r *http.Request) {
	s.handleAdminPlaneMetrics(w, r)
}

// handleAdminPlaneMetrics serves GET /admin/v1/metrics.
func (s *Service) handleAdminPlaneMetrics(w http.ResponseWriter, r *http.Request) {
	rc, ok := s.beginAdminPlane(w, r, "metrics")
	if !ok {
		return
	}
	defer s.finish(rc, http.StatusOK, nil)
	s.writeMetricsPayload(w, r, rc)
}

func (s *Service) writeMetricsPayload(w http.ResponseWriter, r *http.Request, rc *requestContext) {
	migration := MigrationStatus{Scope: usageMigrationScope, State: "unavailable", StatusUnavailable: true}
	if s.usage != nil {
		var err error
		statusFn := s.usage.migrationStatus
		if s.migrationStatusFn != nil {
			statusFn = s.migrationStatusFn
		}
		migration, err = statusFn()
		if err != nil {
			migration = MigrationStatus{Scope: usageMigrationScope, State: "unavailable", StatusUnavailable: true}
		}
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	s.handshakes.writeMetrics(w)
	// This handler serves Prometheus exposition with a text/plain content type.
	// nosemgrep: go.lang.security.audit.xss.no-io-writestring-to-responsewriter.no-io-writestring-to-responsewriter
	_, _ = io.WriteString(w, s.metrics.Prometheus(s.trafficShape, migration))
	if enabled, detectorDrops := s.detectorDropMetrics(); enabled {
		// This handler serves Prometheus exposition with a text/plain content type.
		// nosemgrep: go.lang.security.audit.xss.no-fprintf-to-responsewriter.no-fprintf-to-responsewriter
		_, _ = fmt.Fprintf(w, "# HELP metrum_ai_router_detector_dropped_total Detector events dropped because the bounded queue was full.\n# TYPE metrum_ai_router_detector_dropped_total counter\nmetrum_ai_router_detector_dropped_total %d\n", detectorDrops)
		// This handler serves Prometheus exposition with a text/plain content type.
		// nosemgrep: go.lang.security.audit.xss.no-fprintf-to-responsewriter.no-fprintf-to-responsewriter
		_, _ = fmt.Fprintf(w, "# HELP metrum_ai_router_detector_invalid_dropped_total Detector events rejected before queueing because they failed contract validation.\n# TYPE metrum_ai_router_detector_invalid_dropped_total counter\nmetrum_ai_router_detector_invalid_dropped_total %d\n", s.detectorInvalidDropped.Load())
	}
	// This handler serves Prometheus exposition with a text/plain content type.
	// nosemgrep: go.lang.security.audit.xss.no-fprintf-to-responsewriter.no-fprintf-to-responsewriter
	_, _ = fmt.Fprintf(w, "# HELP metrum_ai_router_honeytoken_events_deduplicated_total Honeytoken and canary security events suppressed by the per-token one-minute event bound.\n# TYPE metrum_ai_router_honeytoken_events_deduplicated_total counter\nmetrum_ai_router_honeytoken_events_deduplicated_total %d\n", s.honeytokenEventDrops.Load())
	if s.tlsManager != nil {
		// Empty unless a listener terminates TLS itself, so a v4.7 configuration keeps
		// byte-identical /metrics output.
		// This handler serves Prometheus exposition with a text/plain content type.
		// nosemgrep: go.lang.security.audit.xss.no-io-writestring-to-responsewriter.no-io-writestring-to-responsewriter
		_, _ = io.WriteString(w, s.tlsManager.Prometheus())
	}
	if s.securityEventStream != nil {
		// This handler serves Prometheus exposition with a text/plain content type.
		// nosemgrep: go.lang.security.audit.xss.no-io-writestring-to-responsewriter.no-io-writestring-to-responsewriter
		_, _ = io.WriteString(w, s.securityEventStream.prometheus())
	}
	if s.usage != nil {
		// This handler serves Prometheus exposition with a text/plain content type.
		// nosemgrep: go.lang.security.audit.xss.no-io-writestring-to-responsewriter.no-io-writestring-to-responsewriter
		_, _ = io.WriteString(w, s.usage.writer.prometheus())
	}
	// Admin-plane series are rendered only for an admin-plane scrape.
	if adminPlaneAuthorized(r) {
		// This handler serves Prometheus exposition with a text/plain content type.
		// nosemgrep: go.lang.security.audit.xss.no-io-writestring-to-responsewriter.no-io-writestring-to-responsewriter
		_, _ = io.WriteString(w, s.adminMetrics().Prometheus(s.adminFreshnessSource))
	}
	_ = rc
}

func (s *Service) handleAdminAuthCheck(w http.ResponseWriter, r *http.Request) {
	// Admin API keys (#350) authenticate here as well; the basic-auth path
	// below is unchanged for browser deployments.
	if bearer := bearerTokenFromRequest(r); strings.HasPrefix(bearer, adminAPIKeyPrefix+"_") {
		subject, ok := s.authenticateAdminSubject(w, r)
		if !ok {
			s.recordAdminSecurityAccess(r, adminAuthSubject{}, http.StatusUnauthorized, "admin-auth-failed", "admin:auth", authzActionRead)
			return
		}
		if !s.authorizeAdminPermission(subject, adminPermissionAuthRead) {
			s.recordAdminSecurityAccess(r, subject, http.StatusForbidden, "admin-forbidden", "admin:auth", authzActionRead)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": map[string]any{"type": "admin-forbidden", "message": "admin-forbidden"}})
			return
		}
		s.recordAdminSecurityAccess(r, subject, http.StatusOK, "", "admin:auth", authzActionRead)
		writeJSON(w, http.StatusOK, safeAdminSubjectResponse(subject))
		return
	}
	basic, ok := s.authenticateAdminBasic(w, r)
	if !ok {
		s.recordAdminSecurityAccess(r, adminAuthSubject{}, http.StatusUnauthorized, "admin-auth-failed", "admin:auth", authzActionRead)
		return
	}
	subject := adminAuthSubjectForBasic(basic)
	subject.authContext = s.PinAuthorization(r.Context())
	if !s.authorizeCompatibility(subject, "admin:auth", authzActionRead, "direct") {
		s.recordAdminSecurityAccess(r, subject, http.StatusForbidden, "admin-forbidden", "admin:auth", authzActionRead)
		writeJSON(w, http.StatusForbidden, map[string]any{"error": map[string]any{"type": "admin-forbidden", "message": "admin-forbidden"}})
		return
	}
	s.recordAdminSecurityAccess(r, subject, http.StatusOK, "", "admin:auth", authzActionRead)
	writeJSON(w, http.StatusOK, safeAdminSubjectResponse(subject))
}

func (s *Service) handleContentCaptureDelete(w http.ResponseWriter, r *http.Request) {
	adminPlane := adminPlaneAuthorized(r)
	var rc *requestContext
	var ok bool
	if adminPlane {
		rc, ok = s.beginAdminPlane(w, r, "content-admin")
	} else {
		rc, ok = s.begin(w, r, "content-admin")
	}
	if !ok {
		return
	}
	requestID := strings.TrimSpace(r.PathValue("request_id"))
	if requestID == "" {
		s.writeError(w, rc, http.StatusBadRequest, "missing-request-id")
		return
	}
	if s.usage == nil {
		s.writeError(w, rc, http.StatusServiceUnavailable, "content-store-disabled")
		return
	}
	authorizationContext := s.PinAuthorization(r.Context())
	targetDomains, err := s.contentCaptureTargetDomains(requestID)
	if err != nil {
		s.writeError(w, rc, http.StatusInternalServerError, "content-delete-failed")
		return
	}
	if adminPlane {
		// The contract layer already decided in the captured row's domain; the audited store
		// call commits the deletion and its audit row together.
		meta, ok := AdminAuditMetaFrom(r.Context())
		if !ok {
			s.writeError(w, rc, http.StatusServiceUnavailable, "audit-unavailable")
			return
		}
		rows, err := s.usage.DeleteContentCapturesByRequestIDAudited(requestID, rc.rec.CallerID, rc.rec.TokenID, "admin-delete", auditRecordFromMeta(meta, "request_delete"))
		if err != nil {
			s.writeError(w, rc, http.StatusInternalServerError, "content-delete-failed")
			return
		}
		defer s.finish(rc, http.StatusOK, nil)
		writeJSON(w, http.StatusOK, map[string]any{"request_id": requestID, "deleted": rows})
		return
	}
	if len(targetDomains) == 0 {
		if !s.authorizeCaller(rc.caller, authzObjectContentCapture, authzActionDelete, authorizationContext) {
			s.writeError(w, rc, http.StatusForbidden, "content-forbidden")
			return
		}
	} else {
		for _, domain := range targetDomains {
			if domain == contentCaptureUnknownDomain {
				s.writeError(w, rc, http.StatusForbidden, "content-forbidden")
				return
			}
			if !s.authorizeCallerInDomain(rc.caller, domain, authzObjectContentCapture, authzActionDelete, authorizationContext) {
				s.writeError(w, rc, http.StatusForbidden, "content-forbidden")
				return
			}
		}
	}
	rows, err := s.usage.DeleteContentCapturesByRequestID(requestID, rc.rec.CallerID, rc.rec.TokenID, "admin-delete")
	if err != nil {
		s.writeError(w, rc, http.StatusInternalServerError, "content-delete-failed")
		return
	}
	defer s.finish(rc, http.StatusOK, nil)
	writeJSON(w, http.StatusOK, map[string]any{"request_id": requestID, "deleted": rows})
}

func (s *Service) contentCaptureTargetDomains(requestID string) ([]string, error) {
	if s == nil || s.usage == nil {
		return nil, nil
	}
	return s.usage.ContentCaptureTargetDomainsByRequestID(requestID)
}

func (s *Service) handleContentCapturePurgeExpired(w http.ResponseWriter, r *http.Request) {
	adminPlane := adminPlaneAuthorized(r)
	var rc *requestContext
	var ok bool
	if adminPlane {
		rc, ok = s.beginAdminPlane(w, r, "content-admin")
	} else {
		rc, ok = s.begin(w, r, "content-admin")
	}
	if !ok {
		return
	}
	if adminPlane {
		if s.usage == nil {
			s.writeError(w, rc, http.StatusServiceUnavailable, "content-store-disabled")
			return
		}
		meta, ok := AdminAuditMetaFrom(r.Context())
		if !ok {
			s.writeError(w, rc, http.StatusServiceUnavailable, "audit-unavailable")
			return
		}
		rows, err := s.usage.PurgeExpiredContentCapturesAudited(time.Now().UTC(), rc.rec.CallerID, rc.rec.TokenID, "admin-retention-purge", auditRecordFromMeta(meta, "retention_purge"))
		if err != nil {
			s.writeError(w, rc, http.StatusInternalServerError, "content-purge-failed")
			return
		}
		defer s.finish(rc, http.StatusOK, nil)
		writeJSON(w, http.StatusOK, map[string]any{"deleted": rows})
		return
	}
	if !s.authorizeCaller(rc.caller, authzObjectContentCapture, authzActionPurge, s.PinAuthorization(r.Context())) {
		code := "content-forbidden"
		s.writeError(w, rc, http.StatusForbidden, code)
		return
	}
	if s.usage == nil {
		s.writeError(w, rc, http.StatusServiceUnavailable, "content-store-disabled")
		return
	}
	rows, err := s.usage.PurgeExpiredContentCaptures(time.Now().UTC(), rc.rec.CallerID, rc.rec.TokenID, "admin-retention-purge")
	if err != nil {
		s.writeError(w, rc, http.StatusInternalServerError, "content-purge-failed")
		return
	}
	defer s.finish(rc, http.StatusOK, nil)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": rows})
}

func (s *Service) handleCountTokens(w http.ResponseWriter, r *http.Request) {
	rc, ok := s.begin(w, r, "anthropic")
	if !ok {
		return
	}
	if !s.identifiersAvailable() {
		s.writeUnavailableIdentifiers(w, "anthropic")
		return
	}
	rc.rec.RequestKind = "count_tokens"
	if !s.prepareRouterVia(w, r, rc) {
		return
	}
	// Counting is a free control-plane operation: hold concurrency only, never
	// reserve or settle inference tokens (even for a heuristic fallback).
	conc := s.quota.AcquireConcurrency(rc.caller)
	if !conc.OK {
		s.writeAdmissionError(w, rc, conc)
		return
	}
	bodyConcurrencyHeld := true
	defer func() {
		if bodyConcurrencyHeld {
			s.quota.Release(rc.caller)
		}
	}()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<20))
	if err != nil {
		s.writeError(w, rc, http.StatusBadRequest, "invalid-body")
		return
	}

	body, err = decodeIdentifierFields(body, s.identifiers)
	if err != nil {
		rc.trace("identifier_decode", err.Error(), Target{}, 0, http.StatusBadRequest, err.Error(), false, 0)
		s.writeError(w, rc, http.StatusBadRequest, "invalid-tool-call-id")
		return
	}
	req, err := decodeRequest("anthropic", body, r.Header)
	if err != nil {
		s.writeError(w, rc, http.StatusBadRequest, "invalid-request")
		return
	}
	if req.Model == "" {
		req.Model = s.cfg.Server.DefaultModelGroup
	}
	if req.Model == "" {
		s.writeError(w, rc, http.StatusBadRequest, "missing-model")
		return
	}
	if rc.caller.cfg.Honeytoken != nil {
		s.quota.Release(rc.caller)
		bodyConcurrencyHeld = false
		if !s.admitSinkhole(w, rc) {
			return
		}
		defer s.quota.Release(rc.caller)
		rc.rec.RequestedModel = req.Model
		rc.rec.ResolvedGroup = "honeytoken"
		rc.rec.UsageSource = "estimated"
		s.writeEstimatedCountTokens(w, rc, req)
		return
	}
	group, exists := s.cfg.Models[req.Model]
	if !exists || !rc.callerCanUseGroup(req.Model) {
		if exists && group.Canary != nil {
			s.recordCanaryUse(rc, req.Model)
		}
		reason := "unknown-model"
		if exists {
			reason = "model-not-allowed"
		}
		s.writeAnthropicModelNotFound(w, rc, reason)
		return
	}
	if group.Canary != nil && !canaryAllowsCaller(group.Canary, rc.caller.cfg.ID) {
		s.recordCanaryUse(rc, req.Model)
		s.writeAnthropicModelNotFound(w, rc, "model-not-allowed")
		return
	}
	if rc.caller.cfg.Honeytoken != nil || group.Canary != nil {
		if group.Canary != nil {
			s.recordCanaryUse(rc, req.Model)
		}
		s.quota.Release(rc.caller)
		bodyConcurrencyHeld = false
		if !s.admitSinkhole(w, rc) {
			return
		}
		defer s.quota.Release(rc.caller)
		rc.rec.UsageSource = "estimated"
		s.writeEstimatedCountTokens(w, rc, req)
		return
	}
	policy, policyErr := s.effectiveHierarchyPolicy(r.Context(), rc.caller)
	if policyErr != nil {
		s.writeError(w, rc, http.StatusServiceUnavailable, hierarchyPolicyErrorCode(policyErr))
		return
	}
	if policy != nil {
		if !hierarchyPolicyAllowsGroup(policy, req.Model) {
			s.writeAnthropicModelNotFound(w, rc, "model-not-allowed")
			return
		}
		group.PIIFilter, err = mergeHierarchyPIIFilters(group.PIIFilter, policy.PIIFilter)
		if err != nil {
			s.writeError(w, rc, http.StatusServiceUnavailable, "hierarchy-policy-invalid")
			return
		}
		pii, piiErr := applyPIIFilter(req, group.PIIFilter, "anthropic")
		if piiErr != nil {
			var blocked piiFilterBlockedError
			if errors.As(piiErr, &blocked) {
				s.writeError(w, rc, http.StatusBadRequest, "pii-filter-blocked")
			} else {
				s.writeError(w, rc, http.StatusBadGateway, "pii-filter-failed")
			}
			return
		}
		if pii.Applied {
			body, err = json.Marshal(req.Raw)
			if err != nil {
				s.writeError(w, rc, http.StatusBadRequest, "invalid-request")
				return
			}
		}
	}
	rc.rec.RequestedModel = req.Model
	rc.rec.QuotaState = conc.QuotaState
	rc.rec.KeyState = conc.KeyState
	rc.rec.UsageSource = "none"
	s.serveCountTokens(w, r, rc, req, body)
}

func (s *Service) handleLLM(w http.ResponseWriter, r *http.Request, dialect string) {
	endpointDialect := dialect
	rc, ok := s.begin(w, r, dialect)
	if !ok {
		return
	}
	if !s.identifiersAvailable() {
		s.writeUnavailableIdentifiers(w, dialect)
		return
	}
	if !s.prepareRouterVia(w, r, rc) {
		return
	}
	// Invalidate old holds while the firewall policy lock is still held. This
	// prevents a concurrent request from seeing a new policy with a releasable
	// approval created under the prior one.
	s.toolFirewall.syncPolicyWithApprovals(s.cfg.Server.ToolFirewall, s.toolApprovals)
	if s.toolApprovals != nil {
		s.toolApprovals.setMax(s.cfg.Server.ToolFirewall.MaxPendingApprovals)
	}
	// Bound concurrent body buffering before ReadAll. Full request-count Admit
	// and request admission stay after validation / traffic-shape queue
	// waits so invalid bodies and queued shaping do not burn quota volume or
	// hold caller concurrency slots.
	conc := s.quota.AcquireConcurrency(rc.caller)
	if !conc.OK {
		s.writeAdmissionError(w, rc, conc)
		return
	}
	bodyConcurrencyHeld := true
	defer func() {
		if bodyConcurrencyHeld {
			s.quota.Release(rc.caller)
		}
	}()

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<20))
	if err != nil {
		s.writeError(w, rc, http.StatusBadRequest, "invalid-body")
		return
	}
	rc.detectorTinyRequest = len(body) <= 256
	body, err = decodeIdentifierFields(body, s.identifiers)
	if err != nil {
		rc.trace("identifier_decode", err.Error(), Target{}, 0, http.StatusBadRequest, err.Error(), false, 0)
		s.writeError(w, rc, http.StatusBadRequest, "invalid-tool-call-id")
		return
	}
	responsesBodyOnChatEndpoint := false
	if endpointDialect == "openai-chat" {
		// The normalizer returns the detected shape by value alongside its rejection code.
		// nosemgrep: trailofbits.go.invalid-usage-of-modified-variable.invalid-usage-of-modified-variable
		normalizedBody, shape, errCode, err := normalizeResponsesBodyOnChatEndpoint(body)
		if err != nil {
			if errCode == "" {
				s.writeError(w, rc, http.StatusBadRequest, "invalid-request")
				return
			}
			mode := "enabled"
			if !s.cfg.Server.OpenAICompatibility.TolerateResponsesBodyOnChatEndpoint {
				mode = "disabled"
				errCode = openAIChatEndpointResponsesShapeDisabledError
			}
			detectedShape := defaultString(shape.Name, "unknown")
			rc.trace("openai_compatibility_shape", fmt.Sprintf("endpoint=/v1/chat/completions detected_shape=%s bridge_direction=responses_to_chat mode=%s rejection_reason=%s", detectedShape, mode, errCode), Target{}, 0, http.StatusBadRequest, errCode, false, 0)
			s.writeError(w, rc, http.StatusBadRequest, errCode)
			return
		}
		if shape.Detected {
			if !s.cfg.Server.OpenAICompatibility.TolerateResponsesBodyOnChatEndpoint {
				rc.trace("openai_compatibility_shape", "endpoint=/v1/chat/completions detected_shape=openai-responses bridge_direction=responses_to_chat mode=disabled rejection_reason="+openAIChatEndpointResponsesShapeDisabledError, Target{}, 0, http.StatusBadRequest, openAIChatEndpointResponsesShapeDisabledError, false, 0)
				s.writeError(w, rc, http.StatusBadRequest, openAIChatEndpointResponsesShapeDisabledError)
				return
			}
			body = normalizedBody
			dialect = "openai-responses"
			rc.dialect = dialect
			rc.rec.InboundDialect = dialect
			responsesBodyOnChatEndpoint = true
			rc.trace("openai_compatibility_shape", "endpoint=/v1/chat/completions detected_shape=openai-responses bridge_direction=responses_to_chat mode=enabled", Target{}, 0, 0, "", false, 0)
		}
	}
	req, err := decodeRequest(dialect, body, r.Header)
	if err != nil {
		s.writeError(w, rc, http.StatusBadRequest, "invalid-request")
		return
	}
	if req.Model == "" {
		req.Model = s.cfg.Server.DefaultModelGroup
	}
	if req.Model == "" {
		s.writeError(w, rc, http.StatusBadRequest, "missing-model")
		return
	}
	if (dialect == "openai-responses" || dialect == "anthropic") && requestHasForbiddenProviderHostedTools(req) {
		s.writeError(w, rc, http.StatusBadRequest, "provider-hosted-tools-forbidden")
		return
	}
	// Background and WebSocket Responses surfaces are not advertised. Reject
	// them before upstream so they cannot silently succeed as unary HTTP 200.
	if dialect == "openai-responses" && requestWantsResponsesBackground(req) {
		s.writeError(w, rc, http.StatusBadRequest, "responses-background-unsupported")
		return
	}
	if dialect == "openai-responses" && requestWantsWebSocketUpgrade(r) {
		s.writeError(w, rc, http.StatusBadRequest, "responses-websocket-unsupported")
		return
	}
	rc.rec.Stream = req.Stream
	if dialect == "openai-chat" {
		if options, ok := req.Raw["stream_options"].(map[string]any); ok {
			rc.chatStreamIncludeUsage, _ = options["include_usage"].(bool)
		}
	}
	if rc.caller.cfg.Honeytoken != nil {
		if invalidReasoningEffort(dialect, req.Raw) {
			code := "invalid_reasoning_effort"
			s.finish(rc, http.StatusBadRequest, &code)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{
				"type": "invalid_request_error", "code": code, "param": "reasoning_effort", "message": "invalid reasoning effort", "request_id": rc.id,
			}})
			return
		}
		// Model names are intentionally not validated for decoy credentials; a
		// different error for unknown names would expose the sinkhole.
		if group, exists := s.cfg.Models[req.Model]; exists && group.Canary != nil {
			s.recordCanaryUse(rc, req.Model)
		}
		s.quota.Release(rc.caller)
		bodyConcurrencyHeld = false
		if !s.admitSinkhole(w, rc) {
			return
		}
		defer s.quota.Release(rc.caller)
		rc.rec.RequestedModel = req.Model
		rc.rec.ResolvedGroup = "honeytoken"
		text, usage := honeytokenSinkholeProfile(rc.id)
		rc.rec.Usage = usage
		rc.rec.UsageSource = "estimated"
		s.writeIR(w, dialect, &IRResponse{ID: rc.id, Model: req.Model, Text: text, StopReason: "end_turn", Usage: rc.rec.Usage}, req.Stream, rc)
		s.finish(rc, http.StatusOK, nil)
		return
	}

	group, exists := s.cfg.Models[req.Model]
	if !exists || !rc.callerCanUseGroup(req.Model) {
		if exists && group.Canary != nil {
			s.recordCanaryUse(rc, req.Model)
		}
		reason := "unknown-model"
		if exists {
			reason = "model-not-allowed"
		}
		s.dispatchSecurityDetectorEvent(detector.Event{SchemaVersion: detector.SchemaVersion, RequestID: rc.id, CallerID: rc.caller.cfg.ID, Kind: "model_denied", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), KeyID: opaqueDetectorKeyID(rc.rec.TokenID), DeniedGroup: safeDetectorModelLabel(req.Model), SourceIP: rc.clientIP.Address})
		if dialect == "openai-chat" || dialect == "openai-responses" {
			s.writeModelNotFound(w, rc, req.Model, reason)
		} else if dialect == "anthropic" {
			s.writeAnthropicModelNotFound(w, rc, reason)
		} else {
			s.writeError(w, rc, http.StatusForbidden, reason)
		}
		return
	}
	if group.Canary != nil && !canaryAllowsCaller(group.Canary, rc.caller.cfg.ID) {
		s.recordCanaryUse(rc, req.Model)
		if dialect == "openai-chat" || dialect == "openai-responses" {
			s.writeModelNotFound(w, rc, req.Model, "model-not-allowed")
		} else if dialect == "anthropic" {
			s.writeAnthropicModelNotFound(w, rc, "model-not-allowed")
		} else {
			s.writeError(w, rc, http.StatusForbidden, "model-not-allowed")
		}
		return
	}
	inputEstimate := estimateTokens(req)
	if !missionTokenLimit(rc, req) || !missionToolsAllowed(rc, req) || !s.admitMissionRequest(rc, inputEstimate+req.MaxTokens, missionRequestSpendEstimate(group, inputEstimate, req.MaxTokens)) {
		s.writeError(w, rc, http.StatusForbidden, "mission-scope-exceeded")
		return
	}
	if invalidReasoningEffort(dialect, req.Raw) {
		code := "invalid_reasoning_effort"
		s.finish(rc, http.StatusBadRequest, &code)
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{
			"type": "invalid_request_error", "code": code, "param": "reasoning_effort", "message": "invalid reasoning effort", "request_id": rc.id,
		}})
		return
	}
	pinnedAffinityTarget, affinityErr := s.beginResponsesAffinity(rc, r, req.Model, group, req, dialect)
	if affinityErr != nil {
		s.writeResponsesAffinityError(w, rc, affinityErr)
		return
	}
	if pinnedAffinityTarget != nil {
		pinResponsesAffinityTarget(&group, pinnedAffinityTarget)
	}
	if rc.rec.Endpoint == "responses.compact" {
		if rawValuePresent(req.Raw, "previous_response_id") {
			s.writeUnsupportedEndpoint(w, r, rc, false)
			return
		}
		if req.Stream {
			s.writeError(w, rc, http.StatusBadRequest, "invalid-request")
			return
		}
		var native []Target
		for _, target := range group.Targets {
			provider := s.cfg.Provider[target.Provider]
			if targetDialect(provider, target) == "openai-responses" && !isBedrock(provider) {
				native = append(native, target)
			}
		}
		if len(native) == 0 {
			s.writeUnsupportedEndpoint(w, r, rc, false)
			return
		}
		group.Targets = native
		req.NoCache = true
	}
	sinkhole := group.Canary != nil
	if sinkhole {
		if responsesBodyOnChatEndpoint && rawValuePresent(req.Raw, "previous_response_id") && !modelGroupHasNativeResponsesTarget(s.cfg, group) {
			rc.trace("openai_compatibility_shape", "endpoint=/v1/chat/completions detected_shape=openai-responses bridge_direction=responses_to_chat mode=enabled rejection_reason="+openAIChatEndpointPreviousResponseUnsupportedError, Target{}, 0, http.StatusBadRequest, openAIChatEndpointPreviousResponseUnsupportedError, false, 0)
			s.writeError(w, rc, http.StatusBadRequest, openAIChatEndpointPreviousResponseUnsupportedError)
			return
		}
		if reason := s.mediaAdmission(group, req, dialect); reason != "" {
			s.writeError(w, rc, http.StatusBadRequest, reason)
			return
		}
		if _, err := applyPIIFilter(req, group.PIIFilter, dialect); err != nil {
			var blocked piiFilterBlockedError
			if errors.As(err, &blocked) {
				s.writeError(w, rc, http.StatusBadRequest, "pii-filter-blocked")
			} else {
				s.writeError(w, rc, http.StatusBadGateway, "pii-filter-failed")
			}
			return
		}
		s.quota.Release(rc.caller)
		bodyConcurrencyHeld = false
		if !s.admitSinkhole(w, rc) {
			return
		}
		defer s.quota.Release(rc.caller)
	}
	if group.Canary != nil {
		s.recordCanaryUse(rc, req.Model)
		rc.rec.RequestedModel = req.Model
		rc.rec.ResolvedGroup = req.Model
		text, usage := honeytokenSinkholeProfile(rc.id)
		rc.rec.Usage = usage
		rc.rec.UsageSource = "estimated"
		response := &IRResponse{ID: rc.id, Model: req.Model, Text: text, StopReason: "end_turn", Usage: rc.rec.Usage}
		s.writeIR(w, dialect, response, req.Stream, rc)
		s.finish(rc, http.StatusOK, nil)
		return
	}
	inheritedPolicy, policyErr := s.effectiveHierarchyPolicy(r.Context(), rc.caller)
	if policyErr != nil {
		s.writeError(w, rc, http.StatusServiceUnavailable, hierarchyPolicyErrorCode(policyErr))
		return
	}
	if inheritedPolicy != nil {
		rc.rec.OrganizationID = inheritedPolicy.OrganizationID
		rc.rec.TeamID = inheritedPolicy.TeamID
		if !hierarchyPolicyAllowsGroup(inheritedPolicy, req.Model) {
			s.writeModelNotFound(w, rc, req.Model, "model-not-allowed")
			return
		}
		if !hierarchyPolicyAllowsTools(inheritedPolicy, req.Tools) {
			s.writeError(w, rc, http.StatusForbidden, "hierarchy-tool-not-allowed")
			return
		}
		group.PIIFilter, err = mergeHierarchyPIIFilters(group.PIIFilter, inheritedPolicy.PIIFilter)
		if err != nil {
			s.writeError(w, rc, http.StatusServiceUnavailable, "hierarchy-policy-invalid")
			return
		}
	}
	if responsesBodyOnChatEndpoint && rawValuePresent(req.Raw, "previous_response_id") && !modelGroupHasNativeResponsesTarget(s.cfg, group) {
		rc.trace("openai_compatibility_shape", "endpoint=/v1/chat/completions detected_shape=openai-responses bridge_direction=responses_to_chat mode=enabled rejection_reason="+openAIChatEndpointPreviousResponseUnsupportedError, Target{}, 0, http.StatusBadRequest, openAIChatEndpointPreviousResponseUnsupportedError, false, 0)
		s.writeError(w, rc, http.StatusBadRequest, openAIChatEndpointPreviousResponseUnsupportedError)
		return
	}
	// Decide Responses→Anthropic limitations on the original history, before
	// filtering or shadow replay. A system history on a PII-enabled group is now
	// served by Messages targets because the assembled instruction is filtered at
	// its transmitted boundary (#645). When the operator disables both the system
	// and messages scopes the router cannot redact that instruction, so guarded
	// targets stay excluded instead of forwarding instruction text unfiltered.
	developerHistory := dialect == "openai-responses" && rc.rec.Endpoint != "responses.compact" && responsesHasDeveloper(req)
	instructionApply := normalizePIIApplyTo(group.PIIFilter.ApplyTo)
	piiSystemHistory := dialect == "openai-responses" && rc.rec.Endpoint != "responses.compact" && group.PIIFilter.Enabled &&
		!instructionApply.system && !instructionApply.messages && responsesHasInstructionRole(req, "system")
	piiExclusionCode := "developer_pii_unsupported"
	if !developerHistory {
		piiExclusionCode = "system_pii_unsupported"
	}
	piiAnthropicExcluded := false
	if developerHistory || piiSystemHistory {
		var others []Target
		hasGuardedTarget := false
		for _, target := range group.Targets {
			provider := s.cfg.Provider[target.Provider]
			guarded := targetDialect(provider, target) == "anthropic" || (group.PIIFilter.Enabled && isBedrock(provider))
			if guarded {
				hasGuardedTarget = true
			} else {
				others = append(others, target)
			}
		}
		if hasGuardedTarget {
			// Pre-PII shape decisions use the real request bytes, but never use
			// the unredacted token estimate to rule out post-PII alternatives.
			earlyRC := *rc
			estimate := requestTokenEstimateFromIR(req, dialect, len(body))
			if group.PIIFilter.Enabled {
				// Text may shrink during redaction. Do not reject a potentially
				// eligible other dialect on its unredacted token estimate; request
				// byte and non-token capability limits still apply here.
				estimate.EstimatedTotalInputTokens = 0
			}
			earlyRC.rec.TokenEstimate = &estimate
			otherEligible := len(s.targetsForRequest(&earlyRC, others, req, dialect)) > 0
			if !otherEligible {
				code := ""
				switch {
				case responsesDeveloperMultipart(req):
					code = "unsupported_developer_content"
				case responsesDeveloperOrderingInvalid(req):
					code = "unsupported_capability"
				case group.PIIFilter.Enabled && len(others) == 0:
					code = piiExclusionCode
				}
				if code != "" {
					s.writeRoutingEligibilityError(w, rc, routingEligibilityError{Model: req.Model, Dialect: dialect, Requirements: []string{"input"}, CapabilityMismatch: true, MismatchCode: code, MismatchParam: "input"})
					return
				}
			}
			if group.PIIFilter.Enabled {
				// Never select or fall back to a guarded target for these histories on a PII-enabled group.
				piiAnthropicExcluded = true
				group.Targets = others
			}
		}
	}
	if reason := s.mediaAdmission(group, req, dialect); reason != "" {
		s.writeError(w, rc, http.StatusBadRequest, reason)
		return
	}
	rc.rec.RequestedModel = req.Model
	s.recordRoutingReproducibility(rc, req.Model, group)
	// Shadow replay (#395): sampled requests are also sent to the group's
	// shadow candidate off the critical path. Never blocks or fails the
	// caller; replays are aggregate-only telemetry.
	// Shadow receives the original body before PII filtering. Never replay it
	// for a PII-enabled group; doing so could bypass redaction or fail-on-match.
	// Audio-output, explicit no-store, reasoning-off and opaque reasoning requests must not be shadow replayed.
	if rc.rec.Endpoint != "responses.compact" && !group.PIIFilter.Enabled && !requestWantsChatAudioOutput(req, dialect) && !reasoningHistoryPresent(req) && !openAIReasoningExplicitlyDisabled(req) && !(dialect == "openai-responses" && responsesExplicitNoStore(req)) && !s.responsesAffinityBlocksShadow(req.Model, dialect, req) {
		s.maybeShadowRequest(req.Model, dialect, body)
	}
	if group.Contract != nil {
		rc.rec.ContractPresent = true
		rc.rec.ContractBucket = "pending"
		rc.rec.ContractWorkload = contractWorkloadLabel(group.Contract)
	}
	shapeCfg, shapeScope, shapeEnabled := resolveTrafficShapeConfig(s.cfg.Server.TrafficShape, rc.caller.cfg)
	inputTokens := estimateTokens(req)
	outputReservationTokens := trafficShapeOutputReservation(req, dialect)
	totalReservationTokens := inputTokens + outputReservationTokens
	// Drop body-phase concurrency before traffic-shape may queue.
	s.quota.Release(rc.caller)
	bodyConcurrencyHeld = false
	if shapeEnabled {
		shapeRes := s.trafficShape.Admit(r.Context(), trafficShapeRequest{
			CallerID:                 rc.caller.cfg.ID,
			ModelGroup:               req.Model,
			Config:                   shapeCfg,
			Scope:                    shapeScope,
			Phase:                    trafficShapeBucketRequestStart,
			EstimatedInputTokens:     inputTokens,
			ReservedOutputTokens:     outputReservationTokens,
			TotalReservedTokens:      totalReservationTokens,
			IncludeRequestStart:      true,
			IncludeTokenReservations: false,
		})
		recordTrafficShapeResult(rc, shapeRes)
		if shapeRes.Decision == trafficShapeDecisionRejected {
			s.writeTrafficShapeError(w, rc, req.Model, shapeRes)
			return
		}
	}
	ad := s.quota.Admit(rc.caller, 0)
	if !ad.OK {
		s.writeAdmissionError(w, rc, ad)
		return
	}
	defer s.quota.Release(rc.caller)
	rc.rec.QuotaState = ad.QuotaState
	rc.rec.KeyState = ad.KeyState
	if ad.WarningText != "" {
		addRouterWarningHeaders(w.Header(), ad.WarningText)
		rc.rec.Warnings = append(rc.rec.Warnings, ad.WarningText)
	}
	piiResult, err := applyPIIFilter(req, group.PIIFilter, dialect)
	if piiResult.state != nil {
		// Rebind after the result struct is returned by value so outbound matches
		// update the metadata observed by this request lifecycle.
		piiResult.state.result = &piiResult
	}
	if err != nil {
		var blocked piiFilterBlockedError
		if errors.As(err, &blocked) {
			if piiAnthropicExcluded {
				filteredRC := *rc
				estimate := requestTokenEstimateFromIR(req, dialect, len(body))
				filteredRC.rec.TokenEstimate = &estimate
				if len(s.targetsForRequest(&filteredRC, group.Targets, req, dialect)) == 0 {
					s.writeRoutingEligibilityError(w, rc, routingEligibilityError{Model: req.Model, Dialect: dialect, Requirements: []string{"input"}, CapabilityMismatch: true, MismatchCode: piiExclusionCode, MismatchParam: "input"})
					return
				}
			}
			rc.rec.PIIFilterApplied = piiResult.Applied
			rc.rec.PIIFilterMode = piiResult.Mode
			rc.rec.PIIFilterReplacements = piiResult.Replacements
			rc.rec.PIIFilterRuleCount = piiRuleCount(piiResult)
			s.recordPIISecurityEvent(rc, http.StatusBadRequest, "blocked")
			rc.rec.Warnings = append(rc.rec.Warnings, piiResult.Warnings...)
			rc.trace("pii_filter_blocked", "pii_filter matched request content", Target{}, 0, http.StatusBadRequest, "pii-filter-blocked", false, 0)
			s.writeError(w, rc, http.StatusBadRequest, "pii-filter-blocked")
			return
		}
		s.writeError(w, rc, http.StatusBadGateway, "pii-filter-failed")
		return
	}
	if piiResult.Applied {
		rc.rec.PIIFilterApplied = true
		rc.rec.PIIFilterMode = piiResult.Mode
		rc.rec.PIIFilterReplacements = piiResult.Replacements
		rc.rec.PIIFilterRuleCount = piiRuleCount(piiResult)
		s.recordPIISecurityEvent(rc, http.StatusOK, "redacted")
		rc.rec.Warnings = appendWarning(rc.rec.Warnings, "pii-filter-applied")
		rc.rec.Warnings = append(rc.rec.Warnings, piiResult.Warnings...)
		rc.trace("pii_filter_applied", fmt.Sprintf("replacements=%d rules=%d", piiResult.Replacements, piiRuleCount(piiResult)), Target{}, 0, 0, "", false, 0)
	}
	if s.detectorSegmentsEnabled() {
		rc.detectorSegments = extractDetectorSegments(req)
	}
	if req.Stream && group.PIIFilter.Enabled && group.PIIFilter.SecretsEnabled {
		rc.secretStreamDLP = &secretStreamDLP{state: piiResult.state, mode: normalizePIIFilterMode(group.PIIFilter), failOnMatch: group.PIIFilter.FailOnMatch}
	}
	if group.PIIFilter.Enabled && group.PIIFilter.SecretsEnabled && req.Stream &&
		((len(req.Tools) > 0 && !group.ToolRouting.Streaming.HoldUntilValidated) || len(group.PIIFilter.Rules) > 0) {
		// Tool-bearing streams require the bounded hold so complete arguments
		// can be inspected before release. Custom expressions have no declared
		// maximum match length, so those streams remain unsupported.
		code := "secret-dlp-stream-inspection-required"
		rc.trace("secret_dlp_stream_blocked", "", Target{}, 0, http.StatusBadRequest, code, false, 0)
		s.writeError(w, rc, http.StatusBadRequest, code)
		return
	}
	captureDecision := s.contentCaptureFor(rc.caller, req.Model, group)
	s.captureRequestContent(rc, req, r.Header, captureDecision)
	s.recordRequestShapeTelemetry(rc, req, dialect, len(body))
	s.recordRequestTokenEstimateTelemetry(rc, req, dialect, len(body))
	s.recordDecisionShape(rc, req, dialect)
	s.recordEligibilityTelemetry(rc, req.Model, group, req, dialect)
	if err := s.validateImageURLsForUpstream(r.Context(), req); err != nil {
		class := imageURLValidationErrorClass(err)
		s.writeUpstreamFailureError(w, rc, req, decision{}, 0, upstreamError{
			Class:     class,
			Message:   err.Error(),
			Retryable: false,
			Err:       err,
		}, captureDecision)
		return
	}
	dec, err := s.pick(rc, req.Model, group, req, dialect, rc.caller, rc.rec.TokenID)
	if err != nil {
		var shapeErr upstreamCapacityThrottledError
		if errors.As(err, &shapeErr) {
			s.writeUpstreamCapacityThrottledError(w, rc, req.Model, dialect, shapeErr)
			return
		}
		var eligibilityErr routingEligibilityError
		if errors.As(err, &eligibilityErr) {
			if piiAnthropicExcluded && len(s.targetsForRequest(rc, group.Targets, req, dialect)) == 0 {
				eligibilityErr.CapabilityMismatch = true
				eligibilityErr.MismatchCode = piiExclusionCode
				eligibilityErr.MismatchParam = "input"
			}
			s.writeRoutingEligibilityError(w, rc, eligibilityErr)
			return
		}
		var policyErr routingPolicyError
		if errors.As(err, &policyErr) {
			s.recordPolicyFailureTelemetry(rc, policyErr)
			s.writeRoutingPolicyError(w, rc, policyErr)
			return
		}
		s.writeError(w, rc, http.StatusBadGateway, "routing-failed")
		return
	}
	// Synthesized Chat SSE cannot represent audio from the unary response.
	// Fail before dispatch instead of returning a successful text-only stream.
	if req.Stream && requestWantsChatAudioOutput(req, dialect) && s.cfg.Server.Streaming.Translator == "synthesized" {
		s.writeRoutingEligibilityError(w, rc, routingEligibilityError{
			Model: req.Model, Dialect: dialect,
			Requirements:       []string{"native audio streaming (synthesized streaming is unsupported)"},
			CapabilityMismatch: true, MismatchCode: "unsupported_capability", MismatchParam: "modalities",
		})
		return
	}
	req.CallerBetas = strings.Join(r.Header.Values("Anthropic-Beta"), ",")
	// Beta features can change provider semantics outside the normalized cache key.
	if strings.TrimSpace(req.CallerBetas) != "" {
		req.NoCache = true
	}
	for _, target := range append([]Target{dec.Target}, dec.Fallbacks...) {
		if field := unpermittedBetaField(req, target); field != "" {
			s.writeBetaFieldError(w, rc, field)
			return
		}
	}
	s.recordRoutingDecisionTelemetry(rc, dec)
	rc.rec.ResolvedGroup = req.Model
	rc.rec.Strategy = dec.Strategy
	rc.rec.ToolReliabilitySource = dec.ToolReliabilitySource
	rc.rec.ClassLabel = dec.ClassLabel
	rc.conversationKey = dec.ConversationKey
	rc.rec.InputHasImage = requestHasImages(req)
	rc.rec.InputImageCount = requestImageCount(req)
	rc.rec.TargetProvider = dec.Target.Provider
	rc.rec.TargetModel = dec.Target.Model
	rc.rec.TargetDialect = targetDialect(s.cfg.Provider[dec.Target.Provider], dec.Target)
	rc.rec.TargetRegion = dec.Target.Region
	if group.Contract != nil {
		rc.rec.ContractBucket = "passed"
	}
	if dec.Target.Validation != nil {
		rc.rec.TargetValidationStatus = strings.ToLower(strings.TrimSpace(dec.Target.Validation.Status))
		rc.rec.TargetValidationWorkload = strings.TrimSpace(dec.Target.Validation.Workload)
		rc.rec.TargetValidationAgeBucket = validationAgeBucket(dec.Target.Validation, time.Now().UTC())
	}
	rc.rec.InputPricePerMillionUSD = dec.Target.InputPricePerMillionUSD
	rc.rec.OutputPricePerMillionUSD = dec.Target.OutputPricePerMillionUSD
	rc.rec.CacheWritePricePerMillionUSD = dec.Target.CacheWritePricePerMillionUSD
	rc.rec.CachedInputPricePerMillionUSD = dec.Target.CachedInputPricePerMillionUSD
	rc.rec.ImageInputPricePerMillionTokensUSD = dec.Target.ImageInputPricePerMillionTokensUSD
	rc.rec.ImageInputPricePerImageUSD = dec.Target.ImageInputPricePerImageUSD
	rc.rec.PricingSource = dec.Target.PricingSource
	rc.rec.PricingUpdatedAt = dec.Target.PricingUpdatedAt
	if dec.DecisionTrace != "" {
		rc.trace("routing_decision", dec.DecisionTrace, dec.Target, 0, 0, "", false, 0)
	}
	sessionTargets := append([]Target{dec.Target}, dec.Fallbacks...)
	rc.bridgeSessionHeaders = collectBridgeSessionHeaders(r.Header, sessionTargets)
	if rc.bridgeSessionHeaders != nil {
		req.NoCache = true
		rc.trace("bridge_session_requested", "chat-to-responses stateful session header present", dec.Target, 0, 0, "", false, 0)
	}

	// Responses-to-Anthropic developer histories are newly eligible, but raw
	// history item types and tool results are not fully represented in cache
	// keys. Bypass cache if Anthropic can serve, including as a fallback.
	if developerHistory {
		for _, target := range sessionTargets {
			if targetDialect(s.cfg.Provider[target.Provider], target) == "anthropic" {
				req.NoCache = true
				break
			}
		}
	}
	callerID, project := cacheCallerScope(rc, s.cfg)
	key := targetCacheKey(req, s.cfg.Provider[dec.Target.Provider], dec.Target, callerID, project, dialect)
	toolFirewallMode := strings.ToLower(strings.TrimSpace(s.cfg.Server.ToolFirewall.Mode))
	toolFirewallEnabled := toolFirewallMode != "" && toolFirewallMode != toolFirewallOff
	// PII normalization can collapse instruction boundaries that the selected
	// provider receives distinctly. Until cache identity is target-bound,
	// never read a response cached under a PII-enabled group.
	if rc.caller != nil && cacheable(req) && !group.PIIFilter.Enabled && !toolFirewallEnabled {
		if cached, ok := s.cache.Get(key); ok {
			ensureResponseID(cached)
			captureCached := *cached
			if len(cached.Warnings) > 0 {
				captureCached.Warnings = append([]string(nil), cached.Warnings...)
			}
			s.captureResponseContent(rc, &captureCached, captureDecision)
			if piiRestoreEnabled(group.PIIFilter) {
				restorePIIPlaceholders(cached, piiResult)
			}
			rc.rec.Cache = "hit"
			s.recordCacheReasonTelemetry(rc, "hit", "cache-hit", dec.Target)
			rc.rec.Status = http.StatusOK
			rc.rec.Usage = cached.Usage
			rc.rec.UsageSource = "reported"
			if containsUsageEstimate(cached.Warnings) {
				rc.rec.UsageSource = "estimated"
			}
			// Router response-cache hits are not upstream prompt-cache evidence for this request.
			rc.rec.Usage.CachedInputTokens = nil
			rc.rec.Usage.CacheWriteInputTokens = nil
			rc.trace("cache_hit", "", dec.Target, 0, http.StatusOK, "", false, 0)
			s.writeIR(w, dialect, cached, req.Stream, rc)
			s.finish(rc, http.StatusOK, nil)
			return
		}
		rc.rec.Cache = "miss"
		s.recordCacheReasonTelemetry(rc, "miss", "cache-miss", dec.Target)
		rc.trace("cache_miss", "", dec.Target, 0, 0, "", false, 0)
	} else {
		rc.rec.Cache = "bypass"
		reason := cacheBypassReason(req)
		if group.PIIFilter.Enabled && cacheable(req) {
			reason = "cache-pii-filter"
		} else if toolFirewallEnabled && cacheable(req) {
			reason = "cache-tool-firewall"
		}
		s.recordCacheReasonTelemetry(rc, "bypass", reason, dec.Target)
		rc.trace("cache_bypass", "", dec.Target, 0, 0, "", false, 0)
	}

	reservationTokens := reservationEstimate(req, dialect)
	resAd := s.quota.ReserveTokens(rc.caller, reservationTokens)
	if !resAd.OK {
		s.writeAdmissionError(w, rc, resAd)
		return
	}
	defer s.quota.ReleaseReservation(rc.caller, resAd.Reservation)
	rc.rec.QuotaState = resAd.QuotaState
	rc.rec.KeyState = resAd.KeyState
	if resAd.WarningText != "" {
		addRouterWarningHeaders(w.Header(), resAd.WarningText)
		rc.rec.Warnings = append(rc.rec.Warnings, resAd.WarningText)
	}
	if shapeEnabled {
		shapeRes := s.trafficShape.Admit(r.Context(), trafficShapeRequest{
			CallerID:                 rc.caller.cfg.ID,
			ModelGroup:               req.Model,
			Config:                   shapeCfg,
			Scope:                    shapeScope,
			Phase:                    "token_reservation",
			EstimatedInputTokens:     inputTokens,
			ReservedOutputTokens:     outputReservationTokens,
			TotalReservedTokens:      totalReservationTokens,
			IncludeRequestStart:      false,
			IncludeTokenReservations: true,
		})
		recordTrafficShapeResult(rc, shapeRes)
		if shapeRes.Decision == trafficShapeDecisionRejected {
			s.writeTrafficShapeError(w, rc, req.Model, shapeRes)
			return
		}
	}

	upstreamStart := time.Now()
	rc.trace("upstream_start", "", dec.Target, 0, 0, "", false, 0)
	resp, attempts, fallbackUsed, err := s.callUpstreams(r.Context(), w, rc, dialect, req, dec)
	upstreamMS := durationMillis(time.Since(upstreamStart))
	if rc.pacedUpstreamStream {
		// Synchronous proxy wall time includes injected waits and backpressure;
		// it cannot be reported as independent upstream generation time.
		rc.trace("paced_upstream_proxy_wall", "", dec.Target, 0, 0, "", false, upstreamMS)
		rc.rec.UpstreamMS = nil
	} else {
		rc.rec.UpstreamMS = &upstreamMS
	}
	if err == nil && resp != nil {
		// Tool-call recovery runs only for groups that opt into enforce mode and
		// only before anything has been written to the caller.
		resp, attempts, fallbackUsed = s.recoverToolCall(r.Context(), rc, rc.caller, dialect, req, dec, resp, attempts, fallbackUsed)
		if rc.rec.DiscardedUsage.InputTokens > 0 || rc.rec.DiscardedUsage.OutputTokens > 0 || rc.rec.DiscardedUsage.TotalTokens > 0 {
			// Billing, quota settlement, spend accounting and the usage row all read
			// resp.Usage, so discarded attempts are folded in here rather than only
			// being logged.
			resp.Usage = addUsage(resp.Usage, rc.rec.DiscardedUsage)
			rc.rec.DiscardedUsage = Usage{}
		}
	}
	rc.rec.Attempts = attempts
	rc.rec.FallbackUsed = fallbackUsed
	if err != nil {
		if committedStreamError(err) {
			usage := addUsage(committedStreamUsage(err, req, dialect, reservationTokens), rc.rec.DiscardedUsage)
			if totalTokens(usage) > 0 {
				if _, _, qerr := s.quota.RecordTokens(rc.caller, resAd.Reservation, usage); qerr != nil {
					rc.rec.QuotaState = "error"
					rc.rec.KeyState = "error"
				} else {
					rc.rec.Usage = usage
					rc.rec.UsageSource = "partial"
					if !committedStreamUsageReported(err) {
						rc.rec.UsageSource = "estimated"
						// The stream settled an estimate based on observed text,
						// not upstream-reported usage or the output ceiling.
						rc.rec.Warnings = appendWarning(rc.rec.Warnings, "usage-estimated")
					}
				}
			}
			classified := classifyError(err)
			rc.rec.ErrorClass = classified.Class
			code := streamErrorCode(err)
			status := http.StatusBadGateway
			if classified.Canceled {
				status = 499
			}
			s.finish(rc, status, &code)
			return
		}
		if usage := rc.rec.DiscardedUsage; totalTokens(usage) > 0 {
			rc.rec.Usage = usage
			rc.rec.UsageSource = "discarded"
			if _, _, qerr := s.quota.RecordTokens(rc.caller, resAd.Reservation, usage); qerr != nil {
				rc.rec.QuotaState, rc.rec.KeyState = "error", "error"
			}
		}
		s.writeUpstreamFailureError(w, rc, req, dec, attempts, err, captureDecision)
		return
	}
	if resp != nil {
		if !resp.Streamed && toolFirewallEnabled {
			callerID := ""
			if rc.caller != nil {
				callerID = rc.caller.cfg.ID
			}
			uploadDialect := dialect
			if servedTarget, ok := selectedServingTarget(rc, dec); ok {
				uploadDialect = targetDialect(s.cfg.Provider[servedTarget.Provider], servedTarget)
			}
			calls, truncated := firewallToolCalls(resp, dialect, uploadDialect, "openai-chat", "openai-responses", "anthropic")
			fingerprint, fingerprintOK := toolCallApprovalFingerprint(callerID, calls)
			approvalID, approvalState := "", ""
			if fingerprintOK && s.toolApprovals != nil {
				approvalID, approvalState = s.toolApprovals.lookup(fingerprint)
			}
			outcome := s.inspectToolCallsForFirewall(callerID, req, calls, truncated, approvalState == "release")
			disposition := s.resolveToolFirewallDecision(rc, callerID, fingerprint, approvalID, approvalState, outcome, s.cfg.Server.ToolFirewall)
			if disposition.pending {
				resp.RawResponse = false
				resp.ToolCalls = nil
				resp.ToolCallsTruncated = false
				resp.Text = fmt.Sprintf(`{"status":"approval_pending","approval_id":%q,"message":"Retry this request after approval."}`, disposition.approvalID)
				resp.StopReason = "end_turn"
			} else if disposition.blocked {
				resp.RawResponse = false
				resp.ToolCalls = nil
				resp.ToolCallsTruncated = false
				resp.Text = "Tool call blocked by router policy."
				resp.StopReason = "end_turn"
			}
		}
		responseApply := normalizePIIApplyTo(group.PIIFilter.ApplyTo)
		responseScopeEnabled := responseApply.messages
		if group.PIIFilter.Enabled && group.PIIFilter.SecretsEnabled && responseScopeEnabled && !resp.Streamed {
			before := piiResult.Replacements
			redactPIIResponse(resp, piiResult.state, responseApply)
			if piiResult.LimitExceeded || piiResult.Replacements > before && (normalizePIIFilterMode(group.PIIFilter) == "fail_on_match" || group.PIIFilter.FailOnMatch) {
				ensureResponseID(resp)
				if totalTokens(resp.Usage) == 0 && reservationTokens > 0 {
					resp.Usage = estimatedUsageForReservation(req, dialect, reservationTokens)
					resp.Warnings = appendWarning(resp.Warnings, "usage-estimated")
				}
				quotaState, keyState, qerr := s.quota.RecordTokens(rc.caller, resAd.Reservation, resp.Usage)
				if qerr != nil {
					rc.rec.QuotaState, rc.rec.KeyState = "error", "error"
				} else {
					rc.rec.QuotaState, rc.rec.KeyState = quotaState, keyState
					rc.rec.Usage, rc.rec.UsageSource = resp.Usage, "reported"
					if containsUsageEstimate(resp.Warnings) {
						rc.rec.UsageSource = "estimated"
					}
				}
				code := "pii-filter-blocked"
				rc.trace("pii_filter_blocked", "pii_filter matched response content", dec.Target, 0, http.StatusBadGateway, code, false, 0)
				s.writeError(w, rc, http.StatusBadGateway, code)
				return
			}
		}
		ensureResponseID(resp)
		if totalTokens(resp.Usage) == 0 && reservationTokens > 0 {
			resp.Usage = estimatedUsageForReservation(req, dialect, reservationTokens)
			if resp.Streamed {
				resp.Usage = estimatedStreamUsage(req, resp.Text)
			}
			resp.Warnings = appendWarning(resp.Warnings, "usage-estimated")
		}
		served := dec.Target
		if selected, ok := selectedServingTarget(rc, dec); ok {
			served = selected
			s.applyServingTargetRecord(rc, served)
		}
		if dec.AffinityKey != "" && dynamicAffinityEnabled(dec.AffinityConfig) && s.affinity != nil && strings.EqualFold(dec.Strategy, "dynamic_score") {
			for i, candidate := range append([]Target{dec.Target}, dec.Fallbacks...) {
				if candidate.Provider == served.Provider && candidate.Model == served.Model {
					configuredIndex := i
					for j, configured := range group.Targets {
						if configured.Provider == served.Provider && configured.Model == served.Model && configured.Dialect == served.Dialect {
							configuredIndex = j
							break
						}
					}
					s.affinity.set(dec.AffinityKey, dynamicCandidate{Target: served, Index: configuredIndex}, dynamicAffinityTTL(dec.AffinityConfig), dynamicAffinityMaxEntries(dec.AffinityConfig))
					break
				}
			}
		}
		s.captureResponseContent(rc, resp, captureDecision)
		cacheResp := resp
		if piiRestoreEnabled(group.PIIFilter) {
			if resp.Streamed {
				// Native streams have already been committed as provider SSE.
				// Restoring placeholders after proxying cannot affect the caller,
				// while rewriting individual frames could corrupt placeholders
				// split across arbitrary upstream chunk boundaries.
				resp.Warnings = appendWarning(resp.Warnings, "pii-response-restoration-skipped-native-stream")
			} else {
				// Cache the redacted representation; restore only the caller-facing copy.
				cacheResp = cloneCachedResponse(resp)
				restorePIIPlaceholders(resp, piiResult)
			}
		}
		quotaState, keyState, qerr := s.quota.RecordTokens(rc.caller, resAd.Reservation, resp.Usage)
		if qerr != nil {
			if resp.Streamed {
				code := "quota-state-error"
				s.finish(rc, http.StatusServiceUnavailable, &code)
				return
			}
			s.writeError(w, rc, http.StatusServiceUnavailable, "quota-state-error")
			return
		}
		// Validate after quota settlement so an invalid upstream response is still
		// accounted for, but before caching or sending any bytes to the caller.
		if targetDialect(s.cfg.Provider[served.Provider], served) == "anthropic" && (dialect == "openai-chat" || dialect == "openai-responses") {
			_, schema := openAIJSONSchemaForAnthropic(req)
			objectMode := openAIJSONObjectRequest(req)
			invalid := schema && !json.Valid([]byte(resp.Text))
			if objectMode {
				var object map[string]json.RawMessage
				invalid = json.Unmarshal([]byte(resp.Text), &object) != nil || object == nil
			}
			if invalid {
				rc.rec.QuotaState, rc.rec.KeyState = quotaState, keyState
				rc.rec.Usage = resp.Usage
				rc.rec.UsageSource = "reported"
				if containsUsageEstimate(resp.Warnings) {
					rc.rec.UsageSource = "estimated"
				}
				s.writeError(w, rc, http.StatusBadGateway, "invalid_structured_output")
				return
			}
		}
		// Cache only after successful settlement so a quota-state error cannot
		// leave an undisclosed cache/usage inconsistency. Use the pre-restore
		// payload so PII placeholders remain redacted in cache.
		if rc.caller != nil && cacheable(req) && !group.PIIFilter.Enabled && !toolFirewallEnabled {
			putCaller, putProject := cacheCallerScope(rc, s.cfg)
			s.cache.Put(targetCacheKey(req, s.cfg.Provider[served.Provider], served, putCaller, putProject, dialect), cacheResp)
		}
		rc.rec.QuotaState = quotaState
		rc.rec.KeyState = keyState
		rc.rec.Usage = resp.Usage
		rc.rec.UsageSource = "reported"
		if containsUsageEstimate(resp.Warnings) {
			rc.rec.UsageSource = "estimated"
		}
		rc.rec.InputImageTokens = resp.Usage.InputImageTokens
		rc.rec.UpstreamReportedInputCostUSD = resp.Usage.UpstreamReportedInputCostUSD
		rc.rec.UpstreamReportedOutputCostUSD = resp.Usage.UpstreamReportedOutputCostUSD
		rc.rec.UpstreamReportedTotalCostUSD = resp.Usage.UpstreamReportedTotalCostUSD
		resp.Warnings = append(resp.Warnings, resp.Usage.Warnings...)
		rc.rec.Warnings = append(rc.rec.Warnings, resp.Warnings...)
		if !resp.Streamed {
			s.bindResponsesAffinityTarget(rc, req, served, dialect)
			if rc.affinity != nil {
				rc.affinity.captureState = affinityStateFromResponse(resp)
			}
			if s.responsesAffinityStorageActive(rc) {
				if err := s.captureResponsesAffinity(rc, resp.ID); err != nil {
					code := "response_affinity_store_failed"
					rc.rec.ErrorClass = code
					rc.rec.ErrorMessage = code
					s.writeError(w, rc, http.StatusServiceUnavailable, code)
					return
				}
			}
			s.writeIR(w, dialect, resp, req.Stream, rc)
		}
		s.finish(rc, http.StatusOK, nil)
	}
}

func (s *Service) admitSinkhole(w http.ResponseWriter, rc *requestContext) bool {
	if s == nil || s.quota == nil || rc == nil || rc.caller == nil {
		return false
	}
	ad := s.quota.Admit(rc.caller, 0)
	if !ad.OK {
		s.writeAdmissionError(w, rc, ad)
		return false
	}
	rc.rec.QuotaState = ad.QuotaState
	rc.rec.KeyState = ad.KeyState
	if ad.WarningText != "" {
		addRouterWarningHeaders(w.Header(), ad.WarningText)
		rc.rec.Warnings = append(rc.rec.Warnings, ad.WarningText)
	}
	return true
}

func canaryAllowsCaller(canary *CanaryGroupConfig, callerID string) bool {
	if canary == nil || callerID == "" {
		return false
	}
	return stringSliceContains(canary.Callers, callerID)
}

func estimatedUsageForReservation(req *IRRequest, dialect string, reservationTokens int) Usage {
	input := estimateTokens(req)
	if input <= 0 {
		input = 1
	}
	output := reservationTokens - input
	if output < 0 {
		output = 0
	}
	if output == 0 && dialect != "anthropic" && req != nil && req.MaxTokens > 0 {
		output = req.MaxTokens
	}
	total := input + output
	if total <= 0 {
		total = reservationTokens
	}
	return Usage{InputTokens: input, OutputTokens: output, TotalTokens: total}
}

func committedStreamUsageReported(err error) bool {
	var upstream upstreamError
	return errors.As(err, &upstream) && upstream.PartialUsage != nil && totalTokens(*upstream.PartialUsage) > 0
}

func committedStreamUsage(err error, req *IRRequest, dialect string, reservationTokens int) Usage {
	var upstream upstreamError
	if committedStreamUsageReported(err) && errors.As(err, &upstream) {
		return *upstream.PartialUsage
	}
	if reservationTokens > 0 {
		errors.As(err, &upstream)
		return estimatedStreamUsage(req, upstream.PartialText)
	}
	return Usage{}
}

// usageEndpoint returns bounded surface labels, never caller-supplied path IDs.
// Both Anthropic path aliases describe the same Messages surface.
func usageEndpoint(r *http.Request) string {
	if r == nil || r.URL == nil {
		return "unsupported"
	}
	path := r.URL.Path
	switch r.Method {
	case http.MethodPost:
		switch path {
		case "/v1/security/leaked-keys":
			return "security.leaked_keys"
		case "/v1/chat/completions":
			return "chat.completions"
		case "/v1/responses":
			return "responses"
		case "/v1/responses/input_tokens":
			return "responses.input_tokens"
		case "/v1/responses/compact":
			return "responses.compact"
		case "/v1/messages", "/anthropic/v1/messages":
			return "messages"
		case "/v1/messages/count_tokens", "/anthropic/v1/messages/count_tokens":
			return "messages.count_tokens"
		case "/v1/content-captures/purge-expired":
			return "content_captures.purge_expired"
		}
	case http.MethodGet:
		switch path {
		case "/v1/models":
			return "models.list"
		case "/v1/codex/models.json":
			return "models.codex"
		case "/v1/usage":
			return "usage"
		case "/metrics":
			return "metrics"
		}
		if strings.HasPrefix(path, "/v1/models/") {
			return "models.retrieve"
		}
	case http.MethodDelete:
		if strings.HasPrefix(path, "/v1/content-captures/") {
			return "content_captures.delete"
		}
	}
	return "unsupported"
}

// adminPlaneAuthorized reports whether the /admin/v1 contract layer authenticated the
// request AND recorded an authorization decision for it. Handler code must never treat "a
// principal is present" as authorized.
func adminPlaneAuthorized(r *http.Request) bool {
	if r == nil {
		return false
	}
	if _, ok := PrincipalFrom(r.Context()); !ok {
		return false
	}
	_, ok := AdminV1DecisionFrom(r.Context())
	return ok
}

// newRequestContext builds the per-request record without any authentication decision.
// begin() adds the caller; beginAdminPlane() adds the machine admin principal.
func (s *Service) newRequestContext(r *http.Request, dialect, id string, receiveAt time.Time, ipInfo clientIPInfo) *requestContext {
	return &requestContext{
		s:                    s,
		id:                   id,
		start:                receiveAt,
		receiveAt:            receiveAt,
		ctx:                  r.Context(),
		dialect:              dialect,
		client:               inferClient(r),
		clientIP:             ipInfo,
		method:               r.Method,
		pathTemplate:         requestPathTemplate(r),
		sanitizeTraceMessage: s.sanitizeDiagnosticTraceMessage,
		modelIdentity:        s.cfg.Server.Responses.ModelIdentity,
		rec: logRecord{
			RequestID:            id,
			Client:               inferClient(r),
			CallerIP:             ipInfo.Address,
			InboundDialect:       dialect,
			Endpoint:             usageEndpoint(r),
			Cache:                "bypass",
			QuotaState:           "ok",
			KeyState:             "active",
			TrafficShapeDecision: trafficShapeDecisionDisabled,
			Attempts:             0,
			Warnings:             []string{},
		},
	}
}

// beginAdminPlane builds a request context for an admin-plane request the contract layer
// already authenticated and authorized. It performs no caller authentication: the admin
// plane is machine-to-machine and never accepts a caller token.
func (s *Service) beginAdminPlane(w http.ResponseWriter, r *http.Request, dialect string) (*requestContext, bool) {
	principal, ok := PrincipalFrom(r.Context())
	if !ok || !adminPlaneAuthorized(r) {
		writeAdminProblemCode(w, r, http.StatusUnauthorized, "authentication_required", "")
		return nil, false
	}
	receiveAt := time.Now()
	id := requestID()
	w.Header().Set("X-Request-Id", id)
	ipInfo := resolveClientIP(r, s.cfg.Server.ClientIP)
	rc := s.newRequestContext(r, dialect, id, receiveAt, ipInfo)
	rc.rec.CallerID = principal.Subject
	rc.rec.UsageSource = "none"
	rc.trace("router_receive", "admin plane request receive", Target{}, 0, 0, "", false, 0)
	rc.trace("request_accepted", "", Target{}, 0, 0, "", false, 0)
	return rc, true
}

func (s *Service) begin(w http.ResponseWriter, r *http.Request, dialect string) (*requestContext, bool) {
	if dialect == "models" && isAnthropicModelRequest(r) {
		dialect = "anthropic"
	}
	// Receive clock for router-added latency (issue #159). Captured before auth
	// so request_trace_events.router_upstream_wrote_request.duration_ms spans
	// receive through httptrace.WroteRequest.
	receiveAt := time.Now()
	id := requestID()
	w.Header().Set("X-Request-Id", id)
	if dialect == "anthropic" {
		w.Header().Set("Request-Id", id)
	}
	caller, tokenID, mission, err := s.authenticateWithMission(r.Header.Get("Authorization"), r.Header.Get("X-API-Key"))
	ipInfo := resolveClientIP(r, s.cfg.Server.ClientIP)
	securityReason := ""
	if err == nil {
		bindingIPConfig := s.cfg.Server.ClientIP
		bindingIPConfig.StoreIP = nil
		err = enforceCallerBinding(caller, r, resolveClientIP(r, bindingIPConfig), s.cfg.Server.ClientIP)
	}
	if err != nil {
		var policyErr authPolicyError
		if errors.As(err, &policyErr) {
			securityReason = policyErr.securityReason
		}
	}
	rc := s.newRequestContext(r, dialect, id, receiveAt, ipInfo)
	rc.securityReason = securityReason
	rc.caller = caller
	rc.mission = mission
	rc.correlation = traceparentFromRequest(r, caller, err == nil, s.cfg.Server.Trace)
	rc.rec.TraceID = rc.correlation.traceID
	rc.rec.SpanID = rc.correlation.spanID
	rc.rec.ParentSpanID = rc.correlation.parentSpanID
	// Mark count requests before authentication errors can be recorded.
	switch r.URL.Path {
	case "/v1/messages/count_tokens", "/anthropic/v1/messages/count_tokens":
		rc.rec.RequestKind = "count_tokens"
	case "/v1/responses/input_tokens":
		rc.rec.RequestKind = "count_tokens"
	}
	// Recognized inactive credentials retain safe attribution, never authorization.
	// Unknown credentials have no caller and cannot acquire a report domain.
	rc.rec.TokenID = tokenID
	if caller != nil {
		rc.rec.CallerID = caller.cfg.ID
		rc.rec.CallerUser = callerUser(caller.cfg)
		rc.rec.CallerProject = callerProject(caller.cfg)
		rc.rec.CallerEnvironment = callerEnvironment(caller.cfg)
	}
	if mission != nil {
		rc.rec.TaskID = mission.TaskID
		rc.rec.HumanOwner = mission.HumanOwner
	}
	rc.trace("router_receive", "router request receive", Target{}, 0, 0, "", false, 0)
	if caller != nil && caller.cfg.Honeytoken != nil {
		// Record use as soon as token verification identifies the planted key,
		// even if a later account or binding policy rejects the request.
		s.recordHoneytokenUse(rc)
	}
	if err != nil {
		status := http.StatusUnauthorized
		code := "unauthorized"
		var policyErr authPolicyError
		if errors.As(err, &policyErr) {
			status = policyErr.status
			code = policyErr.code
		}
		rc.trace("auth_rejected", err.Error(), Target{}, 0, status, code, false, 0)
		if status == http.StatusUnauthorized {
			keyID := ""
			if tokenID != "missing-token" && tokenID != "invalid-token" {
				keyID = opaqueDetectorKeyID(tokenID)
			}
			s.dispatchSecurityDetectorEvent(detector.Event{SchemaVersion: detector.SchemaVersion, RequestID: rc.id, CallerID: rc.rec.CallerID, Kind: "auth_failure", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), SourceIP: rc.clientIP.Address, KeyID: keyID})
		}
		s.writeError(w, rc, status, code)
		return nil, false
	}
	rc.trace("request_accepted", "", Target{}, 0, 0, "", false, 0)
	return rc, true
}

func (s *Service) recordHoneytokenUse(rc *requestContext) {
	if s == nil || rc == nil || rc.caller == nil || rc.caller.cfg.Honeytoken == nil {
		return
	}
	if !s.allowHoneytokenEvent(rc.rec.TokenID, "security_honeytoken_used", time.Now().UTC()) {
		return
	}
	s.dispatchBuiltinDetectorEvent(detect.EventHoneytokenUsed, rc.caller.cfg.ID, rc.id, rc.rec.TokenID)
	event := securityAccessEvent{
		TS:           time.Now().UTC(),
		RequestID:    rc.id,
		EventType:    "security_honeytoken_used",
		Surface:      securitySurfaceForDialect(rc.dialect),
		HTTPMethod:   rc.method,
		PathTemplate: rc.pathTemplate,
		Outcome:      "critical",
		ReasonCode:   "honeytoken_used",
		AuthSource:   "caller_token",
		CallerID:     rc.caller.cfg.ID,
		TokenID:      rc.rec.TokenID,
		IPAddress:    rc.clientIP.Address,
		IPVersion:    rc.clientIP.Version,
	}
	s.recordSecurityEventStream(event)
	if s.usage != nil {
		s.usage.EmitSecurityAccessEvent(event)
	}
}

func (s *Service) recordHoneytokenRequest(caller *callerRuntime, tokenID string, r *http.Request, dialect string) {
	if caller == nil || caller.cfg.Honeytoken == nil || r == nil {
		return
	}
	now := time.Now()
	rc := s.newRequestContext(r, dialect, requestID(), now, resolveClientIP(r, s.cfg.Server.ClientIP))
	rc.caller = caller
	rc.rec.CallerID = caller.cfg.ID
	rc.rec.TokenID = tokenID
	s.recordHoneytokenUse(rc)
}

func (s *Service) recordCanaryUse(rc *requestContext, group string) {
	if s == nil || rc == nil || rc.caller == nil {
		return
	}
	if !s.allowHoneytokenEvent(rc.rec.TokenID, "security_canary_group_used", time.Now().UTC(), group) {
		return
	}
	s.dispatchBuiltinDetectorEvent(detect.EventCanaryGroupUsed, rc.caller.cfg.ID, rc.id, rc.rec.TokenID)
	event := securityAccessEvent{
		TS:           time.Now().UTC(),
		RequestID:    rc.id,
		EventType:    "security_canary_group_used",
		Surface:      securitySurfaceForDialect(rc.dialect),
		HTTPMethod:   rc.method,
		PathTemplate: rc.pathTemplate,
		Outcome:      "critical",
		ReasonCode:   "canary_group_used",
		AuthSource:   "caller_token",
		CallerID:     rc.caller.cfg.ID,
		TokenID:      rc.rec.TokenID,
		IPAddress:    rc.clientIP.Address,
		IPVersion:    rc.clientIP.Version,
		ModelGroup:   group,
	}
	s.recordSecurityEventStream(event)
	if s.usage != nil {
		s.usage.EmitSecurityAccessEvent(event)
	}
}

func (s *Service) allowHoneytokenEvent(tokenID, eventType string, now time.Time, group ...string) bool {
	if s == nil || strings.TrimSpace(tokenID) == "" {
		return false
	}
	groupName := ""
	if len(group) > 0 {
		groupName = group[0]
	}
	key := eventType + "\x00" + tokenID + "\x00" + groupName
	s.honeytokenEventMu.Lock()
	defer s.honeytokenEventMu.Unlock()
	if s.honeytokenEventLast == nil {
		s.honeytokenEventLast = make(map[string]honeytokenEventEntry)
		s.honeytokenEventLRU = list.New()
	}
	for oldest := s.honeytokenEventLRU.Back(); oldest != nil; oldest = s.honeytokenEventLRU.Back() {
		oldKey := oldest.Value.(string)
		entry := s.honeytokenEventLast[oldKey]
		if now.Sub(entry.at) < time.Minute {
			break
		}
		delete(s.honeytokenEventLast, oldKey)
		s.honeytokenEventLRU.Remove(oldest)
	}
	if entry, ok := s.honeytokenEventLast[key]; ok && now.Sub(entry.at) < time.Minute {
		s.honeytokenEventDrops.Add(1)
		return false
	}
	const maxHoneytokenEventKeys = 10000
	if len(s.honeytokenEventLast) >= maxHoneytokenEventKeys {
		oldest := s.honeytokenEventLRU.Back()
		if oldest != nil {
			delete(s.honeytokenEventLast, oldest.Value.(string))
			s.honeytokenEventLRU.Remove(oldest)
		}
	}
	s.honeytokenEventLRU.PushFront(key)
	s.honeytokenEventLast[key] = honeytokenEventEntry{at: now}
	return true
}

type honeytokenEventEntry struct {
	at time.Time
}

func cacheCallerScope(rc *requestContext, cfg *Config) (callerID, project string) {
	if rc == nil || rc.caller == nil {
		return "", ""
	}
	project = callerProject(rc.caller.cfg)
	if projectSharesCache(cfg, project) {
		return "", project
	}
	return rc.caller.cfg.ID, project
}

func (s *Service) finish(rc *requestContext, status int, code *string) {
	if rc == nil {
		return
	}
	if rc.rec.UsageSource == "" {
		rc.rec.UsageSource = "none"
	}
	traceEvent := "quota_settlement"
	if rc.rec.RequestKind == "count_tokens" {
		traceEvent = "count_tokens_complete"
	}
	rc.trace(traceEvent, fmt.Sprintf("usage_source=%s input_tokens=%d output_tokens=%d", rc.rec.UsageSource, rc.rec.Usage.InputTokens, rc.rec.Usage.OutputTokens), Target{}, 0, status, "", false, 0)
	populateReasoningUsageCoverage(&rc.rec)
	s.sanitizeDiagnosticRecord(&rc.rec)
	s.recordCacheStats(rc)
	populateThroughput(&rc.rec)
	populateCosts(&rc.rec)
	if rc.missionAdmitted && !rc.missionSettled && s.tokenExchange != nil {
		s.tokenExchange.settleMission(rc.mission, rc.missionReservedTokens, rc.missionReservedSpend, rc.rec.Usage, rc.rec.TotalCostUSD)
		rc.missionAdmitted = false
		rc.missionSettled = true
	}
	s.providerSpend.add(rc.rec.TargetProvider, s.cfg.Provider[rc.rec.TargetProvider].SpendBreaker, rc.rec.TotalCostUSD)
	if rc.caller != nil {
		if budget, ok := s.projectBudgetConfig(rc.caller.project); ok {
			s.projectBudgets.add(rc.caller.project, budget, rc.rec.TotalCostUSD)
		}
	}
	if rc.rec.Status == 0 {
		rc.rec.Status = status
	}
	if code != nil {
		rc.rec.Error = code
	}
	rc.rec.LatencyMS = time.Since(rc.start).Milliseconds()
	// Record adaptive observations before stripping attempt detail so
	// diagnostics-disabled deployments still attribute fallbacks correctly.
	s.recordDynamicObservation(rc.rec)
	if !s.diagnosticsEnabled() {
		rc.rec.AttemptsDetail = nil
		rc.rec.TraceEvents = nil
	}
	s.metrics.Observe(rc.rec)
	s.logger.Emit(rc.rec)
	s.usage.Emit(rc.rec)
	s.dispatchExternalPolicyFeedback(rc)
	s.dispatchCompletedRequestDetectors(rc)
	if !rc.securityRecorded {
		codeText := ""
		if rc.rec.Error != nil {
			codeText = *rc.rec.Error
		}
		s.recordRequestSecurityAccess(rc, rc.rec.Status, codeText)
		rc.securityRecorded = true
	}
}

func (s *Service) recordProviderSpendEvent(provider, action, window string, ceiling float64) {
	if action == "trip" {
		s.dispatchBuiltinDetectorEvent(detect.EventSpendBreakerTripped, "", "", provider)
	}
	if !s.securityReportsEnabled() && s.securityEventStream == nil {
		return
	}
	reason := "provider_spend_breaker_" + action + "_" + window + ":" + provider
	s.recordSecurityAccessEvent(securityAccessEvent{
		TS:           time.Now().UTC(),
		EventType:    "provider_spend_breaker_" + action,
		Surface:      "provider",
		PathTemplate: "/providers/{provider}/spend-breaker",
		StatusCode:   http.StatusOK,
		Outcome:      "success",
		ReasonCode:   reason,
	})
}

func (s *Service) dispatchExternalPolicyFeedback(rc *requestContext) {
	if s == nil || rc == nil || rc.rec.RequestKind == "count_tokens" || !strings.EqualFold(rc.rec.Strategy, "external") {
		return
	}
	group := strings.TrimSpace(rc.rec.ResolvedGroup)
	if group == "" {
		return
	}
	strat := s.externalPolicies[group]
	if strat == nil || !strat.cfg.Feedback.Enabled {
		return
	}
	strat.EnqueueFeedback(externalPolicyFeedbackFromLog(rc.rec, rc.conversationKey))
}

func selectedServingTarget(rc *requestContext, dec decision) (Target, bool) {
	if rc == nil {
		return Target{}, false
	}
	targets := append([]Target{dec.Target}, dec.Fallbacks...)
	for _, attempt := range rc.rec.AttemptsDetail {
		if !attempt.Selected {
			continue
		}
		for _, tgt := range targets {
			if tgt.Provider == attempt.Provider && tgt.Model == attempt.Model {
				return tgt, true
			}
		}
	}
	return Target{}, false
}

func (s *Service) applyServingTargetRecord(rc *requestContext, served Target) {
	if rc == nil {
		return
	}
	rc.rec.TargetProvider = served.Provider
	rc.rec.TargetModel = served.Model
	rc.rec.TargetRegion = served.Region
	if s != nil && s.cfg != nil {
		rc.rec.TargetDialect = targetDialect(s.cfg.Provider[served.Provider], served)
	} else if strings.TrimSpace(served.Dialect) != "" {
		rc.rec.TargetDialect = served.Dialect
	}
	if served.Validation != nil {
		rc.rec.TargetValidationStatus = strings.ToLower(strings.TrimSpace(served.Validation.Status))
		rc.rec.TargetValidationWorkload = strings.TrimSpace(served.Validation.Workload)
		rc.rec.TargetValidationAgeBucket = validationAgeBucket(served.Validation, time.Now().UTC())
	}
	rc.rec.InputPricePerMillionUSD = served.InputPricePerMillionUSD
	rc.rec.OutputPricePerMillionUSD = served.OutputPricePerMillionUSD
	rc.rec.CacheWritePricePerMillionUSD = served.CacheWritePricePerMillionUSD
	rc.rec.CachedInputPricePerMillionUSD = served.CachedInputPricePerMillionUSD
	rc.rec.ImageInputPricePerMillionTokensUSD = served.ImageInputPricePerMillionTokensUSD
	rc.rec.ImageInputPricePerImageUSD = served.ImageInputPricePerImageUSD
	rc.rec.PricingSource = served.PricingSource
	rc.rec.PricingUpdatedAt = served.PricingUpdatedAt
}

func populateReasoningUsageCoverage(rec *logRecord) {
	if rec == nil || rec.ReasoningCoverageMeasured {
		return
	}
	rec.ReasoningTokens, rec.ReasoningAttemptCount, rec.ReasoningSuccessfulAttemptCount, rec.ReasoningReportedAttemptCount = reasoningUsageCoverage(rec.AttemptsDetail)
	rec.ReasoningCoverageMeasured = true
}

func (s *Service) diagnosticsEnabled() bool {
	if s == nil || s.cfg == nil {
		return true
	}
	enabled := s.cfg.Server.Diagnostics.Enabled
	return enabled == nil || *enabled
}

func (s *Service) storeSanitizedUpstreamErrors() bool {
	if s == nil || s.cfg == nil {
		return true
	}
	enabled := s.cfg.Server.Diagnostics.StoreSanitizedUpstreamError
	return enabled == nil || *enabled
}

func (rc *requestContext) trace(event, message string, target Target, attempt, status int, errorClass string, retryable bool, durationMS int64) {
	if rc == nil {
		return
	}
	if rc.sanitizeTraceMessage != nil {
		message = rc.sanitizeTraceMessage(event, message)
	} else {
		message = sanitizePersistedTraceMessage(event, message)
	}
	rc.traceSeq++
	rec := traceLogRecord{
		Seq:        rc.traceSeq,
		TS:         time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		Event:      event,
		Message:    message,
		Provider:   target.Provider,
		Model:      target.Model,
		Dialect:    target.Dialect,
		Attempt:    attempt,
		StatusCode: status,
		ErrorClass: errorClass,
		Retryable:  retryable,
		DurationMS: durationMS,
	}
	rc.rec.TraceEvents = append(rc.rec.TraceEvents, rec)
}

func (s *Service) recordCacheStats(rc *requestContext) {
	if s == nil || rc == nil {
		return
	}
	stats := s.cache.Stats()
	rc.rec.CacheEnabled = stats.Enabled
	rc.rec.CacheItems = stats.Items
	rc.rec.CacheBytes = stats.Bytes
	rc.rec.CacheMaxBytes = stats.MaxBytes
	rc.rec.CacheOccupancyPct = stats.OccupancyPct
}

func (s *Service) authenticate(header, apiKey string) (*callerRuntime, string, error) {
	caller, tokenID, _, err := s.authenticateWithMission(header, apiKey)
	return caller, tokenID, err
}

func (s *Service) authenticateWithMission(header, apiKey string) (*callerRuntime, string, *missionTokenClaims, error) {
	const prefix = "Bearer "
	var token string
	if strings.HasPrefix(header, prefix) {
		token = strings.TrimSpace(strings.TrimPrefix(header, prefix))
	} else if strings.TrimSpace(apiKey) != "" {
		token = strings.TrimSpace(apiKey)
	}
	if token == "" {
		return nil, "missing-token", nil, errors.New("missing bearer token")
	}
	if s.tokenExchange != nil && strings.HasPrefix(token, "eyJ") {
		caller, tokenID, claims, err := s.tokenExchange.verifyAccessToken(token)
		if err == nil {
			return caller, tokenID, claims, nil
		}
	}
	caller, tokenID := s.callerAuth.lookup(token)
	if caller == nil {
		return nil, "invalid-token", nil, errors.New("unknown token")
	}
	if err := caller.authPolicyError(); err != nil {
		return caller, tokenID, nil, err
	}
	if projectForbidsLongLivedKeys(s.cfg, callerProject(caller.cfg)) {
		return caller, tokenID, nil, authPolicyError{status: http.StatusForbidden, code: "long-lived-key-forbidden"}
	}
	return caller, tokenID, nil, nil
}

type authPolicyError struct {
	status         int
	code           string
	securityReason string
}

func (e authPolicyError) Error() string {
	return e.code
}

func (c *callerRuntime) authPolicyError() error {
	if c == nil {
		return authPolicyError{status: http.StatusUnauthorized, code: "unauthorized"}
	}
	keyStatus := normalizeStatusDefault(c.keyStatus)
	if keyStatus == accountStatusSuspended && strings.TrimSpace(c.cfg.ContainmentExpiresAt) != "" {
		if expiresAt, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(c.cfg.ContainmentExpiresAt)); err == nil && !time.Now().UTC().Before(expiresAt) {
			keyStatus = accountStatusActive
		}
	}
	switch {
	case keyStatus != accountStatusActive:
		return authPolicyError{status: http.StatusForbidden, code: statusAuthCode("key", keyStatus)}
	case normalizeStatusDefault(c.ownerUserStatus) != accountStatusActive:
		return authPolicyError{status: http.StatusForbidden, code: statusAuthCode("user", normalizeStatusDefault(c.ownerUserStatus))}
	case normalizeStatusDefault(c.projectStatus) != accountStatusActive:
		return authPolicyError{status: http.StatusForbidden, code: statusAuthCode("project", normalizeStatusDefault(c.projectStatus))}
	case normalizeStatusDefault(c.membershipStatus) != accountStatusActive:
		return authPolicyError{status: http.StatusForbidden, code: statusAuthCode("membership", normalizeStatusDefault(c.membershipStatus))}
	default:
		return nil
	}
}

func statusAuthCode(entity, status string) string {
	switch normalizeStatusDefault(status) {
	case accountStatusSuspended:
		return entity + "-suspended"
	case accountStatusRemoved:
		return entity + "-removed"
	case accountStatusArchived:
		return entity + "-archived"
	case keyStatusExpired:
		return entity + "-expired"
	case keyStatusRotated:
		return entity + "-rotated"
	default:
		return entity + "-disabled"
	}
}

func (s *Service) authenticateAdminBasic(w http.ResponseWriter, r *http.Request) (adminBasicRuntime, bool) {
	s.setAdminAuthHeaders(w)
	if s == nil || !s.cfg.Server.AdminAuth.Basic.Enabled {
		http.NotFound(w, r)
		return adminBasicRuntime{}, false
	}
	if !s.cfg.Server.AdminAuth.Basic.AllowInsecureHTTP && !requestIsHTTPS(r, s.cfg.Server.AdminAuth.Basic.TrustedProxyCIDRs) {
		s.adminBasicChallenge(w)
		return adminBasicRuntime{}, false
	}
	username, password, ok := r.BasicAuth()
	if !ok {
		s.adminBasicChallenge(w)
		return adminBasicRuntime{}, false
	}
	subject, found := s.findAdminBasicUser(username)
	hash := subject.hash
	if !found {
		hash = adminBasicDummyHash()
	}
	passwordOK := bcrypt.CompareHashAndPassword(hash, []byte(password)) == nil
	if !found || !passwordOK {
		s.adminBasicChallenge(w)
		return adminBasicRuntime{}, false
	}
	return subject, true
}

func (s *Service) findAdminBasicUser(username string) (adminBasicRuntime, bool) {
	var matched adminBasicRuntime
	found := 0
	for configured, subject := range s.adminBasic {
		if subtle.ConstantTimeCompare([]byte(configured), []byte(username)) == 1 {
			matched = subject
			found = 1
		}
	}
	return matched, found == 1
}

func (s *Service) setAdminAuthHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

func (s *Service) adminBasicChallenge(w http.ResponseWriter) {
	realm := "Metrum AI Router Admin"
	if s != nil && strings.TrimSpace(s.cfg.Server.AdminAuth.Basic.Realm) != "" {
		realm = strings.TrimSpace(s.cfg.Server.AdminAuth.Basic.Realm)
	}
	w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Basic realm="%s", charset="UTF-8"`, realm))
	writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"type": "unauthorized", "message": "unauthorized"}})
}

func requestIsHTTPS(r *http.Request, trustedProxyCIDRs []string) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		return false
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, cidr := range trustedProxyCIDRs {
		_, network, err := net.ParseCIDR(strings.TrimSpace(cidr))
		if err == nil && network.Contains(ip) {
			return true
		}
	}
	return false
}

func adminBasicDummyHash() []byte {
	// Unknown-user timing comparison only. Authentication also requires a matching configured user.
	// nosemgrep: generic.secrets.security.detected-bcrypt-hash.detected-bcrypt-hash
	return []byte("$2a$10$PEWHfUFcvCRVUkh/hggt6eUYdDlrFr0cfzXvIXtLDKpS5uTtYq65i")
}

func (s *Service) pick(rc *requestContext, groupName string, group ModelGroup, req *IRRequest, callerDialect string, caller *callerRuntime, tokenID string) (decision, error) {
	targets := append([]Target(nil), group.Targets...)
	targets, rejectedReasons := s.filterTargetsForRequest(rc, targets, req, callerDialect)
	if ceiling := missionSpendCeiling(rc); ceiling.configured() {
		targets, _ = filterTargetsBySpendCeiling(targets, req, ceiling)
	}
	if len(targets) == 0 {
		err := routingEligibilityError{Model: groupName, Dialect: callerDialect, Requirements: routingRequirements(req, callerDialect)}
		if hasFilterReason(rejectedReasons, "provider-spend-breaker") {
			for _, target := range group.Targets {
				breaker := s.cfg.Provider[target.Provider].SpendBreaker
				if breaker.OnTrip == "stop" && !s.providerSpend.allow(target.Provider, breaker) {
					err.ErrorCode = "provider_spend_breaker"
					err.StatusCode = http.StatusServiceUnavailable
					break
				}
			}
		}
		if err.ErrorCode == "" && hasFilterReason(rejectedReasons, "project-budget-exceeded") {
			err.ErrorCode = "project_budget_exceeded"
			err.StatusCode = http.StatusServiceUnavailable
		}
		if err.ErrorCode == "" && len(group.Targets) > 0 && (callerDialect == "openai-chat" || callerDialect == "openai-responses" || callerDialect == "anthropic") {
			err.CapabilityMismatch = true
			err.MismatchCode, err.MismatchParam = s.audioCapabilityMismatch(rc, group.Targets, rejectedReasons, req, callerDialect)
			if requestRequiresReasoning(req) {
				withoutReasoning := *req
				withoutReasoning.Reasoning = ReasoningIntent{}
				withoutReasoning.Raw = make(map[string]any, len(req.Raw))
				for key, value := range req.Raw {
					if key != "reasoning" && key != "reasoning_effort" && key != "thinking" {
						withoutReasoning.Raw[key] = value
					}
				}
				if len(s.targetsForRequest(rc, group.Targets, &withoutReasoning, callerDialect)) > 0 &&
					(err.MismatchCode == "" || (err.MismatchCode == "unsupported_capability" && err.MismatchParam == "")) {
					err.MismatchCode = "unsupported_capability"
					err.MismatchParam = reasoningCallerField(req, callerDialect)
				}
			}
		}
		return decision{}, err
	}
	contractResult := contractFilterResult{targets: targets}
	if rc == nil || rc.rec.RequestKind != "count_tokens" || group.VirtualModel != nil {
		contractGroup := group
		if rc != nil && rc.rec.RequestKind == "count_tokens" {
			// Keep the existing count_tokens contract behavior while still
			// enforcing virtual-model membership for every request kind.
			contractGroup.Contract = nil
		}
		contractResult = s.targetsForContract(groupName, contractGroup, targets, req, callerDialect)
	}
	targets = contractResult.targets
	if len(targets) == 0 {
		requirements := append(routingRequirements(req, callerDialect), defaultString(contractResult.reason, "contract-quality-floor"))
		return decision{}, routingEligibilityError{
			Model:           groupName,
			Dialect:         callerDialect,
			Requirements:    requirements,
			ContractPresent: true,
			ContractReason:  defaultString(contractResult.reason, "contract-quality-floor"),
		}
	}
	strategy := normalizeModelStrategy(group.Strategy)
	if strategy == "" {
		return decision{}, fmt.Errorf("unknown strategy %s", strings.ToLower(strings.TrimSpace(group.Strategy)))
	}
	var label *string
	toolReliabilitySource := ""
	switch strategy {
	case "static", "failover":
	case "weighted":
		targets = weightedOrder(targets)
	case "latency":
		sort.SliceStable(targets, func(i, j int) bool { return targets[i].RPM > targets[j].RPM })
	case "cost":
		sort.SliceStable(targets, func(i, j int) bool { return targets[i].Cost < targets[j].Cost })
	case "semantic":
		lbl, tier := classifyStub(req)
		label = &lbl
		if tier != "" {
			sort.SliceStable(targets, func(i, j int) bool {
				if targets[i].Tier == tier && targets[j].Tier != tier {
					return true
				}
				if targets[i].Tier != tier && targets[j].Tier == tier {
					return false
				}
				return i < j
			})
		}
		ceiling := effectiveSpendCeiling(caller, group)
		if ceiling.configured() {
			kept, filtered := filterTargetsBySpendCeiling(targets, req, ceiling)
			for _, target := range filtered {
				s.recordSpendCeilingFilterReason(rc, target)
			}
			if len(kept) == 0 {
				return decision{}, routingEligibilityError{
					Model:        groupName,
					Dialect:      callerDialect,
					Requirements: append(routingRequirements(req, callerDialect), spendCeilingReason),
				}
			}
			targets = kept
			if len(filtered) > 0 {
				targets = s.preferTieredKVTargets(groupName, targets, req)
				trace := spendCeilingDecisionTrace(ceiling, len(filtered))
				return decision{
					Target:            targets[0],
					Fallbacks:         targets[1:],
					ClassLabel:        safePolicyClassLabel(lbl),
					Strategy:          strategy,
					GroupName:         groupName,
					DecisionTrace:     trace,
					DynamicScoreTerms: simpleStrategyRankingTelemetry(strategy, targets, s.cfg.Provider),
				}, nil
			}
		}
	case "tool_aware":
		// Ordering is deterministic: the configured target order until a target
		// has enough reliability evidence, then the best-scoring target first.
		// A group that does not opt in never reaches this case.
		targets, toolReliabilitySource = s.orderToolAwareTargetsWithSource(groupName, group.ToolRouting, targets, len(req.Tools) > 0)
		// The selected primary's evidence source is carried into request usage.
		// A fallback still records its outcome as live while preserving the source
		// that changed the original target order.
	case "dynamic_score":
		return s.pickDynamicScore(rc, groupName, group, req, callerDialect, caller, targets)
	case "external":
		strat := s.externalPolicies[groupName]
		if strat == nil {
			err := fmt.Errorf("external policy strategy %s not loaded", groupName)
			return decision{}, policyFailure(groupName, "external", "external", "load_error", err, 0, len(targets), len(group.Targets))
		}
		dec, err := strat.Pick(requestContextOrBackground(rc), groupName, req, group.Contract, targets, group.Targets, s.cfg.Provider, caller, tokenID, callerDialect)
		if err != nil {
			return decision{}, err
		}
		dec.DynamicScoreTerms = append(dec.DynamicScoreTerms, policyOutputRankingTelemetry(dec.Strategy, dec.Target, dec.Fallbacks, s.cfg.Provider)...)
		return dec, nil
	case "intelligent":
		// The first intelligent-routing increment deliberately serves the
		// deterministic eligible-target baseline. It validates and authorizes the
		// decision-model contract without issuing a second upstream request until
		// the bounded selector and overhead accounting are available.
		label := "intelligent:baseline-only"
		targets = s.preferTieredKVTargets(groupName, targets, req)
		return decision{
			Target:      targets[0],
			Fallbacks:   targets[1:],
			ClassLabel:  &label,
			Strategy:    "intelligent",
			GroupName:   groupName,
			TargetIndex: 0,
			PolicyExecutions: []policyExecutionLogRecord{{
				Seq:                    1,
				Strategy:               "intelligent",
				PolicyKind:             "intelligent",
				Outcome:                "baseline_only",
				EligibleTargetCount:    len(targets),
				AllTargetCount:         len(group.Targets),
				SelectedCandidateIndex: 0,
				FallbackCount:          len(targets) - 1,
				ClassLabel:             &label,
			}},
			DynamicScoreTerms: simpleStrategyRankingTelemetry("intelligent", targets, s.cfg.Provider),
		}, nil
	default:
		return decision{}, fmt.Errorf("unknown strategy %s", strategy)
	}
	if label != nil {
		label = safePolicyClassLabel(*label)
	}
	targets = s.preferTieredKVTargets(groupName, targets, req)
	return decision{Target: targets[0], Fallbacks: targets[1:], ClassLabel: label, Strategy: strategy, GroupName: groupName, ToolReliabilitySource: toolReliabilitySource, DynamicScoreTerms: simpleStrategyRankingTelemetry(strategy, targets, s.cfg.Provider)}, nil
}

const longContextKVCacheThresholdTokens = 32000

func (s *Service) preferTieredKVTargets(groupName string, targets []Target, req *IRRequest) []Target {
	if len(targets) < 2 || estimateTokens(req) < longContextKVCacheThresholdTokens {
		return targets
	}
	hasTiered := false
	for _, target := range targets {
		hasTiered = hasTiered || target.TieredKVCache
	}
	if !hasTiered {
		return targets
	}
	ordered := make([]Target, 0, len(targets))
	for _, target := range targets {
		if target.TieredKVCache && !s.tieredKVTargetUnhealthy(groupName, target) {
			ordered = append(ordered, target)
		}
	}
	for _, target := range targets {
		if !target.TieredKVCache {
			ordered = append(ordered, target)
		}
	}
	for _, target := range targets {
		if target.TieredKVCache && s.tieredKVTargetUnhealthy(groupName, target) {
			ordered = append(ordered, target)
		}
	}
	return ordered
}

const (
	tieredKVUnhealthyMinObservations = 2
	tieredKVUnhealthyErrorRate       = 0.5
)

func (s *Service) tieredKVTargetUnhealthy(groupName string, target Target) bool {
	if s == nil || s.observations == nil {
		return false
	}
	stats := s.observations.stats(dynamicObservationKey(groupName, target.Provider, target.Model), s.dynamicObservationRetention(groupName))
	return stats.Count >= tieredKVUnhealthyMinObservations && stats.ErrorRate >= tieredKVUnhealthyErrorRate
}

func (s *Service) loadExternalPolicies() {
	for name, group := range s.cfg.Models {
		if strings.EqualFold(group.Strategy, "external") {
			s.externalPolicies[name] = newExternalPolicyStrategy(group.ExternalPolicy)
		}
	}
}

func requestContextOrBackground(rc *requestContext) context.Context {
	if rc != nil && rc.ctx != nil {
		return rc.ctx
	}
	return context.Background()
}

func shapeInputForRequest(req *IRRequest, callerDialect string) shapeReservationInput {
	input := estimateTokens(req)
	total := reservationEstimate(req, callerDialect)
	if total < input {
		total = input
	}
	return shapeReservationInput{
		EstimatedInputTokens: input,
		ReservedOutputTokens: total - input,
		TotalReservedTokens:  total,
	}
}

func (s *Service) targetsForTrafficShape(rc *requestContext, groupName string, targets []Target, req *IRRequest, callerDialect string) ([]Target, error) {
	if s == nil || s.shaping == nil || len(targets) == 0 {
		return targets, nil
	}
	in := shapeInputForRequest(req, callerDialect)
	out := make([]Target, 0, len(targets))
	var maxRetryAfter time.Duration
	for _, target := range targets {
		result := s.shaping.Check(s.shapeScopes(groupName, target), in)
		if result.OK {
			out = append(out, target)
			continue
		}
		if result.RetryAfter > maxRetryAfter {
			maxRetryAfter = result.RetryAfter
		}
		s.recordShapeEvents(rc, result.Events)
		s.recordShapeFilterReason(rc, target, result.Reason)
		if rc != nil {
			rc.trace("upstream_shape_filtered", result.Reason, target, 0, http.StatusServiceUnavailable, result.Reason, true, durationMillis(result.RetryAfter))
		}
	}
	if len(out) == 0 {
		return nil, upstreamCapacityThrottledError{RetryAfter: maxRetryAfter, TargetCount: len(targets)}
	}
	return out, nil
}

func (s *Service) admitTrafficShape(rc *requestContext, groupName string, target Target, in shapeReservationInput) shapeAdmissionResult {
	if s == nil || s.shaping == nil {
		return shapeAdmissionResult{OK: true}
	}
	result := s.shaping.Admit(s.shapeScopes(groupName, target), in)
	s.recordShapeEvents(rc, result.Events)
	return result
}

func (s *Service) recordAdaptiveTrafficBackoff(rc *requestContext, groupName string, target Target, err upstreamError, in shapeReservationInput) {
	if s == nil || s.shaping == nil {
		return
	}
	events := s.shaping.StartBackoff(s.shapeScopes(groupName, target), err.Class, err.RetryAfter, in)
	s.recordShapeEvents(rc, events)
	if rc != nil {
		for _, event := range events {
			rc.trace("upstream_shape_cooldown_started", event.BackoffReason, target, 0, http.StatusServiceUnavailable, event.BackoffReason, true, event.RetryAfterMS)
		}
	}
}

func (s *Service) shapeScopes(groupName string, target Target) []shapeScope {
	if s == nil || s.cfg == nil {
		return nil
	}
	provider := s.cfg.Provider[target.Provider]
	dialect := targetDialect(provider, target)
	modelRef := target.ModelRef
	providerModel := ProviderModel{}
	if modelRef != "" {
		providerModel = provider.Models[modelRef]
	} else {
		for ref, model := range provider.Models {
			if model.Model == target.Model {
				modelRef = ref
				providerModel = model
				break
			}
		}
	}
	var scopes []shapeScope
	if trafficShapeEnabled(provider.TrafficShape) {
		scopes = append(scopes, shapeScope{
			Scope:    shapeScopeProvider,
			Key:      strings.Join([]string{shapeScopeProvider, target.Provider, dialect}, "|"),
			Config:   provider.TrafficShape,
			Provider: target.Provider,
			ModelRef: modelRef,
			Model:    target.Model,
			Dialect:  dialect,
		})
	}
	if trafficShapeEnabled(providerModel.TrafficShape) {
		scopes = append(scopes, shapeScope{
			Scope:    shapeScopeProviderModel,
			Key:      strings.Join([]string{shapeScopeProviderModel, target.Provider, defaultString(modelRef, target.Model), dialect}, "|"),
			Config:   providerModel.TrafficShape,
			Provider: target.Provider,
			ModelRef: modelRef,
			Model:    target.Model,
			Dialect:  dialect,
		})
	}
	if trafficShapeEnabled(target.TrafficShape) {
		targetKey := strings.Join([]string{shapeScopeTarget, groupName, target.Provider, defaultString(modelRef, target.Model), target.Model, dialect}, "|")
		scopes = append(scopes, shapeScope{
			Scope:    shapeScopeTarget,
			Key:      targetKey,
			Config:   target.TrafficShape,
			Provider: target.Provider,
			ModelRef: modelRef,
			Model:    target.Model,
			Dialect:  dialect,
		})
	}
	return scopes
}

func (s *Service) recordShapeEvents(rc *requestContext, events []upstreamShapeEventLogRecord) {
	if rc == nil || len(events) == 0 {
		return
	}
	for _, event := range events {
		event.Seq = len(rc.rec.UpstreamShapeEvents) + 1
		if event.TS == "" {
			event.TS = time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		}
		rc.rec.UpstreamShapeEvents = append(rc.rec.UpstreamShapeEvents, event)
	}
}

func (s *Service) recordShapeFilterReason(rc *requestContext, target Target, reason string) {
	if !s.decisionTelemetryEnabled() || rc == nil || reason == "" {
		return
	}
	maxReasons := s.cfg.Server.DecisionTelemetry.MaxFilterReasons
	if maxReasons <= 0 {
		maxReasons = 256
	}
	if len(rc.rec.DecisionFilterReasons) >= maxReasons {
		return
	}
	rc.rec.DecisionFilterReasons = append(rc.rec.DecisionFilterReasons, decisionFilterReasonLogRecord{
		Seq:            len(rc.rec.DecisionFilterReasons) + 1,
		CandidateIndex: candidateIndexForTarget(rc.rec.DecisionCandidates, target),
		Stage:          "traffic_shape",
		Reason:         reason,
	})
}

func (s *Service) callUpstreams(ctx context.Context, w http.ResponseWriter, rc *requestContext, callerDialect string, req *IRRequest, dec decision) (*IRResponse, int, bool, error) {
	targets := append([]Target{dec.Target}, dec.Fallbacks...)
	var lastErr error
	skippedByShape := 0
	var maxRetryAfter time.Duration
	for i, tgt := range targets {
		if err := ctx.Err(); err != nil {
			lastErr = classifyContextError(err)
			break
		}
		shapeInput := shapeInputForRequest(req, callerDialect)
		shapeAd := s.admitTrafficShape(rc, dec.GroupName, tgt, shapeInput)
		if !shapeAd.OK {
			skippedByShape++
			if shapeAd.RetryAfter > maxRetryAfter {
				maxRetryAfter = shapeAd.RetryAfter
			}
			rc.trace("upstream_shape_skipped", shapeAd.Reason, tgt, 0, http.StatusServiceUnavailable, shapeAd.Reason, true, durationMillis(shapeAd.RetryAfter))
			lastErr = upstreamCapacityThrottledError{RetryAfter: maxRetryAfter, TargetCount: len(targets)}
			continue
		}
		attemptIndex := len(rc.rec.AttemptsDetail) + 1
		resp, attempt, err := s.callOne(ctx, w, rc, callerDialect, req, dec.GroupName, tgt, attemptIndex)
		if attempt.ErrorMessage != "" {
			attempt.ErrorMessage = s.sanitizeDiagnosticError(attempt.ErrorMessage)
		}
		if err == nil {
			// Estimate the serving stream before discarded usage is folded in;
			// otherwise discarded tokens would mask missing final usage.
			if resp != nil && resp.Streamed && totalTokens(rc.rec.DiscardedUsage) > 0 && totalTokens(resp.Usage) == 0 {
				resp.Usage = estimatedStreamUsage(req, resp.Text)
				resp.Warnings = appendWarning(resp.Warnings, "usage-estimated")
			}
			attempt.Selected = true
			s.recordToolValidation(rc, dec.GroupName, req, resp, &attempt)
			rc.rec.AttemptsDetail = append(rc.rec.AttemptsDetail, attempt)
			if i > 0 {
				markFallbackTransitionSucceeded(rc, attemptIndex)
			}
			rc.trace("upstream_attempt_ok", "", tgt, attemptIndex, attempt.StatusCode, "", false, attempt.DurationMS)
			return resp, attemptIndex, i > 0, nil
		}
		classified := classifyError(err)
		if !classified.Committed && classified.PartialUsage != nil && totalTokens(*classified.PartialUsage) > 0 {
			rc.rec.DiscardedUsage = addUsage(rc.rec.DiscardedUsage, *classified.PartialUsage)
			rc.rec.Warnings = appendWarning(rc.rec.Warnings, "upstream-usage-without-downstream-output")
		}
		s.recordAdaptiveTrafficBackoff(rc, dec.GroupName, tgt, classified, shapeInput)
		canFallback := classified.Retryable || classified.Fallbackable
		if !classified.Canceled && !classified.Committed && i < len(targets)-1 {
			attempt.FallbackReason = classified.Class
		}
		rc.rec.AttemptsDetail = append(rc.rec.AttemptsDetail, attempt)
		rc.trace("upstream_attempt_failed", classified.Message, tgt, attemptIndex, attempt.StatusCode, classified.Class, classified.Retryable, attempt.DurationMS)
		lastErr = err
		if classified.Canceled || classified.Committed {
			break
		}
		if !canFallback {
			rc.trace("fallback_stopped", classified.Message, tgt, attemptIndex, attempt.StatusCode, classified.Class, false, attempt.DurationMS)
			break
		}
		if classified.Retryable {
			backoffMS := 100 * (1 << i)
			if backoffMS > 1000 {
				backoffMS = 1000
			}
			timer := time.NewTimer(time.Duration(backoffMS) * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				lastErr = classifyContextError(ctx.Err())
				rc.trace("client_canceled", ctx.Err().Error(), tgt, attemptIndex, 499, "client_canceled", false, 0)
				return nil, attemptIndex, attemptIndex > 1, lastErr
			case <-timer.C:
			}
		}
		if i < len(targets)-1 {
			s.recordFallbackTransitionTelemetry(rc, targets, i, attemptIndex, classified)
		}
	}
	if skippedByShape == len(targets) {
		return nil, len(rc.rec.AttemptsDetail), false, upstreamCapacityThrottledError{RetryAfter: maxRetryAfter, TargetCount: len(targets)}
	}
	return nil, len(rc.rec.AttemptsDetail), len(rc.rec.AttemptsDetail) > 1, lastErr
}

func (s *Service) callOne(ctx context.Context, w http.ResponseWriter, rc *requestContext, callerDialect string, req *IRRequest, groupName string, target Target, attemptIndex int) (*IRResponse, attemptLogRecord, error) {
	clearStreamToolCallHold(rc)
	provider := s.cfg.Provider[target.Provider]
	outDialect := targetDialect(provider, target)
	attempt := attemptLogRecord{
		Index:            attemptIndex,
		TS:               time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		Provider:         target.Provider,
		Model:            target.Model,
		Dialect:          outDialect,
		EndpointHost:     endpointHost(provider.BaseURL),
		AttemptTimeoutMS: s.attemptTimeoutMS(groupName, target),
	}
	cleanReq := req
	var historyErr error
	usesBedrockAnthropicToolsCodec := normalizeDialect(callerDialect) == "anthropic" &&
		isBedrock(provider) && isBedrockClaudeModel(target.Model) &&
		anthropicToolsBridgeEnabled(target, outDialect)
	if !usesBedrockAnthropicToolsCodec {
		cleanReq, historyErr = foreignReasoningHistory(req, callerDialect, outDialect)
	}
	if historyErr != nil {
		attempt.ErrorClass = "encode_error"
		return nil, attempt, upstreamError{Class: "encode_error", Message: "unable to sanitize cross-provider history", Err: historyErr}
	}
	req = cleanReq
	var droppedSamplingFields []string
	for _, field := range []string{"temperature", "top_p"} {
		if !supportsAnyCapability(target.RequestShapeSupport.UnsupportedRequestFeatures, field) || req == nil {
			continue
		}
		if field == "temperature" && req.Temperature == nil || field == "top_p" && req.TopP == nil {
			continue
		}
		copyReq := *req
		copyReq.Raw = make(map[string]any, len(req.Raw))
		for key, value := range req.Raw {
			copyReq.Raw[key] = value
		}
		if field == "temperature" {
			copyReq.Temperature = nil
			delete(copyReq.Raw, field)
		} else {
			copyReq.TopP = nil
			delete(copyReq.Raw, field)
		}
		req = &copyReq
		droppedSamplingFields = append(droppedSamplingFields, field)
		attempt.ErrorDetails = append(attempt.ErrorDetails, upstreamErrorDetailLogRecord{
			Seq: len(attempt.ErrorDetails) + 1, TS: attempt.TS, AttemptIndex: attemptIndex, ErrorClass: "request_field_dropped",
			FieldName: "dropped_field", FieldValue: field, Source: "target_capability",
		})
	}
	// Opaque reasoning provenance (#622): unwrap history minted for this target
	// and drop it for every other target. Off by default, so nothing changes
	// unless an operator enables observe or enforce.
	provenanceScope := reasoningScopeFor(target, provider, outDialect, groupName)
	if !s.provenance.off() && req != nil && reasoningHistoryPresent(req) {
		adjusted, stats := s.provenance.applyInbound(req.Raw, outDialect, provenanceScope, time.Now().UTC())
		if !stats.empty() {
			encoded, encodeErr := json.Marshal(adjusted)
			if encodeErr == nil {
				if decoded, decodeErr := decodeRequest(callerDialect, encoded, http.Header{}); decodeErr == nil {
					decoded.Stream = req.Stream
					// The re-decode cannot reproduce the filtered instruction text;
					// carry it so bridges keep transmitting what the filter saw (#645).
					decoded.Instructions = req.Instructions
					req = decoded
				}
			}
			mergeProvenanceStats(&rc.provenanceStats, stats)
			rc.trace("reasoning_provenance_inbound", stats.summary(), target, attemptIndex, 0, "", false, 0)
		}
	}
	passthrough := requestShapePassthrough(callerDialect, outDialect, req)
	bridge := isResponsesToChatBridge(callerDialect, outDialect, target)
	chatResponsesBridge := isChatToResponsesBridge(callerDialect, outDialect, target)
	anthropicBridge := anthropicStreamBridge(callerDialect, outDialect)
	openAIToolsBridge := openAIAnthropicToolsBridgeEnabled(target, callerDialect, outDialect) && (len(req.Tools) > 0 || openAIHasToolHistory(req, callerDialect))
	translatedOpenAI := outDialect == "anthropic" && (callerDialect == "openai-chat" || callerDialect == "openai-responses")
	jsonObject := translatedOpenAI && openAIJSONObjectRequest(req)
	_, hasJSONSchema := openAIJSONSchemaForAnthropic(req)
	jsonValidation := translatedOpenAI && (jsonObject || hasJSONSchema)
	// Validate the complete response before sending bytes to a streaming caller.
	bridgeStream := (bridge || chatResponsesBridge || anthropicBridge) && req.Stream && !jsonValidation && s.cfg.Server.Streaming.Translator != "synthesized"
	nativeStream := nativeStreamEligible(req, callerDialect, outDialect) && s.cfg.Server.Streaming.Translator != "synthesized"
	if req.Stream {
		rc.rec.StreamMode = "synthesized"
		if bridgeStream {
			rc.rec.StreamMode = "chat_upstream_to_responses_caller"
			if chatResponsesBridge {
				rc.rec.StreamMode = "responses_upstream_to_chat_caller"
			}
		}
		if anthropicBridge && bridgeStream {
			rc.rec.StreamMode = strings.ReplaceAll(outDialect, "-", "_") + "_upstream_to_" + strings.ReplaceAll(callerDialect, "-", "_") + "_caller"
		}
		if nativeStream {
			rc.rec.StreamMode = "native_same_dialect"
		}
	}
	chatResponsesSession := bridgeSessionLookup{}
	var upReqBody []byte
	var err error
	if rc.rec.Endpoint == "responses.compact" {
		body := providerPassthroughBody(req)
		body["model"] = target.Model
		upReqBody, err = json.Marshal(body)
	} else if openAIToolsBridge {
		upReqBody, err = encodeOpenAIToolsToAnthropic(target.Model, callerDialect, req, target)
	} else if bridge {
		bridgeReq := *req
		bridgeReq.Stream = bridgeStream
		upReqBody, err = encodeResponsesToChatBridge(target.Model, &bridgeReq, target)
	} else if passthrough {
		upReqBody, err = encodeToolPassthrough(outDialect, target.Model, req, target)
	} else if chatResponsesBridge {
		chatResponsesSession = s.chatToResponsesBridgeSession(ctx, rc, groupName, target, attemptIndex)
		bridgeReq := *req
		bridgeReq.Stream = bridgeStream
		upReqBody, err = encodeChatToResponsesBridge(target.Model, &bridgeReq, target, chatResponsesSession.PreviousResponseID)
	} else if callerDialect == "anthropic" && anthropicToolsBridgeEnabled(target, outDialect) {
		upReqBody, err = encodeAnthropicToolsBridge(target.Model, req, target, outDialect, provider)
	} else {
		upReq := req
		if translatedOpenAI && outDialect == "anthropic" {
			// A Chat caller's leading system messages are folded into req.System,
			// so both dialects must transmit the canonical instruction the filter
			// and cache identity saw, not the raw field (#645).
			copyReq := *upReq
			copyReq.System = targetInstruction(upReq, callerDialect, "anthropic")
			upReq = &copyReq
		}
		if jsonObject {
			// The JSON-object directive is router-added instruction text; apply it
			// after the canonical instruction so it is never discarded.
			copyReq := *upReq
			copyReq.System = strings.TrimSpace(upReq.System + "\nReturn only a valid JSON object. Do not use Markdown fences or any text outside the object.")
			upReq = &copyReq
		}
		upReqBody, err = encodeUpstreamForTarget(outDialect, target.Model, upReq, target)
	}
	// Responses→Chat has no stored Responses resource. Send false when the
	// caller or target requests it, unless the target explicitly declares
	// that it rejects the parameter and relies on its no-store default.
	// Bedrock's internal Chat-shaped adapter is a Messages transport.
	if err == nil && callerDialect == "openai-responses" && outDialect == "openai-chat" && !isBedrock(provider) && (responsesExplicitNoStore(req) || target.ForceStoreFalse) {
		var chatBody map[string]any
		if err = json.Unmarshal(upReqBody, &chatBody); err == nil {
			if supportsAnyCapability(target.RequestShapeSupport.UnsupportedRequestFeatures, "store") {
				delete(chatBody, "store")
			} else {
				chatBody["store"] = false
			}
			upReqBody, err = json.Marshal(chatBody)
		}
	}
	if err == nil && len(droppedSamplingFields) > 0 {
		var body map[string]any
		if err = json.Unmarshal(upReqBody, &body); err == nil {
			for _, field := range droppedSamplingFields {
				delete(body, field)
			}
			upReqBody, err = json.Marshal(body)
		}
	}
	attempt.RequestBytes = int64(len(upReqBody))
	if err != nil {
		attempt.ErrorClass = "encode_error"
		attempt.ErrorMessage = err.Error()
		return nil, attempt, upstreamError{Class: "encode_error", Message: err.Error(), Err: err}
	}
	if nativeStream || (anthropicBridge && bridgeStream) {
		upReqBody, err = enableNativeUpstreamStream(upReqBody, req, outDialect, supportsAnyCapability(target.RequestShapeSupport.UnsupportedRequestFeatures, "stream_options"))
		if err != nil {
			attempt.ErrorClass = "encode_error"
			attempt.ErrorMessage = err.Error()
			return nil, attempt, upstreamError{Class: "encode_error", Message: err.Error(), Err: err}
		}
	}
	if anthropicBridge && bridgeStream && normalizeDialect(outDialect) == "openai-chat" {
		var body map[string]any
		if err = json.Unmarshal(upReqBody, &body); err != nil {
			return nil, attempt, err
		}
		body["stream_options"] = map[string]any{"include_usage": true}
		upReqBody, err = json.Marshal(body)
		if err != nil {
			return nil, attempt, err
		}
	}
	endpoint, err := upstreamEndpoint(provider.BaseURL, outDialect, target)
	if err == nil && rc.rec.Endpoint == "responses.compact" {
		var u *url.URL
		u, err = url.Parse(endpoint)
		if err == nil {
			u.Path += "/compact"
			endpoint = u.String()
		}
	}
	if err != nil {
		attempt.ErrorClass = "endpoint_error"
		attempt.ErrorMessage = err.Error()
		return nil, attempt, upstreamError{Class: "endpoint_error", Message: err.Error(), Err: err}
	}
	s.recordTranslationShapeTelemetry(rc, req, target, provider, outDialect, endpoint, attemptIndex, upReqBody)
	if provider.UpstreamKind == "vllm" {
		if outDialect != "openai-chat" && outDialect != "openai-responses" {
			attempt.ErrorClass = "encode_error"
			attempt.ErrorMessage = "upstream cache isolation requires an OpenAI-compatible request"
			return nil, attempt, upstreamError{Class: attempt.ErrorClass, Message: attempt.ErrorMessage}
		}
		shareWithinProject := projectSharesCache(s.cfg, callerProject(rc.caller.cfg))
		upReqBody, err = injectTenantCacheSalt(upReqBody, provider, rc.caller, s.cacheSaltKey, shareWithinProject)
		if err != nil {
			attempt.ErrorClass = "encode_error"
			attempt.ErrorMessage = "upstream cache isolation unavailable"
			return nil, attempt, upstreamError{Class: "encode_error", Message: attempt.ErrorMessage}
		}
		attempt.RequestBytes = int64(len(upReqBody))
	}
	attemptCtx := ctx
	var cancel context.CancelFunc
	if attempt.AttemptTimeoutMS > 0 {
		attemptCtx, cancel = context.WithTimeout(ctx, time.Duration(attempt.AttemptTimeoutMS)*time.Millisecond)
	}
	start := time.Now()
	httpReq, err := http.NewRequestWithContext(attemptCtx, http.MethodPost, endpoint, bytes.NewReader(upReqBody))
	if err != nil {
		if cancel != nil {
			cancel()
		}
		attempt.DurationMS = durationMillis(time.Since(start))
		attempt.ErrorClass = "request_build_error"
		attempt.ErrorMessage = err.Error()
		return nil, attempt, upstreamError{Class: "request_build_error", Message: err.Error(), Err: err}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	// Default outbound identity; provider.Headers User-Agent wins if set.
	httpReq.Header.Set("User-Agent", "metrum-ai-router/"+buildinfo.Version)
	for name, value := range provider.Headers {
		httpReq.Header.Set(name, value)
	}
	if provider.PropagateTrace == nil || *provider.PropagateTrace {
		httpReq.Header.Set("X-Request-Id", rc.id)
		if traceparent := rc.correlation.traceparent(); traceparent != "" {
			httpReq.Header.Set("traceparent", traceparent)
		}
	} else {
		httpReq.Header.Del("X-Request-Id")
		httpReq.Header.Del("traceparent")
	}
	forwardRouterVia(httpReq.Header, rc.via)
	httpReq.Header.Del("Anthropic-Beta")
	if outDialect == "anthropic" {
		if beta := permittedBetas(req.CallerBetas, target.AllowedBetas); beta != "" {
			httpReq.Header.Set("Anthropic-Beta", beta)
		}
	}
	if provider.APIKey != "" {
		switch upstreamAuthScheme(provider, outDialect) {
		case "x-api-key":
			httpReq.Header.Set("X-API-Key", provider.APIKey)
			httpReq.Header.Set("Anthropic-Version", "2023-06-01")
		case "x-goog-api-key":
			httpReq.Header.Set("X-Goog-Api-Key", provider.APIKey)
		case "replicate":
			httpReq.Header.Set("Authorization", "Bearer "+provider.APIKey)
			httpReq.Header.Set("Prefer", "wait=60")
		default:
			httpReq.Header.Set("Authorization", "Bearer "+provider.APIKey)
			if outDialect == "anthropic" {
				httpReq.Header.Set("Anthropic-Version", "2023-06-01")
			}
		}
	}
	// Router-added latency (#159): monotonic ms from receiveAt to httptrace
	// WroteRequest. Persisted as request_trace_events event
	// router_upstream_wrote_request with duration_ms. Join with router_receive.
	var wroteRequestMS int64
	var wroteRequestSeen bool
	if rc != nil && !rc.receiveAt.IsZero() {
		receiveAt := rc.receiveAt
		httpReq = httpReq.WithContext(httptrace.WithClientTrace(httpReq.Context(), &httptrace.ClientTrace{
			WroteRequest: func(info httptrace.WroteRequestInfo) {
				wroteRequestMS = time.Since(receiveAt).Milliseconds()
				wroteRequestSeen = true
			},
		}))
	}
	var httpResp *http.Response
	// A provider that rejects the output-cap field it was sent names the other
	// field in its 400 (#778). Retry that exact case once with the other field;
	// every other error path is unchanged.
	var preReadErrBody []byte
	readErrBody := func() []byte {
		if preReadErrBody != nil {
			raw := preReadErrBody
			preReadErrBody = nil
			return raw
		}
		raw, _ := io.ReadAll(io.LimitReader(httpResp.Body, int64(s.diagnosticMaxErrorBytes())))
		_ = httpResp.Body.Close()
		return raw
	}
	capFieldRetried := false
	for {
		if isBedrock(provider) {
			httpResp, err = bedrockDo(attemptCtx, target.Region, upReqBody, s.httpClient)
		} else {
			httpResp, err = s.httpClient.Do(httpReq)
		}
		if err != nil || isBedrock(provider) || outDialect != "openai-chat" || httpResp == nil {
			break
		}
		if capFieldRetried || httpResp.StatusCode != http.StatusBadRequest {
			break
		}
		preReadErrBody, _ = io.ReadAll(io.LimitReader(httpResp.Body, int64(s.diagnosticMaxErrorBytes())))
		_ = httpResp.Body.Close()
		nextBody, nextField, ok := outputTokenFieldRetryBody(upReqBody, preReadErrBody)
		if !ok {
			break
		}
		// Reuse the prepared request (headers, auth, trace) with the swapped body.
		retryReq := httpReq.Clone(httpReq.Context())
		retryReq.Body = io.NopCloser(bytes.NewReader(nextBody))
		retryReq.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(nextBody)), nil
		}
		retryReq.ContentLength = int64(len(nextBody))
		if rc != nil {
			rc.trace("output_token_field_retry", "provider rejected the output cap field; retried with "+nextField, target, attemptIndex, 0, "", false, 0)
		}
		httpReq = retryReq
		upReqBody = nextBody
		preReadErrBody = nil
		capFieldRetried = true
	}
	if wroteRequestSeen {
		errorClass := ""
		if err != nil {
			errorClass = "upstream_do_error"
		}
		rc.trace("router_upstream_wrote_request", "router_added_latency receive_to_wrote_request", target, attemptIndex, 0, errorClass, false, wroteRequestMS)
	}
	if err != nil {
		if cancel != nil {
			cancel()
		}
		attempt.DurationMS = durationMillis(time.Since(start))
		upErr := classifyContextOrNetworkError(ctx, attemptCtx, err)
		attempt.ErrorClass = upErr.Class
		attempt.ErrorMessage = upErr.Message
		attempt.Retryable = upErr.Retryable
		attempt.TimedOut = upErr.TimedOut
		attempt.ClientCanceled = upErr.Canceled
		return nil, attempt, upErr
	}
	attempt.StatusCode = httpResp.StatusCode
	if httpResp.StatusCode == http.StatusTooManyRequests || httpResp.StatusCode >= 500 {
		raw := readErrBody()
		if cancel != nil {
			cancel()
		}
		upErr := classifyUpstreamStatus(httpResp.StatusCode, raw)
		upErr.RetryAfter = parseRetryAfterHeader(httpResp.Header.Get("Retry-After"), time.Now().UTC())
		if provider.UpstreamKind == "router" && trustedRouterRateLimit(httpResp.StatusCode, raw, upErr.Class) {
			upErr.Class = "upstream_rate_limited"
			upErr.TrustedRouterRateLimit = true
			upErr.RetryAfter = trustedRouterRetryAfter(httpResp.Header.Get("Retry-After"), time.Now().UTC())
			upErr.TrustedRetryAfterHeader = validTrustedRetryAfterHeader(httpResp.Header.Get("Retry-After"))
			upErr.Message = "trusted upstream router rate limited the request"
		}
		upErr.Details = s.extractUpstreamErrorDetails(raw, httpResp.StatusCode, upErr.Class, attemptIndex, attempt.TS)
		upErr.Details = append(upErr.Details, attempt.ErrorDetails...)
		for i := range upErr.Details {
			upErr.Details[i].Seq = i + 1
		}
		attempt.DurationMS = durationMillis(time.Since(start))
		attempt.ResponseBytes = int64(len(raw))
		attempt.ErrorClass = upErr.Class
		attempt.ErrorMessage = upErr.Message
		attempt.Retryable = upErr.Retryable
		attempt.RetryAfterMS = durationMillis(upErr.RetryAfter)
		attempt.ErrorDetails = upErr.Details
		upErr.ResponseLen = attempt.ResponseBytes
		return nil, attempt, upErr
	}
	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		raw := readErrBody()
		if cancel != nil {
			cancel()
		}
		upErr := classifyUpstreamStatus(httpResp.StatusCode, raw)
		upErr.RetryAfter = parseRetryAfterHeader(httpResp.Header.Get("Retry-After"), time.Now().UTC())
		upErr.Details = s.extractUpstreamErrorDetails(raw, httpResp.StatusCode, upErr.Class, attemptIndex, attempt.TS)
		upErr.Details = append(upErr.Details, attempt.ErrorDetails...)
		for i := range upErr.Details {
			upErr.Details[i].Seq = i + 1
		}
		attempt.DurationMS = durationMillis(time.Since(start))
		attempt.ResponseBytes = int64(len(raw))
		attempt.ErrorClass = upErr.Class
		attempt.ErrorMessage = upErr.Message
		attempt.Retryable = upErr.Retryable
		attempt.RetryAfterMS = durationMillis(upErr.RetryAfter)
		attempt.ErrorDetails = upErr.Details
		upErr.ResponseLen = attempt.ResponseBytes
		return nil, attempt, upErr
	}
	if nativeStream || bridgeStream {
		if !contentTypeIsSSE(httpResp.Header) {
			_ = httpResp.Body.Close()
			if cancel != nil {
				cancel()
			}
			attempt.ErrorClass = "upstream_protocol_error"
			attempt.ErrorMessage = "upstream returned a non-SSE body for a stream request"
			return nil, attempt, upstreamError{Class: attempt.ErrorClass, Message: attempt.ErrorMessage}
		}
		maxResponseBytes := int64(s.cfg.Server.Upstream.MaxResponseBytes)
		if maxResponseBytes <= 0 {
			maxResponseBytes = 32 << 20
		}
		proxy := proxyNativeSSE
		if bridgeStream {
			proxy = proxyChatUpstreamToResponsesCallerSSE
		}
		if normalizeDialect(outDialect) == "openai-responses" {
			proxy = proxyResponsesSSE
			if bridgeStream {
				proxy = proxyResponsesUpstreamToChatCallerSSE
			}
		}
		if anthropicBridge {
			proxy = anthropicBridgeProxy(callerDialect, requestRequiresReasoning(req))
		}
		// Opaque reasoning provenance (#622): bind values in streamed frames.
		rc.wrapStreamFrame = nil
		if s.provenance.wraps() {
			scope := provenanceScope
			streamStats := &rc.provenanceStats
			rc.wrapStreamFrame = func(frame []byte) []byte {
				return s.provenance.wrapOutboundFrame(frame, scope, time.Now().UTC(), streamStats)
			}
		}
		// Experiment profiles (#379): scope-matched requests deliver through a
		// pacing writer that injects the configured TTFT delay and output
		// pacing. Every other request keeps the original writer untouched.
		pw := w
		var pacer *experimentPacer
		if rc != nil {
			callerID := ""
			if rc.caller != nil {
				callerID = rc.caller.cfg.ID
			}
			if profile, profileName, ok := resolveExperimentProfile(s.cfg.Server.ExperimentProfiles, callerID, groupName, target.Provider+"/"+target.Model); ok {
				pacer = newExperimentPacer(profile, profileName, rc.id)
				rc.pacedUpstreamStream = true
				rc.trace("experiment_profile_applied", "profile="+profileName+" hash="+pacer.hash, target, attemptIndex, 0, "", false, 0)
				pw = &experimentPacingWriter{ResponseWriter: w, ctx: attemptCtx, pacer: pacer}
			}
		}
		if rc != nil && rc.affinity != nil && normalizeDialect(outDialect) == "openai-responses" {
			// The stream itself must be attributed to the attempt target that
			// actually serves it, including after a fallback.
			s.bindResponsesAffinityTarget(rc, req, target, outDialect)
		}
		// A stream that stops producing data must not hold the caller for the
		// whole upstream timeout (#759): the idle reader closes the upstream
		// body after stream_idle_timeout_ms without a read, which ends the
		// response with a clear attempt error instead of a silent stall.
		streamBody := httpResp.Body
		if group, ok := s.cfg.Models[groupName]; ok {
			holdConfig := group.ToolRouting.Streaming
			schemaValidationOptIn := holdConfig.HoldUntilValidated
			firewallMode := strings.ToLower(strings.TrimSpace(s.cfg.Server.ToolFirewall.Mode))
			firewallStreamInspection := firewallMode == toolFirewallEnforce
			firewallShadowObservation := firewallMode == toolFirewallShadow
			dlpToolCalls := rc.secretStreamDLP != nil && len(req.Tools) > 0
			if firewallStreamInspection && !holdConfig.HoldUntilValidated {
				// Firewall enforcement adds only its bounded call inspection; it
				// does not opt the model group into schema validation.
				holdConfig = ToolRoutingStreamingConfig{HoldUntilValidated: true, HoldTimeoutMS: 30000, HoldMaxBytes: 1 << 20}
			}
			if schemaValidationOptIn && len(req.Tools) == 0 && !firewallStreamInspection {
				// A schema-only hold cannot validate calls when the request offers
				// no tools. Shadow mode must never create a serving hold.
				holdConfig = ToolRoutingStreamingConfig{}
			}
			if holdConfig.HoldUntilValidated {
				rc.streamToolCallHold = newStreamToolCallHold(holdConfig, req.Tools, group.ToolRouting.validationOptions(), s.lineBufferBudget)
				if !schemaValidationOptIn {
					rc.streamToolCallHold.inspectors = nil
				}
				// Preserve the inspection order: schema (when opted in), firewall
				// on original arguments, then DLP redaction of calls that will release.
				if firewallStreamInspection || firewallShadowObservation {
					callerID := ""
					if rc.caller != nil {
						callerID = rc.caller.cfg.ID
					}
					rc.streamToolCallHold.inspectors = append(rc.streamToolCallHold.inspectors, firewallToolCallInspector{service: s, rc: rc, callerID: callerID, request: req})
				}
				if dlpToolCalls {
					rc.streamToolCallHold.inspectors = append(rc.streamToolCallHold.inspectors, secretDLPToolCallInspector{dlp: rc.secretStreamDLP})
				}
			}
		}
		streamIdle := s.streamIdleTimeout()
		var idleBody *streamIdleReader
		if streamIdle > 0 || rc.streamToolCallHold != nil {
			idleBody = newStreamIdleReader(httpResp.Body, streamIdle)
			streamBody = idleBody
		}
		if idleBody != nil && rc.streamToolCallHold != nil {
			rc.streamToolCallHold.bindIdleReader(idleBody, streamIdle)
		}
		rc.maxSSELineBytes = s.cfg.Server.Streaming.MaxSSELineBytes
		rc.lineBufferBudget = s.lineBufferBudget
		if rc.lineBufferBudget != nil {
			rc.lineBufferBudget.SetLimit(int64(s.cfg.Server.Streaming.MaxInflightLineBytes))
		}
		streamResult, streamErr := proxy(attemptCtx, pw, streamBody, outDialect, target.Model, maxResponseBytes, rc, s.identifiers)
		if pacer != nil && pacer.injectedMS > 0 && rc != nil {
			rc.trace("experiment_profile_pacing", fmt.Sprintf("profile=%s hash=%s injected_ms=%.0f", pacer.name, pacer.hash, pacer.injectedMS), target, attemptIndex, 0, "", false, int64(pacer.injectedMS))
		}
		if idleBody != nil {
			_ = idleBody.Close()
		}
		_ = httpResp.Body.Close()
		if cancel != nil {
			cancel()
		}
		attempt.DurationMS = durationMillis(time.Since(start))
		attempt.ResponseBytes = streamResult.Bytes
		attempt.ReasoningTokens = streamResult.Response.Usage.ReasoningTokens
		if streamErr != nil {
			upErr := classifyError(streamErr)
			if errors.Is(streamErr, errStreamToolCallHoldTimeout) {
				upErr = upstreamError{
					Class: "tool_call_hold_timeout", Message: "tool-call inspection hold timed out",
					TimedOut: true, Fallbackable: false, Err: streamErr,
				}
			} else if errors.Is(streamErr, errStreamIdleTimeout) {
				// A clear, classifiable timeout with its own message; the
				// attempt and usage rows record it.
				upErr = upstreamError{
					Class:     "upstream_timeout",
					Message:   "stream idle timeout: upstream stream made no progress within the configured stream_idle_timeout_ms",
					Retryable: !streamResult.Committed,
					TimedOut:  true,
					Err:       streamErr,
				}
			}
			upErr.Committed = streamResult.Committed
			if streamResult.Response != nil {
				upErr.PartialText = streamResult.Response.Text
			}
			if streamResult.Response != nil && totalTokens(streamResult.Response.Usage) > 0 {
				usage := streamResult.Response.Usage
				upErr.PartialUsage = &usage
			}
			attempt.ErrorClass = upErr.Class
			attempt.ErrorMessage = upErr.Message
			attempt.Retryable = upErr.Retryable
			attempt.TimedOut = upErr.TimedOut
			attempt.ClientCanceled = upErr.Canceled
			return nil, attempt, upErr
		}
		if chatResponsesBridge {
			s.setChatToResponsesBridgeSession(ctx, rc, chatResponsesSession, target, streamResult.Response.ID, attemptIndex)
		}
		return streamResult.Response, attempt, nil
	}
	raw, oversized, err := s.readUpstreamSuccessBody(httpResp.Body)
	_ = httpResp.Body.Close()
	if cancel != nil {
		cancel()
	}
	if err != nil {
		attempt.DurationMS = durationMillis(time.Since(start))
		attempt.ErrorClass = "read_error"
		attempt.ErrorMessage = err.Error()
		attempt.Retryable = true
		return nil, attempt, upstreamError{Class: "read_error", Message: err.Error(), Retryable: true, Err: err}
	}
	if oversized {
		attempt.DurationMS = durationMillis(time.Since(start))
		attempt.ResponseBytes = int64(len(raw))
		attempt.ErrorClass = "upstream_response_too_large"
		attempt.ErrorMessage = "upstream response exceeded configured size limit"
		attempt.Retryable = false
		return nil, attempt, upstreamError{Class: "upstream_response_too_large", Message: "upstream response exceeded configured size limit", Retryable: false, ResponseLen: attempt.ResponseBytes}
	}
	attempt.DurationMS = durationMillis(time.Since(start))
	attempt.ResponseBytes = int64(len(raw))
	// Opaque reasoning provenance (#622): bind provider-owned values to the
	// served target before they are decoded and returned to the caller.
	if s.provenance.wraps() {
		var wrapStats reasoningProvenanceStats
		raw = s.provenance.wrapOutboundRaw(raw, provenanceScope, time.Now().UTC(), &wrapStats)
		if !wrapStats.empty() {
			mergeProvenanceStats(&rc.provenanceStats, wrapStats)
			rc.trace("reasoning_provenance_outbound", wrapStats.summary(), target, attemptIndex, 0, "", false, 0)
		}
	}
	if bridge {
		resp, err := decodeResponsesToChatBridge(raw, target.Model)
		if err != nil {
			attempt.ErrorClass = "decode_error"
			attempt.ErrorMessage = err.Error()
			attempt.Retryable = true
			return nil, attempt, upstreamError{Class: "decode_error", Message: err.Error(), Retryable: true, Err: err}
		}
		attempt.ReasoningTokens = resp.Usage.ReasoningTokens
		return resp, attempt, nil
	}
	if passthrough {
		resp, err := decodeToolPassthrough(outDialect, raw, target.Model)
		if err != nil {
			attempt.ErrorClass = "decode_error"
			attempt.ErrorMessage = err.Error()
			attempt.Retryable = true
			return nil, attempt, upstreamError{Class: "decode_error", Message: err.Error(), Retryable: true, Err: err}
		}
		attempt.ReasoningTokens = resp.Usage.ReasoningTokens
		return resp, attempt, nil
	}
	if chatResponsesBridge {
		resp, err := decodeChatToResponsesBridgeResponse(raw, target.Model)
		if err != nil {
			attempt.ErrorClass = "decode_error"
			attempt.ErrorMessage = err.Error()
			attempt.Retryable = true
			return nil, attempt, upstreamError{Class: "decode_error", Message: err.Error(), Retryable: true, Err: err}
		}
		s.setChatToResponsesBridgeSession(ctx, rc, chatResponsesSession, target, resp.ID, attemptIndex)
		attempt.ReasoningTokens = resp.Usage.ReasoningTokens
		return resp, attempt, nil
	}
	var resp *IRResponse
	if openAIToolsBridge {
		resp, err = decodeAnthropicToolsToOpenAI(raw, callerDialect, target.Model, s.identifiers)
	} else if callerDialect == "anthropic" && anthropicToolsBridgeEnabled(target, outDialect) {
		resp, err = decodeAnthropicToolsBridge(outDialect, raw, target.Model, s.identifiers)
	} else {
		resp, err = decodeUpstreamResponse(outDialect, raw, target.Model)
	}
	if err != nil {
		attempt.ErrorClass = "decode_error"
		attempt.ErrorMessage = err.Error()
		attempt.Retryable = true
		return nil, attempt, upstreamError{Class: "decode_error", Message: err.Error(), Retryable: true, Err: err}
	}
	if requestRequiresReasoning(req) && anthropicBridge {
		attachBridgeReasoning(resp, raw, outDialect, callerDialect)
	}
	attempt.ReasoningTokens = resp.Usage.ReasoningTokens
	return resp, attempt, nil
}

func (s *Service) readUpstreamSuccessBody(body io.Reader) ([]byte, bool, error) {
	limit := int64(32 << 20)
	if s != nil && s.cfg != nil && s.cfg.Server.Upstream.MaxResponseBytes > 0 {
		limit = int64(s.cfg.Server.Upstream.MaxResponseBytes)
	}
	raw, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(raw)) > limit {
		return raw[:limit], true, nil
	}
	return raw, false, nil
}

func (s *Service) attemptTimeoutMS(groupName string, target Target) int {
	if target.TimeoutMS > 0 {
		return target.TimeoutMS
	}
	if group, ok := s.cfg.Models[groupName]; ok && group.AttemptTimeoutMS > 0 {
		return group.AttemptTimeoutMS
	}
	return s.cfg.Server.Upstream.DefaultAttemptTimeoutMS
}

func endpointHost(baseURL string) string {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return ""
	}
	return parsed.Host
}

func (s *Service) validateImageURLsForUpstream(ctx context.Context, req *IRRequest) error {
	if s == nil || s.cfg == nil || s.cfg.Server.Upstream.AllowPrivateImageURLs || req == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := s.imageURLDNSTimeout
	if timeout <= 0 {
		timeout = defaultImageURLDNSTimeout
	}
	resolveCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for _, imageURL := range requestImageURLs(req) {
		if err := validateImageURL(resolveCtx, imageURL, s.imageURLLookup); err != nil {
			return err
		}
	}
	return nil
}

func requestImageURLs(req *IRRequest) []string {
	if req == nil {
		return nil
	}
	var out []string
	collect := func(parts []IRContentPart) {
		for _, part := range parts {
			if part.Type == "image" && strings.TrimSpace(part.ImageURL) != "" {
				out = append(out, strings.TrimSpace(part.ImageURL))
			}
		}
	}
	collect(req.InputParts)
	for _, msg := range req.Messages {
		collect(msg.Parts)
	}
	return out
}

func validateImageURL(ctx context.Context, raw string, lookup egressLookupIPFunc) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return imageURLValidationError{class: "image_url_forbidden", message: "image URL is invalid"}
	}
	return validateImageURLAddress(ctx, parsed, lookup)
}

func validateImageURLAddress(ctx context.Context, parsed *url.URL, lookup egressLookupIPFunc) error {
	switch strings.ToLower(parsed.Scheme) {
	case "data":
		return nil
	case "http", "https":
	default:
		return imageURLValidationError{class: "image_url_forbidden", message: "image URL scheme is not allowed"}
	}
	host := parsed.Hostname()
	if host == "" {
		return imageURLValidationError{class: "image_url_forbidden", message: "image URL host is required"}
	}
	if strings.EqualFold(host, "localhost") {
		return imageURLValidationError{class: "image_url_forbidden", message: "image URL host is not allowed"}
	}
	if ip := net.ParseIP(host); ip != nil {
		if privateImageIP(ip) {
			return imageURLValidationError{class: "image_url_forbidden", message: "image URL host is not allowed"}
		}
		return nil
	}
	if lookup == nil {
		lookup = defaultEgressLookupIP
	}
	addrs, err := lookup(ctx, host)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return imageURLValidationError{class: "image_url_dns_timeout", message: "image URL host resolution timed out"}
	}
	if err != nil || len(addrs) == 0 {
		return imageURLValidationError{class: "image_url_dns_failure", message: "image URL host could not be resolved"}
	}
	for _, addr := range addrs {
		if privateImageIP(addr) {
			return imageURLValidationError{class: "image_url_forbidden", message: "image URL host resolves to a private or reserved address"}
		}
	}
	return nil
}

type imageURLValidationError struct {
	class   string
	message string
}

func (e imageURLValidationError) Error() string {
	return e.message
}

func imageURLValidationErrorClass(err error) string {
	var validationErr imageURLValidationError
	if errors.As(err, &validationErr) && validationErr.class != "" {
		return validationErr.class
	}
	return "image_url_forbidden"
}

func privateImageIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if !ip.IsGlobalUnicast() {
		return true
	}
	for _, network := range reservedImageURLNetworks {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

var reservedImageURLNetworks = mustParseCIDRs([]string{
	"0.0.0.0/8",
	"10.0.0.0/8",
	"100.64.0.0/10",
	"127.0.0.0/8",
	"169.254.0.0/16",
	"172.16.0.0/12",
	"192.0.0.0/24",
	"192.0.2.0/24",
	"192.168.0.0/16",
	"198.18.0.0/15",
	"198.51.100.0/24",
	"203.0.113.0/24",
	"224.0.0.0/4",
	"240.0.0.0/4",
	"255.255.255.255/32",
	"::/128",
	"::1/128",
	"64:ff9b::/96",
	"64:ff9b:1::/48",
	"100::/64",
	"2001::/23",
	"2001:db8::/32",
	"2002::/16",
	"fc00::/7",
	"fe80::/10",
	"ff00::/8",
})

func mustParseCIDRs(cidrs []string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, cidr := range cidrs {
		_, network, err := net.ParseCIDR(cidr)
		if err != nil {
			panic(err)
		}
		out = append(out, network)
	}
	return out
}

func (s *Service) diagnosticMaxErrorBytes() int {
	if s == nil || s.cfg == nil || s.cfg.Server.Diagnostics.MaxErrorBytes <= 0 {
		return 2048
	}
	return s.cfg.Server.Diagnostics.MaxErrorBytes
}

func classifyUpstreamStatus(status int, raw []byte) upstreamError {
	class := statusErrorClass(status, raw)
	return upstreamError{
		Class:        class,
		Message:      upstreamStatusMessage(status, raw, class),
		StatusCode:   status,
		Retryable:    class == "upstream_quota_exhausted" || class == "upstream_rate_limited" || class == "upstream_timeout" || (status >= 500 && status != http.StatusLoopDetected),
		Fallbackable: upstreamAccessFailureFallbackable(class) || class == "upstream_unsupported_field",
	}
}

func statusErrorClass(status int, raw []byte) string {
	switch {
	case status == http.StatusLoopDetected:
		return "upstream_loop_detected"
	case upstreamBodyIndicatesQuotaExhausted(status, raw):
		return "upstream_quota_exhausted"
	case status == http.StatusTooManyRequests:
		return "upstream_rate_limited"
	case upstreamBodyIndicatesAuthFailure(status, raw):
		return "upstream_auth_failed"
	case upstreamBodyIndicatesModelAccessDenied(status, raw):
		return "upstream_model_access_denied"
	case upstreamBodyIndicatesEntitlementFailure(status, raw):
		return "upstream_entitlement_failed"
	case (status == http.StatusBadRequest || status == http.StatusUnprocessableEntity) && upstreamBodyIndicatesUnsupportedSamplingField(raw):
		return "upstream_unsupported_field"
	case status == http.StatusUnauthorized:
		return "upstream_auth_failed"
	case status == http.StatusForbidden:
		return "upstream_access_denied"
	case status == http.StatusNotFound:
		return "upstream_model_access_denied"
	case status == http.StatusRequestTimeout:
		return "upstream_timeout"
	case status == http.StatusRequestEntityTooLarge:
		return "upstream_request_too_large"
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		return "upstream_bad_request"
	case status >= 500:
		return "upstream_status_5xx"
	default:
		return "upstream_status"
	}
}

func upstreamBodyIndicatesUnsupportedSamplingField(raw []byte) bool {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false
	}
	var providerErr map[string]json.RawMessage
	if err := json.Unmarshal(payload["error"], &providerErr); err != nil {
		// Some OpenAI-compatible providers put the error fields at the root.
		providerErr = payload
	}
	var param, code string
	_ = json.Unmarshal(providerErr["param"], &param)
	_ = json.Unmarshal(providerErr["code"], &code)
	param = strings.ToLower(strings.TrimSpace(param))
	if param != "temperature" && param != "top_p" {
		return false
	}
	code = strings.ToLower(strings.TrimSpace(code))
	return code == "" || code == "unsupported_value" || code == "unsupported_parameter" || code == "unsupported_field" || code == "unknown_parameter"
}

func upstreamAccessFailureFallbackable(class string) bool {
	switch class {
	case "upstream_access_denied", "upstream_entitlement_failed", "upstream_model_access_denied":
		return true
	default:
		return false
	}
}

func upstreamStatusMessage(status int, raw []byte, class string) string {
	if class == "upstream_quota_exhausted" {
		return fmt.Sprintf("upstream status %d upstream provider quota, credits, or billing limit exhausted", status)
	}
	if upstreamAccessFailureFallbackable(class) || class == "upstream_auth_failed" {
		return fmt.Sprintf("upstream status %d upstream provider access, authorization, or entitlement failed", status)
	}
	msg := fmt.Sprintf("upstream status %d", status)
	snippet := strings.TrimSpace(string(raw))
	if snippet == "" {
		return msg
	}
	return msg + ": " + snippet
}

func upstreamBodyIndicatesQuotaExhausted(status int, raw []byte) bool {
	text := strings.ToLower(strings.TrimSpace(string(raw)))
	if status == http.StatusPaymentRequired {
		return true
	}
	if text == "" {
		return false
	}
	normalized := strings.NewReplacer("-", "_", " ", "_").Replace(text)
	quotaMarkers := []string{
		"insufficient_quota",
		"quota_exceeded",
		"quota_exhausted",
		"billing_hard_limit_reached",
		"billing_not_active",
		"billing_disabled",
		"billing_limit",
		"insufficient_credit",
		"insufficient_credits",
		"not_enough_credit",
		"not_enough_credits",
		"credit_exhausted",
		"credits_exhausted",
		"credit_balance",
		"exhausted_credit",
		"exhausted_credits",
		"insufficient_balance",
		"balance_exhausted",
		"balance_too_low",
		"payment_required",
		"payment_method",
		"spend_limit",
		"usage_limit",
		"account_balance",
	}
	for _, marker := range quotaMarkers {
		if strings.Contains(normalized, marker) {
			return true
		}
	}
	return false
}

func upstreamBodyIndicatesAuthFailure(status int, raw []byte) bool {
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		return false
	}
	normalized := normalizedUpstreamErrorText(raw)
	if normalized == "" {
		return false
	}
	markers := []string{
		"invalid_api_key",
		"invalid_key",
		"api_key_invalid",
		"authentication_failed",
		"invalid_auth",
		"invalid_token",
		"missing_api_key",
		"unauthorized_api_key",
	}
	for _, marker := range markers {
		if strings.Contains(normalized, marker) {
			return true
		}
	}
	return false
}

func upstreamBodyIndicatesEntitlementFailure(status int, raw []byte) bool {
	if status != http.StatusForbidden {
		return false
	}
	normalized := normalizedUpstreamErrorText(raw)
	if normalized == "" {
		return false
	}
	markers := []string{
		"entitlement",
		"not_entitled",
		"insufficient_permission",
		"permission_denied",
		"permission_required",
		"account_not_authorized",
		"not_enabled",
		"requires_approval",
		"project_restricted",
		"region_restricted",
		"privacy",
		"policy_block",
		"access_denied",
	}
	for _, marker := range markers {
		if strings.Contains(normalized, marker) {
			return true
		}
	}
	return false
}

func upstreamBodyIndicatesModelAccessDenied(status int, raw []byte) bool {
	if status != http.StatusForbidden && status != http.StatusNotFound {
		return false
	}
	normalized := normalizedUpstreamErrorText(raw)
	if normalized == "" {
		return status == http.StatusNotFound
	}
	markers := []string{
		"model_not_found",
		"model_not_available",
		"model_unavailable",
		"model_access",
		"model_access_denied",
		"model_not_enabled",
		"served_model_not_found",
		"not_found_for_model",
		"unknown_model",
	}
	for _, marker := range markers {
		if strings.Contains(normalized, marker) {
			return true
		}
	}
	return status == http.StatusNotFound
}

func normalizedUpstreamErrorText(raw []byte) string {
	text := strings.ToLower(strings.TrimSpace(string(raw)))
	if text == "" {
		return ""
	}
	return strings.NewReplacer("-", "_", " ", "_").Replace(text)
}

func classifyContextError(err error) upstreamError {
	if errors.Is(err, context.Canceled) {
		return upstreamError{Class: "client_canceled", Message: "client canceled request", Canceled: true}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return upstreamError{Class: "upstream_timeout", Message: "upstream request timed out", TimedOut: true, Retryable: true, Err: err}
	}
	return upstreamError{Class: "upstream_error", Message: err.Error(), Retryable: true, Err: err}
}

func classifyContextOrNetworkError(parentCtx, attemptCtx context.Context, err error) upstreamError {
	if parentCtx.Err() != nil {
		return classifyContextError(parentCtx.Err())
	}
	if attemptCtx.Err() != nil {
		return classifyContextError(attemptCtx.Err())
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return classifyContextError(err)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return upstreamError{Class: "upstream_timeout", Message: "upstream request timed out", TimedOut: true, Retryable: true, Err: err}
	}
	return upstreamError{Class: "upstream_network_error", Message: safeUpstreamNetworkErrorMessage(err), Retryable: true, Err: err}
}

func classifyError(err error) upstreamError {
	if err == nil {
		return upstreamError{}
	}
	var upErr upstreamError
	if errors.As(err, &upErr) {
		return upErr
	}
	return upstreamError{Class: "upstream_error", Message: err.Error(), Retryable: true, Err: err}
}

func errorTypeRetryable(errorType string) bool {
	switch errorType {
	case "upstream-timeout", "upstream-rate-limited", "upstream-quota-exhausted", "upstream-capacity-throttled", "upstream-failed":
		return true
	case "concurrency-exceeded", "rpm-exceeded", "tpm-exceeded", "quota-exhausted", "traffic-shaped":
		return true
	default:
		return false
	}
}

func toolPassthrough(callerDialect, outDialect string, req *IRRequest) bool {
	return callerDialect == outDialect && len(req.Tools) > 0 && (outDialect == "openai-responses" || outDialect == "anthropic" || outDialect == "openai-chat")
}

func requestShapePassthrough(callerDialect, outDialect string, req *IRRequest) bool {
	if toolPassthrough(callerDialect, outDialect, req) {
		return true
	}
	// Same-dialect Chat and Anthropic Messages always use the native codec.
	// Chat must retain sampling controls, every choice, logprobs and refusals.
	// The IR re-encoder flattens system blocks and drops thinking, cache_control,
	// document/citation blocks and native fields such as output_config, so a
	// tool-less request must not lose them (issue #94 ANTH-06/09/12).
	if callerDialect == outDialect && (outDialect == "anthropic" || outDialect == "openai-chat") {
		return true
	}
	// Same-dialect OpenAI Responses likewise forwards the caller body and returns
	// the upstream object: the IR re-encoder flattens item-array history, drops
	// opaque reasoning items, replaces the upstream response id (breaking
	// previous_response_id continuation) and reports incomplete responses as
	// completed (issue #94 RESP-07/08).
	if callerDialect == outDialect && outDialect == "openai-responses" {
		return true
	}
	return callerDialect == outDialect && requestHasStructuredOutput(req) && (outDialect == "openai-responses" || outDialect == "openai-chat")
}

func (s *Service) targetsForRequest(rc *requestContext, targets []Target, req *IRRequest, callerDialect string) []Target {
	eligible, _ := s.filterTargetsForRequest(rc, targets, req, callerDialect)
	return eligible
}

// filterTargetsForRequest records bounded reasons from the same decisions used
// to select targets; attribution does not depend on optional telemetry.
func (s *Service) filterTargetsForRequest(rc *requestContext, targets []Target, req *IRRequest, callerDialect string) ([]Target, [][]string) {
	// Counting does not require an inference bridge, tool execution support or
	// room to generate output. In particular compaction counts can exceed the
	// inference context limit; unsupported transports use a marked estimate.
	if rc != nil && rc.rec.RequestKind == "count_tokens" {
		return targets, nil
	}
	estimate := s.requestTokenEstimateForSelection(rc, req, callerDialect)
	out := make([]Target, 0, len(targets))
	var rejected [][]string
	stopRouting := false
	for _, target := range targets {
		if rc != nil && rc.caller != nil {
			if budget, ok := s.projectBudgetConfig(rc.caller.project); ok && !s.projectBudgets.allow(rc.caller.project, budget) {
				rejected = append(rejected, []string{"project-budget-exceeded"})
				stopRouting = true
				continue
			}
		}
		outDialect := targetDialect(s.cfg.Provider[target.Provider], target)
		reasons := s.targetEligibilityReasons(target, req, callerDialect, outDialect, estimate)
		if len(reasons) != 0 {
			rejected = append(rejected, reasons)
			continue
		}
		breaker := s.cfg.Provider[target.Provider].SpendBreaker
		if !s.providerSpend.allow(target.Provider, breaker) {
			rejected = append(rejected, []string{"provider-spend-breaker"})
			if breaker.OnTrip == "stop" {
				stopRouting = true
			}
			continue
		}
		out = append(out, target)
	}
	if stopRouting {
		return nil, rejected
	}
	return out, rejected
}

func (s *Service) projectBudgetConfig(project string) (ProjectBudgetConfig, bool) {
	if s == nil || s.cfg == nil || project == "" {
		return ProjectBudgetConfig{}, false
	}
	for _, item := range s.cfg.Projects {
		if normalizeAccountID(item.ID) == normalizeAccountID(project) {
			return item.Budget, true
		}
	}
	return ProjectBudgetConfig{}, false
}

func isChatToResponsesDialectPair(callerDialect, outDialect string) bool {
	return normalizeDialect(callerDialect) == "openai-chat" && normalizeDialect(outDialect) == "openai-responses"
}

func routingRequirements(req *IRRequest, callerDialect string) []string {
	requirements := requestInputModalities(req)
	if rawValuePresent(req.Raw, "previous_response_id") {
		requirements = append(requirements, "continuation")
	}
	if len(req.Tools) > 0 {
		requirements = append(requirements, "tools", callerDialect+"_tool_passthrough")
	}
	if requestHasStructuredOutput(req) {
		requirements = append(requirements, "structured_outputs")
	}
	if requestRequiresReasoning(req) {
		requirements = append(requirements, "reasoning")
	}
	if req.MaxTokens > 0 {
		requirements = append(requirements, "max_tokens")
	}
	return requirements
}

func targetHonorsExplicitMaxTokens(target Target, req *IRRequest) bool {
	if req == nil || req.MaxTokens <= 0 || target.HonorsMaxTokens == nil {
		return true
	}
	return *target.HonorsMaxTokens
}

func targetSupportsCallerDialect(target Target, req *IRRequest, callerDialect, outDialect string) bool {
	if callerDialect == outDialect {
		return true
	}
	if normalizeDialect(outDialect) == "gemini-generate-content" {
		return normalizeDialect(callerDialect) == "openai-chat" &&
			geminiGenerateContentTextEligible(req)
	}
	if anthropicInboundDialectFilterReason(target, callerDialect, outDialect) != "" {
		return false
	}
	if normalizeDialect(callerDialect) == "openai-chat" && normalizeDialect(outDialect) == "openai-responses" {
		return chatToResponsesBridgeFilterReason(target, req, callerDialect, outDialect) == ""
	}
	if normalizeDialect(callerDialect) == "openai-responses" && normalizeDialect(outDialect) == "openai-chat" {
		return responsesToChatBridgeFilterReason(target, req, callerDialect, outDialect) == ""
	}
	return true
}

func targetSupportsToolsForCallerDialect(target Target, callerDialect, outDialect string) bool {
	if openAIAnthropicToolsBridgeEnabled(target, callerDialect, outDialect) {
		return true
	}
	if callerDialect == "anthropic" && anthropicToolsBridgeEnabled(target, outDialect) {
		return true
	}
	if isChatToResponsesBridge(callerDialect, outDialect, target) {
		return targetSupportsTools(target, "openai-responses")
	}
	if isResponsesToChatBridge(callerDialect, outDialect, target) {
		return targetSupportsTools(target, "openai-chat")
	}
	if callerDialect != outDialect {
		return false
	}
	return targetSupportsTools(target, outDialect)
}

func targetSupportsInputModalities(target Target, required []string) bool {
	targetModalities := defaultModalities(target.InputModalities)
	// An empty legacy list is unset, including after YAML/CLI roundtrips.
	if len(target.Modalities) > 0 {
		targetModalities = target.Modalities
	}
	for _, req := range required {
		if !stringSliceContains(targetModalities, req) {
			return false
		}
	}
	return true
}

func targetSupportsTools(target Target, dialect string) bool {
	return targetSupportsClientTools(target, dialect, false)
}

// targetSupportsExplicitAutoToolChoice reports whether a target accepts the
// explicit tool_choice:"auto" request shape used by capability evidence. This
// is intentionally narrower than targetSupportsClientTools(..., false): tools
// without a caller-supplied tool_choice remain eligible when that is the only
// unsupported feature.
func targetSupportsExplicitAutoToolChoice(target Target, dialect string) bool {
	return targetSupportsClientTools(target, dialect, false) &&
		!supportsAnyCapability(target.RequestShapeSupport.UnsupportedRequestFeatures, "tool_choice")
}

func targetSupportsClientTools(target Target, dialect string, forced bool) bool {
	if supportsAnyCapability(target.RequestShapeSupport.UnsupportedRequestFeatures, "tools") {
		return false
	}
	var supported bool
	switch dialect {
	case "openai-responses":
		supported = supportsAnyCapability(target.ToolSupport.OpenAIResponses, "function")
	case "anthropic":
		supported = supportsAnyCapability(target.ToolSupport.AnthropicMessages, "client_tools")
	case "openai", "openai-chat":
		supported = supportsAnyCapability(target.ToolSupport.OpenAIChat, "tools")
	}
	if !supported || !forced {
		return supported
	}
	if supportsAnyCapability(target.RequestShapeSupport.UnsupportedRequestFeatures, "tool_choice", "forced_tool_choice") {
		return false
	}
	return supportsAnyCapability(targetCapabilityValues(target, dialect), "tool_choice")
}

func requestHasForbiddenProviderHostedTools(req *IRRequest) bool {
	if req == nil {
		return false
	}
	for _, tool := range req.Tools {
		if forbiddenProviderHostedResponsesToolType(stringValue(tool["type"])) || strings.HasPrefix(stringValue(tool["type"]), "web_search_") || genericHostedResponsesToolType(stringValue(tool["type"])) {
			return true
		}
	}
	return false
}

func requestWantsResponsesBackground(req *IRRequest) bool {
	return req != nil && boolValue(req.Raw["background"])
}

func requestWantsWebSocketUpgrade(r *http.Request) bool {
	if r == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket")
}

func forbiddenProviderHostedResponsesToolType(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "mcp", "sse", "file_search", "code_interpreter", "computer_use_preview":
		return true
	default:
		return false
	}
}

func supportsAnyCapability(values []string, capabilities ...string) bool {
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		for _, capability := range capabilities {
			if value == strings.ToLower(strings.TrimSpace(capability)) {
				return true
			}
		}
	}
	return false
}

func targetSupportsStructuredOutput(target Target, callerDialect, outDialect string, required bool) bool {
	if !required {
		return true
	}
	if isResponsesToChatBridge(callerDialect, outDialect, target) {
		return false
	}
	if isChatToResponsesBridge(callerDialect, outDialect, target) {
		return target.Bridges.ChatToResponses.StructuredOutputs && supportsAnyCapability(targetCapabilityValues(target, outDialect), "structured_outputs", "json_schema")
	}
	if target.StructuredOutput {
		return true
	}
	if callerDialect != outDialect {
		return false
	}
	return supportsAnyCapability(targetCapabilityValues(target, outDialect), "structured_outputs", "json_schema")
}

func encodeToolPassthrough(dialect, model string, req *IRRequest, target Target) ([]byte, error) {
	switch dialect {
	case "anthropic":
		return encodeAnthropicPassthrough(model, req, target)
	case "openai-chat":
		return encodeChatPassthrough(model, req, target)
	default:
		return encodeResponsesPassthrough(model, req, target)
	}
}

func decodeToolPassthrough(dialect string, raw []byte, model string) (*IRResponse, error) {
	switch dialect {
	case "anthropic":
		return decodeAnthropicPassthrough(raw, model)
	case "openai-chat":
		return decodeChatPassthrough(raw, model)
	default:
		return decodeResponsesPassthrough(raw, model)
	}
}

func (s *Service) supportedToolsForGroup(name string) []string {
	group, ok := s.cfg.Models[name]
	if !ok {
		return []string{}
	}
	req := &IRRequest{Tools: []map[string]any{{"type": "local_shell"}}}
	if len(s.targetsForRequest(nil, group.Targets, req, "openai-responses")) == 0 {
		if len(s.targetsForRequest(nil, group.Targets, req, "anthropic")) == 0 {
			if len(s.targetsForRequest(nil, group.Targets, req, "openai-chat")) == 0 {
				return []string{}
			}
		}
	}
	return []string{"local_shell", "apply_patch"}
}

func (s *Service) reasoningMetadataForGroup(name string) ([]string, bool, string) {
	group, ok := s.cfg.Models[name]
	if !ok {
		return []string{}, false, "none"
	}
	levels := map[string]bool{}
	summaries := false
	defaultOn := false
	for _, target := range group.Targets {
		if target.ToolOnly || !target.Reasoning.Supported {
			continue
		}
		if target.Reasoning.Control == reasoningControlEffortEnum || target.Reasoning.Control == reasoningControlTokenBudget {
			levels["low"] = true
			levels["medium"] = true
			levels["high"] = true
		}
		if target.Reasoning.SupportsSummaries {
			summaries = true
		}
		if target.Reasoning.DefaultOn {
			defaultOn = true
		}
	}
	out := make([]string, 0, len(levels))
	for _, level := range []string{"low", "medium", "high"} {
		if levels[level] {
			out = append(out, level)
		}
	}
	defaultLevel := "none"
	if defaultOn && len(out) > 0 {
		defaultLevel = "medium"
	}
	return out, summaries, defaultLevel
}

func (s *Service) supportedInputModalitiesForGroup(name string) []string {
	group, ok := s.cfg.Models[name]
	if !ok {
		return []string{"text"}
	}
	seen := map[string]bool{"text": true}
	for _, target := range group.Targets {
		for _, modality := range defaultModalities(target.InputModalities) {
			seen[modality] = true
		}
	}
	out := []string{"text"}
	for _, modality := range []string{"image", "video", "audio", "pdf", "file", "embeddings"} {
		if seen[modality] {
			out = append(out, modality)
		}
	}
	return out
}

func publicModelInputModalities(modalities []string) []string {
	out := []string{"text"}
	if stringSliceContains(modalities, "image") {
		out = append(out, "image")
	}
	return out
}

func (s *Service) writeIR(w http.ResponseWriter, dialect string, resp *IRResponse, stream bool, rc *requestContext) {
	start := time.Now()
	// Experiment profiles (#379): hold and pace the delivered response for
	// scope-matched requests; everything else writes exactly as before.
	var pacer *experimentPacer
	if rc != nil && len(s.cfg.Server.ExperimentProfiles) > 0 {
		callerID := ""
		if rc.caller != nil {
			callerID = rc.caller.cfg.ID
		}
		targetKey := rc.rec.TargetProvider + "/" + rc.rec.TargetModel
		if profile, profileName, ok := resolveExperimentProfile(s.cfg.Server.ExperimentProfiles, callerID, rc.rec.ResolvedGroup, targetKey); ok {
			pacer = newExperimentPacer(profile, profileName, rc.id)
			rc.trace("experiment_profile_applied", "profile="+profileName+" hash="+pacer.hash, Target{}, 0, 0, "", false, 0)
		}
	}
	if stream {
		if pacer != nil {
			w = &experimentPacingWriter{ResponseWriter: w, ctx: rc.ctx, pacer: pacer}
		}
		s.writeIRStream(w, dialect, resp, rc)
	} else {
		if pacer != nil {
			pacer.holdForResponse(rc.ctx, resp.Usage.OutputTokens)
		}
		s.writeIRResponse(w, dialect, resp, rc.publicModel(), rc != nil && rc.affinity != nil)
	}
	if pacer != nil && pacer.injectedMS > 0 {
		rc.trace("experiment_profile_pacing", fmt.Sprintf("profile=%s hash=%s injected_ms=%.0f", pacer.name, pacer.hash, pacer.injectedMS), Target{}, 0, 0, "", false, int64(pacer.injectedMS))
	}
	downstreamMS := durationMillis(time.Since(start))
	rc.rec.DownstreamMS = &downstreamMS
}

// writeIRResponse writes a unary response. rewriteIDs is set only for
// affinity-enabled stored Responses requests, so stock rewrite-mode
// deployments keep their pre-v4.7 caller-visible ids.
func (s *Service) writeIRResponse(w http.ResponseWriter, dialect string, resp *IRResponse, publicModel string, rewriteIDs bool) {
	switch dialect {
	case "anthropic":
		writeJSON(w, http.StatusOK, encodeAnthropicResponse(resp, publicModel))
	case "openai-chat":
		writeJSON(w, http.StatusOK, encodeChatResponse(resp, publicModel))
	case "openai-responses":
		body := encodeResponsesResponse(resp, publicModel)
		if rewriteIDs && s.identifiers != nil {
			body = rewriteResponsesMapIDs(body, s.identifiers)
		}
		writeJSON(w, http.StatusOK, body)
	default:
		writeJSON(w, http.StatusOK, resp)
	}
}

func (s *Service) writeIRStream(w http.ResponseWriter, dialect string, resp *IRResponse, rc *requestContext) {
	if rc != nil {
		rc.rec.StreamMode = "synthesized"
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	ttfb := time.Since(rc.start).Milliseconds()
	rc.rec.TTFBMS = &ttfb
	flusher, _ := w.(http.Flusher)
	writeSSE := func(event string, data any) {
		raw, _ := json.Marshal(data)
		if event != "" {
			// This handler writes protocol frames with the text/event-stream content type.
			// nosemgrep: go.lang.security.audit.xss.no-fprintf-to-responsewriter.no-fprintf-to-responsewriter
			_, _ = fmt.Fprintf(w, "event: %s\n", event)
		}
		// This handler writes protocol frames with the text/event-stream content type.
		// nosemgrep: go.lang.security.audit.xss.no-fprintf-to-responsewriter.no-fprintf-to-responsewriter
		_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
		if flusher != nil {
			flusher.Flush()
		}
	}
	// publicModel comes from the current request, so a cache hit stored from
	// another target still reports the requested group.
	publicModel := rc.publicModel()
	model := defaultString(publicModel, resp.Model)
	switch dialect {
	case "anthropic":
		if resp.RawResponse && resp.Raw != nil {
			writeRawAnthropicSSE(writeSSE, resp, publicModel)
			break
		}
		writeSSE("message_start", map[string]any{"type": "message_start", "message": encodeAnthropicResponse(resp, publicModel)})
		writeSSE("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		writeSSE("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": resp.Text}})
		writeSSE("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		writeSSE("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": defaultString(resp.StopReason, "end_turn")}, "usage": map[string]any{"output_tokens": resp.Usage.OutputTokens}})
		writeSSE("message_stop", map[string]any{"type": "message_stop"})
	case "openai-responses":
		if resp.RawResponse && resp.Raw != nil {
			writeRawResponsesSSE(writeSSE, resp, publicModel)
			break
		}
		itemID := "msg_" + strings.TrimPrefix(resp.ID, "resp_")
		writeSSE("response.created", map[string]any{"type": "response.created", "sequence_number": 1, "response": map[string]any{"id": resp.ID, "object": "response", "status": "in_progress", "model": model, "output": []any{}}})
		writeSSE("response.in_progress", map[string]any{"type": "response.in_progress", "sequence_number": 2, "response": map[string]any{"id": resp.ID, "object": "response", "status": "in_progress", "model": model, "output": []any{}}})
		writeSSE("response.output_item.added", map[string]any{"type": "response.output_item.added", "sequence_number": 3, "output_index": 0, "item": map[string]any{"id": itemID, "type": "message", "status": "in_progress", "role": "assistant", "content": []any{}}})
		writeSSE("response.content_part.added", map[string]any{"type": "response.content_part.added", "sequence_number": 4, "item_id": itemID, "output_index": 0, "content_index": 0, "part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}})
		writeSSE("response.output_text.delta", map[string]any{"type": "response.output_text.delta", "sequence_number": 5, "item_id": itemID, "output_index": 0, "content_index": 0, "delta": resp.Text, "logprobs": []any{}})
		writeSSE("response.output_text.done", map[string]any{"type": "response.output_text.done", "sequence_number": 6, "item_id": itemID, "output_index": 0, "content_index": 0, "text": resp.Text, "logprobs": []any{}})
		writeSSE("response.content_part.done", map[string]any{"type": "response.content_part.done", "sequence_number": 7, "item_id": itemID, "output_index": 0, "content_index": 0, "part": map[string]any{"type": "output_text", "text": resp.Text, "annotations": []any{}}})
		writeSSE("response.output_item.done", map[string]any{"type": "response.output_item.done", "sequence_number": 8, "output_index": 0, "item": map[string]any{"id": itemID, "type": "message", "status": "completed", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": resp.Text, "annotations": []any{}}}}})
		completed := encodeResponsesResponse(resp, publicModel)
		completed["status"] = "completed"
		writeSSE("response.completed", map[string]any{"type": "response.completed", "sequence_number": 9, "response": completed})
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	case "openai-chat":
		if resp.RawResponse && resp.Raw != nil {
			writeRawChatSSE(writeSSE, w, resp, publicModel, rc.chatStreamIncludeUsage)
			break
		}
		writeChatTextSSE(writeSSE, w, resp, publicModel, rc.chatStreamIncludeUsage)
	default:
		writeChatTextSSE(writeSSE, w, resp, publicModel, false)
	}
	if flusher != nil {
		flusher.Flush()
	}
}

func writeChatTextSSE(writeSSE func(string, any), w http.ResponseWriter, resp *IRResponse, publicModel string, includeUsage bool) {
	model := defaultString(publicModel, resp.Model)
	writeSSE("", map[string]any{"id": resp.ID, "object": "chat.completion.chunk", "created": time.Now().Unix(), "model": model, "choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "content": resp.Text}, "finish_reason": nil}}})
	writeSSE("", map[string]any{"id": resp.ID, "object": "chat.completion.chunk", "created": time.Now().Unix(), "model": model, "choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": defaultString(resp.StopReason, "stop")}}})
	if includeUsage {
		writeSSE("", map[string]any{"id": resp.ID, "object": "chat.completion.chunk", "created": time.Now().Unix(), "model": model, "choices": []any{}, "usage": chatUsageMap(resp.Usage)})
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}

func writeRawChatSSE(writeSSE func(string, any), w http.ResponseWriter, resp *IRResponse, publicModel string, includeUsage bool) {
	raw := resp.Raw
	id := defaultString(stringValue(raw["id"]), resp.ID)
	model := defaultString(publicModel, defaultString(stringValue(raw["model"]), resp.Model))
	created := time.Now().Unix()
	if n, ok := numberAsInt(raw["created"]); ok {
		created = int64(n)
	}
	writeSSE("", map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": model, "choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant"}, "finish_reason": nil}}})
	finishReason := defaultString(resp.StopReason, "stop")
	if choices := valueAsSlice(raw["choices"]); len(choices) > 0 {
		if ch, ok := choices[0].(map[string]any); ok {
			finishReason = defaultString(stringValue(ch["finish_reason"]), finishReason)
			if msg, ok := ch["message"].(map[string]any); ok {
				if content := contentToText(msg["content"]); content != "" {
					writeSSE("", map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": model, "choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": content}, "finish_reason": nil}}})
				}
				if calls := valueAsSlice(msg["tool_calls"]); len(calls) > 0 {
					writeSSE("", map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": model, "choices": []map[string]any{{"index": 0, "delta": map[string]any{"tool_calls": chatToolCallDeltas(calls)}, "finish_reason": nil}}})
				}
			}
		}
	}
	writeSSE("", map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": model, "choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": finishReason}}})
	if includeUsage {
		writeSSE("", map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": model, "choices": []any{}, "usage": raw["usage"]})
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}

func chatToolCallDeltas(calls []any) []map[string]any {
	out := make([]map[string]any, 0, len(calls))
	for i, call := range calls {
		c, ok := call.(map[string]any)
		if !ok {
			continue
		}
		delta := map[string]any{"index": i}
		for _, key := range []string{"id", "type"} {
			if v, ok := c[key]; ok {
				delta[key] = v
			}
		}
		if fn, ok := c["function"].(map[string]any); ok {
			fnDelta := map[string]any{}
			for _, key := range []string{"name", "arguments"} {
				if v, ok := fn[key]; ok {
					fnDelta[key] = v
				}
			}
			delta["function"] = fnDelta
		}
		out = append(out, delta)
	}
	return out
}

func writeRawAnthropicSSE(writeSSE func(string, any), resp *IRResponse, publicModel string) {
	raw := resp.Raw
	message := withPublicModel(cloneMap(raw), publicModel)
	content := valueAsSlice(raw["content"])
	message["content"] = []any{}
	message["stop_reason"] = nil
	writeSSE("message_start", map[string]any{"type": "message_start", "message": message})
	for idx, item := range content {
		block, ok := item.(map[string]any)
		if !ok {
			continue
		}
		blockType := stringValue(block["type"])
		startBlock := cloneMap(block)
		switch blockType {
		case "tool_use":
			input := startBlock["input"]
			startBlock["input"] = map[string]any{}
			writeSSE("content_block_start", map[string]any{"type": "content_block_start", "index": idx, "content_block": startBlock})
			if input != nil {
				rawInput, _ := json.Marshal(input)
				writeSSE("content_block_delta", map[string]any{
					"type":  "content_block_delta",
					"index": idx,
					"delta": map[string]any{"type": "input_json_delta", "partial_json": string(rawInput)},
				})
			}
		default:
			text := stringValue(block["text"])
			startBlock["text"] = ""
			writeSSE("content_block_start", map[string]any{"type": "content_block_start", "index": idx, "content_block": startBlock})
			if text != "" {
				writeSSE("content_block_delta", map[string]any{
					"type":  "content_block_delta",
					"index": idx,
					"delta": map[string]any{"type": "text_delta", "text": text},
				})
			}
		}
		writeSSE("content_block_stop", map[string]any{"type": "content_block_stop", "index": idx})
	}
	writeSSE("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": defaultString(resp.StopReason, "end_turn"), "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": resp.Usage.OutputTokens},
	})
	writeSSE("message_stop", map[string]any{"type": "message_stop"})
}

func writeRawResponsesSSE(writeSSE func(string, any), resp *IRResponse, publicModel string) {
	// Work on a copy: resp.Raw can be shared with the response cache.
	raw := cloneMap(resp.Raw)
	if publicModel != "" {
		raw["model"] = publicModel
	}
	if raw["id"] == nil {
		raw["id"] = resp.ID
	}
	if raw["object"] == nil {
		raw["object"] = "response"
	}
	if raw["model"] == nil {
		raw["model"] = resp.Model
	}
	created := cloneMap(raw)
	created["status"] = "in_progress"
	created["output"] = []any{}
	writeSSE("response.created", map[string]any{"type": "response.created", "sequence_number": 1, "response": created})
	writeSSE("response.in_progress", map[string]any{"type": "response.in_progress", "sequence_number": 2, "response": created})
	seq := 3
	if outputs, ok := raw["output"].([]any); ok {
		for idx, item := range outputs {
			itemMap, _ := item.(map[string]any)
			if itemMap == nil {
				continue
			}
			writeSSE("response.output_item.added", map[string]any{
				"type":            "response.output_item.added",
				"sequence_number": seq,
				"output_index":    idx,
				"item":            itemMap,
			})
			seq++
			writeSSE("response.output_item.done", map[string]any{
				"type":            "response.output_item.done",
				"sequence_number": seq,
				"output_index":    idx,
				"item":            itemMap,
			})
			seq++
		}
	}
	completed := cloneMap(raw)
	if completed["status"] == nil {
		completed["status"] = "completed"
	}
	writeSSE("response.completed", map[string]any{"type": "response.completed", "sequence_number": seq, "response": completed})
}

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func populateThroughput(rec *logRecord) {
	if rec == nil || rec.RequestKind == "count_tokens" {
		return
	}
	rec.UpstreamOutputTPS = tokensPerSecond(rec.Usage.OutputTokens, rec.UpstreamMS)
	rec.UpstreamTotalTPS = tokensPerSecond(totalTokens(rec.Usage), rec.UpstreamMS)
	rec.DownstreamOutputTPS = tokensPerSecond(rec.Usage.OutputTokens, rec.DownstreamMS)
	rec.DownstreamTotalTPS = tokensPerSecond(totalTokens(rec.Usage), rec.DownstreamMS)
}

func populateCosts(rec *logRecord) {
	if rec == nil {
		return
	}
	if rec.RequestKind == "count_tokens" {
		rec.Usage = Usage{}
		rec.InputCostUSD, rec.OutputCostUSD, rec.ImageCostUSD, rec.TotalCostUSD = 0, 0, 0, 0
		return
	}
	if rec.Usage.InputTokens > 0 && rec.InputPricePerMillionUSD == 0 {
		rec.Warnings = appendWarning(rec.Warnings, "missing-input-pricing-metadata")
	}
	if rec.Usage.OutputTokens > 0 && rec.OutputPricePerMillionUSD == 0 {
		rec.Warnings = appendWarning(rec.Warnings, "missing-output-pricing-metadata")
	}
	imageTokenCost := 0.0
	textInputTokens := rec.Usage.InputTokens
	if rec.Usage.InputImageTokens > 0 && rec.ImageInputPricePerMillionTokensUSD > 0 {
		textInputTokens -= rec.Usage.InputImageTokens
		if textInputTokens < 0 {
			textInputTokens = 0
		}
		imageTokenCost = float64(rec.Usage.InputImageTokens) * rec.ImageInputPricePerMillionTokensUSD / 1_000_000
	} else if rec.InputHasImage && rec.Usage.InputImageTokens > 0 && rec.ImageInputPricePerMillionTokensUSD == 0 {
		rec.Warnings = appendWarning(rec.Warnings, "missing-image-token-pricing-metadata")
	}
	imageUnitCost := float64(rec.InputImageCount) * rec.ImageInputPricePerImageUSD
	write := 0
	if rec.Usage.CacheWriteInputTokens != nil {
		write = *rec.Usage.CacheWriteInputTokens
	}
	if write > 0 && write <= textInputTokens {
		if rec.CacheWritePricePerMillionUSD == nil {
			rec.Warnings = appendWarning(rec.Warnings, "missing-cache-write-pricing-metadata")
		}
	} else {
		write = 0
	}
	writePrice := rec.InputPricePerMillionUSD
	if rec.CacheWritePricePerMillionUSD != nil {
		writePrice = *rec.CacheWritePricePerMillionUSD
	}
	rec.InputCostUSD = roundUSD(textInputCostUSD(textInputTokens-write, rec.InputPricePerMillionUSD, rec.Usage.CachedInputTokens, rec.CachedInputPricePerMillionUSD) + float64(write)*writePrice/1_000_000)
	rec.ImageCostUSD = roundUSD(imageTokenCost + imageUnitCost)
	rec.OutputCostUSD = roundUSD(float64(rec.Usage.OutputTokens) * rec.OutputPricePerMillionUSD / 1_000_000)
	rec.TotalCostUSD = roundUSD(rec.InputCostUSD + rec.ImageCostUSD + rec.OutputCostUSD)
	if rec.InputHasImage && rec.ImageInputPricePerImageUSD == 0 && rec.ImageInputPricePerMillionTokensUSD == 0 && rec.Usage.InputImageTokens == 0 && rec.UpstreamReportedTotalCostUSD == 0 {
		rec.Warnings = appendWarning(rec.Warnings, "missing-image-pricing-metadata")
	}
}

// textInputCostUSD applies cached-input pricing only when both the cached count and
// cached price are known and the count is a valid partition of applicable input.
func textInputCostUSD(textInputTokens int, inputPrice float64, cachedTokens *int, cachedPrice *float64) float64 {
	if cachedTokens != nil && cachedPrice != nil {
		cached := *cachedTokens
		if cached >= 0 && cached <= textInputTokens {
			uncached := textInputTokens - cached
			return float64(uncached)*inputPrice/1_000_000 + float64(cached)*(*cachedPrice)/1_000_000
		}
	}
	return float64(textInputTokens) * inputPrice / 1_000_000
}

func appendWarning(warnings []string, warning string) []string {
	for _, existing := range warnings {
		if existing == warning {
			return warnings
		}
	}
	return append(warnings, warning)
}

// Response header names. X-Router-* remain for a deprecation window; X-Metrum-* are the preferred aliases.
const (
	headerRouterWarning    = "X-Router-Warning"
	headerMetrumWarning    = "X-Metrum-Warning"
	headerRouterErrorClass = "X-Router-Error-Class"
	headerMetrumErrorClass = "X-Metrum-Error-Class"
)

func addRouterWarningHeaders(h http.Header, warning string) {
	if warning == "" || h == nil {
		return
	}
	h.Add(headerRouterWarning, warning)
	h.Add(headerMetrumWarning, warning)
}

func setRouterErrorClassHeaders(h http.Header, class string) {
	if class == "" || h == nil {
		return
	}
	h.Set(headerRouterErrorClass, class)
	h.Set(headerMetrumErrorClass, class)
}

func roundUSD(v float64) float64 {
	return math.Round(v*1_000_000_000) / 1_000_000_000
}

func stringSliceContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func totalTokens(usage Usage) int {
	if usage.TotalTokens != 0 {
		return usage.TotalTokens
	}
	return usage.InputTokens + usage.OutputTokens
}

func tokensPerSecond(tokens int, durationMS *int64) *float64 {
	if tokens <= 0 || durationMS == nil || *durationMS <= 0 {
		return nil
	}
	v := float64(tokens) * 1000 / float64(*durationMS)
	return &v
}

func durationMillis(d time.Duration) int64 {
	ms := d.Milliseconds()
	if ms == 0 && d > 0 {
		return 1
	}
	return ms
}

func recordTrafficShapeResult(rc *requestContext, result trafficShapeResult) {
	if rc == nil || !result.Applied {
		return
	}
	rc.rec.TrafficShapeApplied = true
	previousDecision := rc.rec.TrafficShapeDecision
	rc.rec.TrafficShapeDecision = mergeTrafficShapeDecision(rc.rec.TrafficShapeDecision, result.Decision)
	rc.rec.TrafficShapeScope = result.Scope
	if result.Bucket != "" && shouldReplaceTrafficShapeBucket(previousDecision, result.Decision) {
		rc.rec.TrafficShapeBucket = result.Bucket
	}
	if result.RetryAfterMS > rc.rec.TrafficShapeRetryAfterMS {
		rc.rec.TrafficShapeRetryAfterMS = result.RetryAfterMS
	}
	if result.QueueWaitMS > rc.rec.TrafficShapeQueueWaitMS {
		rc.rec.TrafficShapeQueueWaitMS = result.QueueWaitMS
	}
	rc.rec.TrafficShapeEstimatedInputTokens = result.EstimatedInputTokens
	rc.rec.TrafficShapeReservedOutputTokens = result.ReservedOutputTokens
	rc.rec.TrafficShapeTotalReservedTokens = result.TotalReservedTokens
	if len(result.Events) > 0 {
		offset := len(rc.rec.TrafficShapeEvents)
		for _, event := range result.Events {
			event.Seq += offset
			rc.rec.TrafficShapeEvents = append(rc.rec.TrafficShapeEvents, event)
		}
	}
}

func mergeTrafficShapeDecision(current, next string) string {
	switch current {
	case "":
		return next
	case trafficShapeDecisionRejected:
		return current
	case trafficShapeDecisionQueued:
		if next == trafficShapeDecisionRejected {
			return next
		}
		return current
	default:
		if next == trafficShapeDecisionRejected || next == trafficShapeDecisionQueued {
			return next
		}
		return current
	}
}

func shouldReplaceTrafficShapeBucket(current, next string) bool {
	if current == "" {
		return true
	}
	if next == trafficShapeDecisionRejected {
		return true
	}
	if next == trafficShapeDecisionQueued && current != trafficShapeDecisionRejected {
		return true
	}
	return false
}

func (s *Service) writeAdmissionError(w http.ResponseWriter, rc *requestContext, ad admission) {
	if ad.RetryAfter != "" {
		w.Header().Set("Retry-After", ad.RetryAfter)
	}
	rc.rec.QuotaState = ad.QuotaState
	rc.rec.KeyState = ad.KeyState
	rc.trace("admission_rejected", ad.Reason, Target{}, 0, ad.Status, ad.Reason, true, 0)
	s.writeError(w, rc, ad.Status, ad.Reason)
}

func (s *Service) writeTrafficShapeError(w http.ResponseWriter, rc *requestContext, modelGroup string, result trafficShapeResult) {
	code := "traffic-shaped"
	retrySeconds := int64(0)
	if result.RetryAfterMS > 0 {
		retrySeconds = int64(math.Ceil(float64(result.RetryAfterMS) / 1000))
		if retrySeconds < 1 {
			retrySeconds = 1
		}
		w.Header().Set("Retry-After", fmt.Sprintf("%d", retrySeconds))
	}
	message := fmt.Sprintf("caller traffic shaping limit exceeded for model group %s; retry later or reduce request burst", modelGroup)
	if rc != nil {
		rc.trace("traffic_shape_rejected", result.Bucket, Target{}, 0, http.StatusTooManyRequests, code, true, 0)
		rc.rec.Status = http.StatusTooManyRequests
		rc.rec.Error = &code
		rc.rec.ErrorClass = code
		rc.rec.ErrorMessage = message
		s.finish(rc, http.StatusTooManyRequests, &code)
	}
	if rc != nil && rc.dialect == "anthropic" {
		writeAnthropicError(w, rc, http.StatusTooManyRequests, message)
		return
	}
	errBody := map[string]any{
		"type":       code,
		"message":    message,
		"request_id": "",
		"bucket":     result.Bucket,
	}
	if rc != nil {
		errBody["request_id"] = rc.id
	}
	if retrySeconds > 0 {
		errBody["retry_after_seconds"] = retrySeconds
	}
	writeAPIJSON(w, http.StatusTooManyRequests, map[string]any{"error": errBody})
}

func (s *Service) writeRoutingEligibilityError(w http.ResponseWriter, rc *requestContext, err routingEligibilityError) {
	code := "no-eligible-target"
	status := http.StatusBadGateway
	if err.CapabilityMismatch {
		status = http.StatusBadRequest
	}
	for _, requirement := range err.Requirements {
		if requirement == "continuation" {
			code = "continuation_unsupported"
			status = http.StatusBadRequest
		}
	}
	if err.ErrorCode != "" {
		code = err.ErrorCode
	}
	if err.StatusCode != 0 {
		status = err.StatusCode
	}
	requestID := ""
	if rc != nil {
		requestID = rc.id
		rc.trace("routing_no_eligible_target", strings.Join(err.Requirements, ","), Target{}, 0, status, code, false, 0)
		rc.rec.Status = status
		rc.rec.Error = &code
		rc.rec.ErrorClass = code
		rc.rec.ErrorMessage = fmt.Sprintf("no eligible upstream target for %s", err.Model)
		if err.ContractPresent {
			rc.rec.ContractPresent = true
			rc.rec.ContractBucket = "failed"
			rc.rec.ContractFailureReason = err.ContractReason
		}
		s.finish(rc, status, &code)
	}
	message := fmt.Sprintf("no eligible upstream target is configured for model %q with %s requests requiring %s", err.Model, err.Dialect, strings.Join(err.Requirements, ", "))
	if err.CapabilityMismatch && err.MismatchCode == "unsupported_function_call_output" {
		message = "function_call_output.output must be a string or an array of input_text parts without unsupported metadata for a translated bridge"
	}
	if err.CapabilityMismatch && err.MismatchCode == "unsupported_developer_content" {
		message = "Responses developer content must be a string or a single text part when translating to Anthropic"
	}
	if err.CapabilityMismatch && err.MismatchCode == "developer_pii_unsupported" {
		message = "developer-role history is not supported with PII filtering on this route"
	}
	if err.CapabilityMismatch && err.MismatchCode == "system_pii_unsupported" {
		message = "system-role history is not supported with PII filtering on this route"
	}
	if err.CapabilityMismatch && err.MismatchCode == "unsupported_capability" && err.MismatchParam != "" && err.MismatchParam != "model" {
		message += fmt.Sprintf("; unsupported request capability: %s", err.MismatchParam)
	}
	if rc != nil && rc.dialect == "anthropic" {
		if err.CapabilityMismatch && code != "continuation_unsupported" {
			var param any
			if err.MismatchParam != "" {
				param = err.MismatchParam
			}
			w.Header().Set("Request-Id", rc.id)
			writeJSON(w, status, map[string]any{"type": "error", "request_id": rc.id, "error": map[string]any{"type": "invalid_request_error", "code": err.MismatchCode, "param": param, "message": message}})
		} else {
			writeAnthropicError(w, rc, status, message)
		}
		return
	}
	publicType, publicCode := code, code
	var param any
	if err.CapabilityMismatch && code != "continuation_unsupported" {
		publicType, publicCode = "invalid_request_error", err.MismatchCode
		if err.MismatchParam != "" {
			param = err.MismatchParam
		}
	}
	if code == "continuation_unsupported" && (err.Dialect == "openai-chat" || err.Dialect == "openai-responses") {
		publicType, param = "invalid_request_error", "previous_response_id"
	}
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"type":    publicType,
			"code":    publicCode,
			"param":   param,
			"message": message,
			"details": map[string]any{
				"model":        err.Model,
				"dialect":      err.Dialect,
				"request_id":   requestID,
				"requirements": err.Requirements,
				"hint":         "ask the router administrator to add or enable an upstream target for this model group that supports the requested API dialect, tools, and input modalities",
			},
		},
	})
}

func (s *Service) writeRoutingPolicyError(w http.ResponseWriter, rc *requestContext, err routingPolicyError) {
	code := "routing-policy-error"
	message := s.sanitizeDiagnosticError(err.Error())
	if message == "" {
		message = "external routing policy failed"
	}
	callerMessage := message
	if rc.publicModel() != "" {
		callerMessage = s.callerSafeErrorText(message, err.Group)
	}
	if rc != nil {
		rc.trace("routing_policy_error", message, Target{}, 0, http.StatusBadGateway, code, false, 0)
		rc.rec.Status = http.StatusBadGateway
		rc.rec.Error = &code
		rc.rec.ErrorClass = code
		rc.rec.ErrorMessage = message
		s.finish(rc, http.StatusBadGateway, &code)
	}
	if rc != nil && rc.dialect == "anthropic" {
		writeAnthropicError(w, rc, http.StatusBadGateway, callerMessage)
		return
	}
	writeAPIJSON(w, http.StatusBadGateway, map[string]any{
		"error": map[string]any{
			"type":    code,
			"message": callerMessage,
			"details": map[string]any{
				"model": err.Group,
				"hint":  "the configured external routing policy service did not return a valid target decision",
			},
		},
	})
}

func (s *Service) writeUpstreamFailureError(w http.ResponseWriter, rc *requestContext, req *IRRequest, dec decision, attempts int, err error, captureDecision contentCaptureDecision) {
	var shapeErr upstreamCapacityThrottledError
	if errors.As(err, &shapeErr) {
		s.writeUpstreamCapacityThrottledError(w, rc, req.Model, rc.dialect, shapeErr)
		return
	}
	classified := classifyError(err)
	code, status := upstreamFailureResponse(classified, rc)
	if (status == http.StatusTooManyRequests || code == "upstream-rate-limited") && classified.TrustedRouterRateLimit && classified.TrustedRetryAfterHeader != "" {
		w.Header().Set("Retry-After", classified.TrustedRetryAfterHeader)
	}
	if rc != nil {
		s.captureUpstreamErrorContent(rc, req, dec, attempts, classified, captureDecision, status)
		rc.trace("upstream_exhausted", classified.Message, dec.Target, attempts, status, classified.Class, classified.Retryable, 0)
		rc.rec.Status = status
		rc.rec.Error = &code
		rc.rec.ErrorClass = classified.Class
		rc.rec.ErrorMessage = s.sanitizeDiagnosticError(classified.Message)
		s.finish(rc, status, &code)
	}
	targets := append([]Target{dec.Target}, dec.Fallbacks...)
	attempted := make([]map[string]string, 0, min(attempts, len(targets)))
	for i := 0; i < attempts && i < len(targets); i++ {
		attempted = append(attempted, map[string]string{
			"provider": targets[i].Provider,
			"model":    targets[i].Model,
		})
	}
	reasonCode, reason := callerUpstreamFailureReason(classified.Class)
	message := callerUpstreamFailureMessage(code, req.Model, attempts, reason)
	if classified.Class != "" {
		setRouterErrorClassHeaders(w.Header(), classified.Class)
	}
	if classified.StatusCode > 0 {
		w.Header().Set("X-Upstream-Status", strconv.Itoa(classified.StatusCode))
	}
	details := map[string]any{
		"model":          req.Model,
		"dialect":        rc.dialect,
		"target_dialect": terminalAttemptDialect(rc, dec, attempts),
		"attempts":       attempts,
		"targets":        attempted,
		"last_error":     s.sanitizeDiagnosticError(classified.Message),
		"retryable":      classified.Retryable,
		"request_id":     rc.id,
		"fallbackUsed":   attempts > 1,
	}
	if rc.publicModel() != "" {
		// requested_group: name no upstream provider, host or model to the
		// caller. Attempt rows and logs keep them for operators.
		delete(details, "target_dialect")
		details["targets"] = callerSafeAttemptTargets(rc, len(attempted))
		details["last_error"] = s.callerSafeErrorText(classified.Message, req.Model)
	}
	// Provider bodies can echo user content or credentials; only expose a
	// bounded status summary in the client-facing diagnostic details.
	if classified.StatusCode > 0 {
		details["last_error"] = fmt.Sprintf("upstream returned HTTP %d", classified.StatusCode)
	}
	if reasonCode != "" {
		details["reason_code"] = reasonCode
		details["reason"] = reason
	}
	if classified.Class != "" {
		details["error_class"] = classified.Class
	}
	if classified.StatusCode > 0 {
		details["upstream_status"] = classified.StatusCode
	}
	if rc != nil {
		if rc.rec.QuotaState != "" {
			details["router_quota_state"] = rc.rec.QuotaState
		}
		if rc.rec.KeyState != "" {
			details["router_key_state"] = rc.rec.KeyState
		}
		addCallerSafeRequestShapeDetails(details, rc.rec.RequestShape)
	}
	if rc != nil && rc.dialect == "anthropic" {
		writeAnthropicError(w, rc, status, message)
		return
	}
	publicType := code
	if status >= 400 && status < 500 {
		publicType = "invalid_request_error"
		if status == http.StatusTooManyRequests {
			publicType = "rate_limit_error"
		}
	}
	writeAPIJSON(w, status, map[string]any{
		"error": map[string]any{
			"type":    publicType,
			"code":    code,
			"message": message,
			"details": details,
		},
	})
}

func terminalAttemptDialect(rc *requestContext, dec decision, attempts int) string {
	if rc != nil && attempts > 0 && attempts <= len(rc.rec.AttemptsDetail) {
		if dialect := strings.TrimSpace(rc.rec.AttemptsDetail[attempts-1].Dialect); dialect != "" {
			return dialect
		}
	}
	targets := append([]Target{dec.Target}, dec.Fallbacks...)
	if attempts > 0 && attempts <= len(targets) {
		if dialect := strings.TrimSpace(targets[attempts-1].Dialect); dialect != "" {
			return dialect
		}
	}
	return strings.TrimSpace(dec.Target.Dialect)
}

func addCallerSafeRequestShapeDetails(details map[string]any, shape *requestShapeLogRecord) {
	if details == nil || shape == nil {
		return
	}
	if shape.InboundDialect != "" {
		details["inbound_dialect"] = shape.InboundDialect
	}
	if shape.ToolCount > 0 {
		details["tool_count"] = shape.ToolCount
	}
	if shape.ToolChoiceMode != "" {
		details["tool_choice_mode"] = shape.ToolChoiceMode
	}
	if shape.TotalRequestBytesBucket != "" {
		details["request_bytes_bucket"] = shape.TotalRequestBytesBucket
	}
	if shape.ToolSchemaBytesBucket != "" {
		details["tool_schema_bytes_bucket"] = shape.ToolSchemaBytesBucket
	}
	if shape.EstimatedInputTokensBucket != "" {
		details["estimated_input_tokens_bucket"] = shape.EstimatedInputTokensBucket
	}
	if shape.RequestedOutputCapBucket != "" {
		details["output_cap_bucket"] = shape.RequestedOutputCapBucket
	}
	if shape.RequestedOutputCapField != "" {
		details["output_cap_field"] = shape.RequestedOutputCapField
	}
	if shape.ImageCount > 0 {
		details["image_count"] = shape.ImageCount
	}
}

func (s *Service) writeUpstreamCapacityThrottledError(w http.ResponseWriter, rc *requestContext, model, dialect string, err upstreamCapacityThrottledError) {
	code := "upstream-capacity-throttled"
	status := http.StatusServiceUnavailable
	if header := retryAfterHeaderValue(err.RetryAfter); header != "" {
		w.Header().Set("Retry-After", header)
	}
	if rc != nil {
		rc.trace("upstream_capacity_throttled", code, Target{}, 0, status, code, true, durationMillis(err.RetryAfter))
		rc.rec.Status = status
		rc.rec.Error = &code
		rc.rec.ErrorClass = code
		rc.rec.ErrorMessage = code
		s.finish(rc, status, &code)
	}
	details := map[string]any{
		"model":        model,
		"dialect":      dialect,
		"target_count": err.TargetCount,
		"retryable":    true,
		"request_id":   "",
		"fallbackUsed": false,
	}
	if rc != nil {
		details["request_id"] = rc.id
	}
	if retryMS := int64(math.Ceil(float64(err.RetryAfter) / float64(time.Millisecond))); retryMS > 0 {
		details["retry_after_ms"] = retryMS
	}
	if rc != nil && rc.dialect == "anthropic" {
		writeAnthropicError(w, rc, status, fmt.Sprintf("all currently eligible upstream targets for model %q are temporarily capacity-throttled; retry later or contact the router operator with the request_id", model))
		return
	}
	writeAPIJSON(w, status, map[string]any{
		"error": map[string]any{
			"type":    code,
			"message": fmt.Sprintf("all currently eligible upstream targets for model %q are temporarily capacity-throttled; retry later or contact the router operator with the request_id", model),
			"details": details,
		},
	})
}

func upstreamFailureResponse(err upstreamError, rc *requestContext) (string, int) {
	// Preserve request-specific client errors without forwarding provider bodies.
	// Provider credentials, billing and entitlement failures must not look like
	// caller authentication failures. Timeouts and rate limits retain their
	// existing retry and Retry-After semantics below.
	if !err.Canceled {
		switch err.StatusCode {
		case http.StatusBadRequest, http.StatusNotFound, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
			return "upstream-rejected", err.StatusCode
		case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden:
			return "upstream-access-denied", http.StatusServiceUnavailable
		}
	}
	switch {
	case err.Class == "upstream_loop_detected":
		return "upstream-loop-detected", http.StatusLoopDetected
	case err.Class == "tool_call_hold_timeout":
		return "tool-call-hold-timeout", http.StatusGatewayTimeout
	case err.Class == "tool_call_hold_too_large":
		return "tool-call-hold-too-large", http.StatusBadGateway
	case err.Class == "tool_call_hold_validation_failed":
		return "tool-call-validation-failed", http.StatusBadGateway
	case err.Class == "upstream_protocol_error" || err.Class == "upstream_frame_too_large" || err.Class == "upstream_stream_buffer_limit":
		return err.Class, http.StatusBadGateway
	case err.Class == "response_affinity_store_failed":
		return "response-affinity-unavailable", http.StatusServiceUnavailable
	case err.Canceled:
		return "client-canceled", 499
	case err.TimedOut || err.Class == "upstream_timeout":
		return "upstream-timeout", http.StatusGatewayTimeout
	case attemptsAllClassOrLast(rc, err, "upstream_quota_exhausted"):
		return "upstream-quota-exhausted", http.StatusServiceUnavailable
	case attemptsAllClassOrLast(rc, err, "upstream_rate_limited"):
		if err.TrustedRouterRateLimit && (err.StatusCode == http.StatusTooManyRequests || err.StatusCode == http.StatusServiceUnavailable) {
			return "upstream-rate-limited", err.StatusCode
		}
		return "upstream-rate-limited", http.StatusServiceUnavailable
	case attemptsAllAccessFailureOrLast(rc, err):
		return "upstream-access-denied", http.StatusServiceUnavailable
	default:
		return "upstream-failed", http.StatusBadGateway
	}
}

func attemptsAllAccessFailureOrLast(rc *requestContext, err upstreamError) bool {
	if rc == nil || len(rc.rec.AttemptsDetail) == 0 {
		return upstreamAccessFailureFallbackable(err.Class) || err.Class == "upstream_auth_failed"
	}
	for _, attempt := range rc.rec.AttemptsDetail {
		if !upstreamAccessFailureFallbackable(attempt.ErrorClass) && attempt.ErrorClass != "upstream_auth_failed" {
			return false
		}
	}
	return true
}

func attemptsAllClassOrLast(rc *requestContext, err upstreamError, class string) bool {
	if rc == nil || len(rc.rec.AttemptsDetail) == 0 {
		return err.Class == class
	}
	return attemptsAllClass(rc, class)
}

func attemptsAllClass(rc *requestContext, class string) bool {
	if rc == nil || len(rc.rec.AttemptsDetail) == 0 {
		return false
	}
	for _, attempt := range rc.rec.AttemptsDetail {
		if attempt.ErrorClass != class {
			return false
		}
	}
	return true
}

func callerUpstreamFailureMessage(code, model string, attempts int, reason string) string {
	switch code {
	case "upstream-quota-exhausted":
		return fmt.Sprintf("upstream provider quota, credits, or billing limits were exhausted for model %q after %d attempt(s); retry later or contact the router operator with the request_id", model, attempts)
	case "upstream-rate-limited":
		return fmt.Sprintf("upstream providers were rate limited for model %q after %d attempt(s); retry later or contact the router operator with the request_id", model, attempts)
	case "upstream-timeout":
		return fmt.Sprintf("upstream providers timed out for model %q after %d attempt(s); retry with a smaller request or contact the router operator with the request_id", model, attempts)
	case "upstream-access-denied":
		return fmt.Sprintf("upstream provider access or entitlement failed for model %q after %d attempt(s); contact the router operator with the request_id", model, attempts)
	default:
		if reason != "" {
			return fmt.Sprintf("%s for model %q after %d attempt(s); contact the router operator with the request_id", reason, model, attempts)
		}
		return fmt.Sprintf("all eligible upstream targets failed for model %q after %d attempt(s)", model, attempts)
	}
}

func callerUpstreamFailureReason(class string) (string, string) {
	switch class {
	case "upstream_bad_request":
		return class, "selected upstream rejected the request shape or parameters"
	case "upstream_request_too_large":
		return class, "selected upstream rejected the request size"
	case "upstream_model_access_denied":
		return class, "upstream model access was denied or unavailable for the deployment account"
	case "upstream_auth_failed":
		return class, "upstream authentication failed"
	case "upstream_entitlement_failed":
		return class, "upstream entitlement or account access failed"
	case "upstream_rate_limited":
		return class, "upstream rate limit was reached"
	case "upstream_quota_exhausted":
		return class, "upstream provider quota, credits, or billing were exhausted"
	case "upstream_timeout":
		return class, "upstream timed out"
	case "tool_call_hold_timeout":
		return class, "tool-call inspection exceeded its configured timeout"
	case "tool_call_hold_too_large":
		return class, "tool-call inspection exceeded its configured size limit"
	case "tool_call_hold_validation_failed":
		return class, "streamed tool-call validation failed"
	case "upstream_loop_detected":
		return class, "an upstream loop was detected"
	case "image_url_dns_timeout":
		return class, "image URL hostname resolution timed out"
	case "image_url_dns_failure":
		return class, "image URL hostname could not be resolved"
	case "image_url_forbidden":
		return class, "image URL destination is not allowed"
	default:
		return "", ""
	}
}

func sanitizeUpstreamError(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	if len(text) > 240 {
		text = text[:240]
	}
	return text
}

func (s *Service) writeModelNotFound(w http.ResponseWriter, rc *requestContext, model, reason string) {
	if rc != nil {
		rc.trace("request_error", reason, Target{}, 0, http.StatusNotFound, reason, false, 0)
		rc.rec.Status = http.StatusNotFound
		rc.rec.Error = &reason
		rc.rec.ErrorClass = reason
		rc.rec.ErrorMessage = reason
		s.finish(rc, http.StatusNotFound, &reason)
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{
		"type": "invalid_request_error", "code": "model_not_found", "param": "model",
		"message": fmt.Sprintf("The model '%s' does not exist or you do not have access to it.", model),
	}})
}

func (s *Service) writeUnavailableIdentifiers(w http.ResponseWriter, dialect string) {
	id := requestID()
	w.Header().Set("X-Request-Id", id)
	if dialect == "anthropic" {
		writeAnthropicError(w, &requestContext{id: id}, http.StatusServiceUnavailable, "identifier-transform-unavailable")
		return
	}
	s.writeError(w, nil, http.StatusServiceUnavailable, "identifier-transform-unavailable")
}

func (s *Service) writeError(w http.ResponseWriter, rc *requestContext, status int, code string) {
	if rc != nil {
		rc.trace("request_error", code, Target{}, 0, status, code, false, 0)
		rc.rec.Status = status
		c := code
		rc.rec.Error = &c
		rc.rec.ErrorClass = code
		rc.rec.ErrorMessage = code
		s.finish(rc, status, &c)
	}
	if rc != nil && rc.dialect == "anthropic" {
		writeAnthropicError(w, rc, status, code)
		return
	}
	if code == "model_not_found" {
		writeJSON(w, status, map[string]any{"error": map[string]any{"type": "invalid_request_error", "code": code, "param": "model", "message": "The requested model does not exist."}})
		return
	}
	if rc != nil && code == "unsupported_modality" && (rc.dialect == "openai-chat" || rc.dialect == "openai-responses") {
		param := "messages"
		if rc.dialect == "openai-responses" {
			param = "input"
		}
		writeJSON(w, status, map[string]any{"error": map[string]any{"type": "invalid_request_error", "code": code, "param": param, "message": "The model does not support the requested input modality."}})
		return
	}
	body := map[string]any{"error": map[string]any{"type": code, "message": code}}
	if rc != nil && rc.dialect == "content-admin" {
		writeJSON(w, status, body)
	} else {
		writeAPIJSON(w, status, body)
	}
}

func writeAnthropicError(w http.ResponseWriter, rc *requestContext, status int, message string) {
	typ := "api_error"
	switch status {
	case http.StatusBadRequest:
		typ = "invalid_request_error"
	case http.StatusUnauthorized:
		typ = "authentication_error"
	case http.StatusForbidden:
		typ = "permission_error"
	case http.StatusNotFound:
		typ = "not_found_error"
	case http.StatusRequestEntityTooLarge:
		typ = "request_too_large"
	case http.StatusTooManyRequests:
		typ = "rate_limit_error"
	case 529:
		typ = "overloaded_error"
	}
	w.Header().Set("Request-Id", rc.id)
	writeJSON(w, status, map[string]any{"type": "error", "request_id": rc.id, "error": map[string]any{"type": typ, "message": message}})
}

// writeAPIJSON normalizes API error envelopes without changing admin responses.
func writeAPIJSON(w http.ResponseWriter, status int, v any) {
	if status >= 400 {
		if body, ok := v.(map[string]any); ok {
			if e, ok := body["error"].(map[string]any); ok {
				if _, exists := e["type"]; !exists {
					e["type"] = "server_error"
				}
				if _, exists := e["code"]; !exists {
					e["code"] = e["type"]
				}
				if _, exists := e["param"]; !exists {
					e["param"] = nil
				}
				if _, exists := e["message"]; !exists {
					e["message"] = http.StatusText(status)
				}
			}
		}
	}
	writeJSON(w, status, v)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func requestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("req_%d", time.Now().UnixNano())
	}
	return "req_" + hex.EncodeToString(b[:])
}

func responseID() string {
	return "resp_" + strings.TrimPrefix(requestID(), "req_")
}

func ensureResponseID(resp *IRResponse) {
	if resp != nil && resp.ID == "" {
		resp.ID = responseID()
	}
}

func inferClient(r *http.Request) string {
	if v := r.Header.Get("X-Router-Client"); v != "" {
		return v
	}
	if ua := strings.TrimSpace(r.UserAgent()); ua != "" {
		return r.UserAgent()
	}
	return "unknown"
}

func callerIP(r *http.Request) string {
	return resolveClientIP(r, ClientIPConfig{}).Address
}

func targetDialect(provider ProviderConfig, target Target) string {
	if d := normalizeDialect(target.Dialect); d != "" {
		return d
	}
	return normalizeDialect(provider.Dialect)
}

func upstreamAuthScheme(provider ProviderConfig, dialect string) string {
	if scheme := normalizeAuthScheme(provider.AuthScheme); scheme != "" && scheme != "default" {
		return scheme
	}
	switch dialect {
	case "anthropic":
		return "x-api-key"
	case "gemini-generate-content":
		return "x-goog-api-key"
	case "replicate":
		return "replicate"
	default:
		return "bearer"
	}
}

func upstreamEndpoint(base, dialect string, target Target) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	switch dialect {
	case "anthropic":
		u.Path = joinPath(u.Path, "/v1/messages")
	case "gemini-generate-content":
		model := strings.Trim(strings.TrimSpace(target.Model), "/")
		if model == "" || strings.Contains(model, ":") {
			return "", fmt.Errorf("gemini generateContent target has invalid model")
		}
		u.Path = joinPath(u.Path, "/v1beta/models/"+url.PathEscape(model)+":generateContent")
	case "replicate":
		owner, name, ok := strings.Cut(strings.Trim(target.Model, "/"), "/")
		if ok && owner != "" && name != "" {
			u.Path = "/v1/models/" + owner + "/" + name + "/predictions"
		} else {
			u.Path = joinPath(u.Path, "/v1/predictions")
		}
	case "openai-responses":
		u.Path = joinPath(u.Path, "/responses")
	case "openai-chat":
		u.Path = joinPath(u.Path, "/chat/completions")
	default:
		return "", fmt.Errorf("unsupported upstream dialect %q", dialect)
	}
	return u.String(), nil
}

func joinPath(basePath, suffix string) string {
	if strings.HasSuffix(basePath, suffix) {
		return basePath
	}
	if strings.HasSuffix(basePath, "/v1") && strings.HasPrefix(suffix, "/") {
		return basePath + suffix
	}
	return path.Join(basePath, suffix)
}

func weightedOrder(targets []Target) []Target {
	expanded := []Target{}
	for _, t := range targets {
		w := t.Weight
		if w <= 0 {
			w = 1
		}
		for i := 0; i < w; i++ {
			expanded = append(expanded, t)
		}
	}
	n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(expanded))))
	pick := expanded[n.Int64()]
	out := []Target{pick}
	for _, t := range targets {
		if t.Provider == pick.Provider && t.Model == pick.Model {
			continue
		}
		out = append(out, t)
	}
	return out
}

func classifyStub(req *IRRequest) (string, string) {
	text := strings.ToLower(req.System + " " + req.Input)
	for _, m := range req.Messages {
		text += " " + strings.ToLower(m.Content)
	}
	if strings.Contains(text, "reason") || strings.Contains(text, "complex") || strings.Contains(text, "architecture") {
		return "reasoning:0.90", "heavy"
	}
	return "simple:0.80", "cheap"
}

func contentTypeIsSSE(h http.Header) bool {
	mt, _, _ := mime.ParseMediaType(h.Get("Content-Type"))
	return mt == "text/event-stream"
}

func (s *Service) identifiersAvailable() bool {
	return s.cfg.Server.Identifiers.passthrough() || s.identifiers != nil
}

// initAdminKeys installs the #815 API-issued key store when the control-plane
// database is present. File-mode deployments simply have no API-issued keys.
func (s *Service) initAdminKeys() error {
	if s == nil || s.cfg == nil || s.configControlPlane == nil {
		return nil
	}
	maxLifetime, defaultOverlap, maxOverlap, err := adminKeyLifetimeSettings(s.cfg.Admin.Authentication.APIKeys)
	if err != nil {
		return err
	}
	s.adminKeyCfgMaxLifetime = maxLifetime
	s.adminKeyCfgDefaultOverlap = defaultOverlap
	s.adminKeyCfgDefaultOverlapSet = true
	s.adminKeyCfgMaxOverlap = maxOverlap
	// The lifecycle surface exists only where its authoritative tables do: a
	// deployment that has not applied the control-plane key migration keeps the
	// routes unmounted instead of advertising a store every call would fail on.
	for _, table := range []string{adminKeyMetadataTable, adminKeyGenerationTable, adminKeyOperationTable} {
		if !s.configControlPlane.Migrator().HasTable(table) {
			log.Printf("admin key lifecycle store unavailable; key lifecycle routes return 503 until the control-plane key migration is applied")
			return nil
		}
	}
	store := newAdminKeyStore(s.configControlPlane, time.Now)
	// #869: every issue, rotate and revoke writes its credential event inside the
	// key mutation's own transaction, so a failed audit insert rolls the key
	// change back instead of leaving an unaudited credential.
	store.recorder = s.adminKeyLifecycleRecorder
	s.adminKeys = store
	return nil
}

func (s *Service) initAdminClients() error {
	if s == nil || s.configControlPlane == nil {
		return nil
	}
	if !s.configControlPlane.Migrator().HasTable(adminClientTable) || !s.configControlPlane.Migrator().HasTable(adminClientCredentialTable) {
		log.Printf("admin client lifecycle store unavailable; client endpoints return unavailable until the control-plane client migration is applied")
		return nil
	}
	s.adminClients = &adminClientStore{db: s.configControlPlane, now: time.Now}
	s.adminClients.recorder = s.adminClientLifecycleRecorder
	s.adminClientMonitorStop = make(chan struct{})
	s.adminClientMonitorDone = make(chan struct{})
	go s.runAdminClientCredentialMonitor(s.adminClientMonitorStop, s.adminClientMonitorDone)
	return nil
}

func (s *Service) runAdminClientCredentialMonitor(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	monitor := func() { s.monitorAdminClientCredentials() }
	monitor()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			monitor()
		}
	}
}

func (s *Service) monitorAdminClientCredentials() {
	if s == nil || s.adminClients == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.adminClients.emitDueExpiryWarnings(ctx, 30*24*time.Hour)
	_ = s.adminClients.emitUnusedWarnings(ctx)
	if count, err := s.adminClients.expiringCount(ctx, 30*24*time.Hour); err == nil {
		s.adminMetrics().SetAdminCredentialsExpiring(count)
	}
	if count, err := s.adminClients.unusedCount(ctx); err == nil {
		s.adminMetrics().SetAdminClientCredentialsUnused(count)
	}
}

func (s *Service) adminClientLifecycleRecorder(tx *gorm.DB, event adminClientLifecycleEvent) error {
	return insertAdminCredentialEventTx(tx, AdminCredentialEvent{Kind: "client", Lifecycle: event.Action, ClientID: event.ClientID, CredentialID: event.CredentialID, Subject: adminAuditFieldValue(event.Subject), Actor: adminAuditFieldValue(event.Actor), RequestID: event.RequestID, Issuer: "local", Outcome: "success"})
}

// adminKeyLifecycleRecorder is the production #869 adapter for API-issued key
// lifecycle events. Only bounded enumerations and redacted identifiers reach the
// event row; no secret, verifier or request text is ever included.
func (s *Service) adminKeyLifecycleRecorder(tx *gorm.DB, event adminKeyLifecycleEvent) error {
	return insertAdminCredentialEventTx(tx, AdminCredentialEvent{
		Kind:         "adminkey",
		Lifecycle:    event.Action,
		CredentialID: event.KeyID,
		Subject:      adminAuditFieldValue(event.Subject),
		Issuer:       "local",
		Outcome:      "success",
	})
}

// startAdminMachineGeneration publishes the initial machine generation. It runs
// after the first policy synchronization so the generation is pinned to the
// snapshot that synchronization published. A first synchronization that failed
// leaves the bootstrap snapshot current: the plane still authenticates, and the
// policy freshness gate keeps mutating decisions fail-closed.
func (s *Service) startAdminMachineGeneration() error {
	if s == nil || s.cfg == nil || s.machineGenerationBuilder == nil {
		return nil
	}
	c := s.cfg.Admin.Authentication
	// Preserve the empty listener's existing trusted bootstrap setter seam. No
	// credential-empty default publication is needed to keep that plane closed.
	if len(s.cfg.Server.AdminAuth.APIKeys) == 0 && !adminMTLSTrustConfigured(c.MTLS) && len(c.Issuers) == 0 && len(c.Emergency.Credentials) == 0 {
		return nil
	}
	// Prepare INSIDE the publication, from the configuration and the authorizer
	// that are current under the lock. The policy poller and its LISTEN/NOTIFY
	// callback run concurrently from startup, so a generation prepared before the
	// lock could be pinned to an authorizer a synchronization already superseded -
	// and every later synchronization would then see "no change" and leave machine
	// requests on revoked grants.
	return s.publishMachinePlane(func(current machinePlaneSnapshot) (*machinePlanePublication, error) {
		if current.Config == nil || current.Authorizer == nil {
			return nil, errors.New("initial machine generation requires a published configuration and authorizer")
		}
		next, err := s.prepareAdminMachineConfigGeneration(current.Config, current.Authorizer)
		if err != nil {
			return nil, err
		}
		if next == nil {
			return nil, errors.New("initial machine generation requires a generation factory")
		}
		return &machinePlanePublication{Generation: next}, nil
	})
}
