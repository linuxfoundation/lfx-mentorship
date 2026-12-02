// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

//go:build integration

package db

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

// endedStatuses are the statuses a Program Admin ends an accepted mentee's mentorship with, other
// than graduated and declined.
var endedStatuses = []models.ApplicationStatus{
	models.ApplicationStatusDroppedOut, models.ApplicationStatusRemoved, models.ApplicationStatusAdminWithdrawn,
}

func insertUser(t *testing.T, pool *pgxpool.Pool, id, lfid string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `INSERT INTO users (id, lfid, name) VALUES ($1, $2, 'Mentee')`, id, lfid); err != nil {
		t.Fatal(err)
	}
}

// A mentee who graduated, dropped out, or was removed cannot apply to another mentorship; one
// withdrawn by an admin or declined can.
func TestApplicationRepositoryIntegration_EndedMentorshipBlocksApply(t *testing.T) {
	pool := integrationPool(t)
	f := seedIntegrationFixture(t, pool)
	repo := NewApplicationRepository(pool)
	for i, tc := range []struct {
		status  models.ApplicationStatus
		blocked bool
	}{
		{status: models.ApplicationStatusGraduated, blocked: true},
		{status: models.ApplicationStatusDroppedOut, blocked: true},
		{status: models.ApplicationStatusRemoved, blocked: true},
		{status: models.ApplicationStatusAdminWithdrawn},
		{status: models.ApplicationStatusDeclined},
	} {
		t.Run(string(tc.status), func(t *testing.T) {
			user := fmt.Sprintf("00000000-0000-0000-0009-%012d", i+1)
			insertUser(t, pool, user, "ended-apply-"+string(tc.status))
			insertApplication(t, pool, fmt.Sprintf("00000000-0000-0000-0009-%012d", i+101), f.ClosedTerm, user, string(tc.status))

			input := models.ApplicationCreateInput{ID: fmt.Sprintf("00000000-0000-0000-0009-%012d", i+201), UserID: user, Role: models.ApplicationRoleMentee, Status: models.ApplicationStatusPending}
			_, err := repo.Create(context.Background(), f.OpenTerm, input)
			if tc.blocked && !errors.Is(err, domain.ErrIneligible) {
				t.Fatalf("err = %v; want ErrIneligible", err)
			}
			if !tc.blocked && err != nil {
				t.Fatalf("apply after %s: %v", tc.status, err)
			}
		})
	}
}

// The note sent with a status change is appended to the private note with a blank line between
// entries, never replacing it; the note route still replaces it.
func TestApplicationRepositoryIntegration_StatusNoteEntryAppends(t *testing.T) {
	pool := integrationPool(t)
	f := seedIntegrationFixture(t, pool)
	repo := NewApplicationRepository(pool)
	app := "00000000-0000-0000-000a-000000000001"
	insertApplication(t, pool, app, f.OpenTerm, f.UserID, "accepted")

	accepted, droppedOut := models.ApplicationStatusAccepted, models.ApplicationStatusDroppedOut
	first := "[2026-12-02] Dropped out by Ada: Stopped responding."
	a, err := repo.Update(context.Background(), app, models.ApplicationUpdateInput{Status: &droppedOut, ExpectedStatus: &accepted, NoteEntry: &first})
	if err != nil {
		t.Fatalf("end mentorship: %v", err)
	}
	if a.ReviewerNote == nil || *a.ReviewerNote != first {
		t.Fatalf("note = %v; want the entry alone", a.ReviewerNote)
	}

	// Returned to accepted with a note of its own, which follows the first.
	second := "[2026-12-03] Accepted by Ada: Back in touch."
	a, err = repo.Update(context.Background(), app, models.ApplicationUpdateInput{Status: &accepted, ExpectedStatus: &droppedOut, NoteEntry: &second})
	if err != nil {
		t.Fatalf("undo: %v", err)
	}
	if want := first + "\n\n" + second; a.ReviewerNote == nil || *a.ReviewerNote != want {
		t.Fatalf("note = %v; want %q", a.ReviewerNote, want)
	}

	replaced := "Rewritten."
	a, err = repo.Update(context.Background(), app, models.ApplicationUpdateInput{ReviewerNote: &replaced})
	if err != nil {
		t.Fatalf("note edit: %v", err)
	}
	if a.ReviewerNote == nil || *a.ReviewerNote != replaced {
		t.Fatalf("note = %v; want the edit to replace it", a.ReviewerNote)
	}
}

// Returning an ended mentorship to accepted goes through the accept path, like undoing a
// graduation, so it needs an open term and no accepted mentorship elsewhere.
func TestApplicationRepositoryIntegration_UndoEndedMentorshipGuards(t *testing.T) {
	pool := integrationPool(t)
	f := seedIntegrationFixture(t, pool)
	repo := NewApplicationRepository(pool)
	terms := openExtraTerms(t, pool, f.ProgramID, 1)
	accepted := models.ApplicationStatusAccepted
	for i, from := range endedStatuses {
		t.Run(string(from), func(t *testing.T) {
			undo := func(id string) error {
				_, err := repo.Update(context.Background(), id, models.ApplicationUpdateInput{Status: &accepted, ExpectedStatus: &from})
				return err
			}

			closed := fmt.Sprintf("00000000-0000-0000-000b-%012d", i+1)
			insertUser(t, pool, closed, "undo-closed-"+string(from))
			closedApp := fmt.Sprintf("00000000-0000-0000-000b-%012d", i+101)
			insertApplication(t, pool, closedApp, f.ClosedTerm, closed, string(from))
			if err := undo(closedApp); !errors.Is(err, domain.ErrIneligible) {
				t.Fatalf("closed term: err = %v; want ErrIneligible", err)
			}

			busy := fmt.Sprintf("00000000-0000-0000-000b-%012d", i+201)
			insertUser(t, pool, busy, "undo-busy-"+string(from))
			busyApp := fmt.Sprintf("00000000-0000-0000-000b-%012d", i+301)
			insertApplication(t, pool, busyApp, f.OpenTerm, busy, string(from))
			insertApplication(t, pool, fmt.Sprintf("00000000-0000-0000-000b-%012d", i+401), terms[0], busy, "accepted")
			if err := undo(busyApp); !errors.Is(err, domain.ErrIneligible) {
				t.Fatalf("accepted elsewhere: err = %v; want ErrIneligible", err)
			}

			free := fmt.Sprintf("00000000-0000-0000-000b-%012d", i+501)
			insertUser(t, pool, free, "undo-free-"+string(from))
			freeApp := fmt.Sprintf("00000000-0000-0000-000b-%012d", i+601)
			insertApplication(t, pool, freeApp, f.OpenTerm, free, string(from))
			if err := undo(freeApp); err != nil {
				t.Fatalf("undo: %v", err)
			}
		})
	}
}

// A mentorship that ended without graduating is not public: the mentee leaves the program page and
// the mentee directory.
func TestApplicationRepositoryIntegration_EndedMentorshipNotPublic(t *testing.T) {
	pool := integrationPool(t)
	f := seedIntegrationFixture(t, pool)
	ctx := context.Background()
	for i, status := range endedStatuses {
		user := fmt.Sprintf("00000000-0000-0000-000c-%012d", i+1)
		insertUser(t, pool, user, "hidden-"+string(status))
		insertApplication(t, pool, fmt.Sprintf("00000000-0000-0000-000c-%012d", i+101), f.OpenTerm, user, string(status))
	}

	mentees, err := NewProgramRepository(pool).ListCatalogMentees(ctx, f.ProgramID)
	if err != nil {
		t.Fatalf("ListCatalogMentees: %v", err)
	}
	if len(mentees) != 0 {
		t.Fatalf("program page mentees = %+v; want none", mentees)
	}
	page, err := NewMenteeRepository(pool).List(ctx, models.MenteeFilter{Limit: 10})
	if err != nil {
		t.Fatalf("mentee directory: %v", err)
	}
	if len(page.Data) != 0 {
		t.Fatalf("mentee directory = %+v; want none", page.Data)
	}
}
