// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package models

import (
	"encoding/json"
	"time"
)

type ProgramApplicationType string

const (
	ProgramApplicationTypeCurrent ProgramApplicationType = "current"
	ProgramApplicationTypePast    ProgramApplicationType = "past"
	ProgramApplicationTypeAll     ProgramApplicationType = "all"
)

func (t ProgramApplicationType) IsValid() bool {
	return t == ProgramApplicationTypeCurrent || t == ProgramApplicationTypePast || t == ProgramApplicationTypeAll
}

type ProgramApplicationTerm struct {
	ID                   string            `json:"id"`
	Name                 string            `json:"name"`
	Status               ProgramTermStatus `json:"status"`
	StartDate            *time.Time        `json:"start_date,omitempty"`
	EndDate              *time.Time        `json:"end_date,omitempty"`
	ApplicationStartDate *time.Time        `json:"application_start_date,omitempty"`
	ApplicationEndDate   *time.Time        `json:"application_end_date,omitempty"`
}

type ProgramApplicationRow struct {
	UserID            string                 `json:"user_id"`
	ApplicationID     string                 `json:"application_id"`
	Name              *string                `json:"name,omitempty"`
	Email             *string                `json:"email,omitempty"`
	LFID              *string                `json:"lfid,omitempty"` // the applicant's LF username
	AvatarURL         *string                `json:"avatar_url,omitempty"`
	Status            ApplicationStatus      `json:"status"`
	Term              ProgramApplicationTerm `json:"term"`
	TasksSubmitted    int                    `json:"tasks_submitted"`
	TasksTotal        int                    `json:"tasks_total"`
	Note              *string                `json:"note,omitempty"`
	CreatedOn         time.Time              `json:"created_on"`
	UpdatedOn         time.Time              `json:"updated_on"`
	OtherApplications json.RawMessage        `json:"other_applications,omitempty"`
}

// ApplicationStatus enumerates valid values for applications.status.
// "declined" is the shared vocabulary for a turned-down application of either
// role — "rejected" belongs to ProgramStatus (program moderation) and must not
// be reused here.
type ApplicationStatus string

const (
	ApplicationStatusPending   ApplicationStatus = "pending"
	ApplicationStatusAccepted  ApplicationStatus = "accepted"
	ApplicationStatusDeclined  ApplicationStatus = "declined"
	ApplicationStatusWithdrawn ApplicationStatus = "withdrawn"
	ApplicationStatusGraduated ApplicationStatus = "graduated"
	// The three statuses below end an accepted mentee's mentorship without graduating them. Only a
	// Program Admin sets them, and none is public.
	// ApplicationStatusDroppedOut: the mentee left or stopped responding.
	ApplicationStatusDroppedOut ApplicationStatus = "dropped_out"
	// ApplicationStatusRemoved: the program asked the mentee to stop due to poor performance.
	ApplicationStatusRemoved ApplicationStatus = "removed"
	// ApplicationStatusAdminWithdrawn ("Withdrawn by admin"): a reason outside the mentee's control.
	// Unlike withdrawn, which ends a pending application, it ends an accepted one.
	ApplicationStatusAdminWithdrawn ApplicationStatus = "admin_withdrawn"
)

// MaxWithdrawnApplicationsPerTerm caps reapplication: each reapply keeps the withdrawn application
// as history, so once a user has withdrawn this many for a term they cannot apply to it again.
const MaxWithdrawnApplicationsPerTerm = 3

// MaxPendingMenteeApplications caps how many mentee applications a user may have under review in
// open terms at once, as legacy did and the public site promises.
const MaxPendingMenteeApplications = 3

// IsValid reports whether the status value is one of the allowed enum members.
func (s ApplicationStatus) IsValid() bool {
	switch s {
	case ApplicationStatusPending, ApplicationStatusAccepted,
		ApplicationStatusDeclined, ApplicationStatusWithdrawn, ApplicationStatusGraduated,
		ApplicationStatusDroppedOut, ApplicationStatusRemoved, ApplicationStatusAdminWithdrawn:
		return true
	}
	return false
}

// applicationStatusLabels are the names users see for each status.
var applicationStatusLabels = map[ApplicationStatus]string{
	ApplicationStatusPending:        "Pending",
	ApplicationStatusAccepted:       "Accepted",
	ApplicationStatusDeclined:       "Declined",
	ApplicationStatusWithdrawn:      "Withdrawn",
	ApplicationStatusGraduated:      "Graduated",
	ApplicationStatusDroppedOut:     "Dropped out",
	ApplicationStatusRemoved:        "Removed",
	ApplicationStatusAdminWithdrawn: "Withdrawn by admin",
}

// Label returns the name users see for the status, or the raw value for an unknown one.
func (s ApplicationStatus) Label() string {
	if label, ok := applicationStatusLabels[s]; ok {
		return label
	}
	return string(s)
}

// EndsMentorship reports whether the status ends an accepted mentee's mentorship: graduated, or one
// of the statuses a Program Admin sets with "End without graduating" other than declined. A Program
// Admin can return any of them to accepted.
func (s ApplicationStatus) EndsMentorship() bool {
	switch s {
	case ApplicationStatusGraduated, ApplicationStatusDroppedOut, ApplicationStatusRemoved, ApplicationStatusAdminWithdrawn:
		return true
	}
	return false
}

// EndsWithoutGraduating reports whether a Program Admin moving an accepted application to the status
// ends the mentorship without graduating the mentee, which requires a note with the reason.
func (s ApplicationStatus) EndsWithoutGraduating() bool {
	switch s {
	case ApplicationStatusDroppedOut, ApplicationStatusRemoved, ApplicationStatusAdminWithdrawn, ApplicationStatusDeclined:
		return true
	}
	return false
}

// ProgramApplicationStatus is the applicants-list status filter. It accepts every ApplicationStatus
// and adds two that split pending on the prerequisite tasks' current statuses: applied (one is
// outstanding) and tasks_submitted (every one is submitted or complete, or there are none).
type ProgramApplicationStatus string

const (
	ProgramApplicationStatusApplied        ProgramApplicationStatus = "applied"
	ProgramApplicationStatusTasksSubmitted ProgramApplicationStatus = "tasks_submitted"
)

// IsValid reports whether the filter is applied, tasks_submitted, or an ApplicationStatus.
func (s ProgramApplicationStatus) IsValid() bool {
	return s == ProgramApplicationStatusApplied || s == ProgramApplicationStatusTasksSubmitted || ApplicationStatus(s).IsValid()
}

// ApplicationRole enumerates valid values for applications.role.
type ApplicationRole string

const (
	ApplicationRoleMentor ApplicationRole = "mentor"
	ApplicationRoleMentee ApplicationRole = "mentee"
)

// IsValid reports whether the role value is one of the allowed enum members.
func (r ApplicationRole) IsValid() bool {
	switch r {
	case ApplicationRoleMentor, ApplicationRoleMentee:
		return true
	}
	return false
}

// AttendanceType enumerates valid values for applications.attendance_type.
type AttendanceType string

const (
	AttendanceTypeFullTime AttendanceType = "full_time"
	AttendanceTypePartTime AttendanceType = "part_time"
)

// IsValid reports whether the attendance type is one of the allowed enum members.
func (a AttendanceType) IsValid() bool {
	switch a {
	case AttendanceTypeFullTime, AttendanceTypePartTime:
		return true
	}
	return false
}

// Application maps to the public.applications table.
type Application struct {
	ID             string              `json:"id"`
	ProgramTermID  string              `json:"program_term_id"`
	UserID         string              `json:"user_id"`
	Role           ApplicationRole     `json:"role"`
	Status         ApplicationStatus   `json:"status"`
	AttendanceType *AttendanceType     `json:"attendance_type,omitempty"` // set on accept
	TasksSubmitted bool                `json:"tasks_submitted"`
	Evaluation     *string             `json:"-"`
	ReviewerNote   *string             `json:"-"`
	CreatedOn      time.Time           `json:"created_on"`
	UpdatedOn      time.Time           `json:"updated_on"`
	Program        *ApplicationProgram `json:"program,omitempty"`
	Term           *ApplicationTerm    `json:"term,omitempty"`
}

type ApplicationProgram struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Slug        string  `json:"slug"`
	LogoURL     *string `json:"logo_url,omitempty"`
	ProjectName *string `json:"project_name,omitempty"`
	// IsPaid is the program's "This program pays a stipend" answer; Self Serve shows the
	// Stipend tab to its accepted and graduated mentees.
	IsPaid bool `json:"is_paid"`
}
type ApplicationTerm struct {
	ID                   string            `json:"id"`
	Name                 string            `json:"name"`
	Status               ProgramTermStatus `json:"status"`
	StartDate            *time.Time        `json:"start_date,omitempty"`
	EndDate              *time.Time        `json:"end_date,omitempty"`
	ApplicationStartDate *time.Time        `json:"application_start_date,omitempty"`
	ApplicationEndDate   *time.Time        `json:"application_end_date,omitempty"`
}

// ApplicationCreateInput is the request body for submitting an application.
// Status is intentionally absent — the service always assigns "pending".
type ApplicationCreateInput struct {
	ID             string            `json:"id"`
	UserID         string            `json:"user_id"`
	Role           ApplicationRole   `json:"role"` // optional; the apply route takes mentee applications only
	Status         ApplicationStatus `json:"-"`    // server-assigned; never read from client
	AttendanceType *AttendanceType   `json:"attendance_type,omitempty"`
}

// ApplicationUpdateInput is the request body for updating an application's status.
type ApplicationUpdateInput struct {
	Status         *ApplicationStatus `json:"status,omitempty"`
	AttendanceType *AttendanceType    `json:"attendance_type,omitempty"`
	TasksSubmitted *bool              `json:"tasks_submitted,omitempty"`
	Evaluation     *string            `json:"evaluation,omitempty"`
	ReviewerNote   *string            `json:"reviewer_note,omitempty"`
	// Note is the reason sent with a status change. It is required when a Program Admin ends an
	// accepted mentee's mentorship without graduating them, and is appended to the private note.
	Note *string `json:"note,omitempty"`
	// ActorID is the caller's user ID for permission checks; not persisted.
	ActorID string `json:"-"`
	// ActorName is the caller's display name, recorded with Note; not read from the client.
	ActorName string `json:"-"`
	// NoteEntry is Note as the service formats it, with the date, the new status and the actor. The
	// repository appends it to reviewer_note rather than replacing it.
	NoteEntry *string `json:"-"`
	// ExpectedStatus, when set, makes a status change apply only if the row still has this status.
	ExpectedStatus *ApplicationStatus `json:"-"`
	// AddMissingPrerequisites, set when a mentee application is re-opened, gives it a task for each of
	// Prerequisites it has none of. Prerequisites are the program's, decoded from ExpectedTaskTemplates:
	// the update fails with ErrConflict if those templates have changed since. Not persisted.
	AddMissingPrerequisites bool                   `json:"-"`
	Prerequisites           []PrerequisiteTemplate `json:"-"`
	ExpectedTaskTemplates   json.RawMessage        `json:"-"`
}
