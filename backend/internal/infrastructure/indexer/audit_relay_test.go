// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package indexer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/linuxfoundation/lfx-v2-indexer-service/pkg/types"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
)

const auditTestProgram = "b2a9e7c4-0000-4000-8000-000000000001"

type auditOutboxStub struct {
	records      []domain.AuditOutboxRecord
	claimCalls   int
	backfillOnly bool
	sent         []string
	retried      []string
	released     []string
	retryReason  string
	deadLetter   bool
	prunedBefore time.Time
}

func (s *auditOutboxStub) Claim(_ context.Context, _ int, backfillOnly bool) ([]domain.AuditOutboxRecord, error) {
	s.claimCalls++
	s.backfillOnly = backfillOnly
	records := s.records
	s.records = nil
	return records, nil
}
func (s *auditOutboxStub) MarkSent(_ context.Context, record domain.AuditOutboxRecord) (bool, error) {
	s.sent = append(s.sent, record.EventID)
	return true, nil
}
func (s *auditOutboxStub) MarkRetry(_ context.Context, record domain.AuditOutboxRecord, reason string) (bool, bool, error) {
	s.retried = append(s.retried, record.EventID)
	s.retryReason = reason
	return true, s.deadLetter, nil
}
func (s *auditOutboxStub) Release(_ context.Context, record domain.AuditOutboxRecord) (bool, error) {
	s.released = append(s.released, record.EventID)
	return true, nil
}
func (s *auditOutboxStub) Requeue(context.Context, string) (bool, error) { return false, nil }
func (s *auditOutboxStub) RequeueProgramSince(context.Context, string, time.Time) (int64, error) {
	return 0, nil
}
func (s *auditOutboxStub) PruneSent(_ context.Context, olderThan time.Time, _ int) (int64, error) {
	s.prunedBefore = olderThan
	return 0, nil
}
func (s *auditOutboxStub) Stats(context.Context) ([]domain.AuditOutboxStats, error) { return nil, nil }

// reindexRecord builds a real frozen reindex message, which needs no snapshot schema.
func reindexRecord(t *testing.T, builder *audit.Builder, eventID string) domain.AuditOutboxRecord {
	t.Helper()
	scope := []string{"project:00000000-0000-0000-0000-000000000099"}
	message, err := builder.Build(audit.Event{
		ObjectType: domain.AuditObjectProgram, ObjectUID: auditTestProgram, Action: audit.ActionUpdated,
		Origin: domain.AuditOriginReindex, EventID: eventID, OccurredAt: time.Now(), Revision: 2,
		Actor: "service:lfx-mentorship", ScopeBefore: scope, ScopeAfter: scope,
		Data: map[string]any{"id": auditTestProgram},
		IndexingConfig: &types.IndexingConfig{
			ObjectID: auditTestProgram, AccessCheckObject: "mentorship_program:" + auditTestProgram, AccessCheckRelation: "viewer",
			HistoryCheckObject: "mentorship_program:" + auditTestProgram, HistoryCheckRelation: "auditor",
		},
	})
	if err != nil {
		t.Fatalf("build reindex message: %v", err)
	}
	return domain.AuditOutboxRecord{ID: 1, EventID: eventID, ObjectType: domain.AuditObjectProgram, Origin: domain.AuditOriginReindex, Message: message, Attempts: 1}
}

func newTestAuditRelay(outbox *auditOutboxStub, pub *publisherStub, token string, tokenErr error, settings audit.Settings) (*AuditRelay, *bytes.Buffer) {
	settings.TokenFile = "/var/run/audit/authorization"
	relay := NewAuditRelay(outbox, pub, audit.NewBuilder(), settings, 10)
	relay.readFile = func(string) ([]byte, error) { return []byte(token), tokenErr }
	var logs bytes.Buffer
	relay.SetLogger(slog.New(slog.NewTextHandler(&logs, nil)))
	return relay, &logs
}

func TestAuditRelayPublishesWithFreshAuthorization(t *testing.T) {
	outbox := &auditOutboxStub{}
	outbox.records = []domain.AuditOutboxRecord{reindexRecord(t, audit.NewBuilder(), "event-1")}
	pub := &publisherStub{}
	relay, _ := newTestAuditRelay(outbox, pub, "service-token\n", nil, audit.Settings{MutationDispatchEnabled: true})
	if err := relay.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if pub.subject != "lfx.index.mentorship_program" || len(outbox.sent) != 1 || outbox.backfillOnly {
		t.Fatalf("subject=%q sent=%v backfillOnly=%v", pub.subject, outbox.sent, outbox.backfillOnly)
	}
	var wire struct {
		Headers       map[string]string `json:"headers"`
		SchemaVersion int               `json:"schema_version"`
	}
	if err := json.Unmarshal(pub.data, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Headers["authorization"] != "Bearer service-token" || wire.SchemaVersion != 2 {
		t.Fatalf("wire = %+v", wire)
	}
}

func TestAuditRelayBackfillOnlyUntilMutationDispatch(t *testing.T) {
	outbox := &auditOutboxStub{}
	relay, _ := newTestAuditRelay(outbox, &publisherStub{}, "t", nil, audit.Settings{BackfillDispatchEnabled: true})
	if err := relay.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !outbox.backfillOnly {
		t.Fatal("backfill dispatch alone must claim backfill rows only")
	}
}

func TestAuditRelayPausesWithoutAToken(t *testing.T) {
	for name, tc := range map[string]struct {
		token string
		err   error
	}{
		"missing file": {"", fs.ErrNotExist},
		"empty file":   {"  \n", nil},
		"bearer only":  {"Bearer ", nil},
	} {
		t.Run(name, func(t *testing.T) {
			outbox := &auditOutboxStub{}
			pub := &publisherStub{}
			relay, logs := newTestAuditRelay(outbox, pub, tc.token, tc.err, audit.Settings{MutationDispatchEnabled: true})
			for i := 0; i < 3; i++ {
				if err := relay.RunOnce(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			if outbox.claimCalls != 0 || pub.subject != "" {
				t.Fatalf("claimed=%d published=%q; want nothing while the token is unavailable", outbox.claimCalls, pub.subject)
			}
			if n := strings.Count(logs.String(), "audit relay paused"); n != 1 {
				t.Fatalf("pause logged %d times; want once", n)
			}
		})
	}
}

func TestAuditRelayRetriesAndLogsFailures(t *testing.T) {
	outbox := &auditOutboxStub{deadLetter: true}
	outbox.records = []domain.AuditOutboxRecord{reindexRecord(t, audit.NewBuilder(), "event-2")}
	pub := &publisherStub{err: errors.New("nats: timeout")}
	relay, logs := newTestAuditRelay(outbox, pub, "t", nil, audit.Settings{MutationDispatchEnabled: true})
	if err := relay.RunOnce(context.Background()); err == nil {
		t.Fatal("RunOnce succeeded; want the delivery error")
	}
	if len(outbox.retried) != 1 || len(outbox.sent) != 0 || !strings.Contains(outbox.retryReason, "nats: timeout") {
		t.Fatalf("retried=%v sent=%v reason=%q", outbox.retried, outbox.sent, outbox.retryReason)
	}
	out := logs.String()
	if !strings.Contains(out, "audit event delivery failed") || !strings.Contains(out, "event_id=event-2") || !strings.Contains(out, "dead_lettered=true") {
		t.Fatalf("log = %s", out)
	}
	if strings.Contains(out, auditTestProgram) {
		t.Fatal("the failure log must not echo payload values")
	}
}

func TestAuditRelayCorruptMessageIsRetriedNotPublished(t *testing.T) {
	outbox := &auditOutboxStub{}
	outbox.records = []domain.AuditOutboxRecord{{ID: 9, EventID: "event-3", ObjectType: domain.AuditObjectProgram, Message: []byte(`{"action":"updated"}`)}}
	pub := &publisherStub{}
	relay, _ := newTestAuditRelay(outbox, pub, "t", nil, audit.Settings{MutationDispatchEnabled: true})
	if err := relay.RunOnce(context.Background()); err == nil {
		t.Fatal("RunOnce succeeded; want an error")
	}
	if pub.subject != "" || len(outbox.retried) != 1 {
		t.Fatalf("published=%q retried=%v", pub.subject, outbox.retried)
	}
}

func TestAuditRelayPrunesSentRowsPastRetention(t *testing.T) {
	outbox := &auditOutboxStub{}
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	relay, _ := newTestAuditRelay(outbox, &publisherStub{}, "t", nil, audit.Settings{MutationDispatchEnabled: true, OutboxRetention: 72 * time.Hour})
	relay.clock = func() time.Time { return now }
	if err := relay.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := now.Add(-72 * time.Hour); !outbox.prunedBefore.Equal(want) {
		t.Fatalf("pruned before %v; want %v", outbox.prunedBefore, want)
	}
}

func TestAuditRelayRereadsTheTokenBeforeEachDelivery(t *testing.T) {
	builder := audit.NewBuilder()
	outbox := &auditOutboxStub{}
	outbox.records = []domain.AuditOutboxRecord{
		reindexRecord(t, builder, "event-a"), reindexRecord(t, builder, "event-b"), reindexRecord(t, builder, "event-c"),
	}
	pub := &publisherStub{}
	relay, logs := newTestAuditRelay(outbox, pub, "", nil, audit.Settings{MutationDispatchEnabled: true})
	reads := 0
	relay.readFile = func(string) ([]byte, error) {
		reads++
		// The token is there for the pre-claim check and the first delivery, then removed.
		if reads <= 2 {
			return []byte("rotating-token"), nil
		}
		return nil, fs.ErrNotExist
	}
	if err := relay.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(outbox.sent) != 1 || outbox.sent[0] != "event-a" {
		t.Fatalf("sent = %v; want only event-a", outbox.sent)
	}
	if len(outbox.released) != 2 || outbox.released[0] != "event-b" || len(outbox.retried) != 0 {
		t.Fatalf("released = %v retried = %v; want b and c released without using a retry", outbox.released, outbox.retried)
	}
	if !strings.Contains(logs.String(), "audit relay paused") {
		t.Fatal("the pause was not logged")
	}
}

func TestAuditRelayCapsTheBatchToTheClaimLease(t *testing.T) {
	relay := NewAuditRelay(&auditOutboxStub{}, &publisherStub{}, audit.NewBuilder(), audit.Settings{}, 50)
	if relay.batch != auditMaxBatch {
		t.Fatalf("batch = %d; want the %d cap", relay.batch, auditMaxBatch)
	}
}
