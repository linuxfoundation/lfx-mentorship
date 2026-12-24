// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package handler_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/handler"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/auth"
)

func TestAuditActorMiddleware(t *testing.T) {
	tests := []struct {
		name      string
		principal *models.Principal
		want      domain.AuditActor
		wantSet   bool
	}{
		{"person", &models.Principal{UserID: "jdoe", Username: "jdoe"}, "user:jdoe", true},
		{"machine client", &models.Principal{UserID: "relay@clients", Username: "relay@clients"}, "service:relay", true},
		{"anonymous", &models.Principal{UserID: "_anonymous", Username: "_anonymous"}, "", false},
		{"no principal", nil, "", false},
		{"principal outside the grammar", &models.Principal{UserID: "j doe", Username: "j doe"}, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got domain.AuditActor
			var set bool
			next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				got, set = domain.AuditActorFromContext(r.Context())
			})
			r := httptest.NewRequest(http.MethodPatch, "/mentorship/v1/programs/x", nil)
			if tc.principal != nil {
				r = r.WithContext(auth.ContextWithPrincipal(r.Context(), tc.principal))
			}
			handler.AuditActor(next).ServeHTTP(httptest.NewRecorder(), r)
			if set != tc.wantSet || got != tc.want {
				t.Fatalf("actor = (%q, %v); want (%q, %v)", got, set, tc.want, tc.wantSet)
			}
		})
	}
}
