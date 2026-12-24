<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# Data Model: Program Activity Log

Phase 1 of [plan.md](./plan.md). Field-level wire formats are in
[contracts/audit-events.md](./contracts/audit-events.md). This file covers the stored entities,
their rules, and their state changes.

## Mentorship database (new tables)

Both tables are created in the `mentorship` schema by one new migration pair,
`009_audit_outbox.up.sql` and `009_audit_outbox.down.sql`. The rollback plan is in
[research.md R16](./research.md#r16-rollback).

### `audit_outbox`

One row per audit event. Rows are never updated except for delivery state, and never deleted
except by retention pruning of `sent` rows. Pruning keeps each resource's newest `backfill` row,
the bootstrap's durable record that the resource is registered (PR #514 review).

| Column | Type | Rules |
|---|---|---|
| `id` | `BIGINT GENERATED ALWAYS AS IDENTITY` | Primary key, and the claim order |
| `event_id` | `TEXT NOT NULL UNIQUE` | Publisher-wide delivery identity, a UUID, assigned once in the source transaction |
| `object_type` | `TEXT NOT NULL` | `mentorship_program`, `mentorship_program_term` or `mentorship_program_member` (CHECK) |
| `object_uid` | `UUID NOT NULL` | The resource's UID |
| `program_uid` | `UUID NOT NULL` | The program the resource belongs to (itself for a program), for operator queries |
| `origin` | `TEXT NOT NULL` | `mutation`, `reindex` or `backfill` (CHECK) |
| `resource_revision` | `BIGINT NOT NULL` | Copied from `audit_resource_revisions` at capture time |
| `message` | `JSONB NOT NULL` | The frozen `MessageV2` JSON, with `headers: null`. It holds no credentials and no email addresses |
| `state` | `TEXT NOT NULL DEFAULT 'pending'` | `pending`, `in_flight`, `sent` or `dead_letter` (CHECK) |
| `attempts` | `INTEGER NOT NULL DEFAULT 0` | Delivery attempts so far |
| `next_attempt_at` | `TIMESTAMPTZ NOT NULL DEFAULT NOW()` | Backoff schedule |
| `claimed_at` | `TIMESTAMPTZ` | Set while `in_flight`. A stale claim is reclaimed |
| `last_error` | `TEXT` | Error class and message for the last failed attempt, never payload values |
| `created_on` | `TIMESTAMPTZ NOT NULL DEFAULT NOW()` | Capture time |
| `sent_on` | `TIMESTAMPTZ` | Time of the PubAck |

Indexes:

- partial `(next_attempt_at, id) WHERE state IN ('pending','in_flight')`, for claiming;
- `(state, sent_on)`, for pruning;
- `(program_uid, id)`, for operators.

### `audit_resource_revisions`

| Column | Type | Rules |
|---|---|---|
| `resource_type` | `TEXT NOT NULL` | The same CHECK as `audit_outbox.object_type` |
| `resource_uid` | `UUID NOT NULL` | No foreign key, so the row outlives the resource |
| `revision` | `BIGINT NOT NULL CHECK (revision >= 1)` | The last authoritative business revision |
| | | Primary key `(resource_type, resource_uid)` |

- A mutation does `INSERT … VALUES (…, 1) ON CONFLICT DO UPDATE SET revision = revision + 1
  RETURNING revision`.
- A reindex reads the value and does not change it. If no row exists yet (before the
  bootstrap), the reindex records nothing (research R4).
- The bootstrap inserts 1 where absent.
- Rows are never deleted. Down migration aside, nothing resets them.

### `audit_program_refreshes` (migration 010)

| Column | Type | Rules |
|---|---|---|
| `program_uid` | `UUID PRIMARY KEY` | One row per program: concurrent requests merge |
| `requested_on` | `TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()` | Updated by each new request |

A write that changes copied or computed program data (counters, project metadata) queues a
request in its own transaction instead of capturing a reindex there. `AuditRefresher` then locks
the program row first, reads its revision and document together, and captures one `reindex` with a
statement-time `occurred_at`. A request queued after the worker read it stays for the next round.
This keeps a rename racing an acceptance, or two concurrent graduations, from leaving a stale
count in search (PR #512 review), without inverting the lock order of the writes.

### Unchanged tables

`programs`, `program_terms`, `program_members`, `program_skills` and `users` gain no columns.
`index_outbox` keeps serving applications and tasks. It stops receiving `mentorship_program`
rows while capture is on (the fence).

## Domain types (`internal/domain`)

| Type | File | Purpose |
|---|---|---|
| `AuditActor` (string ref) and `ContextWithAuditActor` / `AuditActorFromContext` | `audit_actor.go` | The actor ref in the context. Constructors `UserActor(principal)` and `ServiceActor(client)` validate the grammar |
| `AuditOrigin` (`mutation`, `reindex`, `backfill`), with `IsValid()` | `audit_outbox.go` | A named string type, kept in sync with the CHECK, per the Code Style rules |
| `AuditObjectType` (three constants), with `IsValid()` | `audit_outbox.go` | The same |
| `AuditOutboxRecord` and the `AuditOutboxRepository` interface (`Claim`, `MarkSent`, `MarkRetry`, `Requeue`, `PruneSent`, `Stats`) | `audit_outbox.go` | The relay's view, mirroring `IndexOutboxRepository` |
| `ErrWritesPaused` | `errors.go` | Returned by audited writes while `AUDIT_WRITES_PAUSED` is on. `respond.go` maps it to 503 |
| `ProgramSnapshot`, `ProgramTermSnapshot`, `ProgramMemberSnapshot` | `models/audit_snapshot.go` | The closed snapshot shapes below. Pure data, with no JSON tags beyond the schema names |

## Snapshot schemas

Each schema is closed: these fields and no others. Every field is required, and nullable only
where marked. The same definitions go into the indexer policy (#502).

### `mentorship_program.v1`

| Field | Type | Source column |
|---|---|---|
| `name` | string | `programs.name` |
| `slug` | string | `programs.slug` |
| `status` | string, one of `pending`, `published`, `rejected`, `archived`, `hidden` | `programs.status` |
| `project_uid` | string | `programs.lf_project_uid`. Never null: creating a program requires a project, and every prod row has one |
| `is_paid` | boolean | `programs.is_paid` |
| `accept_applications` | boolean | `programs.accept_applications` |
| `terms_and_conditions` | boolean | `programs.terms_and_conditions` |
| `description` | string, nullable | `programs.description` |
| `logo_url` | string, nullable | `programs.logo_url` |
| `website_url` | string, nullable | `programs.website_url` |
| `repo_link` | string, nullable | `programs.repo_link` |
| `code_of_conduct` | string, nullable | `programs.code_of_conduct` |
| `industry` | string, nullable | `programs.industry`: the comma-separated "Technologies" that Self Serve edits, stored as sent |
| `cii_project_id` | string, nullable | `programs.cii_project_id`, which Self Serve sends on program updates |
| `skills` | array of string, sorted | `program_skills.skill` |
| `task_templates` | array of objects, nullable (null when the column is null) | `programs.task_templates`, decoded as the backend's task template (see below) |

Each `task_templates` item is a closed object with exactly these keys, in the stored order:

| Key | Type | Notes |
|---|---|---|
| `name` | string, required | |
| `description` | string, nullable | |
| `submitFile` | string, nullable | |
| `dueDate` | string, nullable | Stored as text, copied unchanged |
| `custom` | boolean, required | Templates imported before the normalization migration store a string (`"true"`, `"false"` or `"undefined"`). The snapshot normalizes it the way the backend decoder does: only `"true"` (any case) is `true` |

Keys outside this list are dropped from the snapshot. This is the shape the backend decoder
(`taskTemplate` in `internal/service/application_service.go`) reads, and the same decoder builds
the snapshot. Stored templates therefore always produce the same snapshot, and a legacy string
never shows up as a change.

### `mentorship_program_term.v1`

| Field | Type | Source column |
|---|---|---|
| `name` | string | `program_terms.name` |
| `status` | string, one of `open`, `closed`, `deleted` | `program_terms.status` |
| `start_date_time` | RFC3339 string, nullable | `program_terms.start_date_time` |
| `end_date_time` | RFC3339 string, nullable | `program_terms.end_date_time` |
| `application_start_date` | RFC3339 string, nullable | `program_terms.application_start_date` |
| `application_end_date` | RFC3339 string, nullable | `program_terms.application_end_date` |

### `mentorship_program_member.v1`

| Field | Type | Source |
|---|---|---|
| `member_type` | string, `mentor` or `program_admin` | `program_members.member_type` |
| `status` | string, one of `invited`, `requested`, `pending`, `approved`, `declined`, `withdrawn`; nullable for legacy rows | `program_members.status` |
| `username` | string, nullable | `users.lfid` through `program_members.user_id`. Null for an email invitation (`user_id IS NULL`) |

There is no email address, user UUID or name. The tab resolves the member's display name from
`username`.

## Rules derived from the requirements

| Rule | From | Where enforced |
|---|---|---|
| An event is written in the same transaction as its change, or not at all | FR-002 | Repository helper. Integration tests force a failure after the event insert |
| Equal before and after snapshots write no mutation, only a reindex if the projection changed | FR-002 (Q2) | Helper compares canonical JSON |
| Copied or computed data writes `reindex` with the unchanged revision | FR-006 | `enqueueProgramIndexByID` callers (counters, project sync, member username refresh). The funding stats sync records nothing (contracts/audit-events.md) become reindex paths |
| A reindex for a resource with no revision row writes nothing and never fails the transaction | FR-015, research R4 | Capture helper. Integration test in `audit_capture_integration_test.go` |
| Terms created by program enrollment each get a `created` event | FR-001 | `ProgramRepository.CreateEnrollment` |
| Bulk term edits in a program update record one event per term added, changed or removed | FR-001 | `replaceOpenTerms`, called by `ProgramRepository.Update` |
| One event per changed member row. A claim that reuses an existing mentor row records two | FR-001 | `ProgramMemberRepository.ClaimEmailInvite` |
| A missing actor fails the write while capture is on | FR-004, contract | Helper returns an internal error. Every write path's test sets an actor |
| Deleting a program writes one `deleted` event per term, per member, and for the program | FR-005 | `ProgramRepository.Delete` |
| No member snapshot holds an email address | FR-008 | Schema has no such field. A unit test scans snapshots for `@` |
| An oversized envelope fails the write | contract (1 MiB) | SDK builder. The bootstrap dry run finds existing oversized rows first |

## State changes

### Outbox row

```text
pending ──claim──▶ in_flight ──PubAck──▶ sent ──(after AUDIT_OUTBOX_RETENTION)──▶ pruned
   ▲                   │
   │             publish failed
   │                   ▼
   └──backoff── attempts < max ──────────▶ dead_letter (at max attempts)
                                               │
                                outbox-repair audit --event-id … (same bytes)
                                               ▼
                                            pending
```

A stale `in_flight` claim, held longer than the delivery deadline, returns to `pending`. Each
failed attempt logs an error (FR-008a).

### How the tab reads membership events

The tab maps each member event to a label. Hiding is decided by the rule in FR-011: the four
self-service labels are hidden only when `member_type = mentor` and
`actor_ref = "user:" + after.username`, or `before.username` for a deletion.

Rows are matched in order, and the first match wins. "By the member" means
`actor_ref = "user:" + after.username`.

| Action | Before → after `status` | Label | Self-service? |
|---|---|---|---|
| created | → `invited` | Invited | no |
| created | → `approved` | Added | no |
| created | → `requested` / `pending` | Asked to join | yes |
| updated | `withdrawn` → `requested` / `pending` (a renewed request) | Asked to join | yes |
| updated | any → `approved`, by the member | Accepted invitation | yes |
| updated | `requested`/`pending` → `approved` | Request approved | no |
| updated | `invited` → `declined` | Declined invitation | yes |
| updated | `requested`/`pending` → `declined` | Request declined | no |
| updated | `requested`/`pending` → `withdrawn` | Withdrew | yes |
| updated | `approved` → `withdrawn` | Removed | no |
| updated | other | Changed (field diff) | no |
| deleted | any → | Removed | no |

A mentor can withdraw only a `requested` or `pending` membership (`selfWithdrawableStatuses` in
`internal/service/program_member_service.go`). `approved` → `withdrawn` is the admin edge in
`memberTransitions`, which removes an active mentor. It is labelled "Removed" and never hidden,
even when the admin removes their own mentor membership (spec Story 2, scenario 3).

The "any → `approved`, by the member" row covers both kinds of acceptance:

- accepting an invitation addressed to the member's LF account (`invited` → `approved`);
- claiming an email invitation, which links the member's account (username null before, set
  after). When the mentor already has a row in a reusable state (`invited`, `requested`,
  `pending`, `declined` or `withdrawn`), the claim approves that row and deletes the email
  invitation in the same transaction. That gives two entries: the reused row's acceptance
  (hidden), and "Removed" for "Email invitation" by the mentor (shown, because a member with no
  username is never hidden).

- A member whose snapshot `username` is null is an email invitation. The tab names it
  "Email invitation", because the snapshot holds no email address.
- When an admin invites the LF account behind an existing email invitation, the backend deletes
  the email invitation. The tab shows that deletion as "Removed" for "Email invitation", next to
  the new "Invited" entry.
