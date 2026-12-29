// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

//go:build integration

package db

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

// The profile page opens for exactly the mentees in the directory: an accepted or graduated
// application, on a published program, in a term that is not deleted.
func TestMenteeRepositoryIntegration_ProfileOnlyForAcceptedAndGraduatedMentees(t *testing.T) {
	pool := integrationPool(t)
	seed := newMentoredSeed(t, pool)
	seed.program("prog", "Prog", "published")
	seed.term("prog", "term", "open", daysFromNow(-10))
	seed.term("prog", "deleted-term", "deleted", daysFromNow(-10))
	seed.program("hidden", "Hidden", "hidden")
	seed.term("hidden", "hidden-term", "open", daysFromNow(-10))

	created := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
	public := []string{"accepted", "graduated"}
	private := []string{"never-applied", "mentor-applicant"}
	for _, status := range append([]string{"pending", "declined", "withdrawn", "dropped_out", "removed", "admin_withdrawn"}, public...) {
		seed.user(status)
		seed.application(status+"-app", "term", status, "mentee", status, created)
		if !slices.Contains(public, status) {
			private = append(private, status)
		}
	}
	// Accepted or graduated, but only where the public site does not look.
	for _, status := range public {
		for _, term := range []string{"deleted-term", "hidden-term"} {
			label := status + "/" + term
			seed.user(label)
			seed.application(label+"-app", term, label, "mentee", status, created)
			private = append(private, label)
		}
	}
	seed.user("mentor-applicant")
	seed.application("mentor-app", "term", "mentor-applicant", "mentor", "accepted", created)
	seed.user("never-applied")

	repo := NewMenteeRepository(pool)
	ctx := context.Background()

	page, err := repo.List(ctx, models.MenteeFilter{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	listed := []string{}
	for _, mentee := range page.Data {
		listed = append(listed, mentee.UserID)
		if mentee.Program == nil || mentee.Program.ProjectName == nil || *mentee.Program.ProjectName != "Prog Project" {
			t.Errorf("card program = %+v; want the program's project name", mentee.Program)
		}
	}
	want := []string{seed.id("accepted"), seed.id("graduated")}
	slices.Sort(listed)
	slices.Sort(want)
	if !slices.Equal(listed, want) || page.Meta.Total != len(want) {
		t.Errorf("directory = %v (total %d); want the accepted and the graduated mentee %v", listed, page.Meta.Total, want)
	}
	summary, err := repo.Summary(ctx)
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if summary.MenteeCount != 2 || summary.ProgramCount != 1 {
		t.Errorf("summary = %+v; want 2 mentees in 1 program", summary)
	}

	for _, status := range public {
		detail, err := repo.GetByUserID(ctx, seed.id(status))
		if err != nil {
			t.Fatalf("GetByUserID(%s): %v", status, err)
		}
		if string(detail.Status) != status || detail.Program == nil || len(detail.Programs) != 1 || !detail.JoinedAt.Equal(created) {
			t.Errorf("%s profile = status %q, program %+v, %d programs, joined_at %v; want it on Prog since %v",
				status, detail.Status, detail.Program, len(detail.Programs), detail.JoinedAt, created)
		}
	}
	for _, label := range private {
		if _, err := repo.GetByUserID(ctx, seed.id(label)); !errors.Is(err, domain.ErrMenteeNotFound) {
			t.Errorf("GetByUserID(%s) err = %v; want ErrMenteeNotFound", label, err)
		}
	}
}

func TestMenteeRepositoryIntegration_ProfileShowsOnlyAcceptedAndGraduatedPrograms(t *testing.T) {
	pool := integrationPool(t)
	seed := newMentoredSeed(t, pool)
	seed.user("mentee")
	seed.program("accepted-prog", "Accepted Prog", "published")
	seed.term("accepted-prog", "accepted-term", "open", daysFromNow(-30))
	seed.program("pending-prog", "Pending Prog", "published")
	seed.term("pending-prog", "pending-term", "open", daysFromNow(-5))
	seed.program("declined-prog", "Declined Prog", "published")
	seed.term("declined-prog", "declined-term", "closed", daysFromNow(-400))

	acceptedOn := time.Now().Add(-30 * 24 * time.Hour).Truncate(time.Microsecond)
	seed.application("declined", "declined-term", "mentee", "mentee", "declined", time.Now().Add(-365*24*time.Hour))
	seed.application("accepted", "accepted-term", "mentee", "mentee", "accepted", acceptedOn)
	seed.application("pending", "pending-term", "mentee", "mentee", "pending", time.Now().Add(-24*time.Hour))

	detail, err := NewMenteeRepository(pool).GetByUserID(context.Background(), seed.id("mentee"))
	if err != nil {
		t.Fatalf("GetByUserID: %v", err)
	}
	if detail.Status != models.MenteeStatusAccepted || detail.Program == nil || detail.Program.ID != seed.id("accepted-prog") {
		t.Errorf("header = status %q, program %+v; want the accepted program", detail.Status, detail.Program)
	}
	if !detail.JoinedAt.Equal(acceptedOn) {
		t.Errorf("joined_at = %v; want the accepted application's %v, not the earlier declined one", detail.JoinedAt, acceptedOn)
	}
	if len(detail.Programs) != 1 || detail.Programs[0].ID != seed.id("accepted-prog") {
		t.Fatalf("programs = %+v; want only the accepted program", detail.Programs)
	}
	for label, got := range map[string]*string{"header program": detail.Program.ProjectName, "programs[0]": detail.Programs[0].ProjectName} {
		if got == nil || *got != "Accepted Prog Project" {
			t.Errorf("%s project_name = %v; want the program's project name", label, got)
		}
	}
}
