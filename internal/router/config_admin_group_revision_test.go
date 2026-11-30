// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func TestReviewedGroupRevisionGuards(t *testing.T) {
	db := configAdminTestDB(t)
	const scope, group, actor = "prod", "agent-default", "fixture"
	meta := AdminAuditMeta{Subject: actor}
	now := time.Now()
	rev := func() int64 {
		t.Helper()
		n, err := currentRevisionForScope(db, scope)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := rev()
	req := ShadowStartRequest{Provider: "beta", ModelRef: "b-one", SampleRate: 0.01, MaxRequests: 1}
	run, err := startGroupShadowAtRevision(db, scope, group, req, actor, GroupWritePolicy{}, meta, &before, now)
	if err != nil {
		t.Fatal(err)
	}
	after := rev()
	if after == before {
		t.Fatal("starting the shadow did not advance the revision")
	}
	stale := func(err error) {
		t.Helper()
		var conflict *ConfigAdminError
		if !errors.As(err, &conflict) || conflict.Status != 412 || conflict.Revision != after {
			t.Fatalf("expected current revision conflict, got %v", err)
		}
		if rev() != after {
			t.Fatal("stale operation advanced the revision")
		}
	}
	_, err = rollbackGroupAtRevision(db, scope, group, "", "fixture", actor, meta, &before, now)
	stale(err)
	_, err = startGroupShadowAtRevision(db, scope, group, req, actor, GroupWritePolicy{}, meta, &before, now)
	stale(err)
	_, err = stopGroupShadowAtRevision(db, scope, group, actor, "fixture", meta, &before, now)
	stale(err)
	_, _, err = promoteGroupShadowAtRevision(db, scope, group, actor, "fixture", false, GroupWritePolicy{}, meta, &before, now)
	stale(err)
	// Reject the final shadow status write to verify that the target activation
	// and associated audit write roll back together.
	var auditBefore, auditAfter int64
	if err := db.Table("router_config_change_events").Count(&auditBefore).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TRIGGER reject_fixture_promotion BEFORE UPDATE OF status ON router_config_shadow_runs WHEN NEW.status = 'promoted' BEGIN SELECT RAISE(ABORT, 'fixture promotion failure'); END").Error; err != nil {
		t.Fatal(err)
	}
	_, _, err = promoteGroupShadowAtRevision(db, scope, group, actor, "fixture", false, GroupWritePolicy{}, meta, &after, now)
	if err == nil || !strings.Contains(err.Error(), "fixture promotion failure") || rev() != after {
		t.Fatalf("expected injected promotion failure with the original revision, got %v", err)
	}
	if err := db.Table("router_config_change_events").Count(&auditAfter).Error; err != nil || auditBefore != auditAfter {
		t.Fatal("failed promotion changed audit count", err)
	}
	var stored shadowRunRow
	if err := db.Where("run_id = ?", run.RunID).First(&stored).Error; err != nil || stored.Status != shadowRunStatusActive {
		t.Fatal("failed promotion changed shadow status", err)
	}
	if err := db.Exec("DROP TRIGGER reject_fixture_promotion").Error; err != nil {
		t.Fatal(err)
	}
	if _, _, err := promoteGroupShadowAtRevision(db, scope, group, actor, "fixture", false, GroupWritePolicy{}, meta, &after, now); err != nil {
		t.Fatal(err)
	}
	before = after
	after = rev()
	_, _, err = promoteGroupShadowAtRevision(db, scope, group, actor, "fixture", false, GroupWritePolicy{}, meta, &before, now)
	stale(err)
	if _, _, err := PromoteGroupShadow(db, scope, group, actor, "fixture", false, GroupWritePolicy{}, meta, now); err != nil || rev() != after {
		t.Fatal("unconditional promotion replay", err)
	}

}

func TestConcurrentReviewedShadowRevisionPostgres(t *testing.T) {
	db, cleanup, _ := configAdminPostgresTestDB(t)
	defer cleanup()
	configControlPlaneSeedSet(t, db, "set-A", "staging", "alpha", "draft", "valid")
	if err := ActivateConfigSet(db, "staging", "set-A", "fixture"); err != nil {
		t.Fatal(err)
	}
	before, err := currentRevisionForScope(db, "staging")
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			results <- db.Transaction(func(tx *gorm.DB) error {
				_, err := bumpRevisionOnlyTx(tx, "staging", &before)
				return err
			})
		}()
	}
	close(start)
	var applied, stale int
	for range 2 {
		err := <-results
		var conflict *ConfigAdminError
		switch {
		case err == nil:
			applied++
		case errors.As(err, &conflict) && conflict.Status == 412 && conflict.Revision == before+1:
			stale++
		default:
			t.Errorf("unexpected revision update result: %v", err)
		}
	}
	after, err := currentRevisionForScope(db, "staging")
	if err != nil || after != before+1 || applied != 1 || stale != 1 {
		t.Fatalf("revision %d -> %d, applied %d, stale %d: %v", before, after, applied, stale, err)
	}
}
