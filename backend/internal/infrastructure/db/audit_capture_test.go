// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package db

import (
	"errors"
	"testing"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
)

func TestAuditCaptureGate(t *testing.T) {
	if err := (*AuditCapture)(nil).Gate(); err != nil {
		t.Fatalf("nil capture Gate = %v", err)
	}
	if err := NewAuditCapture(audit.Settings{CaptureEnabled: true}, audit.NewBuilder()).Gate(); err != nil {
		t.Fatalf("unpaused Gate = %v", err)
	}
	if err := NewAuditCapture(audit.Settings{WritesPaused: true}, audit.NewBuilder()).Gate(); !errors.Is(err, domain.ErrWritesPaused) {
		t.Fatalf("paused Gate = %v; want ErrWritesPaused", err)
	}
}
