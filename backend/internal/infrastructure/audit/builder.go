// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

// Package audit builds the schema-version-2 index messages that carry Mentorship's audit events
// (specs/002-program-activity-log/contracts/audit-events.md). It wraps the indexer's public
// builders so a message is validated with the consumer's own rules before it is stored.
package audit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/linuxfoundation/lfx-v2-indexer-service/pkg/constants"
	"github.com/linuxfoundation/lfx-v2-indexer-service/pkg/types"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
)

// Publisher is Mentorship's audit publisher namespace. The indexer's policy entry must use it.
const Publisher = "mentorship-service"

// MaxAuthorizationBytes caps the dispatch credential, Bearer prefix included. Build reserves this
// much of the 1 MiB envelope limit, so an event that fits at capture still fits once the relay
// adds the credential.
const MaxAuthorizationBytes = 64 << 10

// authorizationHeaderOverhead covers the JSON around the credential: "headers":{"authorization":""}.
const authorizationHeaderOverhead = 64

// Action is the index action of an audit event.
type Action string

const (
	ActionCreated Action = Action(constants.ActionCreated)
	ActionUpdated Action = Action(constants.ActionUpdated)
	ActionDeleted Action = Action(constants.ActionDeleted)
)

// IsValid reports whether the action is one of the allowed enum members.
func (a Action) IsValid() bool {
	switch a {
	case ActionCreated, ActionUpdated, ActionDeleted:
		return true
	}
	return false
}

// SchemaName returns the snapshot schema of an object type: "<type>.v1".
func SchemaName(objectType domain.AuditObjectType) string {
	return string(objectType) + ".v1"
}

// Event is the source data of one audit event, captured in the source transaction.
type Event struct {
	ObjectType domain.AuditObjectType
	ObjectUID  string
	Action     Action
	Origin     domain.AuditOrigin
	EventID    string
	OccurredAt time.Time
	Revision   int64
	Actor      domain.AuditActor
	// ScopeBefore and ScopeAfter are ownership references such as "project:<uid>".
	ScopeBefore []string
	ScopeAfter  []string
	// Before and After are the snapshots of a mutation; projection-only origins leave them nil.
	Before json.RawMessage
	After  json.RawMessage
	// Data is the current search document; a delete always sends the bare object UID instead.
	Data           any
	IndexingConfig *types.IndexingConfig
}

// Builder freezes audit events into version-2 messages, validating mutation snapshots against
// its registered closed schemas.
type Builder struct {
	schemas map[domain.AuditObjectType]Schema
}

// NewBuilder returns a Builder that accepts mutations only for the given schemas.
func NewBuilder(schemas ...Schema) *Builder {
	registry := make(map[domain.AuditObjectType]Schema, len(schemas))
	for _, schema := range schemas {
		registry[schema.ObjectType] = schema
	}
	return &Builder{schemas: registry}
}

// Build validates the event and returns the frozen message JSON, with null headers.
func (b *Builder) Build(event Event) (json.RawMessage, error) {
	if !event.ObjectType.IsValid() || !event.Action.IsValid() || !event.Origin.IsValid() {
		return nil, fmt.Errorf("audit event %s: invalid object type, action or origin", event.EventID)
	}
	if event.Revision < 1 {
		return nil, fmt.Errorf("audit event %s: resource revision must be at least 1", event.EventID)
	}
	attribution, err := types.NewAuditAttribution(types.AuditActor{Ref: string(event.Actor)}, nil)
	if err != nil {
		return nil, fmt.Errorf("audit event %s: %w", event.EventID, err)
	}
	auditEvent := types.AuditEvent{
		EventID:          event.EventID,
		Publisher:        Publisher,
		OccurredAt:       event.OccurredAt.UTC(),
		ResourceRevision: uint64(event.Revision),
		Origin:           types.AuditOrigin(event.Origin),
		Attribution:      attribution,
		Scope:            types.AuditScope{Before: event.ScopeBefore, After: event.ScopeAfter},
	}
	if event.Origin == domain.AuditOriginMutation {
		content, err := types.NewAuditSnapshots(SchemaName(event.ObjectType), event.Before, event.After)
		if err != nil {
			return nil, fmt.Errorf("audit event %s: %w", event.EventID, err)
		}
		auditEvent.Content = content
	}
	data := event.Data
	if event.Action == ActionDeleted {
		data = event.ObjectUID
	}
	message, err := types.NewMessageV2(string(event.ObjectType), types.MessageV2Options{
		Action:         constants.MessageAction(event.Action),
		Data:           data,
		IndexingConfig: event.IndexingConfig,
		Audit:          auditEvent,
	}, b.Validator())
	if err != nil {
		return nil, fmt.Errorf("audit event %s: %w", event.EventID, err)
	}
	payload, err := message.MarshalJSON()
	if err != nil {
		return nil, fmt.Errorf("audit event %s: %w", event.EventID, err)
	}
	if len(payload)+MaxAuthorizationBytes+authorizationHeaderOverhead > types.MaxAuditEnvelopeBytes {
		return nil, fmt.Errorf("audit event %s: message leaves no room for dispatch authorization within the envelope size limit", event.EventID)
	}
	return payload, nil
}

// Envelope restores a frozen message and attaches fresh dispatch authorization, returning the
// wire payload. The stored message itself is never changed.
func (b *Builder) Envelope(objectType domain.AuditObjectType, message json.RawMessage, authorization string) ([]byte, error) {
	// The message is read back from a JSONB column, whose text form adds whitespace. The SDK checks
	// its raw input against the 1 MiB limit, so compact it first: Build measured the compact form.
	var compact bytes.Buffer
	if err := json.Compact(&compact, message); err != nil {
		return nil, fmt.Errorf("restore audit message: invalid JSON")
	}
	restored, err := types.RestoreMessageV2(compact.Bytes(), string(objectType), b.Validator())
	if err != nil {
		return nil, fmt.Errorf("restore audit message: %w", err)
	}
	envelope, err := restored.Envelope(authorization, b.Validator())
	if err != nil {
		return nil, fmt.Errorf("attach audit authorization: %w", err)
	}
	return json.Marshal(envelope)
}

// Validator returns the content validator the indexer's builders call for mutations. Its errors
// name the failing rule, never a snapshot value.
func (b *Builder) Validator() types.AuditContentValidator {
	return func(publisher, objectType string, content types.AuditContent) error {
		schema, ok := b.schemas[domain.AuditObjectType(objectType)]
		if publisher != Publisher || !ok || content.Schema != SchemaName(schema.ObjectType) {
			return errors.New("unregistered audit snapshot schema")
		}
		for _, side := range []json.RawMessage{content.Before, content.After} {
			if len(side) == 0 {
				continue
			}
			if err := schema.Validate(side); err != nil {
				return err
			}
		}
		return nil
	}
}

// SnapshotsEqual reports whether two snapshots hold the same values, ignoring key order.
func SnapshotsEqual(a, b json.RawMessage) bool {
	var left, right any
	if json.Unmarshal(a, &left) != nil || json.Unmarshal(b, &right) != nil {
		return false
	}
	return reflect.DeepEqual(left, right)
}
