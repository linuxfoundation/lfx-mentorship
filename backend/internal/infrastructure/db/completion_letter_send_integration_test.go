// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

//go:build integration

package db

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestApplicationRepositoryIntegration_CompletionLetterSendCooldown(t *testing.T) {
	pool := integrationPool(t)
	f := seedIntegrationFixture(t, pool)
	s := &reminderSeeder{t: t, pool: pool}
	appID := s.apply(f.OpenTerm, "mentee", "graduated", time.Now())
	repo := NewApplicationRepository(pool)
	ctx := context.Background()

	claim := func(cooldown time.Duration) bool {
		t.Helper()
		claimed, err := repo.ClaimCompletionLetterSend(ctx, appID, cooldown)
		if err != nil {
			t.Fatalf("ClaimCompletionLetterSend: %v", err)
		}
		return claimed
	}

	if !claim(time.Hour) {
		t.Fatal("first send was refused")
	}
	if claim(time.Hour) {
		t.Fatal("a repeat within the cooldown was claimed")
	}

	// Once the last send is older than the cooldown, the next one is claimed.
	s.exec(`UPDATE completion_letter_sends SET sent_on = sent_on - interval '2 hours' WHERE application_id = $1`, appID)
	if !claim(time.Hour) {
		t.Fatal("a send after the cooldown was refused")
	}

	// A released send no longer holds the cooldown.
	if err := repo.ReleaseCompletionLetterSend(ctx, appID); err != nil {
		t.Fatalf("ReleaseCompletionLetterSend: %v", err)
	}
	if !claim(time.Hour) {
		t.Fatal("a send after a release was refused")
	}

	// Deleting the application deletes its recorded send.
	s.exec(`DELETE FROM applications WHERE id = $1`, appID)
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM completion_letter_sends WHERE application_id = $1`, appID).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("%d sends left after the application was deleted", left)
	}
}

// Concurrent sends for one application get exactly one claim, so parallel requests cannot slip past
// the cooldown together.
func TestApplicationRepositoryIntegration_CompletionLetterSendConcurrentClaims(t *testing.T) {
	pool := integrationPool(t)
	f := seedIntegrationFixture(t, pool)
	appID := (&reminderSeeder{t: t, pool: pool}).apply(f.OpenTerm, "mentee", "graduated", time.Now())
	repo := NewApplicationRepository(pool)

	const callers = 8
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		claimed int
	)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := repo.ClaimCompletionLetterSend(context.Background(), appID, time.Hour)
			if err != nil {
				t.Errorf("ClaimCompletionLetterSend: %v", err)
				return
			}
			if ok {
				mu.Lock()
				claimed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if claimed != 1 {
		t.Fatalf("%d of %d concurrent sends were claimed; want 1", claimed, callers)
	}
}
