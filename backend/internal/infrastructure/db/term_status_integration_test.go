// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

//go:build integration

package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
)

// insertTermEnding inserts a term of the program with the given status that ends at end.
func insertTermEnding(t *testing.T, pool *pgxpool.Pool, id, programID, status string, end time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `INSERT INTO program_terms (id, program_id, name, status, start_date_time, end_date_time) VALUES ($1, $2, $3, $4, $5, $6)`,
		id, programID, "Term "+id, status, end.AddDate(0, -3, 0), end); err != nil {
		t.Fatalf("insert term %s: %v", id, err)
	}
}

// insertMenteeApplication inserts a mentee application of the user on an open term.
func insertMenteeApplication(t *testing.T, pool *pgxpool.Pool, id, termID, userID, status string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `INSERT INTO applications (id, program_term_id, user_id, role, status) VALUES ($1, $2, $3, 'mentee', $4)`,
		id, termID, userID, status); err != nil {
		t.Fatalf("insert application %s: %v", id, err)
	}
}

func TestProgramTermRepositoryIntegration_CloseEnded(t *testing.T) {
	pool := integrationPool(t)
	f := seedIntegrationFixture(t, pool) // its open term has no end date, so it never counts as ended
	ctx := context.Background()
	repo := NewProgramTermRepository(pool)
	now := time.Date(2026, 11, 2, 0, 10, 0, 0, time.UTC)

	const (
		ended          = "00000000-0000-0000-0000-000000000701"
		endedGraduated = "00000000-0000-0000-0000-000000000702"
		pendingMentee  = "00000000-0000-0000-0000-000000000703"
		acceptedMentee = "00000000-0000-0000-0000-000000000704"
		notEnded       = "00000000-0000-0000-0000-000000000705"
		alreadyClosed  = "00000000-0000-0000-0000-000000000706"
		graduatedApp   = "00000000-0000-0000-0000-000000000712"
		endedNotGrad   = "00000000-0000-0000-0000-000000000707"
	)
	insertTermEnding(t, pool, ended, f.ProgramID, "open", now.AddDate(0, 0, -1))
	insertTermEnding(t, pool, endedGraduated, f.ProgramID, "open", now.AddDate(-1, 0, 0))
	insertTermEnding(t, pool, endedNotGrad, f.ProgramID, "open", now.AddDate(0, -1, 0))
	insertTermEnding(t, pool, pendingMentee, f.ProgramID, "open", now.AddDate(0, 0, -1))
	insertTermEnding(t, pool, acceptedMentee, f.ProgramID, "open", now.AddDate(0, 0, -1))
	insertTermEnding(t, pool, notEnded, f.ProgramID, "open", now.Add(time.Minute))
	insertTermEnding(t, pool, alreadyClosed, f.ProgramID, "closed", now.AddDate(0, 0, -1))
	// A graduated mentee is done and does not hold a term open; pending and accepted ones do.
	insertMenteeApplication(t, pool, graduatedApp, endedGraduated, f.UserID, "graduated")
	insertMenteeApplication(t, pool, "00000000-0000-0000-0000-000000000713", pendingMentee, f.UserID, "pending")
	insertMenteeApplication(t, pool, "00000000-0000-0000-0000-000000000714", acceptedMentee, f.UserID, "accepted")
	// Nor does a mentee whose mentorship ended without graduating.
	for i, status := range []models.ApplicationStatus{models.ApplicationStatusDroppedOut, models.ApplicationStatusRemoved, models.ApplicationStatusAdminWithdrawn} {
		userID := fmt.Sprintf("00000000-0000-0000-0000-00000000073%d", i)
		if _, err := pool.Exec(ctx, `INSERT INTO users (id, lfid, name) VALUES ($1, $2, 'Mentee')`, userID, "ended-"+string(status)); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		insertMenteeApplication(t, pool, fmt.Sprintf("00000000-0000-0000-0000-00000000074%d", i), endedNotGrad, userID, string(status))
	}
	if _, err := pool.Exec(ctx, `TRUNCATE fga_outbox, index_outbox`); err != nil {
		t.Fatalf("clear outboxes: %v", err)
	}

	ids, err := repo.ListEndedIDs(ctx, now)
	if err != nil {
		t.Fatalf("ListEndedIDs: %v", err)
	}
	if want := []string{endedGraduated, endedNotGrad, ended}; !slices.Equal(ids, want) {
		t.Fatalf("ListEndedIDs = %v; want %v, oldest end first", ids, want)
	}

	for _, id := range ids {
		term, err := repo.CloseEnded(ctx, id, now)
		if err != nil {
			t.Fatalf("CloseEnded(%s): %v", id, err)
		}
		if term.Status != models.ProgramTermStatusClosed {
			t.Errorf("term %s status = %q; want closed", id, term.Status)
		}
	}
	assertIndexAction(t, pool, "mentorship_program", f.ProgramID, "updated")

	for _, id := range []string{ended, pendingMentee, acceptedMentee, notEnded, alreadyClosed, f.OpenTerm} {
		if _, err := repo.CloseEnded(ctx, id, now); !errors.Is(err, domain.ErrInvalidStateTransition) {
			t.Errorf("CloseEnded(%s) err = %v; want ErrInvalidStateTransition", id, err)
		}
	}
	if _, err := repo.CloseEnded(ctx, "00000000-0000-0000-0000-000000000799", now); !errors.Is(err, domain.ErrProgramTermNotFound) {
		t.Errorf("CloseEnded(missing) err = %v; want ErrProgramTermNotFound", err)
	}
	if ids, err := repo.ListEndedIDs(ctx, now); err != nil || len(ids) != 0 {
		t.Errorf("second ListEndedIDs = %v, err = %v; want none left", ids, err)
	}
}

// A term whose applications close on its last day stays open past its own end until the application
// cutoff, 12:00 UTC the next day, so the job must not close it on applicants still entitled to apply.
func TestProgramTermRepositoryIntegration_CloseEndedWaitsForApplicationCutoff(t *testing.T) {
	pool := integrationPool(t)
	f := seedIntegrationFixture(t, pool)
	ctx := context.Background()
	repo := NewProgramTermRepository(pool)

	const termID = "00000000-0000-0000-0000-000000000721"
	// Both ends at the last millisecond of 1 November, as Self Serve writes them.
	end := time.Date(2026, 11, 1, 23, 59, 59, 999_000_000, time.UTC)
	if _, err := pool.Exec(ctx, `INSERT INTO program_terms (id, program_id, name, status, application_start_date, application_end_date, start_date_time, end_date_time)
		VALUES ($1, $2, 'Same-day ends', 'open', $3, $4, $3, $4)`, termID, f.ProgramID, end.AddDate(0, -3, 0), end); err != nil {
		t.Fatalf("insert term: %v", err)
	}

	beforeCutoff := time.Date(2026, 11, 2, 11, 59, 59, 0, time.UTC)
	if ids, err := repo.ListEndedIDs(ctx, beforeCutoff); err != nil || slices.Contains(ids, termID) {
		t.Fatalf("ListEndedIDs before the cutoff = %v, err = %v; want the term left open", ids, err)
	}
	if _, err := repo.CloseEnded(ctx, termID, beforeCutoff); !errors.Is(err, domain.ErrInvalidStateTransition) {
		t.Fatalf("CloseEnded before the cutoff err = %v; want ErrInvalidStateTransition", err)
	}

	atCutoff := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	if ids, err := repo.ListEndedIDs(ctx, atCutoff); err != nil || !slices.Contains(ids, termID) {
		t.Fatalf("ListEndedIDs at the cutoff = %v, err = %v; want the term", ids, err)
	}
	if term, err := repo.CloseEnded(ctx, termID, atCutoff); err != nil || term.Status != models.ProgramTermStatusClosed {
		t.Fatalf("CloseEnded at the cutoff = %+v, err = %v; want the term closed", term, err)
	}
}

// A reopen locks only its application, not the term. CloseEnded must wait for one in flight and see
// the reopened pending mentee, rather than close the term on it.
func TestProgramTermRepositoryIntegration_CloseEndedWaitsForReopen(t *testing.T) {
	pool := integrationPool(t)
	f := seedIntegrationFixture(t, pool)
	ctx := context.Background()
	now := time.Date(2026, 11, 2, 0, 10, 0, 0, time.UTC)
	const termID, applicationID = "00000000-0000-0000-0000-000000000721", "00000000-0000-0000-0000-000000000722"
	insertTermEnding(t, pool, termID, f.ProgramID, "open", now.AddDate(0, 0, -1))
	insertMenteeApplication(t, pool, applicationID, termID, f.UserID, "declined")

	reopen, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin reopen: %v", err)
	}
	defer func() { _ = reopen.Rollback(ctx) }()
	if _, err := reopen.Exec(ctx, `UPDATE applications SET status = 'pending' WHERE id = $1`, applicationID); err != nil {
		t.Fatalf("reopen application: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := NewProgramTermRepository(pool).CloseEnded(ctx, termID, now)
		done <- err
	}()
	waitForLockWait(t, pool, done)
	if err := reopen.Commit(ctx); err != nil {
		t.Fatalf("commit reopen: %v", err)
	}
	if err := <-done; !errors.Is(err, domain.ErrInvalidStateTransition) {
		t.Fatalf("CloseEnded err = %v; want ErrInvalidStateTransition once the reopen commits", err)
	}
	var status models.ProgramTermStatus
	if err := pool.QueryRow(ctx, `SELECT status FROM program_terms WHERE id = $1`, termID).Scan(&status); err != nil || status != models.ProgramTermStatusOpen {
		t.Errorf("term status = %q, err = %v; want still open", status, err)
	}
}

// With capture on, each automatic closing is recorded under Mentorship's service actor, and a
// paused cutover closes nothing.
func TestProgramTermRepositoryIntegration_CloseEndedIsAudited(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE program_terms SET application_start_date = NOW() - interval '4 days', application_end_date = NOW() - interval '3 days', end_date_time = NOW() - interval '1 day' WHERE id = $1`, fixture.OpenTerm); err != nil {
		t.Fatal(err)
	}
	paused := NewProgramTermRepository(pool)
	paused.SetAuditCapture(NewAuditCapture(audit.Settings{CaptureEnabled: true, WritesPaused: true}, audit.NewBuilder(audit.DefaultSchemas()...)))
	serviceCtx := domain.ContextWithAuditActor(ctx, "service:lfx-mentorship")
	if _, err := paused.CloseEnded(serviceCtx, fixture.OpenTerm, time.Now()); !errors.Is(err, domain.ErrWritesPaused) {
		t.Fatalf("paused CloseEnded = %v; want ErrWritesPaused", err)
	}
	repo := NewProgramTermRepository(pool)
	repo.SetAuditCapture(liveCapture())
	if _, err := repo.CloseEnded(serviceCtx, fixture.OpenTerm, time.Now()); err != nil {
		t.Fatal(err)
	}
	got := mutations(auditEvents(t, pool), domain.AuditObjectProgramTerm)
	if len(got) != 1 || got[0].Actor != "service:lfx-mentorship" || got[0].Before["status"] != "open" || got[0].After["status"] != "closed" {
		t.Fatalf("term events = %+v; want one closing by the service actor", got)
	}
}
