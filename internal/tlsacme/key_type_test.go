// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package tlsacme

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestKeyTypesValidateAndGenerate(t *testing.T) {
	for _, keyType := range []string{KeyTypeECDSAP384, KeyTypeRSA3072, KeyTypeECDSAP256, KeyTypeRSA2048} {
		cfg := validACMEConfig()
		cfg.KeyType = keyType
		if err := cfg.Normalize().Validate(); err != nil {
			t.Fatalf("%s: %v", keyType, err)
		}
		key, keyPEM, err := generateKey(keyType)
		if err != nil {
			t.Fatalf("%s: %v", keyType, err)
		}
		if got := publicKeyType(key.Public()); got != keyType {
			t.Fatalf("generated key type = %s, want %s", got, keyType)
		}
		if parsed, err := parsePrivateKey(keyPEM); err != nil || publicKeyType(parsed.Public()) != keyType {
			t.Fatalf("%s did not survive its PEM encoding: %v", keyType, err)
		}
	}
	if _, _, err := generateKey("ed25519"); err == nil {
		t.Fatal("an unknown key type must not fall back to a default")
	}
}

func saveTestRecord(t *testing.T, store *Store, domains []string, cert testCertificate, label string) {
	t.Helper()
	if err := store.SaveCertificate(CertificateRecord{
		Domains: domains, CertificatePEM: cert.CertificatePEM, PrivateKeyPEM: cert.PrivateKeyPEM,
		NotBefore: cert.NotBefore, NotAfter: cert.NotAfter, KeyType: label,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestManagerReissuesOnKeyTypeMismatch(t *testing.T) {
	now := time.Now()
	manager, certifier, store := newTestManager(t, &now, nil)
	domains := manager.cfg.Domains
	old := makeTestCertificateWithKey(t, KeyTypeECDSAP256, domains, now.Add(-time.Hour), now.Add(89*24*time.Hour))
	// The label is wrong on purpose: the certificate decides, not the record.
	saveTestRecord(t, store, domains, old, KeyTypeECDSAP384)

	if err := manager.EnsureCertificate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if certifier.calls != 0 || manager.servedKeyType() != KeyTypeECDSAP256 {
		t.Fatalf("startup must serve the cached certificate without waiting on the CA (calls %d, type %s)", certifier.calls, manager.servedKeyType())
	}

	certifier.err = errors.New("acme: unavailable")
	manager.tick(context.Background())
	manager.tick(context.Background())
	if certifier.calls != 1 {
		t.Fatalf("orders = %d, want 1: a failed replacement must back off", certifier.calls)
	}
	if manager.servedKeyType() != KeyTypeECDSAP256 {
		t.Fatal("a failed replacement must keep the old certificate served")
	}

	certifier.err = nil
	now = manager.nextAttempt
	manager.tick(context.Background())
	manager.tick(context.Background())
	if certifier.calls != 2 || manager.servedKeyType() != KeyTypeECDSAP384 {
		t.Fatalf("after recovery: orders = %d, served = %s; want one replacement of type %s", certifier.calls, manager.servedKeyType(), KeyTypeECDSAP384)
	}
}

func TestManagerPrefersConfiguredKeyTypeFromStore(t *testing.T) {
	now := time.Now()
	manager, certifier, store := newTestManager(t, &now, nil)
	domains := manager.cfg.Domains
	saveTestRecord(t, store, domains, makeTestCertificateWithKey(t, KeyTypeECDSAP256, domains, now.Add(-time.Hour), now.Add(80*24*time.Hour)), KeyTypeECDSAP256)
	if err := manager.EnsureCertificate(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Another replica already replaced it: adopt that instead of ordering again.
	saveTestRecord(t, store, domains, makeTestCertificate(t, domains, now.Add(-time.Hour), now.Add(40*24*time.Hour)), KeyTypeECDSAP384)
	if err := manager.issue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if certifier.calls != 0 || manager.servedKeyType() != KeyTypeECDSAP384 {
		t.Fatalf("orders = %d, served = %s; want the stored P-384 certificate", certifier.calls, manager.servedKeyType())
	}

	// A replica still on the old key_type must not pull this one back.
	saveTestRecord(t, store, domains, makeTestCertificateWithKey(t, KeyTypeECDSAP256, domains, now.Add(-time.Hour), now.Add(90*24*time.Hour)), KeyTypeECDSAP256)
	manager.maybeReload(true)
	if manager.servedKeyType() != KeyTypeECDSAP384 {
		t.Fatal("a stored certificate of another key type replaced a matching one")
	}
}
