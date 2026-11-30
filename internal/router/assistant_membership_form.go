// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
)

var membershipFormStatuses = []string{accountStatusActive, accountStatusDisabled, accountStatusSuspended, accountStatusRemoved, accountStatusArchived}

func membershipFormBody(raw json.RawMessage) (json.RawMessage, bool) {
	var member adminMembershipWriteRequest
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if len(raw) > 4096 || d.Decode(&member) != nil || d.Decode(&struct{}{}) != io.EOF ||
		!validIssueSlug(member.UserID) || !knownProjectMembershipRole(member.Role) ||
		(member.Status != "" && !slices.Contains(membershipFormStatuses, member.Status)) {
		return nil, false
	}
	body, err := json.Marshal(member)
	return body, err == nil && !jsonContainsSecretShape(string(body))
}

func membershipInputSchema(op Operation, fields []string, suggestions map[string]json.RawMessage) (assistantFormSchema, error) {
	schema := assistantFormSchema{operation: op}
	if len(fields) > 3 || !slices.Contains(fields, "user_id") || !slices.Contains(fields, "role") {
		return schema, invalidToolArgs
	}
	for name := range suggestions {
		if !slices.Contains(fields, name) {
			return schema, invalidToolArgs
		}
	}
	for i, name := range fields {
		if slices.Contains(fields[:i], name) {
			return schema, invalidToolArgs
		}
		f := assistantFormField{Name: name, Required: true, Type: "single-choice"}
		switch name {
		case "user_id":
			f.Label, f.Type = "User ID", "text"
		case "role":
			f.Label, f.Choices = "Membership role", slices.Clone(projectMembershipRoles)
		case "status":
			f.Label, f.Choices = "Membership status", slices.Clone(membershipFormStatuses)
		default:
			return schema, invalidToolArgs
		}
		if raw, ok := suggestions[name]; ok {
			if _, code := f.value(raw); code != "" {
				return schema, invalidToolArgs
			}
			f.Suggestion = slices.Clone(raw)
		}
		schema.Fields = append(schema.Fields, f)
	}
	return schema, nil
}
