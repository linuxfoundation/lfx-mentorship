// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

//go:build integration

package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

func TestAuditTermIntegration_Lifecycle(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	terms := NewProgramTermRepository(pool)
	terms.SetAuditCapture(liveCapture())
	ctx := captureCtx()

	created, err := terms.Create(ctx, models.ProgramTermCreateInput{
		ID: "00000000-0000-0000-0000-0000000000d1", ProgramID: fixture.ProgramID, Name: "2027 Term 1", Status: models.ProgramTermStatusOpen,
	})
	if err != nil {
		t.Fatal(err)
	}
	end := time.Date(2027, 1, 24, 0, 0, 0, 0, time.UTC)
	if _, err := terms.Update(ctx, created.ID, models.ProgramTermUpdateInput{ApplicationEndDate: &end}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := terms.CloseWithBulkDecline(ctx, created.ID); err != nil {
		t.Fatal(err)
	}
	open := models.ProgramTermStatusOpen
	if _, err := terms.Update(ctx, created.ID, models.ProgramTermUpdateInput{Status: &open}); err != nil {
		t.Fatal(err)
	}
	if err := terms.Delete(ctx, fixture.ClosedTerm); err != nil {
		t.Fatal(err)
	}

	got := mutations(auditEvents(t, pool), domain.AuditObjectProgramTerm)
	if len(got) != 5 {
		t.Fatalf("term mutations = %+v; want 5", got)
	}
	want := []struct{ action, before, after string }{
		{"created", "", "open"}, {"updated", "open", "open"}, {"updated", "open", "closed"}, {"updated", "closed", "open"}, {"updated", "closed", "deleted"},
	}
	for i, w := range want {
		e := got[i]
		before, _ := e.Before["status"].(string)
		after, _ := e.After["status"].(string)
		if e.Action != w.action || before != w.before || after != w.after || e.Actor != "user:fixture-user" {
			t.Errorf("event %d = %s %q→%q by %s; want %s %q→%q", i, e.Action, before, after, e.Actor, w.action, w.before, w.after)
		}
	}
	if got[1].Before["application_end_date"] != nil || got[1].After["application_end_date"] != "2027-01-24T00:00:00Z" {
		t.Fatalf("date edit = %+v", got[1])
	}
	if got[0].ScopeAfter[0] != "mentorship_program:"+fixture.ProgramID {
		t.Fatalf("term scope = %v; want the program", got[0].ScopeAfter)
	}
}

func TestAuditTermIntegration_EnrollmentCreatesTerms(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	repo := programRepoWithCapture(pool)
	project := "00000000-0000-0000-0000-000000000099"
	_, err := repo.CreateEnrollment(captureCtx(), models.ProgramEnrollmentInput{
		Program: models.ProgramCreateInput{ID: "00000000-0000-0000-0000-0000000000c2", CreatorUserID: fixture.UserID, ProjectUID: &project,
			Name: "Enrolled Program", Slug: "enrolled-program", Status: models.ProgramStatusPending},
		Terms:  []models.ProgramTermCreateInput{{Name: "Spring"}, {Name: "Fall"}},
		Skills: []string{"go"},
	})
	if err != nil {
		t.Fatal(err)
	}
	events := auditEvents(t, pool)
	programs := mutations(events, domain.AuditObjectProgram)
	terms := mutations(events, domain.AuditObjectProgramTerm)
	if len(programs) != 1 || programs[0].Action != "created" || len(terms) != 2 || terms[0].Action != "created" || terms[1].Action != "created" {
		t.Fatalf("program events = %+v, term events = %+v; want 1 program and 2 term creations", programs, terms)
	}
	if skills, _ := programs[0].After["skills"].([]any); len(skills) != 1 {
		t.Fatalf("the created snapshot = %+v; want the enrollment's skills", programs[0].After)
	}
}

func TestAuditTermIntegration_BulkEditThroughProgramUpdate(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	ctx := context.Background()
	const b, c = "00000000-0000-0000-0000-0000000000e2", "00000000-0000-0000-0000-0000000000e3"
	if _, err := pool.Exec(ctx, `INSERT INTO program_terms (id, program_id, name, status) VALUES ($1, $3, 'B', 'open'), ($2, $3, 'C', 'open')`, b, c, fixture.ProgramID); err != nil {
		t.Fatal(err)
	}
	repo := programRepoWithCapture(pool)
	var openStart, openEnd *time.Time
	if err := pool.QueryRow(ctx, `SELECT application_start_date, application_end_date FROM program_terms WHERE id = $1`, fixture.OpenTerm).Scan(&openStart, &openEnd); err != nil {
		t.Fatal(err)
	}
	_, _, err := repo.Update(captureCtx(), fixture.ProgramID, models.ProgramUpdateInput{Terms: []models.ProgramOpenTermInput{
		{ID: fixture.OpenTerm, Name: "Open, renamed", ApplicationStartDate: openStart, ApplicationEndDate: openEnd}, // edited
		{ID: b, Name: "B"}, // unchanged
		{Name: "New term"}, // added
		// C is removed.
	}}, models.PrerequisiteChanges{})
	if err != nil {
		t.Fatal(err)
	}
	terms := mutations(auditEvents(t, pool), domain.AuditObjectProgramTerm)
	byAction := map[string][]auditEvent{}
	for _, e := range terms {
		byAction[e.Action] = append(byAction[e.Action], e)
	}
	if len(terms) != 3 || len(byAction["created"]) != 1 || len(byAction["updated"]) != 2 {
		t.Fatalf("term events = %+v; want 1 created and 2 updated", terms)
	}
	for _, e := range byAction["updated"] {
		switch e.ObjectUID {
		case fixture.OpenTerm:
			if e.After["name"] != "Open, renamed" {
				t.Errorf("edit = %+v", e)
			}
		case c:
			if e.After["status"] != "deleted" {
				t.Errorf("removal = %+v; want a soft delete", e)
			}
		default:
			t.Errorf("unexpected update of %s; B was unchanged", e.ObjectUID)
		}
	}
}

func TestAuditTermIntegration_CloseEndedUsesTheServiceActor(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	if _, err := pool.Exec(context.Background(), `UPDATE program_terms SET application_start_date = NOW() - interval '4 days', application_end_date = NOW() - interval '3 days', end_date_time = NOW() - interval '1 day' WHERE id = $1`, fixture.OpenTerm); err != nil {
		t.Fatal(err)
	}
	terms := NewProgramTermRepository(pool)
	terms.SetAuditCapture(liveCapture())
	ctx := domain.ContextWithAuditActor(context.Background(), "service:lfx-mentorship")
	if _, err := terms.CloseEnded(ctx, fixture.OpenTerm, time.Now()); err != nil {
		t.Fatal(err)
	}
	got := mutations(auditEvents(t, pool), domain.AuditObjectProgramTerm)
	if len(got) != 1 || got[0].Actor != "service:lfx-mentorship" || got[0].After["status"] != "closed" {
		t.Fatalf("automatic close = %+v; want one closing by service:lfx-mentorship", got)
	}
}

func TestAuditTermIntegration_ProgramDeleteRecordsEachTerm(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	repo := programRepoWithCapture(pool)
	if err := repo.Delete(captureCtx(), fixture.ProgramID); err != nil {
		t.Fatal(err)
	}
	events := auditEvents(t, pool)
	terms := mutations(events, domain.AuditObjectProgramTerm)
	programs := mutations(events, domain.AuditObjectProgram)
	if len(terms) != 2 || terms[0].Action != "deleted" || terms[1].Action != "deleted" || terms[0].After != nil {
		t.Fatalf("term events = %+v; want 2 deletions", terms)
	}
	if len(programs) != 1 || programs[0].Action != "deleted" || programs[0].Before["name"] != "Fixture Program" {
		t.Fatalf("program events = %+v; want 1 deletion with the before snapshot", programs)
	}
}

func TestAuditTermIntegration_BulkEditLocksTheProgramsTerms(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := termIDsOfProgram(ctx, tx, liveCapture(), fixture.ProgramID); err != nil {
		t.Fatal(err)
	}
	// While the diff's before-state is held, an edit of one of the program's terms, even a closed
	// one the bulk edit never touches, must wait instead of slipping into the diff.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SET lock_timeout = '200ms'`); err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec(ctx, `UPDATE program_terms SET name = 'Concurrent edit' WHERE id = $1`, fixture.ClosedTerm)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("concurrent term edit = %v; want a lock timeout while the bulk edit holds the terms", err)
	}
	if _, err := conn.Exec(ctx, `RESET lock_timeout`); err != nil {
		t.Fatal(err)
	}
}
