// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package tlsacme

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/acme"
)

// keyMigrationConfig is the ACME configuration for one cache against env.
func keyMigrationConfig(t *testing.T, env pebbleEnv, keyType string) Config {
	t.Helper()
	t.Setenv("CF_DNS_API_TOKEN", "unused-test-value")
	cfg := validACMEConfig()
	cfg.CacheDir = t.TempDir()
	cfg.Domains = []string{"router.example.com"}
	cfg.DirectoryURL = env.directoryURL
	cfg.KeyType = keyType
	cfg.DNS.Zone = "example.com"
	cfg.DNS.PropagationNameservers = []string{fmt.Sprintf("127.0.0.1:%d", env.dnsPort)}
	cfg.DNS.PropagationTimeout = 20 * time.Second
	cfg.Renewal.UseARI = boolPtr(false)
	return cfg
}

func newKeyMigrationManager(t *testing.T, env pebbleEnv, cfg Config, logs io.Writer, opts ...Option) *Manager {
	t.Helper()
	manager, err := New(cfg, append([]Option{
		WithProvider(env.provider), WithHTTPClient(env.client), WithLogger(log.New(logs, "", 0)),
	}, opts...)...)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	return manager
}

// seedP256Account registers an account the way releases before the P-384
// default did and stores it without a pending key.
func seedP256Account(t *testing.T, env pebbleEnv, store *Store) AccountRecord {
	t.Helper()
	key, keyPEM, err := generateKey(KeyTypeECDSAP256)
	if err != nil {
		t.Fatal(err)
	}
	client := &acme.Client{Key: key, DirectoryURL: env.directoryURL, HTTPClient: env.client}
	registered, err := client.Register(context.Background(), &acme.Account{}, acme.AcceptTOS)
	if err != nil {
		t.Fatalf("register P-256 account: %v", err)
	}
	record := AccountRecord{DirectoryURL: env.directoryURL, PrivateKeyPEM: keyPEM, URL: registered.URI}
	if err := store.SaveAccount(record); err != nil {
		t.Fatal(err)
	}
	return record
}

func loadAccount(t *testing.T, store *Store, directoryURL string) *AccountRecord {
	t.Helper()
	record, err := store.LoadAccount(directoryURL)
	if err != nil || record == nil {
		t.Fatalf("load account: %+v, %v", record, err)
	}
	return record
}

// requireMigratedAccount checks that the account kept its URL, holds one P-384
// key and that the CA accepts that key.
func requireMigratedAccount(t *testing.T, env pebbleEnv, store *Store, wantURL string) *AccountRecord {
	t.Helper()
	record := loadAccount(t, store, env.directoryURL)
	if record.URL != wantURL {
		t.Fatalf("account URL = %q, want the original %q", record.URL, wantURL)
	}
	if len(record.PendingPrivateKeyPEM) != 0 {
		t.Fatal("a pending account key was left behind")
	}
	key, err := parsePrivateKey(record.PrivateKeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	if got := publicKeyType(key.Public()); got != KeyTypeECDSAP384 {
		t.Fatalf("account key type = %s, want %s", got, KeyTypeECDSAP384)
	}
	client := &acme.Client{Key: key, DirectoryURL: env.directoryURL, HTTPClient: env.client}
	account, err := client.GetReg(context.Background(), "")
	if err != nil || account.URI != wantURL {
		t.Fatalf("CA account for the stored key = %+v, %v; want %s", account, err, wantURL)
	}
	return record
}

func servedSerial(t *testing.T, manager *Manager) string {
	t.Helper()
	cert, err := manager.GetCertificate(nil)
	if err != nil {
		t.Fatalf("no certificate served: %v", err)
	}
	return cert.Leaf.SerialNumber.String()
}

func TestPebbleKeyTypesOnNewInstall(t *testing.T) {
	env := startPebble(t, t.TempDir())
	for configured, want := range map[string]string{
		"":               KeyTypeECDSAP384,
		KeyTypeRSA3072:   KeyTypeRSA3072,
		KeyTypeECDSAP256: KeyTypeECDSAP256,
		KeyTypeRSA2048:   KeyTypeRSA2048,
	} {
		t.Run("key_type="+configured, func(t *testing.T) {
			manager := newKeyMigrationManager(t, env, keyMigrationConfig(t, env, configured), io.Discard)
			if err := manager.EnsureCertificate(context.Background()); err != nil {
				t.Fatalf("issue: %v", err)
			}
			if got := manager.servedKeyType(); got != want {
				t.Fatalf("certificate key type = %s, want %s", got, want)
			}
			if manager.due(time.Now()) {
				t.Fatal("a fresh certificate of the configured type must not be due")
			}
			account := loadAccount(t, manager.store, env.directoryURL)
			requireMigratedAccount(t, env, manager.store, account.URL)
		})
	}
}

// TestPebbleUpgradeFromP256AndRollback starts from a P-256 cache, moves it to
// P-384 and then rolls the configuration back.
func TestPebbleUpgradeFromP256AndRollback(t *testing.T) {
	env := startPebble(t, t.TempDir())
	cfg := keyMigrationConfig(t, env, "")
	store, err := OpenStore(cfg.CacheDir)
	if err != nil {
		t.Fatal(err)
	}
	original := seedP256Account(t, env, store)
	now := time.Now()
	// The old certificate outlives Pebble's 180 second one, as a 90 day
	// certificate would outlive its replacement when a CA shortens lifetimes.
	old := makeTestCertificateWithKey(t, KeyTypeECDSAP256, cfg.Domains, now.Add(-time.Hour), now.Add(48*time.Hour))
	if err := store.SaveCertificate(CertificateRecord{
		Domains: cfg.Domains, CertificatePEM: old.CertificatePEM, PrivateKeyPEM: old.PrivateKeyPEM,
		NotBefore: old.NotBefore, NotAfter: old.NotAfter, KeyType: KeyTypeECDSAP256,
	}); err != nil {
		t.Fatal(err)
	}
	oldSerial := leafSerial(t, old.CertificatePEM).String()

	ctx := context.Background()
	clock := WithNow(func() time.Time { return now })
	manager := newKeyMigrationManager(t, env, cfg, io.Discard, clock)
	replica := newKeyMigrationManager(t, env, cfg, io.Discard, clock)
	for _, m := range []*Manager{manager, replica} {
		if err := m.EnsureCertificate(ctx); err != nil {
			t.Fatalf("startup with a P-256 cache: %v", err)
		}
		if servedSerial(t, m) != oldSerial {
			t.Fatal("startup must serve the cached P-256 certificate")
		}
	}

	env.provider.setFailCreate(true)
	manager.tick(ctx)
	if servedSerial(t, manager) != oldSerial {
		t.Fatal("a failed replacement must keep the P-256 certificate served")
	}
	if stored, err := store.LoadCertificate(cfg.Domains); err != nil || leafSerial(t, stored.CertificatePEM).String() != oldSerial {
		t.Fatalf("a failed replacement changed the stored certificate: %v", err)
	}
	env.provider.setFailCreate(false)
	now = manager.nextAttempt
	manager.tick(ctx)
	if got := manager.servedKeyType(); got != KeyTypeECDSAP384 {
		t.Fatalf("served key type after upgrade = %s (last error %q)", got, manager.Status()[0].LastError)
	}
	if manager.due(now) {
		t.Fatal("the replacement must not be due again")
	}
	replica.lastReloadCheck = time.Time{}
	replica.maybeReload(false)
	if servedSerial(t, replica) != servedSerial(t, manager) {
		t.Fatal("a replica must adopt the P-384 certificate even though it expires sooner")
	}
	migrated := requireMigratedAccount(t, env, store, original.URL)

	restarted := newKeyMigrationManager(t, env, cfg, io.Discard, clock)
	if err := restarted.EnsureCertificate(ctx); err != nil {
		t.Fatal(err)
	}
	if restarted.Source() != "store" || restarted.due(now) {
		t.Fatal("a restart after the upgrade must reuse the P-384 certificate")
	}

	// Roll the configuration back. The account stays on P-384, which earlier
	// releases can also load and sign with.
	var logs bytes.Buffer
	rollbackCfg := cfg
	rollbackCfg.KeyType = KeyTypeECDSAP256
	rollback := newKeyMigrationManager(t, env, rollbackCfg, &logs, clock)
	if !strings.Contains(logs.String(), "key_type ecdsa_p256 is deprecated") {
		t.Fatalf("no deprecation warning in %q", logs.String())
	}
	if err := rollback.EnsureCertificate(ctx); err != nil {
		t.Fatal(err)
	}
	if got := rollback.servedKeyType(); got != KeyTypeECDSAP384 {
		t.Fatalf("rollback must first serve the cached certificate, got %s", got)
	}
	rollback.tick(ctx)
	if got := rollback.servedKeyType(); got != KeyTypeECDSAP256 {
		t.Fatalf("served key type after rollback = %s (last error %q)", got, rollback.Status()[0].LastError)
	}
	after := requireMigratedAccount(t, env, store, original.URL)
	if !bytes.Equal(after.PrivateKeyPEM, migrated.PrivateKeyPEM) {
		t.Fatal("rollback must not roll the account key again")
	}
}

// TestPebbleAccountKeyRolloverRecovery stops a rollover at each point where the
// CA and the disk can disagree, then issues again from what is on disk.
func TestPebbleAccountKeyRolloverRecovery(t *testing.T) {
	env := startPebble(t, t.TempDir())
	const keyChangePath = "/rollover-account-key"
	crash := errors.New("simulated crash")

	tests := []struct {
		name string
		// keyChange handles the first rollover request in place of the network.
		keyChange func(*http.Request) (*http.Response, error)
		// firstAccepted is whether the interrupted run may still issue.
		firstAccepted bool
		// probeFails makes the CA unreachable after the rollover request.
		probeFails bool
		wantOldKey bool
	}{
		{
			name:       "crash before the CA receives the request",
			keyChange:  func(*http.Request) (*http.Response, error) { return nil, crash },
			probeFails: true,
			wantOldKey: true,
		},
		{
			name: "crash after the CA switches",
			keyChange: func(req *http.Request) (*http.Response, error) {
				return nil, forwardAndDrop(env.client.Transport, req, crash)
			},
			probeFails: true,
			wantOldKey: true,
		},
		{
			name: "response lost after the CA switches",
			keyChange: func(req *http.Request) (*http.Response, error) {
				return nil, forwardAndDrop(env.client.Transport, req, crash)
			},
			firstAccepted: true,
		},
		{
			name: "CA refuses the change",
			keyChange: func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusForbidden, Status: "403 Forbidden", Header: http.Header{}, Request: req,
					Body: io.NopCloser(strings.NewReader(`{"type":"urn:ietf:params:acme:error:unauthorized","status":403}`)),
				}, nil
			},
			firstAccepted: true,
			wantOldKey:    true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := keyMigrationConfig(t, env, "")
			store, err := OpenStore(cfg.CacheDir)
			if err != nil {
				t.Fatal(err)
			}
			original := seedP256Account(t, env, store)
			ctx := context.Background()

			var pendingAtRequest []byte
			down := false
			interrupted := env
			interrupted.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if down {
					return nil, crash
				}
				if req.URL.Path != keyChangePath {
					return env.client.Transport.RoundTrip(req)
				}
				pendingAtRequest = loadAccount(t, store, env.directoryURL).PendingPrivateKeyPEM
				down = test.probeFails
				return test.keyChange(req)
			})}
			err = newKeyMigrationManager(t, interrupted, cfg, io.Discard).EnsureCertificate(ctx)
			if (err == nil) != test.firstAccepted {
				t.Fatalf("interrupted issuance error = %v, want success %v", err, test.firstAccepted)
			}
			if len(pendingAtRequest) == 0 {
				t.Fatal("the new account key was not on disk when the CA was asked to switch")
			}
			stored := loadAccount(t, store, env.directoryURL)
			if keptOld := bytes.Equal(stored.PrivateKeyPEM, original.PrivateKeyPEM); keptOld != test.wantOldKey {
				t.Fatalf("old key still current on disk = %v, want %v", keptOld, test.wantOldKey)
			}
			if test.wantOldKey && !bytes.Equal(stored.PendingPrivateKeyPEM, pendingAtRequest) {
				t.Fatal("the pending account key was lost")
			}

			// A new process issues from what the interrupted one left behind.
			if err := os.Remove(store.CertificatePath(cfg.Domains)); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if err := newKeyMigrationManager(t, env, cfg, io.Discard).EnsureCertificate(ctx); err != nil {
				t.Fatalf("issuance after recovery: %v", err)
			}
			recovered := requireMigratedAccount(t, env, store, original.URL)
			if !bytes.Equal(recovered.PrivateKeyPEM, pendingAtRequest) {
				t.Fatal("recovery must finish with the key that was pending")
			}
		})
	}
}

// TestPebbleAccountKeyRolloverUnsupported covers a CA without a keyChange
// endpoint: issuance continues with the existing key.
func TestPebbleAccountKeyRolloverUnsupported(t *testing.T) {
	env := startPebble(t, t.TempDir())
	cfg := keyMigrationConfig(t, env, "")
	store, err := OpenStore(cfg.CacheDir)
	if err != nil {
		t.Fatal(err)
	}
	original := seedP256Account(t, env, store)
	limited := env
	limited.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		res, err := env.client.Transport.RoundTrip(req)
		if err != nil || req.URL.String() != env.directoryURL {
			return res, err
		}
		defer func() { _ = res.Body.Close() }()
		var directory map[string]any
		if err := json.NewDecoder(res.Body).Decode(&directory); err != nil {
			return nil, err
		}
		delete(directory, "keyChange")
		raw, err := json.Marshal(directory)
		res.Body = io.NopCloser(bytes.NewReader(raw))
		res.ContentLength = int64(len(raw))
		return res, err
	})}
	if err := newKeyMigrationManager(t, limited, cfg, io.Discard).EnsureCertificate(context.Background()); err != nil {
		t.Fatalf("issuance without key rollover support: %v", err)
	}
	stored := loadAccount(t, store, env.directoryURL)
	if !bytes.Equal(stored.PrivateKeyPEM, original.PrivateKeyPEM) || len(stored.PendingPrivateKeyPEM) != 0 {
		t.Fatal("the account must be unchanged when the CA cannot roll keys")
	}
}

// forwardAndDrop delivers req to the CA and discards a successful response.
func forwardAndDrop(transport http.RoundTripper, req *http.Request, lost error) error {
	res, err := transport.RoundTrip(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("CA answered the rollover with %s", res.Status)
	}
	return lost
}
