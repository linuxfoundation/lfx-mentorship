// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package main

import (
	"testing"
	"time"

	"github.com/linuxfoundation/lfx-v2-indexer-service/pkg/types"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
)

func TestParseMode(t *testing.T) {
	cases := []struct {
		args    []string
		want    mode
		wantErr bool
	}{
		{args: nil, want: modeRun},
		{args: []string{"--dry-run"}, want: modeDryRun},
		{args: []string{"--refresh"}, want: modeRefresh},
		{args: []string{"--verify"}, want: modeVerify},
		{args: []string{"--dry-run", "--refresh"}, wantErr: true},
		{args: []string{"--verify", "--refresh"}, wantErr: true},
		{args: []string{"--force"}, wantErr: true},
		{args: []string{"run"}, wantErr: true},
	}
	for _, tc := range cases {
		got, err := parseMode(tc.args)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("parseMode(%v) = %q, %v; want %q, error %v", tc.args, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestCheckSettings(t *testing.T) {
	ready := audit.Settings{CaptureEnabled: true, WritesPaused: true, ServiceActor: "service:mentorship"}
	cases := []struct {
		name     string
		mode     mode
		settings audit.Settings
		wantErr  bool
	}{
		{"run when ready", modeRun, ready, false},
		{"refresh when ready", modeRefresh, ready, false},
		{"run with capture off", modeRun, audit.Settings{WritesPaused: true, ServiceActor: "service:mentorship"}, true},
		{"refresh with writes open", modeRefresh, audit.Settings{CaptureEnabled: true, ServiceActor: "service:mentorship"}, true},
		{"run without a service actor", modeRun, audit.Settings{CaptureEnabled: true, WritesPaused: true}, true},
		{"dry run at any time", modeDryRun, audit.Settings{}, false},
		{"verify at any time", modeVerify, audit.Settings{}, false},
	}
	for _, tc := range cases {
		if err := checkSettings(tc.mode, tc.settings); (err != nil) != tc.wantErr {
			t.Errorf("%s: checkSettings = %v; want error %v", tc.name, err, tc.wantErr)
		}
	}
}

// A dry run before AUDIT_SERVICE_ACTOR is set must still build valid events, or every row would
// be reported as unregistrable.
func TestDryRunWithoutAServiceActorBuildsEvents(t *testing.T) {
	if got := bootstrapActor(modeRun, audit.Settings{ServiceActor: "service:mentorship"}); got != "service:mentorship" {
		t.Fatalf("run actor = %q; want the configured service actor", got)
	}
	actor := bootstrapActor(modeDryRun, audit.Settings{})
	const uid = "b2a9e7c4-0000-4000-8000-000000000002"
	scope := []string{"mentorship_program:b2a9e7c4-0000-4000-8000-000000000001"}
	_, err := audit.NewBuilder(audit.DefaultSchemas()...).Build(audit.Event{
		ObjectType: domain.AuditObjectProgramTerm, ObjectUID: uid, Action: audit.ActionUpdated, Origin: domain.AuditOriginBackfill,
		EventID: "4b6f0b4e-aaaa-4bbb-8ccc-0123456789ab", OccurredAt: time.Now(), Revision: 1, Actor: actor,
		ScopeBefore: scope, ScopeAfter: scope, Data: map[string]any{"id": uid},
		IndexingConfig: &types.IndexingConfig{
			ObjectID: uid, AccessCheckObject: scope[0], AccessCheckRelation: "viewer", HistoryCheckObject: scope[0], HistoryCheckRelation: "auditor",
		},
	})
	if err != nil {
		t.Fatalf("dry-run actor %q: %v", actor, err)
	}
}
