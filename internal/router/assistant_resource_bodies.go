// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"io"
)

// These handlers take their resource from the registry path. All optional
// body fields stay at their default, including force on shadow promotion.
func fixedConsoleBody(op Operation) bool {
	switch op.ID {
	case "activatePolicySet", "rollbackPolicySet":
		_, ok := op.Request.(struct{})
		return ok
	case "activateConfigSet", "stopConfigGroupShadow":
		_, ok := op.Request.(configAdminRollbackRequest)
		return ok
	case "promoteConfigGroupShadow":
		_, ok := op.Request.(configAdminReasonForceRequest)
		return ok
	}
	return false
}

func targetFormOperation(id string) bool {
	return id == "validateConfigGroupTargets" || id == "bulkConfigGroupTargets" || id == "addConfigGroupTarget" || id == "replaceConfigGroupTargets"
}
func rollbackFormOperation(id string) bool {
	return id == "rollbackConfigSet" || id == "rollbackConfigGroup"
}

// Only the reviewed fields cross from the form into the canonical handler.
// In particular the target controls cannot supply validation evidence or force.
func canonicalResourceBody(op Operation, raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) > 16384 {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	type catalogTarget struct {
		Provider string `json:"provider"`
		ModelRef string `json:"model_ref"`
	}
	var body any
	var targets []catalogTarget
	switch op.ID {
	case "bulkConfigGroupTargets":
		var in struct {
			Changes []struct {
				Action string        `json:"action"`
				Target catalogTarget `json:"target"`
			} `json:"changes"`
		}
		if d.Decode(&in) != nil || len(in.Changes) == 0 || len(in.Changes) > maxAdminGroupTargets {
			return nil, false
		}
		for _, change := range in.Changes {
			if change.Action != "add" && change.Action != "remove" {
				return nil, false
			}
			targets = append(targets, change.Target)
		}
		body = in
	case "startConfigGroupShadow":
		var in struct {
			Provider    string  `json:"provider"`
			ModelRef    string  `json:"model_ref"`
			SampleRate  float64 `json:"sample_rate"`
			MaxRequests int64   `json:"max_requests"`
		}
		if d.Decode(&in) != nil || in.MaxRequests < 1 || in.MaxRequests > 100000 || validateShadowStartRequest(ShadowStartRequest{Provider: in.Provider, ModelRef: in.ModelRef, SampleRate: in.SampleRate, MaxRequests: in.MaxRequests}) != nil {
			return nil, false
		}
		targets = []catalogTarget{{in.Provider, in.ModelRef}}
		body = in
	case "addConfigGroupTarget":
		var in struct {
			Target catalogTarget `json:"target"`
		}
		if d.Decode(&in) != nil {
			return nil, false
		}
		targets = []catalogTarget{in.Target}
		body = in
	case "replaceConfigGroupTargets", "validateConfigGroupTargets":
		var in struct {
			Targets []catalogTarget `json:"targets"`
		}
		if d.Decode(&in) != nil || len(in.Targets) == 0 || len(in.Targets) > maxAdminGroupTargets {
			return nil, false
		}
		targets = in.Targets
		body = in
	case "rollbackConfigSet", "rollbackConfigGroup":
		var in struct {
			SetID string `json:"set_id"`
		}
		if d.Decode(&in) != nil || !consoleResourceID.MatchString(in.SetID) {
			return nil, false
		}
		body = in
	default:
		return nil, false
	}
	for _, t := range targets {
		if !consoleResourceID.MatchString(t.Provider) || !consoleResourceID.MatchString(t.ModelRef) {
			return nil, false
		}
	}
	if d.Decode(&struct{}{}) != io.EOF {
		return nil, false
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, false
	}
	safe, err := assistantFilterText(string(data))
	return data, err == nil && safe == string(data)
}
