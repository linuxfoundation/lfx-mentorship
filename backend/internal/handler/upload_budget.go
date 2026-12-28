// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package handler

import (
	"fmt"
	"sync"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/service"
)

const (
	// maxUserUploadBytes lets one user hold a single upload of the largest size, or several
	// smaller ones, so no one user can take the whole budget.
	maxUserUploadBytes = service.MaxTaskFileBytes + multipartOverheadBytes
	// maxPodUploadBytes caps what all uploads in this process hold in memory at once. Uploads
	// are buffered whole, so it must stay well under the chart's resources.limits.memory.
	maxPodUploadBytes = 3 * maxUserUploadBytes
	// minUploadBytes is the least an upload reserves. Even a tiny one costs its parsed headers and
	// its connections, so counting only its bytes would admit thousands at once.
	minUploadBytes = 512 << 10
)

// uploadBudget bounds the memory spent on upload bodies, however many clients upload at once.
type uploadBudget struct {
	mu     sync.Mutex
	total  int64
	byUser map[string]int64
}

func newUploadBudget() *uploadBudget {
	return &uploadBudget{byUser: map[string]int64{}}
}

// reserve sets size bytes aside for a user's upload until release is called. It refuses rather
// than waits, since a queued request would hold memory of its own.
func (b *uploadBudget) reserve(userID string, size int64) (release func(), err error) {
	size = max(size, minUploadBytes)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.byUser[userID]+size > maxUserUploadBytes {
		return nil, fmt.Errorf("%w: wait for your other uploads to finish, then try again", domain.ErrTooManyRequests)
	}
	if b.total+size > maxPodUploadBytes {
		return nil, fmt.Errorf("%w: too many uploads are in progress, try again in a moment", domain.ErrTooManyRequests)
	}
	b.total += size
	b.byUser[userID] += size
	return func() { b.release(userID, size) }, nil
}

func (b *uploadBudget) release(userID string, size int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.total -= size
	b.byUser[userID] -= size
	if b.byUser[userID] == 0 {
		delete(b.byUser, userID)
	}
}
