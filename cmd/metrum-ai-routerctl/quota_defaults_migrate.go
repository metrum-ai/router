// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/metrum-ai/router/internal/router"
)

func migrateQuotaDefaults(args []string) error {
	fs := flag.NewFlagSet("config migrate", flag.ContinueOnError)
	path := fs.String("config", "", "explicit path to an offline copy of the router configuration")
	migrate := fs.Bool("quota-defaults", false, "migrate global quota defaults")
	canonical := fs.Bool("canonical-export", false, "migrate an offline exported canonical document for re-import")
	dry := fs.Bool("dry-run", false, "validate and print the proposal")
	write := fs.Bool("write", false, "apply the validated proposal")
	var q router.QuotaConfig
	fs.Int64Var(&q.Day.Requests, "day-requests", 0, "daily requests")
	fs.Int64Var(&q.Day.Tokens, "day-tokens", 0, "daily tokens")
	fs.Int64Var(&q.Month.Requests, "month-requests", 0, "monthly requests")
	fs.Int64Var(&q.Month.Tokens, "month-tokens", 0, "monthly tokens")
	fs.Int64Var(&q.LifetimeTokens, "lifetime-tokens", 0, "lifetime token budget")
	fs.IntVar(&q.SoftPct, "soft-pct", 0, "daily and monthly soft threshold percent")
	fs.IntVar(&q.KeySoftPct, "key-soft-pct", 0, "lifetime soft threshold percent")
	fs.BoolVar(&q.Unlimited, "unlimited", false, "declare a whole-policy explicit unlimited quota")
	report := fs.String("usage-report", "", "JSON array of per-day maximum caller totals")
	headroom := fs.Int64("headroom-percent", 0, "percent of observed p99, default 125")
	online, api := addAPIFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !*migrate || fs.NArg() != 0 || *dry == *write {
		return errors.New("select --quota-defaults and exactly one of --dry-run or --write")
	}
	if !*online && *path == "" {
		return errors.New("offline migration requires explicit --config FILE")
	}
	req := router.QuotaMigrationRequest{HeadroomPercent: *headroom}
	if *report != "" {
		if q != (router.QuotaConfig{}) {
			return errors.New("choose either explicit policy or usage report")
		}
		file, err := os.Open(*report)
		if err != nil {
			return err
		}
		defer file.Close()
		raw, err := io.ReadAll(io.LimitReader(file, 65537))
		if err != nil || len(raw) > 65536 {
			return errors.New("usage report must fit in 64 KiB")
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&req.Usage) != nil || decoder.Decode(new(any)) != io.EOF {
			return errors.New("invalid usage report; expected a JSON array of day, requests and tokens")
		}
	} else {
		req.Defaults = &q
	}
	if *online {
		if *path != "" || *canonical {
			return errors.New("choose --api or --config")
		}
		method, url := "POST", "/admin/v1/config/quota-defaults/plan"
		var headers map[string]string
		if *write {
			if *api.ifMatch == "" {
				return errors.New("online --write requires --if-match from the reviewed plan")
			}
			method, url = "PUT", "/admin/v1/config/quota-defaults"
			headers = api.mutationHeaders()
		}
		body, _, err := mustAdminAPIClient(api).Do(method, url, req, headers)
		if err != nil {
			return err
		}
		writeRawJSON(body)
		return nil
	}
	plan, err := migrateQuotaFile(*path, req, *write, *canonical)
	if err != nil {
		return err
	}
	writeJSON(plan)
	return nil
}

func migrateQuotaFile(path string, req router.QuotaMigrationRequest, write, canonical bool) (router.QuotaMigrationPlan, error) {
	var empty router.QuotaMigrationPlan
	info, err := os.Lstat(path)
	if err != nil {
		return empty, err
	}
	if !info.Mode().IsRegular() {
		return empty, errors.New("migration requires a regular configuration file")
	}
	if write {
		lock, err := os.OpenFile(path+".quota-defaults.lock", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600) // #nosec G304 -- The migration command reads the operator-selected configuration and locks its sibling path.
		if err != nil {
			return empty, fmt.Errorf("acquire offline migration lock: %w", err)
		}
		defer os.Remove(lock.Name())
		defer lock.Close()
	}
	original, err := os.ReadFile(path) // #nosec G304 -- The migration command reads the operator-selected configuration and locks its sibling path.
	if err != nil {
		return empty, err
	}
	if !canonical {
		if err := router.RequireFileQuotaMigration(original); err != nil {
			return empty, err
		}
	}
	plan, patched, err := router.PlanQuotaDefaultsMigration(original, req, time.Now())
	if err != nil || !write || !plan.Changed {
		return plan, err
	}
	stage, err := os.CreateTemp(filepath.Dir(path), ".quota-defaults-*")
	if err != nil {
		return empty, err
	}
	defer os.Remove(stage.Name())
	if _, err = stage.Write(patched); err == nil {
		err = stage.Sync()
	}
	closeErr := stage.Close()
	if err != nil {
		return empty, err
	}
	if closeErr != nil {
		return empty, closeErr
	}
	if !canonical {
		if _, err := router.LoadConfig(stage.Name()); err != nil {
			return empty, errors.New("staged configuration failed runtime validation; original preserved")
		}
	}
	current, err := os.ReadFile(path) // #nosec G304 -- The migration command reads the operator-selected configuration and locks its sibling path.
	if err != nil {
		return empty, err
	}
	if !bytes.Equal(original, current) {
		return empty, errors.New("configuration changed during migration")
	}
	if err = os.Rename(stage.Name(), path); err != nil {
		return empty, err
	}
	return plan, nil
}
