// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package db

import (
	"context"
	"errors"
	"expvar"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

var auditProgramsRefreshed = expvar.NewInt("audit_programs_refreshed")

// queueProgramRefresh asks for a program's search document to be refreshed once tx commits.
// Requests for one program merge into one row.
func queueProgramRefresh(ctx context.Context, tx pgx.Tx, programID string) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO audit_program_refreshes (program_uid) VALUES ($1)
		ON CONFLICT (program_uid) DO UPDATE SET requested_on = clock_timestamp()`, programID); err != nil {
		return fmt.Errorf("queue program %s refresh: %w", programID, err)
	}
	return nil
}

// AuditRefresher captures the refreshes writes queued with queueProgramRefresh. Each refresh runs
// in its own transaction that locks the program row before anything else, so it never inverts the
// lock order of the writes that queued it, and it reads the revision and the document of one
// committed state. A refresh that runs later reads a newer document and gets a later occurred_at.
type AuditRefresher struct {
	pool    *pgxpool.Pool
	capture *AuditCapture
	actor   domain.AuditActor
	batch   int
	logger  *slog.Logger
}

// NewAuditRefresher returns a refresher that records refreshes under Mentorship's service actor.
func NewAuditRefresher(pool *pgxpool.Pool, capture *AuditCapture, actor domain.AuditActor) *AuditRefresher {
	return &AuditRefresher{pool: pool, capture: capture, actor: actor, batch: 50, logger: slog.Default()}
}

// SetLogger replaces the default logger.
func (r *AuditRefresher) SetLogger(logger *slog.Logger) {
	if logger != nil {
		r.logger = logger
	}
}

type queuedRefresh struct {
	programID   string
	requestedOn time.Time
}

// RunOnce captures up to one batch of queued refreshes and returns how many it handled.
func (r *AuditRefresher) RunOnce(ctx context.Context) (int, error) {
	rows, err := r.pool.Query(ctx, `SELECT program_uid::text, requested_on FROM audit_program_refreshes ORDER BY requested_on LIMIT $1`, r.batch)
	if err != nil {
		return 0, fmt.Errorf("read queued program refreshes: %w", err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (queuedRefresh, error) {
		var q queuedRefresh
		return q, row.Scan(&q.programID, &q.requestedOn)
	})
	if err != nil {
		return 0, fmt.Errorf("read queued program refreshes: %w", err)
	}
	ctx = domain.ContextWithAuditActor(ctx, r.actor)
	var firstErr error
	for _, q := range queued {
		if err := r.refresh(ctx, q); err != nil {
			r.logger.ErrorContext(ctx, "program refresh failed; it is retried after the rest of the queue", "program_id", q.programID, "error", err.Error())
			r.requeueLast(ctx, q)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return len(queued), firstErr
}

// requeueLast moves a failed request behind the rest of the queue, so a request that keeps failing
// cannot starve the others.
func (r *AuditRefresher) requeueLast(ctx context.Context, q queuedRefresh) {
	if _, err := r.pool.Exec(ctx, `UPDATE audit_program_refreshes SET requested_on = clock_timestamp() WHERE program_uid = $1 AND requested_on <= $2`, q.programID, q.requestedOn); err != nil {
		r.logger.ErrorContext(ctx, "requeue failed program refresh", "program_id", q.programID, "error", err.Error())
	}
}

func (r *AuditRefresher) refresh(ctx context.Context, q queuedRefresh) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// The program first, as every program write takes it, then the request.
	programExists := true
	err = tx.QueryRow(ctx, `SELECT id FROM programs WHERE id = $1 FOR UPDATE`, q.programID).Scan(new(string))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		programExists = false // deleted since: its deletion event is the last word
	case err != nil:
		return fmt.Errorf("lock program %s for refresh: %w", q.programID, err)
	}
	// Claim the request under the program lock. Every API replica runs a refresher; one that
	// finds the request already cleared by another replica captures nothing. A request queued
	// after this one was read stays for the next round.
	cleared, err := tx.Exec(ctx, `DELETE FROM audit_program_refreshes WHERE program_uid = $1 AND requested_on <= $2`, q.programID, q.requestedOn)
	if err != nil {
		return fmt.Errorf("clear program %s refresh: %w", q.programID, err)
	}
	if cleared.RowsAffected() == 0 {
		return nil
	}
	if programExists {
		if err := reindexProgram(ctx, tx, r.capture, q.programID); err != nil {
			if errors.Is(err, models.ErrProgramWithoutProject) {
				// Can never succeed: drop the request instead of retrying it forever.
				r.logger.WarnContext(ctx, "program has no LF project; its refresh is dropped", "program_id", q.programID)
				return tx.Commit(ctx)
			}
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	auditProgramsRefreshed.Add(1)
	return nil
}

// Run captures queued refreshes every interval until ctx is cancelled.
func (r *AuditRefresher) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if _, err := r.RunOnce(ctx); err != nil {
			r.logger.ErrorContext(ctx, "program refresh round failed", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
