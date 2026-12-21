// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

//go:build integration

package db

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

// sqlTermAcceptsApplications must open and close a term's window at the same instants as
// ProgramTerm.AcceptsApplications: from 00:00 UTC on the start date until 12:00 UTC the day after
// the end date, whatever time of day either date was stored with. NOW() is swapped for a parameter so
// the boundaries can be pinned.
func TestProgramRepositoryIntegration_TermAcceptsApplicationsMatchesModel(t *testing.T) {
	pool := integrationPool(t)
	f := seedIntegrationFixture(t, pool)
	ctx := context.Background()
	predicate := strings.ReplaceAll(sqlTermAcceptsApplications, "NOW()", "$2::timestamptz")

	start := time.Date(2026, 6, 1, 15, 0, 0, 0, time.UTC)
	ends := []struct {
		id, name string
		end      time.Time
	}{
		{"00000000-0000-0000-0000-000000000031", "end at midnight", time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)},
		{"00000000-0000-0000-0000-000000000032", "end at end of day", time.Date(2026, 8, 1, 23, 59, 59, 999_000_000, time.UTC)},
		{"00000000-0000-0000-0000-000000000033", "end at local midday", time.Date(2026, 8, 1, 12, 0, 0, 0, time.FixedZone("UTC-7", -7*60*60))},
	}
	moments := map[string]struct {
		now  time.Time
		want bool
	}{
		"before the start date":          {time.Date(2026, 5, 31, 23, 59, 59, 0, time.UTC), false},
		"start of the start date":        {time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), true},
		"end of the end date in UTC":     {time.Date(2026, 8, 1, 23, 59, 59, 0, time.UTC), true},
		"last moment before the cutoff":  {time.Date(2026, 8, 2, 11, 59, 59, 999_999_000, time.UTC), true},
		"the cutoff, 12:00 UTC next day": {time.Date(2026, 8, 2, 12, 0, 0, 0, time.UTC), false},
	}

	for _, e := range ends {
		if _, err := pool.Exec(ctx, `INSERT INTO program_terms (id, program_id, name, status, application_start_date, application_end_date)
			VALUES ($1, $2, $3, 'open', $4, $5)`, e.id, f.ProgramID, e.name, start, e.end); err != nil {
			t.Fatalf("%s: insert term: %v", e.name, err)
		}
		term := models.ProgramTerm{Status: models.ProgramTermStatusOpen, ApplicationStartDate: &start, ApplicationEndDate: &e.end}
		for momentName, m := range moments {
			var got bool
			if err := pool.QueryRow(ctx, `SELECT `+predicate+` FROM program_terms pt WHERE pt.id = $1`, e.id, m.now).Scan(&got); err != nil {
				t.Fatalf("%s, %s: query: %v", e.name, momentName, err)
			}
			if got != m.want || term.AcceptsApplications(m.now) != m.want {
				t.Errorf("%s, %s: SQL = %v, model = %v; want %v", e.name, momentName, got, term.AcceptsApplications(m.now), m.want)
			}
		}
	}
}
