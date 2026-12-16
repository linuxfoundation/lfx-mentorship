// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package models

import (
	"encoding/json"
	"time"
)

// ProgramStatus enumerates valid values for programs.status.
type ProgramStatus string

const (
	ProgramStatusPending   ProgramStatus = "pending"
	ProgramStatusPublished ProgramStatus = "published"
	ProgramStatusRejected  ProgramStatus = "rejected"
	ProgramStatusArchived  ProgramStatus = "archived"
	ProgramStatusHidden    ProgramStatus = "hidden"
)

// IsValid reports whether the status value is one of the allowed enum members.
func (s ProgramStatus) IsValid() bool {
	switch s {
	case ProgramStatusPending, ProgramStatusPublished,
		ProgramStatusRejected, ProgramStatusArchived, ProgramStatusHidden:
		return true
	}
	return false
}

// Program maps to the public.programs table.
type Program struct {
	ID                 string        `json:"id"`
	ProjectUID         *string       `json:"project_uid,omitempty"`
	ProjectSlug        *string       `json:"project_slug,omitempty"`
	ProjectName        *string       `json:"project_name,omitempty"`
	ProjectLogoURL     *string       `json:"project_logo_url,omitempty"`
	Name               string        `json:"name"`
	Slug               string        `json:"slug"`
	Status             ProgramStatus `json:"status"`
	IsPaid             bool          `json:"is_paid"`
	Description        *string       `json:"description,omitempty"`
	LogoURL            *string       `json:"logo_url,omitempty"`
	WebsiteURL         *string       `json:"website_url,omitempty"`
	RepoLink           *string       `json:"repo_link,omitempty"`
	CodeOfConduct      *string       `json:"code_of_conduct,omitempty"`
	Industry           *string       `json:"industry,omitempty"`
	Color              *string       `json:"color,omitempty"`
	LFID               *string       `json:"lfid,omitempty"`
	CIIProjectID       *string       `json:"cii_project_id,omitempty"`
	AcceptApplications bool          `json:"accept_applications"`
	TermsAndConditions bool          `json:"terms_and_conditions"`
	DiscoverSortRank   int           `json:"discover_sort_rank"`
	// AcceptMentorRequests is the Program Admin's "Accept mentor requests" setting.
	AcceptMentorRequests bool `json:"accept_mentor_requests"`
	// MentorRequestsOpen is whether a mentor can ask to join now: the program is published,
	// AcceptMentorRequests is on, and the program has an open term that has not ended.
	// Derived on read, never written.
	MentorRequestsOpen bool `json:"mentor_requests_open"`
	// AmountRaised is the program's total in program_funding_stats, 0 until the funding sync has one.
	AmountRaised  float64         `json:"amount_raised"`
	TaskTemplates json.RawMessage `json:"task_templates,omitempty"`
	CreatedOn     time.Time       `json:"created_on"`
	UpdatedOn     time.Time       `json:"updated_on"`
}

// ProgramCreateInput is the request body for creating a program.
type ProgramCreateInput struct {
	CreatorUserID        string          `json:"-"`
	ID                   string          `json:"id"`
	ProjectUID           *string         `json:"project_uid,omitempty"`
	ProjectSlug          *string         `json:"project_slug,omitempty"`
	ProjectName          *string         `json:"project_name,omitempty"`
	ProjectLogoURL       *string         `json:"project_logo_url,omitempty"`
	Name                 string          `json:"name"`
	Slug                 string          `json:"slug"`
	Status               ProgramStatus   `json:"status"`
	IsPaid               bool            `json:"is_paid"`
	Description          *string         `json:"description,omitempty"`
	LogoURL              *string         `json:"logo_url,omitempty"`
	WebsiteURL           *string         `json:"website_url,omitempty"`
	RepoLink             *string         `json:"repo_link,omitempty"`
	CodeOfConduct        *string         `json:"code_of_conduct,omitempty"`
	Industry             *string         `json:"industry,omitempty"`
	Color                *string         `json:"color,omitempty"`
	LFID                 *string         `json:"lfid,omitempty"`
	CIIProjectID         *string         `json:"cii_project_id,omitempty"`
	AcceptApplications   bool            `json:"accept_applications"`
	AcceptMentorRequests bool            `json:"accept_mentor_requests"`
	TermsAndConditions   bool            `json:"terms_and_conditions"`
	TaskTemplates        json.RawMessage `json:"task_templates,omitempty"`
}

// ProgramEnrollmentInput is the atomic enrollment payload for a new program.
type ProgramEnrollmentInput struct {
	Program       ProgramCreateInput       `json:"program"`
	Terms         []ProgramTermCreateInput `json:"terms"`
	Skills        []string                 `json:"skills"`
	Prerequisites json.RawMessage          `json:"prerequisites,omitempty"`
}

// ProgramUpdateInput is the request body for updating a program.
type ProgramUpdateInput struct {
	// The project fields move the program to another LF project and are applied together:
	// ProjectUID is required when any is set. When Project Service is configured, it supplies
	// the slug, name, and logo and the caller's are ignored. Otherwise ProjectSlug and
	// ProjectName are also required, and an omitted ProjectLogoURL clears the previous
	// project's logo.
	ProjectUID           *string         `json:"project_uid,omitempty"`
	ProjectSlug          *string         `json:"project_slug,omitempty"`
	ProjectName          *string         `json:"project_name,omitempty"`
	ProjectLogoURL       *string         `json:"project_logo_url,omitempty"`
	Name                 *string         `json:"name,omitempty"`
	Slug                 *string         `json:"slug,omitempty"`
	Status               *ProgramStatus  `json:"status,omitempty"`
	IsPaid               *bool           `json:"is_paid,omitempty"`
	Description          *string         `json:"description,omitempty"`
	LogoURL              *string         `json:"logo_url,omitempty"`
	WebsiteURL           *string         `json:"website_url,omitempty"`
	RepoLink             *string         `json:"repo_link,omitempty"`
	CodeOfConduct        *string         `json:"code_of_conduct,omitempty"`
	Industry             *string         `json:"industry,omitempty"`
	Color                *string         `json:"color,omitempty"`
	LFID                 *string         `json:"lfid,omitempty"`
	CIIProjectID         *string         `json:"cii_project_id,omitempty"`
	AcceptApplications   *bool           `json:"accept_applications,omitempty"`
	AcceptMentorRequests *bool           `json:"accept_mentor_requests,omitempty"`
	TermsAndConditions   *bool           `json:"terms_and_conditions,omitempty"`
	DiscoverSortRank     *int            `json:"discover_sort_rank,omitempty"`
	TaskTemplates        json.RawMessage `json:"task_templates,omitempty"`
	// ExpectedTaskTemplates, when TaskTemplates is set, are the stored templates the service
	// diffed TaskTemplates against: the update fails with ErrConflict if they have changed since.
	// Not persisted.
	ExpectedTaskTemplates json.RawMessage `json:"-"`
	// Skills replaces the program's full skill set when non-nil; nil leaves it unchanged.
	Skills []string `json:"skills,omitempty"`
	// Terms replaces the program's open terms when non-nil: unlisted open terms are
	// removed and closed terms are untouched. nil leaves terms unchanged.
	Terms []ProgramOpenTermInput `json:"terms,omitempty"`
	// ExpectedStatus, when set, makes a status change apply only from this status. The service
	// refuses any other current status and then pins the one it validated for the repository.
	ExpectedStatus *ProgramStatus `json:"-"`
	// EditorID is the user who edited the program, emailed a confirmation once it is saved.
	// Status changes made by the service itself leave it empty and send nothing; not persisted.
	EditorID string `json:"-"`
}

// ProgramSkill maps to the public.program_skills table.
type ProgramSkill struct {
	ID        string    `json:"id"`
	ProgramID string    `json:"program_id"`
	Skill     string    `json:"skill"`
	CreatedOn time.Time `json:"created_on"`
	UpdatedOn time.Time `json:"updated_on"`
}

// ProgramSkillCreateInput is the request body for adding a program skill.
type ProgramSkillCreateInput struct {
	Skill string `json:"skill"`
}

// ProgramFundingStats maps to the public.program_funding_stats table.
type ProgramFundingStats struct {
	ID           string    `json:"id"`
	ProgramID    string    `json:"program_id"`
	AmountRaised float64   `json:"amount_raised"`
	AmountSpent  float64   `json:"amount_spent"`
	CreatedOn    time.Time `json:"created_on"`
	UpdatedOn    time.Time `json:"updated_on"`
}

// FundingStatsTotal is the public aggregate of program funding totals.
type FundingStatsTotal struct {
	AmountRaised float64 `json:"amount_raised"`
	AmountSpent  float64 `json:"amount_spent"`
}

// ProgramFundingStatsUpsert is the payload used by the funding sync job.
type ProgramFundingStatsUpsert struct {
	ProgramID         string
	AmountRaisedCents int64
	AmountSpentCents  int64
}

// ProgramCatalogTerm is a program term with the computed public discovery label.
type ProgramCatalogTerm struct {
	ProgramTerm
	DiscoveryLabel string `json:"discovery_label"`
}

// ProgramCatalogMentor is an active mentor with display fields from users and user_profiles.
type ProgramCatalogMentor struct {
	ID           string  `json:"id"`
	UserID       string  `json:"user_id"`
	Name         *string `json:"name,omitempty"`
	AvatarURL    *string `json:"avatar_url,omitempty"`
	Introduction *string `json:"introduction,omitempty"`
}

// ProgramCatalogMentee is an accepted/graduated mentee with display fields from users, profiles, and terms.
type ProgramCatalogMentee struct {
	UserID       string            `json:"user_id"`
	Name         *string           `json:"name,omitempty"`
	AvatarURL    *string           `json:"avatar_url,omitempty"`
	Introduction *string           `json:"introduction,omitempty"`
	Status       ApplicationStatus `json:"status"`
	TermID       string            `json:"term_id"`
	TermName     string            `json:"term_name"`
}

// ProgramCatalogItem is the public catalog shape: a program plus nested skills, terms, and mentors.
type ProgramCatalogItem struct {
	Program
	Skills  []string               `json:"skills"`
	Terms   []ProgramCatalogTerm   `json:"terms"`
	Mentors []ProgramCatalogMentor `json:"mentors"`
}
