// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

// The callback runs inside the request's transaction. Notify the test only
// once the request has reached the specific SQL operation, then await release.
type inputSubmitGate struct {
	reached chan struct{}
	release chan struct{}
}

func newInputSubmitGate() inputSubmitGate {
	return inputSubmitGate{make(chan struct{}), make(chan struct{})}
}

func (g inputSubmitGate) pause(tx *gorm.DB) {
	close(g.reached)
	select {
	case <-g.release:
	case <-time.After(20 * time.Second):
		tx.AddError(errors.New("submission callback timed out"))
	}
}

func (g inputSubmitGate) wait(t *testing.T) {
	t.Helper()
	select {
	case <-g.reached:
	case <-time.After(20 * time.Second):
		t.Fatal("submission did not reach SQL callback")
	}
}

func TestMountedAssistantInputSubmitRaces(t *testing.T) {
	for _, scenario := range []string{"two replicas", "expiry before transition", "expiry during approval insert"} {
		t.Run(scenario, func(t *testing.T) {
			first, cfg := newMountedConsoleFixture(t)
			second, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer second.Close()
			id := openMountedQuotaForm(t, first)
			body := `{"form_id":"` + id + `","values":{"quota.day.requests":31}}`
			var before int64
			if err := first.usage.db.Model(&consoleApproval{}).Count(&before).Error; err != nil {
				t.Fatal(err)
			}
			submit := func(host *Service, atInsert *inputSubmitGate) (inputSubmitGate, <-chan *httptest.ResponseRecorder) {
				t.Helper()
				gate := newInputSubmitGate()
				err := host.usage.db.Callback().Update().Before("gorm:update").Register("test:input_transition", func(tx *gorm.DB) {
					changes, ok := tx.Statement.Dest.(map[string]any)
					if ok && tx.Statement.Table == (assistantInputRecord{}).TableName() && changes["state"] == "submitted" {
						gate.pause(tx)
					}
				})
				if err != nil {
					t.Fatal(err)
				}
				if atInsert != nil {
					err = host.usage.db.Callback().Raw().After("gorm:raw").Register("test:approval_insert", func(tx *gorm.DB) {
						if tx.Error == nil && tx.RowsAffected == 1 && strings.HasPrefix(tx.Statement.SQL.String(), "INSERT INTO router_assistant_approvals") {
							atInsert.pause(tx)
						}
					})
					if err != nil {
						t.Fatal(err)
					}
				}
				result := make(chan *httptest.ResponseRecorder, 1)
				go func() { result <- mountedInputDevice(t, host, "admin", "POST", "forms/submit", body, true) }()
				return gate, result
			}
			var proposalID string
			switch scenario {
			case "two replicas":
				a, ra := submit(first, nil)
				b, rb := submit(second, nil)
				a.wait(t)
				b.wait(t)
				close(a.release)
				close(b.release)
				winner, loser := <-ra, <-rb
				if winner.Code == 409 {
					winner, loser = loser, winner
				}
				if winner.Code != 200 || loser.Code != 409 {
					t.Fatalf("HTTP statuses %d and %d", winner.Code, loser.Code)
				}
				var reply struct{ Proposal consoleWriteProposal }
				if err := json.Unmarshal(winner.Body.Bytes(), &reply); err != nil || reply.Proposal.ID == "" {
					t.Fatalf("missing winning proposal: %v", err)
				}
				proposalID = reply.Proposal.ID
			default:
				var insert *inputSubmitGate
				if scenario == "expiry during approval insert" {
					g := newInputSubmitGate()
					insert = &g
				}
				gate, result := submit(second, insert)
				gate.wait(t)
				// The first replica can shorten the persisted deadline while the
				// submitting replica is past validation and has yet to take a write lock.
				deadline := time.Now().Add(time.Second)
				if err := first.usage.db.Model(&assistantInputRecord{}).Where("id = ?", id).Update("expires", deadline.UnixMilli()).Error; err != nil {
					t.Fatal(err)
				}
				if insert != nil {
					close(gate.release)
					insert.wait(t)
				}
				time.Sleep(time.Until(deadline))
				if insert != nil {
					close(insert.release)
				} else {
					close(gate.release)
				}
				if w := <-result; w.Code != 409 {
					t.Fatalf("expired submission HTTP %d", w.Code)
				}
			}
			var form assistantInputRecord
			if err := first.usage.db.First(&form, "id = ?", id).Error; err != nil {
				t.Fatal(err)
			}
			var after int64
			if err := first.usage.db.Model(&consoleApproval{}).Count(&after).Error; err != nil {
				t.Fatal(err)
			}
			if proposalID == "" {
				if form.State != "pending" || form.ProposalID != "" || after != before {
					t.Fatalf("expired transaction persisted state %s, proposal %q, approvals delta %d", form.State, form.ProposalID, after-before)
				}
			} else {
				var approval consoleApproval
				if err := first.usage.db.First(&approval, "id = ?", proposalID).Error; err != nil {
					t.Fatal(err)
				}
				if form.State != "submitted" || form.ProposalID != proposalID || after != before+1 {
					t.Fatalf("winner mismatch: state %s, proposal %q, approvals delta %d", form.State, form.ProposalID, after-before)
				}
			}
		})
	}
}
