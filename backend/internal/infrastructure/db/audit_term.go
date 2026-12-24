// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package db

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
)

// loadTermForAudit reads a term inside tx for an audit event. It returns nil when the term does
// not exist, or when capture is off.
func loadTermForAudit(ctx context.Context, tx pgx.Tx, capture *AuditCapture, id string) (*models.ProgramTerm, error) {
	if !capture.Enabled() {
		return nil, nil
	}
	term, err := scanProgramTerm(tx.QueryRow(ctx, `SELECT`+programTermCols+` FROM program_terms WHERE id = $1 FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load term %s for audit: %w", id, err)
	}
	return term, nil
}

// loadProgramTermsForAudit reads and locks every term of a program, in ID order, for a program
// deletion or a bulk term edit. The caller holds the program lock, which is always taken first.
// Holding the term locks until the diff is recorded keeps a concurrent edit of one of those terms
// from showing up in the diff under the bulk editor's actor.
func loadProgramTermsForAudit(ctx context.Context, tx pgx.Tx, capture *AuditCapture, programID string) ([]*models.ProgramTerm, error) {
	if !capture.Enabled() {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT`+programTermCols+` FROM program_terms WHERE program_id = $1 ORDER BY id FOR UPDATE`, programID)
	if err != nil {
		return nil, fmt.Errorf("load terms of program %s for audit: %w", programID, err)
	}
	terms, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*models.ProgramTerm, error) { return scanProgramTerm(row) })
	if err != nil {
		return nil, fmt.Errorf("load terms of program %s for audit: %w", programID, err)
	}
	return terms, nil
}

// recordTermChange records one term mutation. before is nil for a creation and after is nil for a
// deletion. A soft delete is an update to status deleted.
func recordTermChange(ctx context.Context, tx pgx.Tx, capture *AuditCapture, action audit.Action, before, after *models.ProgramTerm) error {
	if !capture.Enabled() || (action != audit.ActionCreated && before == nil) || (action != audit.ActionDeleted && after == nil) {
		return nil
	}
	current := after
	if current == nil {
		current = before
	}
	scope := []string{programRef(current.ProgramID)}
	change := auditChange{
		ObjectType:     domain.AuditObjectProgramTerm,
		ObjectUID:      current.ID,
		ProgramUID:     current.ProgramID,
		Origin:         domain.AuditOriginMutation,
		Action:         action,
		IndexingConfig: NewProgramTermIndexConfig(current),
	}
	if before != nil {
		change.Before = models.NewProgramTermSnapshot(before)
		change.DataBefore = NewProgramTermIndexDocument(before)
		change.ScopeBefore = scope
	}
	if after != nil {
		change.After = models.NewProgramTermSnapshot(after)
		change.Data = NewProgramTermIndexDocument(after)
		change.ScopeAfter = scope
	}
	return capture.Record(ctx, tx, change)
}

// termIDsOfProgram is the set of a program's term IDs, used to tell which terms a bulk edit added.
func termIDsOfProgram(ctx context.Context, tx pgx.Tx, capture *AuditCapture, programID string) (map[string]*models.ProgramTerm, error) {
	terms, err := loadProgramTermsForAudit(ctx, tx, capture, programID)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*models.ProgramTerm, len(terms))
	for _, term := range terms {
		byID[term.ID] = term
	}
	return byID, nil
}

// recordTermDiff records the term changes between two reads of a program's terms: new terms are
// created, changed terms updated, and terms gone from the second read deleted. Unchanged terms
// record nothing, because their snapshots and documents are equal.
func recordTermDiff(ctx context.Context, tx pgx.Tx, capture *AuditCapture, before, after map[string]*models.ProgramTerm) error {
	if !capture.Enabled() {
		return nil
	}
	for _, id := range sortedTermIDs(after) {
		if previous, ok := before[id]; ok {
			if err := recordTermChange(ctx, tx, capture, audit.ActionUpdated, previous, after[id]); err != nil {
				return err
			}
			continue
		}
		if err := recordTermChange(ctx, tx, capture, audit.ActionCreated, nil, after[id]); err != nil {
			return err
		}
	}
	for _, id := range sortedTermIDs(before) {
		if _, ok := after[id]; !ok {
			if err := recordTermChange(ctx, tx, capture, audit.ActionDeleted, before[id], nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func sortedTermIDs(terms map[string]*models.ProgramTerm) []string {
	ids := make([]string, 0, len(terms))
	for id := range terms {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
