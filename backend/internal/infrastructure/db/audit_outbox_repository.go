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
)

var auditOutboxStaleDeadLettered = expvar.NewInt("audit_outbox_stale_dead_lettered")

const (
	// auditOutboxStaleClaim is how long a claim may stay in flight before another relay retakes it.
	auditOutboxStaleClaim = "5 minutes"
	// auditOutboxMaxBackoff caps the exponential retry delay.
	auditOutboxMaxBackoff = time.Hour
	// auditOutboxMaxErrorLength bounds last_error; the relay never puts payload values in it.
	auditOutboxMaxErrorLength = 1000
)

// AuditOutboxRepository is the relay's and the operators' access to audit_outbox. Events are
// appended inside the source transaction by appendAuditEvent.
type AuditOutboxRepository struct {
	pool        *pgxpool.Pool
	maxAttempts int
	retryDelay  time.Duration
	clock       func() time.Time
}

// NewAuditOutboxRepository returns a repository with 10 attempts and a one-minute base delay.
func NewAuditOutboxRepository(pool *pgxpool.Pool) *AuditOutboxRepository {
	return &AuditOutboxRepository{pool: pool, maxAttempts: 10, retryDelay: time.Minute, clock: time.Now}
}

// SetMaxAttempts sets the attempts before a row is dead-lettered.
func (r *AuditOutboxRepository) SetMaxAttempts(maxAttempts int) {
	if maxAttempts > 0 {
		r.maxAttempts = maxAttempts
	}
}

// SetRetryDelay sets the base delay that doubles with each failed attempt.
func (r *AuditOutboxRepository) SetRetryDelay(retryDelay time.Duration) {
	if retryDelay > 0 {
		r.retryDelay = retryDelay
	}
}

// appendAuditEvent inserts one frozen event in the caller's transaction.
func appendAuditEvent(ctx context.Context, tx pgx.Tx, record domain.AuditOutboxRecord) error {
	if !record.ObjectType.IsValid() || !record.Origin.IsValid() {
		return fmt.Errorf("append audit event %s: invalid object type or origin", record.EventID)
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO audit_outbox (event_id, object_type, object_uid, program_uid, origin, resource_revision, message)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		record.EventID, record.ObjectType, record.ObjectUID, record.ProgramUID, record.Origin,
		record.ResourceRevision, record.Message)
	if err != nil {
		return fmt.Errorf("append audit event %s: %w", record.EventID, err)
	}
	return nil
}

// auditOutboxDeadLetterStaleQuery dead-letters in-flight rows whose relay stopped after the last
// allowed attempt ($1 is the attempt limit). Rows another transaction holds are skipped, not
// waited on, so cleanup never blocks the claim that follows it.
const auditOutboxDeadLetterStaleQuery = `
	WITH stale AS (
		SELECT id
		FROM audit_outbox
		WHERE state = 'in_flight'
		  AND claimed_at < NOW() - INTERVAL '` + auditOutboxStaleClaim + `'
		  AND attempts >= $1
		FOR UPDATE SKIP LOCKED
	), stale_dead AS (
		UPDATE audit_outbox o
		SET state = 'dead_letter', claimed_at = NULL, last_error = 'relay stopped while in flight'
		FROM stale
		WHERE o.id = stale.id
		RETURNING o.id
	)
	SELECT COUNT(*) FROM stale_dead`

// auditOutboxClaimQuery marks up to $1 due or stale rows in flight ($2 is the attempt limit;
// $3 limits the claim to backfill rows). Backfill rows go first, so a resource's starting state
// reaches the indexer before its later events; within an origin, rows go in capture order.
// UPDATE ... RETURNING does not keep the CTE's order, so the final SELECT restores it.
const auditOutboxClaimQuery = `
	WITH claimed AS (
		SELECT id
		FROM audit_outbox
		WHERE ((state = 'pending' AND next_attempt_at <= NOW())
		    OR (state = 'in_flight'
		        AND claimed_at < NOW() - INTERVAL '` + auditOutboxStaleClaim + `'
		        AND attempts < $2))
		  AND (NOT $3 OR origin = 'backfill')
		ORDER BY (origin <> 'backfill'), id
		FOR UPDATE SKIP LOCKED
		LIMIT $1
	)
	, updated AS (
		UPDATE audit_outbox o
		SET state = 'in_flight', claimed_at = NOW(), attempts = o.attempts + 1, last_error = NULL
		FROM claimed
		WHERE o.id = claimed.id
		RETURNING o.id, o.event_id, o.object_type, o.object_uid, o.program_uid, o.origin,
		          o.resource_revision, o.message, o.attempts, o.claimed_at, o.created_on
	)
	SELECT id, event_id, object_type, object_uid, program_uid, origin,
	       resource_revision, message, attempts, claimed_at, created_on
	FROM updated
	ORDER BY (origin <> 'backfill'), id`

// Claim marks up to limit due rows in flight.
func (r *AuditOutboxRepository) Claim(ctx context.Context, limit int, backfillOnly bool) ([]domain.AuditOutboxRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin audit outbox claim: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var deadLettered int64
	if err := tx.QueryRow(ctx, auditOutboxDeadLetterStaleQuery, r.maxAttempts).Scan(&deadLettered); err != nil {
		return nil, fmt.Errorf("dead-letter stale audit outbox rows: %w", err)
	}
	rows, err := tx.Query(ctx, auditOutboxClaimQuery, limit, r.maxAttempts, backfillOnly)
	if err != nil {
		return nil, fmt.Errorf("claim audit outbox: %w", err)
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.AuditOutboxRecord, error) {
		var record domain.AuditOutboxRecord
		err := row.Scan(&record.ID, &record.EventID, &record.ObjectType, &record.ObjectUID, &record.ProgramUID,
			&record.Origin, &record.ResourceRevision, &record.Message, &record.Attempts, &record.ClaimedAt, &record.CreatedOn)
		return record, err
	})
	if err != nil {
		return nil, fmt.Errorf("read claimed audit outbox rows: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit audit outbox claim: %w", err)
	}
	if deadLettered > 0 {
		auditOutboxStaleDeadLettered.Add(deadLettered)
		slog.Default().ErrorContext(ctx, "dead-lettered stale audit outbox rows", "count", deadLettered)
	}
	return records, nil
}

// MarkSent records the JetStream PubAck of a row this relay still holds.
func (r *AuditOutboxRepository) MarkSent(ctx context.Context, record domain.AuditOutboxRecord) (bool, error) {
	command, err := r.pool.Exec(ctx, `
		UPDATE audit_outbox
		SET state = 'sent', sent_on = NOW(), claimed_at = NULL
		WHERE id = $1 AND state = 'in_flight' AND claimed_at IS NOT DISTINCT FROM $2`,
		record.ID, record.ClaimedAt)
	if err != nil {
		return false, fmt.Errorf("mark audit event %s sent: %w", record.EventID, err)
	}
	return command.RowsAffected() == 1, nil
}

// MarkRetry schedules another attempt with exponential backoff, or dead-letters the row once it
// has used its attempts.
func (r *AuditOutboxRepository) MarkRetry(ctx context.Context, record domain.AuditOutboxRecord, reason string) (bool, bool, error) {
	if len(reason) > auditOutboxMaxErrorLength {
		reason = reason[:auditOutboxMaxErrorLength]
	}
	var state domain.AuditOutboxState
	err := r.pool.QueryRow(ctx, `
		UPDATE audit_outbox
		SET state = CASE WHEN attempts >= $3 THEN 'dead_letter' ELSE 'pending' END,
		    next_attempt_at = $4, claimed_at = NULL, last_error = $5
		WHERE id = $1 AND state = 'in_flight' AND claimed_at IS NOT DISTINCT FROM $2
		RETURNING state`,
		record.ID, record.ClaimedAt, r.maxAttempts, r.clock().Add(r.backoff(record.Attempts)), reason).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("mark audit event %s for retry: %w", record.EventID, err)
	}
	return true, state == domain.AuditOutboxDeadLetter, nil
}

// Release returns a claimed row this relay never attempted to pending, giving back the attempt the
// claim counted, so a pause (for example a missing token) does not use up its retries.
func (r *AuditOutboxRepository) Release(ctx context.Context, record domain.AuditOutboxRecord) (bool, error) {
	command, err := r.pool.Exec(ctx, `
		UPDATE audit_outbox
		SET state = 'pending', attempts = GREATEST(attempts - 1, 0), claimed_at = NULL, next_attempt_at = NOW()
		WHERE id = $1 AND state = 'in_flight' AND claimed_at IS NOT DISTINCT FROM $2`,
		record.ID, record.ClaimedAt)
	if err != nil {
		return false, fmt.Errorf("release audit event %s: %w", record.EventID, err)
	}
	return command.RowsAffected() == 1, nil
}

// backoff doubles the base delay with each attempt, up to auditOutboxMaxBackoff.
func (r *AuditOutboxRepository) backoff(attempts int) time.Duration {
	delay := r.retryDelay
	for i := 1; i < attempts && delay < auditOutboxMaxBackoff; i++ {
		delay *= 2
	}
	return min(delay, auditOutboxMaxBackoff)
}

// Requeue returns one retained dead_letter or sent event to pending, keeping its original bytes.
func (r *AuditOutboxRepository) Requeue(ctx context.Context, eventID string) (bool, error) {
	command, err := r.pool.Exec(ctx, auditRequeueSet+` WHERE event_id = $1 AND state IN ('dead_letter', 'sent')`, eventID)
	if err != nil {
		return false, fmt.Errorf("requeue audit event %s: %w", eventID, err)
	}
	return command.RowsAffected() == 1, nil
}

// RequeueProgramSince returns every retained event of a program captured at or after since.
func (r *AuditOutboxRepository) RequeueProgramSince(ctx context.Context, programUID string, since time.Time) (int64, error) {
	command, err := r.pool.Exec(ctx, auditRequeueSet+`
		WHERE program_uid = $1 AND created_on >= $2 AND state IN ('dead_letter', 'sent')`, programUID, since)
	if err != nil {
		return 0, fmt.Errorf("requeue audit events for program %s: %w", programUID, err)
	}
	return command.RowsAffected(), nil
}

const auditRequeueSet = `
	UPDATE audit_outbox
	SET state = 'pending', attempts = 0, next_attempt_at = NOW(), claimed_at = NULL,
	    sent_on = NULL, last_error = NULL`

// PruneSent deletes up to limit sent rows acknowledged before olderThan, in one batch. Each
// resource's newest backfill stays: audit-bootstrap skips a resource that has one, and --verify
// checks it, so pruning it would make a rerun register the resource again and verify report it.
// A refresh's newer backfill makes the older one prunable.
func (r *AuditOutboxRepository) PruneSent(ctx context.Context, olderThan time.Time, limit int) (int64, error) {
	if limit <= 0 {
		limit = 1000
	}
	command, err := r.pool.Exec(ctx, `
		DELETE FROM audit_outbox
		WHERE id IN (
			SELECT o.id FROM audit_outbox o
			WHERE o.state = 'sent' AND o.sent_on < $1
			  AND (o.origin <> 'backfill' OR EXISTS (
			    SELECT 1 FROM audit_outbox newer
			    WHERE newer.origin = 'backfill' AND newer.object_type = o.object_type
			      AND newer.object_uid = o.object_uid AND newer.id > o.id))
			ORDER BY o.id
			FOR UPDATE SKIP LOCKED
			LIMIT $2
		)`, olderThan, limit)
	if err != nil {
		return 0, fmt.Errorf("prune sent audit events: %w", err)
	}
	return command.RowsAffected(), nil
}

// Stats counts rows per state, with the capture time of the oldest.
func (r *AuditOutboxRepository) Stats(ctx context.Context) ([]domain.AuditOutboxStats, error) {
	rows, err := r.pool.Query(ctx, `SELECT state, COUNT(*), MIN(created_on) FROM audit_outbox GROUP BY state ORDER BY state`)
	if err != nil {
		return nil, fmt.Errorf("audit outbox stats: %w", err)
	}
	stats, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.AuditOutboxStats, error) {
		var s domain.AuditOutboxStats
		err := row.Scan(&s.State, &s.Count, &s.Oldest)
		return s, err
	})
	if err != nil {
		return nil, fmt.Errorf("read audit outbox stats: %w", err)
	}
	return stats, nil
}

var _ domain.AuditOutboxRepository = (*AuditOutboxRepository)(nil)
