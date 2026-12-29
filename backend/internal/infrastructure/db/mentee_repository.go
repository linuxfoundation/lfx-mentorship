// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
)

var menteeTracer = otel.Tracer("mentees-db")

// menteeDisplayNameSQL is the list-card name: users.name / profile name, or the
// same fallback the frontend shows when the name is empty.
const menteeDisplayNameSQL = `COALESCE(NULLIF(TRIM(name), ''), 'Mentee')`

// MenteeRepository implements domain.MenteeRepository against PostgreSQL.
type MenteeRepository struct {
	pool *pgxpool.Pool
}

// NewMenteeRepository creates a new MenteeRepository.
func NewMenteeRepository(pool *pgxpool.Pool) *MenteeRepository {
	return &MenteeRepository{pool: pool}
}

// publicMenteeApplications selects the applications that make a mentee public: accepted or
// graduated, on a published program, in a term that is not deleted.
const publicMenteeApplications = `
	SELECT
		a.user_id,
		a.status AS application_status,
		a.created_on,
		pt.id AS term_id,
		pt.name AS term_name,
		pt.start_date_time,
		pt.end_date_time,
		p.id AS program_id,
		p.name AS program_name,
		p.slug AS program_slug,
		p.description AS program_description,
		p.logo_url AS program_logo_url,
		p.lf_project_name AS program_project_name
	FROM applications a
	JOIN program_terms pt ON pt.id = a.program_term_id
	JOIN programs p ON p.id = pt.program_id
	WHERE a.role = 'mentee'
	  AND a.status IN ('accepted', 'graduated')
	  AND pt.status <> 'deleted'
	  AND p.status = 'published'`

// menteeFeaturedCTE picks each mentee's featured accepted or graduated
// application: the one their card, status, and program are shown from.
const menteeFeaturedCTE = `
	eligible AS (
		` + publicMenteeApplications + `
	),
	featured AS (
		SELECT DISTINCT ON (e.user_id)
			e.*,
			j.joined_at
		FROM eligible e
		JOIN (
			SELECT user_id, MIN(created_on) AS joined_at
			FROM eligible
			GROUP BY user_id
		) j ON j.user_id = e.user_id
		ORDER BY e.user_id,
			CASE WHEN e.application_status = 'graduated' THEN 1 ELSE 0 END,
			e.start_date_time DESC NULLS LAST,
			e.created_on DESC
	)`

// menteeEnrichedCTE adds the display fields to the rows of a preceding
// "listed" CTE, which has featured's user, status, joined_at, and program columns.
const menteeEnrichedCTE = `
	enriched AS (
		SELECT
			f.user_id,
			f.application_status,
			f.joined_at,
			f.program_id,
			f.program_name,
			f.program_slug,
			f.program_logo_url,
			f.program_project_name,
			` + sqlUserDisplayName + ` AS name,
			COALESCE(NULLIF(up.logo_url, ''), u.avatar_url) AS avatar_url,
			up.introduction,
			COALESCE((
				SELECT ARRAY_AGG(e #>> '{}' ORDER BY e #>> '{}')
				FROM jsonb_array_elements(
					CASE
						WHEN jsonb_typeof(up.skill_set->'skills') = 'array' THEN up.skill_set->'skills'
						ELSE '[]'::jsonb
					END
				) AS e
				-- A null element would scan as NULL into []string and fail the whole page.
				WHERE jsonb_typeof(e) = 'string'
			), '{}') AS skills
		FROM listed f
		LEFT JOIN users u ON u.id = f.user_id
		LEFT JOIN LATERAL (
			SELECT introduction, logo_url, skill_set, first_name, last_name, created_on
			FROM user_profiles
			WHERE user_id = f.user_id
			  AND profile_type = 'mentee'
			ORDER BY updated_on DESC
			LIMIT 1
		) up ON true
	)`

// menteeEligibleCTE lists the directory: mentees with an accepted or graduated
// application on a published program.
const menteeEligibleCTE = menteeFeaturedCTE + `,
	listed AS (SELECT * FROM featured),` + menteeEnrichedCTE

// menteeProfileCTE resolves the profile of user $1 for anyone who applied as a
// mentee to a published program, so Program Admins and mentors can open an
// applicant's profile. Status and program still come only from an accepted or
// graduated application; an applicant without one has neither.
const menteeProfileCTE = menteeFeaturedCTE + `,
	listed AS (
		SELECT
			a.user_id,
			f.application_status,
			COALESCE(f.joined_at, a.first_applied_on) AS joined_at,
			f.program_id,
			f.program_name,
			f.program_slug,
			f.program_logo_url,
			f.program_project_name
		FROM (
			SELECT a.user_id, MIN(a.created_on) AS first_applied_on
			FROM applications a
			JOIN program_terms pt ON pt.id = a.program_term_id
			JOIN programs p ON p.id = pt.program_id
			WHERE a.user_id = $1
			  AND a.role = 'mentee'
			  AND pt.status <> 'deleted'
			  AND p.status = 'published'
			GROUP BY a.user_id
		) a
		LEFT JOIN featured f ON f.user_id = a.user_id
	),` + menteeEnrichedCTE

func scanMenteeItem(row pgx.Row) (*models.MenteeItem, error) {
	var item models.MenteeItem
	var (
		status                   *string
		joinedAt                 *time.Time
		programID, programName   *string
		programSlug, programLogo *string
		programProjectName       *string
		skills                   []string
	)
	err := row.Scan(
		&item.UserID,
		&status,
		&joinedAt,
		&programID,
		&programName,
		&programSlug,
		&programLogo,
		&programProjectName,
		&item.Name,
		&item.AvatarURL,
		&item.Introduction,
		&skills,
	)
	if err != nil {
		return nil, err
	}
	if status != nil {
		item.Status = models.MenteeStatus(*status)
	}
	if joinedAt != nil {
		item.JoinedAt = *joinedAt
	}
	if programID != nil && programName != nil && programSlug != nil {
		item.Program = &models.MenteeProgramRef{
			ID:          *programID,
			Name:        *programName,
			Slug:        *programSlug,
			LogoURL:     programLogo,
			ProjectName: programProjectName,
		}
	}
	if skills == nil {
		skills = []string{}
	}
	item.Skills = skills
	item.Mentors = []models.ProgramCatalogMentor{}
	return &item, nil
}

func menteeListWhere(filter models.MenteeFilter, args []any) (string, []any) {
	where := ` WHERE 1=1`
	switch strings.ToLower(strings.TrimSpace(filter.Status)) {
	case "active":
		where += ` AND application_status = 'accepted'`
	case "graduated":
		where += ` AND application_status = 'graduated'`
	}
	if filter.Skill != "" {
		args = append(args, filter.Skill)
		where += fmt.Sprintf(` AND EXISTS (
			SELECT 1 FROM unnest(skills) AS s
			WHERE LOWER(s) = LOWER($%d)
		)`, len(args))
	}
	if filter.Search != "" {
		args = append(args, containsPattern(filter.Search))
		where += fmt.Sprintf(` AND COALESCE(name, '') ILIKE $%d`, len(args))
	}
	return where, args
}

// List returns a paginated public mentee directory.
func (r *MenteeRepository) List(ctx context.Context, filter models.MenteeFilter) (*models.MenteePage, error) {
	ctx, span := menteeTracer.Start(ctx, "db.mentees.List")
	defer span.End()

	limit := filter.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	args := []any{}
	where, args := menteeListWhere(filter, args)

	var total int
	if err := r.pool.QueryRow(ctx, `
		WITH `+menteeEligibleCTE+`
		SELECT COUNT(*) FROM enriched`+where, args...).Scan(&total); err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("count mentee page: %w", err)
	}

	args = append(args, limit, offset)
	rows, err := r.pool.Query(ctx, `
		WITH `+menteeEligibleCTE+`
		SELECT user_id, application_status, joined_at, program_id, program_name, program_slug,
		       program_logo_url, program_project_name, name, avatar_url, introduction, skills
		FROM enriched`+where+`
		ORDER BY LOWER(`+menteeDisplayNameSQL+`), `+menteeDisplayNameSQL+`, user_id
		LIMIT $`+fmt.Sprintf("%d", len(args)-1)+` OFFSET $`+fmt.Sprintf("%d", len(args)), args...)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("list mentees: %w", err)
	}
	defer rows.Close()

	items := []*models.MenteeItem{}
	for rows.Next() {
		item, err := scanMenteeItem(rows)
		if err != nil {
			span.RecordError(err)
			return nil, fmt.Errorf("scan mentee: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("mentee rows: %w", err)
	}

	if err := r.attachFeaturedMentors(ctx, items); err != nil {
		span.RecordError(err)
		return nil, err
	}

	return &models.MenteePage{
		Data: items,
		Meta: models.PaginationMeta{Total: total, Limit: limit, Offset: offset},
	}, nil
}

// Summary returns unfiltered mentee and program totals for the directory header.
func (r *MenteeRepository) Summary(ctx context.Context) (*models.MenteeSummary, error) {
	ctx, span := menteeTracer.Start(ctx, "db.mentees.Summary")
	defer span.End()

	var menteeCount, programCount int
	if err := r.pool.QueryRow(ctx, `
		WITH `+menteeEligibleCTE+`
		SELECT
			(SELECT COUNT(*) FROM featured),
			(SELECT COUNT(DISTINCT program_id) FROM eligible)`).Scan(&menteeCount, &programCount); err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("count mentee summary: %w", err)
	}
	return &models.MenteeSummary{MenteeCount: menteeCount, ProgramCount: programCount}, nil
}

// GetByUserID returns one public mentee profile by user ID. Unlike the
// directory, it also resolves for a mentee who applied but was never accepted;
// their profile has no status and no programs.
func (r *MenteeRepository) GetByUserID(ctx context.Context, userID string) (*models.MenteeDetail, error) {
	ctx, span := menteeTracer.Start(ctx, "db.mentees.GetByUserID")
	defer span.End()
	span.SetAttributes(attribute.String("db.user_id", userID))

	item, err := scanMenteeItem(r.pool.QueryRow(ctx, `
		WITH `+menteeProfileCTE+`
		SELECT user_id, application_status, joined_at, program_id, program_name, program_slug,
		       program_logo_url, program_project_name, name, avatar_url, introduction, skills
		FROM enriched
		WHERE user_id = $1`, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrMenteeNotFound
	}
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get mentee: %w", err)
	}

	var githubURL, linkedInURL *string
	if err := r.pool.QueryRow(ctx, `
		SELECT
			NULLIF(TRIM(profile_links->>'githubProfileLink'), ''),
			NULLIF(TRIM(profile_links->>'linkedinProfileLink'), '')
		FROM user_profiles
		WHERE user_id = $1
		  AND profile_type = 'mentee'
		ORDER BY updated_on DESC
		LIMIT 1`, userID).Scan(&githubURL, &linkedInURL); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		span.RecordError(err)
		return nil, fmt.Errorf("get mentee profile links: %w", err)
	}

	if err := r.attachFeaturedMentors(ctx, []*models.MenteeItem{item}); err != nil {
		span.RecordError(err)
		return nil, err
	}

	programs, err := r.loadMenteePrograms(ctx, userID)
	if err != nil {
		span.RecordError(err)
		return nil, err
	}

	return &models.MenteeDetail{
		MenteeItem:  *item,
		GithubURL:   githubURL,
		LinkedInURL: linkedInURL,
		Programs:    programs,
	}, nil
}

func (r *MenteeRepository) attachFeaturedMentors(ctx context.Context, items []*models.MenteeItem) error {
	if len(items) == 0 {
		return nil
	}
	ids := make([]string, 0, len(items))
	seen := map[string]struct{}{}
	for _, item := range items {
		if item.Program == nil || item.Program.ID == "" {
			continue
		}
		if _, ok := seen[item.Program.ID]; ok {
			continue
		}
		seen[item.Program.ID] = struct{}{}
		ids = append(ids, item.Program.ID)
	}
	mentorsBy, err := r.loadMentorsByProgram(ctx, ids)
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.Program == nil {
			item.Mentors = []models.ProgramCatalogMentor{}
			continue
		}
		mentors := mentorsBy[item.Program.ID]
		if mentors == nil {
			mentors = []models.ProgramCatalogMentor{}
		}
		item.Mentors = mentors
	}
	return nil
}

func (r *MenteeRepository) loadMenteePrograms(ctx context.Context, userID string) ([]models.MenteeProgram, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT
			p.id, p.name, p.slug, p.description, p.logo_url, p.lf_project_name,
			pt.id, pt.name, pt.start_date_time, pt.end_date_time, a.status
		FROM applications a
		JOIN program_terms pt ON pt.id = a.program_term_id
		JOIN programs p ON p.id = pt.program_id
		WHERE a.user_id = $1
		  AND a.role = 'mentee'
		  AND a.status IN ('accepted', 'graduated')
		  AND pt.status <> 'deleted'
		  AND p.status = 'published'
		ORDER BY p.name, pt.start_date_time DESC NULLS LAST`, userID)
	if err != nil {
		return nil, fmt.Errorf("list mentee programs: %w", err)
	}
	defer rows.Close()

	byID := map[string]*models.MenteeProgram{}
	order := []string{}
	for rows.Next() {
		var (
			program models.MenteeProgram
			term    models.MenteeProgramTerm
		)
		if err := rows.Scan(
			&program.ID, &program.Name, &program.Slug, &program.Description, &program.LogoURL, &program.ProjectName,
			&term.ID, &term.Name, &term.StartDateTime, &term.EndDateTime, &term.ApplicationStatus,
		); err != nil {
			return nil, fmt.Errorf("scan mentee program: %w", err)
		}
		existing, ok := byID[program.ID]
		if !ok {
			program.Skills = []string{}
			program.Terms = []models.MenteeProgramTerm{}
			program.Mentors = []models.ProgramCatalogMentor{}
			program.Status = term.ApplicationStatus
			byID[program.ID] = &program
			existing = &program
			order = append(order, program.ID)
		}
		existing.Terms = append(existing.Terms, term)
		if existing.Status == models.MenteeStatusGraduated && term.ApplicationStatus != models.MenteeStatusGraduated {
			existing.Status = term.ApplicationStatus
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("mentee program rows: %w", err)
	}

	ids := append([]string{}, order...)
	skillsBy, err := r.loadProgramSkills(ctx, ids)
	if err != nil {
		return nil, err
	}
	mentorsBy, err := r.loadMentorsByProgram(ctx, ids)
	if err != nil {
		return nil, err
	}

	out := make([]models.MenteeProgram, 0, len(order))
	for _, id := range order {
		program := byID[id]
		if skills := skillsBy[id]; skills != nil {
			program.Skills = skills
		}
		if mentors := mentorsBy[id]; mentors != nil {
			program.Mentors = mentors
		}
		out = append(out, *program)
	}
	return out, nil
}

func (r *MenteeRepository) loadProgramSkills(ctx context.Context, ids []string) (map[string][]string, error) {
	out := map[string][]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT program_id, skill
		FROM program_skills
		WHERE program_id = ANY($1::uuid[])
		ORDER BY skill`, ids)
	if err != nil {
		return nil, fmt.Errorf("list mentee program skills: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var programID, skill string
		if err := rows.Scan(&programID, &skill); err != nil {
			return nil, fmt.Errorf("scan mentee program skill: %w", err)
		}
		out[programID] = append(out[programID], skill)
	}
	return out, rows.Err()
}

func (r *MenteeRepository) loadMentorsByProgram(ctx context.Context, ids []string) (map[string][]models.ProgramCatalogMentor, error) {
	out := map[string][]models.ProgramCatalogMentor{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT pm.id, pm.program_id, pm.user_id, `+sqlUserDisplayName+`, COALESCE(NULLIF(up.logo_url, ''), u.avatar_url)
		FROM program_members pm
		LEFT JOIN users u ON u.id = pm.user_id
		LEFT JOIN LATERAL (
			SELECT logo_url, first_name, last_name
			FROM user_profiles
			WHERE user_id = pm.user_id
			  AND profile_type = 'mentor'
			ORDER BY updated_on DESC
			LIMIT 1
		) up ON true
		WHERE pm.program_id = ANY($1::uuid[])
		  AND pm.member_type = 'mentor'
		  AND pm.status = 'approved'
		ORDER BY `+sqlUserDisplayName+` NULLS LAST, pm.created_on`, ids)
	if err != nil {
		return nil, fmt.Errorf("list mentee program mentors: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var programID string
		var m models.ProgramCatalogMentor
		if err := rows.Scan(&m.ID, &programID, &m.UserID, &m.Name, &m.AvatarURL); err != nil {
			return nil, fmt.Errorf("scan mentee program mentor: %w", err)
		}
		out[programID] = append(out[programID], m)
	}
	return out, rows.Err()
}
