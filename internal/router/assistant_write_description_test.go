// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAssistantWriteDefinitionBytes(t *testing.T) {
	reg, err := AdminV1DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{"activateConfigSet", "containCaller", "deletePolicySet", "deleteProject", "deleteProjectEnvironmentMembership", "disableAdminClient", "removeConfigGroupTarget", "revokeCaller", "rotateCaller"}
	for _, tc := range []struct {
		name       string
		definition map[string]any
		maxJSON    int
	}{
		{"all forms", assistantInputDefinition(assistantInputFormOperations), 4400},
		{"quota form", assistantInputDefinition([]string{"updateCallerQuota"}), 1450},
		{"mixed proposals", assistantRegistryProposalDefinition(ids, reg), 920},
		{"single proposal", assistantRegistryProposalDefinition([]string{"revokeCaller"}, reg), 460},
	} {
		b, err := json.Marshal(tc.definition)
		if err != nil {
			t.Fatal(err)
		}
		if len(b) > tc.maxJSON {
			t.Errorf("%s: %d JSON bytes, budget %d", tc.name, len(b), tc.maxJSON)
		}
		t.Logf("%s: %d description bytes, %d JSON bytes", tc.name, len(tc.definition["function"].(map[string]any)["description"].(string)), len(b))
	}
}

func TestAssistantWriteDescriptionScope(t *testing.T) {
	reg, err := AdminV1DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	description := func(def map[string]any) string { return def["function"].(map[string]any)["description"].(string) }
	for _, op := range assistantInputFormOperations {
		d := description(assistantInputDefinition([]string{op}))
		if !strings.Contains(d, "\n"+op+"(") {
			t.Errorf("missing %s form signature", op)
		}
		for _, other := range assistantInputFormOperations {
			if other != op && strings.Contains(d, "\n"+other+"(") {
				t.Errorf("%s mentions ungranted %s", op, other)
			}
		}
	}
	d := description(assistantRegistryProposalDefinition([]string{"removeConfigGroupTarget", "containCaller", "revokeCaller"}, reg))
	for _, sig := range []string{"(group,target_id=provider/model) removeConfigGroupTarget", "(id,action=suspend|resume) containCaller", "(id) revokeCaller"} {
		if !strings.Contains(d, sig) {
			t.Errorf("missing parameter mapping %s", sig)
		}
	}
	d = description(assistantRegistryProposalDefinition([]string{"revokeCaller"}, reg))
	if strings.Contains(d, "containCaller") || strings.Contains(d, "target_id") {
		t.Error("proposal description includes ungranted hints")
	}
}
