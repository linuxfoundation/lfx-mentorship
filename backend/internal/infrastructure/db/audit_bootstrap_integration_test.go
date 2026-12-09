// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

//go:build integration

package db

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
)

const bootstrapActor domain.AuditActor = "service:mentorship-test"

const (
	bootstrapMemberID  = "00000000-0000-0000-0000-000000000020" // the fixture's program admin
	oversizedProgramID = "00000000-0000-0000-0000-0000000000e1"
	unscopedProgramID  = "00000000-0000-0000-0000-0000000000e2"
)

func newTestBootstrapper(pool *pgxpool.Pool) *AuditBootstrapper {
	return NewAuditBootstrapper(pool, audit.NewBuilder(audit.DefaultSchemas()...), bootstrapActor)
}

func runBootstrap(t *testing.T, b *AuditBootstrapper, opts BootstrapOptions) BootstrapReport {
	t.Helper()
	report, err := b.Run(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func verifyBootstrap(t *testing.T, b *AuditBootstrapper) VerifyReport {
	t.Helper()
	report, err := b.Verify(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func markAllSent(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `UPDATE audit_outbox SET state = 'sent', sent_on = NOW()`); err != nil {
		t.Fatal(err)
	}
}

// revisions maps each resource UID to its revision in audit_resource_revisions.
func revisions(t *testing.T, pool *pgxpool.Pool) map[string]int64 {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT resource_uid::text, revision FROM audit_resource_revisions`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var uid string
		var revision int64
		if err := rows.Scan(&uid, &revision); err != nil {
			t.Fatal(err)
		}
		out[uid] = revision
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func eventIDs(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT event_id FROM audit_outbox ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func allGaps(r VerifyReport) []string {
	var out []string
	for _, gaps := range r.Gaps {
		out = append(out, gaps...)
	}
	slices.Sort(out)
	return out
}

func TestAuditBootstrapIntegration_RegistersEachRowOnce(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	b := newTestBootstrapper(pool)

	report := runBootstrap(t, b, BootstrapOptions{})
	want := map[domain.AuditObjectType]int{domain.AuditObjectProgram: 1, domain.AuditObjectProgramTerm: 2, domain.AuditObjectProgramMember: 1}
	for objectType, n := range want {
		if report.Registered[objectType] != n {
			t.Fatalf("registered = %v; want %v", report.Registered, want)
		}
	}
	if len(report.Unregistrable) != 0 {
		t.Fatalf("unregistrable = %+v", report.Unregistrable)
	}

	events := auditEvents(t, pool)
	if len(events) != 4 {
		t.Fatalf("events = %+v; want one per row", events)
	}
	for _, e := range events {
		if e.Origin != string(domain.AuditOriginBackfill) || e.Revision != 1 || e.Action != "updated" || e.Actor != string(bootstrapActor) {
			t.Errorf("event = %+v; want an updated backfill at revision 1 by %s", e, bootstrapActor)
		}
		if e.Before != nil || e.After != nil {
			t.Errorf("backfill of %s %s carries content", e.ObjectType, e.ObjectUID)
		}
		if len(e.ScopeAfter) != 1 || !slices.Equal(e.ScopeBefore, e.ScopeAfter) {
			t.Errorf("backfill scope = %v → %v; want one unchanged reference", e.ScopeBefore, e.ScopeAfter)
		}
	}
	if got := revisions(t, pool); len(got) != 4 || got[fixture.ProgramID] != 1 || got[fixture.OpenTerm] != 1 || got[bootstrapMemberID] != 1 {
		t.Fatalf("revisions = %v; want 1 for every row", got)
	}

	again := runBootstrap(t, b, BootstrapOptions{})
	if len(again.Registered) != 0 || again.Skipped[domain.AuditObjectProgramTerm] != 2 {
		t.Fatalf("second run = %+v; want everything skipped", again)
	}
	if n := len(auditEvents(t, pool)); n != 4 {
		t.Fatalf("second run left %d events; want 4", n)
	}

	// A dry run still builds the rows that are already registered, as a refresh would.
	dry := runBootstrap(t, b, BootstrapOptions{DryRun: true})
	if len(dry.Skipped) != 0 || dry.Registered[domain.AuditObjectProgramTerm] != 2 || dry.Registered[domain.AuditObjectProgram] != 1 {
		t.Fatalf("dry run after a run = %+v; want every row built", dry)
	}
	if n := len(auditEvents(t, pool)); n != 4 {
		t.Fatalf("dry run left %d events; want 4", n)
	}
}

func TestAuditBootstrapIntegration_DryRunWritesNothing(t *testing.T) {
	pool := integrationPool(t)
	seedIntegrationFixture(t, pool)
	ctx := context.Background()
	// The name is copied into the document, sort name and aliases: three copies overflow 1 MiB.
	if _, err := pool.Exec(ctx, `INSERT INTO programs (id, lf_project_uid, name, slug, status) VALUES ($1, '00000000-0000-0000-0000-000000000099', repeat('x', 400000), 'oversized', 'published')`, oversizedProgramID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO programs (id, name, slug, status) VALUES ($1, 'No Project', 'no-project', 'pending')`, unscopedProgramID); err != nil {
		t.Fatal(err)
	}

	report := runBootstrap(t, newTestBootstrapper(pool), BootstrapOptions{DryRun: true})
	if report.Registered[domain.AuditObjectProgram] != 1 || report.Registered[domain.AuditObjectProgramTerm] != 2 || report.Registered[domain.AuditObjectProgramMember] != 1 {
		t.Fatalf("registered = %v", report.Registered)
	}
	reasons := map[string]string{}
	for _, p := range report.Unregistrable {
		reasons[p.ObjectUID] = p.Reason
	}
	if len(reasons) != 2 || reasons[oversizedProgramID] == "" || reasons[unscopedProgramID] != bootstrapReasonNoProject {
		t.Fatalf("unregistrable = %+v; want the oversized and the unscoped program", report.Unregistrable)
	}
	if n := len(auditEvents(t, pool)); n != 0 {
		t.Fatalf("dry run wrote %d events", n)
	}
	if got := revisions(t, pool); len(got) != 0 {
		t.Fatalf("dry run wrote revisions %v", got)
	}
}

func TestAuditBootstrapIntegration_VerifyAndRefresh(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	b := newTestBootstrapper(pool)
	every := []string{fixture.ProgramID, fixture.OpenTerm, fixture.ClosedTerm, bootstrapMemberID}
	slices.Sort(every)

	runBootstrap(t, b, BootstrapOptions{})
	report := verifyBootstrap(t, b)
	if got := allGaps(report); !slices.Equal(got, every) || report.Rows[domain.AuditObjectProgramTerm] != 2 {
		t.Fatalf("verify before delivery = %+v; want every row", report)
	}
	markAllSent(t, pool)
	if report := verifyBootstrap(t, b); report.HasGaps() {
		t.Fatalf("verify after delivery = %+v; want no gaps", report.Gaps)
	}

	// A missing backfill is a gap.
	if _, err := pool.Exec(context.Background(), `DELETE FROM audit_outbox WHERE object_uid = $1`, fixture.ClosedTerm); err != nil {
		t.Fatal(err)
	}
	if got := verifyBootstrap(t, b).Gaps[domain.AuditObjectProgramTerm]; !slices.Equal(got, []string{fixture.ClosedTerm}) {
		t.Fatalf("term gaps = %v; want the term with no backfill", got)
	}

	// A refresh re-registers every row, the one with a sent backfill included, at the next revision.
	before := eventIDs(t, pool)
	refresh := runBootstrap(t, b, BootstrapOptions{Refresh: true})
	if refresh.Registered[domain.AuditObjectProgramTerm] != 2 || len(refresh.Skipped) != 0 {
		t.Fatalf("refresh = %+v; want every row registered", refresh)
	}
	for uid, revision := range revisions(t, pool) {
		if revision != 2 {
			t.Errorf("revision of %s = %d; want 2", uid, revision)
		}
	}
	added := eventIDs(t, pool)[len(before):]
	if len(added) != 4 {
		t.Fatalf("refresh added %d events; want 4", len(added))
	}
	for _, id := range added {
		if slices.Contains(before, id) {
			t.Fatalf("refresh reused event ID %s", id)
		}
	}
	// The old sent backfills do not hide the new pending ones.
	if got := allGaps(verifyBootstrap(t, b)); !slices.Equal(got, every) {
		t.Fatalf("verify after refresh = %v; want every row", got)
	}
	markAllSent(t, pool)
	if report := verifyBootstrap(t, b); report.HasGaps() {
		t.Fatalf("verify after the refresh was delivered = %+v; want no gaps", report.Gaps)
	}

	// Past the retention window, pruning drops the superseded backfills only, so verify still
	// passes and a rerun registers nothing again.
	if _, err := pool.Exec(context.Background(), `UPDATE audit_outbox SET sent_on = NOW() - interval '40 days'`); err != nil {
		t.Fatal(err)
	}
	pruned, err := NewAuditOutboxRepository(pool).PruneSent(context.Background(), time.Now().Add(-30*24*time.Hour), 1000)
	if err != nil || pruned != 3 {
		t.Fatalf("PruneSent = (%d, %v); want the 3 superseded backfills", pruned, err)
	}
	if report := verifyBootstrap(t, b); report.HasGaps() {
		t.Fatalf("verify after pruning = %+v; want no gaps", report.Gaps)
	}
	if rerun := runBootstrap(t, b, BootstrapOptions{}); len(rerun.Registered) != 0 {
		t.Fatalf("rerun after pruning = %+v; want nothing registered", rerun)
	}
}

func TestAuditBootstrapIntegration_FirstMutationContinuesTheRevision(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	runBootstrap(t, newTestBootstrapper(pool), BootstrapOptions{})

	terms := NewProgramTermRepository(pool)
	terms.SetAuditCapture(liveCapture())
	name := "Renamed"
	if _, err := terms.Update(captureCtx(), fixture.OpenTerm, models.ProgramTermUpdateInput{Name: &name}); err != nil {
		t.Fatal(err)
	}
	got := mutations(auditEvents(t, pool), domain.AuditObjectProgramTerm)
	if len(got) != 1 {
		t.Fatalf("term mutations = %+v; want 1", got)
	}
	if got[0].Revision != 2 || got[0].Before["name"] != "Open" || got[0].After["name"] != name {
		t.Fatalf("first mutation = revision %d, %v → %v; want revision 2 from the bootstrapped state", got[0].Revision, got[0].Before["name"], got[0].After["name"])
	}
}
