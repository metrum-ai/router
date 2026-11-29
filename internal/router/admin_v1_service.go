// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

// Production wiring for the /admin/v1 surface (metrum-ai/router#811/#816).
//
// MountAdminV1 is the one call the admin listener makes. It builds the mount
// dependencies from the running service and takes the two cross-lane seams as
// parameters, so this lane never has to wrap or reimplement authentication or
// authorization:
//
//	s.RegisterAdminRoutes(func(m *AdminMux) {
//	    if err := s.MountAdminV1(m, authenticator, authorizer.Authorize); err != nil {
//	        return err
//	    }
//	    return nil
//	})
//
// The durable sinks installed here are what make "no unaudited admin write" true at
// runtime: a control-plane mutation writes its change-event row in the change's
// transaction, a usage-database mutation writes its audit row in the change's
// transaction, refusals go to the security access log, and credential outcomes go to
// the credential-event table.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"gorm.io/gorm"
)

// MountAdminV1 mounts the versioned admin contract on r.
func (s *Service) MountAdminV1(r adminRouter, authenticate Authenticator, authorize func(ctx context.Context, principal Principal, domain, object, action string) error) error {
	if s == nil {
		return errors.New("service is nil")
	}
	if s.cfg == nil {
		return errors.New("service configuration is not loaded")
	}
	if authenticate == nil || authorize == nil {
		return errors.New("admin v1 mount requires the authentication and authorization seams")
	}
	authenticate = s.withContainmentWebhook(authenticate)
	s.adminAuthorizeFn = authorize
	registry, err := s.adminV1ProductionRegistry()
	if err != nil {
		return err
	}
	// The guarded policy operations are part of the production surface whenever a
	// transaction-capable usage store exists; their handlers need the same store.
	policyMounted := s.usage != nil && s.usage.db != nil
	// API-issued admin keys are mounted only for a service that owns the
	// authoritative key store: the operations and their handlers are composed
	// per service, so the shared default specs are never mutated and a file-mode
	// deployment never advertises routes it cannot serve.
	keyStoreMounted := s.adminKeys != nil
	idempotency, idempotencyOn := s.adminIdempotencyStore()
	settings := s.adminAPISettings()
	if err := RegisterAdminV1(r, AdminV1Deps{
		Registry:     registry,
		Authenticate: authenticate,
		Authorize:    s.Authorize,
		Handlers:     s.adminV1Handlers(registry, policyMounted, keyStoreMounted),
		ResolveDomain: func(principal Principal) string {
			return s.adminCredentialDomain(principal)
		},
		ResolveCallerDomain: func(r *http.Request) (string, error) {
			return AdminV1CallerResourceDomain(s.configControlPlane, s.cfg.Server.ConfigSource.RuntimeScope, r)
		},
		ResolveCapturedDomains: func(r *http.Request) ([]string, error) {
			if s.usage == nil {
				return nil, errAdminV1NoUsageStore
			}
			// Console retries authorize in the persisted approval domain even after deletion.
			// The mounted mutation verifies live ownership before changing the usage store.
			if d, ok := r.Context().Value(consoleDispatchKey{}).(consoleDispatch); ok && d.svc == s && d.method == r.Method && d.path == r.URL.Path {
				return []string{d.targetDomain}, nil
			}
			return AdminV1CapturedRowDomains(s.contentCaptureTargetDomains, r)
		},
		CurrentETag:       s.adminV1CurrentETag,
		PolicyCurrentETag: s.policyCurrentETag,
		CursorCodec:       NewAdminCursorCodec(nil),
		Pagination:        settings.pagination,
		Idempotency:       idempotency,
		IdempotencyOn:     idempotencyOn,
		Limiter:           NewAdminRateLimiter(settings.rateLimit),
		Throttle:          NewAdminAuthThrottle(settings.authFailureThrottle),
		Denials:           s.adminDenialSink(),
		CredentialEvents:  s.adminCredentialEventSink(),
		Observe:           s.adminObserveHookFor(),
		Audit:             s.adminAuditSink,
		Clock:             s.adminNow,
	}); err != nil {
		return err
	}
	s.runAdminCredentialAuditCounterFlusher()
	return nil
}

// adminV1Handlers binds every operation to its handler, adding the guarded
// policy handlers (with the real same-transaction audit writer) when the policy
// surface is mounted.
func (s *Service) adminV1Handlers(registry *AdminV1Registry, policyMounted, keyStoreMounted bool) map[string]http.HandlerFunc {
	handlers := s.adminV1HandlerSet(registry)
	if keyStoreMounted {
		for key, handler := range s.adminKeyHandlers() {
			handlers[key] = handler
		}
	}
	if s != nil {
		for key, handler := range s.adminClientHandlers() {
			handlers[key] = handler
		}
	}
	if !policyMounted || s.usage == nil {
		return handlers
	}
	for key, handler := range newPolicyAdminHandlersWithAudit(s.usage, s.policyAdminDeps(), policyMutationAuditWriter) {
		handlers[key] = handler
	}
	return handlers
}

// adminV1ProductionRegistry composes exactly the operations this service can
// serve: the shared default surface, plus the guarded policy operations when a
// transaction-capable usage store exists, plus the API-issued key lifecycle when
// this service owns the authoritative key store.
func (s *Service) adminV1ProductionRegistry() (*AdminV1Registry, error) {
	if s == nil {
		return nil, errors.New("service is nil")
	}
	policyMounted := s.usage != nil && s.usage.db != nil
	keyStoreMounted := s.adminKeys != nil
	auditMounted := s.usageDBHandle() != nil || s.configControlPlane != nil
	if !policyMounted && !keyStoreMounted && !auditMounted {
		return AdminV1DefaultRegistry()
	}
	operations := AdminV1Operations()
	if policyMounted {
		operations = append(operations, policyOperationSpecs()...)
	}
	if auditMounted {
		operations = append(operations, adminAuditExportOperationSpecs()...)
	}
	if keyStoreMounted {
		operations = append(operations, adminKeyOperations()...)
	}
	return NewAdminV1Registry(operations)
}

// adminV1HandlerSet binds every operation to the handler that serves its legacy
// route, including the reports adapter over the existing reports handler.
func (s *Service) adminV1HandlerSet(registry *AdminV1Registry) map[string]http.HandlerFunc {
	principalOf := func(r *http.Request) (Principal, string, bool) {
		principal, ok := PrincipalFrom(r.Context())
		if !ok {
			return Principal{}, "", false
		}
		return principal, s.adminCredentialDomain(principal), true
	}
	authorize := func(ctx context.Context, principal Principal, domain, object, action string) error {
		if s == nil {
			return ErrAuthorizationUnavailable
		}
		return s.Authorize(ctx, principal, domain, object, action)
	}
	extra := map[string]http.HandlerFunc{
		"tool.approvals.resolve":  s.handleToolApprovalResolution,
		"training.export":         s.handleTrainingExport,
		"training.outcomes.label": s.handleTrainingOutcome,
		"metrics.scrape":          s.handleAdminPlaneMetrics,
		"content.captures.delete": s.handleContentCaptureDelete,
		"content.captures.purge":  s.handleContentCapturePurgeExpired,
		"admin.operations.get":    adminOperationResourceHandler(s.configControlPlane, s.adminNow),
		"admin.backup.download":   adminBackupResultHandler(s.configControlPlane),
		"admin.backup.start": startAdminOperationHandler(s.configControlPlane, s.adminNow, "control-plane-backup", func(ctx context.Context, _ []byte, meta AdminAuditMeta) (any, error) {
			bundle, err := createControlPlaneBackup(ctx, s.configControlPlane, s.usageDBHandle(), s.adminNow())
			audit := s.adminOperationAudit(meta, bundle.SHA256)
			outcome, reason := "committed", ""
			if err != nil {
				outcome, reason = "failed", "backup_failed"
			}
			if auditErr := recordOperationAudit(ctx, s.usageDBHandle(), audit, outcome, reason); auditErr != nil {
				return nil, errors.New("backup audit could not be recorded")
			}
			return bundle, err
		}),
		"admin.backup.restore": startAdminOperationHandler(s.configControlPlane, s.adminNow, "control-plane-restore", func(ctx context.Context, raw []byte, meta AdminAuditMeta) (any, error) {
			var bundle controlPlaneBackupBundle
			if err := json.Unmarshal(raw, &bundle); err != nil {
				audit := s.adminOperationAudit(meta, adminAuditHash(raw))
				if auditErr := recordOperationAudit(ctx, s.usageDBHandle(), audit, "failed", "invalid_backup"); auditErr != nil {
					return nil, errors.New("restore audit could not be recorded")
				}
				return nil, errors.New("invalid backup bundle")
			}
			audit := s.adminOperationAudit(meta, bundle.SHA256)
			if err := restoreControlPlaneBackupWithAudit(ctx, s.configControlPlane, s.usageDBHandle(), bundle, audit); err != nil {
				return nil, err
			}
			if err := s.reloadActiveConfigFromDB(); err != nil {
				if auditErr := recordOperationAudit(ctx, s.usageDBHandle(), audit, "failed", "reload_failed"); auditErr != nil {
					return nil, errors.New("restored configuration reload and audit both failed")
				}
				return nil, errors.New("restored configuration could not be loaded")
			}
			return map[string]any{"restored": true}, nil
		}),
	}
	for key, handler := range adminAuditExportHandlers(s.usageDBHandle(), s.configControlPlane) {
		extra[key] = handler
	}
	handlers := AdminV1ServiceHandlers(
		registry,
		AdminV1ConfigAdminDeps(ConfigAdminDeps{
			DB:                      s.configControlPlane,
			RuntimeScope:            s.cfg.Server.ConfigSource.RuntimeScope,
			FileMode:                s.configControlPlane == nil,
			RequireValidationStatus: s.cfg.Server.ConfigSource.RequireValidationStatus,
			InstanceID:              s.configInstanceID,
			CurrentConfig:           func() *Config { return s.configSnapshot.Load() },
			LoadedRevision:          s.loadedConfigRevision,
			Reload:                  s.reloadActiveConfigFromDB,
			ReloadShadows:           s.loadShadowRunsFromDB,
			UsageDB:                 s.usageDBHandle,
			RecordAccess:            s.recordAdminSecurityAccess,
		}, principalOf, authorize),
		AdminV1CallerAdminDeps(CallerAdminDeps{
			DB:           s.configControlPlane,
			RuntimeScope: s.cfg.Server.ConfigSource.RuntimeScope,
			HoneytokenLastSeen: func() (map[string]string, error) {
				if s.usage == nil {
					return map[string]string{}, nil
				}
				return s.usage.honeytokenLastSeen()
			},
			ClaimWebhookNonce: func(tx *gorm.DB, principal Principal) error {
				err := s.claimContainmentNonce(tx, principal.containmentNonce, principal.containmentBodyHash, principal.containmentRetention, s.adminNow())
				if err != nil && strings.Contains(err.Error(), "already claimed") {
					return errContainmentNonceReplay
				}
				return err
			},
			AfterMutate: func(r *http.Request, callerID string) error {
				_ = callerID
				return s.reloadActiveConfigFromDB()
			},
		}, principalOf, authorize),
		s.handleAdminReports,
		extra,
	)
	for _, key := range []string{"callers.containment", "containment.webhook"} {
		if handler := handlers[key]; handler != nil {
			handlers[key] = s.securityContainmentEventHandler(handler)
		}
	}
	return handlers
}

func (s *Service) adminOperationAudit(meta AdminAuditMeta, digest string) *AdminAuditRecord {
	if s == nil || s.usageDBHandle() == nil {
		return nil
	}
	return &AdminAuditRecord{
		At: time.Now().UTC(), RuntimeScope: strings.TrimSpace(s.cfg.Server.ConfigSource.RuntimeScope),
		PrincipalSubject: meta.Subject, PrincipalKind: meta.Kind, CredentialID: meta.CredentialID,
		Issuer: meta.Issuer, Domain: meta.Domain, Object: meta.Object, Action: meta.Action,
		OperationID: meta.OperationID, RequestID: meta.RequestID,
		BeforeHash: auditBundleDigest(digest), Detail: "bundle-digest=" + auditBundleDigest(digest),
	}
}

// A hyphen keeps the bundle digest readable in audit storage while avoiding
// the generic sanitizer's rule for redacting unlabelled 64-character hashes.
func auditBundleDigest(digest string) string {
	if len(digest) != 64 {
		return digest
	}
	return digest[:32] + "-" + digest[32:]
}

func (s *Service) securityContainmentEventHandler(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		capture := &securityResponseCapture{header: make(http.Header)}
		next(capture, r)
		for key, values := range capture.header {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		status := capture.status
		if status == 0 {
			status = http.StatusOK
		}
		responseBody := capture.body.Bytes()
		w.WriteHeader(status)
		_, _ = w.Write(responseBody)
		if status < 200 || status >= 300 {
			return
		}
		var result struct {
			Status   string `json:"status"`
			CallerID string `json:"caller_id"`
		}
		if json.Unmarshal(responseBody, &result) != nil {
			return
		}
		eventType := "caller_containment"
		if result.Status == accountStatusSuspended {
			eventType = "caller_suspended"
		} else if result.Status == accountStatusActive {
			eventType = "caller_released"
		}
		principal, _ := PrincipalFrom(r.Context())
		s.recordSecurityAccessEvent(securityAccessEvent{
			TS: time.Now().UTC(), EventType: eventType, Surface: "admin_api", HTTPMethod: r.Method,
			PathTemplate: "/admin/v1/containment", StatusCode: status, Outcome: "allowed",
			CallerID: result.CallerID, AdminSubject: principal.Subject,
		})
	}
}

type securityResponseCapture struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (c *securityResponseCapture) Header() http.Header { return c.header }
func (c *securityResponseCapture) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}
func (c *securityResponseCapture) Write(body []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.body.Write(body)
}

// adminV1Authorize answers a handler's secondary check through the single
// authorization seam the listener supplied.
func (s *Service) adminV1Authorize(subject adminAuthSubject, permission string) bool {
	if s == nil || subject.principal == nil {
		return false
	}
	object, action, ok := adminPermissionObjectAction(permission)
	if !ok {
		return false
	}
	// The mount already recorded the decisions it took; a new decision needs the
	// listener's authorizer, which is installed on the request context's principal
	// path only. Without it the check fails closed.
	if s.adminAuthorizeFn == nil {
		return false
	}
	return s.adminAuthorizeFn(context.Background(), *subject.principal, subject.domain, object, action) == nil
}

// adminDenialSink records refusals in the existing security access log, synchronously
// so a refusal that cannot be recorded fails closed.
func (s *Service) adminDenialSink() AdminDenialSink {
	return adminDenialSinkFunc(func(ctx context.Context, record AdminDenialRecord) error {
		if s == nil || s.usage == nil || s.usage.db == nil {
			return errors.New("security access log is unavailable")
		}
		if err := s.usage.db.Create(&securityAccessEventRecord{
			TS: formatUsageTime(record.At), RequestID: record.RequestID, EventType: "admin_access",
			Surface: "admin", HTTPMethod: defaultString(record.Method, http.MethodGet), PathTemplate: record.Path,
			StatusCode: record.Status, Outcome: securityOutcome(record.Status),
			ReasonCode:     adminAuditFieldValue(record.ReasonCode),
			AuthSubject:    adminAuditFieldValue(record.PrincipalKind + ":" + record.PrincipalSubject),
			AuthSource:     adminAuditFieldValue(record.PrincipalKind),
			AdminSubject:   adminAuditFieldValue(record.PrincipalSubject),
			AdminDomain:    adminAuditFieldValue(record.Domain),
			CredentialKind: adminAuditFieldValue(record.PrincipalKind),
			CredentialID:   adminAuditFieldValue(record.CredentialID),
			Object:         adminAuditFieldValue(record.Object),
			Action:         adminAuditFieldValue(record.Action),
			OperationID:    adminAuditFieldValue(record.OperationID),
			ClientIPHash:   adminAuditFieldValue(record.ClientIPHash),
		}).Error; err != nil {
			return fmt.Errorf("record admin denial: %w", err)
		}
		if s.securityEventStream != nil {
			event := securityAccessEvent{
				TS: record.At, RequestID: record.RequestID, EventType: "admin_authz_failed", Surface: "admin_api",
				HTTPMethod: record.Method, PathTemplate: record.Path, StatusCode: record.Status,
				Outcome: securityOutcome(record.Status), ReasonCode: record.ReasonCode,
				CallerID: record.PrincipalSubject, AdminSubject: record.PrincipalSubject,
				IPAddress: record.SourceIP,
			}
			if isSecurityStreamEvent(event.EventType) {
				s.securityEventStream.record(event)
			}
		}
		return nil
	})
}

type adminDenialSinkFunc func(context.Context, AdminDenialRecord) error

func (f adminDenialSinkFunc) RecordDenial(ctx context.Context, record AdminDenialRecord) error {
	return f(ctx, record)
}

// adminCredentialEventSink records authentication outcomes in the control-plane
// credential-event table, falling back to the usage-side audit table when the
// deployment runs the control plane from a file.
func (s *Service) adminCredentialEventSink() AdminCredentialEventSink {
	if s == nil {
		return adminCredentialEventSinkFunc(func(context.Context, AdminCredentialEvent) error { return errors.New("service is nil") })
	}
	return adminCredentialEventSinkFunc(func(ctx context.Context, event AdminCredentialEvent) error {
		if s == nil {
			return errors.New("service is nil")
		}
		if event.At.IsZero() {
			event.At = time.Now().UTC()
		}
		if event.Lifecycle == "auth" && s.adminCredentialAuditCounterDB() != nil {
			if err := s.addAdminCredentialAuditCounter(ctx, event); err != nil {
				if errors.Is(err, errAdminCredentialAuditCounterCapacity) {
					return s.writeAdminCredentialEvent(ctx, event)
				}
				return err
			}
			return nil
		}
		return s.writeAdminCredentialEvent(ctx, event)
	})
}

func (s *Service) checkAdminCredentialAuditStore(ctx context.Context) error {
	if s == nil {
		return errors.New("service is nil")
	}
	if s.configControlPlane != nil {
		return s.configControlPlane.WithContext(ctx).Exec("SELECT 1").Error
	}
	if s.usage == nil || s.usage.db == nil {
		return errors.New("no database is available for credential events")
	}
	return s.usage.db.WithContext(ctx).Exec("SELECT 1").Error
}

func (s *Service) writeAdminCredentialEvent(ctx context.Context, event AdminCredentialEvent) error {
	if s == nil {
		return errors.New("service is nil")
	}
	if event.At.IsZero() {
		event.At = time.Now().UTC()
	}
	if s.configControlPlane != nil {
		return retryAuditedTxConflict(s.configControlPlane, func() error {
			return auditTransaction(s.configControlPlane.WithContext(ctx), func(tx *gorm.DB) error {
				return insertAdminCredentialEventTx(tx, event)
			})
		})
	}
	if s.usage == nil || s.usage.db == nil {
		return errors.New("no database is available for credential events")
	}
	if event.Count <= 0 {
		event.Count = 1
	}
	return retryAuditedTxConflict(s.usage.db, func() error {
		return auditTransaction(s.usage.db.WithContext(ctx), func(tx *gorm.DB) error {
			return insertAdminAuditUsageTx(tx, AdminAuditRecord{
				At: event.At, PrincipalSubject: event.Subject, PrincipalKind: event.Kind,
				CredentialID: event.CredentialID, Issuer: event.Issuer, RequestID: event.RequestID, Domain: AdminGlobalDomain,
				Outcome: event.Outcome, ReasonCode: event.ReasonCode, OperationID: "authentication",
				Action: event.Lifecycle, Detail: fmt.Sprintf("authentication_count=%d", event.Count),
			})
		})
	})
}

type adminCredentialEventSinkFunc func(context.Context, AdminCredentialEvent) error

func (f adminCredentialEventSinkFunc) RecordCredentialEvent(ctx context.Context, event AdminCredentialEvent) error {
	return f(ctx, event)
}

// adminV1CurrentETag is the strong validator of the configuration revision.
func (s *Service) adminV1CurrentETag(r *http.Request) (string, int64, error) {
	_ = r
	if s == nil || s.configControlPlane == nil {
		revision, _, _ := s.loadedConfigRevision()
		return AdminETagForRevision(revision), revision, nil
	}
	revision, err := currentRevisionForScope(s.configControlPlane, strings.TrimSpace(s.cfg.Server.ConfigSource.RuntimeScope))
	if err != nil {
		return "", 0, err
	}
	return AdminETagForRevision(revision), revision, nil
}

// adminAPISettings resolves the admin.api block. The block itself is wired into the
// configuration when the admin listener's `admin:` section lands (#809); until then
// the documented defaults apply.
func (s *Service) adminAPISettings() adminAPISettings {
	if s == nil || s.cfg == nil {
		return AdminAPIConfig{}.resolve()
	}
	return s.cfg.Server.AdminAPI.resolve()
}

// adminIdempotencyStore returns the Idempotency-Key store and whether store-mode
// operations are replay-protected. The configuration control-plane database persists
// records across restarts; a file-mode deployment keeps them for the process
// lifetime (documented in docs/ADMIN_API_V1.md).
func (s *Service) adminIdempotencyStore() (AdminIdempotencyKeyStore, bool) {
	if s == nil {
		return nil, false
	}
	settings := s.adminAPISettings()
	if store, ok := s.adminIdempotency.Load().(AdminIdempotencyKeyStore); ok && store != nil {
		return store, true
	}
	if s.configControlPlane != nil {
		if store, err := NewSQLAdminIdempotencyStore(s.configControlPlane, settings.idempotency); err == nil {
			s.adminIdempotency.Store(store)
			return store, true
		}
	}
	store := NewMemoryAdminIdempotencyStore(settings.idempotency, settings.rateLimit.MaxIdentities)
	s.adminIdempotency.Store(store)
	return store, true
}

// adminNow is the mount's clock.
func (s *Service) adminNow() time.Time { return time.Now().UTC() }

// StartAdminAuditJanitors starts the admin audit retention purge for every database that holds
// an admin audit table — the control-plane database (change events, credential events) and the
// usage database (usage audit table) are separate handles, so each gets its own janitor. The
// jobs run once immediately and then hourly in bounded batches, and stop when the returned
// channel is closed.
func (s *Service) StartAdminAuditJanitors() chan struct{} {
	stop := make(chan struct{})
	if s == nil {
		return stop
	}
	retentionDays := s.adminAPISettings().auditRetentionDays
	if s.configControlPlane != nil {
		s.adminAuditJanitorDone = append(s.adminAuditJanitorDone, StartAdminAuditJanitor(s.configControlPlane, time.Hour, retentionDays, stop))
	}
	if store, ok := s.adminIdempotencyStore(); ok {
		s.adminAuditJanitorDone = append(s.adminAuditJanitorDone, StartAdminIdempotencyJanitor(store, time.Hour, stop))
	}
	if s.usage != nil && s.usage.db != nil {
		s.adminAuditJanitorDone = append(s.adminAuditJanitorDone, StartAdminAuditJanitor(s.usage.db, time.Hour, retentionDays, stop))
		if s.consoleWrites.mux != nil && s.usage.db.Migrator().HasTable(&consoleApproval{}) {
			s.adminAuditJanitorDone = append(s.adminAuditJanitorDone, startExpiryJanitor(time.Hour, stop, s.pruneConsoleApprovals))
			if s.consoleWrites.inputReady {
				s.adminAuditJanitorDone = append(s.adminAuditJanitorDone, startExpiryJanitor(time.Hour, stop, s.pruneInputForms))
			}
		}
	}
	s.adminAuditJanitorStop = stop
	return stop
}

// StartAdminIdempotencyJanitor prunes expired idempotency and webhook nonce
// records in bounded batches immediately and then on the supplied interval.
func StartAdminIdempotencyJanitor(store AdminIdempotencyKeyStore, interval time.Duration, stop <-chan struct{}) <-chan struct{} {
	if store == nil {
		done := make(chan struct{})
		close(done)
		return done
	}
	return startExpiryJanitor(interval, stop, store.PruneExpired)
}

func startExpiryJanitor(interval time.Duration, stop <-chan struct{}, pruneBatch func(time.Time) (int64, error)) <-chan struct{} {
	done := make(chan struct{})
	if interval <= 0 {
		interval = time.Hour
	}
	prune := func() {
		for i := 0; i < 20; i++ {
			n, err := pruneBatch(time.Now().UTC())
			if err != nil || n == 0 {
				return
			}
		}
	}
	go func() {
		defer close(done)
		prune()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				prune()
			}
		}
	}()
	return done
}

// StartAdminAuditJanitor starts the retention purge for the admin audit tables in db. It runs
// once immediately and then on the given interval, deleting in bounded batches so it never
// issues one unbounded delete. The job stops when stop is closed.
func StartAdminAuditJanitor(db *gorm.DB, interval time.Duration, retentionDays int, stop <-chan struct{}) <-chan struct{} {
	return startAdminAuditJanitor(db, interval, retentionDays, stop, time.Now)
}

func startAdminAuditJanitor(db *gorm.DB, interval time.Duration, retentionDays int, stop <-chan struct{}, now func() time.Time) <-chan struct{} {
	done := make(chan struct{})
	if db == nil {
		close(done)
		return done
	}
	if interval <= 0 {
		interval = time.Hour
	}
	if retentionDays <= 0 {
		retentionDays = 90
	}
	if now == nil {
		now = time.Now
	}
	purge := func() {
		cutoff := now().UTC().Add(-time.Duration(retentionDays) * 24 * time.Hour)
		for i := 0; i < 20; i++ { // at most 20 bounded batches per tick
			removed, err := PurgeAdminAuditEventsBefore(db, cutoff)
			if err != nil || removed == 0 {
				return
			}
		}
	}
	go func() {
		defer close(done)
		purge()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				purge()
			}
		}
	}()
	return done
}
