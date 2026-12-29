// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

//go:build integration

package db

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

func TestApplicationRepositoryIntegration_GetMenteeDetails(t *testing.T) {
	pool := integrationPool(t)
	seed := newMentoredSeed(t, pool)
	ctx := context.Background()
	applied := time.Now().Add(-time.Hour).Truncate(time.Microsecond)

	seed.program("prog", "Prog", "published")
	seed.term("prog", "term", "open", daysFromNow(10))
	seed.program("busy", "Busy", "published")
	seed.term("busy", "busy-term", "open", daysFromNow(10))
	seed.program("hidden", "Hidden", "hidden")
	seed.term("hidden", "hidden-term", "closed", daysFromNow(-200))

	// The account has no email, so the profile's is used, as in the applicant list.
	seed.user("mentee")
	seed.exec(`INSERT INTO user_profiles (id, user_id, profile_type, email, phone, introduction, address, demographics, socioeconomics, skill_set, profile_links)
		VALUES (gen_random_uuid(), $1, 'mentee', 'amara@example.org', 'SECRET-phone', 'Hi there',
			'{"country":"KE","city":"SECRET-city","address1":"SECRET-street","zipCode":"SECRET-zip"}',
			'{"gender":"SECRET-gender","race":"SECRET-race","age":"SECRET-age"}', '{"income":"SECRET-income","educationLevel":"SECRET-education"}',
			'{"skills":["Rust","Go",null],"improvementSkills":["Testing"],"comments":" Exams in May "}',
			'{"linkedinProfileLink":"https://linkedin.com/in/amara","githubProfileLink":" ","resumeLink":"SECRET-resume"}')`, seed.id("mentee"))
	seed.exec(`INSERT INTO user_profiles (id, user_id, profile_type, introduction) VALUES (gen_random_uuid(), $1, 'mentor', 'SECRET-mentor-introduction')`, seed.id("mentee"))

	seed.application("app", "term", "mentee", "mentee", "pending", applied)
	seed.exec(`UPDATE applications SET reviewer_note = 'Strong', evaluation = 'SECRET-evaluation' WHERE id = $1`, seed.id("app"))
	seed.application("busy-app", "busy-term", "mentee", "mentee", "pending", applied.Add(-time.Hour))
	seed.application("hidden-app", "hidden-term", "mentee", "mentee", "declined", applied.Add(-2*time.Hour))
	seed.exec(`UPDATE applications SET reviewer_note = 'SECRET-note' WHERE id <> $1`, seed.id("app"))
	// Neither a mentor application elsewhere nor another applicant's is the mentee's.
	seed.program("mentoring", "Mentoring", "published")
	seed.term("mentoring", "mentoring-term", "open", daysFromNow(10))
	seed.application("mentor-app", "mentoring-term", "mentee", "mentor", "pending", applied)
	seed.user("someone")
	seed.application("someone-app", "busy-term", "someone", "mentee", "pending", applied)
	// Only a prerequisite task that is still open holds an application at Applied.
	seed.task("done", "app", "term", "mentee", "submitted")
	seed.task("later", "app", "term", "mentee", "incomplete")
	seed.task("open", "busy-app", "busy-term", "mentee", "in_progress")
	seed.exec(`UPDATE tasks SET category = 'prerequisite' WHERE id IN ($1, $2)`, seed.id("done"), seed.id("open"))
	seed.exec(`UPDATE tasks SET category = 'non_prerequisite' WHERE id = $1`, seed.id("later"))

	repo := NewApplicationRepository(pool)
	got, err := repo.GetMenteeDetails(ctx, seed.id("app"))
	if err != nil {
		t.Fatalf("GetMenteeDetails: %v", err)
	}
	for field, pair := range map[string][2]*string{
		"name":             {got.Name, ptrTo("mentee")},
		"email":            {got.Email, ptrTo("amara@example.org")},
		"introduction":     {got.Introduction, ptrTo("Hi there")},
		"country":          {got.Country, ptrTo("KE")},
		"additional notes": {got.AdditionalNotes, ptrTo("Exams in May")},
		"linkedin":         {got.LinkedInURL, ptrTo("https://linkedin.com/in/amara")},
		"note":             {got.Note, ptrTo("Strong")},
	} {
		if pair[0] == nil || *pair[0] != *pair[1] {
			t.Errorf("%s = %v; want %q", field, pair[0], *pair[1])
		}
	}
	if got.GithubURL != nil {
		t.Errorf("github = %q; want a blank link left out", *got.GithubURL)
	}
	if !slices.Equal(got.Skills, []string{"Go", "Rust"}) || !slices.Equal(got.ImprovementSkills, []string{"Testing"}) {
		t.Errorf("skills = %v, improvement skills = %v", got.Skills, got.ImprovementSkills)
	}
	if got.UserID != seed.id("mentee") || got.HasPublicPage {
		t.Errorf("user = %s, public page = %t; want the mentee, without one", got.UserID, got.HasPublicPage)
	}
	app := got.Application
	if app.ID != seed.id("app") || app.Status != models.ApplicationStatusPending || !app.CreatedOn.Equal(applied) || !app.PrerequisitesDone ||
		app.Program != (models.MenteeDetailsRef{ID: seed.id("prog"), Name: "Prog"}) || app.Term != (models.MenteeDetailsRef{ID: seed.id("term"), Name: "term"}) {
		t.Errorf("application = %+v", app)
	}

	if len(got.OtherApplications) != 2 {
		t.Fatalf("other applications = %+v; want the two in other programs", got.OtherApplications)
	}
	busy, hidden := got.OtherApplications[0], got.OtherApplications[1]
	if busy.Program.Name != "Busy" || busy.Status != models.ApplicationStatusPending || busy.PrerequisitesDone {
		t.Errorf("newest other application = %+v; want Busy, pending with a prerequisite open", busy)
	}
	if hidden.Program.Name != "Hidden" || hidden.Status != models.ApplicationStatusDeclined || !hidden.PrerequisitesDone {
		t.Errorf("oldest other application = %+v; want Hidden, declined", hidden)
	}

	body, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(body), "SECRET") {
		t.Errorf("details carry private data: %s", body)
	}

	// The other way round: a prerequisite open here, all of them done in the other program.
	seed.exec(`UPDATE user_profiles SET introduction = ' ' WHERE user_id = $1 AND profile_type = 'mentee'`, seed.id("mentee"))
	got, err = repo.GetMenteeDetails(ctx, seed.id("busy-app"))
	if err != nil {
		t.Fatalf("GetMenteeDetails(busy-app): %v", err)
	}
	if got.Application.Status != models.ApplicationStatusPending || got.Application.PrerequisitesDone {
		t.Errorf("application = %+v; want it pending with a prerequisite open", got.Application)
	}
	if len(got.OtherApplications) != 2 {
		t.Fatalf("other applications = %+v; want the two in other programs", got.OtherApplications)
	}
	if prog := got.OtherApplications[0]; prog.Program.Name != "Prog" || prog.Status != models.ApplicationStatusPending || !prog.PrerequisitesDone {
		t.Errorf("newest other application = %+v; want Prog, pending with its prerequisites done", prog)
	}
	if got.Introduction != nil {
		t.Errorf("introduction = %q; want a blank one left out", *got.Introduction)
	}
	if got.Note == nil || *got.Note != "SECRET-note" {
		t.Errorf("note = %v; want the note of the application asked for", got.Note)
	}

	for _, id := range []string{seed.id("mentor-app"), seed.id("no-such-application")} {
		if _, err := repo.GetMenteeDetails(ctx, id); !errors.Is(err, domain.ErrApplicationNotFound) {
			t.Errorf("GetMenteeDetails(%s) err = %v; want ErrApplicationNotFound", id, err)
		}
	}
}

// Every status opens, on a program that is not published too. A mentee without a profile has empty
// lists, never null.
func TestApplicationRepositoryIntegration_GetMenteeDetails_EveryStatus(t *testing.T) {
	pool := integrationPool(t)
	seed := newMentoredSeed(t, pool)
	repo := NewApplicationRepository(pool)
	seed.program("published", "Published", "published")
	seed.term("published", "term", "open", daysFromNow(10))
	seed.term("published", "deleted-term", "deleted", daysFromNow(10))
	seed.program("hidden", "Hidden", "hidden")
	seed.term("hidden", "hidden-term", "open", daysFromNow(10))

	for _, status := range []models.ApplicationStatus{
		models.ApplicationStatusPending, models.ApplicationStatusAccepted, models.ApplicationStatusDeclined, models.ApplicationStatusWithdrawn,
		models.ApplicationStatusGraduated, models.ApplicationStatusDroppedOut, models.ApplicationStatusRemoved, models.ApplicationStatusAdminWithdrawn,
	} {
		for _, term := range []string{"term", "deleted-term", "hidden-term"} {
			label := string(status) + "/" + term
			t.Run(label, func(t *testing.T) {
				seed.user(label)
				seed.application(label+"-app", term, label, "mentee", string(status), time.Now())
				got, err := repo.GetMenteeDetails(context.Background(), seed.id(label+"-app"))
				if err != nil {
					t.Fatalf("GetMenteeDetails: %v", err)
				}
				if got.Application.Status != status {
					t.Errorf("status = %q; want %q", got.Application.Status, status)
				}
				wantPublic := term == "term" && (status == models.ApplicationStatusAccepted || status == models.ApplicationStatusGraduated)
				if got.HasPublicPage != wantPublic {
					t.Errorf("has public page = %t; want %t", got.HasPublicPage, wantPublic)
				}
				if got.Skills == nil || got.ImprovementSkills == nil || got.OtherApplications == nil {
					t.Errorf("lists = %v, %v, %v; want them empty, not null", got.Skills, got.ImprovementSkills, got.OtherApplications)
				}
			})
		}
	}
}

// The public page can come from another program than the one under review.
func TestApplicationRepositoryIntegration_GetMenteeDetails_PublicPageFromAnotherProgram(t *testing.T) {
	pool := integrationPool(t)
	seed := newMentoredSeed(t, pool)
	seed.user("mentee")
	seed.program("reviewed", "Reviewed", "published")
	seed.term("reviewed", "reviewed-term", "closed", daysFromNow(-10))
	seed.program("graduated", "Graduated", "published")
	seed.term("graduated", "graduated-term", "closed", daysFromNow(-10))
	seed.application("declined", "reviewed-term", "mentee", "mentee", "declined", time.Now())
	seed.application("graduation", "graduated-term", "mentee", "mentee", "graduated", time.Now())

	got, err := NewApplicationRepository(pool).GetMenteeDetails(context.Background(), seed.id("declined"))
	if err != nil {
		t.Fatalf("GetMenteeDetails: %v", err)
	}
	if !got.HasPublicPage {
		t.Error("has public page = false; want true, from the graduation elsewhere")
	}
}
