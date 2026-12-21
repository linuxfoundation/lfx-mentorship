// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

var programTracer = otel.Tracer("programs-db")

// ProgramRepository implements domain.ProgramRepository against PostgreSQL.
type ProgramRepository struct {
	pool  *pgxpool.Pool
	audit *AuditCapture
}

// SetAuditCapture turns on audit capture for this repository's writes; nil keeps it off.
func (r *ProgramRepository) SetAuditCapture(c *AuditCapture) {
	r.audit = c
}

// NewProgramRepository creates a new ProgramRepository.
func NewProgramRepository(pool *pgxpool.Pool) *ProgramRepository {
	return &ProgramRepository{pool: pool}
}

const programSelectCols = `
	programs.id, programs.lf_project_uid AS project_uid, programs.lf_project_slug AS project_slug, programs.lf_project_name AS project_name, programs.lf_project_logo_url AS project_logo_url, programs.name, programs.slug, programs.status, programs.is_paid,
	programs.description, programs.logo_url, programs.website_url, programs.repo_link,
	programs.code_of_conduct, programs.industry, programs.color, programs.lfid,
	programs.cii_project_id, programs.accept_applications,
	programs.accept_mentor_requests, ` + sqlMentorRequestsOpen + ` AS mentor_requests_open,
	programs.terms_and_conditions, programs.discover_sort_rank,
	COALESCE(pfs.amount_raised, 0) AS amount_raised,
	programs.task_templates, programs.created_on, programs.updated_on`

// programReturningCols are the programSelectCols of a row just inserted, which has no funding yet.
const programReturningCols = `
	id, lf_project_uid AS project_uid, lf_project_slug AS project_slug, lf_project_name AS project_name, lf_project_logo_url AS project_logo_url, name, slug, status, is_paid, description, logo_url, website_url, repo_link,
	code_of_conduct, industry, color, lfid, cii_project_id, accept_applications,
	accept_mentor_requests, ` + sqlMentorRequestsOpen + ` AS mentor_requests_open,
	terms_and_conditions, discover_sort_rank, 0::numeric AS amount_raised,
	task_templates, created_on, updated_on`

// sqlHasUnendedTerm is true for a programs row with an open term whose end date is
// still in the future.
const sqlHasUnendedTerm = `EXISTS (
	SELECT 1 FROM program_terms pt
	WHERE pt.program_id = programs.id
	  AND pt.status = '` + string(models.ProgramTermStatusOpen) + `'
	  AND pt.end_date_time > NOW()
)`

// sqlMentorRequestsOpen is Program.MentorRequestsOpen for a programs row: published,
// accepting mentor requests, and with a term that has not ended.
const sqlMentorRequestsOpen = `(programs.status = '` + string(models.ProgramStatusPublished) + `'
	AND programs.accept_mentor_requests AND ` + sqlHasUnendedTerm + `)`

const programsWithFundingFrom = `
	FROM programs
	LEFT JOIN program_funding_stats pfs ON pfs.program_id = programs.id`

func scanProgram(row pgx.Row) (*models.Program, error) {
	var p models.Program
	err := row.Scan(
		&p.ID, &p.ProjectUID, &p.ProjectSlug, &p.ProjectName, &p.ProjectLogoURL, &p.Name, &p.Slug, &p.Status, &p.IsPaid, &p.Description, &p.LogoURL,
		&p.WebsiteURL, &p.RepoLink, &p.CodeOfConduct, &p.Industry, &p.Color, &p.LFID,
		&p.CIIProjectID, &p.AcceptApplications, &p.AcceptMentorRequests, &p.MentorRequestsOpen, &p.TermsAndConditions,
		&p.DiscoverSortRank, &p.AmountRaised, &p.TaskTemplates,
		&p.CreatedOn, &p.UpdatedOn,
	)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// programIndexDocument builds a program's current search document, with its stats and skills.
func programIndexDocument(ctx context.Context, tx pgx.Tx, program *models.Program) (ProgramIndexDocument, error) {
	document := NewProgramIndexDocument(program)
	if err := tx.QueryRow(ctx, `
		SELECT
			COUNT(*) FILTER (WHERE member_type = 'mentor' AND status = 'approved'),
			(SELECT COUNT(*) FROM applications a JOIN program_terms pt ON pt.id = a.program_term_id WHERE pt.program_id = $1 AND a.role = 'mentee' AND a.status = 'accepted'),
			(SELECT COUNT(*) FROM applications a JOIN program_terms pt ON pt.id = a.program_term_id WHERE pt.program_id = $1 AND a.role = 'mentee' AND a.status = 'graduated')
		FROM program_members
		WHERE program_id = $1`, program.ID).Scan(&document.Stats.Mentors, &document.Stats.Mentees, &document.Stats.Graduated); err != nil {
		return ProgramIndexDocument{}, fmt.Errorf("resolve program index stats: %w", err)
	}
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(array_agg(skill ORDER BY skill), ARRAY[]::text[])
		FROM program_skills
		WHERE program_id = $1`, program.ID).Scan(&document.Skills); err != nil {
		return ProgramIndexDocument{}, fmt.Errorf("resolve program index skills: %w", err)
	}
	return document, nil
}

func enqueueProgramIndex(ctx context.Context, tx pgx.Tx, capture *AuditCapture, program *models.Program, action string) error {
	// While capture is on, mentorship_program is an audited type: the indexer refuses its legacy
	// messages, so nothing goes to index_outbox for it.
	if capture.Enabled() {
		return nil
	}
	headers := domain.SanitizedIndexHeaders(domain.IndexHeadersFromContext(ctx))
	headerData, err := json.Marshal(headers)
	if err != nil {
		return err
	}
	document, err := programIndexDocument(ctx, tx, program)
	if err != nil {
		return err
	}
	data, err := json.Marshal(document)
	if err != nil {
		return err
	}
	config := NewProgramIndexConfig(program.ID, program.ProjectUID, program.Name, program.Slug, string(program.Status))
	configData, err := json.Marshal(config)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO index_outbox (object_type, object_uid, action, headers, data, indexing_config)
		VALUES ('mentorship_program', $1, $2, $3, $4, $5)
		ON CONFLICT (object_type, object_uid) DO UPDATE SET
			action = EXCLUDED.action,
			headers = EXCLUDED.headers,
			data = EXCLUDED.data,
			indexing_config = EXCLUDED.indexing_config,
			generation = index_outbox.generation + 1,
			state = CASE WHEN index_outbox.state = 'in_flight' THEN 'in_flight' ELSE 'pending' END,
			claimed_generation = CASE WHEN index_outbox.state = 'in_flight' THEN index_outbox.claimed_generation ELSE NULL END,
			claimed_at = CASE WHEN index_outbox.state = 'in_flight' THEN index_outbox.claimed_at ELSE NULL END,
			attempts = 0,
			next_attempt_at = NOW(),
			sent_on = NULL`, program.ID, action, headerData, data, configData)
	return err
}

func enqueueProgramIndexByID(ctx context.Context, tx pgx.Tx, capture *AuditCapture, programID string) error {
	if capture.Enabled() {
		// Copied or computed data changed: refresh after commit, under the program lock.
		return queueProgramRefresh(ctx, tx, programID)
	}
	program, err := scanProgram(tx.QueryRow(ctx, `SELECT`+programSelectCols+programsWithFundingFrom+` WHERE programs.id = $1`, programID))
	if err != nil {
		return fmt.Errorf("load program for index refresh: %w", err)
	}
	return enqueueProgramIndex(ctx, tx, capture, program, "updated")
}

func enqueueProgramIndexDelete(ctx context.Context, tx pgx.Tx, capture *AuditCapture, id string) error {
	if capture.Enabled() {
		return nil
	}
	headers := domain.SanitizedIndexHeaders(domain.IndexHeadersFromContext(ctx))
	headerData, err := json.Marshal(headers)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO index_outbox (object_type, object_uid, action, headers)
		VALUES ('mentorship_program', $1, 'deleted', $2)
		ON CONFLICT (object_type, object_uid) DO UPDATE SET
			action = 'deleted',
			headers = EXCLUDED.headers,
			data = NULL,
			indexing_config = NULL,
			generation = index_outbox.generation + 1,
			state = CASE WHEN index_outbox.state = 'in_flight' THEN 'in_flight' ELSE 'pending' END,
			claimed_generation = CASE WHEN index_outbox.state = 'in_flight' THEN index_outbox.claimed_generation ELSE NULL END,
			claimed_at = CASE WHEN index_outbox.state = 'in_flight' THEN index_outbox.claimed_at ELSE NULL END,
			attempts = 0,
			sent_on = NULL`, id, headerData)
	return err
}

// GetByID returns the program with the given UUID or ErrProgramNotFound.
func (r *ProgramRepository) GetByID(ctx context.Context, id string) (*models.Program, error) {
	ctx, span := programTracer.Start(ctx, "db.programs.GetByID")
	defer span.End()
	span.SetAttributes(attribute.String("db.program_id", id))

	q := `SELECT` + programSelectCols + programsWithFundingFrom + ` WHERE programs.id = $1`
	p, err := scanProgram(r.pool.QueryRow(ctx, q, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramNotFound
	}
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get program by id: %w", err)
	}
	return p, nil
}

// GetBySlug returns the program with the given slug or ErrProgramNotFound.
func (r *ProgramRepository) GetBySlug(ctx context.Context, slug string) (*models.Program, error) {
	ctx, span := programTracer.Start(ctx, "db.programs.GetBySlug")
	defer span.End()
	span.SetAttributes(attribute.String("db.slug", slug))

	q := `SELECT` + programSelectCols + programsWithFundingFrom + ` WHERE programs.slug = $1`
	p, err := scanProgram(r.pool.QueryRow(ctx, q, slug))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramNotFound
	}
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get program by slug: %w", err)
	}
	return p, nil
}

func (r *ProgramRepository) GetHeaderProjection(ctx context.Context, programID string) (*models.ProgramHeaderProjection, error) {
	program, err := r.GetByID(ctx, programID)
	if err != nil {
		return nil, err
	}
	projection := &models.ProgramHeaderProjection{Program: program}
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FILTER (WHERE member_type = 'mentor' AND status = 'approved'), (SELECT COUNT(*) FROM applications a JOIN program_terms pt ON pt.id = a.program_term_id WHERE pt.program_id = $1 AND a.role = 'mentee' AND a.status = 'accepted'), (SELECT COUNT(*) FROM applications a JOIN program_terms pt ON pt.id = a.program_term_id WHERE pt.program_id = $1 AND a.role = 'mentee' AND a.status = 'graduated') FROM program_members WHERE program_id = $1`, programID).Scan(&projection.Stats.Mentors, &projection.Stats.Mentees, &projection.Stats.Graduated); err != nil {
		return nil, fmt.Errorf("get program header stats: %w", err)
	}
	term, err := scanProgramTerm(r.pool.QueryRow(ctx, `SELECT`+programTermCols+` FROM program_terms WHERE program_id = $1 AND status = 'open' ORDER BY start_date_time DESC NULLS LAST LIMIT 1`, programID))
	if err == nil {
		projection.ActiveTerm = term
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	return projection, nil
}

// sqlUnreviewedProgramStatuses lists program statuses that have not passed review.
const sqlUnreviewedProgramStatuses = `('` + string(models.ProgramStatusPending) + `')`

// sqlProgramTermsAllClosed is true for a programs row that has a closed term
// and no open one; deleted terms are ignored.
const sqlProgramTermsAllClosed = `(NOT EXISTS (SELECT 1 FROM program_terms pt WHERE pt.program_id = programs.id AND pt.status = 'open')
	AND EXISTS (SELECT 1 FROM program_terms pt WHERE pt.program_id = programs.id AND pt.status = 'closed'))`

// sqlHasTermInProgress is true for a programs row with an open term that has
// started and not yet ended.
const sqlHasTermInProgress = `EXISTS (
	SELECT 1 FROM program_terms pt
	WHERE pt.program_id = programs.id
	  AND pt.status = 'open'
	  AND pt.start_date_time <= NOW() AND NOW() <= pt.end_date_time
)`

// sqlPublishedProgramTermStatus is the status of a published programs row on
// the admin and mentor programs lists, from its terms; deleted terms are
// ignored. The first match wins:
//   - completed: a closed term and no open one
//   - accepting: an open term inside its application window
//   - in_progress: an open term inside its term window
//   - upcoming: an open term whose application window has not opened, or no terms yet
//   - in_progress: any other open term, as the public catalog labels it
const sqlPublishedProgramTermStatus = `CASE
	WHEN ` + sqlProgramTermsAllClosed + ` THEN '` + string(models.AdministeredProgramStatusCompleted) + `'
	WHEN ` + sqlHasAcceptingTerm + ` THEN '` + string(models.AdministeredProgramStatusAccepting) + `'
	WHEN ` + sqlHasTermInProgress + ` THEN '` + string(models.AdministeredProgramStatusInProgress) + `'
	WHEN ` + sqlHasComingSoonTerm + ` OR NOT ` + sqlHasOpenTerm + ` THEN '` + string(models.AdministeredProgramStatusUpcoming) + `'
	ELSE '` + string(models.AdministeredProgramStatusInProgress) + `'
END`

// programListOrder orders the rows of alias on the admin and mentor programs
// lists by their statusColumn (accepting, in_progress, upcoming,
// pending_review, completed, hidden, then the rest), then by name, then by id.
// Mentor rows take only the published values, which MentoredProgramStatus
// shares with AdministeredProgramStatus.
func programListOrder(alias, statusColumn string) string {
	return ` ORDER BY CASE ` + alias + `.` + statusColumn + `
		WHEN '` + string(models.AdministeredProgramStatusAccepting) + `' THEN 1
		WHEN '` + string(models.AdministeredProgramStatusInProgress) + `' THEN 2
		WHEN '` + string(models.AdministeredProgramStatusUpcoming) + `' THEN 3
		WHEN '` + string(models.AdministeredProgramStatusPendingReview) + `' THEN 4
		WHEN '` + string(models.AdministeredProgramStatusCompleted) + `' THEN 5
		WHEN '` + string(models.AdministeredProgramStatusHidden) + `' THEN 6
		ELSE 7 END, LOWER(` + alias + `.name), ` + alias + `.id`
}

// administeredProgramsFrom selects the programs matched by scope, with the
// admin status. scope joins or filters programs on $1. A published program
// takes sqlPublishedProgramTermStatus.
func administeredProgramsFrom(scope string) string {
	return `
	FROM (
		SELECT programs.id, programs.slug, programs.name, programs.lf_project_uid, programs.lf_project_name,
			programs.logo_url, programs.status, programs.created_on, programs.updated_on,
			CASE
				WHEN programs.status IN ` + sqlUnreviewedProgramStatuses + ` THEN 'pending_review'
				WHEN programs.status = 'published' THEN ` + sqlPublishedProgramTermStatus + `
				WHEN programs.status = 'rejected' THEN 'rejected'
				ELSE 'hidden' -- archived | hidden
			END AS admin_status
		FROM programs` + scope + `
	) ap`
}

// administeredByUserScope keeps the programs $1 is an active program admin of.
const administeredByUserScope = `
		JOIN program_members pm ON pm.program_id = programs.id
		WHERE pm.user_id = $1 AND pm.member_type = 'program_admin' AND pm.status = 'approved'`

// administeredByProjectsScope keeps the programs of the projects in $1.
const administeredByProjectsScope = `
		WHERE programs.lf_project_uid = ANY($1)`

// ListAdministeredByUser returns the programs userID is an active program
// admin of, ordered by programListOrder. Stats are counted for the returned
// page only and match GetHeaderProjection.
func (r *ProgramRepository) ListAdministeredByUser(ctx context.Context, userID string, filter models.AdministeredProgramFilter) ([]*models.AdministeredProgram, *models.PaginationMeta, error) {
	ctx, span := programTracer.Start(ctx, "db.programs.ListAdministeredByUser")
	defer span.End()
	span.SetAttributes(attribute.String("db.user_id", userID))

	return r.listAdministered(ctx, span, administeredByUserScope, userID, filter)
}

// ListAdministeredByProjects returns the programs of projectUIDs in any
// status, in the same shape and order as ListAdministeredByUser.
func (r *ProgramRepository) ListAdministeredByProjects(ctx context.Context, projectUIDs []string, filter models.AdministeredProgramFilter) ([]*models.AdministeredProgram, *models.PaginationMeta, error) {
	ctx, span := programTracer.Start(ctx, "db.programs.ListAdministeredByProjects")
	defer span.End()
	span.SetAttributes(attribute.Int("db.project_count", len(projectUIDs)))

	return r.listAdministered(ctx, span, administeredByProjectsScope, projectUIDs, filter)
}

// ListProjectUIDs returns each distinct project UID that has a program.
func (r *ProgramRepository) ListProjectUIDs(ctx context.Context) ([]string, error) {
	ctx, span := programTracer.Start(ctx, "db.programs.ListProjectUIDs")
	defer span.End()

	rows, err := r.pool.Query(ctx, `SELECT DISTINCT lf_project_uid FROM programs WHERE lf_project_uid IS NOT NULL`)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("list program project UIDs: %w", err)
	}
	uids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("scan program project UIDs: %w", err)
	}
	return uids, nil
}

// listAdministered pages the admin programs list over the programs that scope
// selects for scopeArg.
func (r *ProgramRepository) listAdministered(ctx context.Context, span trace.Span, scope string, scopeArg any, filter models.AdministeredProgramFilter) ([]*models.AdministeredProgram, *models.PaginationMeta, error) {
	from := administeredProgramsFrom(scope)
	limit := filter.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	args := []any{scopeArg}
	where := ` WHERE 1=1`
	if filter.Status != "" {
		args = append(args, string(filter.Status))
		where += fmt.Sprintf(` AND ap.admin_status = $%d`, len(args))
	}
	if filter.Search != "" {
		args = append(args, containsPattern(filter.Search))
		where += fmt.Sprintf(` AND (ap.name ILIKE $%d OR ap.lf_project_name ILIKE $%d)`, len(args), len(args))
	}

	var total int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*)`+from+where, args...).Scan(&total); err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("count administered programs: %w", err)
	}

	args = append(args, limit, offset)
	q := `SELECT page.id, page.slug, page.name, page.lf_project_uid, page.lf_project_name, page.logo_url,
			page.status, page.admin_status, page.created_on, page.updated_on,
			(SELECT COUNT(*) FROM program_members m WHERE m.program_id = page.id AND m.member_type = 'mentor' AND m.status = 'approved'),
			mentees.accepted, mentees.graduated
		FROM (SELECT ap.*` + from + where +
		programListOrder("ap", "admin_status") + fmt.Sprintf(` LIMIT $%d OFFSET $%d`, len(args)-1, len(args)) + `) page
		LEFT JOIN LATERAL (
			SELECT COUNT(*) FILTER (WHERE a.status = 'accepted') AS accepted,
				COUNT(*) FILTER (WHERE a.status = 'graduated') AS graduated
			FROM applications a JOIN program_terms pt ON pt.id = a.program_term_id
			WHERE pt.program_id = page.id AND a.role = 'mentee'
		) mentees ON TRUE` + programListOrder("page", "admin_status")

	rows, err := r.pool.Query(ctx, q, args...)
	if err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("list administered programs: %w", err)
	}
	defer rows.Close()

	programs := make([]*models.AdministeredProgram, 0)
	for rows.Next() {
		var p models.AdministeredProgram
		if err := rows.Scan(&p.ID, &p.Slug, &p.Name, &p.ProjectUID, &p.ProjectName, &p.LogoURL,
			&p.Status, &p.AdminStatus, &p.CreatedOn, &p.UpdatedOn,
			&p.Stats.Mentors, &p.Stats.Mentees, &p.Stats.Graduated); err != nil {
			span.RecordError(err)
			return nil, nil, fmt.Errorf("scan administered program: %w", err)
		}
		programs = append(programs, &p)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("rows error: %w", err)
	}
	return programs, &models.PaginationMeta{Total: total, Limit: limit, Offset: offset}, nil
}

// List returns a paginated slice of programs optionally filtered by status or search.
func (r *ProgramRepository) List(ctx context.Context, filter models.ProgramFilter) ([]*models.Program, *models.PaginationMeta, error) {
	ctx, span := programTracer.Start(ctx, "db.programs.List")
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
	where := ` WHERE 1=1`
	if filter.Status != "" {
		args = append(args, filter.Status)
		where += fmt.Sprintf(` AND programs.status = $%d`, len(args))
	} else {
		where += ` AND programs.status = 'published'` // public list only shows published programs
	}
	if filter.Search != "" {
		args = append(args, containsPattern(filter.Search))
		where += fmt.Sprintf(` AND programs.name ILIKE $%d`, len(args))
	}
	if filter.MentorRequestsOpen {
		where += ` AND ` + sqlMentorRequestsOpen
	}

	var total int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM programs`+where, args...).Scan(&total); err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("count programs: %w", err)
	}

	args = append(args, limit, offset)
	listQ := `SELECT` + programSelectCols + programsWithFundingFrom + where +
		fmt.Sprintf(` ORDER BY programs.discover_sort_rank DESC, programs.created_on DESC LIMIT $%d OFFSET $%d`, len(args)-1, len(args))

	rows, err := r.pool.Query(ctx, listQ, args...)
	if err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("list programs: %w", err)
	}
	defer rows.Close()

	var programs []*models.Program
	for rows.Next() {
		p, err := scanProgram(rows)
		if err != nil {
			span.RecordError(err)
			return nil, nil, fmt.Errorf("scan program: %w", err)
		}
		programs = append(programs, p)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("rows error: %w", err)
	}
	if programs == nil {
		programs = []*models.Program{}
	}
	return programs, &models.PaginationMeta{Total: total, Limit: limit, Offset: offset}, nil
}

// GetEnrollmentTemplate returns enrollment fields for a gateway-authorized program.
func (r *ProgramRepository) GetEnrollmentTemplate(ctx context.Context, programID string) (*models.ProgramEnrollmentTemplate, error) {
	q := `SELECT` + programSelectCols + programsWithFundingFrom + ` WHERE programs.id = $1`
	program, err := scanProgram(r.pool.QueryRow(ctx, q, programID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get enrollment template program: %w", err)
	}
	skills, err := r.ListSkills(ctx, programID)
	if err != nil {
		return nil, fmt.Errorf("get enrollment template skills: %w", err)
	}
	skillNames := make([]string, 0, len(skills))
	for _, skill := range skills {
		skillNames = append(skillNames, skill.Skill)
	}
	return &models.ProgramEnrollmentTemplate{Program: *program, Skills: skillNames, Prerequisites: program.TaskTemplates}, nil
}

// GetManagementSummary returns the object-scoped counts shown on the program
// administration header without loading the tab rows themselves.
func (r *ProgramRepository) GetManagementSummary(ctx context.Context, programID string) (*models.ProgramManagementSummary, error) {
	ctx, span := programTracer.Start(ctx, "db.programs.GetManagementSummary")
	defer span.End()
	span.SetAttributes(attribute.String("db.program_id", programID))
	const q = `
		SELECT
			EXISTS (SELECT 1 FROM program_terms WHERE program_id = $1 AND status = 'open'),
			EXISTS (SELECT 1 FROM program_terms WHERE program_id = $1 AND status = 'closed'),
			COUNT(a.id) FILTER (WHERE pt.status = 'open' AND p.status NOT IN ` + sqlUnreviewedProgramStatuses + ` AND a.role = 'mentee' AND a.status IN ('accepted', 'graduated')),
			-- Counted per (term, user): a withdrawn application is kept beside its reapplication.
			COUNT(DISTINCT (a.program_term_id, a.user_id)) FILTER (WHERE pt.status = 'closed' AND p.status NOT IN ` + sqlUnreviewedProgramStatuses + ` AND a.role = 'mentee'),
			COUNT(DISTINCT (a.program_term_id, a.user_id)) FILTER (WHERE p.status NOT IN ` + sqlUnreviewedProgramStatuses + ` AND a.role = 'mentee'),
			(SELECT COUNT(*) FROM program_members pm WHERE pm.program_id = $1 AND pm.member_type = 'mentor' AND pm.status = 'approved'),
			(SELECT COUNT(*) FROM program_terms WHERE program_id = $1 AND status <> 'deleted')
		FROM program_terms pt
		JOIN programs p ON p.id = pt.program_id
		LEFT JOIN applications a ON a.program_term_id = pt.id
		WHERE pt.program_id = $1`
	var summary models.ProgramManagementSummary
	if err := r.pool.QueryRow(ctx, q, programID).Scan(
		&summary.HasOpenTerm, &summary.HasClosedTerm, &summary.Mentees,
		&summary.PastMentees, &summary.Applicants, &summary.Mentors, &summary.Terms,
	); err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get program management summary: %w", err)
	}
	return &summary, nil
}

// GetSubmitter returns the user whose LFID the program stores as its submitter, matched
// ignoring letter case: sign-in can change the case of a user's stored LFID.
// The name falls back to the given and family names when `users.name` is blank.
// A submitter with no users row comes back with the LFID alone.
func (r *ProgramRepository) GetSubmitter(ctx context.Context, programID string) (*models.ProgramSubmitter, error) {
	ctx, span := programTracer.Start(ctx, "db.programs.GetSubmitter")
	defer span.End()
	span.SetAttributes(attribute.String("db.program_id", programID))
	const q = `
		SELECT
			NULLIF(TRIM(p.lfid), ''),
			COALESCE(NULLIF(TRIM(u.name), ''), NULLIF(TRIM(CONCAT_WS(' ', u.given_name, u.family_name)), '')),
			NULLIF(TRIM(u.email), ''),
			NULLIF(TRIM(u.avatar_url), '')
		FROM programs p
		LEFT JOIN users u ON lower(u.lfid) = lower(p.lfid)
		WHERE p.id = $1`
	var lfid *string
	var submitter models.ProgramSubmitter
	err := r.pool.QueryRow(ctx, q, programID).Scan(&lfid, &submitter.Name, &submitter.Email, &submitter.AvatarURL)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramNotFound
	}
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get program submitter: %w", err)
	}
	if lfid == nil {
		return nil, domain.ErrUserNotFound
	}
	submitter.LFID = *lfid
	return &submitter, nil
}

func (r *ProgramRepository) NameAvailable(ctx context.Context, name, excludeProgramID string) (bool, error) {
	var exists bool
	if err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM programs WHERE LOWER(name) = LOWER($1) AND ($2 = '' OR id::text <> $2))`, name, excludeProgramID).Scan(&exists); err != nil {
		return false, fmt.Errorf("check program name availability: %w", err)
	}
	return !exists, nil
}

func catalogLimitOffset(filter models.ProgramFilter) (limit, offset int) {
	limit = filter.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	offset = filter.Offset
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// sqlTermApplicationCutoff is the UTC instant, as a timestamp without time zone, at which the
// application window of the program_terms row aliased pt closes: as in ProgramTerm.ApplicationWindow,
// 36 hours after 00:00 UTC on its end date, the end of that date in UTC−12. NULL without an end date.
const sqlTermApplicationCutoff = `(pt.application_end_date AT TIME ZONE 'UTC')::date + INTERVAL '36 hours'`

// Term-derived discovery predicates, matching ProgramTerm.DiscoveryLabel / public catalog status.
// As in ProgramTerm.ApplicationWindow, the application window opens at 00:00 UTC on its start date
// and closes at sqlTermApplicationCutoff.
const (
	// sqlTermAcceptsApplications is ProgramTerm.AcceptsApplications for the program_terms row aliased pt.
	sqlTermAcceptsApplications = `pt.status = 'open'
		  AND (NOW() AT TIME ZONE 'UTC')::date >= (pt.application_start_date AT TIME ZONE 'UTC')::date
		  AND (NOW() AT TIME ZONE 'UTC') < ` + sqlTermApplicationCutoff
	sqlHasAcceptingTerm = `EXISTS (
		SELECT 1 FROM program_terms pt
		WHERE pt.program_id = programs.id
		  AND ` + sqlTermAcceptsApplications + `
	)`
	sqlHasComingSoonTerm = `EXISTS (
		SELECT 1 FROM program_terms pt
		WHERE pt.program_id = programs.id
		  AND pt.status = 'open'
		  AND pt.application_end_date IS NOT NULL
		  AND (pt.application_start_date AT TIME ZONE 'UTC')::date > (NOW() AT TIME ZONE 'UTC')::date
	)`
	sqlHasOpenTerm = `EXISTS (
		SELECT 1 FROM program_terms pt
		WHERE pt.program_id = programs.id
		  AND pt.status = 'open'
	)`
)

func catalogWhere(filter models.ProgramFilter) (where string, args []any) {
	args = []any{}
	where = ` WHERE 1=1`
	if filter.Status != "" {
		args = append(args, filter.Status)
		where += fmt.Sprintf(` AND programs.status = $%d`, len(args))
	} else {
		where += ` AND programs.status = 'published'`
	}
	if filter.Search != "" {
		args = append(args, containsPattern(filter.Search))
		n := len(args)
		where += fmt.Sprintf(` AND programs.name ILIKE $%d`, n)
	}
	if filter.Skill != "" {
		args = append(args, filter.Skill)
		where += fmt.Sprintf(` AND EXISTS (
			SELECT 1 FROM program_skills ps
			WHERE ps.program_id = programs.id AND LOWER(ps.skill) = LOWER($%d)
		)`, len(args))
	}
	switch filter.DiscoveryStatus {
	case "acceptance":
		where += ` AND ` + sqlHasAcceptingTerm
	case "in-progress":
		where += ` AND ` + sqlHasOpenTerm + ` AND NOT ` + sqlHasAcceptingTerm
	case "completed":
		where += ` AND NOT ` + sqlHasOpenTerm
	}
	return where, args
}

func catalogOrderBy(sortBy string) string {
	acceptingRank := `CASE WHEN ` + sqlHasAcceptingTerm + ` THEN 0 WHEN ` + sqlHasComingSoonTerm + ` THEN 1 WHEN ` + sqlHasOpenTerm + ` THEN 2 ELSE 3 END`
	completedRank := `CASE WHEN NOT (` + sqlHasOpenTerm + `) THEN 0 WHEN ` + sqlHasOpenTerm + ` AND NOT (` + sqlHasAcceptingTerm + `) AND NOT (` + sqlHasComingSoonTerm + `) THEN 1 WHEN ` + sqlHasAcceptingTerm + ` THEN 2 ELSE 3 END`
	switch sortBy {
	case "name_asc":
		return `LOWER(programs.name) ASC, programs.id ASC`
	case "name_desc":
		return `LOWER(programs.name) DESC, programs.id ASC`
	case "updated_oldest":
		return `programs.updated_on ASC, programs.id ASC`
	case "updated_newest":
		return `programs.updated_on DESC, programs.id ASC`
	case "completed_first":
		return completedRank + `, LOWER(programs.name) ASC, programs.id ASC`
	default:
		return acceptingRank + `, LOWER(programs.name) ASC, programs.id ASC`
	}
}

// ListCatalog returns a paginated catalog of programs with nested skills, terms, and mentors.
func (r *ProgramRepository) ListCatalog(ctx context.Context, filter models.ProgramFilter) ([]*models.ProgramCatalogItem, *models.PaginationMeta, error) {
	ctx, span := programTracer.Start(ctx, "db.programs.ListCatalog")
	defer span.End()

	limit, offset := catalogLimitOffset(filter)
	where, args := catalogWhere(filter)

	var total int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM programs`+where, args...).Scan(&total); err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("count catalog programs: %w", err)
	}

	args = append(args, limit, offset)
	listQ := `SELECT` + programSelectCols + programsWithFundingFrom + where +
		fmt.Sprintf(` ORDER BY %s LIMIT $%d OFFSET $%d`, catalogOrderBy(filter.SortBy), len(args)-1, len(args))

	rows, err := r.pool.Query(ctx, listQ, args...)
	if err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("list catalog programs: %w", err)
	}
	defer rows.Close()

	var programs []*models.Program
	for rows.Next() {
		p, err := scanProgram(rows)
		if err != nil {
			span.RecordError(err)
			return nil, nil, fmt.Errorf("scan catalog program: %w", err)
		}
		programs = append(programs, p)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("catalog rows error: %w", err)
	}

	items, err := r.attachCatalog(ctx, programs)
	if err != nil {
		span.RecordError(err)
		return nil, nil, err
	}
	return items, &models.PaginationMeta{Total: total, Limit: limit, Offset: offset}, nil
}

// GetCatalog returns one catalog item by UUID or slug.
func (r *ProgramRepository) GetCatalog(ctx context.Context, id string) (*models.ProgramCatalogItem, error) {
	ctx, span := programTracer.Start(ctx, "db.programs.GetCatalog")
	defer span.End()
	span.SetAttributes(attribute.String("db.program_id", id))

	p, err := r.GetByID(ctx, id)
	if err != nil {
		p, err = r.GetBySlug(ctx, id)
		if err != nil {
			return nil, err
		}
	}

	items, err := r.attachCatalog(ctx, []*models.Program{p})
	if err != nil {
		span.RecordError(err)
		return nil, err
	}
	if len(items) == 0 {
		return nil, domain.ErrProgramNotFound
	}
	return items[0], nil
}

// ListCatalogMentees returns accepted/graduated mentees for a program.
func (r *ProgramRepository) ListCatalogMentees(ctx context.Context, programID string) ([]*models.ProgramCatalogMentee, error) {
	ctx, span := programTracer.Start(ctx, "db.programs.ListCatalogMentees")
	defer span.End()
	span.SetAttributes(attribute.String("db.program_id", programID))

	rows, err := r.pool.Query(ctx, `
		SELECT a.user_id, `+sqlUserDisplayName+`, COALESCE(NULLIF(up.logo_url, ''), u.avatar_url), up.introduction, a.status, pt.id, pt.name
		FROM applications a
		JOIN program_terms pt ON pt.id = a.program_term_id
		LEFT JOIN users u ON u.id = a.user_id
		LEFT JOIN LATERAL (
			SELECT introduction, logo_url, first_name, last_name
			FROM user_profiles
			WHERE user_id = a.user_id
			  AND profile_type = 'mentee'
			ORDER BY updated_on DESC
			LIMIT 1
		) up ON true
		WHERE pt.program_id = $1
		  AND pt.status <> 'deleted'
		  AND a.role = 'mentee'
		  AND a.status IN ('accepted', 'graduated')
		ORDER BY CASE WHEN a.status = 'graduated' THEN 1 ELSE 0 END,
		         `+sqlUserDisplayName+` NULLS LAST,
		         pt.start_date_time DESC NULLS LAST`, programID)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("list catalog mentees: %w", err)
	}
	defer rows.Close()

	var mentees []*models.ProgramCatalogMentee
	for rows.Next() {
		var m models.ProgramCatalogMentee
		if err := rows.Scan(&m.UserID, &m.Name, &m.AvatarURL, &m.Introduction, &m.Status, &m.TermID, &m.TermName); err != nil {
			span.RecordError(err)
			return nil, fmt.Errorf("scan catalog mentee: %w", err)
		}
		mentees = append(mentees, &m)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("catalog mentees rows: %w", err)
	}
	if mentees == nil {
		mentees = []*models.ProgramCatalogMentee{}
	}
	return mentees, nil
}

func (r *ProgramRepository) attachCatalog(ctx context.Context, programs []*models.Program) ([]*models.ProgramCatalogItem, error) {
	items := make([]*models.ProgramCatalogItem, 0, len(programs))
	if len(programs) == 0 {
		return items, nil
	}

	ids := make([]string, len(programs))
	for i, p := range programs {
		ids[i] = p.ID
	}

	skillsBy, err := r.loadCatalogSkills(ctx, ids)
	if err != nil {
		return nil, err
	}
	termsBy, err := r.loadCatalogTerms(ctx, ids)
	if err != nil {
		return nil, err
	}
	mentorsBy, err := r.loadCatalogMentors(ctx, ids)
	if err != nil {
		return nil, err
	}

	for _, p := range programs {
		skills := skillsBy[p.ID]
		if skills == nil {
			skills = []string{}
		}
		terms := termsBy[p.ID]
		if terms == nil {
			terms = []models.ProgramCatalogTerm{}
		}
		mentors := mentorsBy[p.ID]
		if mentors == nil {
			mentors = []models.ProgramCatalogMentor{}
		}
		items = append(items, &models.ProgramCatalogItem{
			Program: *p,
			Skills:  skills,
			Terms:   terms,
			Mentors: mentors,
		})
	}
	return items, nil
}

func (r *ProgramRepository) loadCatalogSkills(ctx context.Context, ids []string) (map[string][]string, error) {
	out := map[string][]string{}
	rows, err := r.pool.Query(ctx, `
		SELECT program_id, skill
		FROM program_skills
		WHERE program_id = ANY($1::uuid[])
		ORDER BY skill`, ids)
	if err != nil {
		return nil, fmt.Errorf("list catalog skills: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var programID, skill string
		if err := rows.Scan(&programID, &skill); err != nil {
			return nil, fmt.Errorf("scan catalog skill: %w", err)
		}
		out[programID] = append(out[programID], skill)
	}
	return out, rows.Err()
}

func (r *ProgramRepository) loadCatalogTerms(ctx context.Context, ids []string) (map[string][]models.ProgramCatalogTerm, error) {
	out := map[string][]models.ProgramCatalogTerm{}
	rows, err := r.pool.Query(ctx, `
		SELECT`+programTermCols+`
		FROM program_terms
		WHERE program_id = ANY($1::uuid[])
		  AND status <> 'deleted'
		ORDER BY start_date_time DESC NULLS LAST`, ids)
	if err != nil {
		return nil, fmt.Errorf("list catalog terms: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		t, err := scanProgramTerm(rows)
		if err != nil {
			return nil, fmt.Errorf("scan catalog term: %w", err)
		}
		out[t.ProgramID] = append(out[t.ProgramID], models.ProgramCatalogTerm{ProgramTerm: *t})
	}
	return out, rows.Err()
}

func (r *ProgramRepository) loadCatalogMentors(ctx context.Context, ids []string) (map[string][]models.ProgramCatalogMentor, error) {
	out := map[string][]models.ProgramCatalogMentor{}
	rows, err := r.pool.Query(ctx, `
		SELECT pm.id, pm.program_id, pm.user_id, `+sqlUserDisplayName+`, COALESCE(NULLIF(up.logo_url, ''), u.avatar_url), up.introduction
		FROM program_members pm
		LEFT JOIN users u ON u.id = pm.user_id
		LEFT JOIN LATERAL (
			SELECT introduction, logo_url, first_name, last_name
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
		return nil, fmt.Errorf("list catalog mentors: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var programID string
		var m models.ProgramCatalogMentor
		if err := rows.Scan(&m.ID, &programID, &m.UserID, &m.Name, &m.AvatarURL, &m.Introduction); err != nil {
			return nil, fmt.Errorf("scan catalog mentor: %w", err)
		}
		out[programID] = append(out[programID], m)
	}
	return out, rows.Err()
}

// Create inserts a new program and returns the persisted record.
func (r *ProgramRepository) Create(ctx context.Context, input models.ProgramCreateInput) (*models.Program, error) {
	if err := r.audit.Gate(); err != nil {
		return nil, err
	}
	ctx, span := programTracer.Start(ctx, "db.programs.Create")
	defer span.End()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin create program transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	p, err := r.createInTx(ctx, tx, input)
	if err != nil {
		span.RecordError(err)
		return nil, err
	}
	if err := r.recordProgramCreated(ctx, tx, p.ID, nil); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit create program transaction: %w", err)
	}
	return p, nil
}

func (r *ProgramRepository) createInTx(ctx context.Context, tx pgx.Tx, input models.ProgramCreateInput) (*models.Program, error) {

	const q = `
		INSERT INTO programs (
			id, lf_project_uid, lf_project_slug, lf_project_name, lf_project_logo_url, name, slug, status, is_paid,
			description, logo_url, website_url, repo_link, code_of_conduct, industry, color, lfid, cii_project_id,
			accept_applications, accept_mentor_requests, terms_and_conditions, task_templates
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22)
		RETURNING` + programReturningCols

	p, err := scanProgram(tx.QueryRow(ctx, q,
		input.ID, input.ProjectUID, input.ProjectSlug, input.ProjectName, input.ProjectLogoURL,
		input.Name, input.Slug, input.Status, input.IsPaid,
		input.Description, input.LogoURL, input.WebsiteURL, input.RepoLink,
		input.CodeOfConduct, input.Industry, input.Color, input.LFID, input.CIIProjectID,
		input.AcceptApplications, input.AcceptMentorRequests, input.TermsAndConditions,
		nilIfEmpty(input.TaskTemplates),
	))
	if err != nil {
		return nil, fmt.Errorf("create program: %w", err)
	}
	if input.CreatorUserID == "" {
		return nil, fmt.Errorf("create program: creator user is required")
	}
	creatorMemberID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO program_members (id, program_id, user_id, member_type, status)
		VALUES ($1, $2, $3, 'program_admin', 'approved')`, creatorMemberID, p.ID, input.CreatorUserID); err != nil {
		return nil, fmt.Errorf("create program creator membership: %w", err)
	}
	var creatorLFID string
	if err := tx.QueryRow(ctx, `SELECT lfid FROM users WHERE id = $1`, input.CreatorUserID).Scan(&creatorLFID); err != nil || creatorLFID == "" {
		if err == nil {
			err = errors.New("creator has no LFID")
		}
		return nil, fmt.Errorf("resolve program creator LFID: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO fga_outbox (marker_kind, object_type, object_uid, relation, username, desired_operation)
		VALUES ('membership', 'mentorship_program', $1, 'writer', $2, 'sync')
		ON CONFLICT (object_type, object_uid, relation, username) WHERE marker_kind = 'membership'
			DO UPDATE SET generation = fga_outbox.generation + 1, state = CASE WHEN fga_outbox.state = 'in_flight' THEN 'in_flight' ELSE 'pending' END,
			              claimed_generation = CASE WHEN fga_outbox.state = 'in_flight' THEN fga_outbox.claimed_generation ELSE NULL END, claimed_at = CASE WHEN fga_outbox.state = 'in_flight' THEN fga_outbox.claimed_at ELSE NULL END, attempts = 0,
		              next_attempt_at = NOW(), last_error = NULL, updated_on = NOW()`, p.ID, creatorLFID); err != nil {
		return nil, fmt.Errorf("enqueue program creator membership: %w", err)
	}
	if err := enqueueObjectMarker(ctx, tx, "mentorship_program", p.ID, updateAccessOperation); err != nil {
		return nil, err
	}
	if err := enqueueProgramIndex(ctx, tx, r.audit, p, "created"); err != nil {
		return nil, err
	}
	return p, nil
}

func (r *ProgramRepository) CreateEnrollment(ctx context.Context, input models.ProgramEnrollmentInput) (*models.Program, error) {
	if err := r.audit.Gate(); err != nil {
		return nil, err
	}
	ctx, span := programTracer.Start(ctx, "db.programs.CreateEnrollment")
	defer span.End()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin create enrollment transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	input.Program.TaskTemplates = input.Prerequisites
	program, err := r.createInTx(ctx, tx, input.Program)
	if err != nil {
		span.RecordError(err)
		return nil, err
	}
	termIDs := make([]string, 0, len(input.Terms))
	for _, term := range input.Terms {
		if term.ID == "" {
			term.ID = uuid.NewString()
		}
		termIDs = append(termIDs, term.ID)
		if term.Status == "" {
			term.Status = models.ProgramTermStatusOpen
		}
		if _, err := tx.Exec(ctx, `INSERT INTO program_terms (id, program_id, name, status, start_date_time, end_date_time, application_start_date, application_end_date) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, term.ID, program.ID, term.Name, term.Status, term.StartDateTime, term.EndDateTime, term.ApplicationStartDate, term.ApplicationEndDate); err != nil {
			return nil, fmt.Errorf("create enrollment term: %w", err)
		}
	}
	for _, skill := range input.Skills {
		if skill == "" {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO program_skills (id, program_id, skill) VALUES ($1,$2,$3)`, uuid.NewString(), program.ID, skill); err != nil {
			return nil, fmt.Errorf("create enrollment skill: %w", err)
		}
	}
	// createInTx indexed the program before its skills existed; refresh the snapshot.
	if err := enqueueProgramIndex(ctx, tx, r.audit, program, "created"); err != nil {
		return nil, err
	}
	if err := r.recordProgramCreated(ctx, tx, program.ID, termIDs); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit create enrollment transaction: %w", err)
	}
	return program, nil
}

// Update patches the program, applies changes to the prerequisite tasks of its pending mentee
// applications, and returns the updated record and the applications it flagged tasks_submitted.
func (r *ProgramRepository) Update(ctx context.Context, id string, input models.ProgramUpdateInput, changes models.PrerequisiteChanges) (*models.Program, []string, error) {
	if err := r.audit.Gate(); err != nil {
		return nil, nil, err
	}
	ctx, span := programTracer.Start(ctx, "db.programs.Update")
	defer span.End()
	span.SetAttributes(attribute.String("db.program_id", id))
	p, flagged, err := r.update(ctx, id, input, changes)
	if err != nil {
		span.RecordError(err)
	}
	return p, flagged, err
}

func (r *ProgramRepository) update(ctx context.Context, id string, input models.ProgramUpdateInput, changes models.PrerequisiteChanges) (*models.Program, []string, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("begin update program transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	before, err := lockProgramForAudit(ctx, tx, r.audit, id)
	if err != nil {
		return nil, nil, err
	}
	var termsBefore map[string]*models.ProgramTerm
	if input.Terms != nil {
		if termsBefore, err = termIDsOfProgram(ctx, tx, r.audit, id); err != nil {
			return nil, nil, err
		}
	}
	if input.Status != nil {
		var current models.ProgramStatus
		if err := tx.QueryRow(ctx, `SELECT status FROM programs WHERE id = $1 FOR UPDATE`, id).Scan(&current); errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, domain.ErrProgramNotFound
		} else if err != nil {
			return nil, nil, fmt.Errorf("lock program for status change: %w", err)
		} else if input.ExpectedStatus != nil && current != *input.ExpectedStatus {
			return nil, nil, fmt.Errorf("%w: program status changed concurrently", domain.ErrInvalidStateTransition)
		}
		if *input.Status == models.ProgramStatusHidden {
			if err := checkNoBlockingApplications(ctx, tx, id); err != nil {
				return nil, nil, err
			}
		}
	}
	// The prerequisite changes were diffed against ExpectedTaskTemplates; they apply only while the
	// row still holds them, or a concurrent edit would leave tasks no template accounts for.
	if len(input.TaskTemplates) > 0 {
		var unchanged bool
		if err := tx.QueryRow(ctx, `SELECT task_templates IS NOT DISTINCT FROM $2::jsonb FROM programs WHERE id = $1 FOR UPDATE`,
			id, nilIfEmpty(input.ExpectedTaskTemplates)).Scan(&unchanged); errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, domain.ErrProgramNotFound
		} else if err != nil {
			return nil, nil, fmt.Errorf("lock program for task template change: %w", err)
		} else if !unchanged {
			return nil, nil, fmt.Errorf("%w: program task templates changed concurrently", domain.ErrConflict)
		}
	}
	// lfid records the program's creator, which legacy prerequisite clones are recognized by
	// (clonedFromTemplate), so it can be set while empty but never changed. The service has
	// already normalized it to the stored value; this re-check under the lock stops a concurrent
	// update from setting it first.
	if input.LFID != nil {
		var current *string
		if err := tx.QueryRow(ctx, `SELECT lfid FROM programs WHERE id = $1 FOR UPDATE`, id).Scan(&current); errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, domain.ErrProgramNotFound
		} else if err != nil {
			return nil, nil, fmt.Errorf("lock program for lfid change: %w", err)
		} else if current != nil && *current != "" && *current != *input.LFID {
			return nil, nil, fmt.Errorf("%w: lfid records the program's creator and cannot be changed once set", domain.ErrInvalidInput)
		}
	}

	const q = `
		UPDATE programs SET
			name                = COALESCE($2,  name),
			slug                = COALESCE($3,  slug),
			status              = COALESCE($4,  status),
			is_paid             = COALESCE($5,  is_paid),
			description         = COALESCE($6,  description),
			logo_url            = COALESCE($7,  logo_url),
			website_url         = COALESCE($8,  website_url),
			repo_link           = COALESCE($9,  repo_link),
			code_of_conduct     = COALESCE($10, code_of_conduct),
			industry            = COALESCE($11, industry),
			color               = COALESCE($12, color),
			lfid                = COALESCE($13, lfid),
			cii_project_id      = COALESCE($14, cii_project_id),
			accept_applications = COALESCE($15, accept_applications),
			terms_and_conditions= COALESCE($16, terms_and_conditions),
			discover_sort_rank  = COALESCE($17, discover_sort_rank),
			task_templates      = COALESCE($18, task_templates),
			accept_mentor_requests = COALESCE($19, accept_mentor_requests)
		WHERE id = $1
		RETURNING id`

	var statusVal *string
	if input.Status != nil {
		s := string(*input.Status)
		statusVal = &s
	}

	var updatedID string
	err = tx.QueryRow(ctx, q,
		id, input.Name, input.Slug, statusVal, input.IsPaid,
		input.Description, input.LogoURL, input.WebsiteURL, input.RepoLink,
		input.CodeOfConduct, input.Industry, input.Color, input.LFID, input.CIIProjectID,
		input.AcceptApplications, input.TermsAndConditions, input.DiscoverSortRank,
		nilIfEmpty(input.TaskTemplates), input.AcceptMentorRequests,
	).Scan(&updatedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, domain.ErrProgramNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("update program: %w", err)
	}
	if input.ProjectUID != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE programs SET lf_project_uid = $2, lf_project_slug = $3, lf_project_name = $4, lf_project_logo_url = $5
			WHERE id = $1`, updatedID, input.ProjectUID, input.ProjectSlug, input.ProjectName, input.ProjectLogoURL); err != nil {
			return nil, nil, fmt.Errorf("update program project: %w", err)
		}
	}
	if input.Skills != nil {
		if err := replaceProgramSkills(ctx, tx, updatedID, input.Skills); err != nil {
			return nil, nil, err
		}
	}
	// The UPDATE above holds the program row lock that replaceOpenTerms requires.
	if input.Terms != nil {
		if err := replaceOpenTerms(ctx, tx, updatedID, input.Terms); err != nil {
			return nil, nil, err
		}
	}

	flagged, err := applyPrerequisiteChanges(ctx, tx, updatedID, changes)
	if err != nil {
		return nil, nil, err
	}

	p, err := scanProgram(tx.QueryRow(ctx, `SELECT`+programSelectCols+programsWithFundingFrom+` WHERE programs.id = $1`, updatedID))
	if err != nil {
		return nil, nil, fmt.Errorf("reload updated program: %w", err)
	}
	if err := enqueueObjectMarker(ctx, tx, "mentorship_program", updatedID, updateAccessOperation); err != nil {
		return nil, nil, err
	}
	if err := enqueueProgramIndex(ctx, tx, r.audit, p, "updated"); err != nil {
		return nil, nil, err
	}
	after, err := loadProgramAuditState(ctx, tx, r.audit, updatedID)
	if err != nil {
		return nil, nil, err
	}
	if err := recordProgramChange(ctx, tx, r.audit, audit.ActionUpdated, before, after); err != nil {
		return nil, nil, err
	}
	if input.Terms != nil {
		termsAfter, err := termIDsOfProgram(ctx, tx, r.audit, updatedID)
		if err != nil {
			return nil, nil, err
		}
		if err := recordTermDiff(ctx, tx, r.audit, termsBefore, termsAfter); err != nil {
			return nil, nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, fmt.Errorf("commit update program transaction: %w", err)
	}
	return p, flagged, nil
}

// Delete removes the program with the given ID.
func (r *ProgramRepository) Delete(ctx context.Context, id string) error {
	if err := r.audit.Gate(); err != nil {
		return err
	}
	ctx, span := programTracer.Start(ctx, "db.programs.Delete")
	defer span.End()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin delete program transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var logoURL *string
	if err := tx.QueryRow(ctx, `SELECT logo_url FROM programs WHERE id = $1 FOR UPDATE`, id).Scan(&logoURL); errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrProgramNotFound
	} else if err != nil {
		return fmt.Errorf("lock program before delete: %w", err)
	}
	if err := lockProgramDescendants(ctx, tx, id); err != nil {
		return err
	}
	// The cascade removes the terms with the program, so their states are read before the DELETE.
	programBefore, err := loadProgramAuditState(ctx, tx, r.audit, id)
	if err != nil {
		return err
	}
	termsBefore, err := loadProgramTermsForAudit(ctx, tx, r.audit, id)
	if err != nil {
		return err
	}
	membersBefore, err := loadProgramMembersForAudit(ctx, tx, r.audit, id)
	if err != nil {
		return err
	}
	applicationIDs, taskIDs, err := descendantIDsForProgram(ctx, tx, id)
	if err != nil {
		return err
	}
	if err := queueObjectDeletions(ctx, tx, domain.ObjectBucketLogos, logoURL); err != nil {
		return err
	}
	if err := queueTaskFileDeletions(ctx, tx, "id = ANY($1)", taskIDs); err != nil {
		return err
	}

	cmd, err := tx.Exec(ctx, `DELETE FROM programs WHERE id = $1`, id)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("delete program: %w", err)
	}
	if cmd.RowsAffected() == 0 {
		return domain.ErrProgramNotFound
	}
	for _, taskID := range taskIDs {
		if err := enqueueObjectMarker(ctx, tx, "mentorship_task", taskID, deleteAccessOperation); err != nil {
			return err
		}
		if err := enqueueIndexDelete(ctx, tx, "mentorship_task", taskID); err != nil {
			return err
		}
	}
	for _, applicationID := range applicationIDs {
		if err := enqueueObjectMarker(ctx, tx, "mentorship_application", applicationID, deleteAccessOperation); err != nil {
			return err
		}
		if err := enqueueIndexDelete(ctx, tx, "mentorship_application", applicationID); err != nil {
			return err
		}
	}
	if err := enqueueObjectMarker(ctx, tx, "mentorship_program", id, deleteAccessOperation); err != nil {
		return err
	}
	if err := enqueueProgramIndexDelete(ctx, tx, r.audit, id); err != nil {
		return err
	}
	for _, term := range termsBefore {
		if err := recordTermChange(ctx, tx, r.audit, audit.ActionDeleted, term, nil); err != nil {
			return err
		}
	}
	for _, member := range membersBefore {
		if err := recordMemberChange(ctx, tx, r.audit, audit.ActionDeleted, member, nil); err != nil {
			return err
		}
	}
	if err := recordProgramChange(ctx, tx, r.audit, audit.ActionDeleted, programBefore, nil); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit delete program transaction: %w", err)
	}
	return nil
}

const (
	updateAccessOperation = "update_access"
	deleteAccessOperation = "delete_access"
)

func enqueueObjectMarker(ctx context.Context, tx pgx.Tx, objectType, objectID, operation string) error {
	const q = `
		INSERT INTO fga_outbox (marker_kind, object_type, object_uid, desired_operation)
		VALUES ('object', $1, $2, $3)
		ON CONFLICT (object_type, object_uid) WHERE marker_kind = 'object'
		DO UPDATE SET desired_operation = EXCLUDED.desired_operation,
		              generation = fga_outbox.generation + 1,
		              state = CASE WHEN fga_outbox.state = 'in_flight' THEN 'in_flight' ELSE 'pending' END, claimed_generation = CASE WHEN fga_outbox.state = 'in_flight' THEN fga_outbox.claimed_generation ELSE NULL END, claimed_at = CASE WHEN fga_outbox.state = 'in_flight' THEN fga_outbox.claimed_at ELSE NULL END,
		              attempts = 0, next_attempt_at = NOW(), last_error = NULL,
		              updated_on = NOW()`
	if _, err := tx.Exec(ctx, q, objectType, objectID, operation); err != nil {
		return fmt.Errorf("enqueue %s FGA marker: %w", objectType, err)
	}
	return nil
}

// checkNoBlockingApplications re-checks the hide guard inside the hiding transaction, which
// holds the program row lock. Inserts lock their term and status changes lock their
// application before writing, so locking the open terms and the applications waits out any
// write in flight; one that starts later sees the program hidden.
func checkNoBlockingApplications(ctx context.Context, tx pgx.Tx, programID string) error {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM program_terms WHERE program_id = $1 AND status = 'open' FOR UPDATE`, programID); err != nil {
		return fmt.Errorf("lock open terms before hiding: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM applications a JOIN program_terms pt ON pt.id = a.program_term_id
		WHERE pt.program_id = $1 FOR UPDATE OF a`, programID); err != nil {
		return fmt.Errorf("lock applications before hiding: %w", err)
	}
	var count int
	if err := tx.QueryRow(ctx, countBlockingAppsForProgramSQL, programID, blockingApplicationStatuses).Scan(&count); err != nil {
		return fmt.Errorf("count blocking applications before hiding: %w", err)
	}
	if count > 0 {
		return fmt.Errorf("%w: program has %d active application(s) and cannot be hidden", domain.ErrStateLocked, count)
	}
	return nil
}

// lockProgramDescendants write-locks a program's terms and applications, which blocks new
// tasks under them, so the task set read for file deletion cannot grow before the delete.
func lockProgramDescendants(ctx context.Context, tx pgx.Tx, programID string) error {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM program_terms WHERE program_id = $1 FOR UPDATE`, programID); err != nil {
		return fmt.Errorf("lock program terms before delete: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM applications a JOIN program_terms pt ON pt.id = a.program_term_id
		WHERE pt.program_id = $1 FOR UPDATE OF a`, programID); err != nil {
		return fmt.Errorf("lock program applications before delete: %w", err)
	}
	return nil
}

func descendantIDsForProgram(ctx context.Context, tx pgx.Tx, programID string) (applications, tasks []string, err error) {
	rows, err := tx.Query(ctx, `
		SELECT a.id, t.id
		FROM program_terms pt
		LEFT JOIN applications a ON a.program_term_id = pt.id
		LEFT JOIN tasks t ON t.application_id = a.id
		WHERE pt.program_id = $1
		UNION
		SELECT NULL, t.id
		FROM program_terms pt
		JOIN tasks t ON t.program_term_id = pt.id
		WHERE pt.program_id = $1`, programID)
	if err != nil {
		return nil, nil, fmt.Errorf("list program descendants: %w", err)
	}
	defer rows.Close()
	seenApps := map[string]bool{}
	seenTasks := map[string]bool{}
	for rows.Next() {
		var applicationID *string
		var taskID *string
		if err := rows.Scan(&applicationID, &taskID); err != nil {
			return nil, nil, fmt.Errorf("scan program descendant: %w", err)
		}
		if applicationID != nil && !seenApps[*applicationID] {
			applications = append(applications, *applicationID)
			seenApps[*applicationID] = true
		}
		if taskID != nil && !seenTasks[*taskID] {
			tasks = append(tasks, *taskID)
			seenTasks[*taskID] = true
		}
	}
	return applications, tasks, rows.Err()
}

// ListSkills returns all skills for a program.
func (r *ProgramRepository) ListSkills(ctx context.Context, programID string) ([]*models.ProgramSkill, error) {
	ctx, span := programTracer.Start(ctx, "db.programs.ListSkills")
	defer span.End()

	rows, err := r.pool.Query(ctx,
		`SELECT id, program_id, skill, created_on, updated_on FROM program_skills WHERE program_id = $1 ORDER BY skill`,
		programID,
	)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("list skills: %w", err)
	}
	defer rows.Close()

	var skills []*models.ProgramSkill
	for rows.Next() {
		var s models.ProgramSkill
		if err := rows.Scan(&s.ID, &s.ProgramID, &s.Skill, &s.CreatedOn, &s.UpdatedOn); err != nil {
			span.RecordError(err)
			return nil, fmt.Errorf("scan skill: %w", err)
		}
		skills = append(skills, &s)
	}
	if skills == nil {
		skills = []*models.ProgramSkill{}
	}
	return skills, rows.Err()
}

// replaceProgramSkills makes skills the program's full skill set, keeping the
// rows (and IDs) of skills that already exist with the same spelling.
func replaceProgramSkills(ctx context.Context, tx pgx.Tx, programID string, skills []string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM program_skills WHERE program_id = $1 AND NOT (skill = ANY($2))`, programID, skills); err != nil {
		return fmt.Errorf("remove program skills: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO program_skills (program_id, skill)
		SELECT $1, unnest($2::text[])
		ON CONFLICT (program_id, skill) DO NOTHING`, programID, skills); err != nil {
		return fmt.Errorf("add program skills: %w", err)
	}
	return nil
}

// AddSkill inserts a new skill for a program.
func (r *ProgramRepository) AddSkill(ctx context.Context, programID string, input models.ProgramSkillCreateInput) (*models.ProgramSkill, error) {
	if err := r.audit.Gate(); err != nil {
		return nil, err
	}
	ctx, span := programTracer.Start(ctx, "db.programs.AddSkill")
	defer span.End()

	var s models.ProgramSkill
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin add skill transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	before, err := lockProgramForAudit(ctx, tx, r.audit, programID)
	if err != nil {
		return nil, err
	}
	err = tx.QueryRow(ctx,
		`INSERT INTO program_skills (program_id, skill) VALUES ($1, $2)
		 ON CONFLICT (program_id, skill) DO UPDATE SET skill = EXCLUDED.skill
		 RETURNING id, program_id, skill, created_on, updated_on`,
		programID, input.Skill,
	).Scan(&s.ID, &s.ProgramID, &s.Skill, &s.CreatedOn, &s.UpdatedOn)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("add skill: %w", err)
	}
	program, err := scanProgram(tx.QueryRow(ctx, `SELECT`+programSelectCols+programsWithFundingFrom+` WHERE programs.id = $1`, programID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reload program for index update: %w", err)
	}
	if err := enqueueProgramIndex(ctx, tx, r.audit, program, "updated"); err != nil {
		return nil, err
	}
	if err := finishProgramUpdate(ctx, tx, r.audit, programID, before); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit add skill transaction: %w", err)
	}
	return &s, nil
}

// DeleteSkill removes a skill scoped to its owning program.
func (r *ProgramRepository) DeleteSkill(ctx context.Context, programID, skillID string) error {
	if err := r.audit.Gate(); err != nil {
		return err
	}
	ctx, span := programTracer.Start(ctx, "db.programs.DeleteSkill")
	defer span.End()

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin delete skill transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	before, err := lockProgramForAudit(ctx, tx, r.audit, programID)
	if err != nil {
		return err
	}

	cmd, err := tx.Exec(ctx, `DELETE FROM program_skills WHERE id = $1 AND program_id = $2`, skillID, programID)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("delete skill: %w", err)
	}
	if cmd.RowsAffected() == 0 {
		return domain.ErrProgramNotFound
	}
	program, err := scanProgram(tx.QueryRow(ctx, `SELECT`+programSelectCols+programsWithFundingFrom+` WHERE programs.id = $1`, programID))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrProgramNotFound
	}
	if err != nil {
		return fmt.Errorf("reload program for index update: %w", err)
	}
	if err := enqueueProgramIndex(ctx, tx, r.audit, program, "updated"); err != nil {
		return err
	}
	if err := finishProgramUpdate(ctx, tx, r.audit, programID, before); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit delete skill transaction: %w", err)
	}
	return nil
}

// GetFundingStats returns funding stats for a program.
func (r *ProgramRepository) GetFundingStats(ctx context.Context, programID string) (*models.ProgramFundingStats, error) {
	ctx, span := programTracer.Start(ctx, "db.programs.GetFundingStats")
	defer span.End()

	var fs models.ProgramFundingStats
	err := r.pool.QueryRow(ctx,
		`SELECT id, program_id, amount_raised, amount_spent, created_on, updated_on FROM program_funding_stats WHERE program_id = $1`,
		programID,
	).Scan(&fs.ID, &fs.ProgramID, &fs.AmountRaised, &fs.AmountSpent, &fs.CreatedOn, &fs.UpdatedOn)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramNotFound
	}
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get funding stats: %w", err)
	}
	return &fs, nil
}

// GetFundingTotals returns the sums of amount_raised and amount_spent across all programs.
func (r *ProgramRepository) GetFundingTotals(ctx context.Context) (float64, float64, error) {
	ctx, span := programTracer.Start(ctx, "db.programs.GetFundingTotals")
	defer span.End()

	var amountRaised, amountSpent float64
	const q = `
		SELECT COALESCE(SUM(pfs.amount_raised), 0), COALESCE(SUM(pfs.amount_spent), 0)
		FROM program_funding_stats pfs
		JOIN programs p ON p.id = pfs.program_id
		WHERE p.status = 'published'`
	if err := r.pool.QueryRow(ctx, q).Scan(&amountRaised, &amountSpent); err != nil {
		span.RecordError(err)
		return 0, 0, fmt.Errorf("get funding totals: %w", err)
	}
	return amountRaised, amountSpent, nil
}

// ListFundingSyncProgramIDs returns active program IDs eligible for ledger sync.
func (r *ProgramRepository) ListFundingSyncProgramIDs(ctx context.Context) ([]string, error) {
	ctx, span := programTracer.Start(ctx, "db.programs.ListFundingSyncProgramIDs")
	defer span.End()

	const q = `
		SELECT programs.id
		FROM programs
		WHERE status NOT IN ('` + string(models.ProgramStatusArchived) + `', '` + string(models.ProgramStatusPending) + `')
		ORDER BY programs.id`

	rows, err := r.pool.Query(ctx, q)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("list funding sync program IDs: %w", err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			span.RecordError(err)
			return nil, fmt.Errorf("scan funding sync program ID: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("iterate funding sync program IDs: %w", err)
	}
	return ids, nil
}

// BulkUpsertFundingStats upserts one row per program in program_funding_stats.
func (r *ProgramRepository) BulkUpsertFundingStats(ctx context.Context, rows []models.ProgramFundingStatsUpsert) (int, error) {
	ctx, span := programTracer.Start(ctx, "db.programs.BulkUpsertFundingStats")
	defer span.End()
	span.SetAttributes(attribute.Int("db.batch_size", len(rows)))

	if len(rows) == 0 {
		return 0, nil
	}

	const q = `
		INSERT INTO program_funding_stats (program_id, amount_raised, amount_spent, updated_on)
		VALUES ($1, ($2::numeric / 100.0), ($3::numeric / 100.0), NOW())
		ON CONFLICT (program_id) DO UPDATE
		SET amount_raised = EXCLUDED.amount_raised,
		    amount_spent  = EXCLUDED.amount_spent,
		    updated_on    = NOW()`

	batch := &pgx.Batch{}
	for i := range rows {
		batch.Queue(q, rows[i].ProgramID, rows[i].AmountRaisedCents, rows[i].AmountSpentCents)
	}

	br := r.pool.SendBatch(ctx, batch)
	defer func() { _ = br.Close() }()

	for i := range rows {
		if _, err := br.Exec(); err != nil {
			span.RecordError(err)
			return i, fmt.Errorf("upsert program_funding_stats[%d] %s: %w", i, rows[i].ProgramID, err)
		}
	}

	// Close reports batch-level failures that the per-row Exec calls do not, so
	// it is checked here rather than left to the deferred call above.
	if err := br.Close(); err != nil {
		span.RecordError(err)
		return 0, fmt.Errorf("close program_funding_stats batch: %w", err)
	}

	return len(rows), nil
}

// ProgramProjectMetadata is a program's stored copy of its LF project's slug, name and logo.
type ProgramProjectMetadata struct {
	ProgramID  string
	ProjectUID string
	Slug       *string
	Name       *string
	LogoURL    *string
}

// ListProgramProjectMetadata returns every program that has an LF project, with the project
// slug, name and logo it stores, ordered by project UID. It serves the program-project-sync
// command and is not part of the domain repository interface.
func (r *ProgramRepository) ListProgramProjectMetadata(ctx context.Context) ([]ProgramProjectMetadata, error) {
	ctx, span := programTracer.Start(ctx, "db.programs.ListProgramProjectMetadata")
	defer span.End()

	rows, err := r.pool.Query(ctx, `
		SELECT id, lf_project_uid, lf_project_slug, lf_project_name, lf_project_logo_url
		FROM programs
		WHERE lf_project_uid IS NOT NULL AND lf_project_uid <> ''
		ORDER BY lf_project_uid, id`)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("list program project metadata: %w", err)
	}
	defer rows.Close()

	var programs []ProgramProjectMetadata
	for rows.Next() {
		var p ProgramProjectMetadata
		if err := rows.Scan(&p.ProgramID, &p.ProjectUID, &p.Slug, &p.Name, &p.LogoURL); err != nil {
			span.RecordError(err)
			return nil, fmt.Errorf("scan program project metadata: %w", err)
		}
		programs = append(programs, p)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("iterate program project metadata: %w", err)
	}
	return programs, nil
}

// SyncProjectMetadata stores project's slug, name and logo on every program of the LF project
// whose stored values differ, and queues those programs for re-indexing in the same transaction.
// It returns the IDs of the programs it changed. The difference is checked by the UPDATE itself,
// so a program moved to another project since it was read is left alone. It serves the
// program-project-sync command and is not part of the domain repository interface.
func (r *ProgramRepository) SyncProjectMetadata(ctx context.Context, projectUID string, project models.ProjectMetadata) ([]string, error) {
	ctx, span := programTracer.Start(ctx, "db.programs.SyncProjectMetadata")
	defer span.End()
	span.SetAttributes(attribute.String("db.project_uid", projectUID))

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("begin sync project metadata transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `
		UPDATE programs SET lf_project_slug = $2, lf_project_name = $3, lf_project_logo_url = $4
		WHERE lf_project_uid = $1
			AND (lf_project_slug, lf_project_name, lf_project_logo_url) IS DISTINCT FROM ($2::text, $3::text, $4::text)
		RETURNING id`, projectUID, project.Slug, project.Name, project.LogoURL)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("update program project metadata: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("update program project metadata: %w", err)
	}
	for _, id := range ids {
		if err := enqueueProgramIndexByID(ctx, tx, r.audit, id); err != nil {
			span.RecordError(err)
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("commit sync project metadata transaction: %w", err)
	}
	return ids, nil
}
