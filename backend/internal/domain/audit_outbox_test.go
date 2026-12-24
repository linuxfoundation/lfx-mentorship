// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package domain_test

import (
	"testing"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
)

// The valid values mirror the CHECK constraints in db/migrations/009_audit_outbox.up.sql.
func TestAuditEnumsMatchCheckConstraints(t *testing.T) {
	for _, origin := range []domain.AuditOrigin{"mutation", "reindex", "backfill"} {
		if !origin.IsValid() {
			t.Errorf("origin %q should be valid", origin)
		}
	}
	for _, origin := range []domain.AuditOrigin{"", "historical_import", "sync_echo", "Mutation"} {
		if origin.IsValid() {
			t.Errorf("origin %q should be invalid", origin)
		}
	}
	for _, objectType := range []domain.AuditObjectType{"mentorship_program", "mentorship_program_term", "mentorship_program_member"} {
		if !objectType.IsValid() {
			t.Errorf("object type %q should be valid", objectType)
		}
	}
	for _, objectType := range []domain.AuditObjectType{"", "mentorship_application", "committee"} {
		if objectType.IsValid() {
			t.Errorf("object type %q should be invalid", objectType)
		}
	}
	for _, state := range []domain.AuditOutboxState{"pending", "in_flight", "sent", "dead_letter"} {
		if !state.IsValid() {
			t.Errorf("state %q should be valid", state)
		}
	}
	for _, state := range []domain.AuditOutboxState{"", "retired", "PENDING"} {
		if state.IsValid() {
			t.Errorf("state %q should be invalid", state)
		}
	}
}
