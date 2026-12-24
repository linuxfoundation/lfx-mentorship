// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/db"
)

// auditServer starts a second API server on the shared database and NATS, with the given audit
// settings, a mounted fixture token and Mentorship's service actor. It returns its base URL.
func auditServer(t *testing.T, settings audit.Settings) string {
	t.Helper()
	tokenFile := filepath.Join(t.TempDir(), "authorization")
	if err := os.WriteFile(tokenFile, []byte("e2e-audit-relay-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	settings.CaptureEnabled = true
	settings.TokenFile = tokenFile
	settings.ServiceActor = "service:lfx-mentorship"
	settings.RelayMaxAttempts = 3
	settings.RelayInterval = 50 * time.Millisecond
	settings.OutboxRetention = 30 * 24 * time.Hour
	cfg := *e2e.cfg
	cfg.Audit = settings
	ctx, cancel := context.WithCancel(context.Background())
	srv, err := NewServer(ctx, &cfg, slog.Default())
	if err != nil {
		cancel()
		t.Fatalf("start audited server: %v", err)
	}
	api := httptest.NewServer(srv.router)
	t.Cleanup(func() {
		api.Close()
		shutdownCtx, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		_ = srv.Shutdown(shutdownCtx)
		cancel()
	})
	return api.URL
}

// on returns a copy of a that sends its requests to baseURL.
func on(a *actor, baseURL string) *actor {
	c := *a
	c.baseURL = baseURL
	return &c
}

type auditMessage struct {
	Action         string          `json:"action"`
	SchemaVersion  int             `json:"schema_version"`
	Data           json.RawMessage `json:"data"`
	IndexingConfig struct {
		ObjectID             string `json:"object_id"`
		HistoryCheckObject   string `json:"history_check_object"`
		HistoryCheckRelation string `json:"history_check_relation"`
	} `json:"indexing_config"`
	Audit struct {
		Origin      string `json:"origin"`
		Attribution struct {
			ActorRef string `json:"actor_ref"`
		} `json:"attribution"`
		Content *struct {
			Before map[string]any `json:"before"`
			After  map[string]any `json:"after"`
		} `json:"content"`
	} `json:"audit"`
}

func auditMessages(t *testing.T, objectType domain.AuditObjectType) []auditMessage {
	t.Helper()
	var out []auditMessage
	for _, raw := range streamMessages(t, "E2E_INDEX", "lfx.index."+string(objectType)) {
		var m auditMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("decode index message: %v", err)
		}
		out = append(out, m)
	}
	return out
}

func TestE2EAuditPublishesProgramAndTermChanges(t *testing.T) {
	reset(t)
	api := auditServer(t, audit.Settings{MutationDispatchEnabled: true})
	admin := on(signIn(t, "audit-admin"), api)
	p := createProgram(t, admin, "Audited Program")

	newEnd := at(12)
	admin.mustJSON(t, http.MethodPatch, "/programs/"+p.ID+"/terms/"+p.TermID, map[string]any{"application_end_date": newEnd}, http.StatusOK, nil)
	admin.mustJSON(t, http.MethodPatch, "/programs/"+p.ID, map[string]any{"description": "Audited description"}, http.StatusOK, nil)

	var termUpdates []auditMessage
	eventually(t, 10*time.Second, "the term update to be published", func() bool {
		termUpdates = nil
		for _, m := range auditMessages(t, domain.AuditObjectProgramTerm) {
			if m.Action == "updated" && m.Audit.Origin == "mutation" {
				termUpdates = append(termUpdates, m)
			}
		}
		return len(termUpdates) > 0
	})
	if len(termUpdates) != 1 {
		t.Fatalf("term update messages = %d; want 1", len(termUpdates))
	}
	update := termUpdates[0]
	if update.SchemaVersion != 2 || update.Audit.Attribution.ActorRef != "user:audit-admin" || update.Audit.Content == nil {
		t.Fatalf("term update = %+v", update)
	}
	if update.Audit.Content.Before["application_end_date"] == update.Audit.Content.After["application_end_date"] {
		t.Fatalf("term update dates = %v → %v; want a change", update.Audit.Content.Before["application_end_date"], update.Audit.Content.After["application_end_date"])
	}

	var programEdit *auditMessage
	eventually(t, 10*time.Second, "the program edit to be published", func() bool {
		for _, m := range auditMessages(t, domain.AuditObjectProgram) {
			if m.Action == "updated" && m.Audit.Origin == "mutation" && m.Audit.Content != nil && m.Audit.Content.After["description"] == "Audited description" {
				programEdit = &m
				return true
			}
		}
		return false
	})
	// The program's search document is unchanged: exactly ProgramIndexDocument, nothing more (FR-014).
	var doc db.ProgramIndexDocument
	decoder := json.NewDecoder(bytes.NewReader(programEdit.Data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&doc); err != nil || doc.ID != p.ID || doc.Name != "Audited Program" {
		t.Fatalf("program data = %s (%v); want the ProgramIndexDocument of %s", programEdit.Data, err, p.ID)
	}

	for _, objectType := range []domain.AuditObjectType{domain.AuditObjectProgram, domain.AuditObjectProgramTerm} {
		for _, m := range auditMessages(t, objectType) {
			if m.SchemaVersion != 2 || m.IndexingConfig.HistoryCheckObject != "mentorship_program:"+p.ID || m.IndexingConfig.HistoryCheckRelation != "auditor" {
				t.Errorf("%s message %s: schema %d, history %s#%s; want version 2 and mentorship_program:%s#auditor",
					objectType, m.IndexingConfig.ObjectID, m.SchemaVersion, m.IndexingConfig.HistoryCheckObject, m.IndexingConfig.HistoryCheckRelation, p.ID)
			}
		}
	}
	if n := dbCount(t, `SELECT count(*) FROM index_outbox WHERE object_type = 'mentorship_program'`); n != 0 {
		t.Fatalf("index_outbox has %d program rows; want none while capture is on", n)
	}
}

func TestE2EAuditPausedWritesReturn503(t *testing.T) {
	reset(t)
	admin := signIn(t, "paused-admin")
	p := createProgram(t, admin, "Paused Program")
	api := auditServer(t, audit.Settings{WritesPaused: true})
	res := on(admin, api).call(t, http.MethodPatch, "/programs/"+p.ID+"/terms/"+p.TermID, map[string]any{"application_end_date": at(12)})
	res.expect(http.StatusServiceUnavailable)
	if got := res.Header.Get("Retry-After"); got != "300" {
		t.Fatalf("Retry-After = %q; want 300", got)
	}
	if n := dbCount(t, `SELECT count(*) FROM audit_outbox`); n != 0 {
		t.Fatalf("a paused write captured %d events", n)
	}
}

func TestE2EAuditPublishesMembershipChanges(t *testing.T) {
	reset(t)
	api := auditServer(t, audit.Settings{MutationDispatchEnabled: true})
	admin := on(signIn(t, "audit-member-admin"), api)
	// Members can only be added to a published program.
	p := publishProgram(t, admin, "Audited Members Program")
	mentor := on(signIn(t, "audit-invitee"), api)

	var invited struct {
		ID string `json:"id"`
	}
	admin.mustJSON(t, http.MethodPost, "/programs/"+p.ID+"/members", map[string]any{"lfid": mentor.LFID, "member_type": "mentor"}, http.StatusCreated, &invited)
	mentor.call(t, http.MethodPost, "/me/program-memberships/"+invited.ID+"/decline", nil).expect(http.StatusNoContent)

	var invite, decline *auditMessage
	eventually(t, 10*time.Second, "the invitation and the decline to be published", func() bool {
		invite, decline = nil, nil
		for _, m := range auditMessages(t, domain.AuditObjectProgramMember) {
			if m.IndexingConfig.ObjectID != invited.ID || m.Audit.Content == nil {
				continue
			}
			switch {
			case m.Action == "created":
				invite = &m
			case m.Action == "updated" && m.Audit.Content.After["status"] == "declined":
				decline = &m
			}
		}
		return invite != nil && decline != nil
	})
	if invite.Audit.Attribution.ActorRef != "user:audit-member-admin" || invite.Audit.Content.After["status"] != "invited" || invite.Audit.Content.After["username"] != mentor.LFID {
		t.Fatalf("invitation = %+v", invite.Audit)
	}
	if decline.Audit.Attribution.ActorRef != "user:"+mentor.LFID || decline.SchemaVersion != 2 {
		t.Fatalf("decline = %+v; want the mentor as actor", decline.Audit)
	}
	if decline.IndexingConfig.HistoryCheckObject != "mentorship_program:"+p.ID || decline.IndexingConfig.HistoryCheckRelation != "auditor" {
		t.Fatalf("member history access = %s#%s", decline.IndexingConfig.HistoryCheckObject, decline.IndexingConfig.HistoryCheckRelation)
	}
}
