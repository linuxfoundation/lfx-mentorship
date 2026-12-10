// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

//go:build integration

package db

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
)

// Migration 012 makes users.lfid unique ignoring letter case (#499). Legacy rows
// that differ only by case are cut down to one per LFID first: an unused row is
// deleted, a row in use is kept, and among unused ones the most recently updated.
// A quarantined task counts as a use although its table has no foreign keys.
func TestMigration012DropsUnusedCaseDuplicateLFIDs(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	m := migrator(t)
	t.Cleanup(func() {
		// Leave the database at the current schema for the rest of the suite.
		if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
			t.Errorf("restore schema: %v", err)
		}
	})

	if err := m.Migrate(11); err != nil {
		t.Fatalf("step back to schema 11: %v", err)
	}
	const (
		caseDupOlder = "00000000-0000-0000-0000-0000000012a1"
		caseDupNewer = "00000000-0000-0000-0000-0000000012a2"
		usedDupOlder = "00000000-0000-0000-0000-0000000012b1"
		usedDupNewer = "00000000-0000-0000-0000-0000000012b2"
		single       = "00000000-0000-0000-0000-0000000012c1"
		quarDupOlder = "00000000-0000-0000-0000-0000000012d1"
		quarDupNewer = "00000000-0000-0000-0000-0000000012d2"
	)
	older := time.Date(2019, 1, 1, 0, 0, 0, 0, time.UTC)
	newer := time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, lfid, created_on, updated_on) VALUES
		($1, 'CaseDup', $6, $6), ($2, 'casedup', $7, $7),
		($3, 'UsedDup', $6, $6), ($4, 'useddup', $7, $7),
		($5, 'Single', $6, $6),
		($8, 'QuarDup', $6, $6), ($9, 'quardup', $7, $7)`,
		caseDupOlder, caseDupNewer, usedDupOlder, usedDupNewer, single, older, newer, quarDupOlder, quarDupNewer); err != nil {
		t.Fatalf("seed schema-11 rows: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO user_profiles (id, user_id, profile_type) VALUES (gen_random_uuid(), $1, 'mentor')`, usedDupOlder); err != nil {
		t.Fatalf("seed profile: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM quarantined_tasks WHERE assignee_id = $1`, quarDupOlder)
	})
	if _, err := pool.Exec(ctx, `INSERT INTO quarantined_tasks (id, assignee_id, quarantine_reason) VALUES (gen_random_uuid(), $1, 'no application')`, quarDupOlder); err != nil {
		t.Fatalf("seed quarantined task: %v", err)
	}

	if err := m.Migrate(12); err != nil {
		t.Fatalf("apply 012: %v", err)
	}

	rows, err := pool.Query(ctx, `SELECT id::text FROM users ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		kept = append(kept, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{caseDupNewer, usedDupOlder, single, quarDupOlder}; !slices.Equal(kept, want) {
		t.Fatalf("users after 012 = %v; want %v: the newer CaseDup row, the UsedDup and QuarDup rows in use and Single", kept, want)
	}
}
