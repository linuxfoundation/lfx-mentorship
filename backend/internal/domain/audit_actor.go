// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package domain

import (
	"context"
	"fmt"
	"strings"
)

// AuditActor is the actor reference recorded with an audit event: "user:<principal>" for a person
// or "service:<client name>" for a machine client, as the indexer's audit contract defines.
type AuditActor string

const (
	userActorPrefix    = "user:"
	serviceActorPrefix = "service:"
	// m2mPrincipalSuffix marks a machine-to-machine principal: "<client name>@clients".
	m2mPrincipalSuffix = "@clients"
	maxActorIDLength   = 256
)

// UserActor returns the actor reference for a person, from the exact gateway principal.
func UserActor(principal string) (AuditActor, error) {
	if err := validateActorID(principal); err != nil {
		return "", fmt.Errorf("%w: user actor: %s", ErrInvalidInput, err)
	}
	return AuditActor(userActorPrefix + principal), nil
}

// ServiceActor returns the actor reference for a machine client, by its client name.
func ServiceActor(client string) (AuditActor, error) {
	if err := validateActorID(client); err != nil {
		return "", fmt.Errorf("%w: service actor: %s", ErrInvalidInput, err)
	}
	return AuditActor(serviceActorPrefix + client), nil
}

// ActorFromPrincipal maps a gateway principal to its actor reference: a principal ending in
// "@clients" is the machine client named before the suffix, and any other principal is a person.
func ActorFromPrincipal(principal string) (AuditActor, error) {
	if client, ok := strings.CutSuffix(principal, m2mPrincipalSuffix); ok {
		return ServiceActor(client)
	}
	return UserActor(principal)
}

// validateActorID applies the contract's opaque-ID grammar: 1 to 256 printable, non-space ASCII
// characters, none of which is ':', '#', '@', '{' or '}'.
func validateActorID(id string) error {
	if id == "" || len(id) > maxActorIDLength {
		return fmt.Errorf("id must be 1 to %d characters", maxActorIDLength)
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c <= ' ' || c > '~' || strings.IndexByte(":#@{}", c) >= 0 {
			return fmt.Errorf("id contains a character outside the allowed set")
		}
	}
	return nil
}

type auditActorKey struct{}

// ContextWithAuditActor returns a context carrying the actor for audited writes.
func ContextWithAuditActor(ctx context.Context, actor AuditActor) context.Context {
	return context.WithValue(ctx, auditActorKey{}, actor)
}

// AuditActorFromContext returns the actor set by ContextWithAuditActor, if any.
func AuditActorFromContext(ctx context.Context) (AuditActor, bool) {
	actor, ok := ctx.Value(auditActorKey{}).(AuditActor)
	return actor, ok && actor != ""
}
