// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/linuxfoundation/lfx-v2-indexer-service/pkg/types"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
)

// programAuditState is a program as one audit event records it: its snapshot and its current
// search document, which is exactly today's ProgramIndexDocument (spec FR-014).
type programAuditState struct {
	program  *models.Program
	snapshot models.ProgramSnapshot
	document ProgramIndexDocument
}

// loadProgramAuditState reads a program inside tx. It returns nil when the program does not exist,
// or when capture is off and nothing needs recording.
func loadProgramAuditState(ctx context.Context, tx pgx.Tx, capture *AuditCapture, id string) (*programAuditState, error) {
	if !capture.Enabled() {
		return nil, nil
	}
	program, err := scanProgram(tx.QueryRow(ctx, `SELECT`+programSelectCols+programsWithFundingFrom+` WHERE programs.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load program %s for audit: %w", id, err)
	}
	document, err := programIndexDocument(ctx, tx, program)
	if err != nil {
		return nil, err
	}
	snapshot, err := models.NewProgramSnapshot(program, document.Skills)
	if err != nil {
		return nil, err
	}
	return &programAuditState{program: program, snapshot: snapshot, document: document}, nil
}

// lockProgramForAudit takes the program row lock and loads its state, so the before-state of a
// change cannot move under it.
func lockProgramForAudit(ctx context.Context, tx pgx.Tx, capture *AuditCapture, id string) (*programAuditState, error) {
	if !capture.Enabled() {
		return nil, nil
	}
	if err := tx.QueryRow(ctx, `SELECT id FROM programs WHERE id = $1 FOR UPDATE`, id).Scan(new(string)); errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("lock program %s for audit: %w", id, err)
	}
	return loadProgramAuditState(ctx, tx, capture, id)
}

// recordProgramChange records one program mutation. before is nil for a creation and after is nil
// for a deletion; an update with no before-state (the program did not exist) records nothing.
func recordProgramChange(ctx context.Context, tx pgx.Tx, capture *AuditCapture, action audit.Action, before, after *programAuditState) error {
	if !capture.Enabled() || (action != audit.ActionCreated && before == nil) || (action != audit.ActionDeleted && after == nil) {
		return nil
	}
	current := after
	if current == nil {
		current = before
	}
	change := auditChange{
		ObjectType:     domain.AuditObjectProgram,
		ObjectUID:      current.program.ID,
		ProgramUID:     current.program.ID,
		Origin:         domain.AuditOriginMutation,
		Action:         action,
		IndexingConfig: newProgramAuditIndexConfig(current.program),
	}
	if before != nil {
		change.Before = before.snapshot
		change.DataBefore = before.document
		change.ScopeBefore = programScope(before.program)
	}
	if after != nil {
		change.After = after.snapshot
		change.Data = after.document
		change.ScopeAfter = programScope(after.program)
	}
	return capture.Record(ctx, tx, change)
}

// finishProgramUpdate records a program update when capture is on, and queues the legacy index
// refresh when it is off. before is the state lockProgramForAudit read before the write.
func finishProgramUpdate(ctx context.Context, tx pgx.Tx, capture *AuditCapture, id string, before *programAuditState) error {
	if !capture.Enabled() {
		return enqueueProgramIndexByID(ctx, tx, capture, id)
	}
	after, err := loadProgramAuditState(ctx, tx, capture, id)
	if err != nil {
		return err
	}
	return recordProgramChange(ctx, tx, capture, audit.ActionUpdated, before, after)
}

// reindexProgram captures a refresh of a program's search document, which adds no history. The
// caller holds the program row lock (AuditRefresher), so the revision Record reads and the document
// read here describe the same committed state.
func reindexProgram(ctx context.Context, tx pgx.Tx, capture *AuditCapture, id string) error {
	if !capture.Enabled() {
		return nil
	}
	// A refresh carries no snapshot, so only the program and its document are read.
	program, err := scanProgram(tx.QueryRow(ctx, `SELECT`+programSelectCols+programsWithFundingFrom+` WHERE programs.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load program %s for refresh: %w", id, err)
	}
	scope := programScope(program)
	if len(scope) == 0 {
		// An indexed event needs the program's project scope. The bootstrap dry run lists these.
		return fmt.Errorf("refresh program %s: %w", id, models.ErrProgramWithoutProject)
	}
	document, err := programIndexDocument(ctx, tx, program)
	if err != nil {
		return err
	}
	state := &programAuditState{program: program, document: document}
	return capture.Record(ctx, tx, auditChange{
		ObjectType:     domain.AuditObjectProgram,
		ObjectUID:      id,
		ProgramUID:     id,
		Origin:         domain.AuditOriginReindex,
		Action:         audit.ActionUpdated,
		Data:           state.document,
		IndexingConfig: newProgramAuditIndexConfig(state.program),
		ScopeAfter:     programScope(state.program),
	})
}

func programScope(program *models.Program) []string {
	if program.ProjectUID == nil || *program.ProjectUID == "" {
		return nil
	}
	return []string{"project:" + *program.ProjectUID}
}

// newProgramAuditIndexConfig is NewProgramIndexConfig in the indexer's typed form, so program
// search keeps its access, tags and parent unchanged (spec FR-014).
func newProgramAuditIndexConfig(program *models.Program) *types.IndexingConfig {
	status := string(program.Status)
	public := program.Status == models.ProgramStatusPublished
	config := &types.IndexingConfig{
		ObjectID:             program.ID,
		Public:               &public,
		AccessCheckObject:    programRef(program.ID),
		AccessCheckRelation:  "viewer",
		HistoryCheckObject:   programRef(program.ID),
		HistoryCheckRelation: auditorRelation,
		SortName:             program.Name,
		NameAndAliases:       []string{program.Name, program.Slug},
		Tags:                 []string{"status:" + status},
	}
	if program.ProjectUID != nil {
		config.ParentRefs = []string{"project:" + *program.ProjectUID}
		config.Tags = []string{"status:" + status, "project_uid:" + *program.ProjectUID}
	}
	return config
}

// recordProgramCreated records a new program, and each term created with it in the same
// transaction (program enrollment).
func (r *ProgramRepository) recordProgramCreated(ctx context.Context, tx pgx.Tx, programID string, termIDs []string) error {
	after, err := loadProgramAuditState(ctx, tx, r.audit, programID)
	if err != nil {
		return err
	}
	if err := recordProgramChange(ctx, tx, r.audit, audit.ActionCreated, nil, after); err != nil {
		return err
	}
	// The creator's Program Admin membership, added with the program.
	members, err := loadProgramMembersForAudit(ctx, tx, r.audit, programID)
	if err != nil {
		return err
	}
	for _, member := range members {
		if err := recordMemberChange(ctx, tx, r.audit, audit.ActionCreated, nil, member); err != nil {
			return err
		}
	}
	for _, termID := range termIDs {
		term, err := loadTermForAudit(ctx, tx, r.audit, termID)
		if err != nil {
			return err
		}
		if err := recordTermChange(ctx, tx, r.audit, audit.ActionCreated, nil, term); err != nil {
			return err
		}
	}
	return nil
}
