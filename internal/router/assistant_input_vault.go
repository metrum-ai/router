// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"time"
)

// The key is provisioned outside the usage database and shared only by
// replicas in the same trust boundary. Missing or malformed keys fail closed.
func inputVaultCipher() (cipher.AEAD, error) {
	key, err := base64.StdEncoding.Strict().DecodeString(os.Getenv("ROUTER_ASSISTANT_INPUT_VAULT_KEY"))
	defer clear(key)
	if err != nil || len(key) != 32 {
		return nil, unavailableTool
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, unavailableTool
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func inputVaultBinding(row assistantInputRecord) []byte {
	binding, _ := json.Marshal([]string{row.Scope, row.ID, row.Subject, row.Source, row.Issuer, row.Domain, row.TargetDomain, row.Revision, row.ProposalID, row.Request})
	return binding
}

// Only explicitly registered admin handlers may receive an opaque reference.
// Registration requires a handler that redeems it privately during confirmed
// dispatch. The existing caller and quota handlers need no credential fields.
func (s *Service) inputVaultAllowed(op string, schema assistantFormSchema) bool {
	for _, f := range schema.Fields {
		if f.Type == "secret" {
			if !s.consoleWrites.secretFields[op][f.Name] {
				return false
			}
			if _, err := inputVaultCipher(); err != nil {
				return false
			}
		}
	}
	return true
}

// Separate browser-only values before constructing a proposal. The approved
// handler receives an opaque reference in its normal typed request.
func isolateInputSecrets(schema assistantFormSchema, values map[string]json.RawMessage) (map[string]json.RawMessage, map[string]string) {
	secrets := map[string]json.RawMessage{}
	for _, field := range schema.Fields {
		if field.Type != "secret" {
			continue
		}
		raw, ok := values[field.Name]
		if !ok {
			continue
		}
		var value string
		if json.Unmarshal(raw, &value) != nil || value == "" || len(value) > 8192 {
			return nil, map[string]string{field.Name: "invalid"}
		}
		secrets[field.Name] = raw
		values[field.Name], _ = json.Marshal("assistant-vault:" + field.Name)
	}
	return secrets, nil
}

// A credential typed again in a label or map key must not reach the durable proposal.
func bodyContainsInputSecret(body json.RawMessage, secrets map[string]json.RawMessage) bool {
	var obj any
	if json.Unmarshal(body, &obj) != nil {
		return true
	}
	var contains func(any, string) bool
	contains = func(v any, raw string) bool {
		switch t := v.(type) {
		case string:
			return strings.Contains(t, raw)
		case []any:
			for _, value := range t {
				if contains(value, raw) {
					return true
				}
			}
		case map[string]any:
			for k, value := range t {
				if strings.Contains(k, raw) || contains(value, raw) {
					return true
				}
			}
		}
		return false
	}
	for _, value := range secrets {
		var decoded string
		if json.Unmarshal(value, &decoded) != nil || contains(obj, decoded) {
			return true
		}
	}
	return false
}

func sealInputSecrets(row assistantInputRecord, secrets map[string]json.RawMessage) ([]byte, error) {
	if len(secrets) == 0 {
		return nil, nil
	}
	c, err := inputVaultCipher()
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(secrets)
	if err != nil {
		return nil, invalidToolArgs
	}
	defer clear(raw)
	return c.Seal(nil, nil, raw, inputVaultBinding(row)), nil
}

// No browser or tool route redeems a reference. The private dispatch capability
// is created only after the mounted confirmation path has claimed the proposal.
func (s *Service) confirmedInputSecret(ctx context.Context, operation, field string) ([]byte, error) {
	d, ok := ctx.Value(consoleDispatchKey{}).(consoleDispatch)
	if !ok || d.svc != s || d.actor.Kind != "console" || d.proposalID == "" || !s.consoleWrites.secretFields[operation][field] || !s.consoleWriteEnabled() {
		return nil, forbiddenTool
	}
	var row assistantInputRecord
	db := s.usage.db.WithContext(ctx)
	if err := db.Where("scope = ? AND proposal_id = ? AND subject = ? AND domain = ? AND target_domain = ? AND state = ?", s.cfg.Server.ConfigSource.RuntimeScope, d.proposalID, d.actor.Subject, d.actor.consoleDomain, d.targetDomain, "submitted").Where("source = ?", d.actor.Issuer).Take(&row).Error; err != nil {
		return nil, forbiddenTool
	}
	var approval consoleApproval
	if err := db.Where("id = ? AND state = ? AND expires > ? AND scope = ? AND subject = ? AND source = ? AND issuer = ? AND domain = ? AND target_domain = ?", row.ProposalID, "applying", time.Now().UnixMilli(), row.Scope, row.Subject, row.Source, row.Issuer, row.Domain, row.TargetDomain).Take(&approval).Error; err != nil {
		return nil, forbiddenTool
	}
	var p consoleWriteProposal
	if json.Unmarshal([]byte(approval.Proposal), &p) != nil || p.ID != d.proposalID || p.Operation != operation || p.Method != d.method || p.Path != d.path || p.ETag != row.Revision {
		return nil, forbiddenTool
	}
	c, err := inputVaultCipher()
	if err != nil {
		return nil, err
	}
	plain, err := c.Open(nil, nil, row.Vault, inputVaultBinding(row))
	if err != nil {
		return nil, forbiddenTool
	}
	defer clear(plain)
	var secrets map[string]string
	if json.Unmarshal(plain, &secrets) != nil || secrets[field] == "" {
		return nil, forbiddenTool
	}
	return []byte(secrets[field]), nil
}
