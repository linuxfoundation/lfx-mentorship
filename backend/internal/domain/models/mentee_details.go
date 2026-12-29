// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package models

import "time"

// MenteeDetails is what the reviewers of a mentee application (Program Admins and mentors of its
// program) read about the applicant. It is a fixed field list, filled column by column: it never
// carries demographics, income, a phone number, an address beyond the country, or a reviewer note
// from another program.
type MenteeDetails struct {
	UserID       string  `json:"user_id"`
	Name         *string `json:"name,omitempty"`
	Email        *string `json:"email,omitempty"`
	AvatarURL    *string `json:"avatar_url,omitempty"`
	Introduction *string `json:"introduction,omitempty"`
	// Country is the country of residence as the mentee profile stores it: an ISO 3166-1 alpha-2
	// code, or free text on some profiles imported from legacy.
	Country           *string  `json:"country,omitempty"`
	Skills            []string `json:"skills"`
	ImprovementSkills []string `json:"improvement_skills"` // "Areas to Improve"
	AdditionalNotes   *string  `json:"additional_notes,omitempty"`
	LinkedInURL       *string  `json:"linkedin_url,omitempty"`
	GithubURL         *string  `json:"github_url,omitempty"`
	// HasPublicPage reports whether the mentee is in the public Mentees directory.
	HasPublicPage     bool                            `json:"has_public_page"`
	Application       MenteeDetailsApplication        `json:"application"`
	Note              *string                         `json:"note,omitempty"` // the reviewer note of Application
	OtherApplications []MenteeDetailsOtherApplication `json:"other_applications"`
}

// MenteeDetailsApplication is the application under review.
type MenteeDetailsApplication struct {
	ID        string            `json:"id"`
	Status    ApplicationStatus `json:"status"`
	CreatedOn time.Time         `json:"created_on"`
	// PrerequisitesDone splits pending into Applied and Tasks Completed, as the applicant list's
	// status filter does.
	PrerequisitesDone bool             `json:"prerequisites_done"`
	Program           MenteeDetailsRef `json:"program"`
	Term              MenteeDetailsRef `json:"term"`
}

// MenteeDetailsOtherApplication is one of the mentee's applications in another program.
type MenteeDetailsOtherApplication struct {
	Status            ApplicationStatus `json:"status"`
	CreatedOn         time.Time         `json:"created_on"`
	PrerequisitesDone bool              `json:"prerequisites_done"`
	Program           MenteeDetailsRef  `json:"program"`
}

// MenteeDetailsRef names a program or a term.
type MenteeDetailsRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
