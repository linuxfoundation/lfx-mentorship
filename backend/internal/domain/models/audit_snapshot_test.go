// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package models_test

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

func keys(t *testing.T, v any) []string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(object))
	for k := range object {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func strPtr(s string) *string { return &s }

func TestProgramSnapshotFields(t *testing.T) {
	project := "00000000-0000-0000-0000-000000000099"
	program := &models.Program{
		ID: "p1", Name: "Program", Slug: "program", Status: models.ProgramStatusPublished, ProjectUID: &project,
		ProjectName: strPtr("copied, not in the snapshot"), AmountRaised: 42, DiscoverSortRank: 3, Color: strPtr("#fff"),
	}
	snapshot, err := models.NewProgramSnapshot(program, []string{"sql", "go"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"accept_applications", "cii_project_id", "code_of_conduct", "description", "industry", "is_paid",
		"logo_url", "name", "project_uid", "repo_link", "skills", "slug", "status", "task_templates",
		"terms_and_conditions", "website_url"}
	if got := keys(t, snapshot); !equalStrings(got, want) {
		t.Fatalf("program snapshot keys = %v; want %v", got, want)
	}
	if !equalStrings(snapshot.Skills, []string{"go", "sql"}) {
		t.Fatalf("skills = %v; want sorted", snapshot.Skills)
	}
	data, _ := json.Marshal(snapshot)
	var decoded map[string]any
	_ = json.Unmarshal(data, &decoded)
	for _, field := range []string{"description", "logo_url", "industry", "cii_project_id", "task_templates"} {
		if value, ok := decoded[field]; !ok || value != nil {
			t.Errorf("%s = %v (present %v); want null", field, value, ok)
		}
	}
	empty, _ := models.NewProgramSnapshot(&models.Program{ID: "p2", ProjectUID: &project}, nil)
	if empty.Skills == nil {
		t.Fatal("no skills must serialize as [], not null")
	}
}

func TestProgramSnapshotRequiresAProject(t *testing.T) {
	if _, err := models.NewProgramSnapshot(&models.Program{ID: "p1"}, nil); !errors.Is(err, models.ErrProgramWithoutProject) {
		t.Fatalf("err = %v; want ErrProgramWithoutProject", err)
	}
}

func TestProgramSnapshotTaskTemplates(t *testing.T) {
	project := "00000000-0000-0000-0000-000000000099"
	stored := json.RawMessage(`[
		{"name":"Intro","description":"Say hi","submitFile":"required","dueDate":"2027-01-10","custom":"true","legacyKey":"dropped"},
		{"name":"Essay","custom":"undefined"},
		{"name":"Code","custom":false}
	]`)
	snapshot, err := models.NewProgramSnapshot(&models.Program{ID: "p1", ProjectUID: &project, TaskTemplates: stored}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.TaskTemplates) != 3 || !snapshot.TaskTemplates[0].Custom || snapshot.TaskTemplates[1].Custom || snapshot.TaskTemplates[2].Custom {
		t.Fatalf("templates = %+v", snapshot.TaskTemplates)
	}
	if got := keys(t, snapshot.TaskTemplates[0]); !equalStrings(got, []string{"custom", "description", "dueDate", "name", "submitFile"}) {
		t.Fatalf("template keys = %v; want the five schema keys", got)
	}
	again, _ := models.NewProgramSnapshot(&models.Program{ID: "p1", ProjectUID: &project, TaskTemplates: stored}, nil)
	a, _ := json.Marshal(snapshot)
	b, _ := json.Marshal(again)
	if string(a) != string(b) {
		t.Fatal("the same stored templates produced different snapshots")
	}
}

func TestProgramTermSnapshotFields(t *testing.T) {
	end := time.Date(2027, 1, 24, 9, 30, 0, 0, time.FixedZone("EST", -5*3600))
	snapshot := models.NewProgramTermSnapshot(&models.ProgramTerm{ID: "t1", ProgramID: "p1", Name: "2027 Term 1", Status: models.ProgramTermStatusOpen, ApplicationEndDate: &end})
	want := []string{"application_end_date", "application_start_date", "end_date_time", "name", "start_date_time", "status"}
	if got := keys(t, snapshot); !equalStrings(got, want) {
		t.Fatalf("term snapshot keys = %v; want %v", got, want)
	}
	if snapshot.ApplicationEndDate == nil || *snapshot.ApplicationEndDate != "2027-01-24T14:30:00Z" {
		t.Fatalf("application_end_date = %v; want UTC RFC3339", snapshot.ApplicationEndDate)
	}
	if snapshot.StartDateTime != nil {
		t.Fatal("an unset date must be null")
	}
}

func TestProgramMemberSnapshotFields(t *testing.T) {
	approved := models.ProgramMemberStatusApproved
	email := "invitee@example.org"
	username := "jdoe"
	snapshot := models.NewProgramMemberSnapshot(&models.ProgramMember{ID: "m1", MemberType: models.MemberTypeMentor, Status: &approved, Email: &email}, &username)
	if got := keys(t, snapshot); !equalStrings(got, []string{"member_type", "status", "username"}) {
		t.Fatalf("member snapshot keys = %v", got)
	}
	data, _ := json.Marshal(snapshot)
	if strings.Contains(string(data), "@") {
		t.Fatalf("member snapshot %s contains an email address", data)
	}
	invite := models.NewProgramMemberSnapshot(&models.ProgramMember{ID: "m2", MemberType: models.MemberTypeMentor, Email: &email}, nil)
	data, _ = json.Marshal(invite)
	if string(data) != `{"member_type":"mentor","status":null,"username":null}` {
		t.Fatalf("email invitation snapshot = %s", data)
	}
}
