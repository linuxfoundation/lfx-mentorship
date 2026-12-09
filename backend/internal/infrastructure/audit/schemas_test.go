// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package audit_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
)

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func withExtraField(t *testing.T, snapshot json.RawMessage) json.RawMessage {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(snapshot, &object); err != nil {
		t.Fatal(err)
	}
	object["email"] = "someone@example.org"
	return mustJSON(t, object)
}

func TestProgramSchemaAcceptsTheSnapshotAndNothingMore(t *testing.T) {
	project := "00000000-0000-0000-0000-000000000099"
	desc := "About"
	snapshot, err := models.NewProgramSnapshot(&models.Program{
		ID: "p1", Name: "Program", Slug: "program", Status: models.ProgramStatusPending, ProjectUID: &project, Description: &desc,
		TaskTemplates: json.RawMessage(`[{"name":"Intro","custom":"true"}]`),
	}, []string{"go"})
	if err != nil {
		t.Fatal(err)
	}
	raw := mustJSON(t, snapshot)
	if err := audit.ProgramSchema.Validate(raw); err != nil {
		t.Fatalf("program snapshot rejected: %v", err)
	}
	if err := audit.ProgramSchema.Validate(withExtraField(t, raw)); err == nil {
		t.Fatal("a snapshot with an extra field was accepted")
	}
	bad := json.RawMessage(string(raw))
	var object map[string]any
	_ = json.Unmarshal(bad, &object)
	object["status"] = "submitted"
	if err := audit.ProgramSchema.Validate(mustJSON(t, object)); err == nil {
		t.Fatal("a status outside the enum was accepted")
	}
}

func TestProgramTermSchemaAcceptsTheSnapshotAndNothingMore(t *testing.T) {
	end := time.Date(2027, 1, 24, 0, 0, 0, 0, time.UTC)
	raw := mustJSON(t, models.NewProgramTermSnapshot(&models.ProgramTerm{ID: "t1", Name: "Term", Status: models.ProgramTermStatusDeleted, ApplicationEndDate: &end}))
	if err := audit.ProgramTermSchema.Validate(raw); err != nil {
		t.Fatalf("term snapshot rejected: %v", err)
	}
	if err := audit.ProgramTermSchema.Validate(withExtraField(t, raw)); err == nil {
		t.Fatal("a snapshot with an extra field was accepted")
	}
}

func TestProgramMemberSchemaAcceptsTheSnapshotAndNothingMore(t *testing.T) {
	approved := models.ProgramMemberStatusApproved
	username := "jdoe"
	raw := mustJSON(t, models.NewProgramMemberSnapshot(&models.ProgramMember{MemberType: models.MemberTypeMentor, Status: &approved}, &username))
	if err := audit.ProgramMemberSchema.Validate(raw); err != nil {
		t.Fatalf("member snapshot rejected: %v", err)
	}
	if err := audit.ProgramMemberSchema.Validate(withExtraField(t, raw)); err == nil {
		t.Fatal("a member snapshot with an email field was accepted")
	}
	if err := audit.ProgramMemberSchema.Validate(json.RawMessage(`{"member_type":"mentor","status":null,"username":null}`)); err != nil {
		t.Fatalf("an email invitation snapshot was rejected: %v", err)
	}
}
