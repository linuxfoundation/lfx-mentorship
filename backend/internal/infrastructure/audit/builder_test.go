// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package audit_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/linuxfoundation/lfx-v2-indexer-service/pkg/types"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
)

const testUID = "0f4c2d1e-1111-4222-8333-944455556666"

var testSchema = audit.Schema{
	ObjectType: domain.AuditObjectProgramTerm,
	Fields: map[string]audit.Field{
		"name":   {Kind: audit.KindString},
		"status": {Kind: audit.KindString, Enum: []string{"open", "closed", "deleted"}},
		"note":   {Kind: audit.KindString, Nullable: true},
	},
}

func testConfig() *types.IndexingConfig {
	return &types.IndexingConfig{
		ObjectID:             testUID,
		AccessCheckObject:    "mentorship_program:b2a9e7c4-0000-4000-8000-000000000001",
		AccessCheckRelation:  "auditor",
		HistoryCheckObject:   "mentorship_program:b2a9e7c4-0000-4000-8000-000000000001",
		HistoryCheckRelation: "auditor",
	}
}

func testEvent(action audit.Action, origin domain.AuditOrigin) audit.Event {
	scope := []string{"mentorship_program:b2a9e7c4-0000-4000-8000-000000000001"}
	event := audit.Event{
		ObjectType:     domain.AuditObjectProgramTerm,
		ObjectUID:      testUID,
		Action:         action,
		Origin:         origin,
		EventID:        "4b6f0b4e-aaaa-4bbb-8ccc-0123456789ab",
		OccurredAt:     time.Date(2026, 12, 8, 14, 30, 0, 0, time.UTC),
		Revision:       3,
		Actor:          "user:jdoe",
		Data:           map[string]any{"id": testUID, "name": "2027 Term 1"},
		IndexingConfig: testConfig(),
	}
	before := json.RawMessage(`{"name":"2027 Term 1","status":"open","note":null}`)
	after := json.RawMessage(`{"name":"2027 Term 1","status":"closed","note":null}`)
	switch action {
	case audit.ActionCreated:
		event.ScopeAfter = scope
		event.After = after
	case audit.ActionUpdated:
		event.ScopeBefore, event.ScopeAfter = scope, scope
		event.Before, event.After = before, after
	case audit.ActionDeleted:
		event.ScopeBefore = scope
		event.Before = before
	}
	if origin != domain.AuditOriginMutation {
		event.Before, event.After = nil, nil
	}
	return event
}

type decoded struct {
	Action        string          `json:"action"`
	Headers       json.RawMessage `json:"headers"`
	Data          json.RawMessage `json:"data"`
	SchemaVersion int             `json:"schema_version"`
	Audit         struct {
		Publisher        string          `json:"publisher"`
		ResourceRevision int64           `json:"resource_revision"`
		Origin           string          `json:"origin"`
		Content          json.RawMessage `json:"content"`
		Attribution      struct {
			ActorRef          string `json:"actor_ref"`
			EffectiveActorRef string `json:"effective_actor_ref"`
		} `json:"attribution"`
	} `json:"audit"`
}

func decode(t *testing.T, message json.RawMessage) decoded {
	t.Helper()
	var d decoded
	if err := json.Unmarshal(message, &d); err != nil {
		t.Fatalf("decode message: %v", err)
	}
	return d
}

func TestBuildMutationShapes(t *testing.T) {
	builder := audit.NewBuilder(testSchema)
	for _, action := range []audit.Action{audit.ActionCreated, audit.ActionUpdated, audit.ActionDeleted} {
		t.Run(string(action), func(t *testing.T) {
			message, err := builder.Build(testEvent(action, domain.AuditOriginMutation))
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			d := decode(t, message)
			if d.SchemaVersion != 2 || d.Action != string(action) || d.Audit.Publisher != audit.Publisher {
				t.Fatalf("envelope = %+v", d)
			}
			if string(d.Headers) != "null" {
				t.Fatalf("stored headers = %s; want null", d.Headers)
			}
			if d.Audit.Attribution.ActorRef != "user:jdoe" || d.Audit.Attribution.EffectiveActorRef != "user:jdoe" {
				t.Fatalf("attribution = %+v; want equal refs", d.Audit.Attribution)
			}
			var content struct {
				Schema string          `json:"schema"`
				Before json.RawMessage `json:"before"`
				After  json.RawMessage `json:"after"`
			}
			if err := json.Unmarshal(d.Audit.Content, &content); err != nil {
				t.Fatalf("content: %v", err)
			}
			if content.Schema != "mentorship_program_term.v1" {
				t.Fatalf("schema = %q", content.Schema)
			}
			wantBefore, wantAfter := action != audit.ActionCreated, action != audit.ActionDeleted
			if (len(content.Before) > 0) != wantBefore || (len(content.After) > 0) != wantAfter {
				t.Fatalf("%s sides: before=%s after=%s", action, content.Before, content.After)
			}
			if action == audit.ActionDeleted && string(d.Data) != `"`+testUID+`"` {
				t.Fatalf("delete data = %s; want the bare UID", d.Data)
			}
		})
	}
}

func TestBuildProjectionOriginsOmitContent(t *testing.T) {
	builder := audit.NewBuilder()
	for _, origin := range []domain.AuditOrigin{domain.AuditOriginReindex, domain.AuditOriginBackfill} {
		event := testEvent(audit.ActionUpdated, origin)
		event.Before = json.RawMessage(`{"name":"ignored"}`)
		message, err := builder.Build(event)
		if err != nil {
			t.Fatalf("Build %s: %v", origin, err)
		}
		d := decode(t, message)
		if d.Audit.Origin != string(origin) || len(d.Audit.Content) != 0 {
			t.Fatalf("%s: origin=%q content=%s; want no content", origin, d.Audit.Origin, d.Audit.Content)
		}
	}
}

func TestBuildRejects(t *testing.T) {
	builder := audit.NewBuilder(testSchema)
	tests := []struct {
		name   string
		mutate func(*audit.Event)
		with   *audit.Builder
	}{
		{"unregistered schema", func(*audit.Event) {}, audit.NewBuilder()},
		{"extra snapshot field", func(e *audit.Event) {
			e.After = json.RawMessage(`{"name":"a","status":"open","note":null,"email":"x"}`)
		}, nil},
		{"missing snapshot field", func(e *audit.Event) { e.After = json.RawMessage(`{"name":"a","status":"open"}`) }, nil},
		{"enum value outside the schema", func(e *audit.Event) { e.After = json.RawMessage(`{"name":"a","status":"hold","note":null}`) }, nil},
		{"null in a required field", func(e *audit.Event) { e.After = json.RawMessage(`{"name":null,"status":"open","note":null}`) }, nil},
		{"update without a before side", func(e *audit.Event) { e.Before = nil }, nil},
		{"missing actor", func(e *audit.Event) { e.Actor = "" }, nil},
		{"zero revision", func(e *audit.Event) { e.Revision = 0 }, nil},
		{"invalid action", func(e *audit.Event) { e.Action = "archived" }, nil},
		{"oversized envelope", func(e *audit.Event) {
			e.Data = map[string]any{"id": testUID, "blob": strings.Repeat("x", 1<<20)}
		}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			event := testEvent(audit.ActionUpdated, domain.AuditOriginMutation)
			tc.mutate(&event)
			b := builder
			if tc.with != nil {
				b = tc.with
			}
			if _, err := b.Build(event); err == nil {
				t.Fatal("Build succeeded; want an error")
			}
		})
	}
}

func TestEnvelopeAddsAuthorizationWithoutChangingTheStoredMessage(t *testing.T) {
	builder := audit.NewBuilder(testSchema)
	message, err := builder.Build(testEvent(audit.ActionUpdated, domain.AuditOriginMutation))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	stored := append(json.RawMessage(nil), message...)
	payload, err := builder.Envelope(domain.AuditObjectProgramTerm, message, "Bearer service-token")
	if err != nil {
		t.Fatalf("Envelope: %v", err)
	}
	var wire struct {
		Headers map[string]string `json:"headers"`
	}
	if err := json.Unmarshal(payload, &wire); err != nil || wire.Headers["authorization"] != "Bearer service-token" {
		t.Fatalf("wire headers = %v (%v)", wire.Headers, err)
	}
	if string(message) != string(stored) {
		t.Fatal("Envelope changed the stored message")
	}
	if _, err := builder.Envelope(domain.AuditObjectProgramTerm, message, ""); err == nil {
		t.Fatal("Envelope accepted an empty authorization")
	}
}

func TestSnapshotsEqual(t *testing.T) {
	if !audit.SnapshotsEqual(json.RawMessage(`{"a":1,"b":[1,2]}`), json.RawMessage(`{"b":[1,2],"a":1}`)) {
		t.Fatal("key order should not matter")
	}
	if audit.SnapshotsEqual(json.RawMessage(`{"b":[1,2]}`), json.RawMessage(`{"b":[2,1]}`)) {
		t.Fatal("array order should matter")
	}
	if audit.SnapshotsEqual(json.RawMessage(`{"a":null}`), json.RawMessage(`{}`)) {
		t.Fatal("a null field is not an absent field")
	}
}

func TestBuildReservesRoomForAuthorization(t *testing.T) {
	builder := audit.NewBuilder(testSchema)
	event := testEvent(audit.ActionUpdated, domain.AuditOriginMutation)
	// Under the 1 MiB envelope limit on its own, but not with a full-size credential added.
	event.Data = map[string]any{"id": testUID, "blob": strings.Repeat("x", 1<<20-audit.MaxAuthorizationBytes/2)}
	if _, err := builder.Build(event); err == nil || !strings.Contains(err.Error(), "no room for dispatch authorization") {
		t.Fatalf("Build = %v; want the authorization headroom error", err)
	}
}

func TestSchemaRejectsNullStringArrayElements(t *testing.T) {
	schema := audit.Schema{ObjectType: domain.AuditObjectProgram, Fields: map[string]audit.Field{"skills": {Kind: audit.KindStringArray}}}
	if err := schema.Validate(json.RawMessage(`{"skills":["go","sql"]}`)); err != nil {
		t.Fatalf("valid array rejected: %v", err)
	}
	for _, snapshot := range []string{`{"skills":[null]}`, `{"skills":["go",1]}`, `{"skills":"go"}`} {
		if err := schema.Validate(json.RawMessage(snapshot)); err == nil {
			t.Errorf("%s accepted; want a rejection", snapshot)
		}
	}
}

func TestEnvelopeAcceptsJSONBWhitespaceNearTheLimit(t *testing.T) {
	builder := audit.NewBuilder(testSchema)
	event := testEvent(audit.ActionUpdated, domain.AuditOriginMutation)
	// Many small array elements: compact, the message fits with authorization headroom; with the
	// whitespace a JSONB column adds on read-back, it is well over 1 MiB.
	items := make([]int, 400_000)
	event.Data = map[string]any{"id": testUID, "items": items}
	message, err := builder.Build(event)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	var spaced bytes.Buffer
	if err := json.Indent(&spaced, message, "", " "); err != nil {
		t.Fatal(err)
	}
	if spaced.Len() <= 1<<20 {
		t.Fatalf("test setup: spaced message is %d bytes; want it over 1 MiB", spaced.Len())
	}
	if _, err := builder.Envelope(domain.AuditObjectProgramTerm, spaced.Bytes(), "Bearer service-token"); err != nil {
		t.Fatalf("Envelope of the read-back form: %v", err)
	}
}
