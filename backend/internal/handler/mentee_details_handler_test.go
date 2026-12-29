// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package handler_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

func menteeDetailsRequest() *http.Request {
	return requestWithChiParam(httptest.NewRequest(http.MethodGet, "/applications/app-1/mentee-details", nil), "id", "app-1")
}

// jsonFields lists the JSON path of every field of a struct type, in declaration order.
func jsonFields(t reflect.Type, prefix string) []string {
	var paths []string
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" {
			name = f.Name
		}
		paths = append(paths, prefix+name)
		ft := f.Type
		for ft.Kind() == reflect.Pointer || ft.Kind() == reflect.Slice {
			ft = ft.Elem()
		}
		if ft.Kind() == reflect.Struct && ft != reflect.TypeFor[time.Time]() {
			paths = append(paths, jsonFields(ft, prefix+name+".")...)
		}
	}
	return paths
}

// The response carries personal data, so a new field must be a deliberate change here and in
// docs/api.md. The type is checked, not a body: an optional field left empty is not in a body.
func TestMenteeDetails_FixedFieldList(t *testing.T) {
	want := []string{
		"user_id", "name", "email", "avatar_url", "introduction", "country", "skills", "improvement_skills",
		"additional_notes", "linkedin_url", "github_url", "has_public_page",
		"application", "application.id", "application.status", "application.created_on", "application.prerequisites_done",
		"application.program", "application.program.id", "application.program.name",
		"application.term", "application.term.id", "application.term.name",
		"note",
		"other_applications", "other_applications.status", "other_applications.created_on", "other_applications.prerequisites_done",
		"other_applications.program", "other_applications.program.id", "other_applications.program.name",
	}
	if got := jsonFields(reflect.TypeFor[models.MenteeDetails](), ""); !slices.Equal(got, want) {
		t.Fatalf("fields = %v\nwant     %v", got, want)
	}
}

func TestApplicationHandler_GetMenteeDetails_Body(t *testing.T) {
	str := func(s string) *string { return &s }
	on := time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)
	var gotID, gotActor string
	h := newApplicationHandler(&stubApplicationSvc{
		menteeDetails: func(_ context.Context, id, actorID string) (*models.MenteeDetails, error) {
			gotID, gotActor = id, actorID
			return &models.MenteeDetails{
				UserID: "mentee-1", Name: str("Amara Okafor"), Email: str("amara@example.com"), AvatarURL: str("https://example.com/a.png"),
				Introduction: str("Hi"), Country: str("KE"), Skills: []string{"Go"}, ImprovementSkills: []string{"Rust"},
				AdditionalNotes: str("Exams in May"), LinkedInURL: str("https://linkedin.com/in/amara"), GithubURL: str("https://github.com/amara"),
				HasPublicPage: true, Note: str("Strong"),
				Application: models.MenteeDetailsApplication{
					ID: "app-1", Status: models.ApplicationStatusAccepted, CreatedOn: on, PrerequisitesDone: true,
					Program: models.MenteeDetailsRef{ID: "prog-1", Name: "WIEOS"}, Term: models.MenteeDetailsRef{ID: "term-1", Name: "2027 Spring"},
				},
				OtherApplications: []models.MenteeDetailsOtherApplication{{
					Status: models.ApplicationStatusDeclined, CreatedOn: on, Program: models.MenteeDetailsRef{ID: "prog-2", Name: "Meshery"},
				}},
			}, nil
		},
	})
	w := httptest.NewRecorder()
	h.GetMenteeDetails(w, requestWithPrincipal(menteeDetailsRequest(), "mentor-1"))

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body)
	}
	if gotID != "app-1" || gotActor != "mentor-1" {
		t.Fatalf("service called with %q, %q", gotID, gotActor)
	}
	want := `{"user_id":"mentee-1","name":"Amara Okafor","email":"amara@example.com","avatar_url":"https://example.com/a.png",` +
		`"introduction":"Hi","country":"KE","skills":["Go"],"improvement_skills":["Rust"],"additional_notes":"Exams in May",` +
		`"linkedin_url":"https://linkedin.com/in/amara","github_url":"https://github.com/amara","has_public_page":true,` +
		`"application":{"id":"app-1","status":"accepted","created_on":"2026-11-14T09:00:00Z","prerequisites_done":true,` +
		`"program":{"id":"prog-1","name":"WIEOS"},"term":{"id":"term-1","name":"2027 Spring"}},"note":"Strong",` +
		`"other_applications":[{"status":"declined","created_on":"2026-11-14T09:00:00Z","prerequisites_done":false,` +
		`"program":{"id":"prog-2","name":"Meshery"}}]}`
	if got := strings.TrimSpace(w.Body.String()); got != want {
		t.Fatalf("body = %s\nwant   %s", got, want)
	}
}

func TestApplicationHandler_GetMenteeDetails_Errors(t *testing.T) {
	for name, tc := range map[string]struct {
		principal bool
		err       error
		want      int
	}{
		"no principal":   {want: http.StatusUnauthorized},
		"not a reviewer": {principal: true, err: domain.ErrForbidden, want: http.StatusForbidden},
		"not found":      {principal: true, err: domain.ErrApplicationNotFound, want: http.StatusNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			called := false
			h := newApplicationHandler(&stubApplicationSvc{
				menteeDetails: func(context.Context, string, string) (*models.MenteeDetails, error) {
					called = true
					return nil, tc.err
				},
			})
			r := menteeDetailsRequest()
			if tc.principal {
				r = requestWithPrincipal(r, "user-1")
			}
			w := httptest.NewRecorder()
			h.GetMenteeDetails(w, r)
			if w.Code != tc.want || called != tc.principal {
				t.Fatalf("status = %d, service called = %t; want %d, %t", w.Code, called, tc.want, tc.principal)
			}
		})
	}
}
