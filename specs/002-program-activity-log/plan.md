<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# Implementation Plan: Program Activity Log

**Branch**: `002-program-activity-log` | **Date**: 2026-12-08 | **Spec**: [spec.md](./spec.md)

**Input**: Feature specification from `specs/002-program-activity-log/spec.md`

**Note**: This template is filled in by the `/speckit-plan` command; its definition describes the execution workflow.

## Summary

Program Admins and Project Admins get an **Activity** tab showing who changed a program, its terms
and its mentors and Program Admins, with old and new values. The history lives in the LFX
platform's resource history, not in Mentorship. The work is split across repos:

- **This repo (lfx-mentorship), #501 and the Mentorship side of #506**:
  - every change to the three types writes a frozen schema-version-2 audit event into a new
    append-only `audit_outbox`, in the same transaction as the change;
  - a new relay publishes the events to the indexer with a mounted service token;
  - a bootstrap command registers the roughly 7,700 existing rows;
  - five switches, all off by default, drive the dev-then-prod rollout.
- **lfx-self-serve, #503**: a server route reads `GET /query/resources/history` with the user's
  token, and a flagged Activity tab renders it newest first.
- **Platform repos, #502 and #506**: the indexer policy and required types, and issuing the
  relay's service token.

The technical approach and its alternatives are in [research.md](./research.md).

## Technical Context

**Language/Version**: Go 1.26 (Mentorship backend). TypeScript with Angular 20 and the Express
SSR server (lfx-self-serve).

**Primary Dependencies**:

- Mentorship: Chi v5, pgx v5, nats.go JetStream (existing). New:
  `lfx-v2-indexer-service/pkg/types`, pinned, for the version 2 envelope builders and validator
  (R3).
- Self Serve: the existing `MicroserviceProxyService`, the Formation name-lookup helpers, the
  feature flag service, and the `lfx-*` UI wrappers.

**Storage**:

- Mentorship Postgres gains two tables, `audit_outbox` and `audit_resource_revisions`, in
  migration `009` ([data-model.md](./data-model.md)).
- History is stored by the platform: the indexer's private `resource-history-v1`. Mentorship does
  not own it.

**Testing**:

| Repo | Suites |
|---|---|
| Mentorship | `make test` (unit), `make test-integration` (Postgres), `make test-e2e` (API with real JetStream), `make lint`, `make license-check` |
| Self Serve | `yarn workspace @lfx-one/shared test`, `yarn test:server`, `yarn test:app` (Vitest), `yarn e2e` (Playwright, normal plus robust specs) |

**Target Platform**: the LFX v2 Kubernetes cluster. Mentorship's Helm chart is deployed by ArgoCD
from lfx-v2-argocd.

**Project Type**: a web service (Go API, relay and commands) plus a web application tab in
another repo.

**Performance Goals**:

- a change appears in history within 1 minute (SC-002): relay poll every 1s, PubAck per event;
- the tab shows a program's full history in under 3 seconds (SC-007): at most a few pages of 100
  events in phase 1.

**Constraints**:

- envelopes are at most 1 MiB, and snapshots are closed schemas (contract);
- no email address in snapshots, and no credentials stored in the outbox (FR-008);
- an audited write with no actor fails while capture is on (R7);
- an adopted schema is immutable;
- program search behavior is unchanged (FR-014).

**Scale/Scope**:

- bootstrap of about 7,700 rows (1,566 programs, 1,702 terms, 4,434 members);
- a few events per program per week;
- the audited write methods are:
  - `ProgramRepository`: `Create`, `CreateEnrollment`, `Update`, `Delete`, `AddSkill`,
    `DeleteSkill`;
  - `FileRepository`: `ReplaceProgramLogo`, `ClearProgramLogo`;
  - `ProgramTermRepository`: `Create`, `Update`, `Delete`, `CloseWithBulkDecline`, `CloseEnded`;
  - `ProgramMemberRepository`: `Create`, `Update`, `UpdateIfStatus`, `Delete`,
    `ClaimEmailInvite`, `DeleteEmailInvite`.

  The reindex callers are `enqueueProgramIndexByID` and `SyncProjectMetadata`. The origins are
  enumerated in [contracts/audit-events.md](./contracts/audit-events.md#which-origin-each-write-path-uses).

## Constitution Check

*GATE: Must pass before Phase 0 research. Re-check after Phase 1 design.*

| Principle | Check | Status |
|---|---|---|
| **I. Public API Compatibility** | **Mentorship REST API**: no route changes. One new condition, 503 with `Retry-After` while writes are paused, mapped only in `respond.go`. Additive | Pass |
| | **`lfx.index.mentorship_program`**: the envelope changes from unversioned to schema version 2. The `data` and ordinary access config are unchanged. This breaks the envelope for its one consumer, lfx-v2-indexer-service, so it is released in step with it through `audit.requiredTypes` (#502). The consumer is named in contracts/audit-events.md, and the implementing PR description MUST state the contract break | Pass (coordinated) |
| | **New subjects** `lfx.index.mentorship_program_term` and `…_member`: additive | Pass |
| | **Heimdall RuleSets**: unchanged, because no route is added | Pass |
| | **Self Serve**: adds one BFF route in its own repo | Pass |
| **II. Existing Service Boundaries** | Events are written by the repositories (`infrastructure/db`) in the source transaction. `domain` declares the outbox interface, actor context and snapshot types. The envelope builder is in `infrastructure/audit`, and the relay is in `infrastructure/indexer`. Services stay SQL-free | Pass |
| | History is reached only through the platform: indexer over NATS, and query-service over HTTP from Self Serve. Mentorship adds no history store or list endpoint. Email is not touched | Pass |
| | No scope exclusion is reintroduced | Pass |
| **III. Every Migration Has a Rollback Plan** | Migration `009` creates two tables and has a `.down.sql` that drops them. The previous image runs against the migrated schema, since it ignores the new tables | Pass |
| | The application rollback order after go-live, and the rule never to run the down migration after go-live, are in [research.md R16](./research.md#r16-rollback). That migration's header comment MUST repeat this | Pass |
| | No migration rewrites existing rows. The bootstrap is a command, not a migration | Pass |
| **IV. Established Test Suites** | All new behavior is tested in the existing suites by layer: unit (snapshots, diff, actor, envelope, relay), integration (every write path, cascades, revisions, claims, bootstrap), e2e (API to JetStream with the version 2 envelope, the fence, pause). Self Serve uses its four suites. No new runner is added | Pass |
| **Additional Constraints** | Named string types with `IsValid()` (`AuditOrigin`, `AuditObjectType`) kept in sync with the CHECKs. SPDX headers. Terminology (Program Admin, mentee, LF username). `validate.yaml` guards for the new required config. Secrets (the token) come from a Kubernetes Secret, never values | Pass |

**Gate result (pre-research)**: pass. There is nothing to put in Complexity Tracking.

**Re-check after Phase 1 design**: pass. The design added two things beyond #501's list:

- **`AUDIT_WRITES_PAUSED`**, needed to pause writes during the rollout (R11). It is
  Principle I-additive.
- **The `outbox-repair audit` mode**, an extension of an existing command (R12).

Neither changes a principle's outcome.

## Project Structure

### Documentation (this feature)

```text
specs/002-program-activity-log/
├── spec.md
├── plan.md              # This file
├── research.md          # Phase 0: decisions R1–R16
├── data-model.md        # Phase 1: tables, domain types, snapshot schemas, state changes
├── quickstart.md        # Phase 1: validation guide
├── contracts/
│   ├── audit-events.md  # Mentorship → indexer: version 2 envelope, subjects, schemas, origins
│   ├── activity-tab.md  # lfx-self-serve: route, mapping rules, component, tests
│   └── configuration.md # Operators and ArgoCD: switches, guards, commands
├── checklists/requirements.md
└── tasks.md             # Phase 2 (/speckit-tasks)
```

### Source code: lfx-mentorship (this repo)

```text
backend/
├── db/migrations/
│   ├── 009_audit_outbox.up.sql            # audit_outbox, audit_resource_revisions
│   └── 009_audit_outbox.down.sql          # drops both (pre-go-live only; see R16)
├── internal/domain/
│   ├── audit_actor.go                     # actor ref type and context helpers
│   ├── audit_outbox.go                    # AuditOrigin, AuditObjectType, AuditOutboxRepository
│   ├── errors.go                          # + ErrWritesPaused
│   └── models/audit_snapshot.go           # Program/Term/Member snapshot structs
├── internal/infrastructure/
│   ├── audit/                             # builder: snapshots → MessageV2 (indexer SDK), validator, diff
│   ├── db/
│   │   ├── audit_outbox_repository.go     # append, claim (SKIP LOCKED), mark, requeue, prune, stats
│   │   ├── audit_capture.go               # in-tx helper: revision, snapshot compare, append; legacy fence
│   │   ├── program_repository.go          # write paths and Delete cascade capture
│   │   ├── program_term_repository.go     # write paths, CloseEnded
│   │   ├── program_member_repository.go   # write paths, email invite claim and delete
│   │   └── file_repository.go             # logo replace or clear as mutations
│   └── indexer/audit_relay.go             # token-file auth, origin gating, PubAck, backoff, logs
├── internal/handler/
│   ├── audit_actor.go                     # middleware: principal → actor ref
│   └── respond.go                         # ErrWritesPaused → 503 + Retry-After
├── cmd/
│   ├── mentorship-api/                    # config parsing, relay wiring, e2e tests
│   ├── term-status/                       # service actor, writes-paused check
│   ├── audit-bootstrap/                   # new: --dry-run, run, --verify
│   └── outbox-repair/                     # + audit mode
└── charts/lfx-mentorship-backend/
    ├── values.yaml                        # audit.* values
    └── templates/{deployment,configmap,cronjob-term-status,validate}.yaml
docs/activity-log.md                       # from PR #504, plus coverage start and token outcome
```

### Source code: lfx-self-serve (other repo, #503)

```text
packages/shared/src/
├── constants/feature-flags.constants.ts   # + MENTORSHIP_ACTIVITY_LOG_FLAG
├── constants/mentorship.constants.ts      # + Activity tab entry
├── constants/mentorship-activity.constants.ts    # new: system actor ref, labels, action filters, field labels
├── interfaces/mentorship-activity.interface.ts   # new: history types, MentorshipProgramActivity, field change
└── utils/mentorship-activity.utils.ts     # new: actor, label, diff and hiding functions
apps/lfx-one/src/
├── server/{routes,controllers}/mentorship-admin.*.ts   # + GET …/programs/:programId/activity{,/access}
├── server/services/mentorship-activity.service.ts      # new: access check, paging, filters, mapping, names
└── app/modules/mentorship/admin/program-detail/
    ├── program-detail.component.{ts,html}  # + flagged @case 'activity'
    └── components/activity-tab/            # new component
e2e/mentorship-admin-program-activity{,-robust}.spec.ts
```

**Structure Decision**: Use the existing monorepo layout and layering in this repo: backend only,
since Mentorship's Nuxt frontend has no admin pages. The tab follows Self Serve's own conventions
(`AGENTS.md`, `.claude/rules/`, `docs/reviews/`) in that repo. The two parts are linked only
through the platform contracts in `contracts/`. #503 can be built and merged behind its flag
before the backend is live, as #506 notes.

## Delivery order and dependencies

```text
#501 backend (this repo) ─┐
#506 relay token ─────────┼─▶ #502 rollout dev → prod ─▶ flip the Self Serve flag ─▶ remove the flag
#503 Self Serve tab ──────┘   (needs #501 and #506)        (needs #502 in prod)
```

- #501 and #503 can proceed in parallel now. #503 develops against stubbed history responses.
- #506 blocks only the rollout. The relay reads whatever file is mounted, so the Mentorship side
  is testable with a fixture token.

## Complexity Tracking

No constitution violations to justify.
