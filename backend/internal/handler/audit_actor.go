// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package handler

import (
	"log/slog"
	"net/http"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/auth"
)

// anonymousPrincipalID is the principal the gateway middleware assigns to a request with no token.
const anonymousPrincipalID = "_anonymous"

// AuditActor records the caller as the actor of any audited write the request makes:
// "user:<principal>" for a person and "service:<client>" for a machine client. An anonymous
// request gets no actor, so an audited write it attempts fails instead of being attributed to
// the system.
func AuditActor(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal := auth.PrincipalFromContext(r.Context())
		if principal == nil || principal.UserID == anonymousPrincipalID {
			next.ServeHTTP(w, r)
			return
		}
		actor, err := domain.ActorFromPrincipal(principal.Username)
		if err != nil {
			// The principal is not logged: it identifies a person.
			slog.WarnContext(r.Context(), "gateway principal is not a valid audit actor; audited writes will be refused")
			next.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r.WithContext(domain.ContextWithAuditActor(r.Context(), actor)))
	})
}
