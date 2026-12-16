// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

//go:build integration

package db

import (
	"context"
	"slices"
	"testing"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

func TestProgramRepositoryIntegration_MentorRequestsOpen(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	s := newMentoredSeed(t, pool)
	repo := NewProgramRepository(pool)

	// Setting on, open term that has not ended: open.
	open := s.program("open", "Open Requests", "published")
	s.exec(`UPDATE programs SET accept_mentor_requests = true WHERE id = $1`, open)
	s.windowTerm("open", "open-term", -30, -10, -5, 60)

	// Setting off: closed, whatever the terms.
	off := s.program("off", "Setting Off", "published")
	s.windowTerm("off", "off-term", -30, -10, -5, 60)

	// Setting on, every term has ended: closed.
	ended := s.program("ended", "Terms Ended", "published")
	s.exec(`UPDATE programs SET accept_mentor_requests = true WHERE id = $1`, ended)
	s.windowTerm("ended", "ended-term", -90, -70, -60, -1)

	// Setting on, the only future term is closed: closed.
	closedTerm := s.program("closed-term", "Closed Term", "published")
	s.exec(`UPDATE programs SET accept_mentor_requests = true WHERE id = $1`, closedTerm)
	s.windowTerm("closed-term", "closed-term-term", 10, 20, 30, 90)
	s.exec(`UPDATE program_terms SET status = 'closed' WHERE id = $1`, s.id("closed-term-term"))

	// Setting on and a term that has not ended, but hidden: closed.
	hidden := s.program("hidden", "Hidden Program", "hidden")
	s.exec(`UPDATE programs SET accept_mentor_requests = true WHERE id = $1`, hidden)
	s.windowTerm("hidden", "hidden-term", -30, -10, -5, 60)

	for _, tc := range []struct {
		id         string
		wantAccept bool
		wantOpen   bool
	}{
		{open, true, true},
		{off, false, false},
		{ended, true, false},
		{closedTerm, true, false},
		{hidden, true, false},
	} {
		got, err := repo.GetByID(ctx, tc.id)
		if err != nil {
			t.Fatalf("GetByID(%s): %v", tc.id, err)
		}
		if got.AcceptMentorRequests != tc.wantAccept || got.MentorRequestsOpen != tc.wantOpen {
			t.Errorf("%s: accept=%v open=%v; want accept=%v open=%v", got.Name, got.AcceptMentorRequests, got.MentorRequestsOpen, tc.wantAccept, tc.wantOpen)
		}
	}

	all, meta, err := repo.List(ctx, models.ProgramFilter{Status: string(models.ProgramStatusPublished)})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if meta.Total != 4 || len(all) != 4 {
		t.Errorf("unfiltered list total=%d len=%d; want the 4 published programs", meta.Total, len(all))
	}

	filtered, meta, err := repo.List(ctx, models.ProgramFilter{Status: string(models.ProgramStatusPublished), MentorRequestsOpen: true})
	if err != nil {
		t.Fatalf("List mentor_requests_open: %v", err)
	}
	ids := make([]string, 0, len(filtered))
	for _, p := range filtered {
		ids = append(ids, p.ID)
	}
	if meta.Total != 1 || !slices.Equal(ids, []string{open}) {
		t.Errorf("filtered list total=%d ids=%v; want only %s", meta.Total, ids, open)
	}

	// PATCH turns the setting off and leaves the other fields alone.
	off2 := false
	updated, _, err := repo.Update(ctx, open, models.ProgramUpdateInput{AcceptMentorRequests: &off2}, models.PrerequisiteChanges{})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.AcceptMentorRequests || updated.MentorRequestsOpen || updated.Name != "Open Requests" {
		t.Errorf("after update: %+v; want the setting off, requests closed and the name kept", updated)
	}
}

func TestProgramRepositoryIntegration_NewProgramDoesNotAcceptMentorRequests(t *testing.T) {
	pool := integrationPool(t)
	s := newMentoredSeed(t, pool)
	repo := NewProgramRepository(pool)

	id := s.program("default", "Default Setting", "published")
	got, err := repo.GetByID(context.Background(), id)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.AcceptMentorRequests || got.MentorRequestsOpen {
		t.Errorf("accept=%v open=%v; want both false by default", got.AcceptMentorRequests, got.MentorRequestsOpen)
	}
}
