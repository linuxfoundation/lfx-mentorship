// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"go.opentelemetry.io/otel/attribute"
)

// sqlProfileSkillNames selects the skill names under a skill_set key of the profile joined as up,
// or an empty array. Anything but a string in the list is skipped.
func sqlProfileSkillNames(key string) string {
	list := `up.skill_set->'` + key + `'`
	return `COALESCE((
				SELECT ARRAY_AGG(e #>> '{}' ORDER BY e #>> '{}')
				FROM jsonb_array_elements(CASE WHEN jsonb_typeof(` + list + `) = 'array' THEN ` + list + ` ELSE '[]'::jsonb END) AS e
				WHERE jsonb_typeof(e) = 'string'
			), '{}')`
}

// GetMenteeDetails returns the details of the applicant of a mentee application, in any status and
// on a program in any status, or ErrApplicationNotFound.
func (r *ApplicationRepository) GetMenteeDetails(ctx context.Context, applicationID string) (*models.MenteeDetails, error) {
	ctx, span := applicationTracer.Start(ctx, "db.applications.GetMenteeDetails")
	defer span.End()
	span.SetAttributes(attribute.String("db.application_id", applicationID))

	d := models.MenteeDetails{OtherApplications: []models.MenteeDetailsOtherApplication{}}
	err := r.pool.QueryRow(ctx, `
		SELECT a.user_id, `+sqlUserDisplayName+`, `+applicantEmail+`, COALESCE(NULLIF(up.logo_url, ''), u.avatar_url),
			NULLIF(TRIM(up.introduction), ''), NULLIF(TRIM(up.address->>'country'), ''),
			`+sqlProfileSkillNames("skills")+`, `+sqlProfileSkillNames("improvementSkills")+`,
			NULLIF(TRIM(up.skill_set->>'comments'), ''),
			up.profile_links->>'linkedinProfileLink', up.profile_links->>'githubProfileLink',
			EXISTS (SELECT 1 FROM (`+publicMenteeApplications+`) public WHERE public.user_id = a.user_id),
			a.id, a.status, a.created_on, `+prerequisitesDone+`, p.id, p.name, pt.id, pt.name, a.reviewer_note
		FROM applications a
		JOIN program_terms pt ON pt.id = a.program_term_id
		JOIN programs p ON p.id = pt.program_id
		JOIN users u ON u.id = a.user_id
		LEFT JOIN user_profiles up ON up.user_id = a.user_id AND up.profile_type = 'mentee'
		WHERE a.id = $1 AND a.role = 'mentee'`, applicationID).Scan(
		&d.UserID, &d.Name, &d.Email, &d.AvatarURL,
		&d.Introduction, &d.Country,
		&d.Skills, &d.ImprovementSkills,
		&d.AdditionalNotes, &d.LinkedInURL, &d.GithubURL,
		&d.HasPublicPage,
		&d.Application.ID, &d.Application.Status, &d.Application.CreatedOn, &d.Application.PrerequisitesDone,
		&d.Application.Program.ID, &d.Application.Program.Name, &d.Application.Term.ID, &d.Application.Term.Name, &d.Note)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrApplicationNotFound
	}
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get mentee details: %w", err)
	}
	d.LinkedInURL, d.GithubURL = webProfileLink(d.LinkedInURL), webProfileLink(d.GithubURL)

	// Every status is listed on purpose, unlike the applicant list, which leaves declined and
	// withdrawn applications out of its other programs.
	rows, err := r.pool.Query(ctx, `
		SELECT a.status, a.created_on, `+prerequisitesDone+`, p.id, p.name
		FROM applications a
		JOIN program_terms pt ON pt.id = a.program_term_id
		JOIN programs p ON p.id = pt.program_id
		WHERE a.user_id = $1 AND a.role = 'mentee' AND p.id <> $2
		ORDER BY a.created_on DESC, a.id DESC`, d.UserID, d.Application.Program.ID)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("list the mentee's other applications: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var other models.MenteeDetailsOtherApplication
		if err := rows.Scan(&other.Status, &other.CreatedOn, &other.PrerequisitesDone, &other.Program.ID, &other.Program.Name); err != nil {
			span.RecordError(err)
			return nil, fmt.Errorf("scan the mentee's other application: %w", err)
		}
		d.OtherApplications = append(d.OtherApplications, other)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("the mentee's other application rows: %w", err)
	}
	return &d, nil
}
