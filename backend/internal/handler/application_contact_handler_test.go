// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

func TestApplicationHandler_ListContacts(t *testing.T) {
	var gotID, gotActor string
	h := newApplicationHandler(&stubApplicationSvc{
		listContacts: func(_ context.Context, id, actorID string) (*models.ApplicationContacts, error) {
			gotID, gotActor = id, actorID
			return &models.ApplicationContacts{
				Mentors:         []models.ApplicationMentorContact{{MemberID: "member-1", Name: "Ada Lovelace", UserID: "mentor-1"}},
				HasProgramAdmin: true,
			}, nil
		},
	})
	r := requestWithPrincipal(requestWithChiParam(httptest.NewRequest(http.MethodGet, "/applications/app-1/contacts", nil), "id", "app-1"), "mentee-1")
	w := httptest.NewRecorder()
	h.ListContacts(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body)
	}
	if gotID != "app-1" || gotActor != "mentee-1" {
		t.Fatalf("service called with %q, %q", gotID, gotActor)
	}
	// The mentor's user ID stays on the server: the body carries member IDs and names only.
	want := `{"mentors":[{"member_id":"member-1","name":"Ada Lovelace"}],"has_program_admin":true}`
	if got := strings.TrimSpace(w.Body.String()); got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
}

func TestApplicationHandler_ListContacts_Errors(t *testing.T) {
	for name, tc := range map[string]struct {
		principal bool
		err       error
		want      int
	}{
		"no principal":     {want: http.StatusUnauthorized},
		"not the caller's": {principal: true, err: domain.ErrApplicationNotFound, want: http.StatusNotFound},
		"not accepted":     {principal: true, err: domain.ErrInvalidStateTransition, want: http.StatusConflict},
	} {
		t.Run(name, func(t *testing.T) {
			called := false
			h := newApplicationHandler(&stubApplicationSvc{
				listContacts: func(context.Context, string, string) (*models.ApplicationContacts, error) {
					called = true
					return nil, tc.err
				},
			})
			r := requestWithChiParam(httptest.NewRequest(http.MethodGet, "/applications/app-1/contacts", nil), "id", "app-1")
			if tc.principal {
				r = requestWithPrincipal(r, "mentee-1")
			}
			w := httptest.NewRecorder()
			h.ListContacts(w, r)
			if w.Code != tc.want {
				t.Fatalf("got %d, want %d", w.Code, tc.want)
			}
			if called != tc.principal {
				t.Fatalf("service called = %v, want %v", called, tc.principal)
			}
		})
	}
}

func TestApplicationHandler_SendContactMessage(t *testing.T) {
	var got models.ApplicationContactInput
	var gotID, gotActor string
	h := newApplicationHandler(&stubApplicationSvc{
		sendContact: func(_ context.Context, id, actorID string, in models.ApplicationContactInput) error {
			gotID, gotActor, got = id, actorID, in
			return nil
		},
	})
	body := `{"mentor_member_ids":["member-1"],"program_admin":true,"message":"Hello"}`
	r := requestWithPrincipal(requestWithChiParam(httptest.NewRequest(http.MethodPost, "/applications/app-1/contacts/message", strings.NewReader(body)), "id", "app-1"), "mentee-1")
	w := httptest.NewRecorder()
	h.SendContactMessage(w, r)

	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204: %s", w.Code, w.Body)
	}
	want := models.ApplicationContactInput{MentorMemberIDs: []string{"member-1"}, ProgramAdmin: true, Message: "Hello"}
	wantJSON, _ := json.Marshal(want)
	gotJSON, _ := json.Marshal(got)
	if gotID != "app-1" || gotActor != "mentee-1" || string(gotJSON) != string(wantJSON) {
		t.Fatalf("service called with %q, %q, %s", gotID, gotActor, gotJSON)
	}
}

func TestApplicationHandler_SendContactMessage_Errors(t *testing.T) {
	const body = `{"program_admin":true,"message":"Hello"}`
	for name, tc := range map[string]struct {
		principal bool
		body      string
		err       error
		want      int
		called    bool
	}{
		"no principal":          {body: body, want: http.StatusUnauthorized},
		"malformed body":        {principal: true, body: `{"message":`, want: http.StatusBadRequest},
		"invalid input":         {principal: true, body: body, err: domain.ErrInvalidInput, want: http.StatusBadRequest, called: true},
		"not the caller's":      {principal: true, body: body, err: domain.ErrApplicationNotFound, want: http.StatusNotFound, called: true},
		"not accepted":          {principal: true, body: body, err: domain.ErrInvalidStateTransition, want: http.StatusConflict, called: true},
		"email service failure": {principal: true, body: body, err: domain.ErrUpstreamUnavailable, want: http.StatusServiceUnavailable, called: true},
		"sent too recently":     {principal: true, body: body, err: domain.ErrTooManyRequests, want: http.StatusTooManyRequests, called: true},
	} {
		t.Run(name, func(t *testing.T) {
			called := false
			h := newApplicationHandler(&stubApplicationSvc{
				sendContact: func(context.Context, string, string, models.ApplicationContactInput) error {
					called = true
					return tc.err
				},
			})
			r := requestWithChiParam(httptest.NewRequest(http.MethodPost, "/applications/app-1/contacts/message", strings.NewReader(tc.body)), "id", "app-1")
			if tc.principal {
				r = requestWithPrincipal(r, "mentee-1")
			}
			w := httptest.NewRecorder()
			h.SendContactMessage(w, r)
			if w.Code != tc.want {
				t.Fatalf("got %d, want %d", w.Code, tc.want)
			}
			if called != tc.called {
				t.Fatalf("service called = %v, want %v", called, tc.called)
			}
		})
	}
}
