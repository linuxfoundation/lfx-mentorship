// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/linuxfoundation/lfx-v2-indexer-service/pkg/types"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
)

// AuditCapture records audit events for programs, terms and members inside the source
// transaction (research R5). A nil *AuditCapture is valid and behaves as capture off, so a
// repository without one keeps today's behavior.
type AuditCapture struct {
	enabled bool
	paused  bool
	builder *audit.Builder
	newID   func() string
}

// NewAuditCapture returns a capture helper for the given switches. Mutations are accepted only
// for the snapshot schemas registered in builder.
func NewAuditCapture(settings audit.Settings, builder *audit.Builder) *AuditCapture {
	return &AuditCapture{
		enabled: settings.CaptureEnabled,
		paused:  settings.WritesPaused,
		builder: builder,
		newID:   uuid.NewString,
	}
}

// Enabled reports whether audit events are captured, which also fences mentorship_program out of
// index_outbox.
func (c *AuditCapture) Enabled() bool {
	return c != nil && c.enabled
}

// Gate refuses a write to an audited type while writes are paused for the cutover.
func (c *AuditCapture) Gate() error {
	if c != nil && c.paused {
		return domain.ErrWritesPaused
	}
	return nil
}

// auditChange is one change to an audited resource, captured in the source transaction.
type auditChange struct {
	ObjectType domain.AuditObjectType
	ObjectUID  string
	ProgramUID string
	// Origin is mutation for a business change and reindex for a refresh of copied or computed
	// data.
	Origin domain.AuditOrigin
	Action audit.Action
	// Before and After are the snapshots of a mutation (nil for an absent side).
	Before any
	After  any
	// Data is the current search document. DataBefore, when set, lets a save that changed
	// neither the snapshot nor the projection record nothing at all.
	Data           any
	DataBefore     any
	IndexingConfig *types.IndexingConfig
	ScopeBefore    []string
	ScopeAfter     []string
	// PinnedRevision, for a reindex, is the revision read before Data was loaded. Using it, rather
	// than reading the revision again after the load, means a mutation committed in between can
	// never pair an older document with its newer revision.
	PinnedRevision int64
}

// errNoAuditActor means an audited write ran with no actor in its context. The contract forbids
// attributing it to the system instead, so the write fails.
var errNoAuditActor = errors.New("audited write has no actor in its context")

// Record captures change in tx. It records nothing while capture is off, for a mutation whose
// snapshot and projection are unchanged, and for a reindex of a resource with no revision yet,
// whose starting state the bootstrap will register (research R4, R6).
func (c *AuditCapture) Record(ctx context.Context, tx pgx.Tx, change auditChange) error {
	if !c.Enabled() {
		return nil
	}
	actor, ok := domain.AuditActorFromContext(ctx)
	if !ok {
		return fmt.Errorf("capture %s %s: %w", change.ObjectType, change.ObjectUID, errNoAuditActor)
	}
	before, err := marshalSnapshot(change.Before)
	if err != nil {
		return fmt.Errorf("capture %s %s: %w", change.ObjectType, change.ObjectUID, err)
	}
	after, err := marshalSnapshot(change.After)
	if err != nil {
		return fmt.Errorf("capture %s %s: %w", change.ObjectType, change.ObjectUID, err)
	}
	origin := change.Origin
	if origin == domain.AuditOriginMutation && change.Action == audit.ActionUpdated && audit.SnapshotsEqual(before, after) {
		if change.DataBefore != nil && sameJSON(change.DataBefore, change.Data) {
			return nil
		}
		origin = domain.AuditOriginReindex
	}

	var revision int64
	var occurredAt time.Time
	switch origin {
	case domain.AuditOriginMutation:
		err = tx.QueryRow(ctx, `
			INSERT INTO audit_resource_revisions (resource_type, resource_uid, revision)
			VALUES ($1, $2, 1)
			ON CONFLICT (resource_type, resource_uid) DO UPDATE SET revision = audit_resource_revisions.revision + 1
			RETURNING revision, NOW()`, change.ObjectType, change.ObjectUID).Scan(&revision, &occurredAt)
	case domain.AuditOriginReindex:
		if change.PinnedRevision > 0 {
			revision = change.PinnedRevision
			err = tx.QueryRow(ctx, `SELECT NOW()`).Scan(&occurredAt)
			break
		}
		err = tx.QueryRow(ctx, `
			SELECT revision, NOW() FROM audit_resource_revisions
			WHERE resource_type = $1 AND resource_uid = $2`, change.ObjectType, change.ObjectUID).Scan(&revision, &occurredAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
	default:
		return fmt.Errorf("capture %s %s: origin %q is not recorded by repositories", change.ObjectType, change.ObjectUID, origin)
	}
	if err != nil {
		return fmt.Errorf("capture %s %s: resource revision: %w", change.ObjectType, change.ObjectUID, err)
	}

	event := audit.Event{
		ObjectType:     change.ObjectType,
		ObjectUID:      change.ObjectUID,
		Action:         change.Action,
		Origin:         origin,
		EventID:        c.newID(),
		OccurredAt:     occurredAt,
		Revision:       revision,
		Actor:          actor,
		ScopeBefore:    change.ScopeBefore,
		ScopeAfter:     change.ScopeAfter,
		Data:           change.Data,
		IndexingConfig: change.IndexingConfig,
	}
	if origin == domain.AuditOriginMutation {
		event.Before, event.After = before, after
	}
	if origin == domain.AuditOriginReindex {
		// A projection refresh keeps the resource's scope: before and after are the same.
		event.Action = audit.ActionUpdated
		if len(event.ScopeAfter) == 0 {
			event.ScopeAfter = event.ScopeBefore
		}
		event.ScopeBefore = event.ScopeAfter
	}
	message, err := c.builder.Build(event)
	if err != nil {
		return fmt.Errorf("capture %s %s: %w", change.ObjectType, change.ObjectUID, err)
	}
	return appendAuditEvent(ctx, tx, domain.AuditOutboxRecord{
		EventID:          event.EventID,
		ObjectType:       change.ObjectType,
		ObjectUID:        change.ObjectUID,
		ProgramUID:       change.ProgramUID,
		Origin:           origin,
		ResourceRevision: revision,
		Message:          message,
	})
}

func marshalSnapshot(snapshot any) (json.RawMessage, error) {
	if snapshot == nil {
		return nil, nil
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return nil, fmt.Errorf("encode snapshot: %w", err)
	}
	return data, nil
}

func sameJSON(a, b any) bool {
	left, errLeft := json.Marshal(a)
	right, errRight := json.Marshal(b)
	return errLeft == nil && errRight == nil && audit.SnapshotsEqual(left, right)
}
