// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package structuredfile

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
)

const MaxFileBytes = 1 << 20
const MaxRecords = 1000

var quotaColumns = []string{"id", "day_requests", "day_tokens", "month_requests", "month_tokens", "soft_pct"}

type QuotaRecord struct {
	ID                                                          string
	DayRequests, DayTokens, MonthRequests, MonthTokens, SoftPct int64
}

// ParseQuotaCSV validates the complete upload before returning any records.
// Errors use known column names and row numbers so file contents stay private.
func ParseQuotaCSV(input io.Reader) ([]QuotaRecord, error) {
	data, err := io.ReadAll(io.LimitReader(input, MaxFileBytes+1))
	if err != nil || len(data) > MaxFileBytes {
		return nil, errors.New("cannot read quota file within size limit")
	}
	reader := csv.NewReader(bytes.NewReader(data))
	header, err := reader.Read()
	if err != nil || !slices.Equal(header, quotaColumns) {
		return nil, errors.New("invalid CallerQuotas CSV header")
	}
	var records []QuotaRecord
	seen := make(map[string]bool)
	for {
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		number := len(records) + 1
		if err != nil || number > MaxRecords {
			return nil, fmt.Errorf("invalid quota record %d", number)
		}
		id := row[0]
		if !definitions["CallerQuotas"].Properties["records"].Items.OneOf[0].Properties["id"].re.MatchString(id) || seen[id] {
			return nil, fmt.Errorf("record %d: invalid or duplicate id", number)
		}
		seen[id] = true
		rec := QuotaRecord{ID: id}
		for i, dest := range []*int64{&rec.DayRequests, &rec.DayTokens, &rec.MonthRequests, &rec.MonthTokens, &rec.SoftPct} {
			value, err := strconv.ParseInt(row[i+1], 10, 64)
			if err != nil || value < 0 || (i == 4 && value > 100) {
				return nil, fmt.Errorf("record %d: invalid %s", number, quotaColumns[i+1])
			}
			*dest = value
		}
		records = append(records, rec)
	}
	if len(records) == 0 {
		return nil, errors.New("quota file requires records")
	}
	return records, nil
}
