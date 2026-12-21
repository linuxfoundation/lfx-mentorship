// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
)

var programTermTracer = otel.Tracer("program-terms-db")

// ProgramTermRepository implements domain.ProgramTermRepository against PostgreSQL.
type ProgramTermRepository struct {
	pool  *pgxpool.Pool
	audit *AuditCapture
}

// SetAuditCapture turns on audit capture for this repository's writes; nil keeps it off.
func (r *ProgramTermRepository) SetAuditCapture(c *AuditCapture) {
	r.audit = c
}

// NewProgramTermRepository creates a new ProgramTermRepository.
func NewProgramTermRepository(pool *pgxpool.Pool) *ProgramTermRepository {
	return &ProgramTermRepository{pool: pool}
}

const programTermCols = `
	id, program_id, name, status,
	start_date_time, end_date_time, application_start_date, application_end_date,
	created_on, updated_on`

func scanProgramTerm(row pgx.Row) (*models.ProgramTerm, error) {
	var t models.ProgramTerm
	err := row.Scan(
		&t.ID, &t.ProgramID, &t.Name, &t.Status,
		&t.StartDateTime, &t.EndDateTime, &t.ApplicationStartDate, &t.ApplicationEndDate,
		&t.CreatedOn, &t.UpdatedOn,
	)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// GetByID returns the program term with the given UUID or ErrProgramTermNotFound.
func (r *ProgramTermRepository) GetByID(ctx context.Context, id string) (*models.ProgramTerm, error) {
	ctx, span := programTermTracer.Start(ctx, "db.program_terms.GetByID")
	defer span.End()
	span.SetAttributes(attribute.String("db.term_id", id))

	q := `SELECT` + programTermCols + ` FROM program_terms WHERE id = $1`
	t, err := scanProgramTerm(r.pool.QueryRow(ctx, q, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramTermNotFound
	}
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get program term by id: %w", err)
	}
	return t, nil
}

// GetByProgramAndID returns the term for the given program + id, or ErrProgramTermNotFound when the term does not belong to the parent program.
func (r *ProgramTermRepository) GetByProgramAndID(ctx context.Context, programID, id string) (*models.ProgramTerm, error) {
	ctx, span := programTermTracer.Start(ctx, "db.program_terms.GetByProgramAndID")
	defer span.End()
	span.SetAttributes(attribute.String("db.program_id", programID), attribute.String("db.term_id", id))

	q := `SELECT` + programTermCols + ` FROM program_terms WHERE program_id = $1 AND id = $2`
	t, err := scanProgramTerm(r.pool.QueryRow(ctx, q, programID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramTermNotFound
	}
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get program term by program and id: %w", err)
	}
	return t, nil
}

// ListByProgram returns all terms for a program, paginated and optionally filtered by status.
func (r *ProgramTermRepository) ListByProgram(ctx context.Context, programID string, filter models.ProgramTermFilter) ([]*models.ProgramTerm, *models.PaginationMeta, error) {
	ctx, span := programTermTracer.Start(ctx, "db.program_terms.ListByProgram")
	defer span.End()
	span.SetAttributes(attribute.String("db.program_id", programID))

	limit := filter.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	args := []any{programID}
	where := ` WHERE program_id = $1 AND status <> 'deleted'`
	if filter.Status != "" {
		args = append(args, filter.Status)
		where += fmt.Sprintf(` AND status = $%d`, len(args))
	}

	var total int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM program_terms`+where, args...).Scan(&total); err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("count program terms: %w", err)
	}

	args = append(args, limit, offset)
	listQ := `SELECT` + programTermCols + ` FROM program_terms` + where +
		fmt.Sprintf(` ORDER BY start_date_time DESC NULLS LAST LIMIT $%d OFFSET $%d`, len(args)-1, len(args))

	rows, err := r.pool.Query(ctx, listQ, args...)
	if err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("list program terms: %w", err)
	}
	defer rows.Close()

	var terms []*models.ProgramTerm
	for rows.Next() {
		t, err := scanProgramTerm(rows)
		if err != nil {
			span.RecordError(err)
			return nil, nil, fmt.Errorf("scan program term: %w", err)
		}
		terms = append(terms, t)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("rows error: %w", err)
	}
	if terms == nil {
		terms = []*models.ProgramTerm{}
	}
	return terms, &models.PaginationMeta{Total: total, Limit: limit, Offset: offset}, nil
}

func (r *ProgramTermRepository) ListManagementByProgram(ctx context.Context, programID string, filter models.ProgramTermFilter) ([]*models.ProgramTermManagementRow, *models.PaginationMeta, error) {
	limit, offset := filter.Limit, filter.Offset
	if limit <= 0 || limit > 50 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	args := []any{programID}
	where := ` WHERE pt.program_id = $1 AND pt.status <> 'deleted'`
	var total int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM program_terms pt`+where, args...).Scan(&total); err != nil {
		return nil, nil, err
	}
	args = append(args, limit, offset)
	q := `SELECT pt.id, pt.program_id, pt.name, pt.status,
		pt.start_date_time, pt.end_date_time, pt.application_start_date, pt.application_end_date,
		pt.created_on, pt.updated_on,
		COUNT(a.id) FILTER (WHERE a.role = 'mentee' AND a.status = 'pending'), COUNT(a.id) FILTER (WHERE a.role = 'mentee' AND a.status = 'declined'),
		COUNT(a.id) FILTER (WHERE a.role = 'mentee' AND a.status = 'accepted'), COUNT(a.id) FILTER (WHERE a.role = 'mentee' AND a.status = 'graduated')
		FROM program_terms pt LEFT JOIN applications a ON a.program_term_id = pt.id` + where + ` GROUP BY pt.id ORDER BY pt.start_date_time DESC NULLS LAST` + fmt.Sprintf(` LIMIT $%d OFFSET $%d`, len(args)-1, len(args))
	rows, err := r.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	result := make([]*models.ProgramTermManagementRow, 0)
	for rows.Next() {
		var row models.ProgramTermManagementRow
		if err := rows.Scan(&row.ID, &row.ProgramID, &row.Name, &row.Status, &row.StartDateTime, &row.EndDateTime, &row.ApplicationStartDate, &row.ApplicationEndDate, &row.CreatedOn, &row.UpdatedOn, &row.Pending, &row.Declined, &row.Accepted, &row.Graduated); err != nil {
			return nil, nil, err
		}
		result = append(result, &row)
	}
	return result, &models.PaginationMeta{Total: total, Limit: limit, Offset: offset}, rows.Err()
}

// Create inserts a new program term and returns the persisted record.
func (r *ProgramTermRepository) Create(ctx context.Context, input models.ProgramTermCreateInput) (*models.ProgramTerm, error) {
	if err := r.audit.Gate(); err != nil {
		return nil, err
	}
	ctx, span := programTermTracer.Start(ctx, "db.program_terms.Create")
	defer span.End()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin create program term transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if input.Status == models.ProgramTermStatusOpen {
		if err := lockProgramAndCheckOpenTerms(ctx, tx, input.ProgramID, ""); err != nil {
			return nil, err
		}
	}

	const q = `
		INSERT INTO program_terms (
			id, program_id, name, status,
			start_date_time, end_date_time, application_start_date, application_end_date
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		RETURNING` + programTermCols

	t, err := scanProgramTerm(tx.QueryRow(ctx, q,
		input.ID, input.ProgramID, input.Name, input.Status,
		input.StartDateTime, input.EndDateTime, input.ApplicationStartDate, input.ApplicationEndDate,
	))
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("create program term: %w", err)
	}
	if err := recordTermChange(ctx, tx, r.audit, audit.ActionCreated, nil, t); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit create program term transaction: %w", err)
	}
	return t, nil
}

// Update patches program term fields and returns the updated record.
func (r *ProgramTermRepository) Update(ctx context.Context, id string, input models.ProgramTermUpdateInput) (*models.ProgramTerm, error) {
	if err := r.audit.Gate(); err != nil {
		return nil, err
	}
	ctx, span := programTermTracer.Start(ctx, "db.program_terms.Update")
	defer span.End()
	span.SetAttributes(attribute.String("db.term_id", id))

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin update program term transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if input.Status != nil && *input.Status == models.ProgramTermStatusOpen {
		// Lock the program before the term, the order a program update takes them in; a term's
		// program never changes, so it is read before either lock is held.
		var programID string
		if err := tx.QueryRow(ctx, `SELECT program_id FROM program_terms WHERE id = $1`, id).Scan(&programID); errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrProgramTermNotFound
		} else if err != nil {
			return nil, fmt.Errorf("load program for term update: %w", err)
		}
		if err := lockProgramAndCheckOpenTerms(ctx, tx, programID, id); err != nil {
			return nil, err
		}
		if err := tx.QueryRow(ctx, `SELECT id FROM program_terms WHERE id = $1 FOR UPDATE`, id).Scan(new(string)); errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrProgramTermNotFound
		} else if err != nil {
			return nil, fmt.Errorf("lock program term for update: %w", err)
		}
	}

	before, err := loadTermForAudit(ctx, tx, r.audit, id)
	if err != nil {
		return nil, err
	}

	const q = `
		UPDATE program_terms SET
			name                   = COALESCE($2, name),
			status                 = COALESCE($3, status),
			start_date_time        = COALESCE($4, start_date_time),
			end_date_time          = COALESCE($5, end_date_time),
			application_start_date = COALESCE($6, application_start_date),
			application_end_date   = COALESCE($7, application_end_date)
		WHERE id = $1
		RETURNING` + programTermCols

	t, err := scanProgramTerm(tx.QueryRow(ctx, q,
		id, input.Name, input.Status,
		input.StartDateTime, input.EndDateTime, input.ApplicationStartDate, input.ApplicationEndDate,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramTermNotFound
	}
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("update program term: %w", err)
	}
	if err := recordTermChange(ctx, tx, r.audit, audit.ActionUpdated, before, t); err != nil {
		return nil, err
	}
	if input.Status != nil {
		if err := enqueueProgramIndexByID(ctx, tx, r.audit, t.ProgramID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit update program term transaction: %w", err)
	}
	return t, nil
}

func lockProgramAndCheckOpenTerms(ctx context.Context, tx pgx.Tx, programID, excludeTermID string) error {
	if err := tx.QueryRow(ctx, `SELECT id FROM programs WHERE id = $1 FOR UPDATE`, programID).Scan(new(string)); errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrProgramNotFound
	} else if err != nil {
		return fmt.Errorf("lock program for open-term check: %w", err)
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM program_terms WHERE program_id = $1 AND status = 'open' AND ($2 = '' OR id::text <> $2)`, programID, excludeTermID).Scan(&count); err != nil {
		return fmt.Errorf("count open terms for write: %w", err)
	}
	if count >= 4 {
		return fmt.Errorf("%w: program already has %d open term(s) (max %d)", domain.ErrStateLocked, count, 4)
	}
	return nil
}

// replaceOpenTerms makes terms the program's full set of open terms: entries with
// an ID update that open term, entries without one are created open, and unlisted
// open terms are soft-deleted. Closed terms are untouched. It rejects an ID that is
// not an open term of the program and removing a term that has applications.
// The caller must hold the program row lock, which open-term creates also take.
func replaceOpenTerms(ctx context.Context, tx pgx.Tx, programID string, terms []models.ProgramOpenTermInput) error {
	keep := make([]string, 0, len(terms))
	for _, term := range terms {
		if term.ID != "" {
			keep = append(keep, term.ID)
		}
	}
	// Lock the terms being removed so no application can be added to them meanwhile.
	rows, err := tx.Query(ctx, `
		SELECT id FROM program_terms
		WHERE program_id = $1 AND status = 'open' AND NOT (id = ANY($2::uuid[]))
		FOR UPDATE`, programID, keep)
	if err != nil {
		return fmt.Errorf("lock removed open terms: %w", err)
	}
	removed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("lock removed open terms: %w", err)
	}
	if len(removed) > 0 {
		var withApplications int
		if err := tx.QueryRow(ctx, `SELECT COUNT(DISTINCT program_term_id) FROM applications WHERE program_term_id = ANY($1::uuid[])`, removed).Scan(&withApplications); err != nil {
			return fmt.Errorf("count applications for removed terms: %w", err)
		}
		if withApplications > 0 {
			return fmt.Errorf("%w: %d removed term(s) have applications", domain.ErrStateLocked, withApplications)
		}
		if _, err := tx.Exec(ctx, `UPDATE program_terms SET status = 'deleted' WHERE id = ANY($1::uuid[])`, removed); err != nil {
			return fmt.Errorf("remove open terms: %w", err)
		}
	}
	for _, term := range terms {
		if term.ID == "" {
			if _, err := tx.Exec(ctx, `
				INSERT INTO program_terms (id, program_id, name, status, start_date_time, end_date_time, application_start_date, application_end_date)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
				uuid.NewString(), programID, term.Name, models.ProgramTermStatusOpen,
				term.StartDateTime, term.EndDateTime, term.ApplicationStartDate, term.ApplicationEndDate); err != nil {
				return fmt.Errorf("add open term: %w", err)
			}
			continue
		}
		cmd, err := tx.Exec(ctx, `
			UPDATE program_terms SET name = $3, start_date_time = $4, end_date_time = $5, application_start_date = $6, application_end_date = $7
			WHERE id = $1 AND program_id = $2 AND status = 'open'`,
			term.ID, programID, term.Name, term.StartDateTime, term.EndDateTime, term.ApplicationStartDate, term.ApplicationEndDate)
		if err != nil {
			return fmt.Errorf("update open term %s: %w", term.ID, err)
		}
		if cmd.RowsAffected() == 0 {
			return fmt.Errorf("%w: term %s is not an open term of this program", domain.ErrInvalidInput, term.ID)
		}
	}
	return nil
}

// Delete removes the program term with the given ID.
func (r *ProgramTermRepository) Delete(ctx context.Context, id string) error {
	if err := r.audit.Gate(); err != nil {
		return err
	}
	ctx, span := programTermTracer.Start(ctx, "db.program_terms.Delete")
	defer span.End()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin delete program term transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var locked int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM program_terms WHERE id = $1 FOR UPDATE`, id).Scan(&locked); errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrProgramTermNotFound
	} else if err != nil {
		return fmt.Errorf("lock program term for delete: %w", err)
	}

	var count int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM applications WHERE program_term_id = $1`, id).Scan(&count); err != nil {
		return fmt.Errorf("count applications for term delete: %w", err)
	}
	if count > 0 {
		return fmt.Errorf("%w: term has %d application(s)", domain.ErrStateLocked, count)
	}

	before, err := loadTermForAudit(ctx, tx, r.audit, id)
	if err != nil {
		return err
	}
	cmd, err := tx.Exec(ctx, `UPDATE program_terms SET status = 'deleted', updated_on = NOW() WHERE id = $1`, id)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("delete program term: %w", err)
	}
	if cmd.RowsAffected() == 0 {
		return domain.ErrProgramTermNotFound
	}
	// A soft delete keeps the row, so it is recorded as an update to status deleted.
	after, err := loadTermForAudit(ctx, tx, r.audit, id)
	if err != nil {
		return err
	}
	if err := recordTermChange(ctx, tx, r.audit, audit.ActionUpdated, before, after); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit delete program term transaction: %w", err)
	}
	return nil
}

// CloseWithBulkDecline declines pending applications, emits their FGA updates,
// and closes the term in one transaction. It returns the declined applications.
func (r *ProgramTermRepository) CloseWithBulkDecline(ctx context.Context, id string) (*models.ProgramTerm, []*models.Application, error) {
	if err := r.audit.Gate(); err != nil {
		return nil, nil, err
	}
	ctx, span := programTermTracer.Start(ctx, "db.program_terms.CloseWithBulkDecline")
	defer span.End()
	span.SetAttributes(attribute.String("db.term_id", id))
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("begin close term transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	term, err := scanProgramTerm(tx.QueryRow(ctx, `SELECT`+programTermCols+` FROM program_terms WHERE id = $1 FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, domain.ErrProgramTermNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("load term for close: %w", err)
	}
	if term.Status != models.ProgramTermStatusOpen {
		return nil, nil, fmt.Errorf("%w: only open terms can be closed", domain.ErrInvalidStateTransition)
	}

	var accepted int
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM applications WHERE program_term_id = $1 AND role = 'mentee' AND status = 'accepted'`, id).Scan(&accepted); err != nil {
		return nil, nil, fmt.Errorf("count accepted applications for close: %w", err)
	}
	if accepted > 0 {
		return nil, nil, fmt.Errorf("%w: term has %d accepted application(s)", domain.ErrStateLocked, accepted)
	}

	rows, err := tx.Query(ctx, `UPDATE applications SET status = 'declined' WHERE program_term_id = $1 AND role = 'mentee' AND status = 'pending' RETURNING `+applicationCols, id)
	if err != nil {
		return nil, nil, fmt.Errorf("decline pending applications for close: %w", err)
	}
	applications := make([]*models.Application, 0)
	for rows.Next() {
		application, scanErr := scanApplication(rows)
		if scanErr != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("scan declined application for close: %w", scanErr)
		}
		applications = append(applications, application)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, fmt.Errorf("decline pending applications rows: %w", err)
	}
	rows.Close()
	for _, application := range applications {
		if err := enqueueApplicationMarker(ctx, tx, application, "update_access"); err != nil {
			return nil, nil, err
		}
		if err := enqueueApplicationIndex(ctx, tx, application, "updated"); err != nil {
			return nil, nil, err
		}
	}

	updated, err := closeTerm(ctx, tx, r.audit, id)
	if err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, fmt.Errorf("commit close term transaction: %w", err)
	}
	return updated, applications, nil
}

// endedTermSQL matches an open term, aliased pt, that ended before $1, whose application window has
// closed by $1, and that has no pending or accepted mentee application left: the rule of legacy's
// update-program-terms-active job. The window check keeps a term whose applications close on its last
// day open until sqlTermApplicationCutoff, past the term's own end. Applications are mentee-only
// (mentors join a program through program_members), and the role filter keeps it so.
// NOTE: status literals must stay in sync with models.ProgramTermStatus and models.ApplicationStatus.
const endedTermSQL = `
	pt.status = 'open' AND pt.end_date_time < $1
	AND (pt.application_end_date IS NULL OR ($1::timestamptz AT TIME ZONE 'UTC') >= ` + sqlTermApplicationCutoff + `)
	AND NOT EXISTS (
		SELECT 1 FROM applications a
		WHERE a.program_term_id = pt.id AND a.role = 'mentee' AND a.status IN ('pending', 'accepted'))`

// ListEndedIDs returns the IDs of the open terms that match endedTermSQL at now, oldest end first.
func (r *ProgramTermRepository) ListEndedIDs(ctx context.Context, now time.Time) ([]string, error) {
	ctx, span := programTermTracer.Start(ctx, "db.program_terms.ListEndedIDs")
	defer span.End()

	rows, err := r.pool.Query(ctx, `SELECT pt.id FROM program_terms pt WHERE`+endedTermSQL+` ORDER BY pt.end_date_time, pt.id`, now)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("list ended terms: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("scan ended terms: %w", err)
	}
	return ids, nil
}

// CloseEnded closes the term if, once locked, it still matches endedTermSQL at now, returning
// ErrInvalidStateTransition if it does not. It has no pending application to decline.
func (r *ProgramTermRepository) CloseEnded(ctx context.Context, id string, now time.Time) (*models.ProgramTerm, error) {
	if err := r.audit.Gate(); err != nil {
		return nil, err
	}
	ctx, span := programTermTracer.Start(ctx, "db.program_terms.CloseEnded")
	defer span.End()
	span.SetAttributes(attribute.String("db.term_id", id))
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin close ended term transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lock first, then check in a later statement, so the check sees whatever a term or application
	// write that held the lock committed. The applications are locked too: reopening a declined one
	// locks only the application, and a check that missed it would close the term on a pending mentee.
	var locked int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM program_terms WHERE id = $1 FOR UPDATE`, id).Scan(&locked); errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramTermNotFound
	} else if err != nil {
		return nil, fmt.Errorf("lock ended term: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM applications WHERE program_term_id = $1 FOR SHARE`, id); err != nil {
		return nil, fmt.Errorf("lock ended term applications: %w", err)
	}
	var ended bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM program_terms pt WHERE pt.id = $2 AND`+endedTermSQL+`)`, now, id).Scan(&ended); err != nil {
		return nil, fmt.Errorf("check ended term: %w", err)
	}
	if !ended {
		return nil, fmt.Errorf("%w: term is no longer open, ended, past its application cutoff and free of pending or accepted mentee applications", domain.ErrInvalidStateTransition)
	}

	updated, err := closeTerm(ctx, tx, r.audit, id)
	if err != nil {
		span.RecordError(err)
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit close ended term transaction: %w", err)
	}
	return updated, nil
}

// closeTerm sets a locked term to closed and refreshes its program's search document.
func closeTerm(ctx context.Context, tx pgx.Tx, capture *AuditCapture, id string) (*models.ProgramTerm, error) {
	before, err := loadTermForAudit(ctx, tx, capture, id)
	if err != nil {
		return nil, err
	}
	closed := models.ProgramTermStatusClosed
	updated, err := scanProgramTerm(tx.QueryRow(ctx, `UPDATE program_terms SET status = $2 WHERE id = $1 RETURNING`+programTermCols, id, closed))
	if err != nil {
		return nil, fmt.Errorf("close term: %w", err)
	}
	if err := recordTermChange(ctx, tx, capture, audit.ActionUpdated, before, updated); err != nil {
		return nil, err
	}
	if err := enqueueProgramIndexByID(ctx, tx, capture, updated.ProgramID); err != nil {
		return nil, err
	}
	return updated, nil
}

// CountOpenTermsByProgram returns the count of terms with status='open' for a program.
func (r *ProgramTermRepository) CountOpenTermsByProgram(ctx context.Context, programID string) (int, error) {
	ctx, span := programTermTracer.Start(ctx, "db.program_terms.CountOpenTermsByProgram")
	defer span.End()
	span.SetAttributes(attribute.String("db.program_id", programID))

	var count int
	// NOTE: status literal must stay in sync with models.ProgramTermStatus.
	err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM program_terms WHERE program_id = $1 AND status = 'open'`, programID).Scan(&count)
	if err != nil {
		span.RecordError(err)
		return 0, fmt.Errorf("count open terms: %w", err)
	}
	return count, nil
}
