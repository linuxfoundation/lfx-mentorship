// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

//go:build integration

package db

import (
	"context"
	"testing"
	"time"
)

// Profiles imported from legacy can hold any text as a link, so every read that returns one as a
// URL checks it.
func TestProfileLinksIntegration_OnlyWebAddressesAreReturned(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	seed := newMentoredSeed(t, pool)
	seed.user("person")
	seed.program("prog", "Prog", "published")
	seed.term("prog", "term", "open", daysFromNow(10))
	seed.application("app", "term", "person", "mentee", "accepted", time.Now())
	seed.member("prog", "person", "mentor", "approved")
	for _, profileType := range []string{"mentee", "mentor"} {
		seed.exec(`INSERT INTO user_profiles (id, user_id, profile_type) VALUES (gen_random_uuid(), $1, $2)`, seed.id("person"), profileType)
	}

	for stored, want := range map[string]string{
		`"https://example.org/x"`:   "https://example.org/x",
		`"http://example.org/x"`:    "http://example.org/x",
		`" example.org/x "`:         "https://example.org/x",
		`"javascript:alert(1)"`:     "",
		`"data:text/html,x"`:        "",
		`"https:///x"`:              "",
		`" "`:                       "",
		`null`:                      "",
		`{"url":"https://x.org/x"}`: "",
	} {
		seed.exec(`UPDATE user_profiles SET profile_links = jsonb_build_object('linkedinProfileLink', $2::jsonb, 'githubProfileLink', $2::jsonb) WHERE user_id = $1`, seed.id("person"), stored)

		mentee, err := NewMenteeRepository(pool).GetByUserID(ctx, seed.id("person"))
		if err != nil {
			t.Fatalf("mentee GetByUserID: %v", err)
		}
		mentor, err := NewMentorRepository(pool).GetByUserID(ctx, seed.id("person"))
		if err != nil {
			t.Fatalf("mentor GetByUserID: %v", err)
		}
		details, err := NewApplicationRepository(pool).GetMenteeDetails(ctx, seed.id("app"))
		if err != nil {
			t.Fatalf("GetMenteeDetails: %v", err)
		}
		for name, got := range map[string]*string{
			"mentee linkedin": mentee.LinkedInURL, "mentee github": mentee.GithubURL,
			"mentor linkedin": mentor.LinkedInURL, "mentor github": mentor.GithubURL,
			"details linkedin": details.LinkedInURL, "details github": details.GithubURL,
		} {
			if want == "" && got != nil {
				t.Errorf("%s for %s = %q; want it left out", name, stored, *got)
			}
			if want != "" && (got == nil || *got != want) {
				t.Errorf("%s for %s = %v; want %q", name, stored, got, want)
			}
		}
	}
}
