// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package db

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
)

var programMemberTracer = otel.Tracer("program-members-db")

// ProgramMemberRepository implements domain.ProgramMemberRepository against PostgreSQL.
type ProgramMemberRepository struct {
	pool  *pgxpool.Pool
	audit *AuditCapture
}

// SetAuditCapture turns on audit capture for this repository's writes; nil keeps it off.
func (r *ProgramMemberRepository) SetAuditCapture(c *AuditCapture) {
	r.audit = c
}

// NewProgramMemberRepository creates a new ProgramMemberRepository.
func NewProgramMemberRepository(pool *pgxpool.Pool) *ProgramMemberRepository {
	return &ProgramMemberRepository{pool: pool}
}

// programMemberCols reads user_id as "" for an email invitation, which has no user yet.
const programMemberCols = `id, program_id, COALESCE(user_id::text, '') AS user_id, member_type, status, email, created_on, updated_on`

func scanProgramMember(row pgx.Row) (*models.ProgramMember, error) {
	var m models.ProgramMember
	err := row.Scan(&m.ID, &m.ProgramID, &m.UserID, &m.MemberType, &m.Status, &m.Email, &m.CreatedOn, &m.UpdatedOn)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// GetByID returns the program member with the given UUID or ErrProgramMemberNotFound.
func (r *ProgramMemberRepository) GetByID(ctx context.Context, id string) (*models.ProgramMember, error) {
	ctx, span := programMemberTracer.Start(ctx, "db.program_members.GetByID")
	defer span.End()
	span.SetAttributes(attribute.String("db.member_id", id))

	q := `SELECT ` + programMemberCols + ` FROM program_members WHERE id = $1`
	m, err := scanProgramMember(r.pool.QueryRow(ctx, q, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramMemberNotFound
	}
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get program member by id: %w", err)
	}
	return m, nil
}

// FindByProgramAndUser returns the member record for a given program + user pair.
func (r *ProgramMemberRepository) FindByProgramAndUser(ctx context.Context, programID, userID string) (*models.ProgramMember, error) {
	ctx, span := programMemberTracer.Start(ctx, "db.program_members.FindByProgramAndUser")
	defer span.End()
	span.SetAttributes(attribute.String("db.program_id", programID), attribute.String("db.user_id", userID))

	q := `SELECT ` + programMemberCols + ` FROM program_members WHERE program_id = $1 AND user_id = $2`
	m, err := scanProgramMember(r.pool.QueryRow(ctx, q, programID, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramMemberNotFound
	}
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("find program member by program and user: %w", err)
	}
	return m, nil
}

// FindByProgramUserAndType returns the member row for a program, user and
// member type — the table's unique key — or ErrProgramMemberNotFound.
func (r *ProgramMemberRepository) FindByProgramUserAndType(ctx context.Context, programID, userID string, memberType models.MemberType) (*models.ProgramMember, error) {
	ctx, span := programMemberTracer.Start(ctx, "db.program_members.FindByProgramUserAndType")
	defer span.End()
	span.SetAttributes(attribute.String("db.program_id", programID), attribute.String("db.user_id", userID), attribute.String("db.member_type", string(memberType)))

	q := `SELECT ` + programMemberCols + ` FROM program_members WHERE program_id = $1 AND user_id = $2 AND member_type = $3`
	m, err := scanProgramMember(r.pool.QueryRow(ctx, q, programID, userID, memberType))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramMemberNotFound
	}
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("find program member by program, user and type: %w", err)
	}
	return m, nil
}

// FindActiveReviewerByProgramAndUser returns an active mentor or program admin membership.
func (r *ProgramMemberRepository) FindActiveReviewerByProgramAndUser(ctx context.Context, programID, userID string) (*models.ProgramMember, error) {
	return r.findActiveMembership(ctx, programID, userID, "member_type IN ('mentor', 'program_admin')", "find active reviewer membership")
}

// FindActiveProgramAdminByProgramAndUser returns an active program admin membership.
func (r *ProgramMemberRepository) FindActiveProgramAdminByProgramAndUser(ctx context.Context, programID, userID string) (*models.ProgramMember, error) {
	return r.findActiveMembership(ctx, programID, userID, "member_type = 'program_admin'", "find active program admin membership")
}

func (r *ProgramMemberRepository) findActiveMembership(ctx context.Context, programID, userID, rolePredicate, operation string) (*models.ProgramMember, error) {
	ctx, span := programMemberTracer.Start(ctx, "db.program_members."+operation)
	defer span.End()
	span.SetAttributes(attribute.String("db.program_id", programID), attribute.String("db.user_id", userID))

	q := `SELECT ` + programMemberCols + ` FROM program_members WHERE program_id = $1 AND user_id = $2 AND status = 'approved' AND ` + rolePredicate + ` ORDER BY created_on DESC LIMIT 1`
	m, err := scanProgramMember(r.pool.QueryRow(ctx, q, programID, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramMemberNotFound
	}
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("%s: %w", operation, err)
	}
	return m, nil
}

// ListByProgram returns paginated members for a program.
func (r *ProgramMemberRepository) ListByProgram(ctx context.Context, programID string, filter models.ProgramMemberFilter) ([]*models.ProgramMember, *models.PaginationMeta, error) {
	ctx, span := programMemberTracer.Start(ctx, "db.program_members.ListByProgram")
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
	where := ` WHERE program_id = $1`
	if filter.MemberType != "" {
		args = append(args, filter.MemberType)
		where += fmt.Sprintf(` AND member_type = $%d`, len(args))
	}
	if filter.Status != "" {
		args = append(args, filter.Status)
		where += fmt.Sprintf(` AND status = $%d`, len(args))
	}

	var total int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM program_members`+where, args...).Scan(&total); err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("count program members: %w", err)
	}

	args = append(args, limit, offset)
	listQ := `SELECT ` + programMemberCols + ` FROM program_members` + where +
		fmt.Sprintf(` ORDER BY created_on DESC LIMIT $%d OFFSET $%d`, len(args)-1, len(args))

	rows, err := r.pool.Query(ctx, listQ, args...)
	if err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("list program members: %w", err)
	}
	defer rows.Close()

	var members []*models.ProgramMember
	for rows.Next() {
		m, err := scanProgramMember(rows)
		if err != nil {
			span.RecordError(err)
			return nil, nil, fmt.Errorf("scan program member: %w", err)
		}
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("rows error: %w", err)
	}
	if members == nil {
		members = []*models.ProgramMember{}
	}
	return members, &models.PaginationMeta{Total: total, Limit: limit, Offset: offset}, nil
}

// mentorEmail is the address to show for a mentor: the invitation's, else the account's, else the
// one on their mentor profile (joined as up).
const mentorEmail = `COALESCE(pm.email, NULLIF(u.email, ''), NULLIF(up.email, ''))`

func (r *ProgramMemberRepository) ListMentorManagement(ctx context.Context, programID string, filter models.ProgramMemberFilter) ([]*models.ProgramMentorManagementRow, *models.PaginationMeta, error) {
	limit, offset := filter.Limit, filter.Offset
	if limit <= 0 || limit > 50 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	args := []any{programID}
	where := ` WHERE pm.program_id = $1 AND pm.member_type = 'mentor'`
	if filter.Status != "" {
		args = append(args, filter.Status)
		where += fmt.Sprintf(` AND pm.status = $%d`, len(args))
	}
	if filter.Search != "" {
		args = append(args, containsPattern(filter.Search))
		where += fmt.Sprintf(` AND (`+sqlUserDisplayName+` ILIKE $%d OR `+mentorEmail+` ILIKE $%d OR u.lfid ILIKE $%d)`, len(args), len(args), len(args))
	}
	// The mentor's latest profile backs the name, email and avatar the account lacks. An email
	// invitation has no user, so users is left-joined and the row shows only its address.
	const from = ` FROM program_members pm LEFT JOIN users u ON u.id = pm.user_id
		LEFT JOIN LATERAL (SELECT id, first_name, last_name, email, logo_url FROM user_profiles
			WHERE user_id = pm.user_id AND profile_type = 'mentor' ORDER BY updated_on DESC LIMIT 1) up ON true`
	var total int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*)`+from+where, args...).Scan(&total); err != nil {
		return nil, nil, fmt.Errorf("count mentor management: %w", err)
	}
	args = append(args, limit, offset)
	q := `SELECT pm.id, COALESCE(pm.user_id::text, ''), ` + sqlUserDisplayName + `, ` + mentorEmail + `, u.lfid, COALESCE(NULLIF(up.logo_url, ''), u.avatar_url), pm.status, pm.created_on, pm.updated_on, up.id IS NOT NULL, pm.user_id IS NULL` + from + where + fmt.Sprintf(` ORDER BY pm.created_on DESC LIMIT $%d OFFSET $%d`, len(args)-1, len(args))
	rows, err := r.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("list mentor management: %w", err)
	}
	defer rows.Close()
	result := make([]*models.ProgramMentorManagementRow, 0)
	for rows.Next() {
		var row models.ProgramMentorManagementRow
		if err := rows.Scan(&row.ID, &row.UserID, &row.Name, &row.Email, &row.Username, &row.AvatarURL, &row.Status, &row.CreatedOn, &row.UpdatedOn, &row.ProfileCreated, &row.PendingAccount); err != nil {
			return nil, nil, fmt.Errorf("scan mentor management: %w", err)
		}
		result = append(result, &row)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return result, &models.PaginationMeta{Total: total, Limit: limit, Offset: offset}, nil
}

// ListByUser returns a user's memberships in any status, each joined to its
// program's name, newest first.
func (r *ProgramMemberRepository) ListByUser(ctx context.Context, userID string, filter models.ProgramMemberFilter) ([]*models.ProgramMembership, *models.PaginationMeta, error) {
	ctx, span := programMemberTracer.Start(ctx, "db.program_members.ListByUser")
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
	where := ` WHERE pm.user_id = $1`
	if filter.MemberType != "" {
		args = append(args, filter.MemberType)
		where += fmt.Sprintf(` AND pm.member_type = $%d`, len(args))
	}

	var total int
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM program_members pm`+where, args...).Scan(&total); err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("count user program memberships: %w", err)
	}

	args = append(args, limit, offset)
	q := `SELECT pm.id, pm.program_id, p.name, pm.member_type, pm.status, pm.created_on, pm.updated_on
		FROM program_members pm JOIN programs p ON p.id = pm.program_id` + where +
		fmt.Sprintf(` ORDER BY pm.created_on DESC, pm.id LIMIT $%d OFFSET $%d`, len(args)-1, len(args))

	rows, err := r.pool.Query(ctx, q, args...)
	if err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("list user program memberships: %w", err)
	}
	defer rows.Close()

	memberships := make([]*models.ProgramMembership, 0)
	for rows.Next() {
		var m models.ProgramMembership
		if err := rows.Scan(&m.ID, &m.ProgramID, &m.ProgramName, &m.MemberType, &m.Status, &m.CreatedOn, &m.UpdatedOn); err != nil {
			span.RecordError(err)
			return nil, nil, fmt.Errorf("scan user program membership: %w", err)
		}
		memberships = append(memberships, &m)
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("rows error: %w", err)
	}
	return memberships, &models.PaginationMeta{Total: total, Limit: limit, Offset: offset}, nil
}

// Create adds a member to a program.
func (r *ProgramMemberRepository) Create(ctx context.Context, programID string, input models.ProgramMemberCreateInput) (*models.ProgramMember, error) {
	if err := r.audit.Gate(); err != nil {
		return nil, err
	}
	ctx, span := programMemberTracer.Start(ctx, "db.program_members.Create")
	defer span.End()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin create program member transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const q = `
		INSERT INTO program_members (id, program_id, user_id, member_type, status, email)
		VALUES ($1, $2, NULLIF($3, '')::uuid, $4, $5, $6)
		RETURNING ` + programMemberCols

	m, err := scanProgramMember(tx.QueryRow(ctx, q,
		input.ID, programID, input.UserID, input.MemberType, input.Status, input.Email,
	))
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("create program member: %w", err)
	}
	after, err := memberState(ctx, tx, r.audit, m)
	if err != nil {
		return nil, err
	}
	if err := recordMemberChange(ctx, tx, r.audit, audit.ActionCreated, nil, after); err != nil {
		return nil, err
	}
	if isActiveMember(m) {
		if err := enqueueMemberMarker(ctx, tx, m, "put"); err != nil {
			return nil, err
		}
		if m.MemberType == models.MemberTypeMentor {
			if err := enqueueProgramIndexByID(ctx, tx, r.audit, m.ProgramID); err != nil {
				return nil, err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit create program member transaction: %w", err)
	}
	return m, nil
}

// FindEmailInvite returns the program's email invitation for address, compared
// without case, or ErrProgramMemberNotFound. Only a row with no user is an email
// invitation.
func (r *ProgramMemberRepository) FindEmailInvite(ctx context.Context, programID, address string) (*models.ProgramMember, error) {
	ctx, span := programMemberTracer.Start(ctx, "db.program_members.FindEmailInvite")
	defer span.End()
	span.SetAttributes(attribute.String("db.program_id", programID))

	q := `SELECT ` + programMemberCols + ` FROM program_members
		WHERE program_id = $1 AND user_id IS NULL AND member_type = 'mentor' AND lower(email) = lower($2)`
	m, err := scanProgramMember(r.pool.QueryRow(ctx, q, programID, address))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramMemberNotFound
	}
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("find email invitation: %w", err)
	}
	return m, nil
}

// DeleteEmailInvite deletes id only while it still has no user. A row claimed
// since the caller looked it up is left alone (ErrProgramMemberNotFound), so a
// cleanup racing an acceptance never removes the accepted membership. An email
// invitation has no FGA tuple, so there is no marker to enqueue.
func (r *ProgramMemberRepository) DeleteEmailInvite(ctx context.Context, id string) error {
	if err := r.audit.Gate(); err != nil {
		return err
	}
	ctx, span := programMemberTracer.Start(ctx, "db.program_members.DeleteEmailInvite")
	defer span.End()
	span.SetAttributes(attribute.String("db.member_id", id))
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin delete email invitation transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	before, err := loadMemberState(ctx, tx, r.audit, id)
	if err != nil {
		return err
	}
	cmd, err := tx.Exec(ctx, `DELETE FROM program_members WHERE id = $1 AND user_id IS NULL`, id)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("delete email invitation: %w", err)
	}
	if cmd.RowsAffected() == 0 {
		return domain.ErrProgramMemberNotFound
	}
	if err := recordMemberChange(ctx, tx, r.audit, audit.ActionDeleted, before, nil); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit delete email invitation transaction: %w", err)
	}
	return nil
}

// claimReusableStatuses are the statuses of a caller's own mentor row that
// accepting an email invitation approves in place of the invitation row. They
// include the caller's own open request (requested or pending): an invitee who
// asks to join the program while creating their mentor profile must still be
// able to accept the invitation, which approves that request.
var claimReusableStatuses = []models.ProgramMemberStatus{
	models.ProgramMemberStatusInvited,
	models.ProgramMemberStatusRequested,
	models.ProgramMemberStatusPending,
	models.ProgramMemberStatusDeclined,
	models.ProgramMemberStatusWithdrawn,
}

// ClaimEmailInvite makes userID an approved mentor from the invited email
// invitation id. When userID already has a mentor row on the program that is
// not approved (claimReusableStatuses), that row is approved and the email
// invitation deleted, since the table holds one mentor row per user; an
// approved row is ErrConflict. An invitation that is gone, has a
// user or is no longer invited is ErrInvalidStateTransition.
func (r *ProgramMemberRepository) ClaimEmailInvite(ctx context.Context, id, userID string) (*models.ProgramMember, error) {
	if err := r.audit.Gate(); err != nil {
		return nil, err
	}
	ctx, span := programMemberTracer.Start(ctx, "db.program_members.ClaimEmailInvite")
	defer span.End()
	span.SetAttributes(attribute.String("db.member_id", id), attribute.String("db.user_id", userID))

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin claim email invitation transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lock the invitation and the caller's own mentor row together, in ID order, as a program
	// deletion locks its members: locking them one after the other could deadlock with it.
	if _, err := tx.Exec(ctx, `
		SELECT id FROM program_members
		WHERE id = $1
		   OR (program_id = (SELECT program_id FROM program_members WHERE id = $1) AND user_id = $2 AND member_type = 'mentor')
		ORDER BY id
		FOR UPDATE`, id, userID); err != nil {
		return nil, fmt.Errorf("lock email invitation and caller mentor row: %w", err)
	}

	invite, err := scanProgramMember(tx.QueryRow(ctx, `SELECT `+programMemberCols+` FROM program_members WHERE id = $1 FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: email invitation no longer exists", domain.ErrInvalidStateTransition)
	}
	if err != nil {
		return nil, fmt.Errorf("load email invitation: %w", err)
	}
	if invite.UserID != "" || invite.Status == nil || *invite.Status != models.ProgramMemberStatusInvited {
		return nil, fmt.Errorf("%w: email invitation is no longer open", domain.ErrInvalidStateTransition)
	}

	existing, err := scanProgramMember(tx.QueryRow(ctx, `SELECT `+programMemberCols+` FROM program_members
		WHERE program_id = $1 AND user_id = $2 AND member_type = 'mentor' FOR UPDATE`, invite.ProgramID, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		existing = nil
	} else if err != nil {
		return nil, fmt.Errorf("load caller mentor row: %w", err)
	}

	inviteBefore, err := memberState(ctx, tx, r.audit, invite)
	if err != nil {
		return nil, err
	}
	var m *models.ProgramMember
	if existing == nil {
		m, err = scanProgramMember(tx.QueryRow(ctx, `UPDATE program_members SET user_id = $2, status = 'approved'
			WHERE id = $1 RETURNING `+programMemberCols, id, userID))
		if err != nil {
			return nil, fmt.Errorf("claim email invitation: %w", err)
		}
		after, err := memberState(ctx, tx, r.audit, m)
		if err != nil {
			return nil, err
		}
		if err := recordMemberChange(ctx, tx, r.audit, audit.ActionUpdated, inviteBefore, after); err != nil {
			return nil, err
		}
	} else {
		if existing.Status == nil || !slices.Contains(claimReusableStatuses, *existing.Status) {
			return nil, fmt.Errorf("%w: caller is already a mentor of this program", domain.ErrConflict)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM program_members WHERE id = $1`, id); err != nil {
			return nil, fmt.Errorf("delete claimed email invitation: %w", err)
		}
		m, err = scanProgramMember(tx.QueryRow(ctx, `UPDATE program_members SET status = 'approved', email = COALESCE(email, $2)
			WHERE id = $1 RETURNING `+programMemberCols, existing.ID, invite.Email))
		if err != nil {
			return nil, fmt.Errorf("approve caller mentor row: %w", err)
		}
		// Two rows changed: the email invitation is gone and the caller's own row is approved.
		existingBefore, err := memberState(ctx, tx, r.audit, existing)
		if err != nil {
			return nil, err
		}
		after, err := memberState(ctx, tx, r.audit, m)
		if err != nil {
			return nil, err
		}
		if err := recordMemberChange(ctx, tx, r.audit, audit.ActionDeleted, inviteBefore, nil); err != nil {
			return nil, err
		}
		if err := recordMemberChange(ctx, tx, r.audit, audit.ActionUpdated, existingBefore, after); err != nil {
			return nil, err
		}
	}

	if err := enqueueMemberMarker(ctx, tx, m, "put"); err != nil {
		return nil, err
	}
	if err := enqueueProgramIndexByID(ctx, tx, r.audit, m.ProgramID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit claim email invitation transaction: %w", err)
	}
	return m, nil
}

// Update patches a program member's status or email.
func (r *ProgramMemberRepository) Update(ctx context.Context, id string, input models.ProgramMemberUpdateInput) (*models.ProgramMember, error) {
	ctx, span := programMemberTracer.Start(ctx, "db.program_members.Update")
	defer span.End()
	span.SetAttributes(attribute.String("db.member_id", id))
	m, err := r.update(ctx, id, input, nil)
	if err != nil {
		span.RecordError(err)
	}
	return m, err
}

// UpdateIfStatus applies input only while id's status is still one of from.
// The row is locked before the check, so a concurrent change cannot slip in
// between the check and the write.
func (r *ProgramMemberRepository) UpdateIfStatus(ctx context.Context, id string, from []models.ProgramMemberStatus, input models.ProgramMemberUpdateInput) (*models.ProgramMember, error) {
	ctx, span := programMemberTracer.Start(ctx, "db.program_members.UpdateIfStatus")
	defer span.End()
	span.SetAttributes(attribute.String("db.member_id", id))
	m, err := r.update(ctx, id, input, from)
	if err != nil {
		span.RecordError(err)
	}
	return m, err
}

// update applies input to the row and enqueues its FGA and index markers.
// A non-empty from requires the locked row's status to be one of from.
func (r *ProgramMemberRepository) update(ctx context.Context, id string, input models.ProgramMemberUpdateInput, from []models.ProgramMemberStatus) (*models.ProgramMember, error) {
	if err := r.audit.Gate(); err != nil {
		return nil, err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin update program member transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	current, err := scanProgramMember(tx.QueryRow(ctx, `SELECT `+programMemberCols+` FROM program_members WHERE id = $1 FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramMemberNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load program member before update: %w", err)
	}
	if len(from) > 0 && (current.Status == nil || !slices.Contains(from, *current.Status)) {
		return nil, fmt.Errorf("%w: program member status changed concurrently", domain.ErrInvalidStateTransition)
	}

	const q = `
		UPDATE program_members SET
			status = COALESCE($2, status),
			email  = COALESCE($3, email)
		WHERE id = $1
		RETURNING ` + programMemberCols

	m, err := scanProgramMember(tx.QueryRow(ctx, q, id, input.Status, input.Email))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrProgramMemberNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("update program member: %w", err)
	}
	before, err := memberState(ctx, tx, r.audit, current)
	if err != nil {
		return nil, err
	}
	after, err := memberState(ctx, tx, r.audit, m)
	if err != nil {
		return nil, err
	}
	if err := recordMemberChange(ctx, tx, r.audit, audit.ActionUpdated, before, after); err != nil {
		return nil, err
	}
	if isActiveMember(current) || isActiveMember(m) {
		op := "remove"
		if isActiveMember(m) {
			op = "put"
		}
		if err := enqueueMemberMarker(ctx, tx, m, op); err != nil {
			return nil, err
		}
		if current.MemberType == models.MemberTypeMentor || m.MemberType == models.MemberTypeMentor {
			if err := enqueueProgramIndexByID(ctx, tx, r.audit, m.ProgramID); err != nil {
				return nil, err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit update program member transaction: %w", err)
	}
	return m, nil
}

// Delete removes a program member.
func (r *ProgramMemberRepository) Delete(ctx context.Context, id string) error {
	if err := r.audit.Gate(); err != nil {
		return err
	}
	ctx, span := programMemberTracer.Start(ctx, "db.program_members.Delete")
	defer span.End()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin delete program member transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Lock the row so a concurrent invite acceptance cannot change the status read below.
	current, err := scanProgramMember(tx.QueryRow(ctx, `SELECT `+programMemberCols+` FROM program_members WHERE id = $1 FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrProgramMemberNotFound
	}
	if err != nil {
		return fmt.Errorf("load program member before delete: %w", err)
	}

	cmd, err := tx.Exec(ctx, `DELETE FROM program_members WHERE id = $1`, id)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("delete program member: %w", err)
	}
	if cmd.RowsAffected() == 0 {
		return domain.ErrProgramMemberNotFound
	}
	before, err := memberState(ctx, tx, r.audit, current)
	if err != nil {
		return err
	}
	if err := recordMemberChange(ctx, tx, r.audit, audit.ActionDeleted, before, nil); err != nil {
		return err
	}
	if isActiveMember(current) {
		if err := enqueueMemberMarker(ctx, tx, current, "remove"); err != nil {
			return err
		}
		if current.MemberType == models.MemberTypeMentor {
			if err := enqueueProgramIndexByID(ctx, tx, r.audit, current.ProgramID); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit delete program member transaction: %w", err)
	}
	return nil
}

func isActiveMember(member *models.ProgramMember) bool {
	return member != nil && member.Status != nil && *member.Status == models.ProgramMemberStatusApproved
}

func enqueueMemberMarker(ctx context.Context, tx pgx.Tx, member *models.ProgramMember, operation string) error {
	var lfid *string
	if err := tx.QueryRow(ctx, `SELECT lfid FROM users WHERE id = $1`, member.UserID).Scan(&lfid); err != nil {
		return fmt.Errorf("resolve program member LFID: %w", err)
	}
	if lfid == nil || *lfid == "" {
		return fmt.Errorf("program member user %s has no LFID", member.UserID)
	}
	relation := "mentor"
	if member.MemberType == models.MemberTypeProgramAdmin {
		relation = "writer"
	}
	markerOperation := "sync"
	if operation == "remove" {
		markerOperation = "remove"
	}
	const q = `
		INSERT INTO fga_outbox (marker_kind, object_type, object_uid, relation, username, desired_operation)
		VALUES ('membership', 'mentorship_program', $1, $2, $3, $4)
		ON CONFLICT (object_type, object_uid, relation, username) WHERE marker_kind = 'membership'
		DO UPDATE SET desired_operation = EXCLUDED.desired_operation, generation = fga_outbox.generation + 1,
		              state = CASE WHEN fga_outbox.state = 'in_flight' THEN 'in_flight' ELSE 'pending' END, claimed_generation = CASE WHEN fga_outbox.state = 'in_flight' THEN fga_outbox.claimed_generation ELSE NULL END, claimed_at = CASE WHEN fga_outbox.state = 'in_flight' THEN fga_outbox.claimed_at ELSE NULL END,
		              attempts = 0, next_attempt_at = NOW(), last_error = NULL,
		              updated_on = NOW()`
	if _, err := tx.Exec(ctx, q, member.ProgramID, relation, *lfid, markerOperation); err != nil {
		return fmt.Errorf("enqueue program member FGA marker: %w", err)
	}
	return nil
}
