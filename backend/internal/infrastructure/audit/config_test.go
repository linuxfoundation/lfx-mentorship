// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package audit_test

import (
	"strings"
	"testing"
	"time"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
)

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestSettingsFromEnvDefaultsToOff(t *testing.T) {
	s, err := audit.SettingsFromEnv(env(nil))
	if err != nil {
		t.Fatalf("SettingsFromEnv: %v", err)
	}
	if s.CaptureEnabled || s.DispatchEnabled() || s.WritesPaused {
		t.Fatalf("defaults = %+v; want every switch off", s)
	}
	if s.RelayMaxAttempts != 10 || s.RelayInterval != time.Second || s.OutboxRetention != 30*24*time.Hour {
		t.Fatalf("defaults = %+v", s)
	}
}

func TestSettingsFromEnvFullRollout(t *testing.T) {
	s, err := audit.SettingsFromEnv(env(map[string]string{
		"AUDIT_CAPTURE_ENABLED":           "true",
		"AUDIT_BACKFILL_DISPATCH_ENABLED": "true",
		"AUDIT_MUTATION_DISPATCH_ENABLED": "true",
		"AUDIT_TOKEN_FILE":                "/var/run/audit/authorization",
		"AUDIT_SERVICE_ACTOR":             "lfx-mentorship",
		"AUDIT_RELAY_MAX_ATTEMPTS":        "5",
		"AUDIT_RELAY_INTERVAL":            "2s",
		"AUDIT_OUTBOX_RETENTION":          "72h",
	}))
	if err != nil {
		t.Fatalf("SettingsFromEnv: %v", err)
	}
	if s.ServiceActor != "service:lfx-mentorship" || s.RelayMaxAttempts != 5 || s.RelayInterval != 2*time.Second || s.OutboxRetention != 72*time.Hour {
		t.Fatalf("settings = %+v", s)
	}
}

func TestSettingsFromEnvRejects(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{"capture without a service actor", map[string]string{"AUDIT_CAPTURE_ENABLED": "true"}, "AUDIT_SERVICE_ACTOR"},
		{"dispatch without capture", map[string]string{"AUDIT_MUTATION_DISPATCH_ENABLED": "true", "AUDIT_TOKEN_FILE": "/t"}, "requires AUDIT_CAPTURE_ENABLED"},
		{"dispatch without a token file", map[string]string{"AUDIT_CAPTURE_ENABLED": "true", "AUDIT_SERVICE_ACTOR": "m", "AUDIT_BACKFILL_DISPATCH_ENABLED": "true"}, "AUDIT_TOKEN_FILE"},
		{"retention shorter than the broker's", map[string]string{"AUDIT_OUTBOX_RETENTION": "24h"}, "at least"},
		{"bad boolean", map[string]string{"AUDIT_WRITES_PAUSED": "yes"}, "AUDIT_WRITES_PAUSED"},
		{"service actor outside the grammar", map[string]string{"AUDIT_SERVICE_ACTOR": "m@clients"}, "AUDIT_SERVICE_ACTOR"},
		{"zero attempts", map[string]string{"AUDIT_RELAY_MAX_ATTEMPTS": "0"}, "AUDIT_RELAY_MAX_ATTEMPTS"},
		{"bad interval", map[string]string{"AUDIT_RELAY_INTERVAL": "-1s"}, "AUDIT_RELAY_INTERVAL"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := audit.SettingsFromEnv(env(tc.env))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v; want one mentioning %q", err, tc.wantErr)
			}
		})
	}
}
