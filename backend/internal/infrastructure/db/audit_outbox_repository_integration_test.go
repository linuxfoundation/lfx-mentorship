// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

//go:build integration

package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
)

const auditTestProgram = "00000000-0000-0000-0000-0000000000a1"

// appendTestAuditEvents inserts n events of one origin and returns their event IDs. batch keeps
// the IDs of separate calls in one test distinct.
func appendTestAuditEvents(t *testing.T, pool *pgxpool.Pool, batch string, origin domain.AuditOrigin, n int) []string {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		eventID := fmt.Sprintf("%s-%s-%s-%03d", t.Name(), batch, origin, i)
		if len(eventID) > 120 {
			eventID = eventID[len(eventID)-120:]
		}
		err := appendAuditEvent(ctx, tx, domain.AuditOutboxRecord{
			EventID: eventID, ObjectType: domain.AuditObjectProgram, ObjectUID: auditTestProgram,
			ProgramUID: auditTestProgram, Origin: origin, ResourceRevision: 1,
			Message: json.RawMessage(fmt.Sprintf(`{"event":%q}`, eventID)),
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, eventID)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return ids
}

func auditState(t *testing.T, pool *pgxpool.Pool, eventID string) (state string, attempts int) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `SELECT state, attempts FROM audit_outbox WHERE event_id = $1`, eventID).Scan(&state, &attempts); err != nil {
		t.Fatalf("read audit event %s: %v", eventID, err)
	}
	return state, attempts
}

func TestAuditOutboxIntegration_ConcurrentClaimsDoNotOverlap(t *testing.T) {
	pool := integrationPool(t)
	repo := NewAuditOutboxRepository(pool)
	appendTestAuditEvents(t, pool, "a", domain.AuditOriginMutation, 20)

	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			records, err := repo.Claim(context.Background(), 10, false)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, record := range records {
				seen[record.EventID]++
			}
		}()
	}
	wg.Wait()
	if len(seen) != 20 {
		t.Fatalf("claimed %d distinct events; want 20", len(seen))
	}
	for eventID, count := range seen {
		if count != 1 {
			t.Fatalf("event %s claimed %d times", eventID, count)
		}
	}
}

func TestAuditOutboxIntegration_BackfillFirstAndBackfillOnly(t *testing.T) {
	pool := integrationPool(t)
	repo := NewAuditOutboxRepository(pool)
	mutations := appendTestAuditEvents(t, pool, "a", domain.AuditOriginMutation, 2)
	backfills := appendTestAuditEvents(t, pool, "a", domain.AuditOriginBackfill, 2)

	records, err := repo.Claim(context.Background(), 10, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 || records[0].EventID != backfills[0] || records[1].EventID != backfills[1] {
		t.Fatalf("backfill-only claim = %+v; want the two backfills in order", records)
	}
	for _, record := range records {
		if ok, err := repo.MarkSent(context.Background(), record); err != nil || !ok {
			t.Fatalf("MarkSent(%s) = (%v, %v)", record.EventID, ok, err)
		}
	}
	appendTestAuditEvents(t, pool, "b", domain.AuditOriginBackfill, 1)
	records, err = repo.Claim(context.Background(), 10, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 3 || records[0].Origin != domain.AuditOriginBackfill || records[1].EventID != mutations[0] {
		t.Fatalf("full claim order = %+v; want the new backfill, then the mutations", records)
	}
}

func TestAuditOutboxIntegration_RetryThenDeadLetter(t *testing.T) {
	pool := integrationPool(t)
	repo := NewAuditOutboxRepository(pool)
	repo.SetMaxAttempts(2)
	repo.SetRetryDelay(time.Millisecond)
	repo.clock = func() time.Time { return time.Now().Add(-time.Hour) } // retries are due at once
	eventID := appendTestAuditEvents(t, pool, "a", domain.AuditOriginMutation, 1)[0]

	for attempt := 1; attempt <= 2; attempt++ {
		records, err := repo.Claim(context.Background(), 1, false)
		if err != nil || len(records) != 1 {
			t.Fatalf("attempt %d claim = (%v, %v)", attempt, records, err)
		}
		acknowledged, deadLettered, err := repo.MarkRetry(context.Background(), records[0], "indexer publish: timeout")
		if err != nil || !acknowledged {
			t.Fatalf("attempt %d MarkRetry = (%v, %v)", attempt, acknowledged, err)
		}
		if deadLettered != (attempt == 2) {
			t.Fatalf("attempt %d deadLettered = %v", attempt, deadLettered)
		}
	}
	if state, attempts := auditState(t, pool, eventID); state != "dead_letter" || attempts != 2 {
		t.Fatalf("final state = %s after %d attempts; want dead_letter after 2", state, attempts)
	}
	var lastError string
	if err := pool.QueryRow(context.Background(), `SELECT last_error FROM audit_outbox WHERE event_id = $1`, eventID).Scan(&lastError); err != nil || lastError != "indexer publish: timeout" {
		t.Fatalf("last_error = %q (%v)", lastError, err)
	}
	if records, err := repo.Claim(context.Background(), 1, false); err != nil || len(records) != 0 {
		t.Fatalf("a dead letter was claimed again: %v (%v)", records, err)
	}
}

func TestAuditOutboxIntegration_MarkSentRequiresTheCurrentClaim(t *testing.T) {
	pool := integrationPool(t)
	repo := NewAuditOutboxRepository(pool)
	appendTestAuditEvents(t, pool, "a", domain.AuditOriginMutation, 1)
	records, err := repo.Claim(context.Background(), 1, false)
	if err != nil || len(records) != 1 {
		t.Fatalf("claim = (%v, %v)", records, err)
	}
	stale := records[0]
	other := time.Now().Add(-time.Minute)
	stale.ClaimedAt = &other
	if ok, err := repo.MarkSent(context.Background(), stale); err != nil || ok {
		t.Fatalf("MarkSent with a stale claim = (%v, %v); want not acknowledged", ok, err)
	}
	if ok, err := repo.MarkSent(context.Background(), records[0]); err != nil || !ok {
		t.Fatalf("MarkSent = (%v, %v)", ok, err)
	}
}

func TestAuditOutboxIntegration_PruneKeepsUnsentRows(t *testing.T) {
	pool := integrationPool(t)
	repo := NewAuditOutboxRepository(pool)
	ids := appendTestAuditEvents(t, pool, "a", domain.AuditOriginMutation, 4)
	ctx := context.Background()
	// ids[0]: old sent (pruned); ids[1]: recent sent; ids[2]: dead letter; ids[3]: pending.
	for _, stmt := range []struct {
		sql string
		id  string
	}{
		{`UPDATE audit_outbox SET state = 'sent', sent_on = NOW() - interval '40 days' WHERE event_id = $1`, ids[0]},
		{`UPDATE audit_outbox SET state = 'sent', sent_on = NOW() WHERE event_id = $1`, ids[1]},
		{`UPDATE audit_outbox SET state = 'dead_letter' WHERE event_id = $1`, ids[2]},
	} {
		if _, err := pool.Exec(ctx, stmt.sql, stmt.id); err != nil {
			t.Fatal(err)
		}
	}
	pruned, err := repo.PruneSent(ctx, time.Now().Add(-30*24*time.Hour), 1000)
	if err != nil || pruned != 1 {
		t.Fatalf("PruneSent = (%d, %v); want 1", pruned, err)
	}
	var remaining int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM audit_outbox`).Scan(&remaining); err != nil || remaining != 3 {
		t.Fatalf("remaining rows = %d (%v); want 3", remaining, err)
	}
	stats, err := repo.Stats(ctx)
	if err != nil || len(stats) != 3 {
		t.Fatalf("Stats = (%v, %v); want three states", stats, err)
	}
}

func TestAuditOutboxIntegration_PruneKeepsTheNewestBackfill(t *testing.T) {
	pool := integrationPool(t)
	repo := NewAuditOutboxRepository(pool)
	backfills := appendTestAuditEvents(t, pool, "b", domain.AuditOriginBackfill, 2)
	mutation := appendTestAuditEvents(t, pool, "m", domain.AuditOriginMutation, 1)[0]
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE audit_outbox SET state = 'sent', sent_on = NOW() - interval '40 days'`); err != nil {
		t.Fatal(err)
	}
	pruned, err := repo.PruneSent(ctx, time.Now().Add(-30*24*time.Hour), 1000)
	if err != nil || pruned != 2 {
		t.Fatalf("PruneSent = (%d, %v); want the older backfill and the mutation", pruned, err)
	}
	for id, want := range map[string]string{backfills[0]: "", backfills[1]: "sent", mutation: ""} {
		var state string
		err := pool.QueryRow(ctx, `SELECT state FROM audit_outbox WHERE event_id = $1`, id).Scan(&state)
		if errors.Is(err, pgx.ErrNoRows) {
			err = nil
		}
		if err != nil || state != want {
			t.Fatalf("%s state = %q (%v); want %q", id, state, err, want)
		}
	}
}

func TestAuditOutboxIntegration_RequeueKeepsTheOriginalEvent(t *testing.T) {
	pool := integrationPool(t)
	repo := NewAuditOutboxRepository(pool)
	ids := appendTestAuditEvents(t, pool, "a", domain.AuditOriginMutation, 3)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE audit_outbox SET state = 'sent', sent_on = NOW() WHERE event_id = $1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE audit_outbox SET state = 'dead_letter', attempts = 10 WHERE event_id = $1`, ids[1]); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids[:2] {
		if ok, err := repo.Requeue(ctx, id); err != nil || !ok {
			t.Fatalf("Requeue(%s) = (%v, %v)", id, ok, err)
		}
		if state, attempts := auditState(t, pool, id); state != "pending" || attempts != 0 {
			t.Fatalf("%s after requeue = %s/%d; want pending/0", id, state, attempts)
		}
		var message string
		if err := pool.QueryRow(ctx, `SELECT message::text FROM audit_outbox WHERE event_id = $1`, id).Scan(&message); err != nil {
			t.Fatal(err)
		}
		if message != fmt.Sprintf(`{"event": %q}`, id) {
			t.Fatalf("message after requeue = %s", message)
		}
	}
	if ok, err := repo.Requeue(ctx, ids[2]); err != nil || ok {
		t.Fatalf("Requeue of a pending event = (%v, %v); want no change", ok, err)
	}
	// The relay claims the requeued sent event again, unchanged: same event ID, same message.
	claimed, err := repo.Claim(ctx, 10, false)
	if err != nil || len(claimed) != 3 || claimed[0].EventID != ids[0] {
		t.Fatalf("Claim after requeue = %+v, %v; want the requeued sent event first", claimed, err)
	}
	if got, want := string(claimed[0].Message), fmt.Sprintf(`{"event": %q}`, ids[0]); got != want {
		t.Fatalf("claimed message = %s; want the original %s", got, want)
	}
	if _, err := pool.Exec(ctx, `UPDATE audit_outbox SET state = 'sent', sent_on = NOW()`); err != nil {
		t.Fatal(err)
	}
	if n, err := repo.RequeueProgramSince(ctx, auditTestProgram, time.Now().Add(-time.Hour)); err != nil || n != 3 {
		t.Fatalf("RequeueProgramSince = (%d, %v); want 3", n, err)
	}
}

func TestAuditOutboxIntegration_StaleClaimsAtTheAttemptLimit(t *testing.T) {
	pool := integrationPool(t)
	repo := NewAuditOutboxRepository(pool)
	repo.SetMaxAttempts(3)
	ids := appendTestAuditEvents(t, pool, "a", domain.AuditOriginMutation, 2)
	ctx := context.Background()
	// A relay stopped after claiming both: one has an attempt left, the other used its last.
	for i, attempts := range []int{2, 3} {
		if _, err := pool.Exec(ctx, `UPDATE audit_outbox SET state = 'in_flight', attempts = $2, claimed_at = NOW() - interval '10 minutes' WHERE event_id = $1`, ids[i], attempts); err != nil {
			t.Fatal(err)
		}
	}
	before := auditOutboxStaleDeadLettered.Value()
	records, err := repo.Claim(ctx, 10, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].EventID != ids[0] || records[0].Attempts != 3 {
		t.Fatalf("claimed = %+v; want only %s, on its third attempt", records, ids[0])
	}
	if state, attempts := auditState(t, pool, ids[1]); state != "dead_letter" || attempts != 3 {
		t.Fatalf("%s = %s/%d; want dead_letter after 3 attempts", ids[1], state, attempts)
	}
	if got := auditOutboxStaleDeadLettered.Value() - before; got != 1 {
		t.Fatalf("stale dead-letter counter moved by %d; want 1", got)
	}
}

func TestAuditOutboxIntegration_ReleaseGivesBackTheAttempt(t *testing.T) {
	pool := integrationPool(t)
	repo := NewAuditOutboxRepository(pool)
	eventID := appendTestAuditEvents(t, pool, "a", domain.AuditOriginMutation, 1)[0]
	records, err := repo.Claim(context.Background(), 1, false)
	if err != nil || len(records) != 1 {
		t.Fatalf("claim = (%v, %v)", records, err)
	}
	if ok, err := repo.Release(context.Background(), records[0]); err != nil || !ok {
		t.Fatalf("Release = (%v, %v)", ok, err)
	}
	if state, attempts := auditState(t, pool, eventID); state != "pending" || attempts != 0 {
		t.Fatalf("after release = %s/%d; want pending/0", state, attempts)
	}
	if ok, err := repo.Release(context.Background(), records[0]); err != nil || ok {
		t.Fatalf("second Release = (%v, %v); want no change", ok, err)
	}
}

func TestAuditOutboxIntegration_StaleCleanupSkipsLockedRows(t *testing.T) {
	pool := integrationPool(t)
	repo := NewAuditOutboxRepository(pool)
	repo.SetMaxAttempts(3)
	ids := appendTestAuditEvents(t, pool, "a", domain.AuditOriginMutation, 2)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE audit_outbox SET state = 'in_flight', attempts = 3, claimed_at = NOW() - interval '10 minutes' WHERE event_id = $1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	// Another transaction holds the exhausted stale row.
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `SELECT id FROM audit_outbox WHERE event_id = $1 FOR UPDATE`, ids[0]); err != nil {
		t.Fatal(err)
	}
	claimCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	records, err := repo.Claim(claimCtx, 10, false)
	if err != nil {
		t.Fatalf("Claim blocked or failed while a stale row was locked: %v", err)
	}
	if len(records) != 1 || records[0].EventID != ids[1] {
		t.Fatalf("claimed = %+v; want the ready row %s", records, ids[1])
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Claim(ctx, 10, false); err != nil {
		t.Fatal(err)
	}
	if state, _ := auditState(t, pool, ids[0]); state != "dead_letter" {
		t.Fatalf("stale row after the lock is released = %s; want dead_letter", state)
	}
}
