---

description: "Task list for the Program Activity Log (issue #494, phase 1)"
---

<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# Tasks: Program Activity Log

**Input**: Design documents from `specs/002-program-activity-log/`

**Prerequisites**: [plan.md](./plan.md), [spec.md](./spec.md), [research.md](./research.md),
[data-model.md](./data-model.md), [contracts/](./contracts/), [quickstart.md](./quickstart.md)

**Tests**: Included. Constitution Principle IV requires new behavior to be tested in the
established suites for its layer. Write each story's tests first and confirm they fail.

**Organization**: Tasks are grouped by user story, so each story can be built and tested on its
own.

## Format: `[ID] [P?] [Story] Description`

- **[P]**: Can run in parallel (different files, no dependencies)
- **[Story]**: Which user story this task belongs to (US1, US2, US3)
- Include exact file paths in descriptions

## Path Conventions

Tasks span three repos:

| Path form | Repo |
|---|---|
| `backend/…`, `docs/…` | lfx-mentorship (this repo), issues #501 and #506 |
| `lfx-self-serve:` + `apps/lfx-one/src/…`, `packages/shared/src/…`, `e2e/…` | linuxfoundation/lfx-self-serve, issue #503. Follow its `AGENTS.md`, `.claude/rules/` and `docs/reviews/` |
| `lfx-v2-argocd:` + `…` | linuxfoundation/lfx-v2-argocd, issue #502 |

Field constraints are cited as `data-model.md` + `Entity.field`. The canonical definitions live
there and are not repeated here.

---

## Phase 1: Setup (Shared Infrastructure)

**Purpose**: Dependencies and the feature flag that every later task builds on

- [X] T001 Confirm the design doc from PR #504 is merged to `main` at `docs/activity-log.md`, then
  create the implementation branch from `main`. The plan, contracts and tasks refer to that file
- [X] T002 Add the indexer SDK `github.com/linuxfoundation/lfx-v2-indexer-service/pkg/types`,
  pinned to the reviewed commit (research R3), in `backend/go.mod` and `backend/go.sum`. Check the
  module path and commit with Jordan Evans, and run `make build`
- [X] T003 [P] Add the `MENTORSHIP_ACTIVITY_LOG_FLAG` flag (`mentorship-activity-log`, default off,
  gating the tab in the browser only) with the house-style doc comment in
  `lfx-self-serve: packages/shared/src/constants/feature-flags.constants.ts`

---

## Phase 2: Foundational (Blocking Prerequisites)

**Purpose**: The outbox, revisions, actor capture, envelope builder, relay, switches and the
empty Activity tab. Every story depends on these.

**⚠️ CRITICAL**: No user story work can begin until this phase is complete

### Mentorship backend: storage and domain

- [X] T004 Write `backend/db/migrations/009_audit_outbox.up.sql`. It creates the `audit_outbox`
  table with every column, CHECK, default and index defined in `data-model.md`:
  - `audit_outbox.id`, `audit_outbox.event_id`, `audit_outbox.object_type`,
    `audit_outbox.object_uid`, `audit_outbox.program_uid`, `audit_outbox.origin`;
  - `audit_outbox.resource_revision`, `audit_outbox.message`, `audit_outbox.state`,
    `audit_outbox.attempts`, `audit_outbox.next_attempt_at`, `audit_outbox.claimed_at`;
  - `audit_outbox.last_error`, `audit_outbox.created_on`, `audit_outbox.sent_on`.

  It also creates `audit_resource_revisions` with `audit_resource_revisions.resource_type`,
  `audit_resource_revisions.resource_uid` (no foreign key) and `audit_resource_revisions.revision`.

  Use the `BEGIN; SET LOCAL search_path TO mentorship, public; … COMMIT;` form, and an SPDX
  header. The header comment must state the rollback plan from research R16 (Principle III)
- [X] T005 Write `backend/db/migrations/009_audit_outbox.down.sql`, which drops both tables. Its
  header comment must say it is safe only before go-live and must never be run once events have
  been delivered (research R16)
- [X] T006 [P] Create `backend/internal/domain/audit_actor.go`:
  - the `AuditActor` ref type;
  - `UserActor(principal)` and `ServiceActor(client)` constructors that validate the ref grammar
    in contracts/audit-events.md;
  - `ContextWithAuditActor` and `AuditActorFromContext`.
- [X] T007 [P] Create `backend/internal/domain/audit_outbox.go`:
  - named string types `AuditOrigin` (values of `data-model.md` `audit_outbox.origin`) and
    `AuditObjectType` (values of `data-model.md` `audit_outbox.object_type` and
    `audit_resource_revisions.resource_type`), each with `IsValid()`;
  - `AuditOutboxRecord`;
  - the `AuditOutboxRepository` interface (`Append`, `Claim`, `MarkSent`, `MarkRetry`,
    `Requeue`, `PruneSent`, `Stats`), mirroring `backend/internal/domain/index_outbox.go`.
- [X] T008 [P] Add `ErrWritesPaused` to `backend/internal/domain/errors.go`. Map it to 503 with
  `Retry-After: 300` in `backend/internal/handler/respond.go`, with a case in
  `backend/internal/handler/respond_test.go`
- [X] T009 [P] Unit tests in `backend/internal/domain/audit_actor_test.go` and
  `backend/internal/domain/audit_outbox_test.go`:
  - user refs;
  - service refs from an `@clients` principal, with the suffix stripped;
  - grammar rejection;
  - `IsValid()` accepting exactly the CHECK values.
- [X] T010 Implement `backend/internal/infrastructure/db/audit_outbox_repository.go`:
  - `Append`: one row per event; `data-model.md` `audit_outbox.event_id` is unique;
  - `Claim`: `FOR UPDATE SKIP LOCKED` in `audit_outbox.id` order; an optional backfill-only
    filter on `audit_outbox.origin`; stale `audit_outbox.claimed_at` reclaimed;
  - `MarkSent`: sets `audit_outbox.sent_on`;
  - `MarkRetry`: increments `audit_outbox.attempts`, sets `audit_outbox.next_attempt_at` with
    backoff, records `audit_outbox.last_error` without payload values, and moves to
    `dead_letter` at the max;
  - `Requeue`: same bytes in `audit_outbox.message`;
  - `PruneSent`: only `audit_outbox.state` = `sent` older than the retention, in batches of
    1,000;
  - `Stats`: counts and age per state.

  The state changes follow data-model.md "Outbox row"
- [X] T011 Integration test in
  `backend/internal/infrastructure/db/audit_outbox_repository_integration_test.go` (build tag
  `integration`):
  - two concurrent claims never overlap;
  - the backfill-only filter;
  - retry, then dead letter at max attempts;
  - prune keeps pending, in-flight and dead-letter rows;
  - requeue preserves the stored message.
- [X] T012 Create `backend/internal/infrastructure/audit/builder.go`. It wraps `types.NewMessageV2`,
  `NewAuditSnapshots` and `NewAuditAttribution`, and returns the frozen `MessageV2` JSON with
  `headers: null`, following contracts/audit-events.md "Envelope". It also provides:
  - a schema registry that per-type validators register into (filled by US1 and US2);
  - `SnapshotsEqual`, a canonical-JSON comparison for the no-op rule (research R6);
  - publisher `mentorship-service`.
- [X] T013 [P] Unit test in `backend/internal/infrastructure/audit/builder_test.go`:
  - action and side rules: created has `after` only, deleted has `before` only, updated has both;
  - `reindex` and `backfill` carry no content;
  - stored headers are null;
  - an oversized envelope is rejected;
  - an unregistered schema is rejected;
  - equal actor refs.
- [X] T014 Create `backend/internal/infrastructure/db/audit_capture.go`. Its `AuditCapture`
  struct holds the switches and is injected into repositories. It provides:
  - `Gate(ctx)`: returns `domain.ErrWritesPaused` while paused;
  - `Record(ctx, tx, change)`:
    - reads the actor from the context, and fails closed when capture is on and the actor is
      missing (research R7);
    - upserts `data-model.md` `audit_resource_revisions.revision` for
      `audit_resource_revisions.resource_type` and `audit_resource_revisions.resource_uid` (a
      mutation increments it, a reindex copies it);
    - records nothing for a reindex of a resource that has no revision row yet, because the
      bootstrap will capture its latest state (research R4);
    - applies the no-op rule;
    - builds the envelope with T012 and appends it with T010;
  - the legacy fence: while capture is on, `enqueueProgramIndex` and `enqueueProgramIndexDelete`
    in `backend/internal/infrastructure/db/program_repository.go` write no `index_outbox` row.
- [X] T015 Integration test in
  `backend/internal/infrastructure/db/audit_capture_integration_test.go`:
  - the revision increments, and survives deletion of the source row;
  - a no-op produces a reindex only when the projection changed;
  - a reindex for a resource with no revision row writes no event, creates no revision row and
    does not fail the transaction. An application decision that refreshes such a program's
    counters still commits;
  - a missing actor fails while capture is on;
  - with capture off, nothing is written and `index_outbox` behaves as today;
  - a transaction rolled back after `Record` leaves no row;
  - `Gate` returns `ErrWritesPaused`.
- [X] T016 [P] Create the middleware `backend/internal/handler/audit_actor.go`, with tests in
  `backend/internal/handler/audit_actor_test.go`. It maps `auth.PrincipalFromContext` to
  `UserActor` or `ServiceActor` (`Principal.IsM2M()`), and sets no actor for an anonymous caller.
  Register it next to the index-metadata middleware in `backend/cmd/mentorship-api/server.go`
- [X] T017 Parse and validate the `AUDIT_*` settings from contracts/configuration.md in a shared
  loader, `backend/internal/infrastructure/audit/config.go`, with cases in `config_test.go`. The
  API (`backend/cmd/mentorship-api/config.go`), `term-status`, `program-project-sync` and
  `audit-bootstrap` all use it, so every entrypoint reads the same switches:
  - dispatch requires capture and a token file;
  - capture requires `AUDIT_SERVICE_ACTOR`;
  - retention is at least `48h`.
- [X] T018 Implement `backend/internal/infrastructure/indexer/audit_relay.go`, with unit tests in
  `backend/internal/infrastructure/indexer/audit_relay_test.go` using a fake publisher:
  - reads `AUDIT_TOKEN_FILE` at each delivery; a missing or empty file pauses dispatch, logs a
    warning and keeps rows;
  - origin gating: backfill-only, or all origins;
  - `MessageV2.Envelope` with fresh `authorization`, published to `lfx.index.<type>`; only a
    PubAck counts as sent;
  - each failed attempt is logged as an error with the event ID, type and reason, never the
    payload (spec FR-008a);
  - `expvar` counters matching `relay.go`;
  - a prune loop using `AUDIT_OUTBOX_RETENTION`.
- [X] T019 Wire `AuditCapture` into the program, term, member and file repositories, and start
  the audit relay when either dispatch switch is on, in `backend/cmd/mentorship-api/server.go`.
  The jobs build their repositories themselves, so wire the same `AuditCapture` (from T017's
  shared loader) into:
  - `backend/cmd/term-status/main.go`, so automatic closures are captured;
  - `backend/cmd/program-project-sync/main.go`, so `SyncProjectMetadata` records `reindex` and
    stays behind the legacy fence.

  `backend/cmd/program-funding-stats-sync` writes only `program_funding_stats`, which is in
  neither a snapshot nor the program search document, so it needs no capture. With capture
  off, the existing job tests must still pass unchanged. The capture-on assertions for these
  jobs need US1's capture paths, so they are in T029 (project sync) and T039 (term status)
- [X] T020 Add the `audit.*` values and wiring to the chart, following contracts/configuration.md:
  - `backend/charts/lfx-mentorship-backend/values.yaml`;
  - `templates/configmap.yaml`;
  - `templates/deployment.yaml`: the token Secret mounted read-only at the `AUDIT_TOKEN_FILE`
    path;
  - `templates/cronjob-term-status.yaml` and `templates/cronjob-project-sync.yaml`: the same
    `AUDIT_*` env as the API;
  - `templates/validate.yaml`: the render-time guards.

  Run `helm template` with each combination

### lfx-self-serve: the empty Activity tab

- [X] T021 [P] Add the `MentorshipProgramActivity` and `FieldChange` interfaces from
  contracts/activity-tab.md to
  `lfx-self-serve: packages/shared/src/interfaces/mentorship-activity.interface.ts`, and export them
  from the interfaces index. Make `countKey` optional on the program-detail tab type
- [X] T022 [P] Add to `lfx-self-serve: packages/shared/src/constants/mentorship.constants.ts` the
  `{ value: 'activity', label: 'Activity' }` entry last, after `terms`, in
  `MENTORSHIP_PROGRAM_DETAIL_TABS`. Add to `packages/shared/src/constants/mentorship-activity.constants.ts`:
  - `MENTORSHIP_ACTIVITY_SYSTEM_ACTOR_REF`, a placeholder until #506 fixes the client name;
  - the field-label map;
  - the long-text field list.
- [X] T023 Add `getMentorshipActivityActor` to
  `lfx-self-serve: packages/shared/src/utils/mentorship-activity.utils.ts`, following mapping rule 1 in
  contracts/activity-tab.md: system ref → "System", other service → client name, person →
  `actor_profile.name`, then username, then principal (clarification Q1). Cover it in
  `mentorship-activity.utils.spec.ts`
- [X] T024 Add `GET /api/mentorship/admin/programs/:programId/activity` and
  `GET /api/mentorship/admin/programs/:programId/activity/access` across the three files:
  - `lfx-self-serve: apps/lfx-one/src/server/routes/mentorship-admin.route.ts`;
  - `apps/lfx-one/src/server/controllers/mentorship-admin.controller.ts`;
  - `apps/lfx-one/src/server/services/mentorship-activity.service.ts` (new).

  Both check `mentorship_program:<uid>#auditor` for the user with
  `AccessCheckService.checkSingleAccessStrict`, following contracts/activity-tab.md "Access":
  - the `access` route returns `{ canView }`;
  - the `activity` route returns a 403 custom error, without calling query-service, when the
    check fails.

  The `activity` route uses `requireUuidParam` and `microserviceProxy.proxyRequest(req, 'LFX_V2_SERVICE',
  '/query/resources/history', 'GET', {parent, page_size: 100, page_token, ...filters})` with the user's
  token. It accepts `action`, `from` and `to` and validates them as contracts/activity-tab.md
  "Validation" says (400 otherwise), narrows the upstream query by `type`, `filters_or` and
  `date_field`/`date_from`/`date_to`, follows `page_token` to the end (at most 50 pages, then
  `truncated: true`), keeps the rows with the chosen label, reverses the list, and lets upstream
  errors through as custom error classes. Mapping events to rows is delegated to shared utils. Add
  specs alongside each file
- [X] T025 [P] Add `getProgramActivity(programId, query)` (`query`: `MentorshipActivityQuery`, the
  action and the range as RFC 3339 instants from the user's local dates) and
  `getProgramActivityAccess(programId)` to
  `lfx-self-serve: apps/lfx-one/src/app/shared/services/mentorship-admin.service.ts`, with
  `logFailure`
- [X] T026 Create the `ActivityTabComponent` in
  `lfx-self-serve: apps/lfx-one/src/app/modules/mentorship/admin/program-detail/components/activity-tab/`
  (ts, html, spec). Model it on `mentors-tab.component.ts`:
  - `input.required` `programId`, OnPush, `toObservable` → `switchMap` → `catchError` →
    `takeUntilDestroyed`;
  - loading, empty, no-filter-match (with "Clear filters"), unavailable-with-retry and loaded
    states, and the truncated notice (contracts/activity-tab.md "Truncated");
  - the approved design (2026-12-14): day headers, one card per event, changes collapsed by
    default, the action and date filters (contracts/activity-tab.md "Filters");
  - "Load more" over the loaded list, 100 at a time;
  - `data-testid` values `mentorship-activity-tab-*`.
- [X] T027 Show the tab only when the flag is on **and** the viewer can read the history:
  - add `@case ('activity')` in
    `lfx-self-serve: apps/lfx-one/src/app/modules/mentorship/admin/program-detail/program-detail.component.{ts,html}`;
  - when the flag is on, call `getProgramActivityAccess` once per program. A mentor reaches
    this page through the `manager` relation, but is not an `auditor`, so a mentor never sees
    the tab (spec Story 1, scenario 7);
  - filter the tab list by `featureFlagService.getBooleanFlag(MENTORSHIP_ACTIVITY_LOG_FLAG, false)`
    and the access result in `packages/shared/src/utils/mentorship.utils.ts`
    (`getMentorshipProgramDetailTabs`). A failed access check hides the tab;
  - have `components/program-detail-header/` render a tab with no count badge;
  - update the order assertion in `mentorship.utils.spec.ts`.

**Checkpoint**: Migration, capture, relay and switches exist, all off by default. The flagged tab
renders its empty state. User stories can now proceed in parallel.

---

## Phase 3: User Story 1 - See who changed a program and its terms (Priority: P1) 🎯 MVP

**Goal**: Every change to a program or term is recorded with its actor, and shown in the Activity
tab with old and new values. Automatic closing shows as "System".

**Independent Test**: spec Story 1. With capture and mutation dispatch on, one admin edits a
program field, publishes the program and closes a term. A second admin's Activity tab lists all
three, newest first, with the old and new values. A mentor sees no tab or history.

### Tests for User Story 1 ⚠️

> Write these tests first, and confirm they fail before implementation

- [X] T028 [P] [US1] Unit test in `backend/internal/domain/models/audit_snapshot_test.go`:
  - program and term snapshots contain exactly the schema fields;
  - skills are sorted;
  - nullable fields serialize as null;
  - task templates keep only the five schema keys. A legacy string `custom` (`"true"`, `"false"`,
    `"undefined"`) becomes a boolean, so the same stored templates always produce the same
    snapshot.
- [X] T029 [P] [US1] Integration test in
  `backend/internal/infrastructure/db/audit_program_integration_test.go`. Each program write path
  in contracts/audit-events.md produces exactly one event with the expected origin, action, actor
  and revision:
  - `Create` and `CreateEnrollment`;
  - `Update`, including status changes and a project move with both scopes;
  - `AddSkill` and `DeleteSkill`;
  - `ReplaceProgramLogo` and `ClearProgramLogo`.

  Also check that:
  - counter and project-sync refreshes produce a `reindex` with an unchanged revision. The
    funding stats sync produces nothing (contracts/audit-events.md). Also extend
    `backend/internal/infrastructure/db/program_project_sync_integration_test.go`: with capture on,
    a sync records `reindex` and writes no `index_outbox` row;
  - a no-op update writes no mutation;
  - a failing update writes nothing.
- [X] T030 [P] [US1] Integration test in
  `backend/internal/infrastructure/db/audit_term_integration_test.go`:
  - term create, update, close (`CloseWithBulkDecline`), reopen and soft delete (an `updated`
    with status `deleted`);
  - `CreateEnrollment` with 2 terms produces 1 program `created` event and 2 term `created`
    events, all in one transaction;
  - a program `Update` with `Terms` that adds one term, edits one, removes one and leaves one
    unchanged produces exactly one `created`, one `updated` and one soft-delete `updated` term
    event (through `replaceOpenTerms`);
  - `CloseEnded` attributed to `service:<AUDIT_SERVICE_ACTOR>`;
  - deleting a program with 2 terms produces 2 term `deleted` events and 1 program `deleted`
    event.
- [X] T031 [US1] Create the e2e test `backend/cmd/mentorship-api/e2e_audit_test.go`, with capture
  and mutation dispatch on and a fixture token file. Extend the harness in
  `backend/cmd/mentorship-api/e2e_harness_test.go` as needed. Check that:
  - a `PATCH` to a term's application end date publishes one version 2 message on
    `lfx.index.mentorship_program_term` with `actor_ref` `user:<principal>` and the before and
    after dates;
  - a program edit publishes version 2 on `lfx.index.mentorship_program`, with `data` equal to
    `ProgramIndexDocument` (FR-014);
  - every published message's `indexing_config` has `history_check_object`
    `mentorship_program:<program uid>` and `history_check_relation` `auditor` (SC-004, FR-012);
  - no `mentorship_program` row is written to `index_outbox`;
  - with writes paused, the `PATCH` returns 503 with `Retry-After`.

### Implementation for User Story 1

- [X] T032 [P] [US1] Create `ProgramSnapshot` and `ProgramTermSnapshot`, with constructors from
  `models.Program` and its skills and from `models.ProgramTerm`, in
  `backend/internal/domain/models/audit_snapshot.go`. The fields are:
  - `data-model.md` `mentorship_program.v1.name`, `mentorship_program.v1.slug`,
    `mentorship_program.v1.status`, `mentorship_program.v1.project_uid`;
  - `mentorship_program.v1.is_paid`, `mentorship_program.v1.accept_applications`,
    `mentorship_program.v1.terms_and_conditions`;
  - `mentorship_program.v1.description`, `mentorship_program.v1.logo_url`,
    `mentorship_program.v1.website_url`, `mentorship_program.v1.repo_link`,
    `mentorship_program.v1.code_of_conduct`, `mentorship_program.v1.industry`,
    `mentorship_program.v1.cii_project_id`;
  - `mentorship_program.v1.skills`, `mentorship_program.v1.task_templates`. The task templates are
    decoded with the same rules as `taskTemplate` in
    `backend/internal/service/application_service.go`, including the legacy string `custom`. Move
    that decoder into `backend/internal/domain/models` so the service and the snapshot share it;
  - `data-model.md` `mentorship_program_term.v1.name`, `mentorship_program_term.v1.status`;
  - `mentorship_program_term.v1.start_date_time`, `mentorship_program_term.v1.end_date_time`,
    `mentorship_program_term.v1.application_start_date`,
    `mentorship_program_term.v1.application_end_date`.
- [X] T033 [US1] Register closed validators for `mentorship_program.v1` and
  `mentorship_program_term.v1` in `backend/internal/infrastructure/audit/schemas.go`, mirroring the
  T032 fields with no extras allowed. Test in `backend/internal/infrastructure/audit/schemas_test.go`
  that a sample snapshot passes and an extra field fails
- [X] T034 [US1] Add `NewProgramTermIndexDocument` and `NewProgramTermIndexConfig` (contracts/
  audit-events.md: term `data` and `indexing_config`) in
  `backend/internal/infrastructure/db/program_term_index.go`, with a unit test in
  `program_term_index_test.go`
- [X] T035 [US1] Capture program mutations in
  `backend/internal/infrastructure/db/program_repository.go`:
  - `Gate` before each write;
  - `Create`, `createInTx`, `CreateEnrollment`, `Update` (scope before and after on a project
    move), `AddSkill` and `DeleteSkill` record mutations, carrying today's
    `ProgramIndexDocument` as `data`;
  - `CreateEnrollment` also records one term `created` mutation for each term it inserts into
    `program_terms`, using the snapshot and index builders from T032 and T034 (FR-001);
  - `enqueueProgramIndexByID` and `SyncProjectMetadata` record `reindex`.
- [X] T036 [US1] Capture logo replace and clear as program mutations in
  `backend/internal/infrastructure/db/file_repository.go` (`ReplaceProgramLogo`,
  `ClearProgramLogo`)
- [X] T037 [US1] Capture term mutations in
  `backend/internal/infrastructure/db/program_term_repository.go`:
  - `Gate` before each write;
  - `Create`, `Update`, `Delete` (soft delete as `updated`), `CloseWithBulkDecline` and
    `CloseEnded`;
  - `replaceOpenTerms`, which `ProgramRepository.Update` calls directly for bulk term edits. It
    records one mutation per term it inserts (`created`), changes (`updated`) or soft-deletes
    (`updated` to status `deleted`), and none for a term it leaves unchanged.
- [X] T038 [US1] In `ProgramRepository.Delete` in
  `backend/internal/infrastructure/db/program_repository.go`, lock the descendants, snapshot every
  term, and record a `deleted` mutation for each term and for the program before the `DELETE`
  (research R9)
- [X] T039 [US1] In `backend/cmd/term-status/main.go` (and
  `backend/internal/service/term_status_service.go` if the context is built there):
  - set `ServiceActor(AUDIT_SERVICE_ACTOR)` in the context, using the shared loader from T017
    (capture itself is wired in T019);
  - exit 0 with an info log, changing nothing, while `AUDIT_WRITES_PAUSED` is on;
  - extend `backend/internal/infrastructure/db/term_status_integration_test.go`: with capture on,
    a run records one `mutation` per closed term with the service actor, and nothing while
    paused. This needs T037.
- [X] T040 [P] [US1] Add the program and term label functions and the field-diff function
  (`value`, `text`, `changed-only`, `set`; locale dates such as "Applications close: Jan 10 → Jan 24";
  the description as `text`, its HTML converted to plain text; `project_uid` as `changed-only`)
  from mapping rules 2 and 3 in contracts/activity-tab.md to
  `lfx-self-serve: packages/shared/src/utils/mentorship-activity.utils.ts`. Skip any entry with no
  `content` before mapping (mapping rule 0). Cover them in `mentorship-activity.utils.spec.ts`, including
  an unknown status shown raw, an entry with no `content` producing no row, and a
  "Technologies" (`industry`) edit shown as technologies added and removed
- [X] T041 [US1] Map program and term events to `MentorshipProgramActivity` rows with T040 in
  `lfx-self-serve: apps/lfx-one/src/server/services/mentorship-activity.service.ts`, extending its
  spec
- [X] T042 [US1] Render the field changes and actor in
  `lfx-self-serve: apps/lfx-one/src/app/modules/mentorship/admin/program-detail/components/activity-tab/activity-tab.component.html`,
  and cover a program edit and a "System" term close in `activity-tab.component.spec.ts`. Also
  cover a pre-existing program with no changes since go-live: the tab shows its empty state
  (spec Story 3, scenario 2)
- [ ] T043 [US1] Add Playwright specs
  `lfx-self-serve: e2e/mentorship-admin-program-activity.spec.ts` and
  `e2e/mentorship-admin-program-activity-robust.spec.ts`, with stubbed history in
  `e2e/helpers/mentorship-admin-program.helper.ts` and synthetic fixtures only. Cover:
  - a program edit with old → new values;
  - a term closed by "System";
  - the tab absent with the flag off;
  - the tab absent when the access route returns `canView: false`, as for a mentor;
  - changes collapsed by default, and a description edit shown side by side when expanded;
  - an action filter and a date range, and the no-match state with "Clear filters".

  linuxfoundation/lfx-self-serve#7175 covers all of these except the date range: its specs
  only check that the date filter renders. Remaining: pick a range in the browser and check
  the `from`/`to` the tab sends.

**Checkpoint**: Story 1 works on its own: the backend publishes program and term history, and
the tab shows it.

---

## Phase 4: User Story 2 - See who changed the program's mentors and Program Admins (Priority: P2)

**Goal**: Membership changes are recorded. The tab shows admin actions and hides a mentor's four
self-service actions.

**Independent Test**: spec Story 2. An admin invites a mentor, approves a request and removes a
mentor, and another mentor withdraws. The tab lists the three admin actions and not the
withdrawal. Declining an email invitation is shown, with the decliner's name.

### Tests for User Story 2 ⚠️

- [X] T044 [P] [US2] Unit test in `backend/internal/domain/models/audit_snapshot_test.go` (create
  the file if US1's T028 has not): the
  member snapshot fields are exact, `username` is null for an email invitation, and no field
  value contains `@` (FR-008)
- [X] T045 [P] [US2] Integration test in
  `backend/internal/infrastructure/db/audit_member_integration_test.go`:
  - each member path produces one event per changed member row, with the right actor:
    - `Create` (invite, add, request);
    - `Update`/`UpdateIfStatus` (approve, decline, accept, withdraw, and a renewed request from
      `withdrawn` to `requested`);
    - `Delete`, `DeleteEmailInvite`;
  - both `ClaimEmailInvite` branches:
    - with no existing mentor row: one `updated` event (username null to set, `invited` to
      `approved`);
    - with a reusable existing row: two events in one transaction, the email invitation
      `deleted` and the existing row `updated` to `approved`;
  - self-service actions are recorded with the mentor as actor;
  - the program creator's automatic Program Admin membership is recorded;
  - deleting a program with 3 members produces 3 member `deleted` events.
- [X] T046 [US2] Add to `backend/cmd/mentorship-api/e2e_audit_test.go`, creating it with T031's
  setup (capture and mutation dispatch on, fixture token file) if US1 has not:
  - inviting a mentor through the API publishes on `lfx.index.mentorship_program_member`;
  - a mentor's own change is published with that mentor's `actor_ref`. The e2e test uses the mentor
    declining an invitation, which needs no mentor-profile fixture; T045 covers withdrawal.

### Implementation for User Story 2

- [X] T047 [P] [US2] Create `ProgramMemberSnapshot`, with a constructor from `models.ProgramMember`
  and the user's LF username, in `backend/internal/domain/models/audit_snapshot.go` (create the
  file if US1's T032 has not). The fields
  are `data-model.md` `mentorship_program_member.v1.member_type`,
  `mentorship_program_member.v1.status` and `mentorship_program_member.v1.username`
- [X] T048 [US2] Register the closed `mentorship_program_member.v1` validator in
  `backend/internal/infrastructure/audit/schemas.go`, and test it in `schemas_test.go`. Create
  both files if US1's T033 has not
- [X] T049 [US2] Add `NewProgramMemberIndexDocument` and `NewProgramMemberIndexConfig` (contracts/
  audit-events.md: member `data` and `indexing_config`, no email) in
  `backend/internal/infrastructure/db/program_member_index.go`, with `program_member_index_test.go`
- [X] T050 [US2] Capture member mutations in
  `backend/internal/infrastructure/db/program_member_repository.go`:
  - `Gate` before each write;
  - `Create`, `Update`, `UpdateIfStatus`, `Delete`, `ClaimEmailInvite` and `DeleteEmailInvite`;
  - one event per changed row. `ClaimEmailInvite`'s reuse branch deletes the email invitation and
    approves the existing row, so it records both.

  Also record the creator's Program Admin membership inside `createInTx` in
  `backend/internal/infrastructure/db/program_repository.go`
- [X] T051 [US2] In `backend/internal/infrastructure/db/user_repository.go`, when an upsert
  changes a user's `lfid`, record a `reindex` for each of that user's memberships, since the
  member username is copied data (FR-006). Resolved in PR #513 review: no code path changes `lfid`.
  `UserService.Update` rejects it and the sign-in upsert matches on it, so no refresh is wired. A raw
  SQL fix of `lfid` is ruled out while capture is on (T061)
- [X] T052 [US2] Extend the `ProgramRepository.Delete` cascade from T038 in
  `backend/internal/infrastructure/db/program_repository.go` to snapshot every member and record
  its `deleted` mutation before the `DELETE`
- [X] T053 [P] [US2] Add the member label function (the status-transition table in data-model.md
  "How the tab reads membership events") and the hiding rule (mapping rule 4 in
  contracts/activity-tab.md) to `lfx-self-serve: packages/shared/src/utils/mentorship-activity.utils.ts`.
  A member with no username is named "Email invitation" (contracts/activity-tab.md, rule 5).
  Cover in `mentorship-activity.utils.spec.ts` that:
  - a mentor's own withdraw (`requested`/`pending` → `withdrawn`) is hidden;
  - `approved` → `withdrawn` is "Removed" and shown, including when the admin who made the
    change is that mentor;
  - a mentor's renewed request (`withdrawn` to `requested`) is "Asked to join" and hidden;
  - a mentor's claim of an email invitation through a reused row (any status to `approved`, by
    that mentor) is "Accepted invitation" and hidden. The deletion of the email invitation in the
    same claim is shown;
  - an admin adding themself is shown;
  - an email-invite decline (null username) is shown, naming the member "Email invitation" and
    the actor by name;
  - a superseded email invitation (deleted by the admin who invites the LF account) shows as
    "Removed" for "Email invitation";
  - a `program_admin` event is never hidden.
- [X] T054 [US2] In `lfx-self-serve: apps/lfx-one/src/server/services/mentorship-activity.service.ts`:
  - map member events with T053;
  - resolve member display names from snapshot usernames with the batch pattern in
    `FormationService.enrichFormationUserRefs` (`settleInBatches`,
    `lfx.auth-service.user_metadata.read`, TTL cache). A null username is not looked up;
    it is shown as "Email invitation".

  In the spec, a failed lookup keeps the username
- [ ] T055 [US2] Extend `lfx-self-serve: e2e/mentorship-admin-program-activity.spec.ts` and its
  `-robust` spec with member scenarios: invite shown, withdraw hidden, email-invite decline shown

  linuxfoundation/lfx-self-serve#7175 covers "invite shown" only. Remaining: "withdraw hidden"
  and "email-invite decline shown". The history is stubbed at the Self Serve server's route,
  which already drops hidden rows, so "withdraw hidden" needs a stub at query-service or stays
  with the server's unit tests.

**Checkpoint**: Stories 1 and 2 both work. Membership history is visible, without the mentors'
own actions.

---

## Phase 5: User Story 3 - Existing programs are covered from go-live (Priority: P3)

**Goal**: Every existing program, term and member is registered once, so the first edit after
go-live shows a correct old value.

**Independent Test**: spec Story 3. After a bootstrap in a test database, `--verify` reports no
gaps. The first edit to a pre-existing program then records revision 2, with the pre-go-live
value as `before`.

### Tests for User Story 3 ⚠️

- [X] T056 [P] [US3] Integration test in
  `backend/internal/infrastructure/db/audit_bootstrap_integration_test.go`:
  - the bootstrap writes one `backfill` per row, with no content and revision 1;
  - a second run writes nothing;
  - the dry run writes nothing and reports oversized rows;
  - `--verify` reports a deliberately missing or unsent row. Its output labels the result as a
    delivery check, not as proof that the indexer applied the backfill;
  - after `--refresh`, a resource with an old `sent` backfill and a new `pending` one fails
    `--verify`, and passes only once the new one is `sent` at the current revision;
  - `--refresh` advances every row's revision by one and appends a new `backfill` with a fresh
    event ID for every row, including rows that already had one;
  - the first mutation afterwards has the next revision and the correct `before`.

### Implementation for User Story 3

- [X] T057 [US3] Add paged bootstrap queries to
  `backend/internal/infrastructure/db/audit_bootstrap.go`. For each program, term and member:
  - lock the row;
  - insert `data-model.md` `audit_resource_revisions.revision` = 1 where absent;
  - append a `backfill` event with `service:<AUDIT_SERVICE_ACTOR>`.

  Rows that already have a backfill event are skipped. Add:
  - the `--verify` query: each existing row whose newest `backfill` is not `sent`, or does not
    carry the current `data-model.md` `audit_resource_revisions.revision` in
    `audit_outbox.resource_revision`;
  - a `--refresh` path for re-adoption after a rollback (research R13). For every row it advances
    `data-model.md` `audit_resource_revisions.revision` by one and appends a fresh `backfill`.
- [X] T058 [US3] Create the command `backend/cmd/audit-bootstrap/main.go` with `--dry-run`, a
  normal run, `--refresh` and `--verify` (contracts/configuration.md "Commands"). The dry run also
  lists programs with no LF project, whose snapshot capture refuses (PR #512 review). Its output is
  counts only, with no personal data. `--verify` reports delivery. Indexer-side reconciliation is
  a separate rollout gate (T066, quickstart.md §3)
- [X] T059 [US3] Build the new binary in `backend/Dockerfile` and `backend/Makefile`. Add a
  disabled-by-default one-off Job template,
  `backend/charts/lfx-mentorship-backend/templates/job-audit-bootstrap.yaml`, modeled on
  `job-approver-sync.yaml`. Note: the Makefile builds only `mentorship-api`, and no other job
  binary, so it is unchanged; `go build ./...` in CI covers the new command

**Checkpoint**: All three stories work. The feature is ready for rollout.

---

## Phase 6: Polish, Rollout & Cross-Cutting Concerns

**Purpose**: Repair tooling, docs, platform config, the rollout, and the launch

- [X] T060 [P] Add an `audit` mode to `backend/cmd/outbox-repair/main.go`, with tests, that
  requeues retained audit events with their original event ID and content (FR-008a, research
  R12). The relay attaches fresh authentication at dispatch:
  - `--event-id <id>` requeues one event in `dead_letter` **or** `sent` state. A `sent` event may
    have been PubAcked and later rejected by the indexer after its retries ran out;
  - `--program <uid> --since <time>` requeues every retained event for a program from that time,
    for reconciling after an indexer exhausted-delivery alert.

  Test that a requeued `sent` event goes out again with an unchanged `event_id` and message
- [X] T061 [P] Update `docs/activity-log.md`:
  - the switches and rollout steps (quickstart.md §3);
  - the application rollback order (research R16);
  - the rule that program, term and member data may only be changed through the backend's
    audited write paths while capture is on, never by raw SQL scripts in `backend/db/scripts/`
    (#501 "one-off scripts").
- [ ] T062 Run every suite and fix failures:
  - from `backend/`: `make lint license-check test test-integration test-e2e`;
  - in lfx-self-serve: `yarn lint && yarn check-types && yarn workspace @lfx-one/shared test &&
    yarn test:server && yarn test:app && yarn e2e`.

  Record which suites ran in each PR description
- [ ] T063 Write the backend PR description (Principle I). It must:
  - state the coordinated envelope change on `lfx.index.mentorship_program`, naming
    lfx-v2-indexer-service as the consumer, as in
    `specs/002-program-activity-log/contracts/audit-events.md`;
  - repeat the migration rollback plan from research R16.
- [ ] T064 #506, platform side. Agreed with Jordan Evans on 2026-12-14: Heimdall mints the
  relay's service token and the relay asks Heimdall for a fresh one as it needs it (no token
  file). The token lives a few minutes; a delivery that fails on it is retried later with a new
  one. The client is `lfx-mentorship@clients`, following `<backend repo name>@clients`.
  - add token minting to Heimdall with the platform team;
  - switch the relay from the token file to fetching and caching a Heimdall token, and update
    research R11 and R12, contracts/configuration.md and the chart's `audit.tokenSecretName`;
  - set the final client name in `AUDIT_SERVICE_ACTOR` and
    `lfx-self-serve: packages/shared/src/constants/mentorship-activity.constants.ts`
    (`MENTORSHIP_ACTIVITY_SYSTEM_ACTOR_REF`);
  - record the outcome in `docs/activity-log.md`.
- [ ] T065 #502: add Mentorship as a publisher (principal from T064, `can_attest_actors`, origins
  `mutation`, `reindex` and `backfill`, the three closed schemas from data-model.md) to the
  indexer's audit policy in lfx-v2-argocd. Jordan Evans reviews it. Two constraints:
  - **Stage the grants per environment.** The indexer refuses to start when a policy grants
    `mutation` or `reindex` for a type that is not in its `audit.requiredTypes`.
    `custom-resources/lfx-v2-indexer-service/AuditPolicyConfigMap.yaml` is one file for dev and
    prod, so adding the grants there for dev's cutover would block prod indexer restarts. Jordan
    Evans chose separate ConfigMaps per environment: dev gets `lfx-v2-indexer-audit-policy-dev`
    (linuxfoundation/lfx-v2-argocd#2403). Each environment's grants then land in the same change as its
    `audit.requiredTypes`, after every replica can roll (research R16);
  - before merging, confirm with Product that none of the excluded program fields (`color`,
    `lfid`, `discover_sort_rank`) is edited in Self Serve (research R10).
- [ ] T066 Roll out to dev with
  `lfx-v2-argocd: values/dev/lfx-mentorship-backend.yaml` and the indexer's dev policy and
  `audit.requiredTypes`, following quickstart.md §3. Do not unpause writes on `--verify` alone.
  First reconcile that the indexer applied the backfill (contracts/configuration.md "Gate before
  unpausing writes"):
  - no handler or exhausted-delivery errors for Mentorship subjects since the bootstrap started;
  - the platform team's confirmation of applied revision metadata.

  Then unpause at a quiet time, make a canary change per type straight away, and pause again if
  one does not show in history with the expected revision.

  Then rehearse the rollback and re-adoption in quickstart.md §5
- [ ] T067 Roll out to prod with `lfx-v2-argocd: values/prod/lfx-mentorship-backend.yaml`, using
  the same steps at a quiet time. Record the actual coverage start time and any gaps in
  `docs/activity-log.md`
- [ ] T068 Turn on `mentorship-activity-log` in prod for Self Serve and check quickstart.md §4
  against prod. After launch:
  - remove the flag from
    `lfx-self-serve: packages/shared/src/constants/feature-flags.constants.ts` and
    `program-detail.component.ts`;
  - document the tab in `lfx-self-serve: docs/user/mentorship/admin-programs/index.md` and in
    this repo's `frontend/docs/user/programs/`.

---

## Dependencies & Execution Order

### Phase Dependencies

- **Setup (Phase 1)**: no dependencies. T002 blocks T012. T003 blocks T027.
- **Foundational (Phase 2)**: blocks all stories.
  - Backend order: T004 → T005, then T006–T009 in parallel → T010 → T011, T012 → T013 →
    T014 → T015, T016 and T017 in parallel → T018 → T019 → T020.
  - Self Serve order: T021 and T022 in parallel → T023 → T024 → T025 → T026 → T027.
  - The backend and Self Serve halves are independent of each other.
- **User stories (Phases 3–5)**: each depends only on Phase 2.
- **Polish and rollout (Phase 6)**:
  - T060 and T061 can start after Phase 2.
  - T062 and T063 follow the stories being shipped.
  - T064 is independent and can start now, but blocks T065–T067.
  - T066 needs T057–T059 (the bootstrap) and T064–T065.
  - T068 needs T067.

### User Story Dependencies

- **US1 (P1)**: needs Phase 2 only.
- **US2 (P2)**: needs Phase 2 only. It shares five files with US1. Whichever story lands first
  creates each file, and the other story extends it:

  | File | US1 task | US2 task |
  |---|---|---|
  | `backend/internal/domain/models/audit_snapshot.go` | T032 | T047 |
  | `backend/internal/domain/models/audit_snapshot_test.go` | T028 | T044 |
  | `backend/internal/infrastructure/audit/schemas.go` and `schemas_test.go` | T033 | T048 |
  | `backend/cmd/mentorship-api/e2e_audit_test.go` | T031 | T046 |
  | `backend/internal/infrastructure/db/program_repository.go` (`Delete` cascade) | T038 | T052 |

  If both stories are staffed at once, agree who creates each file first, to avoid merge
  conflicts. If US2 is built first, write T038 and T052 together.
- **US3 (P3)**: needs Phase 2 only. It bootstraps whichever snapshot and index builders exist,
  so it needs US1's T032 and T034 and US2's T047 and T049 before a real rollout, but not for its
  integration test.

### Within Each User Story

- Tests are written first and fail.
- Snapshot structs come before validators, then index builders, then repository capture, then
  e2e.
- In Self Serve: shared utils, then the server service, then the component, then Playwright.

### Parallel Opportunities

- Phase 1: T003 runs alongside T001 and T002.
- Phase 2:
  - T006, T007, T008 and T009 together;
  - T013 alongside T014;
  - T016 and T017 together;
  - the whole Self Serve block (T021–T027) alongside the backend block.
- After Phase 2: US1, US2 and US3 can be staffed in parallel. Within a story, every task marked
  [P] can run together.

---

## Parallel Example: User Story 1

```bash
# Tests first, together:
Task: "T028 snapshot unit test in backend/internal/domain/models/audit_snapshot_test.go"
Task: "T029 program integration test in backend/internal/infrastructure/db/audit_program_integration_test.go"
Task: "T030 term integration test in backend/internal/infrastructure/db/audit_term_integration_test.go"

# Then the independent implementation pieces, together:
Task: "T032 ProgramSnapshot/ProgramTermSnapshot in backend/internal/domain/models/audit_snapshot.go"
Task: "T040 program/term label and diff functions in lfx-self-serve: packages/shared/src/utils/mentorship-activity.utils.ts"
```

## Parallel Example: User Story 2

```bash
Task: "T044 member snapshot unit test in backend/internal/domain/models/audit_snapshot_test.go"
Task: "T045 member integration test in backend/internal/infrastructure/db/audit_member_integration_test.go"
Task: "T047 ProgramMemberSnapshot in backend/internal/domain/models/audit_snapshot.go"
Task: "T053 member label and hiding functions in lfx-self-serve: packages/shared/src/utils/mentorship-activity.utils.ts"
```

---

## Implementation Strategy

### MVP First (User Story 1 Only)

1. Phase 1, then Phase 2. Everything is off by default, so this can merge safely.
2. Phase 3 (US1). Run `make test test-integration test-e2e` and the Self Serve suites.
3. **Stop and validate**: quickstart.md §1 and §2. With the switches off, nothing changes.
4. The MVP is not rolled out on its own. #502 requires all three types to be required together,
   so the rollout waits for US2 and US3.

### Incremental Delivery

1. Merge one backend PR per phase (foundation, US1, US2, US3), each with green suites and the
   switches off.
2. Merge the Self Serve PRs in parallel, behind the flag.
3. Once US1–US3 and #506 are merged: dev rollout (T066), then prod (T067), then the flag on
   (T068).

### Parallel Team Strategy

- Developer A: the backend foundation, then US1, then US3.
- Developer B: the Self Serve foundation, then the US1 and US2 tab work.
- Developer C: US2 backend, then T064 (the token, with the platform team).

---

## Notes

- [P] tasks touch different files and have no unfinished dependencies.
- Every new file needs the MIT SPDX header. Every commit is signed off (`--signoff`; `-S` as well
  in lfx-self-serve).
- Terminology: Program Admin, mentee, LF username. `declined` for memberships; `rejected` only
  for program status.
- Check CRLF before committing, and run `make license-check` in this repo.
