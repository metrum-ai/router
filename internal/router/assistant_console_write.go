// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

type consoleWriteProposal struct {
	ID          string          `json:"proposal_id"`
	Operation   string          `json:"operation_id"`
	Method      string          `json:"method"`
	Path        string          `json:"path"`
	Body        json.RawMessage `json:"body,omitempty"`
	ETag        string          `json:"etag"`
	Destructive bool            `json:"destructive"`
	Phrase      string          `json:"confirmation_text"`
}
type consoleWriteBinding struct {
	subject, source, domain, credential string
	session                             [32]byte
}
type consoleWriteEntry struct {
	proposal     consoleWriteProposal
	owner        consoleWriteBinding
	targetDomain string
	expires      time.Time
	key          string
}
type consoleWriteRuntime struct {
	cookieKey [32]byte
	mux       *http.ServeMux
	mu        sync.Mutex
	entries   map[string]consoleWriteEntry
}
type consoleDispatchKey struct{}
type consoleDispatch struct {
	svc                        *Service
	actor                      Principal
	method, path, targetDomain string
}
type consoleWriteAuthenticator struct{ s *Service }

func (a consoleWriteAuthenticator) Authenticate(ctx context.Context, r *http.Request) (Principal, error) {
	d, ok := ctx.Value(consoleDispatchKey{}).(consoleDispatch)
	if !ok || d.svc != a.s || d.method != r.Method || d.path != r.URL.Path || d.actor.Kind != "console" || d.actor.consoleDomain == "" || !a.s.consoleWriteEnabled() {
		return Principal{}, ErrNoCredential
	}
	return d.actor, nil
}
func (s *Service) validConsoleDecision(ctx context.Context, p Principal, domain string) bool {
	d, ok := ctx.Value(consoleDispatchKey{}).(consoleDispatch)
	return ok && p.Kind == "console" && p == d.actor && d.svc == s && domain == d.targetDomain
}
func (s *Service) mountConsoleWrites() error {
	mux := http.NewServeMux()
	if err := s.MountAdminV1(mux, consoleWriteAuthenticator{s}, s.Authorize); err != nil {
		return err
	}
	rand.Read(s.consoleWrites.cookieKey[:])
	s.consoleWrites.entries = make(map[string]consoleWriteEntry)
	s.consoleWrites.mux = mux
	return nil
}
func (s *Service) consoleWriteEnabled() bool {
	cfg := s.cfg
	if s.configSnapshot != nil {
		cfg = s.configSnapshot.Load()
	}
	return cfg != nil && cfg.Server.AdminReports.Enabled && cfg.Server.AdminReports.Assistant.Enabled && cfg.Server.AdminReports.Assistant.AllowConsoleWrites
}

const consoleBindingCookie = "router_console_session"

func consoleRandomID() string { var v [32]byte; rand.Read(v[:]); return hex.EncodeToString(v[:]) }
func (s *Service) basicConsoleMAC(nonce string, sub adminAuthSubject) []byte {
	mac := hmac.New(sha256.New, s.consoleWrites.cookieKey[:])
	for _, part := range []string{nonce, sub.subject, sub.domain, sub.credentialID} {
		mac.Write([]byte(part))
		mac.Write([]byte{0})
	}
	return mac.Sum(nil)
}
func (s *Service) validBasicConsoleCookie(value string, sub adminAuthSubject) bool {
	nonce, signature, ok := strings.Cut(value, ".")
	if !ok || len(nonce) != 64 {
		return false
	}
	sig, err := hex.DecodeString(signature)
	return err == nil && hmac.Equal(sig, s.basicConsoleMAC(nonce, sub))
}
func (s *Service) setConsoleBindingCookie(w http.ResponseWriter, r *http.Request, prefix string, sub adminAuthSubject) {
	if s.consoleWrites.mux == nil {
		return
	}
	if c, err := r.Cookie(consoleBindingCookie); err == nil && s.validBasicConsoleCookie(c.Value, sub) {
		return
	}
	nonce := consoleRandomID()
	value := nonce + "." + hex.EncodeToString(s.basicConsoleMAC(nonce, sub))
	http.SetCookie(w, &http.Cookie{Name: consoleBindingCookie, Value: value, HttpOnly: true, Secure: requestIsHTTPS(r, s.cfg.Server.AdminAuth.Basic.TrustedProxyCIDRs), SameSite: http.SameSiteStrictMode, Path: prefix})
}
func (s *Service) consoleBinding(r *http.Request, sub adminAuthSubject) (consoleWriteBinding, bool) {
	if !s.consoleWriteEnabled() || sub.subject == "" || sub.domain == "" || sub.principal != nil || r.Header.Get("X-API-Key") != "" || bearerTokenFromRequest(r) != "" {
		return consoleWriteBinding{}, false
	}
	name := consoleBindingCookie
	switch sub.source {
	case "basic":
	case "oidc_session":
		if s.adminSession == nil {
			return consoleWriteBinding{}, false
		}
		name = s.adminSession.cookieName()
	default:
		return consoleWriteBinding{}, false
	}
	cookie, err := r.Cookie(name)
	if err != nil || cookie.Value == "" {
		return consoleWriteBinding{}, false
	}
	if sub.source == "basic" && !s.validBasicConsoleCookie(cookie.Value, sub) {
		return consoleWriteBinding{}, false
	}
	return consoleWriteBinding{sub.subject, sub.source, sub.domain, sub.credentialID, sha256.Sum256([]byte(cookie.Value))}, true
}

var consoleResourceID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

func consoleWritePath(template string, params map[string]string) (string, bool) {
	parts := strings.Split(template, "/")
	used := 0
	for i, part := range parts {
		if !strings.HasPrefix(part, "{") {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(part, "{"), "}")
		id := params[name]
		if !consoleResourceID.MatchString(id) || strings.HasPrefix(id, "rtr_") || strings.HasPrefix(id, "sk-") {
			return "", false
		}
		used++
		parts[i] = id
	}
	return strings.Join(parts, "/"), used == len(params)
}

func consoleWriteBody(op Operation, raw json.RawMessage) (json.RawMessage, bool) {
	if op.Request == nil {
		return nil, len(raw) == 0 || string(raw) == "null" || string(raw) == "{}"
	}
	if op.ID == "updateCaller" {
		if len(raw) > 4096 {
			return nil, false
		}
		var patch adminCallerUpdateRequest
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if d.Decode(&patch) != nil || d.Decode(&struct{}{}) != io.EOF || (patch.Allow == nil && patch.Rate == nil && patch.Labels == nil) {
			return nil, false
		}
		body, err := json.Marshal(patch)
		if err != nil {
			return nil, false
		}
		safe, err := assistantFilterText(string(body))
		return body, err == nil && safe == string(body)
	}
	if op.ID != "updateCallerQuota" || len(raw) > 4096 {
		return nil, false
	}
	type budget struct {
		Requests *int64 `json:"requests"`
		Tokens   *int64 `json:"tokens"`
	}
	var input struct {
		Quota *struct {
			Day     budget `json:"day"`
			Month   budget `json:"month"`
			SoftPct *int   `json:"soft_pct"`
		} `json:"quota"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || d.Decode(&struct{}{}) != io.EOF || input.Quota == nil {
		return nil, false
	}
	q := input.Quota
	for _, limit := range []*int64{q.Day.Requests, q.Day.Tokens, q.Month.Requests, q.Month.Tokens} {
		if limit == nil || *limit < 0 {
			return nil, false
		}
	}
	if q.SoftPct == nil || *q.SoftPct < 0 || *q.SoftPct > 100 {
		return nil, false
	}
	data, err := json.Marshal(input)
	return data, err == nil
}

func (s *Service) assistantQuotaConfig(r *http.Request) (*Config, string, error) {
	var deps ConfigAdminDeps
	if s.configControlPlane != nil {
		if s.cfg == nil {
			return nil, "", unavailableTool
		}
		deps.DB = s.configControlPlane.WithContext(r.Context())
		deps.RuntimeScope = s.cfg.Server.ConfigSource.RuntimeScope
	} else if s.configSnapshot != nil {
		deps.CurrentConfig = s.configSnapshot.Load
	}
	cfg, setID, _, err := newConfigAdminHandler(deps).activeConfigForRead()
	if err != nil {
		return nil, "", unavailableTool
	}
	return cfg, setID, nil
}

// Convert the four reviewed effective counters and threshold back to a caller
// declaration. Copying inherited values into the key would freeze their origins.
func (s *Service) consoleQuotaDeclaration(r *http.Request, id string, raw json.RawMessage) (json.RawMessage, error) {
	cfg, _, err := s.assistantQuotaConfig(r)
	if err != nil {
		return nil, err
	}
	for _, c := range cfg.Callers {
		if c.ID != id {
			continue
		}
		effective, err := cfg.ResolveCallerQuota(c)
		if err != nil {
			return nil, unavailableTool
		}
		var req adminCallerQuotaRequest
		if json.Unmarshal(raw, &req) != nil {
			return nil, invalidToolArgs
		}
		q := c.Quota
		e := effective.Quota
		update := func(stored *int64, current, proposed int64) {
			if proposed != current {
				*stored = proposed
			}
		}
		update(&q.Day.Requests, e.Day.Requests, req.Quota.Day.Requests)
		update(&q.Day.Tokens, e.Day.Tokens, req.Quota.Day.Tokens)
		update(&q.Month.Requests, e.Month.Requests, req.Quota.Month.Requests)
		update(&q.Month.Tokens, e.Month.Tokens, req.Quota.Month.Tokens)
		if req.Quota.SoftPct != e.SoftPct {
			q.SoftPct = req.Quota.SoftPct
		}
		if q.finite() {
			q.Unlimited = false
		}
		c.Quota = q
		if _, err := cfg.ResolveCallerQuota(c); err != nil {
			return nil, invalidToolArgs
		}
		return json.Marshal(adminCallerQuotaRequest{Quota: q})
	}
	return nil, missingToolData
}

func (s *Service) proposeConsoleWrite(r *http.Request, sub adminAuthSubject, operationID string, params map[string]string, body json.RawMessage) (consoleWriteProposal, error) {
	var empty consoleWriteProposal
	owner, ok := s.consoleBinding(r, sub)
	if !ok || s.consoleWrites.mux == nil {
		return empty, forbiddenTool
	}
	if _, _, denied := s.reportsAuthorize(r, sub, "admin:assistant", "use", false); denied {
		return empty, forbiddenTool
	}
	registry, err := s.adminV1ProductionRegistry()
	if err != nil {
		return empty, unavailableTool
	}
	op, ok := registry.Lookup(operationID)
	policy := assistantOperationPolicies[operationID]
	if !ok || policy.Class != assistantPropose || !adminOperationMutates(op) || op.Concurrency != AdminConcurrencyRevision || op.SensitiveResponse {
		return empty, forbiddenTool
	}
	path, ok := consoleWritePath(op.Path, params)
	if !ok {
		return empty, invalidToolArgs
	}
	canonical, ok := consoleWriteBody(op, body)
	if !ok {
		return empty, invalidToolArgs
	}
	target, err := http.NewRequestWithContext(r.Context(), op.Method, path, bytes.NewReader(canonical))
	if err != nil {
		return empty, invalidToolArgs
	}
	for k, v := range params {
		target.SetPathValue(k, v)
	}
	scoped := sub
	switch op.Domain {
	case AdminDomainGlobal, AdminDomainGlobalWildcard:
		scoped.domain = AdminGlobalDomain
	case AdminDomainCallerTarget:
		domain, err := AdminV1CallerResourceDomain(s.configControlPlane, s.cfg.Server.ConfigSource.RuntimeScope, target)
		if err != nil {
			return empty, unavailableTool
		}
		if domain == "" || (sub.domain != AdminGlobalDomain && sub.domain != domain) {
			return empty, forbiddenTool
		}
		scoped.domain = domain
	default:
		return empty, forbiddenTool
	}
	if _, _, denied := s.reportsAuthorize(r, scoped, op.Object, op.Action, false); denied {
		return empty, forbiddenTool
	}
	etag, _, err := s.adminV1CurrentETag(target)
	if err != nil || etag == "" {
		return empty, unavailableTool
	}
	if operationID == "updateCallerQuota" {
		if _, _, denied := s.reportsAuthorize(r, scoped, authzObjectAdminQuotas, authzActionRead, false); denied {
			return empty, forbiddenTool
		}
		canonical, err = s.consoleQuotaDeclaration(r, params["id"], canonical)
		if err != nil {
			return empty, err
		}
		current, _, err := s.adminV1CurrentETag(target)
		if err != nil || current != etag {
			return empty, unavailableTool
		}
	}
	p := consoleWriteProposal{ID: consoleRandomID(), Operation: op.ID, Path: path, Method: op.Method, Body: canonical, ETag: etag, Destructive: policy.Destructive}
	if p.Destructive {
		p.Phrase = op.Method + " " + path
	}
	now := time.Now()
	w := &s.consoleWrites
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, e := range w.entries {
		if !e.expires.After(now) {
			delete(w.entries, id)
		}
	}
	if len(w.entries) >= 1024 {
		return empty, unavailableTool
	}
	stored := p
	stored.Body = bytes.Clone(p.Body)
	w.entries[p.ID] = consoleWriteEntry{stored, owner, scoped.domain, now.Add(5 * time.Minute), consoleRandomID()}
	return p, nil
}

type consoleWriteOutcome struct {
	header http.Header
	status int
}

func (w *consoleWriteOutcome) Header() http.Header { return w.header }
func (w *consoleWriteOutcome) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *consoleWriteOutcome) Write(data []byte) (int, error) {
	w.WriteHeader(200)
	return len(data), nil
}

func (s *Service) handleConsoleWriteApply(w http.ResponseWriter, r *http.Request, sub adminAuthSubject) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(405)
		return
	}
	owner, ok := s.consoleBinding(r, sub)
	if !ok || s.consoleWrites.mux == nil {
		w.WriteHeader(403)
		return
	}
	if !s.validAdminReportsCSRF(w, r, r.URL.Path) {
		return
	}
	if status, _, denied := s.reportsAuthorize(r, sub, "admin:assistant", "use", false); denied {
		w.WriteHeader(status)
		return
	}
	var input struct {
		ID           string  `json:"proposal_id"`
		Confirmation *string `json:"confirmation"`
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || d.Decode(&struct{}{}) != io.EOF || input.Confirmation == nil {
		w.WriteHeader(400)
		return
	}
	rt := &s.consoleWrites
	rt.mu.Lock()
	entry, exists := rt.entries[input.ID]
	rt.mu.Unlock()
	if !exists || entry.owner != owner || !time.Now().Before(entry.expires) {
		w.WriteHeader(404)
		return
	}
	p := entry.proposal
	if *input.Confirmation != p.Phrase {
		w.WriteHeader(400)
		return
	}
	actor := Principal{Kind: "console", Subject: owner.subject, Issuer: owner.source, CredentialID: owner.credential, consoleDomain: owner.domain}
	ctx := context.WithValue(r.Context(), consoleDispatchKey{}, consoleDispatch{s, actor, p.Method, p.Path, entry.targetDomain})
	internal, err := http.NewRequestWithContext(ctx, p.Method, p.Path, bytes.NewReader(p.Body))
	if err != nil {
		w.WriteHeader(500)
		return
	}
	internal.RemoteAddr = r.RemoteAddr
	internal.Header.Set("Content-Type", "application/json")
	internal.Header.Set("If-Match", p.ETag)
	internal.Header.Set("Idempotency-Key", entry.key)
	result := consoleWriteOutcome{header: make(http.Header)}
	rt.mux.ServeHTTP(&result, internal)
	if result.status < 200 || result.status >= 500 {
		w.WriteHeader(503)
		return
	}
	w.WriteHeader(result.status)
}
