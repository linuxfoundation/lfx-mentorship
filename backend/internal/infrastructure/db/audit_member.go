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
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
)

// memberAuditState is a membership as one audit event records it, with its LF username, which the
// member row does not hold.
type memberAuditState struct {
	member   *models.ProgramMember
	username *string
}

// memberState pairs a membership read in tx with its LF username. It returns nil when capture is
// off or member is nil.
func memberState(ctx context.Context, tx pgx.Tx, capture *AuditCapture, member *models.ProgramMember) (*memberAuditState, error) {
	if !capture.Enabled() || member == nil {
		return nil, nil
	}
	if member.UserID == "" {
		return &memberAuditState{member: member}, nil
	}
	var lfid *string
	if err := tx.QueryRow(ctx, `SELECT lfid FROM users WHERE id = $1`, member.UserID).Scan(&lfid); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("load LF username of member %s: %w", member.ID, err)
	}
	return &memberAuditState{member: member, username: lfid}, nil
}

// loadMemberState reads and locks a membership in tx for an audit event.
func loadMemberState(ctx context.Context, tx pgx.Tx, capture *AuditCapture, id string) (*memberAuditState, error) {
	if !capture.Enabled() {
		return nil, nil
	}
	member, err := scanProgramMember(tx.QueryRow(ctx, `SELECT `+programMemberCols+` FROM program_members WHERE id = $1 FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load member %s for audit: %w", id, err)
	}
	return memberState(ctx, tx, capture, member)
}

// loadProgramMembersForAudit reads and locks every membership of a program, in ID order, for a
// program deletion. The caller holds the program lock.
func loadProgramMembersForAudit(ctx context.Context, tx pgx.Tx, capture *AuditCapture, programID string) ([]*memberAuditState, error) {
	if !capture.Enabled() {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT `+programMemberCols+` FROM program_members WHERE program_id = $1 ORDER BY id FOR UPDATE`, programID)
	if err != nil {
		return nil, fmt.Errorf("load members of program %s for audit: %w", programID, err)
	}
	members, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*models.ProgramMember, error) { return scanProgramMember(row) })
	if err != nil {
		return nil, fmt.Errorf("load members of program %s for audit: %w", programID, err)
	}
	states := make([]*memberAuditState, 0, len(members))
	for _, member := range members {
		state, err := memberState(ctx, tx, capture, member)
		if err != nil {
			return nil, err
		}
		states = append(states, state)
	}
	return states, nil
}

// recordMemberChange records one membership mutation. before is nil for a creation and after is
// nil for a deletion.
func recordMemberChange(ctx context.Context, tx pgx.Tx, capture *AuditCapture, action audit.Action, before, after *memberAuditState) error {
	if !capture.Enabled() || (action != audit.ActionCreated && before == nil) || (action != audit.ActionDeleted && after == nil) {
		return nil
	}
	current := after
	if current == nil {
		current = before
	}
	scope := []string{programRef(current.member.ProgramID)}
	change := auditChange{
		ObjectType:     domain.AuditObjectProgramMember,
		ObjectUID:      current.member.ID,
		ProgramUID:     current.member.ProgramID,
		Origin:         domain.AuditOriginMutation,
		Action:         action,
		IndexingConfig: NewProgramMemberIndexConfig(current.member),
	}
	if before != nil {
		change.Before = models.NewProgramMemberSnapshot(before.member, before.username)
		change.DataBefore = NewProgramMemberIndexDocument(before.member, before.username)
		change.ScopeBefore = scope
	}
	if after != nil {
		change.After = models.NewProgramMemberSnapshot(after.member, after.username)
		change.Data = NewProgramMemberIndexDocument(after.member, after.username)
		change.ScopeAfter = scope
	}
	return capture.Record(ctx, tx, change)
}

// reindexMembersOfUser refreshes the search documents of a user's memberships after their LF
// username changed: copied data, so no history. It locks the memberships first, so each revision
// Record reads matches the document read here.
func reindexMembersOfUser(ctx context.Context, tx pgx.Tx, capture *AuditCapture, userID string) error {
	if !capture.Enabled() {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT `+programMemberCols+` FROM program_members WHERE user_id = $1 ORDER BY id FOR UPDATE`, userID)
	if err != nil {
		return fmt.Errorf("load memberships of user %s: %w", userID, err)
	}
	members, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*models.ProgramMember, error) { return scanProgramMember(row) })
	if err != nil {
		return fmt.Errorf("load memberships of user %s: %w", userID, err)
	}
	for _, member := range members {
		state, err := memberState(ctx, tx, capture, member)
		if err != nil {
			return err
		}
		if err := capture.Record(ctx, tx, auditChange{
			ObjectType:     domain.AuditObjectProgramMember,
			ObjectUID:      member.ID,
			ProgramUID:     member.ProgramID,
			Origin:         domain.AuditOriginReindex,
			Action:         audit.ActionUpdated,
			Data:           NewProgramMemberIndexDocument(member, state.username),
			IndexingConfig: NewProgramMemberIndexConfig(member),
			ScopeAfter:     []string{programRef(member.ProgramID)},
		}); err != nil {
			return err
		}
	}
	return nil
}
