// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package handler

import (
	"errors"
	"testing"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
)

func TestUploadBudget_TinyUploadsAreBoundedInNumber(t *testing.T) {
	b := newUploadBudget()
	var releases []func()
	for range maxUserUploadBytes / minUploadBytes {
		release, err := b.reserve("u1", 1)
		if err != nil {
			t.Fatalf("upload %d refused: %v", len(releases)+1, err)
		}
		releases = append(releases, release)
	}
	if _, err := b.reserve("u1", 1); !errors.Is(err, domain.ErrTooManyRequests) {
		t.Fatalf("err = %v; want ErrTooManyRequests once the user's budget is spent", err)
	}
	for _, release := range releases {
		release()
	}
	if b.total != 0 || len(b.byUser) != 0 {
		t.Fatalf("after release: total = %d, users = %d; want nothing held", b.total, len(b.byUser))
	}
}
