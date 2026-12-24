// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package audit

import "github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"

// DefaultSchemas returns the closed snapshot schemas Mentorship publishes
// (specs/002-program-activity-log/data-model.md). A mutation of a type with no schema here is
// refused by the builder. The indexer policy (#502) must declare the same fields.
func DefaultSchemas() []Schema {
	return []Schema{ProgramSchema, ProgramTermSchema, ProgramMemberSchema}
}

var (
	nullableString = Field{Kind: KindString, Nullable: true}

	// ProgramSchema is mentorship_program.v1.
	ProgramSchema = Schema{
		ObjectType: domain.AuditObjectProgram,
		Fields: map[string]Field{
			"name":                 {Kind: KindString},
			"slug":                 {Kind: KindString},
			"status":               {Kind: KindString, Enum: []string{"pending", "published", "rejected", "archived", "hidden"}},
			"project_uid":          {Kind: KindString},
			"is_paid":              {Kind: KindBoolean},
			"accept_applications":  {Kind: KindBoolean},
			"terms_and_conditions": {Kind: KindBoolean},
			"description":          nullableString,
			"logo_url":             nullableString,
			"website_url":          nullableString,
			"repo_link":            nullableString,
			"code_of_conduct":      nullableString,
			"industry":             nullableString,
			"cii_project_id":       nullableString,
			"skills":               {Kind: KindStringArray},
			"task_templates": {Kind: KindObjectArray, Nullable: true, Items: map[string]Field{
				"name":        {Kind: KindString},
				"description": nullableString,
				"submitFile":  nullableString,
				"dueDate":     nullableString,
				"custom":      {Kind: KindBoolean},
			}},
		},
	}

	// ProgramTermSchema is mentorship_program_term.v1.
	ProgramTermSchema = Schema{
		ObjectType: domain.AuditObjectProgramTerm,
		Fields: map[string]Field{
			"name":                   {Kind: KindString},
			"status":                 {Kind: KindString, Enum: []string{"open", "closed", "deleted"}},
			"start_date_time":        nullableString,
			"end_date_time":          nullableString,
			"application_start_date": nullableString,
			"application_end_date":   nullableString,
		},
	}

	// ProgramMemberSchema is mentorship_program_member.v1. It has no email field by design.
	ProgramMemberSchema = Schema{
		ObjectType: domain.AuditObjectProgramMember,
		Fields: map[string]Field{
			"member_type": {Kind: KindString, Enum: []string{"mentor", "program_admin"}},
			"status":      {Kind: KindString, Nullable: true, Enum: []string{"invited", "requested", "pending", "approved", "declined", "withdrawn"}},
			"username":    nullableString,
		},
	}
)
