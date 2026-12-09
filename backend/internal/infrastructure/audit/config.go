// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package audit

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
)

// minOutboxRetention keeps sent events past the broker's 24-hour retention, so a missed delivery
// can still be replayed from the outbox.
const minOutboxRetention = 48 * time.Hour

// Settings are the audit switches (specs/002-program-activity-log/contracts/configuration.md).
// Every switch defaults to off, so deploying the code changes nothing.
type Settings struct {
	CaptureEnabled          bool
	BackfillDispatchEnabled bool
	MutationDispatchEnabled bool
	WritesPaused            bool
	// TokenFile is the mounted Heimdall service token the relay reads at each delivery.
	TokenFile string
	// ServiceActor is "service:<client>", the actor of Mentorship's own background changes.
	ServiceActor     domain.AuditActor
	RelayMaxAttempts int
	RelayInterval    time.Duration
	OutboxRetention  time.Duration
}

// DispatchEnabled reports whether the relay delivers anything.
func (s Settings) DispatchEnabled() bool {
	return s.BackfillDispatchEnabled || s.MutationDispatchEnabled
}

// SettingsFromEnv reads and validates the AUDIT_* variables through getenv.
func SettingsFromEnv(getenv func(string) string) (Settings, error) {
	s := Settings{
		RelayMaxAttempts: 10,
		RelayInterval:    time.Second,
		OutboxRetention:  30 * 24 * time.Hour,
		TokenFile:        strings.TrimSpace(getenv("AUDIT_TOKEN_FILE")),
	}
	var err error
	for name, target := range map[string]*bool{
		"AUDIT_CAPTURE_ENABLED":           &s.CaptureEnabled,
		"AUDIT_BACKFILL_DISPATCH_ENABLED": &s.BackfillDispatchEnabled,
		"AUDIT_MUTATION_DISPATCH_ENABLED": &s.MutationDispatchEnabled,
		"AUDIT_WRITES_PAUSED":             &s.WritesPaused,
	} {
		if *target, err = parseBool(getenv(name)); err != nil {
			return Settings{}, fmt.Errorf("%s: %w", name, err)
		}
	}
	if client := strings.TrimSpace(getenv("AUDIT_SERVICE_ACTOR")); client != "" {
		if s.ServiceActor, err = domain.ServiceActor(client); err != nil {
			return Settings{}, fmt.Errorf("AUDIT_SERVICE_ACTOR: %w", err)
		}
	}
	if v := strings.TrimSpace(getenv("AUDIT_RELAY_MAX_ATTEMPTS")); v != "" {
		if s.RelayMaxAttempts, err = strconv.Atoi(v); err != nil || s.RelayMaxAttempts <= 0 {
			return Settings{}, fmt.Errorf("AUDIT_RELAY_MAX_ATTEMPTS: must be a positive integer")
		}
	}
	if v := strings.TrimSpace(getenv("AUDIT_RELAY_INTERVAL")); v != "" {
		if s.RelayInterval, err = time.ParseDuration(v); err != nil || s.RelayInterval <= 0 {
			return Settings{}, fmt.Errorf("AUDIT_RELAY_INTERVAL: must be a positive duration")
		}
	}
	if v := strings.TrimSpace(getenv("AUDIT_OUTBOX_RETENTION")); v != "" {
		if s.OutboxRetention, err = time.ParseDuration(v); err != nil {
			return Settings{}, fmt.Errorf("AUDIT_OUTBOX_RETENTION: must be a duration")
		}
	}
	return s, s.validate()
}

func (s Settings) validate() error {
	if s.CaptureEnabled && s.ServiceActor == "" {
		return fmt.Errorf("AUDIT_CAPTURE_ENABLED requires AUDIT_SERVICE_ACTOR")
	}
	if s.DispatchEnabled() && !s.CaptureEnabled {
		return fmt.Errorf("audit dispatch requires AUDIT_CAPTURE_ENABLED")
	}
	if s.DispatchEnabled() && s.TokenFile == "" {
		return fmt.Errorf("audit dispatch requires AUDIT_TOKEN_FILE")
	}
	if s.OutboxRetention < minOutboxRetention {
		return fmt.Errorf("AUDIT_OUTBOX_RETENTION must be at least %s", minOutboxRetention)
	}
	return nil
}

func parseBool(value string) (bool, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("must be true or false")
	}
	return b, nil
}
