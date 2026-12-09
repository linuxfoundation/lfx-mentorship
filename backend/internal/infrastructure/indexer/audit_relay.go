// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"expvar"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
)

var (
	auditRelayClaimed          = expvar.NewInt("audit_relay_claimed")
	auditRelayPublished        = expvar.NewInt("audit_relay_published")
	auditRelayRetried          = expvar.NewInt("audit_relay_retried")
	auditRelayDeadLettered     = expvar.NewInt("audit_relay_dead_lettered")
	auditRelayClaimFailures    = expvar.NewInt("audit_relay_claim_failures")
	auditRelayAckFailures      = expvar.NewInt("audit_relay_ack_failures")
	auditRelayTokenUnavailable = expvar.NewInt("audit_relay_token_unavailable")
	auditRelayPruned           = expvar.NewInt("audit_relay_pruned")
)

const (
	auditPruneInterval = time.Minute
	auditPruneBatch    = 1000
	// auditMaxBatch keeps one round inside the outbox's five-minute claim lease even when every
	// publish runs to its timeout (20 x 10s plus bookkeeping), so another replica never retakes a
	// row this relay still holds.
	auditMaxBatch = 20
)

// envelopeBuilder attaches fresh dispatch authorization to a frozen audit message.
type envelopeBuilder interface {
	Envelope(objectType domain.AuditObjectType, message json.RawMessage, authorization string) ([]byte, error)
}

// AuditRelay publishes captured audit events to the indexer as version-2 index messages. Only a
// JetStream PubAck marks an event sent; every failed attempt is logged as an error that names the
// event, never its payload (spec FR-008a).
type AuditRelay struct {
	outbox         domain.AuditOutboxRepository
	conn           publisher
	builder        envelopeBuilder
	batch          int
	backfillOnly   bool
	tokenFile      string
	readFile       func(string) ([]byte, error)
	retention      time.Duration
	publishTimeout time.Duration
	clock          func() time.Time
	logger         *slog.Logger
	tokenMissing   atomic.Bool
	lastPrune      time.Time
}

// NewAuditRelay returns a relay for the given switches: it delivers backfill rows only until
// mutation dispatch is on.
func NewAuditRelay(outbox domain.AuditOutboxRepository, conn publisher, builder envelopeBuilder, settings audit.Settings, batch int) *AuditRelay {
	if batch <= 0 || batch > auditMaxBatch {
		batch = auditMaxBatch
	}
	return &AuditRelay{
		outbox:         outbox,
		conn:           conn,
		builder:        builder,
		batch:          batch,
		backfillOnly:   !settings.MutationDispatchEnabled,
		tokenFile:      settings.TokenFile,
		readFile:       os.ReadFile,
		retention:      settings.OutboxRetention,
		publishTimeout: defaultPublishTimeout,
		clock:          time.Now,
		logger:         slog.Default(),
	}
}

// SetLogger replaces the default logger.
func (r *AuditRelay) SetLogger(logger *slog.Logger) {
	if logger != nil {
		r.logger = logger
	}
}

// authorization reads the mounted service token for this delivery round.
func (r *AuditRelay) authorization() (string, error) {
	data, err := r.readFile(r.tokenFile)
	if err != nil {
		return "", fmt.Errorf("read audit token file: %w", err)
	}
	token := strings.TrimSpace(string(data))
	if scheme, rest, ok := strings.Cut(token, " "); ok && strings.EqualFold(scheme, "bearer") {
		token = strings.TrimSpace(rest)
	} else if strings.EqualFold(token, "bearer") {
		token = ""
	}
	if token == "" {
		return "", errors.New("audit token file is empty")
	}
	authorization := "Bearer " + token
	if len(authorization) > audit.MaxAuthorizationBytes {
		return "", errors.New("audit token exceeds the authorization size limit")
	}
	return authorization, nil
}

// RunOnce delivers one batch. The token is read before each delivery, so a rotated or removed
// token takes effect at once. A missing credential pauses delivery: nothing is claimed, and rows
// claimed in this round but not yet attempted are released without using an attempt.
func (r *AuditRelay) RunOnce(ctx context.Context) error {
	r.prune(ctx)
	if _, ok := r.currentAuthorization(ctx); !ok {
		return nil
	}
	records, err := r.outbox.Claim(ctx, r.batch, r.backfillOnly)
	if err != nil {
		auditRelayClaimFailures.Add(1)
		return err
	}
	auditRelayClaimed.Add(int64(len(records)))
	var firstErr error
	for i, record := range records {
		authorization, ok := r.currentAuthorization(ctx)
		if !ok {
			r.release(ctx, records[i:])
			break
		}
		if err := r.deliver(ctx, record, authorization); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// currentAuthorization reads the token, logging the pause once and the resumption once.
func (r *AuditRelay) currentAuthorization(ctx context.Context) (string, bool) {
	authorization, err := r.authorization()
	if err != nil {
		auditRelayTokenUnavailable.Add(1)
		if !r.tokenMissing.Swap(true) {
			r.logger.ErrorContext(ctx, "audit relay paused: no usable service token; events stay pending", "reason", err.Error())
		}
		return "", false
	}
	if r.tokenMissing.Swap(false) {
		r.logger.InfoContext(ctx, "audit relay resumed: service token available")
	}
	return authorization, true
}

// release hands back claimed rows that were never attempted.
func (r *AuditRelay) release(ctx context.Context, records []domain.AuditOutboxRecord) {
	for _, record := range records {
		if _, err := r.outbox.Release(ctx, record); err != nil {
			r.logger.ErrorContext(ctx, "release unattempted audit event failed; it is retaken after the claim lease",
				"event_id", record.EventID, "error", err.Error())
		}
	}
}

func (r *AuditRelay) deliver(ctx context.Context, record domain.AuditOutboxRecord, authorization string) error {
	payload, err := r.builder.Envelope(record.ObjectType, record.Message, authorization)
	if err == nil {
		err = r.publishAndConfirm(ctx, "lfx.index."+string(record.ObjectType), payload)
	}
	if err != nil {
		return r.retry(ctx, record, err)
	}
	acknowledged, err := r.outbox.MarkSent(ctx, record)
	if err == nil && !acknowledged {
		err = errors.New("claim was taken over before the PubAck was recorded")
	}
	if err != nil {
		auditRelayAckFailures.Add(1)
		r.logger.ErrorContext(ctx, "audit event published but not marked sent", "event_id", record.EventID,
			"object_type", record.ObjectType, "error", err.Error())
		return fmt.Errorf("mark audit event %s sent: %w", record.EventID, err)
	}
	auditRelayPublished.Add(1)
	return nil
}

func (r *AuditRelay) retry(ctx context.Context, record domain.AuditOutboxRecord, cause error) error {
	reason := cause.Error()
	acknowledged, deadLettered, err := r.outbox.MarkRetry(ctx, record, reason)
	r.logger.ErrorContext(ctx, "audit event delivery failed", "event_id", record.EventID,
		"object_type", record.ObjectType, "origin", record.Origin, "attempt", record.Attempts,
		"dead_lettered", deadLettered, "error", reason)
	switch {
	case err != nil:
		return fmt.Errorf("mark audit event %s for retry: %w", record.EventID, err)
	case !acknowledged:
		return fmt.Errorf("mark audit event %s for retry was not acknowledged", record.EventID)
	}
	auditRelayRetried.Add(1)
	if deadLettered {
		auditRelayDeadLettered.Add(1)
	}
	return fmt.Errorf("deliver audit event %s: %w", record.EventID, cause)
}

func (r *AuditRelay) publishAndConfirm(ctx context.Context, subject string, payload []byte) error {
	ctx, cancel := context.WithTimeout(ctx, r.publishTimeout)
	defer cancel()
	if _, err := r.conn.PublishMsg(ctx, &nats.Msg{Subject: subject, Data: payload}); err != nil {
		return fmt.Errorf("indexer publish: %w", err)
	}
	return nil
}

// prune deletes sent rows past the retention window, at most once a minute. Pending and
// dead-letter rows are never pruned.
func (r *AuditRelay) prune(ctx context.Context) {
	now := r.clock()
	if r.retention <= 0 || now.Sub(r.lastPrune) < auditPruneInterval {
		return
	}
	r.lastPrune = now
	pruned, err := r.outbox.PruneSent(ctx, now.Add(-r.retention), auditPruneBatch)
	if err != nil {
		r.logger.ErrorContext(ctx, "prune sent audit events failed", "error", err.Error())
		return
	}
	auditRelayPruned.Add(pruned)
}

// Run delivers a batch every interval until ctx is cancelled.
func (r *AuditRelay) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := r.RunOnce(ctx); err != nil {
			r.logger.ErrorContext(ctx, "audit relay round failed", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
