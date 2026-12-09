// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package models

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"
)

// ErrProgramWithoutProject means a program has no LF project, which the program snapshot schema
// does not allow. programs.lf_project_uid is nullable, but creating a program requires a project
// and every prod program has one (checked 2026-12-07). The bootstrap dry run lists any program
// without one, so the cutover finds them before capture can refuse their edits.
var ErrProgramWithoutProject = errors.New("program has no LF project")

// ProgramSnapshot is the closed mentorship_program.v1 snapshot
// (specs/002-program-activity-log/data-model.md). Every field is always present; a nullable field
// is serialized as null, never omitted.
type ProgramSnapshot struct {
	Name               string                 `json:"name"`
	Slug               string                 `json:"slug"`
	Status             string                 `json:"status"`
	ProjectUID         string                 `json:"project_uid"`
	IsPaid             bool                   `json:"is_paid"`
	AcceptApplications bool                   `json:"accept_applications"`
	TermsAndConditions bool                   `json:"terms_and_conditions"`
	Description        *string                `json:"description"`
	LogoURL            *string                `json:"logo_url"`
	WebsiteURL         *string                `json:"website_url"`
	RepoLink           *string                `json:"repo_link"`
	CodeOfConduct      *string                `json:"code_of_conduct"`
	Industry           *string                `json:"industry"`
	CIIProjectID       *string                `json:"cii_project_id"`
	Skills             []string               `json:"skills"`
	TaskTemplates      []TaskTemplateSnapshot `json:"task_templates"`
}

// TaskTemplateSnapshot is one task_templates item in a program snapshot: the five keys the backend
// decoder reads, with the legacy string custom flag normalized to a boolean.
type TaskTemplateSnapshot struct {
	Name        string  `json:"name"`
	Description *string `json:"description"`
	SubmitFile  *string `json:"submitFile"`
	DueDate     *string `json:"dueDate"`
	Custom      bool    `json:"custom"`
}

// NewProgramSnapshot builds the snapshot of a program and its skills.
func NewProgramSnapshot(program *Program, skills []string) (ProgramSnapshot, error) {
	if program.ProjectUID == nil || *program.ProjectUID == "" {
		return ProgramSnapshot{}, fmt.Errorf("snapshot program %s: %w", program.ID, ErrProgramWithoutProject)
	}
	sortedSkills := append([]string{}, skills...)
	sort.Strings(sortedSkills)
	templates, err := taskTemplateSnapshots(program.TaskTemplates)
	if err != nil {
		return ProgramSnapshot{}, fmt.Errorf("snapshot program %s: %w", program.ID, err)
	}
	return ProgramSnapshot{
		Name:               program.Name,
		Slug:               program.Slug,
		Status:             string(program.Status),
		ProjectUID:         *program.ProjectUID,
		IsPaid:             program.IsPaid,
		AcceptApplications: program.AcceptApplications,
		TermsAndConditions: program.TermsAndConditions,
		Description:        program.Description,
		LogoURL:            program.LogoURL,
		WebsiteURL:         program.WebsiteURL,
		RepoLink:           program.RepoLink,
		CodeOfConduct:      program.CodeOfConduct,
		Industry:           program.Industry,
		CIIProjectID:       program.CIIProjectID,
		Skills:             sortedSkills,
		TaskTemplates:      templates,
	}, nil
}

// taskTemplateSnapshots decodes stored templates with the backend's TaskTemplate rules. A null or
// absent column is nil, which serializes as null.
func taskTemplateSnapshots(raw json.RawMessage) ([]TaskTemplateSnapshot, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	var templates []TaskTemplate
	if err := json.Unmarshal(raw, &templates); err != nil {
		return nil, fmt.Errorf("decode task templates: %w", err)
	}
	out := make([]TaskTemplateSnapshot, 0, len(templates))
	for _, t := range templates {
		out = append(out, TaskTemplateSnapshot{
			Name:        t.Name,
			Description: t.Description,
			SubmitFile:  t.SubmitFile,
			DueDate:     t.DueDate,
			Custom:      bool(t.Custom),
		})
	}
	return out, nil
}

// ProgramTermSnapshot is the closed mentorship_program_term.v1 snapshot. Dates are RFC3339 in UTC,
// or null.
type ProgramTermSnapshot struct {
	Name                 string  `json:"name"`
	Status               string  `json:"status"`
	StartDateTime        *string `json:"start_date_time"`
	EndDateTime          *string `json:"end_date_time"`
	ApplicationStartDate *string `json:"application_start_date"`
	ApplicationEndDate   *string `json:"application_end_date"`
}

// NewProgramTermSnapshot builds the snapshot of a term.
func NewProgramTermSnapshot(term *ProgramTerm) ProgramTermSnapshot {
	return ProgramTermSnapshot{
		Name:                 term.Name,
		Status:               string(term.Status),
		StartDateTime:        snapshotTime(term.StartDateTime),
		EndDateTime:          snapshotTime(term.EndDateTime),
		ApplicationStartDate: snapshotTime(term.ApplicationStartDate),
		ApplicationEndDate:   snapshotTime(term.ApplicationEndDate),
	}
}

func snapshotTime(t *time.Time) *string {
	if t == nil {
		return nil
	}
	formatted := t.UTC().Format(time.RFC3339Nano)
	return &formatted
}

// ProgramMemberSnapshot is the closed mentorship_program_member.v1 snapshot. It holds no email
// address; username is null for an invitation sent by email to someone with no LF account.
type ProgramMemberSnapshot struct {
	MemberType string  `json:"member_type"`
	Status     *string `json:"status"`
	Username   *string `json:"username"`
}

// NewProgramMemberSnapshot builds the snapshot of a membership; username is the member's LF
// username, or nil for an email invitation.
func NewProgramMemberSnapshot(member *ProgramMember, username *string) ProgramMemberSnapshot {
	var status *string
	if member.Status != nil {
		s := string(*member.Status)
		status = &s
	}
	return ProgramMemberSnapshot{MemberType: string(member.MemberType), Status: status, Username: username}
}
