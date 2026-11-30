// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package structuredfile

import (
	"strings"
	"testing"
)

func TestQuotaCSV(t *testing.T) {
	header := "id,day_requests,day_tokens,month_requests,month_tokens,soft_pct\n"
	row := "example,1,2,3,4,80\n"
	got, err := ParseQuotaCSV(strings.NewReader(header + row))
	if err != nil || len(got) != 1 || got[0] != (QuotaRecord{"example", 1, 2, 3, 4, 80}) {
		t.Fatalf("unexpected parse result: %v %v", got, err)
	}
	for _, input := range []string{header, header + row + row, header + row + "second,1,2,3,4,private-value\n", header + row + "short,row\n", strings.Repeat("x", MaxFileBytes+1)} {
		rows, err := ParseQuotaCSV(strings.NewReader(input))
		if rows != nil || err == nil || strings.Contains(err.Error(), "private-value") {
			t.Fatal("invalid file must fail without returning records or echoing input")
		}
	}
}
