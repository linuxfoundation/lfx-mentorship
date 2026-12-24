// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestParseAuditRequest(t *testing.T) {
	since := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)
	cases := []struct {
		name                    string
		eventID, program, since string
		want                    auditRequest
		wantErr                 bool
	}{
		{name: "one event", eventID: "e1", want: auditRequest{eventID: "e1"}},
		{name: "program since", program: "p1", since: "2026-12-09T15:00:00Z", want: auditRequest{programUID: "p1", since: since}},
		{name: "nothing", wantErr: true},
		{name: "program without since", program: "p1", wantErr: true},
		{name: "since without program", since: "2026-12-09T15:00:00Z", wantErr: true},
		{name: "event and program", eventID: "e1", program: "p1", wantErr: true},
		{name: "event and since", eventID: "e1", since: "2026-12-09T15:00:00Z", wantErr: true},
		{name: "bad time", program: "p1", since: "yesterday", wantErr: true},
	}
	for _, tc := range cases {
		got, err := parseAuditRequest(tc.eventID, tc.program, tc.since)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("%s: parseAuditRequest = %+v, %v; want %+v, error %v", tc.name, got, err, tc.want, tc.wantErr)
		}
	}
}

type fakeAuditOutbox struct {
	requeued  bool
	count     int64
	err       error
	eventID   string
	programID string
	since     time.Time
}

func (f *fakeAuditOutbox) Requeue(_ context.Context, eventID string) (bool, error) {
	f.eventID = eventID
	return f.requeued, f.err
}

func (f *fakeAuditOutbox) RequeueProgramSince(_ context.Context, programUID string, since time.Time) (int64, error) {
	f.programID, f.since = programUID, since
	return f.count, f.err
}

func TestRepairAudit(t *testing.T) {
	ctx := context.Background()
	since := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)

	outbox := &fakeAuditOutbox{requeued: true}
	if msg, err := repairAudit(ctx, outbox, auditRequest{eventID: "e1"}); err != nil || outbox.eventID != "e1" || !strings.Contains(msg, "e1") {
		t.Fatalf("one event = %q, %v (requeued %q)", msg, err, outbox.eventID)
	}
	if _, err := repairAudit(ctx, &fakeAuditOutbox{}, auditRequest{eventID: "missing"}); err == nil {
		t.Fatal("requeuing an event that is not retained must fail")
	}

	outbox = &fakeAuditOutbox{count: 3}
	msg, err := repairAudit(ctx, outbox, auditRequest{programUID: "p1", since: since})
	if err != nil || outbox.programID != "p1" || !outbox.since.Equal(since) || !strings.Contains(msg, "requeued 3 audit events") {
		t.Fatalf("program since = %q, %v (program %q since %v)", msg, err, outbox.programID, outbox.since)
	}

	failure := errors.New("database down")
	if _, err := repairAudit(ctx, &fakeAuditOutbox{err: failure}, auditRequest{programUID: "p1", since: since}); !errors.Is(err, failure) {
		t.Fatalf("error = %v; want the outbox error", err)
	}
}
