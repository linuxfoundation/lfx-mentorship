// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/linuxfoundation/lfx-v2-indexer-service/pkg/types"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
)

const (
	bootstrapPageSize = 200
	// bootstrapReasonNoProject reports a program whose backfill has no project scope to carry.
	bootstrapReasonNoProject = "program has no LF project"
)

// BootstrapOptions selects how AuditBootstrapper.Run registers existing rows.
type BootstrapOptions struct {
	// DryRun builds and validates every event without writing anything.
	DryRun bool
	// Refresh registers every row again for re-adoption after a rollback: it advances each
	// revision by one and appends a fresh backfill, even for rows that already have one.
	Refresh bool
}

// BootstrapReport counts what a run did per object type. It holds IDs, never personal data.
type BootstrapReport struct {
	Registered map[domain.AuditObjectType]int `json:"registered"`
	Skipped    map[domain.AuditObjectType]int `json:"skipped"`
	// Unregistrable lists rows whose backfill cannot be built: an envelope over the size limit or
	// a program with no LF project. They are left alone and need a repair before go-live.
	Unregistrable []BootstrapProblem `json:"unregistrable"`
}

// BootstrapProblem names a row the bootstrap cannot register, and why.
type BootstrapProblem struct {
	ObjectType domain.AuditObjectType `json:"object_type"`
	ObjectUID  string                 `json:"object_uid"`
	Reason     string                 `json:"reason"`
}

// VerifyReport lists, per type, existing rows whose newest backfill has not been delivered at the
// row's current revision. It checks delivery to the broker only, not that the indexer applied it.
type VerifyReport struct {
	Rows map[domain.AuditObjectType]int      `json:"rows"`
	Gaps map[domain.AuditObjectType][]string `json:"gaps"`
}

// AuditBootstrapper registers the starting state of existing programs, terms and members as
// projection-only backfill events, which add no history (research R13).
type AuditBootstrapper struct {
	pool    *pgxpool.Pool
	builder *audit.Builder
	actor   domain.AuditActor
	newID   func() string
}

// NewAuditBootstrapper returns a bootstrapper that records backfills under Mentorship's service
// actor. It writes whatever the capture switches say, so the command decides when it may run.
func NewAuditBootstrapper(pool *pgxpool.Pool, builder *audit.Builder, actor domain.AuditActor) *AuditBootstrapper {
	return &AuditBootstrapper{pool: pool, builder: builder, actor: actor, newID: uuid.NewString}
}

// backfillSource is one existing row as a backfill event carries it.
type backfillSource struct {
	programUID string
	data       any
	config     *types.IndexingConfig
	scope      []string
}

// bootstrapTypes lists the audited types in registration order, and bootstrapTables their tables.
var (
	bootstrapTypes  = []domain.AuditObjectType{domain.AuditObjectProgram, domain.AuditObjectProgramTerm, domain.AuditObjectProgramMember}
	bootstrapTables = map[domain.AuditObjectType]string{
		domain.AuditObjectProgram:       "programs",
		domain.AuditObjectProgramTerm:   "program_terms",
		domain.AuditObjectProgramMember: "program_members",
	}
)

// Run registers every existing row, one transaction per row, in pages of IDs.
func (b *AuditBootstrapper) Run(ctx context.Context, opts BootstrapOptions) (BootstrapReport, error) {
	report := BootstrapReport{Registered: map[domain.AuditObjectType]int{}, Skipped: map[domain.AuditObjectType]int{}}
	for _, objectType := range bootstrapTypes {
		after := ""
		for {
			ids, err := b.page(ctx, objectType, after)
			if err != nil {
				return report, err
			}
			if len(ids) == 0 {
				break
			}
			for _, id := range ids {
				registered, problem, err := b.registerOne(ctx, objectType, id, opts)
				switch {
				case err != nil:
					return report, err
				case problem != nil:
					report.Unregistrable = append(report.Unregistrable, *problem)
				case registered:
					report.Registered[objectType]++
				default:
					report.Skipped[objectType]++
				}
			}
			after = ids[len(ids)-1]
		}
	}
	return report, nil
}

func (b *AuditBootstrapper) page(ctx context.Context, objectType domain.AuditObjectType, after string) ([]string, error) {
	rows, err := b.pool.Query(ctx, `SELECT id::text FROM `+bootstrapTables[objectType]+` WHERE ($1 = '' OR id > $1::uuid) ORDER BY id LIMIT $2`, after, bootstrapPageSize)
	if err != nil {
		return nil, fmt.Errorf("page %s: %w", objectType, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("page %s: %w", objectType, err)
	}
	return ids, nil
}

// registerOne appends one row's backfill in its own transaction. It reports whether it registered
// the row, or why the row cannot be registered.
func (b *AuditBootstrapper) registerOne(ctx context.Context, objectType domain.AuditObjectType, id string, opts BootstrapOptions) (bool, *BootstrapProblem, error) {
	tx, err := b.pool.Begin(ctx)
	if err != nil {
		return false, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	source, err := loadBackfillSource(ctx, tx, objectType, id)
	if errors.Is(err, models.ErrProgramWithoutProject) {
		return false, &BootstrapProblem{ObjectType: objectType, ObjectUID: id, Reason: bootstrapReasonNoProject}, nil
	}
	if err != nil || source == nil {
		return false, nil, err // a row deleted since the page was read is simply gone
	}
	// A dry run builds every row, registered or not: --refresh, which it previews, rebuilds them all.
	if !opts.Refresh && !opts.DryRun {
		var registered bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM audit_outbox WHERE object_type = $1 AND object_uid = $2 AND origin = 'backfill')`,
			objectType, id).Scan(&registered); err != nil {
			return false, nil, fmt.Errorf("check backfill of %s %s: %w", objectType, id, err)
		}
		if registered {
			return false, nil, nil
		}
	}

	var revision int64
	switch {
	case opts.DryRun:
		revision = 1 // only to build and validate the event
	case opts.Refresh:
		// The rows changed unrecorded while capture was off: one new revision stands for that.
		err = tx.QueryRow(ctx, `
			INSERT INTO audit_resource_revisions (resource_type, resource_uid, revision) VALUES ($1, $2, 1)
			ON CONFLICT (resource_type, resource_uid) DO UPDATE SET revision = audit_resource_revisions.revision + 1
			RETURNING revision`, objectType, id).Scan(&revision)
	default:
		err = tx.QueryRow(ctx, `
			INSERT INTO audit_resource_revisions (resource_type, resource_uid, revision) VALUES ($1, $2, 1)
			ON CONFLICT (resource_type, resource_uid) DO UPDATE SET revision = audit_resource_revisions.revision
			RETURNING revision`, objectType, id).Scan(&revision)
	}
	if err != nil {
		return false, nil, fmt.Errorf("revision of %s %s: %w", objectType, id, err)
	}
	event := audit.Event{
		ObjectType:     objectType,
		ObjectUID:      id,
		Action:         audit.ActionUpdated,
		Origin:         domain.AuditOriginBackfill,
		EventID:        b.newID(),
		Revision:       revision,
		Actor:          b.actor,
		ScopeBefore:    source.scope,
		ScopeAfter:     source.scope,
		Data:           source.data,
		IndexingConfig: source.config,
	}
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&event.OccurredAt); err != nil {
		return false, nil, err
	}
	message, err := b.builder.Build(event)
	if err != nil {
		return false, &BootstrapProblem{ObjectType: objectType, ObjectUID: id, Reason: err.Error()}, nil
	}
	if opts.DryRun {
		return true, nil, nil
	}
	if err := appendAuditEvent(ctx, tx, domain.AuditOutboxRecord{
		EventID: event.EventID, ObjectType: objectType, ObjectUID: id, ProgramUID: source.programUID,
		Origin: domain.AuditOriginBackfill, ResourceRevision: revision, Message: message,
	}); err != nil {
		return false, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, nil, err
	}
	return true, nil, nil
}

// loadBackfillSource reads and locks one row and builds its search document, config and scope.
func loadBackfillSource(ctx context.Context, tx pgx.Tx, objectType domain.AuditObjectType, id string) (*backfillSource, error) {
	switch objectType {
	case domain.AuditObjectProgram:
		if err := tx.QueryRow(ctx, `SELECT id FROM programs WHERE id = $1 FOR UPDATE`, id).Scan(new(string)); errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		} else if err != nil {
			return nil, err
		}
		program, err := scanProgram(tx.QueryRow(ctx, `SELECT`+programSelectCols+programsWithFundingFrom+` WHERE programs.id = $1`, id))
		if err != nil {
			return nil, fmt.Errorf("load program %s: %w", id, err)
		}
		scope := programScope(program)
		if len(scope) == 0 {
			return nil, models.ErrProgramWithoutProject
		}
		document, err := programIndexDocument(ctx, tx, program)
		if err != nil {
			return nil, err
		}
		return &backfillSource{programUID: id, data: document,
			config: newProgramAuditIndexConfig(program), scope: scope}, nil
	case domain.AuditObjectProgramTerm:
		term, err := scanProgramTerm(tx.QueryRow(ctx, `SELECT`+programTermCols+` FROM program_terms WHERE id = $1 FOR UPDATE`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("load term %s: %w", id, err)
		}
		return &backfillSource{programUID: term.ProgramID, data: NewProgramTermIndexDocument(term),
			config: NewProgramTermIndexConfig(term), scope: []string{programRef(term.ProgramID)}}, nil
	case domain.AuditObjectProgramMember:
		member, err := scanProgramMember(tx.QueryRow(ctx, `SELECT `+programMemberCols+` FROM program_members WHERE id = $1 FOR UPDATE`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("load member %s: %w", id, err)
		}
		username, err := memberUsername(ctx, tx, member)
		if err != nil {
			return nil, err
		}
		return &backfillSource{programUID: member.ProgramID, data: NewProgramMemberIndexDocument(member, username),
			config: NewProgramMemberIndexConfig(member), scope: []string{programRef(member.ProgramID)}}, nil
	}
	return nil, fmt.Errorf("unknown audited type %q", objectType)
}

// verifyGapsQuery lists the rows of one table whose newest backfill is missing, not yet sent, or
// not at the row's current revision ($1 is the object type).
const verifyGapsQuery = `
	WITH latest AS (
		SELECT DISTINCT ON (object_uid) object_uid, state, resource_revision
		FROM audit_outbox
		WHERE object_type = $1 AND origin = 'backfill'
		ORDER BY object_uid, id DESC
	)
	SELECT t.id::text
	FROM %s t
	LEFT JOIN latest l ON l.object_uid = t.id
	LEFT JOIN audit_resource_revisions r ON r.resource_type = $1 AND r.resource_uid = t.id
	WHERE l.object_uid IS NULL OR l.state <> 'sent' OR r.revision IS NULL OR l.resource_revision <> r.revision
	ORDER BY t.id`

// Verify reports the rows whose newest backfill has not been delivered at their current revision.
// Run it while writes are paused: a later change moves a row's revision past its backfill.
func (b *AuditBootstrapper) Verify(ctx context.Context) (VerifyReport, error) {
	report := VerifyReport{Rows: map[domain.AuditObjectType]int{}, Gaps: map[domain.AuditObjectType][]string{}}
	for objectType, table := range bootstrapTables {
		var count int
		if err := b.pool.QueryRow(ctx, `SELECT COUNT(*) FROM `+table).Scan(&count); err != nil {
			return report, fmt.Errorf("count %s: %w", table, err)
		}
		report.Rows[objectType] = count
		rows, err := b.pool.Query(ctx, fmt.Sprintf(verifyGapsQuery, table), objectType)
		if err != nil {
			return report, fmt.Errorf("verify %s: %w", objectType, err)
		}
		gaps, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return report, fmt.Errorf("verify %s: %w", objectType, err)
		}
		report.Gaps[objectType] = gaps
	}
	return report, nil
}

// HasGaps reports whether any row is not yet delivered.
func (r VerifyReport) HasGaps() bool {
	for _, gaps := range r.Gaps {
		if len(gaps) > 0 {
			return true
		}
	}
	return false
}
