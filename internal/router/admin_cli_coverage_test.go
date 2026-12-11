// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	"gorm.io/gorm"
)

func TestAdminCLICoverageTable(t *testing.T) {
	service := &Service{usage: &usageStore{db: &gorm.DB{}}, adminKeys: &adminKeyStore{}}
	registry, err := service.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	rows := []string{}
	for _, op := range registry.Operations() {
		rows = append(rows, fmt.Sprintf("| `%s` | `routerctl admin-resource %s --path %s` |", op.ID, op.Method, op.Path))
	}
	sort.Strings(rows)
	const file = "../../docs/ADMIN_API_V1.md"
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	prefix, section, ok := strings.Cut(string(data), "<!-- admin-coverage:start -->")
	if !ok {
		t.Fatal("missing coverage section")
	}
	_, suffix, ok := strings.Cut(section, "<!-- admin-coverage:end -->")
	if !ok {
		t.Fatal("missing coverage section end")
	}
	want := prefix + "<!-- admin-coverage:start -->\n| Operation | CLI invocation |\n| --- | --- |\n" + strings.Join(rows, "\n") + "\n<!-- admin-coverage:end -->" + suffix
	if os.Getenv("UPDATE_ADMIN_CLI_COVERAGE") == "1" {
		if err := os.WriteFile(file, []byte(want), 0644); err != nil {
			t.Fatal(err)
		}
	} else if string(data) != want {
		t.Fatal("regenerate with UPDATE_ADMIN_CLI_COVERAGE=1 go test ./internal/router -run '^TestAdminCLICoverageTable$' -count=1")
	}
}
