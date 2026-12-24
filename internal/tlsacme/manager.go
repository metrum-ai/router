// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package tlsacme

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/metrum-ai/router/internal/tlsacme/dns"
)

// CertificateStatus describes the certificate a Manager serves. It carries
// metadata only: never key material and never a credential.
type CertificateStatus struct {
	Listener   string
	Domains    []string
	Issuer     string
	NotBefore  time.Time
	NotAfter   time.Time
	RenewalDue time.Time
	Source     string
	Valid      bool
	LastError  string
}

type managerOptions struct {
	logger      *log.Logger
	httpClient  *http.Client
	now         func() time.Time
	roll        func(int64) int64
	store       *Store
	provider    dns.Provider
	certifier   Certifier
	renewTicker time.Duration
}

// Option configures a Manager. Options exist for tests and for the router to
// inject a cached store; production uses them sparingly.
type Option func(*managerOptions)

// WithLogger sets the logger.
func WithLogger(logger *log.Logger) Option { return func(o *managerOptions) { o.logger = logger } }

// WithHTTPClient sets the client used for ACME and provider calls.
func WithHTTPClient(client *http.Client) Option {
	return func(o *managerOptions) { o.httpClient = client }
}

// WithNow overrides the clock.
func WithNow(now func() time.Time) Option { return func(o *managerOptions) { o.now = now } }

// WithRandomInt63 overrides the jitter source.
func WithRandomInt63(roll func(int64) int64) Option {
	return func(o *managerOptions) { o.roll = roll }
}

// WithStore overrides the certificate store.
func WithStore(store *Store) Option { return func(o *managerOptions) { o.store = store } }

// WithProvider overrides the DNS provider.
func WithProvider(provider dns.Provider) Option {
	return func(o *managerOptions) { o.provider = provider }
}

// WithCertifier overrides the ACME certifier.
func WithCertifier(certifier Certifier) Option {
	return func(o *managerOptions) { o.certifier = certifier }
}

// WithRenewTicker overrides the renewal loop interval (tests).
func WithRenewTicker(interval time.Duration) Option {
	return func(o *managerOptions) { o.renewTicker = interval }
}

// Manager owns the certificate lifecycle of one listener.
type Manager struct {
	cfg Config
	opt managerOptions

	store     *Store
	provider  dns.Provider
	certifier Certifier
	ari       *ariClient
	metrics   *metrics
	secrets   *secretSet

	mu           sync.RWMutex
	solverMu     sync.Mutex
	cachedSolver challengeSolver
	cert         *tls.Certificate
	record       *CertificateRecord
	deadline     time.Time
	loadedMod    time.Time
	source       string
	lastError    string
	zone         string

	attempts     int
	nextAttempt  time.Time
	ariRetryAt   time.Time
	lockBroken   bool
	reloadTicker time.Duration
	// lastReconcile bounds how often the managed DNS record is re-checked.
	lastReconcile time.Time
	// lastReloadCheck bounds how often the shared store is stat()ed.
	lastReloadCheck time.Time
}

// New builds a Manager for one listener. It never performs network I/O: the
// first issuance happens in EnsureCertificate and renewals in Run.
func New(cfg Config, opts ...Option) (*Manager, error) {
	normalized := cfg.Normalize()
	if err := normalized.Validate(); err != nil {
		return nil, err
	}
	options := managerOptions{
		now:         time.Now,
		roll:        randomRoll,
		renewTicker: 15 * time.Second,
	}
	for _, opt := range opts {
		opt(&options)
	}
	if options.logger == nil {
		options.logger = log.New(os.Stderr, "tls: ", log.LstdFlags)
	}
	if options.httpClient == nil {
		options.httpClient = &http.Client{Timeout: 60 * time.Second}
	}
	m := &Manager{
		cfg:          normalized,
		opt:          options,
		secrets:      &secretSet{},
		metrics:      newMetrics(normalized.Listener, normalized.ServeDomains()),
		reloadTicker: normalized.ReloadInterval,
	}
	if normalized.Mode == ModeOff {
		return m, nil
	}
	if normalized.CertificateSource == SourceFiles {
		if err := m.loadFiles(); err != nil {
			return nil, err
		}
		return m, nil
	}

	if deprecatedKeyType(normalized.KeyType) {
		m.logf("%s: key_type %s is deprecated and will be removed; use %s or %s", normalized.prefix(), normalized.KeyType, KeyTypeECDSAP384, KeyTypeRSA3072)
	}
	m.store = options.store
	if m.store == nil {
		store, err := OpenStore(normalized.CacheDir)
		if err != nil {
			return nil, err
		}
		m.store = store
	}
	m.ari = &ariClient{httpClient: options.httpClient}
	// Resolve the EAB key before the certifier is built: it is needed at
	// account registration, not at provider construction.
	eabHMACKey, err := m.resolveEABKey()
	if err != nil {
		return nil, err
	}
	// Resolve the DNS credentials even when a provider is injected, so provider
	// errors are scrubbed in both cases.
	resolvedCredentials, err := m.resolveDNSCredentials()
	if err != nil {
		return nil, err
	}
	m.provider = options.provider
	if m.provider == nil {
		provider, err := m.newProvider(context.Background(), resolvedCredentials)
		if err != nil {
			return nil, err
		}
		m.provider = provider
	}
	if options.certifier != nil {
		m.certifier = options.certifier
	} else {
		m.certifier = &acmeCertifier{
			directoryURL: normalizeDirectoryURL(normalized.DirectoryURL),
			email:        normalized.Email,
			acceptTOS:    normalized.AcceptTOS,
			keyType:      normalized.KeyType,
			httpClient:   options.httpClient,
			store:        m.store,
			solver:       &lazySolver{manager: m},
			eabKID:       normalized.EAB.KID,
			eabHMACKey:   eabHMACKey,
			now:          options.now,
			logf:         m.logf,
		}
	}
	return m, nil
}

// resolveEABKey reads and decodes the optional external account binding key.
// CAs hand it out base64url-encoded; ACME wants the raw bytes.
func (m *Manager) resolveEABKey() (string, error) {
	if m.cfg.EAB.KID == "" {
		return "", nil
	}
	encoded, err := m.secrets.resolve(m.cfg.EAB.HMACKey, m.cfg.prefix()+".eab.hmac_key")
	if err != nil {
		return "", err
	}
	raw, err := decodeEABKey(encoded)
	if err != nil {
		return "", fmt.Errorf("%s: eab.hmac_key is not valid base64url: %v", m.cfg.prefix(), err)
	}
	return string(raw), nil
}

// resolveDNSCredentials resolves the DNS secret references and registers every
// value for redaction. It runs for an injected provider too: the manager must
// scrub provider errors whether or not it built the provider itself.
func (m *Manager) resolveDNSCredentials() (dns.Credentials, error) {
	prefix := m.cfg.prefix() + ".dns.credentials"
	creds := m.cfg.DNS.Credentials
	var resolved dns.Credentials
	var err error
	resolve := func(ref SecretRef, label string, target *string) {
		if err != nil {
			return
		}
		*target, err = m.secrets.resolve(ref, label)
	}
	resolve(creds.APIToken, prefix+".api_token", &resolved.APIToken)
	resolve(creds.APIKey, prefix+".api_key", &resolved.APIKey)
	resolve(creds.Email, prefix+".email", &resolved.Email)
	resolve(creds.Token, prefix+".token", &resolved.Token)
	resolve(creds.AccessKeyID, prefix+".access_key_id", &resolved.AccessKeyID)
	resolve(creds.SecretAccessKey, prefix+".secret_access_key", &resolved.SecretAccessKey)
	resolve(creds.SessionToken, prefix+".session_token", &resolved.SessionToken)
	resolved.UseAmbientCredentials = creds.UseAmbientCredentials
	return resolved, err
}

// newProvider builds the configured provider from the resolved credentials.
func (m *Manager) newProvider(ctx context.Context, resolved dns.Credentials) (dns.Provider, error) {
	return dns.New(ctx, m.cfg.DNS.Provider, resolved, dns.Options{
		Zone:                   m.cfg.DNS.Zone,
		TTL:                    m.cfg.DNS.TTL,
		PropagationTimeout:     m.cfg.DNS.PropagationTimeout,
		PropagationNameservers: m.cfg.DNS.PropagationNameservers,
		HTTPClient:             m.opt.httpClient,
		Logger:                 m.opt.logger,
		Instruments:            dnsInstruments{m},
		Redact:                 m.secrets.redact,
		Now:                    m.opt.now,
	})
}

// dnsInstruments maps DNS provider events onto the TLS metrics.
type dnsInstruments struct{ m *Manager }

func (d dnsInstruments) DNSPresentFailure(provider string) {
	d.m.metrics.add(metricDNSPresentFailures, mergeLabels(d.m.metrics.baseLabels(), [2]string{"provider", provider}), 1)
}

func (d dnsInstruments) DNSConflict(provider, reason string) {
	d.m.metrics.add(metricDNSConflicts, [][2]string{{"provider", provider}, {"reason", reason}}, 1)
}

func (d dnsInstruments) DNSRecordsManaged(provider, recordType string, delta float64) {
	d.m.metrics.add(metricDNSRecordsManaged, [][2]string{{"provider", provider}, {"type", recordType}}, delta)
}

// Mode returns the configured mode.
func (m *Manager) Mode() string { return m.cfg.Mode }

// acmeEnabled reports whether this manager issues through ACME.
func (m *Manager) acmeEnabled() bool {
	return m.cfg.Mode == ModeRouter && m.cfg.CertificateSource == SourceACME
}

// Source reports how the served certificate was obtained: issued, store or
// files. It is metadata only.
func (m *Manager) Source() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.source
}

// TLSConfig returns a complete tls.Config for a listener that terminates TLS
// and has no other handshake policy. It is nil in off mode.
//
// A listener that composes TLS with something else (the admin listener adds
// mTLS client verification through its own GetConfigForClient) uses
// GetCertificate and CheckSNI instead and builds its own tls.Config, so exactly
// one GetConfigForClient exists.
func (m *Manager) TLSConfig() *tls.Config {
	if m == nil || m.cfg.Mode == ModeOff {
		return nil
	}
	cfg := &tls.Config{
		MinVersion:         m.minVersion(),
		NextProtos:         []string{"h2", "http/1.1"},
		GetCertificate:     m.GetCertificate,
		GetConfigForClient: m.configForClient,
	}
	if m.cfg.RequirePostQuantum {
		RequirePostQuantum(cfg)
	}
	return cfg
}

// RequirePostQuantum restricts a router-managed TLS connection to hybrid key exchange.
func RequirePostQuantum(cfg *tls.Config) {
	cfg.MinVersion = tls.VersionTLS13
	cfg.MaxVersion = tls.VersionTLS13
	cfg.CurvePreferences = []tls.CurveID{tls.X25519MLKEM768}
}

// minVersion is the configured TLS floor.
func (m *Manager) minVersion() uint16 {
	if m.cfg.MinVersion == "1.3" {
		return tls.VersionTLS13
	}
	return tls.VersionTLS12
}

// GetCertificate is the certificate-selection half of the listener seam. It
// serves the current certificate, reloads it from the shared store when another
// replica renewed it, and rejects a name the certificate does not cover.
func (m *Manager) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	// A handshake may notice a certificate another replica renewed, but it must
	// not wait on the CA: the ARI refinement happens on the renewal loop only.
	m.maybeReload(false)
	m.mu.RLock()
	cert := m.cert
	m.mu.RUnlock()
	if cert == nil {
		if hello != nil && m.acmeEnabled() {
			// A listener that has not obtained its certificate yet fails the
			// handshake instead of serving plaintext.
			return nil, fmt.Errorf("tls: no certificate available for %s", hello.ServerName)
		}
		return nil, errors.New("tls: no certificate configured")
	}
	if hello != nil && strings.TrimSpace(hello.ServerName) != "" {
		if !m.coversName(hello.ServerName) {
			return nil, fmt.Errorf("tls: no certificate for name %q", hello.ServerName)
		}
	}
	return cert, nil
}

// CheckSNI reports whether the configured certificate covers hello's server
// name. It is the second half of the listener seam: a listener that owns
// GetConfigForClient calls it before applying its own client-auth policy. An
// empty server name (a client that connected by address) is accepted.
func (m *Manager) CheckSNI(hello *tls.ClientHelloInfo) error {
	if m == nil || hello == nil {
		return nil
	}
	name := strings.TrimSpace(hello.ServerName)
	if name == "" {
		return nil
	}
	if !m.coversName(name) {
		return fmt.Errorf("tls: no certificate for name %q", name)
	}
	return nil
}

// configForClient lets a replica notice a renewal between handshakes.
func (m *Manager) configForClient(*tls.ClientHelloInfo) (*tls.Config, error) {
	m.maybeReload(false)
	return nil, nil
}

// ServesName reports whether the configured certificate covers name. It is the
// boolean form of CheckSNI, for a listener whose handshake hook asks for a
// yes/no answer and then fetches the certificate.
func (m *Manager) ServesName(name string) bool {
	if m == nil {
		return false
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return true
	}
	return m.coversName(name)
}

// coversName reports whether the served certificate covers a server name: the
// configured domain list first, then, when no list is configured (a files
// certificate without acme.domains), the certificate's own SANs.
func (m *Manager) coversName(name string) bool {
	name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
	configured := false
	for _, domain := range m.cfg.Domains {
		configured = true
		if domain == name {
			return true
		}
		if strings.HasPrefix(domain, "*.") {
			suffix := domain[1:] // ".example.com"
			if strings.HasSuffix(name, suffix) && strings.Count(name, ".") == strings.Count(strings.TrimPrefix(domain, "*."), ".")+1 {
				return true
			}
		}
	}
	if configured {
		return false
	}
	m.mu.RLock()
	cert := m.cert
	m.mu.RUnlock()
	if cert == nil || cert.Leaf == nil {
		return false
	}
	return cert.Leaf.VerifyHostname(name) == nil
}

// EnsureCertificate loads the stored certificate or obtains the first one. A
// failure is fatal for TLS mode: there is no plaintext fallback.
func (m *Manager) EnsureCertificate(ctx context.Context) error {
	switch {
	case m.cfg.Mode == ModeOff:
		return nil
	case m.cfg.CertificateSource == SourceFiles:
		return m.loadFiles()
	}
	record, err := m.store.LoadCertificate(m.cfg.Domains)
	if err != nil {
		return err
	}
	now := m.opt.now()
	if record != nil && now.Before(record.NotAfter) {
		// A usable certificate is served immediately. A renewal that is already
		// due happens in the background on the first tick, so an unavailable CA
		// delays a renewal instead of stopping a restart.
		if err := m.install(record, "store", true); err != nil {
			return err
		}
		if served := m.servedKeyType(); served != m.cfg.KeyType {
			m.logf("certificate for %s uses key type %s but %s is configured; serving it while a replacement is issued in the background", strings.Join(m.cfg.Domains, ","), served, m.cfg.KeyType)
		} else if m.due(now) {
			m.logf("certificate for %s is due for renewal; renewing in the background", strings.Join(m.cfg.Domains, ","))
		}
		m.reconcileManagedRecord(ctx)
		return nil
	}
	// Nothing usable is cached: issuance must succeed or the listener must not
	// start. An expired cache is reissued rather than failing outright, so a
	// long stop does not need manual cache surgery.
	timeoutCtx, cancel := context.WithTimeout(ctx, m.cfg.StartupTimeout)
	defer cancel()
	if err := m.issue(timeoutCtx); err != nil {
		return m.redactError(err)
	}
	m.reconcileManagedRecord(ctx)
	return nil
}

// logf formats a message, scrubs every resolved credential from it and logs it.
// Formatting first matters: a credential passed as an argument must never reach
// the log in clear.
func (m *Manager) logf(format string, args ...any) {
	if m.opt.logger == nil {
		return
	}
	m.opt.logger.Print(m.secrets.redact(fmt.Sprintf(format, args...)))
}

// redactError scrubs resolved credentials from an error before it leaves the
// package (startup logs and the caller's error text). The comparison is against
// the redacted text, never against the original twice, so a credential that a
// provider echoed back is always replaced.
func (m *Manager) redactError(err error) error {
	if err == nil {
		return nil
	}
	text := m.secrets.redact(err.Error())
	if text == err.Error() {
		return err
	}
	return errors.New(text)
}

// Run renews the certificate until ctx is cancelled.
func (m *Manager) Run(ctx context.Context) {
	if !m.acmeEnabled() {
		return
	}
	interval := m.opt.renewTicker
	if interval <= 0 {
		interval = 15 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.tick(ctx)
		}
	}
}

func (m *Manager) tick(ctx context.Context) {
	m.maybeReload(true)
	now := m.opt.now()
	m.reconcileManagedRecord(ctx)
	m.refreshValidity()
	if now.Before(m.nextAttempt) {
		return
	}
	if !m.due(now) {
		return
	}
	if err := m.issue(ctx); err != nil {
		if errors.Is(err, errIssuerBusy) {
			// Normal contention with the issuing replica: not a failure.
			return
		}
		m.attempts++
		m.nextAttempt = now.Add(retryDelay(m.attempts, m.cfg.Renewal, m.opt.roll))
		m.metrics.add(metricRenewalFailures, mergeLabels(m.metrics.baseLabels(), [2]string{"reason", classifyError(err)}), 1)
		m.mu.Lock()
		m.lastError = err.Error()
		m.mu.Unlock()
		m.logf("certificate renewal for %s failed: %s (retry in %s)", strings.Join(m.cfg.Domains, ","), err.Error(), time.Until(m.nextAttempt).Round(time.Second))
		return
	}
	m.attempts = 0
	m.nextAttempt = time.Time{}
}

// issue runs one ACME order under the issuer lock and installs the result.
func (m *Manager) issue(ctx context.Context) error {
	if m.provider == nil {
		return errors.New("tls: no DNS provider configured")
	}
	if m.lockBroken {
		return ErrLockUnsupported
	}
	release, err := m.store.TryLock()
	switch {
	case errors.Is(err, ErrLockBusy):
		// Another replica is issuing; serve the cached certificate and try
		// again on the next tick.
		return fmt.Errorf("%w: %v", errIssuerBusy, err)
	case errors.Is(err, ErrLockUnsupported):
		m.lockBroken = true
		m.metrics.add(metricIssuerLockFailures, m.metrics.baseLabels(), 1)
		m.logf("cache_dir %s cannot provide a POSIX lock; this replica will not issue certificates", m.store.Dir())
		return err
	case err != nil:
		return err
	}
	defer release()

	// Another replica may have renewed between this replica's due check and the
	// lock: adopt its certificate instead of ordering a duplicate.
	if stored, err := m.store.LoadCertificate(m.cfg.Domains); err != nil {
		return err
	} else if stored != nil {
		if m.prefersStored(stored) {
			if err := m.install(stored, "store", true); err != nil {
				return err
			}
		}
		if !m.due(m.opt.now()) {
			return nil
		}
	}
	started := m.opt.now()
	issued, err := m.certifier.Issue(ctx, m.cfg.Domains)
	if err != nil {
		m.metrics.add(metricACMEOrders, mergeLabels(m.metrics.baseLabels(), [2]string{"result", "error"}), 1)
		return err
	}
	m.metrics.add(metricACMEOrders, mergeLabels(m.metrics.baseLabels(), [2]string{"result", "success"}), 1)
	record := &CertificateRecord{
		Domains:        append([]string(nil), m.cfg.Domains...),
		CertificatePEM: issued.CertificatePEM,
		PrivateKeyPEM:  issued.PrivateKeyPEM,
		Issuer:         m.cfg.DirectoryURL,
		OrderURL:       issued.OrderURL,
		NotBefore:      issued.NotBefore,
		NotAfter:       issued.NotAfter,
		IssuedAt:       started.UTC(),
		KeyType:        m.cfg.KeyType,
	}
	if err := m.store.SaveCertificate(*record); err != nil {
		return err
	}
	if err := m.install(record, "issued", true); err != nil {
		return err
	}
	m.logf("certificate for %s issued, valid until %s", strings.Join(m.cfg.Domains, ","), record.NotAfter.UTC().Format(time.RFC3339))
	if m.cfg.DNS.Record.Manage {
		m.reconcileRecord(ctx)
	}
	return nil
}

// errIssuerBusy marks normal lock contention, which is not a failure.
var errIssuerBusy = errors.New("tls: another replica is issuing")

// reconcileInterval bounds how often the managed DNS record is re-checked in a
// running router, so a changed address converges without waiting for renewal.
const reconcileInterval = 5 * time.Minute

// reconcileManagedRecord reconciles the optional record when it is enabled and
// the interval has passed. Failures are logged and retried later.
func (m *Manager) reconcileManagedRecord(ctx context.Context) {
	if !m.acmeEnabled() || !m.cfg.DNS.Record.Manage {
		return
	}
	now := m.opt.now()
	m.mu.Lock()
	if !m.lastReconcile.IsZero() && now.Sub(m.lastReconcile) < reconcileInterval {
		m.mu.Unlock()
		return
	}
	m.lastReconcile = now
	m.mu.Unlock()
	m.reconcileRecord(ctx)
}

// reconcileRecord keeps the optional A/AAAA/CNAME record in sync with the
// configured value.
func (m *Manager) reconcileRecord(ctx context.Context) {
	zone, err := m.resolveZone(ctx)
	if err != nil {
		m.logf("managed DNS record: %s", err.Error())
		return
	}
	want := dns.Record{
		Type:  m.cfg.DNS.Record.Type,
		Name:  m.cfg.Domains[0],
		Value: m.cfg.DNS.Record.Value,
		TTL:   m.cfg.DNS.Record.TTL,
	}
	result, err := dns.Reconcile(ctx, m.provider, zone, want, m.cfg.DNS.Record.Owner, dns.Options{
		Logger:      m.opt.logger,
		Instruments: dnsInstruments{m},
		Redact:      m.secrets.redact,
	})
	if err != nil {
		m.logf("managed DNS record: %s", err.Error())
		return
	}
	if result.Conflicts > 0 {
		m.logf("managed DNS record %s %s conflicts with an existing record; left untouched", want.Type, want.Name)
	}
}

// resolveZone picks the DNS zone for the configured domains, asking the
// provider only when no zone is configured.
func (m *Manager) resolveZone(ctx context.Context) (string, error) {
	m.mu.RLock()
	zone := m.zone
	m.mu.RUnlock()
	if zone != "" {
		return zone, nil
	}
	if m.cfg.DNS.Zone != "" {
		m.mu.Lock()
		m.zone = m.cfg.DNS.Zone
		m.mu.Unlock()
		return m.cfg.DNS.Zone, nil
	}
	zones, err := m.provider.Zones(ctx)
	if err != nil {
		return "", err
	}
	resolved, err := dns.MatchZone(m.cfg.Domains, "", zones)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	m.zone = resolved
	m.mu.Unlock()
	return resolved, nil
}

// solverFor resolves the zone and returns the manager's one challenge solver.
// The solver keeps the ids of the records it created, so cleanup removes
// exactly those records.
func (m *Manager) solverFor(ctx context.Context) (challengeSolver, error) {
	m.solverMu.Lock()
	defer m.solverMu.Unlock()
	if m.cachedSolver != nil {
		return m.cachedSolver, nil
	}
	zone, err := m.resolveZone(ctx)
	if err != nil {
		return nil, err
	}
	solver := dns.NewSolver(m.provider, zone, dns.Options{
		TTL:                    m.cfg.DNS.TTL,
		PropagationTimeout:     m.cfg.DNS.PropagationTimeout,
		PropagationNameservers: m.cfg.DNS.PropagationNameservers,
		Logger:                 m.opt.logger,
		Instruments:            dnsInstruments{m},
		Redact:                 m.secrets.redact,
		Now:                    m.opt.now,
	})
	m.cachedSolver = solver
	return solver, nil
}

// lazySolver defers zone resolution until the first challenge, so building a
// Manager stays free of network I/O.
type lazySolver struct{ manager *Manager }

func (l *lazySolver) Present(ctx context.Context, domain, value string) error {
	solver, err := l.manager.solverFor(ctx)
	if err != nil {
		return err
	}
	return solver.Present(ctx, domain, value)
}

func (l *lazySolver) Cleanup(ctx context.Context, domain, value string) error {
	solver, err := l.manager.solverFor(ctx)
	if err != nil {
		return err
	}
	return solver.Cleanup(ctx, domain, value)
}

// install parses a record, makes it the served certificate and schedules its
// renewal. refineDeadline enables the CA renewal-information lookup; it is off
// on the handshake path, which must never wait on the CA.
func (m *Manager) install(record *CertificateRecord, source string, refineDeadline bool) error {
	cert, err := tls.X509KeyPair(record.CertificatePEM, record.PrivateKeyPEM)
	if err != nil {
		return fmt.Errorf("tls: load certificate for %s: %w", strings.Join(record.Domains, ","), err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return fmt.Errorf("tls: parse certificate: %w", err)
	}
	cert.Leaf = leaf
	if err := m.validateLeaf(leaf); err != nil {
		return err
	}
	now := m.opt.now()
	deadline := renewalDeadline(leaf.NotBefore, leaf.NotAfter, m.cfg.Renewal, m.opt.roll)
	if publicKeyType(leaf.PublicKey) != m.cfg.KeyType {
		// A configuration change replaces the key now rather than at expiry.
		deadline = now
	} else if refineDeadline && m.cfg.Renewal.ariEnabled() {
		deadline = m.applyARIRefined(deadline, leaf)
	}
	m.mu.Lock()
	m.cert = &cert
	m.record = record
	m.deadline = deadline
	m.source = source
	m.lastError = ""
	m.mu.Unlock()
	m.metrics.observeCertificate(record, deadline, now)
	return nil
}

// applyARIRefined fetches the CA renewal information under a short bounded
// context. It only runs from the startup/renewal paths, never a handshake.
func (m *Manager) applyARIRefined(ratioDeadline time.Time, leaf *x509.Certificate) time.Time {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return m.applyARI(ctx, ratioDeadline, leaf)
}

// applyARI replaces the ratio deadline with a random point of the CA's
// suggested renewal window. Every failure keeps the ratio deadline.
func (m *Manager) applyARI(ctx context.Context, ratioDeadline time.Time, leaf *x509.Certificate) time.Time {
	now := m.opt.now()
	m.mu.RLock()
	retryAt := m.ariRetryAt
	m.mu.RUnlock()
	if !retryAt.IsZero() && now.Before(retryAt) {
		return ratioDeadline
	}
	start, end, err := m.ari.window(ctx, normalizeDirectoryURL(m.cfg.DirectoryURL), leaf)
	if err != nil {
		m.metrics.add(metricARIFailures, m.metrics.baseLabels(), 1)
		m.mu.Lock()
		m.ariRetryAt = now.Add(time.Hour)
		m.mu.Unlock()
		if !errors.Is(err, errARIUnsupported) {
			m.logf("renewal information unavailable, using the configured renewal ratio: %s", err.Error())
		}
		return ratioDeadline
	}
	span := int64(end.Sub(start))
	if span <= 0 {
		return ratioDeadline
	}
	return start.Add(time.Duration(m.opt.roll(span)))
}

// validateLeaf rejects a certificate that is expired, not yet valid, or does
// not cover every configured domain. Every path that installs a certificate
// (store, ACME, files) uses it, so the three modes behave the same way.
func (m *Manager) validateLeaf(leaf *x509.Certificate) error {
	now := m.opt.now()
	if !now.Before(leaf.NotAfter) {
		return fmt.Errorf("tls: certificate for %s expired at %s", strings.Join(m.cfg.Domains, ","), leaf.NotAfter.UTC().Format(time.RFC3339))
	}
	if leaf.NotBefore.After(now.Add(5 * time.Minute)) {
		return fmt.Errorf("tls: certificate for %s is not valid before %s", strings.Join(m.cfg.Domains, ","), leaf.NotBefore.UTC().Format(time.RFC3339))
	}
	for _, domain := range m.cfg.Domains {
		if err := leaf.VerifyHostname(domain); err != nil {
			return fmt.Errorf("tls: certificate does not cover %q: %w", domain, err)
		}
	}
	return nil
}

// due reports whether the certificate should be renewed now.
func (m *Manager) due(now time.Time) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.record == nil || m.cert == nil {
		return true
	}
	if m.deadline.IsZero() {
		return false
	}
	return renewalDueOrExpired(m.deadline, now)
}

// servedKeyType names the key type of the served certificate, or "" when none is
// loaded. It reads the certificate itself, not the label in the stored record.
func (m *Manager) servedKeyType() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.cert == nil || m.cert.Leaf == nil {
		return ""
	}
	return publicKeyType(m.cert.Leaf.PublicKey)
}

// prefersStored reports whether a stored certificate should replace the served
// one. The configured key type outranks a later expiry: a replacement may be
// shorter-lived than the certificate it replaces, and a replica that still runs
// the previous key_type may write to the same store.
func (m *Manager) prefersStored(stored *CertificateRecord) bool {
	now := m.opt.now()
	if !now.Before(stored.NotAfter) {
		return false
	}
	m.mu.RLock()
	current := m.record
	m.mu.RUnlock()
	if current == nil || !now.Before(current.NotAfter) {
		return true
	}
	storedMatches := certificateKeyType(stored.CertificatePEM) == m.cfg.KeyType
	if servedMatches := m.servedKeyType() == m.cfg.KeyType; storedMatches != servedMatches {
		return storedMatches
	}
	return stored.NotAfter.After(current.NotAfter)
}

// certificateKeyType names the key type of the first certificate in certPEM, or
// "" when it cannot be parsed.
func certificateKeyType(certPEM []byte) string {
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return ""
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return ""
	}
	return publicKeyType(leaf.PublicKey)
}

// maybeReload picks up a certificate another replica wrote. refineDeadline
// enables the CA renewal-information lookup and is false on the handshake path.
func (m *Manager) maybeReload(refineDeadline bool) {
	if m.store == nil || !m.acmeEnabled() {
		return
	}
	now := m.opt.now()
	m.mu.Lock()
	if !m.lastReloadCheck.IsZero() && now.Sub(m.lastReloadCheck) < m.reloadTicker {
		m.mu.Unlock()
		return
	}
	m.lastReloadCheck = now
	m.mu.Unlock()
	modified := m.store.CertificatesModified()
	m.mu.RLock()
	loaded := m.loadedMod
	m.mu.RUnlock()
	if modified.IsZero() || !modified.After(loaded) {
		return
	}
	record, err := m.store.LoadCertificate(m.cfg.Domains)
	if err != nil {
		m.logf("reload certificate: %s", err.Error())
		return
	}
	if record == nil || !m.prefersStored(record) {
		m.mu.Lock()
		m.loadedMod = modified
		m.mu.Unlock()
		return
	}
	if err := m.install(record, "store", refineDeadline); err != nil {
		m.logf("reload certificate: %s", err.Error())
		return
	}
	m.mu.Lock()
	m.loadedMod = modified
	m.mu.Unlock()
	m.logf("picked up renewed certificate for %s from the shared store", strings.Join(m.cfg.Domains, ","))
}

// loadFiles loads a static certificate and key (mode files).
func (m *Manager) loadFiles() error {
	certPEM, err := os.ReadFile(m.cfg.CertFile)
	if err != nil {
		return fmt.Errorf("tls: read cert_file: %w", err)
	}
	keyPEM, err := os.ReadFile(m.cfg.KeyFile)
	if err != nil {
		return fmt.Errorf("tls: read key_file: %w", err)
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return fmt.Errorf("tls: load cert_file/key_file: %w", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return fmt.Errorf("tls: parse cert_file: %w", err)
	}
	cert.Leaf = leaf
	if err := m.validateLeaf(leaf); err != nil {
		return err
	}
	if info, err := os.Stat(m.cfg.KeyFile); err != nil {
		return fmt.Errorf("tls: stat key_file: %w", err)
	} else if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("tls: key_file %s is group- or world-accessible (%04o); require 0600", m.cfg.KeyFile, perm)
	}
	deadline := renewalDeadline(leaf.NotBefore, leaf.NotAfter, m.cfg.Renewal, m.opt.roll)
	m.mu.Lock()
	m.cert = &cert
	m.record = &CertificateRecord{
		Domains:        append([]string(nil), m.cfg.Domains...),
		CertificatePEM: certPEM,
		PrivateKeyPEM:  keyPEM,
		Issuer:         leaf.Issuer.CommonName,
		NotBefore:      leaf.NotBefore,
		NotAfter:       leaf.NotAfter,
		IssuedAt:       leaf.NotBefore,
		KeyType:        publicKeyType(leaf.PublicKey),
	}
	m.deadline = deadline
	m.source = "files"
	m.mu.Unlock()
	m.metrics.observeCertificate(m.record, deadline, m.opt.now())
	return nil
}

// Status returns the served certificate metadata.
func (m *Manager) Status() []CertificateStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.record == nil {
		return nil
	}
	return []CertificateStatus{{
		Listener:   m.cfg.Listener,
		Domains:    append([]string(nil), m.record.Domains...),
		Issuer:     m.record.Issuer,
		NotBefore:  m.record.NotBefore,
		NotAfter:   m.record.NotAfter,
		RenewalDue: m.deadline,
		Source:     m.source,
		Valid:      m.opt.now().Before(m.record.NotAfter) && !m.opt.now().Before(m.record.NotBefore),
		LastError:  m.lastError,
	}}
}

// Prometheus returns the TLS metric series. In off mode it is empty, so a v4.7
// configuration keeps byte-identical /metrics output.
func (m *Manager) Prometheus() string {
	if m == nil || m.cfg.Mode == ModeOff {
		return ""
	}
	m.refreshValidity()
	return m.metrics.prometheus()
}

// refreshValidity recomputes the time-dependent validity gauge: a certificate
// whose renewals keep failing turns invalid at its expiry, not at the next
// installation.
func (m *Manager) refreshValidity() {
	m.mu.RLock()
	record := m.record
	deadline := m.deadline
	m.mu.RUnlock()
	if record == nil {
		return
	}
	m.metrics.observeCertificate(record, deadline, m.opt.now())
}

// classifyError labels a renewal failure with a bounded reason value.
func classifyError(err error) string {
	switch {
	case errors.Is(err, errIssuerBusy):
		return "busy"
	case errors.Is(err, ErrLockUnsupported):
		return "lock"
	case errors.Is(err, ErrLockBusy):
		return "lock"
	}
	text := err.Error()
	switch {
	case strings.HasPrefix(text, "dns:"):
		return "dns"
	case strings.HasPrefix(text, "acme:"):
		return "acme"
	case strings.HasPrefix(text, "tls:"):
		return "tls"
	}
	return "other"
}
