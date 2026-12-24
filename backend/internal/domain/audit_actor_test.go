// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package domain_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
)

func TestActorFromPrincipal(t *testing.T) {
	tests := []struct {
		name      string
		principal string
		want      domain.AuditActor
		wantErr   bool
	}{
		{"person", "jdoe", "user:jdoe", false},
		{"person with dot and dash", "j.doe-2", "user:j.doe-2", false},
		{"machine client", "mentorship-relay@clients", "service:mentorship-relay", false},
		{"empty", "", "", true},
		{"bare clients suffix", "@clients", "", true},
		{"email-shaped principal", "jdoe@example.org", "", true},
		{"colon", "user:jdoe", "", true},
		{"space", "j doe", "", true},
		{"brace", "{{ .Values }}", "", true},
		{"hash", "jdoe#member", "", true},
		{"non-ASCII", "jdöe", "", true},
		{"too long", strings.Repeat("a", 257), "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := domain.ActorFromPrincipal(tc.principal)
			if tc.wantErr {
				if !errors.Is(err, domain.ErrInvalidInput) {
					t.Fatalf("ActorFromPrincipal(%q) error = %v; want ErrInvalidInput", tc.principal, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("ActorFromPrincipal(%q) = (%q, %v); want %q", tc.principal, got, err, tc.want)
			}
		})
	}
}

func TestServiceActorAndUserActor(t *testing.T) {
	if got, err := domain.ServiceActor("lfx-mentorship"); err != nil || got != "service:lfx-mentorship" {
		t.Fatalf("ServiceActor = (%q, %v)", got, err)
	}
	if got, err := domain.UserActor(strings.Repeat("a", 256)); err != nil || len(got) != len("user:")+256 {
		t.Fatalf("UserActor at the length limit = (%q, %v)", got, err)
	}
	if _, err := domain.ServiceActor(""); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("ServiceActor(\"\") error = %v; want ErrInvalidInput", err)
	}
}

func TestAuditActorContext(t *testing.T) {
	ctx := context.Background()
	if _, ok := domain.AuditActorFromContext(ctx); ok {
		t.Fatal("empty context reported an actor")
	}
	if _, ok := domain.AuditActorFromContext(domain.ContextWithAuditActor(ctx, "")); ok {
		t.Fatal("an empty actor was reported as set")
	}
	actor, ok := domain.AuditActorFromContext(domain.ContextWithAuditActor(ctx, "user:jdoe"))
	if !ok || actor != "user:jdoe" {
		t.Fatalf("AuditActorFromContext = (%q, %v); want user:jdoe", actor, ok)
	}
}
