// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

//go:build integration

package db

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/linuxfoundation/lfx-v2-indexer-service/pkg/types"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
)

// captureTestSchema stands in for the real program schema, which the user stories register.
var captureTestSchema = audit.Schema{
	ObjectType: domain.AuditObjectProgram,
	Fields:     map[string]audit.Field{"name": {Kind: audit.KindString}},
}

func captureForTest(settings audit.Settings) *AuditCapture {
	return NewAuditCapture(settings, audit.NewBuilder(captureTestSchema))
}

func captureCtx() context.Context {
	return domain.ContextWithAuditActor(context.Background(), "user:fixture-user")
}

func programChange(programID string, action audit.Action, before, after any) auditChange {
	scope := []string{"project:00000000-0000-0000-0000-000000000099"}
	change := auditChange{
		ObjectType: domain.AuditObjectProgram, ObjectUID: programID, ProgramUID: programID,
		Origin: domain.AuditOriginMutation, Action: action, Before: before, After: after,
		Data: map[string]any{"id": programID, "name": "Fixture Program"},
		IndexingConfig: &types.IndexingConfig{
			ObjectID: programID, AccessCheckObject: "mentorship_program:" + programID, AccessCheckRelation: "viewer",
			HistoryCheckObject: "mentorship_program:" + programID, HistoryCheckRelation: "auditor",
		},
	}
	switch action {
	case audit.ActionCreated:
		change.ScopeAfter = scope
	case audit.ActionUpdated:
		change.ScopeBefore, change.ScopeAfter = scope, scope
	case audit.ActionDeleted:
		change.ScopeBefore = scope
	}
	return change
}

func recordInTx(t *testing.T, pool *pgxpool.Pool, ctx context.Context, capture *AuditCapture, change auditChange) error {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := capture.Record(ctx, tx, change); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type outboxRow struct {
	Origin   string
	Revision int64
}

func outboxRows(t *testing.T, pool *pgxpool.Pool) []outboxRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT origin, resource_revision FROM audit_outbox ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []outboxRow
	for rows.Next() {
		var r outboxRow
		if err := rows.Scan(&r.Origin, &r.Revision); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func TestAuditCaptureIntegration_RevisionsSurviveDeletion(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	capture := captureForTest(audit.Settings{CaptureEnabled: true})
	ctx := captureCtx()
	steps := []auditChange{
		programChange(fixture.ProgramID, audit.ActionCreated, nil, map[string]any{"name": "a"}),
		programChange(fixture.ProgramID, audit.ActionUpdated, map[string]any{"name": "a"}, map[string]any{"name": "b"}),
	}
	for _, step := range steps {
		if err := recordInTx(t, pool, ctx, capture, step); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}
	if _, err := pool.Exec(context.Background(), `DELETE FROM programs WHERE id = $1`, fixture.ProgramID); err != nil {
		t.Fatal(err)
	}
	if err := recordInTx(t, pool, ctx, capture, programChange(fixture.ProgramID, audit.ActionDeleted, map[string]any{"name": "b"}, nil)); err != nil {
		t.Fatalf("Record delete: %v", err)
	}
	got := outboxRows(t, pool)
	if len(got) != 3 || got[0].Revision != 1 || got[1].Revision != 2 || got[2].Revision != 3 {
		t.Fatalf("outbox = %+v; want revisions 1, 2, 3", got)
	}
}

func TestAuditCaptureIntegration_NoOpSaves(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	capture := captureForTest(audit.Settings{CaptureEnabled: true})
	ctx := captureCtx()
	if err := recordInTx(t, pool, ctx, capture, programChange(fixture.ProgramID, audit.ActionCreated, nil, map[string]any{"name": "a"})); err != nil {
		t.Fatal(err)
	}
	same := programChange(fixture.ProgramID, audit.ActionUpdated, map[string]any{"name": "a"}, map[string]any{"name": "a"})
	same.DataBefore = same.Data
	if err := recordInTx(t, pool, ctx, capture, same); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); len(got) != 1 {
		t.Fatalf("a save that changed nothing wrote %d extra rows", len(got)-1)
	}
	projectionOnly := programChange(fixture.ProgramID, audit.ActionUpdated, map[string]any{"name": "a"}, map[string]any{"name": "a"})
	projectionOnly.DataBefore = map[string]any{"id": fixture.ProgramID, "name": "Older name"}
	if err := recordInTx(t, pool, ctx, capture, projectionOnly); err != nil {
		t.Fatal(err)
	}
	got := outboxRows(t, pool)
	if len(got) != 2 || got[1].Origin != "reindex" || got[1].Revision != 1 {
		t.Fatalf("outbox = %+v; want a reindex at the unchanged revision 1", got)
	}
}

func TestAuditCaptureIntegration_ReindexWithoutRevisionRecordsNothing(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	capture := captureForTest(audit.Settings{CaptureEnabled: true})
	change := programChange(fixture.ProgramID, audit.ActionUpdated, nil, nil)
	change.Origin = domain.AuditOriginReindex
	if err := recordInTx(t, pool, captureCtx(), capture, change); err != nil {
		t.Fatalf("Record reindex before the bootstrap: %v", err)
	}
	var revisions int
	if err := pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM audit_resource_revisions`).Scan(&revisions); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); len(got) != 0 || revisions != 0 {
		t.Fatalf("outbox = %+v, revisions = %d; want nothing", got, revisions)
	}
	// An application decision that refreshes such a program's counters still commits.
	tx, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := enqueueProgramIndexByID(captureCtx(), tx, capture, fixture.ProgramID); err != nil {
		t.Fatalf("counter refresh: %v", err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAuditCaptureIntegration_MissingActorFails(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	capture := captureForTest(audit.Settings{CaptureEnabled: true})
	err := recordInTx(t, pool, context.Background(), capture, programChange(fixture.ProgramID, audit.ActionCreated, nil, map[string]any{"name": "a"}))
	if !errors.Is(err, errNoAuditActor) {
		t.Fatalf("Record without an actor = %v; want errNoAuditActor", err)
	}
	if got := outboxRows(t, pool); len(got) != 0 {
		t.Fatalf("outbox = %+v; want nothing", got)
	}
}

func TestAuditCaptureIntegration_RollbackLeavesNothing(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	capture := captureForTest(audit.Settings{CaptureEnabled: true})
	ctx := captureCtx()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := capture.Record(ctx, tx, programChange(fixture.ProgramID, audit.ActionCreated, nil, map[string]any{"name": "a"})); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var revisions int
	if err := pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM audit_resource_revisions`).Scan(&revisions); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); len(got) != 0 || revisions != 0 {
		t.Fatalf("outbox = %+v, revisions = %d after rollback; want nothing", got, revisions)
	}
}

func TestAuditCaptureIntegration_CaptureOffAndLegacyFence(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	ctx := captureCtx()
	for _, tc := range []struct {
		name        string
		capture     *AuditCapture
		wantOutbox  int
		wantIndexed int
	}{
		{"no capture configured", nil, 0, 1},
		{"capture off", captureForTest(audit.Settings{}), 0, 1},
		{"capture on fences index_outbox", captureForTest(audit.Settings{CaptureEnabled: true}), 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pool.Exec(context.Background(), `TRUNCATE index_outbox, audit_outbox`); err != nil {
				t.Fatal(err)
			}
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := enqueueProgramIndexByID(ctx, tx, tc.capture, fixture.ProgramID); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var indexed int
			if err := pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM index_outbox WHERE object_type = 'mentorship_program'`).Scan(&indexed); err != nil {
				t.Fatal(err)
			}
			if got := outboxRows(t, pool); len(got) != tc.wantOutbox || indexed != tc.wantIndexed {
				t.Fatalf("audit rows = %d, index rows = %d; want %d and %d", len(got), indexed, tc.wantOutbox, tc.wantIndexed)
			}
		})
	}
}

func TestAuditCaptureIntegration_PausedWritesAreRefused(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	paused := captureForTest(audit.Settings{WritesPaused: true})
	ctx := captureCtx()

	programs := NewProgramRepository(pool)
	programs.SetAuditCapture(paused)
	name := "Renamed while paused"
	if _, _, err := programs.Update(ctx, fixture.ProgramID, models.ProgramUpdateInput{Name: &name}, models.PrerequisiteChanges{}); !errors.Is(err, domain.ErrWritesPaused) {
		t.Fatalf("program Update = %v; want ErrWritesPaused", err)
	}
	if err := programs.Delete(ctx, fixture.ProgramID); !errors.Is(err, domain.ErrWritesPaused) {
		t.Fatalf("program Delete = %v; want ErrWritesPaused", err)
	}
	terms := NewProgramTermRepository(pool)
	terms.SetAuditCapture(paused)
	if err := terms.Delete(ctx, fixture.ClosedTerm); !errors.Is(err, domain.ErrWritesPaused) {
		t.Fatalf("term Delete = %v; want ErrWritesPaused", err)
	}
	members := NewProgramMemberRepository(pool)
	members.SetAuditCapture(paused)
	if err := members.Delete(ctx, "00000000-0000-0000-0000-000000000020"); !errors.Is(err, domain.ErrWritesPaused) {
		t.Fatalf("member Delete = %v; want ErrWritesPaused", err)
	}
	var programName string
	var termStatus string
	var memberCount int
	if err := pool.QueryRow(context.Background(), `SELECT name FROM programs WHERE id = $1`, fixture.ProgramID).Scan(&programName); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(context.Background(), `SELECT status FROM program_terms WHERE id = $1`, fixture.ClosedTerm).Scan(&termStatus); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM program_members WHERE program_id = $1`, fixture.ProgramID).Scan(&memberCount); err != nil {
		t.Fatal(err)
	}
	if programName != "Fixture Program" || termStatus != "closed" || memberCount != 1 {
		t.Fatalf("a paused write changed data: name=%q term=%q members=%d", programName, termStatus, memberCount)
	}
}

func TestAuditCaptureIntegration_ReindexUsesThePinnedRevision(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	// A mutation moved the table to revision 5 after the refresh read revision 3 and its document.
	if _, err := pool.Exec(context.Background(), `INSERT INTO audit_resource_revisions (resource_type, resource_uid, revision) VALUES ('mentorship_program', $1, 5)`, fixture.ProgramID); err != nil {
		t.Fatal(err)
	}
	change := programChange(fixture.ProgramID, audit.ActionUpdated, nil, nil)
	change.Origin = domain.AuditOriginReindex
	change.PinnedRevision = 3
	if err := recordInTx(t, pool, captureCtx(), captureForTest(audit.Settings{CaptureEnabled: true}), change); err != nil {
		t.Fatal(err)
	}
	got := outboxRows(t, pool)
	if len(got) != 1 || got[0].Origin != "reindex" || got[0].Revision != 3 {
		t.Fatalf("outbox = %+v; want a reindex at the pinned revision 3", got)
	}
}
