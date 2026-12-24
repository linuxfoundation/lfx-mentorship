// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package domain

import (
	"context"
	"encoding/json"
	"time"
)

// AuditOrigin enumerates valid values for audit_outbox.origin.
type AuditOrigin string

const (
	// AuditOriginMutation is a business change; the indexer appends it to history.
	AuditOriginMutation AuditOrigin = "mutation"
	// AuditOriginReindex refreshes copied or computed data and adds no history.
	AuditOriginReindex AuditOrigin = "reindex"
	// AuditOriginBackfill registers an existing resource's starting state and adds no history.
	AuditOriginBackfill AuditOrigin = "backfill"
)

// IsValid reports whether the origin is one of the allowed enum members.
func (o AuditOrigin) IsValid() bool {
	switch o {
	case AuditOriginMutation, AuditOriginReindex, AuditOriginBackfill:
		return true
	}
	return false
}

// AuditObjectType enumerates valid values for audit_outbox.object_type and
// audit_resource_revisions.resource_type.
type AuditObjectType string

const (
	AuditObjectProgram       AuditObjectType = "mentorship_program"
	AuditObjectProgramTerm   AuditObjectType = "mentorship_program_term"
	AuditObjectProgramMember AuditObjectType = "mentorship_program_member"
)

// IsValid reports whether the object type is one of the allowed enum members.
func (t AuditObjectType) IsValid() bool {
	switch t {
	case AuditObjectProgram, AuditObjectProgramTerm, AuditObjectProgramMember:
		return true
	}
	return false
}

// AuditOutboxState enumerates valid values for audit_outbox.state.
type AuditOutboxState string

const (
	AuditOutboxPending    AuditOutboxState = "pending"
	AuditOutboxInFlight   AuditOutboxState = "in_flight"
	AuditOutboxSent       AuditOutboxState = "sent"
	AuditOutboxDeadLetter AuditOutboxState = "dead_letter"
)

// IsValid reports whether the state is one of the allowed enum members.
func (s AuditOutboxState) IsValid() bool {
	switch s {
	case AuditOutboxPending, AuditOutboxInFlight, AuditOutboxSent, AuditOutboxDeadLetter:
		return true
	}
	return false
}

// AuditOutboxRecord is one captured audit event as the relay sees it. Message is the frozen
// version-2 index message, stored with null headers and no credentials.
type AuditOutboxRecord struct {
	ID               int64
	EventID          string
	ObjectType       AuditObjectType
	ObjectUID        string
	ProgramUID       string
	Origin           AuditOrigin
	ResourceRevision int64
	Message          json.RawMessage
	Attempts         int
	ClaimedAt        *time.Time
	CreatedOn        time.Time
}

// AuditOutboxStats counts the outbox rows in one state, with the age of the oldest.
type AuditOutboxStats struct {
	State  AuditOutboxState
	Count  int64
	Oldest *time.Time
}

// AuditOutboxRepository is the relay's and the operators' view of audit_outbox. Events are
// appended by the repositories inside the source transaction, not through this interface.
type AuditOutboxRepository interface {
	// Claim marks up to limit due rows in flight, in id order; backfillOnly limits it to
	// backfill rows.
	Claim(ctx context.Context, limit int, backfillOnly bool) ([]AuditOutboxRecord, error)
	// MarkSent records a JetStream PubAck for a claimed row.
	MarkSent(ctx context.Context, record AuditOutboxRecord) (bool, error)
	// MarkRetry schedules a claimed row for another attempt, or dead-letters it at the attempt
	// limit. reason is the error class and message, never payload values.
	MarkRetry(ctx context.Context, record AuditOutboxRecord, reason string) (acknowledged, deadLettered bool, err error)
	// Release returns a claimed row that was never attempted to pending without using an attempt.
	Release(ctx context.Context, record AuditOutboxRecord) (bool, error)
	// Requeue returns one retained dead_letter or sent event to pending with its original bytes.
	Requeue(ctx context.Context, eventID string) (bool, error)
	// RequeueProgramSince returns every retained event for a program captured at or after since.
	RequeueProgramSince(ctx context.Context, programUID string, since time.Time) (int64, error)
	// PruneSent deletes up to limit sent rows whose PubAck is older than olderThan. It keeps each
	// resource's newest backfill, the bootstrap's durable record of that resource's registration.
	PruneSent(ctx context.Context, olderThan time.Time, limit int) (int64, error)
	// Stats counts rows per state.
	Stats(ctx context.Context) ([]AuditOutboxStats, error)
}
