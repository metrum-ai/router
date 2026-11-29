// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http"
	"sync"
)

var sandboxRegistry = sync.OnceValues(func() (*AdminV1Registry, error) {
	ops := append(AdminV1Operations(), policyOperationSpecs()...)
	return NewAdminV1Registry(append(ops, adminKeyOperations()...))
})

// A registered operation also needs an explicit projection and dispatch binding.
func sandboxRegistryRead(name string) (Operation, bool) {
	reg, err := sandboxRegistry()
	if err != nil {
		return Operation{}, false
	}
	op, ok := reg.Lookup(name)
	return op, ok && assistantReviewedRead(op)
}

func assistantPolicyOperation(name string) bool { return name == "listPolicySets" }

func assistantPolicyDefinitions() []map[string]any {
	op, ok := sandboxRegistryRead("listPolicySets")
	if !ok {
		return nil
	}
	return []map[string]any{assistantReadProjections[op.ID].definition(op)}
}

func (s *Service) assistantPolicyRead(r *http.Request, sub adminAuthSubject, name string, args json.RawMessage) (any, error) {
	if !assistantPolicyOperation(name) {
		return nil, missingToolData
	}
	return s.assistantRegistryRead(r, sub, name, args)
}
