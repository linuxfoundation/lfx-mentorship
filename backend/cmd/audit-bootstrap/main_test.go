// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package main

import (
	"testing"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
)

func TestParseMode(t *testing.T) {
	cases := []struct {
		args    []string
		want    mode
		wantErr bool
	}{
		{args: nil, want: modeRun},
		{args: []string{"--dry-run"}, want: modeDryRun},
		{args: []string{"--refresh"}, want: modeRefresh},
		{args: []string{"--verify"}, want: modeVerify},
		{args: []string{"--dry-run", "--refresh"}, wantErr: true},
		{args: []string{"--verify", "--refresh"}, wantErr: true},
		{args: []string{"--force"}, wantErr: true},
		{args: []string{"run"}, wantErr: true},
	}
	for _, tc := range cases {
		got, err := parseMode(tc.args)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("parseMode(%v) = %q, %v; want %q, error %v", tc.args, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestCheckSettings(t *testing.T) {
	ready := audit.Settings{CaptureEnabled: true, WritesPaused: true, ServiceActor: "service:mentorship"}
	cases := []struct {
		name     string
		mode     mode
		settings audit.Settings
		wantErr  bool
	}{
		{"run when ready", modeRun, ready, false},
		{"refresh when ready", modeRefresh, ready, false},
		{"run with capture off", modeRun, audit.Settings{WritesPaused: true, ServiceActor: "service:mentorship"}, true},
		{"refresh with writes open", modeRefresh, audit.Settings{CaptureEnabled: true, ServiceActor: "service:mentorship"}, true},
		{"run without a service actor", modeRun, audit.Settings{CaptureEnabled: true, WritesPaused: true}, true},
		{"dry run at any time", modeDryRun, audit.Settings{}, false},
		{"verify at any time", modeVerify, audit.Settings{}, false},
	}
	for _, tc := range cases {
		if err := checkSettings(tc.mode, tc.settings); (err != nil) != tc.wantErr {
			t.Errorf("%s: checkSettings = %v; want error %v", tc.name, err, tc.wantErr)
		}
	}
}
