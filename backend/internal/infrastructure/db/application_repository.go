// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
)

var applicationTracer = otel.Tracer("applications-db")

// ApplicationRepository implements domain.ApplicationRepository against PostgreSQL.
type ApplicationRepository struct {
	pool  *pgxpool.Pool
	audit *AuditCapture
}

// SetAuditCapture turns on audit capture for this repository's writes; nil keeps it off.
func (r *ApplicationRepository) SetAuditCapture(c *AuditCapture) {
	r.audit = c
}

// NewApplicationRepository creates a new ApplicationRepository.
func NewApplicationRepository(pool *pgxpool.Pool) *ApplicationRepository {
	return &ApplicationRepository{pool: pool}
}

const applicationCols = `
	id, program_term_id, user_id, role, status, tasks_submitted, attendance_type,
	evaluation, reviewer_note, created_on, updated_on`

func scanApplication(row pgx.Row) (*models.Application, error) {
	var a models.Application
	err := row.Scan(
		&a.ID, &a.ProgramTermID, &a.UserID, &a.Role, &a.Status, &a.TasksSubmitted, &a.AttendanceType,
		&a.Evaluation, &a.ReviewerNote, &a.CreatedOn, &a.UpdatedOn,
	)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// GetByID returns the application with the given UUID or ErrApplicationNotFound.
func (r *ApplicationRepository) GetByID(ctx context.Context, id string) (*models.Application, error) {
	ctx, span := applicationTracer.Start(ctx, "db.applications.GetByID")
	defer span.End()
	span.SetAttributes(attribute.String("db.application_id", id))

	q := `SELECT ` + applicationCols + ` FROM applications WHERE id = $1`
	a, err := scanApplication(r.pool.QueryRow(ctx, q, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrApplicationNotFound
	}
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get application by id: %w", err)
	}
	return a, nil
}

// ListByProgramTerm returns paginated applications for a program term.
func (r *ApplicationRepository) ListByProgramTerm(ctx context.Context, programTermID string, filter models.ApplicationFilter) ([]*models.Application, *models.PaginationMeta, error) {
	ctx, span := applicationTracer.Start(ctx, "db.applications.ListByProgramTerm")
	defer span.End()
	span.SetAttributes(attribute.String("db.program_term_id", programTermID))

	limit := filter.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	args := []any{programTermID}
	where := ` WHERE program_term_id = $1`
	if filter.Status != "" {
		args = append(args, filter.Status)
		where += fmt.Sprintf(` AND status = $%d`, len(args))
	}
	if filter.Role != "" {
		args = append(args, filter.Role)
		where += fmt.Sprintf(` AND role = $%d`, len(args))
	}
	if filter.UserID != "" {
		args = append(args, filter.UserID)
		where += fmt.Sprintf(` AND user_id = $%d`, len(args))
	}
	if filter.TasksSubmitted != nil {
		args = append(args, *filter.TasksSubmitted)
		where += fmt.Sprintf(` AND tasks_submitted = $%d`, len(args))
	}

	var total int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM applications a`+where, args...).Scan(&total); err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("count applications: %w", err)
	}

	args = append(args, limit, offset)
	listQ := `SELECT ` + applicationCols + ` FROM applications` + where +
		fmt.Sprintf(` ORDER BY created_on DESC LIMIT $%d OFFSET $%d`, len(args)-1, len(args))

	rows, err := r.pool.Query(ctx, listQ, args...)
	if err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("list applications: %w", err)
	}
	defer rows.Close()

	var apps []*models.Application
	for rows.Next() {
		a, err := scanApplication(rows)
		if err != nil {
			span.RecordError(err)
			return nil, nil, fmt.Errorf("scan application: %w", err)
		}
		apps = append(apps, a)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("rows error: %w", err)
	}
	if apps == nil {
		apps = []*models.Application{}
	}
	return apps, &models.PaginationMeta{Total: total, Limit: limit, Offset: offset}, nil
}

// prerequisitesDone holds for an application with no prerequisite task outstanding: every one is
// submitted or complete, or it has none. It splits pending into the applicants list's applied and
// tasks_submitted. It reads the tasks, not applications.tasks_submitted: that flag records the first
// full submission and stays set when a reviewer resets a task to incomplete.
const prerequisitesDone = `(NOT EXISTS (SELECT 1 FROM tasks t
	WHERE t.application_id = a.id AND t.category = 'prerequisite' AND t.status NOT IN ('submitted', 'complete')))`

// applicantEmail is the account's email, else the one on the mentee profile joined as up: a
// sign-in without an email claim leaves the account's NULL.
const applicantEmail = `COALESCE(NULLIF(u.email, ''), NULLIF(up.email, ''))`

func (r *ApplicationRepository) ListByProgram(ctx context.Context, programID string, filter models.ProgramApplicationFilter) ([]*models.ProgramApplicationRow, *models.PaginationMeta, error) {
	limit, offset := filter.Limit, filter.Offset
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	if offset < 0 {
		offset = 0
	}
	args := []any{programID}
	// Withdrawn applications kept beside a reapplication are history, not separate applicants: list
	// one application per (term, user) — the live one, else the newest withdrawn — matching
	// GetManagementSummary's counts. Equal created_on values break the tie on id.
	where := ` WHERE pt.program_id = $1 AND a.role = 'mentee' AND p.status NOT IN ` + sqlUnreviewedProgramStatuses + `
		AND NOT (a.status = 'withdrawn' AND EXISTS (SELECT 1 FROM applications other
			WHERE other.program_term_id = a.program_term_id AND other.user_id = a.user_id
			AND other.role = a.role AND other.id <> a.id
			AND (other.status <> 'withdrawn'
				OR (other.created_on, other.id) > (a.created_on, a.id))))`
	switch filter.Type {
	case models.ProgramApplicationTypeCurrent:
		where += ` AND pt.status = 'open'`
	case models.ProgramApplicationTypePast:
		where += ` AND pt.status = 'closed'`
	}
	switch filter.Status {
	case "":
	case models.ProgramApplicationStatusApplied:
		where += ` AND a.status = 'pending' AND NOT ` + prerequisitesDone
	case models.ProgramApplicationStatusTasksSubmitted:
		where += ` AND a.status = 'pending' AND ` + prerequisitesDone
	default:
		args = append(args, filter.Status)
		where += fmt.Sprintf(` AND a.status = $%d`, len(args))
	}
	if filter.TermID != "" {
		args = append(args, filter.TermID)
		where += fmt.Sprintf(` AND pt.id = $%d`, len(args))
	}
	if filter.Search != "" {
		args = append(args, containsPattern(filter.Search))
		where += fmt.Sprintf(` AND (`+sqlUserDisplayName+` ILIKE $%d OR `+applicantEmail+` ILIKE $%d)`, len(args), len(args))
	}
	// Furthest-along applicants first; pending splits on prerequisitesDone as the status filter does.
	const orderBy = ` ORDER BY CASE
		WHEN a.status = 'graduated' THEN 1
		WHEN a.status = 'accepted' THEN 2
		WHEN a.status = 'pending' AND ` + prerequisitesDone + ` THEN 3
		WHEN a.status = 'pending' THEN 4
		WHEN a.status = 'declined' THEN 5
		ELSE 6 END, a.created_on DESC, a.id DESC`
	const from = ` FROM applications a JOIN program_terms pt ON pt.id = a.program_term_id JOIN programs p ON p.id = pt.program_id JOIN users u ON u.id = a.user_id
		LEFT JOIN user_profiles up ON up.user_id = a.user_id AND up.profile_type = 'mentee'`
	var total int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*)`+from+where, args...).Scan(&total); err != nil {
		return nil, nil, fmt.Errorf("count program applications: %w", err)
	}
	args = append(args, limit, offset)
	// other_applications lists the applicant's mentee applications in other programs that a reviewer should weigh:
	// open or accepted ones, and finished mentorships, graduated or ended without graduating (Dropped out and Removed
	// also stop the applicant applying again). Declined and withdrawn ones are left out.
	q := `SELECT a.user_id, a.id, ` + sqlUserDisplayName + `, ` + applicantEmail + `, NULLIF(u.lfid, ''), COALESCE(NULLIF(up.logo_url, ''), u.avatar_url), a.status, pt.id, pt.name, pt.status, pt.start_date_time, pt.end_date_time, pt.application_start_date, pt.application_end_date,
		(SELECT COUNT(*) FROM tasks t WHERE t.application_id = a.id),
		(SELECT COUNT(*) FROM tasks t WHERE t.application_id = a.id AND t.status IN ('submitted', 'complete')),
		a.reviewer_note, a.created_on, a.updated_on,
		COALESCE((SELECT jsonb_agg(jsonb_build_object('program_id', op.id, 'program_name', op.name, 'status', oa.status))
			FROM applications oa JOIN program_terms ot ON ot.id = oa.program_term_id JOIN programs op ON op.id = ot.program_id
			WHERE oa.user_id = a.user_id AND op.id <> pt.program_id AND oa.role = 'mentee'
			  AND oa.status IN ('pending', 'accepted', 'graduated', 'dropped_out', 'removed', 'admin_withdrawn')), '[]'::jsonb)` + from + where + orderBy + fmt.Sprintf(` LIMIT $%d OFFSET $%d`, len(args)-1, len(args))
	rows, err := r.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("list program applications: %w", err)
	}
	defer rows.Close()
	result := make([]*models.ProgramApplicationRow, 0)
	for rows.Next() {
		var row models.ProgramApplicationRow
		if err := rows.Scan(&row.UserID, &row.ApplicationID, &row.Name, &row.Email, &row.LFID, &row.AvatarURL, &row.Status, &row.Term.ID, &row.Term.Name, &row.Term.Status, &row.Term.StartDate, &row.Term.EndDate, &row.Term.ApplicationStartDate, &row.Term.ApplicationEndDate, &row.TasksTotal, &row.TasksSubmitted, &row.Note, &row.CreatedOn, &row.UpdatedOn, &row.OtherApplications); err != nil {
			return nil, nil, fmt.Errorf("scan program application: %w", err)
		}
		result = append(result, &row)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("program application rows: %w", err)
	}
	return result, &models.PaginationMeta{Total: total, Limit: limit, Offset: offset}, nil
}

// ListByUser returns paginated applications for a specific user.
func (r *ApplicationRepository) ListByUser(ctx context.Context, userID string, filter models.ApplicationFilter) ([]*models.Application, *models.PaginationMeta, error) {
	ctx, span := applicationTracer.Start(ctx, "db.applications.ListByUser")
	defer span.End()
	span.SetAttributes(attribute.String("db.user_id", userID))

	limit := filter.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	args := []any{userID}
	where := ` WHERE a.user_id = $1`
	if filter.Status != "" {
		args = append(args, filter.Status)
		where += fmt.Sprintf(` AND a.status = $%d`, len(args))
	}
	if filter.Role != "" {
		args = append(args, filter.Role)
		where += fmt.Sprintf(` AND a.role = $%d`, len(args))
	}

	var total int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM applications a`+where, args...).Scan(&total); err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("count user applications: %w", err)
	}

	args = append(args, limit, offset)
	listQ := `SELECT a.id, a.program_term_id, a.user_id, a.role, a.status, a.tasks_submitted, a.attendance_type,
		a.evaluation, a.reviewer_note, a.created_on, a.updated_on,
		p.id, p.name, p.slug, p.logo_url, p.lf_project_name, p.is_paid, pt.id, pt.name, pt.status, pt.start_date_time, pt.end_date_time, pt.application_start_date, pt.application_end_date
		FROM applications a JOIN program_terms pt ON pt.id = a.program_term_id JOIN programs p ON p.id = pt.program_id` + where +
		fmt.Sprintf(` ORDER BY a.created_on DESC LIMIT $%d OFFSET $%d`, len(args)-1, len(args))

	rows, err := r.pool.Query(ctx, listQ, args...)
	if err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("list user applications: %w", err)
	}
	defer rows.Close()

	var apps []*models.Application
	for rows.Next() {
		var a models.Application
		var program models.ApplicationProgram
		var term models.ApplicationTerm
		err := rows.Scan(&a.ID, &a.ProgramTermID, &a.UserID, &a.Role, &a.Status, &a.TasksSubmitted, &a.AttendanceType,
			&a.Evaluation, &a.ReviewerNote, &a.CreatedOn, &a.UpdatedOn,
			&program.ID, &program.Name, &program.Slug, &program.LogoURL, &program.ProjectName, &program.IsPaid,
			&term.ID, &term.Name, &term.Status, &term.StartDate, &term.EndDate, &term.ApplicationStartDate, &term.ApplicationEndDate)
		if err != nil {
			span.RecordError(err)
			return nil, nil, fmt.Errorf("scan application: %w", err)
		}
		a.Program, a.Term = &program, &term
		apps = append(apps, &a)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("rows error: %w", err)
	}
	if apps == nil {
		apps = []*models.Application{}
	}
	return apps, &models.PaginationMeta{Total: total, Limit: limit, Offset: offset}, nil
}

// Create inserts a new application and returns the persisted record.
func (r *ApplicationRepository) Create(ctx context.Context, programTermID string, input models.ApplicationCreateInput) (*models.Application, error) {
	return r.CreateWithTasks(ctx, programTermID, input, nil)
}

func (r *ApplicationRepository) CreateWithTasks(ctx context.Context, programTermID string, input models.ApplicationCreateInput, tasks []models.TaskCreateInput) (*models.Application, error) {
	ctx, span := applicationTracer.Start(ctx, "db.applications.Create")
	defer span.End()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin create application transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	term, err := scanProgramTerm(tx.QueryRow(ctx, `SELECT`+programTermCols+` FROM program_terms WHERE id = $1 FOR UPDATE`, programTermID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramTermNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("lock program term for application create: %w", err)
	}
	if err := checkCanApply(ctx, tx, term, input); err != nil {
		return nil, err
	}

	a, err := insertApplicationWithTasks(ctx, tx, r.audit, term, input, tasks)
	if err != nil {
		span.RecordError(err)
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit create application transaction: %w", err)
	}
	return a, nil
}

func (r *ApplicationRepository) Reapply(ctx context.Context, oldID, programTermID string, input models.ApplicationCreateInput) (*models.Application, error) {
	return r.ReapplyWithTasks(ctx, oldID, programTermID, input, nil)
}

// ReapplyWithTasks creates a new application alongside a withdrawn one. The withdrawn application
// is left untouched — its reviewer note, evaluation, and tasks stay on it as history — because
// reapplying is an applicant-driven action, and the applicant holds no relation that permits
// writing (or even reading) reviewer-owned data. Deleting or rewriting the old row here would let
// the applicant erase it. Coexistence is allowed by uq_applications_active (migration 001), which
// keeps one non-withdrawn application per (term, user, role) and any number of withdrawn ones.
func (r *ApplicationRepository) ReapplyWithTasks(ctx context.Context, oldID, programTermID string, input models.ApplicationCreateInput, tasks []models.TaskCreateInput) (*models.Application, error) {
	ctx, span := applicationTracer.Start(ctx, "db.applications.Reapply")
	defer span.End()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin reapply transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	term, err := scanProgramTerm(tx.QueryRow(ctx, `SELECT`+programTermCols+` FROM program_terms WHERE id = $1 FOR UPDATE`, programTermID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramTermNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("lock program term for reapply: %w", err)
	}
	if err := checkCanApply(ctx, tx, term, input); err != nil {
		return nil, err
	}
	// Re-check under lock that the application being reapplied from is still withdrawn in this
	// term; the service validated it before the transaction began.
	var status models.ApplicationStatus
	if err := tx.QueryRow(ctx, `SELECT status FROM applications WHERE id = $1 AND program_term_id = $2 FOR UPDATE`, oldID, programTermID).Scan(&status); errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrApplicationNotFound
	} else if err != nil {
		return nil, fmt.Errorf("lock withdrawn application for reapply: %w", err)
	}
	if status != models.ApplicationStatusWithdrawn {
		return nil, fmt.Errorf("%w: only a withdrawn application can be reapplied (status: %s)", domain.ErrConflict, status)
	}
	// Re-check the reapplication limit: the service counted before the transaction began. Locking
	// every application the user holds for this term and role also makes a concurrent withdrawal
	// wait, so it cannot clear uq_applications_active between this check and the insert.
	rows, err := tx.Query(ctx, `SELECT status FROM applications WHERE program_term_id = $1 AND user_id = $2 AND role = $3 FOR UPDATE`, programTermID, input.UserID, input.Role)
	if err != nil {
		return nil, fmt.Errorf("lock applications for reapply: %w", err)
	}
	statuses, err := pgx.CollectRows(rows, pgx.RowTo[models.ApplicationStatus])
	if err != nil {
		return nil, fmt.Errorf("lock applications for reapply: %w", err)
	}
	withdrawn := 0
	for _, s := range statuses {
		if s == models.ApplicationStatusWithdrawn {
			withdrawn++
		}
	}
	if withdrawn >= models.MaxWithdrawnApplicationsPerTerm {
		return nil, fmt.Errorf("%w: reapplication limit reached: you have withdrawn %d applications for this term and cannot apply to it again", domain.ErrIneligible, withdrawn)
	}
	// A concurrent reapply that already created the active application fails this insert on
	// uq_applications_active, which the handler maps to 409.
	a, err := insertApplicationWithTasks(ctx, tx, r.audit, term, input, tasks)
	if err != nil {
		span.RecordError(err)
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit reapply transaction: %w", err)
	}
	return a, nil
}

// checkCanApply re-checks, under the caller's term lock, what the service checked before the
// transaction began: the term takes applications now, its program is published, and a mentee
// applicant holds no accepted, graduated, dropped-out or removed mentee application and is under
// the pending limit.
func checkCanApply(ctx context.Context, tx pgx.Tx, term *models.ProgramTerm, input models.ApplicationCreateInput) error {
	if !term.AcceptsApplications(time.Now()) {
		return fmt.Errorf("%w: applications are not open for this term", domain.ErrIneligible)
	}
	if err := checkProgramPublished(ctx, tx, term.ID); err != nil {
		return err
	}
	if input.Role == models.ApplicationRoleMentee {
		if err := checkMenteeAvailable(ctx, tx, input.UserID, input.ID, true); err != nil {
			return err
		}
		return checkPendingMenteeApplicationLimit(ctx, tx, input.UserID)
	}
	return nil
}

// checkPendingMenteeApplicationLimit refuses once the user has MaxPendingMenteeApplications mentee
// applications pending in open terms. Legacy jobspring counted pending and accepted rows in open
// terms; an accepted one already refuses the apply in checkMenteeAvailable, so only pending ones
// are counted here. The caller must hold the per-mentee lock that checkMenteeAvailable takes, so
// concurrent applications to different terms cannot both pass.
func checkPendingMenteeApplicationLimit(ctx context.Context, tx pgx.Tx, userID string) error {
	var pending int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM applications a
		JOIN program_terms pt ON pt.id = a.program_term_id
		WHERE a.user_id = $1 AND a.role = $2 AND a.status = $3 AND pt.status = $4`,
		userID, models.ApplicationRoleMentee, models.ApplicationStatusPending, models.ProgramTermStatusOpen).Scan(&pending); err != nil {
		return fmt.Errorf("count pending mentee applications: %w", err)
	}
	if pending >= models.MaxPendingMenteeApplications {
		return fmt.Errorf("%w: you already have %d applications under review; withdraw one before applying again", domain.ErrIneligible, pending)
	}
	return nil
}

// reapplyBlockingStatuses are the mentee application statuses that stop the mentee from applying to
// any other mentorship: they graduated, dropped out, or were removed. A mentee withdrawn by an admin
// or declined can apply again.
var reapplyBlockingStatuses = []string{
	string(models.ApplicationStatusGraduated),
	string(models.ApplicationStatusDroppedOut),
	string(models.ApplicationStatusRemoved),
}

// checkMenteeAvailable refuses while the user holds another mentee application, other than
// excludeID, that is accepted, whether or not its term has ended: the mentee stays blocked until a
// Program Admin resolves it. With refuseEnded it also refuses once the user has graduated from,
// dropped out of, or been removed from any mentorship. Legacy jobspring applies both on apply
// (ProgramApply) and only the first on accept. It first takes a transaction lock on the user: two
// acceptances of the same mentee in different terms lock different term rows, so only this lock
// serializes them.
func checkMenteeAvailable(ctx context.Context, tx pgx.Tx, userID, excludeID string, refuseEnded bool) error {
	if err := lockMentee(ctx, tx, userID); err != nil {
		return err
	}
	var status models.ApplicationStatus
	err := tx.QueryRow(ctx, `
		SELECT a.status FROM applications a
		WHERE a.user_id = $1 AND a.role = $2 AND a.id <> $3
		  AND (a.status = $4 OR (a.status = ANY($5) AND $6))
		ORDER BY a.status = $4 DESC, a.status = $7 DESC LIMIT 1`,
		userID, models.ApplicationRoleMentee, excludeID, models.ApplicationStatusAccepted, reapplyBlockingStatuses, refuseEnded,
		models.ApplicationStatusGraduated).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check mentee enrollment: %w", err)
	}
	switch status {
	case models.ApplicationStatusAccepted:
		return fmt.Errorf("%w: the mentee already holds an accepted mentorship", domain.ErrIneligible)
	case models.ApplicationStatusGraduated:
		return fmt.Errorf("%w: the mentee has already graduated from a mentorship", domain.ErrIneligible)
	case models.ApplicationStatusDroppedOut:
		return fmt.Errorf("%w: the mentee dropped out of an earlier mentorship", domain.ErrIneligible)
	default:
		return fmt.Errorf("%w: the mentee was removed from an earlier mentorship", domain.ErrIneligible)
	}
}

// lockMentee takes the per-mentee transaction lock that serializes the enrollment and pending-limit
// checks of one user's applications across terms.
func lockMentee(ctx context.Context, tx pgx.Tx, userID string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('mentorship_mentee:' || $1::text, 0))`, userID); err != nil {
		return fmt.Errorf("lock mentee for enrollment check: %w", err)
	}
	return nil
}

// checkProgramPublished refuses a new application unless the program is published. The caller
// must hold the term lock, which a concurrent hide waits on, so the status read here is the
// committed one.
func checkProgramPublished(ctx context.Context, tx pgx.Tx, programTermID string) error {
	var status models.ProgramStatus
	if err := tx.QueryRow(ctx, `SELECT p.status FROM programs p JOIN program_terms pt ON pt.program_id = p.id WHERE pt.id = $1`, programTermID).Scan(&status); err != nil {
		return fmt.Errorf("check program status for application: %w", err)
	}
	if status != models.ProgramStatusPublished {
		return fmt.Errorf("%w: applications are not open for this program", domain.ErrIneligible)
	}
	return nil
}

// checkApplicationProgramNotHidden refuses moving an application into a status that blocks
// hiding while its program is hidden. It locks the application row first, which a concurrent
// hide also locks, so the program status read afterwards is the committed one.
func checkApplicationProgramNotHidden(ctx context.Context, tx pgx.Tx, applicationID string) error {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM applications WHERE id = $1 FOR UPDATE`, applicationID); err != nil {
		return fmt.Errorf("lock application for status change: %w", err)
	}
	var status models.ProgramStatus
	if err := tx.QueryRow(ctx, `
		SELECT p.status FROM applications a
		JOIN program_terms pt ON pt.id = a.program_term_id
		JOIN programs p ON p.id = pt.program_id
		WHERE a.id = $1`, applicationID).Scan(&status); errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrApplicationNotFound
	} else if err != nil {
		return fmt.Errorf("check program status for application status change: %w", err)
	}
	if status == models.ProgramStatusHidden {
		return fmt.Errorf("%w: the program is hidden", domain.ErrIneligible)
	}
	return nil
}

// insertApplicationWithTasks inserts a pending application with its prerequisite tasks and queues
// its access, search, and parent program refreshes, all inside the caller's transaction.
func insertApplicationWithTasks(ctx context.Context, tx pgx.Tx, capture *AuditCapture, term *models.ProgramTerm, input models.ApplicationCreateInput, tasks []models.TaskCreateInput) (*models.Application, error) {
	const q = `
		INSERT INTO applications (id, program_term_id, user_id, role, status, attendance_type)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING ` + applicationCols

	a, err := scanApplication(tx.QueryRow(ctx, q,
		input.ID, term.ID, input.UserID, input.Role, input.Status, input.AttendanceType,
	))
	if err != nil {
		return nil, fmt.Errorf("create application: %w", err)
	}
	if err := enqueueApplicationMarker(ctx, tx, a, "update_access"); err != nil {
		return nil, err
	}
	if err := enqueueApplicationIndex(ctx, tx, a, "created"); err != nil {
		return nil, err
	}
	if err := enqueueProgramIndexByID(ctx, tx, capture, term.ProgramID); err != nil {
		return nil, err
	}
	if err := insertApplicationTasks(ctx, tx, a, tasks); err != nil {
		return nil, err
	}
	return a, nil
}

func insertApplicationTasks(ctx context.Context, tx pgx.Tx, application *models.Application, tasks []models.TaskCreateInput) error {
	for _, task := range tasks {
		created, err := scanTask(tx.QueryRow(ctx, `
			INSERT INTO tasks (id, application_id, program_term_id, assignee_id, owner_id, name, description, category, status, custom, submit_file, due_date, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			RETURNING `+taskCols,
			task.ID, application.ID, task.ProgramTermID, task.AssigneeID, task.OwnerID, task.Name, task.Description,
			task.Category, task.Status, task.Custom, task.SubmitFile, task.DueDate, task.CreatedBy))
		if err != nil {
			name := ""
			if task.Name != nil {
				name = *task.Name
			}
			return fmt.Errorf("create prerequisite task %q: %w", name, err)
		}
		if err := enqueueTaskMarker(ctx, tx, created, "update_access"); err != nil {
			name := ""
			if created.Name != nil {
				name = *created.Name
			}
			return fmt.Errorf("enqueue prerequisite task %q: %w", name, err)
		}
		if err := enqueueTaskIndex(ctx, tx, created, "created"); err != nil {
			name := ""
			if created.Name != nil {
				name = *created.Name
			}
			return fmt.Errorf("enqueue prerequisite task index %q: %w", name, err)
		}
	}
	return nil
}

// errApplicationStatusChanged answers a status change validated against a status the row no longer has.
var errApplicationStatusChanged = fmt.Errorf("%w: application status changed concurrently", domain.ErrInvalidStateTransition)

// Update patches an application's status fields.
func (r *ApplicationRepository) Update(ctx context.Context, id string, input models.ApplicationUpdateInput) (*models.Application, error) {
	ctx, span := applicationTracer.Start(ctx, "db.applications.Update")
	defer span.End()
	span.SetAttributes(attribute.String("db.application_id", id))
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin update application transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if input.Status != nil && *input.Status == models.ApplicationStatusAccepted {
		var (
			termStatus models.ProgramTermStatus
			role       models.ApplicationRole
			userID     string
		)
		if err := tx.QueryRow(ctx, `SELECT pt.status, a.role, a.user_id FROM applications a JOIN program_terms pt ON pt.id = a.program_term_id WHERE a.id = $1 FOR UPDATE OF pt, a`, id).Scan(&termStatus, &role, &userID); errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrApplicationNotFound
		} else if err != nil {
			return nil, fmt.Errorf("lock application term for acceptance: %w", err)
		} else if termStatus != models.ProgramTermStatusOpen {
			return nil, fmt.Errorf("%w: applications are not open for this term", domain.ErrIneligible)
		}
		if role == models.ApplicationRoleMentee {
			if err := checkMenteeAvailable(ctx, tx, userID, id, false); err != nil {
				return nil, err
			}
		}
	}
	// Re-opening a declined or withdrawn application needs an open term and no other active
	// application of the applicant's in it, and a mentee stays within the pending limit, as when
	// applying.
	var reopenProgramID string
	if input.Status != nil && *input.Status == models.ApplicationStatusPending {
		if err := tx.QueryRow(ctx, `SELECT pt.program_id FROM applications a JOIN program_terms pt ON pt.id = a.program_term_id WHERE a.id = $1`, id).Scan(&reopenProgramID); errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrApplicationNotFound
		} else if err != nil {
			return nil, fmt.Errorf("resolve application program for re-open: %w", err)
		}
		// The prerequisites added below were decoded from ExpectedTaskTemplates. Share-locking
		// the program holds off a prerequisite edit, which locks it for update, until this commits,
		// and the lock comes before the term's and the application's, the order that edit takes them in.
		if input.AddMissingPrerequisites {
			var unchanged bool
			if err := tx.QueryRow(ctx, `SELECT task_templates IS NOT DISTINCT FROM $2::jsonb FROM programs WHERE id = $1 FOR SHARE`,
				reopenProgramID, nilIfEmpty(input.ExpectedTaskTemplates)).Scan(&unchanged); err != nil {
				return nil, fmt.Errorf("lock program for re-open: %w", err)
			} else if !unchanged {
				return nil, fmt.Errorf("%w: program prerequisites changed concurrently", domain.ErrConflict)
			}
		}
		var (
			termStatus models.ProgramTermStatus
			role       models.ApplicationRole
			userID     string
			current    models.ApplicationStatus
		)
		// A stale request is answered before the checks below, which would count a concurrent
		// re-open of this application against the applicant.
		if err := tx.QueryRow(ctx, `SELECT pt.status, a.role, a.user_id, a.status FROM applications a JOIN program_terms pt ON pt.id = a.program_term_id WHERE a.id = $1 FOR UPDATE OF pt, a`, id).Scan(&termStatus, &role, &userID, &current); errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrApplicationNotFound
		} else if err != nil {
			return nil, fmt.Errorf("lock application term for re-open: %w", err)
		} else if input.ExpectedStatus != nil && current != *input.ExpectedStatus {
			return nil, errApplicationStatusChanged
		} else if termStatus != models.ProgramTermStatusOpen {
			return nil, fmt.Errorf("%w: applications are not open for this term", domain.ErrIneligible)
		}
		// uq_applications_active would refuse the write anyway; checking first answers 409 even when
		// that other application already has the mentee at the pending limit.
		var reapplied bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM applications
				WHERE program_term_id = (SELECT program_term_id FROM applications WHERE id = $1)
				  AND user_id = $2 AND role = $3 AND id <> $1 AND status <> $4)`,
			id, userID, role, models.ApplicationStatusWithdrawn).Scan(&reapplied); err != nil {
			return nil, fmt.Errorf("check other applications in the term for re-open: %w", err)
		} else if reapplied {
			return nil, fmt.Errorf("%w: the applicant holds another active application in this term", domain.ErrConflict)
		}
		if role == models.ApplicationRoleMentee {
			if err := lockMentee(ctx, tx, userID); err != nil {
				return nil, err
			}
			if err := checkPendingMenteeApplicationLimit(ctx, tx, userID); err != nil {
				return nil, err
			}
		}
	}
	if input.ExpectedStatus != nil {
		var current models.ApplicationStatus
		if err := tx.QueryRow(ctx, `SELECT status FROM applications WHERE id = $1 FOR UPDATE`, id).Scan(&current); errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrApplicationNotFound
		} else if err != nil {
			return nil, fmt.Errorf("lock application for status change: %w", err)
		} else if current != *input.ExpectedStatus {
			return nil, errApplicationStatusChanged
		}
	}
	if input.Status != nil && slices.Contains(blockingApplicationStatuses, string(*input.Status)) {
		if err := checkApplicationProgramNotHidden(ctx, tx, id); err != nil {
			return nil, err
		}
	}

	const q = `
		UPDATE applications SET
			status          = COALESCE($2, status),
			tasks_submitted = COALESCE($3, tasks_submitted),
			attendance_type = COALESCE($4, attendance_type),
			evaluation      = COALESCE($5, evaluation),
			reviewer_note   = CASE
				WHEN $7::text IS NULL THEN COALESCE($6, reviewer_note)
				WHEN COALESCE(reviewer_note, '') = '' THEN $7
				ELSE reviewer_note || E'\n\n' || $7
			END
		WHERE id = $1
		RETURNING ` + applicationCols

	// A status-change note entry ($7) is appended to the private note under the row lock, so it
	// never replaces what is there, even when the note is edited concurrently; reviewer_note ($6)
	// replaces it, as the note route does.
	a, err := scanApplication(tx.QueryRow(ctx, q,
		id, input.Status, input.TasksSubmitted, input.AttendanceType, input.Evaluation, input.ReviewerNote, input.NoteEntry,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrApplicationNotFound
	}
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("update application: %w", err)
	}
	// Added once the row holds its new status, so the tasks are cloned for a pending application.
	if input.AddMissingPrerequisites && reopenProgramID != "" && a.Role == models.ApplicationRoleMentee {
		if err := addMissingPrerequisiteTasks(ctx, tx, a, input.Prerequisites); err != nil {
			return nil, err
		}
	}
	if err := enqueueApplicationMarker(ctx, tx, a, "update_access"); err != nil {
		return nil, err
	}
	if err := enqueueApplicationIndex(ctx, tx, a, "updated"); err != nil {
		return nil, err
	}
	var programID string
	if err := tx.QueryRow(ctx, `SELECT program_id FROM program_terms WHERE id = $1`, a.ProgramTermID).Scan(&programID); err != nil {
		return nil, fmt.Errorf("resolve application program for index refresh: %w", err)
	}
	if err := enqueueProgramIndexByID(ctx, tx, r.audit, programID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit update application transaction: %w", err)
	}
	return a, nil
}

// MarkTasksSubmitted sets tasks_submitted once every prerequisite task is submitted or complete,
// and reports whether this call flipped it.
func (r *ApplicationRepository) MarkTasksSubmitted(ctx context.Context, id string) (bool, error) {
	ctx, span := applicationTracer.Start(ctx, "db.applications.MarkTasksSubmitted")
	defer span.End()
	span.SetAttributes(attribute.String("db.application_id", id))
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin mark tasks submitted transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	flipped, err := markTasksSubmitted(ctx, tx, id, false)
	if err != nil {
		span.RecordError(err)
		return false, err
	}
	if flipped {
		var programID string
		if err := tx.QueryRow(ctx, `
			SELECT pt.program_id FROM applications a JOIN program_terms pt ON pt.id = a.program_term_id
			WHERE a.id = $1`, id).Scan(&programID); err != nil {
			return false, fmt.Errorf("resolve application program for index refresh: %w", err)
		}
		if err := enqueueProgramIndexByID(ctx, tx, r.audit, programID); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit mark tasks submitted transaction: %w", err)
	}
	return flipped, nil
}

// markTasksSubmitted is MarkTasksSubmitted inside the caller's transaction. The application row
// is locked, then the prerequisite tasks, so a concurrent flip or task reset is decided against
// one consistent state. The flag gates no access, so only the application's search document is
// refreshed here; refreshing its program's is left to the caller, so a bulk caller does it once.
// An application with no prerequisite task is complete only when noneIsDone is set.
func markTasksSubmitted(ctx context.Context, tx pgx.Tx, id string, noneIsDone bool) (bool, error) {
	var submitted bool
	if err := tx.QueryRow(ctx, `SELECT tasks_submitted FROM applications WHERE id = $1 FOR UPDATE`, id).Scan(&submitted); errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("lock application for tasks submitted: %w", err)
	}
	if submitted {
		return false, nil
	}
	var total, done int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*), COUNT(*) FILTER (WHERE status IN ('submitted', 'complete'))
		FROM (SELECT status FROM tasks WHERE application_id = $1 AND category = 'prerequisite' FOR SHARE) prerequisites`,
		id).Scan(&total, &done); err != nil {
		return false, fmt.Errorf("count prerequisite tasks: %w", err)
	}
	if (total == 0 && !noneIsDone) || done < total {
		return false, nil
	}

	a, err := scanApplication(tx.QueryRow(ctx, `UPDATE applications SET tasks_submitted = true WHERE id = $1 RETURNING `+applicationCols, id))
	if err != nil {
		return false, fmt.Errorf("mark tasks submitted: %w", err)
	}
	if err := enqueueApplicationIndex(ctx, tx, a, "updated"); err != nil {
		return false, err
	}
	return true, nil
}

// Delete removes an application.
func (r *ApplicationRepository) Delete(ctx context.Context, id string) error {
	ctx, span := applicationTracer.Start(ctx, "db.applications.Delete")
	defer span.End()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin delete application transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	current, err := scanApplication(tx.QueryRow(ctx, `SELECT `+applicationCols+` FROM applications WHERE id = $1 FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrApplicationNotFound
	}
	if err != nil {
		return fmt.Errorf("load application before delete: %w", err)
	}
	var taskIDs []string
	rows, err := tx.Query(ctx, `SELECT id FROM tasks WHERE application_id = $1`, id)
	if err != nil {
		return fmt.Errorf("list application tasks before delete: %w", err)
	}
	for rows.Next() {
		var taskID string
		if err := rows.Scan(&taskID); err != nil {
			rows.Close()
			return fmt.Errorf("scan application task before delete: %w", err)
		}
		taskIDs = append(taskIDs, taskID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate application tasks before delete: %w", err)
	}
	rows.Close()
	if err := queueTaskFileDeletions(ctx, tx, "application_id = $1", id); err != nil {
		return err
	}

	cmd, err := tx.Exec(ctx, `DELETE FROM applications WHERE id = $1`, id)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("delete application: %w", err)
	}
	if cmd.RowsAffected() == 0 {
		return domain.ErrApplicationNotFound
	}
	if err := enqueueObjectDeleteMarker(ctx, tx, "mentorship_application", current.ID); err != nil {
		return err
	}
	if err := enqueueIndexDelete(ctx, tx, "mentorship_application", current.ID); err != nil {
		return err
	}
	var programID string
	if err := tx.QueryRow(ctx, `SELECT program_id FROM program_terms WHERE id = $1`, current.ProgramTermID).Scan(&programID); err != nil {
		return fmt.Errorf("resolve deleted application program for index refresh: %w", err)
	}
	if err := enqueueProgramIndexByID(ctx, tx, r.audit, programID); err != nil {
		return err
	}
	for _, taskID := range taskIDs {
		if err := enqueueObjectDeleteMarker(ctx, tx, "mentorship_task", taskID); err != nil {
			return err
		}
		if err := enqueueIndexDelete(ctx, tx, "mentorship_task", taskID); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit delete application transaction: %w", err)
	}
	return nil
}

func enqueueObjectDeleteMarker(ctx context.Context, tx pgx.Tx, objectType, objectID string) error {
	const q = `
		INSERT INTO fga_outbox (marker_kind, object_type, object_uid, desired_operation)
		VALUES ('object', $1, $2, 'delete_access')
		ON CONFLICT (object_type, object_uid) WHERE marker_kind = 'object'
		DO UPDATE SET desired_operation = EXCLUDED.desired_operation,
		              generation = fga_outbox.generation + 1,
		             state = CASE WHEN fga_outbox.state = 'in_flight' THEN 'in_flight' ELSE 'pending' END, claimed_generation = CASE WHEN fga_outbox.state = 'in_flight' THEN fga_outbox.claimed_generation ELSE NULL END, claimed_at = CASE WHEN fga_outbox.state = 'in_flight' THEN fga_outbox.claimed_at ELSE NULL END,
		              attempts = 0, next_attempt_at = NOW(), last_error = NULL,
		              updated_on = NOW()`
	if _, err := tx.Exec(ctx, q, objectType, objectID); err != nil {
		return fmt.Errorf("enqueue %s delete marker: %w", objectType, err)
	}
	return nil
}

func enqueueApplicationMarker(ctx context.Context, tx pgx.Tx, application *models.Application, operation string) error {
	var lfid string
	const lookup = `
		SELECT u.lfid
		FROM program_terms pt
		JOIN users u ON u.id = $2
		WHERE pt.id = $1`
	if err := tx.QueryRow(ctx, lookup, application.ProgramTermID, application.UserID).Scan(&lfid); err != nil {
		return fmt.Errorf("resolve application FGA parents: %w", err)
	}
	if lfid == "" {
		return fmt.Errorf("application user %s has no LFID", application.UserID)
	}
	const q = `
		INSERT INTO fga_outbox (marker_kind, object_type, object_uid, desired_operation)
		VALUES ('object', 'mentorship_application', $1, $2)
		ON CONFLICT (object_type, object_uid) WHERE marker_kind = 'object'
		DO UPDATE SET desired_operation = EXCLUDED.desired_operation,
		              generation = fga_outbox.generation + 1,
		             state = CASE WHEN fga_outbox.state = 'in_flight' THEN 'in_flight' ELSE 'pending' END, claimed_generation = CASE WHEN fga_outbox.state = 'in_flight' THEN fga_outbox.claimed_generation ELSE NULL END, claimed_at = CASE WHEN fga_outbox.state = 'in_flight' THEN fga_outbox.claimed_at ELSE NULL END,
		              attempts = 0, next_attempt_at = NOW(), last_error = NULL,
		              updated_on = NOW()`
	if _, err := tx.Exec(ctx, q, application.ID, operation); err != nil {
		return fmt.Errorf("enqueue application FGA marker: %w", err)
	}
	return nil
}

// blockingApplicationStatuses are the mentee application statuses that keep a program from being hidden.
// The statuses that end a mentorship without graduating are not public, so they do not block it.
var blockingApplicationStatuses = []string{
	string(models.ApplicationStatusPending),
	string(models.ApplicationStatusAccepted),
	string(models.ApplicationStatusGraduated),
}

// countBlockingAppsForProgramSQL counts a program's mentee applications in blockingApplicationStatuses ($2).
// A mentor application never blocks: mentors take part through the program's members.
const countBlockingAppsForProgramSQL = `
	SELECT COUNT(*) FROM applications a
	JOIN program_terms pt ON pt.id = a.program_term_id
	WHERE pt.program_id = $1
	AND a.role = 'mentee'
	AND a.status = ANY($2)`

// CountBlockingAppsForProgram returns mentee applications in a non-terminal state across all terms of a program.
func (r *ApplicationRepository) CountBlockingAppsForProgram(ctx context.Context, programID string) (int, error) {
	ctx, span := applicationTracer.Start(ctx, "db.applications.CountBlockingAppsForProgram")
	defer span.End()
	span.SetAttributes(attribute.String("db.program_id", programID))

	var count int
	if err := r.pool.QueryRow(ctx, countBlockingAppsForProgramSQL, programID, blockingApplicationStatuses).Scan(&count); err != nil {
		span.RecordError(err)
		return 0, fmt.Errorf("count blocking applications: %w", err)
	}
	return count, nil
}

// CountAcceptedByTerm returns the count of accepted applications for a term.
func (r *ApplicationRepository) CountAcceptedByTerm(ctx context.Context, termID string) (int, error) {
	ctx, span := applicationTracer.Start(ctx, "db.applications.CountAcceptedByTerm")
	defer span.End()
	span.SetAttributes(attribute.String("db.term_id", termID))

	var count int
	// NOTE: status literals must stay in sync with models.ApplicationStatus.
	const q = `SELECT COUNT(*) FROM applications WHERE program_term_id = $1 AND status = 'accepted'`
	if err := r.pool.QueryRow(ctx, q, termID).Scan(&count); err != nil {
		span.RecordError(err)
		return 0, fmt.Errorf("count accepted applications: %w", err)
	}
	return count, nil
}

func (r *ApplicationRepository) CountByTerm(ctx context.Context, termID string) (int, error) {
	var count int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM applications WHERE program_term_id = $1`, termID).Scan(&count); err != nil {
		return 0, fmt.Errorf("count applications by term: %w", err)
	}
	return count, nil
}

// FindByTermAndUser returns an application for a specific term and user, or nil.
func (r *ApplicationRepository) FindByTermAndUser(ctx context.Context, termID, userID string, role models.ApplicationRole) (*models.Application, error) {
	ctx, span := applicationTracer.Start(ctx, "db.applications.FindByTermAndUser")
	defer span.End()

	// A user may hold several withdrawn applications for a term (each reapply leaves the previous
	// one as history) but at most one other. Prefer that live one, else the latest withdrawn, so
	// the reapply guard sees the application that currently decides eligibility.
	q := `SELECT ` + applicationCols + ` FROM applications WHERE program_term_id = $1 AND user_id = $2 AND role = $3
		ORDER BY status = 'withdrawn', created_on DESC, id DESC LIMIT 1`
	a, err := scanApplication(r.pool.QueryRow(ctx, q, termID, userID, role))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("find application by term and user: %w", err)
	}
	return a, nil
}

// CountWithdrawnByTermAndUser returns how many withdrawn applications a user holds for a term in a role.
func (r *ApplicationRepository) CountWithdrawnByTermAndUser(ctx context.Context, termID, userID string, role models.ApplicationRole) (int, error) {
	ctx, span := applicationTracer.Start(ctx, "db.applications.CountWithdrawnByTermAndUser")
	defer span.End()

	var count int
	const q = `SELECT COUNT(*) FROM applications WHERE program_term_id = $1 AND user_id = $2 AND role = $3 AND status = 'withdrawn'`
	if err := r.pool.QueryRow(ctx, q, termID, userID, role).Scan(&count); err != nil {
		span.RecordError(err)
		return 0, fmt.Errorf("count withdrawn applications: %w", err)
	}
	return count, nil
}

// BulkDeclineByTerm moves all pending applications in a term to declined and returns them.
func (r *ApplicationRepository) BulkDeclineByTerm(ctx context.Context, termID string) ([]*models.Application, error) {
	ctx, span := applicationTracer.Start(ctx, "db.applications.BulkDeclineByTerm")
	defer span.End()
	span.SetAttributes(attribute.String("db.term_id", termID))
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin bulk decline transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// NOTE: status literals must stay in sync with models.ApplicationStatus.
	const q = `
		UPDATE applications SET status = 'declined'
		WHERE program_term_id = $1 AND role = 'mentee' AND status = 'pending'
		RETURNING ` + applicationCols
	rows, err := tx.Query(ctx, q, termID)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("bulk decline: %w", err)
	}
	defer rows.Close()

	applications := make([]*models.Application, 0)
	for rows.Next() {
		application, scanErr := scanApplication(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan bulk-declined application: %w", scanErr)
		}
		applications = append(applications, application)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("bulk decline rows: %w", err)
	}
	rows.Close()
	for _, application := range applications {
		if err := enqueueApplicationMarker(ctx, tx, application, "update_access"); err != nil {
			return nil, err
		}
		if err := enqueueApplicationIndex(ctx, tx, application, "updated"); err != nil {
			return nil, err
		}
	}
	var programID string
	if err := tx.QueryRow(ctx, `SELECT program_id FROM program_terms WHERE id = $1`, termID).Scan(&programID); err != nil {
		return nil, fmt.Errorf("resolve bulk-declined program for index refresh: %w", err)
	}
	if err := enqueueProgramIndexByID(ctx, tx, r.audit, programID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit bulk decline transaction: %w", err)
	}
	return applications, nil
}

// ListPastMenteesByTerm returns accepted/graduated applications for a term.
func (r *ApplicationRepository) ListPastMenteesByTerm(ctx context.Context, termID string) ([]*models.Application, error) {
	ctx, span := applicationTracer.Start(ctx, "db.applications.ListPastMenteesByTerm")
	defer span.End()
	span.SetAttributes(attribute.String("db.term_id", termID))

	// NOTE: status literals must stay in sync with models.ApplicationStatus.
	q := `SELECT ` + applicationCols + ` FROM applications WHERE program_term_id = $1 AND status IN ('accepted', 'graduated') ORDER BY created_on`
	rows, err := r.pool.Query(ctx, q, termID)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("list past mentees: %w", err)
	}
	defer rows.Close()

	var apps []*models.Application
	for rows.Next() {
		a, err := scanApplication(rows)
		if err != nil {
			span.RecordError(err)
			return nil, fmt.Errorf("scan past mentee: %w", err)
		}
		apps = append(apps, a)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("past mentees rows: %w", err)
	}
	if apps == nil {
		apps = []*models.Application{}
	}
	return apps, nil
}

// listPrerequisiteRemindersDueSQL selects pending mentee applications on terms taking applications
// ($7's UTC day), in published programs, with a prerequisite task not yet submitted, that are due a
// reminder that day: models.IsPrerequisiteReminderDue, with its schedule constants as $8–$11.
const listPrerequisiteRemindersDueSQL = `
	SELECT a.id, a.created_on, pt.application_end_date
	FROM applications a
	JOIN program_terms pt ON pt.id = a.program_term_id
	JOIN programs p ON p.id = pt.program_id
	CROSS JOIN LATERAL (
		SELECT ($7::timestamptz AT TIME ZONE 'UTC')::date - (a.created_on AT TIME ZONE 'UTC')::date AS since_applied,
		       (pt.application_end_date AT TIME ZONE 'UTC')::date - ($7::timestamptz AT TIME ZONE 'UTC')::date AS until_close
	) d
	WHERE a.role = $1 AND a.status = $2 AND p.status = $3
	  AND pt.status = 'open'
	  AND ($7::timestamptz AT TIME ZONE 'UTC')::date
	      BETWEEN (pt.application_start_date AT TIME ZONE 'UTC')::date AND (pt.application_end_date AT TIME ZONE 'UTC')::date
	  AND ((d.since_applied >= $8 AND (d.since_applied - $8) % $9 = 0) OR d.until_close IN ($10, $11))
	  AND EXISTS (
		SELECT 1 FROM tasks t
		WHERE t.application_id = a.id AND t.category = $4 AND t.status NOT IN ($5, $6)
	  )
	ORDER BY a.created_on, a.id`

// ListPrerequisiteRemindersDue returns the applications due a prerequisite reminder on now's UTC day.
func (r *ApplicationRepository) ListPrerequisiteRemindersDue(ctx context.Context, now time.Time) ([]*models.PrerequisiteReminderCandidate, error) {
	ctx, span := applicationTracer.Start(ctx, "db.applications.ListPrerequisiteRemindersDue")
	defer span.End()

	rows, err := r.pool.Query(ctx, listPrerequisiteRemindersDueSQL,
		models.ApplicationRoleMentee, models.ApplicationStatusPending, models.ProgramStatusPublished,
		models.TaskCategoryPrerequisite, models.TaskStatusSubmitted, models.TaskStatusComplete,
		now, models.PrerequisiteReminderFirstDay, models.PrerequisiteReminderInterval,
		models.PrerequisiteReminderDaysBeforeEnd, models.PrerequisiteReminderFinalDaysBeforeEnd)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("list prerequisite reminders due: %w", err)
	}
	defer rows.Close()

	candidates := []*models.PrerequisiteReminderCandidate{}
	for rows.Next() {
		var c models.PrerequisiteReminderCandidate
		if err := rows.Scan(&c.ApplicationID, &c.CreatedOn, &c.ApplicationEndDate); err != nil {
			span.RecordError(err)
			return nil, fmt.Errorf("scan prerequisite reminder candidate: %w", err)
		}
		candidates = append(candidates, &c)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("prerequisite reminder candidates rows: %w", err)
	}
	return candidates, nil
}

// claimCompletionLetterSendSQL moves the application's sent_on to now only when the last send is at
// least $2 seconds old, so a send within the cooldown returns no row. Concurrent claims on one
// application serialise on its primary key and only the first returns a row.
const claimCompletionLetterSendSQL = `
	INSERT INTO completion_letter_sends (application_id, sent_on) VALUES ($1, clock_timestamp())
	ON CONFLICT (application_id) DO UPDATE SET sent_on = EXCLUDED.sent_on
	WHERE completion_letter_sends.sent_on <= EXCLUDED.sent_on - make_interval(secs => $2)
	RETURNING true`

// ClaimCompletionLetterSend records a completion letter send for an application now, unless one
// was recorded within cooldown, and reports whether it did.
func (r *ApplicationRepository) ClaimCompletionLetterSend(ctx context.Context, id string, cooldown time.Duration) (bool, error) {
	ctx, span := applicationTracer.Start(ctx, "db.applications.ClaimCompletionLetterSend")
	defer span.End()
	span.SetAttributes(attribute.String("db.application_id", id))

	var claimed bool
	err := r.pool.QueryRow(ctx, claimCompletionLetterSendSQL, id, cooldown.Seconds()).Scan(&claimed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		span.RecordError(err)
		return false, fmt.Errorf("claim completion letter send: %w", err)
	}
	return claimed, nil
}

// ReleaseCompletionLetterSend forgets an application's recorded completion letter send.
func (r *ApplicationRepository) ReleaseCompletionLetterSend(ctx context.Context, id string) error {
	ctx, span := applicationTracer.Start(ctx, "db.applications.ReleaseCompletionLetterSend")
	defer span.End()
	span.SetAttributes(attribute.String("db.application_id", id))

	if _, err := r.pool.Exec(ctx, `DELETE FROM completion_letter_sends WHERE application_id = $1`, id); err != nil {
		span.RecordError(err)
		return fmt.Errorf("release completion letter send: %w", err)
	}
	return nil
}

// claimContactMessageSendSQL moves the application's sent_on to now only when the last contact
// message is at least $2 seconds old, as claimCompletionLetterSendSQL does for the letter.
const claimContactMessageSendSQL = `
	INSERT INTO contact_message_sends (application_id, sent_on) VALUES ($1, clock_timestamp())
	ON CONFLICT (application_id) DO UPDATE SET sent_on = EXCLUDED.sent_on
	WHERE contact_message_sends.sent_on <= EXCLUDED.sent_on - make_interval(secs => $2)
	RETURNING true`

// ClaimContactMessageSend records a mentee's contact message for an application now, unless one
// was recorded within cooldown, and reports whether it did.
func (r *ApplicationRepository) ClaimContactMessageSend(ctx context.Context, id string, cooldown time.Duration) (bool, error) {
	ctx, span := applicationTracer.Start(ctx, "db.applications.ClaimContactMessageSend")
	defer span.End()
	span.SetAttributes(attribute.String("db.application_id", id))

	var claimed bool
	err := r.pool.QueryRow(ctx, claimContactMessageSendSQL, id, cooldown.Seconds()).Scan(&claimed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		span.RecordError(err)
		return false, fmt.Errorf("claim contact message send: %w", err)
	}
	return claimed, nil
}

// ReleaseContactMessageSend forgets an application's recorded contact message.
func (r *ApplicationRepository) ReleaseContactMessageSend(ctx context.Context, id string) error {
	ctx, span := applicationTracer.Start(ctx, "db.applications.ReleaseContactMessageSend")
	defer span.End()
	span.SetAttributes(attribute.String("db.application_id", id))

	if _, err := r.pool.Exec(ctx, `DELETE FROM contact_message_sends WHERE application_id = $1`, id); err != nil {
		span.RecordError(err)
		return fmt.Errorf("release contact message send: %w", err)
	}
	return nil
}
