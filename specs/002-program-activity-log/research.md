<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# Research: Program Activity Log

Phase 0 of [plan.md](./plan.md). Each decision is recorded as Decision, Rationale and Alternatives.

Sources:

- the design, `docs/activity-log.md` (PR #504);
- the platform contracts:
  - [audit-v2-contract.md](https://github.com/linuxfoundation/lfx-v2-indexer-service/blob/main/docs/audit-v2-contract.md)
  - [audit-rollout.md](https://github.com/linuxfoundation/lfx-v2-indexer-service/blob/main/docs/audit-rollout.md)
  - [audit-history-query.md](https://github.com/linuxfoundation/lfx-v2-query-service/blob/main/docs/audit-history-query.md)
  - [committee-audit.md](https://github.com/linuxfoundation/lfx-v2-committee-service/blob/main/docs/committee-audit.md)
- this repo's backend: `internal/infrastructure/db`, `internal/infrastructure/indexer`, `cmd/`.

## R1. Which repo builds what

- **Decision**: The work is split across two repos and two follow-up repos:

  | Repo | Owns | Issue |
  |---|---|---|
  | lfx-mentorship (this repo) | recording: audit outbox, revisions, snapshots, relay, switches, bootstrap, repair, chart | #501 |
  | lfx-mentorship (this repo) | reading the relay credential from a mounted file | #506 (the Mentorship side) |
  | lfx-self-serve | the Activity tab, its server route, the feature flag | #503 |
  | a platform repo Jordan Evans names | issuing and refreshing the relay's Heimdall service token | #506 |
  | lfx-v2-argocd | publisher policy, snapshot schemas, `audit.requiredTypes`, Mentorship values | #502 |

- **Rationale**: matches the issue's work list and the user's instruction that some parts land
  in Self Serve. Mentorship exposes no new REST endpoint: Self Serve reads the platform's history
  endpoint directly, as the design requires.
- **Alternatives**: a Mentorship endpoint that proxies the history. Rejected by the design
  ("no list endpoint of its own"), and it would duplicate query-service's per-event authorization.

## R2. A new append-only outbox, not `index_outbox`

- **Decision**: Add a table `audit_outbox`. It holds one row per event, never updated in place
  except for delivery state. Program index messages move from `index_outbox` to `audit_outbox`
  once capture is on.
- **Rationale**: `index_outbox` keeps one row per object (`ON CONFLICT (object_type, object_uid)
  DO UPDATE`), so it holds only the latest state and cannot carry history. The contract requires
  the event to be frozen in the source transaction and kept as the repair source after broker
  delivery. It also says the indexer refuses legacy messages for a type in `audit.requiredTypes`,
  so `mentorship_program` must stop going through `index_outbox` when capture is on.
- **Alternatives**: adding an `audit` column to `index_outbox`. Rejected: the coalescing would
  drop intermediate events.

## R3. Build envelopes with the indexer's public Go types

- **Decision**: Depend on `lfx-v2-indexer-service/pkg/types`, pinned to a reviewed commit, and use
  `types.NewMessageV2`, `NewAuditSnapshots` and `NewAuditAttribution` with an
  `AuditContentValidator` for Mentorship's three schemas. The frozen `MessageV2` JSON is stored in
  the outbox. At dispatch, `MessageV2.Envelope` adds fresh authorization.
- **Rationale**: the contract says publishers use these builders, which apply the same strict
  decoding and limits the consumer applies. committee-service does the same. Hand-written JSON
  would drift from the consumer's checks and fail only in the indexer, after the change committed.
- **Alternatives**: hand-written structs. Rejected for that reason. Copying the types into this
  repo was also rejected: a fork drifts.
- **Check at implementation**: the module path and the pinned commit. Use the commit Jordan Evans
  names when the publisher PR is reviewed.

## R4. Resource revisions survive deletion

- **Decision**: Add a table `audit_resource_revisions (resource_type, resource_uid, revision)`
  with no foreign key, so it outlives deleted rows:
  - a mutation increments the revision in the same transaction;
  - a reindex copies the current value. **A reindex for a resource with no revision row records
    nothing** and creates no row;
  - the bootstrap sets it to 1 for every existing row that has none;
  - rows are never deleted.

  Refreshes of program counters and project metadata are captured after commit: the write queues
  a request (`audit_program_refreshes`), and a worker locks the program, then reads its revision and
  document together (data-model.md). A refresh captured inside the counter-changing write could
  record a document older than a concurrently committed revision.

  The no-row rule matters during the rollout. While writes to the three types are paused,
  other writes keep refreshing them: application decisions (program counters), the
  project-sync CronJob, and sign-in upserts (member usernames). Before the
  bootstrap reaches a row, such a refresh has no revision to copy. Recording nothing is safe,
  because the bootstrap's `backfill` carries the row's latest projection. Failing would break
  application writes during the window. Initializing the revision early would collide with the
  bootstrap's revision 1.
- **Rationale**: the contract requires `resource_revision` to be monotonic per resource and
  never reset for a reused identity. Projection-only events copy the authoritative revision
  unchanged. committee-service uses the same table shape (`committee_audit_revisions`). A
  `programs.revision` column would vanish when the program is deleted, while its `deleted` event
  is still waiting in the outbox.
- **Alternatives**: deriving the revision from `updated_on`. Rejected: it is not monotonic under
  clock skew, and it changes on derived writes.

## R5. Events are written by the repositories, in the source transaction

- **Decision**: Each write method of `ProgramRepository`, `ProgramTermRepository`,
  `ProgramMemberRepository` and `FileRepository` that touches an audited type works like this:
  1. locks the row and reads its before-state (most methods already `SELECT … FOR UPDATE`);
  2. applies the change;
  3. reads the after-state;
  4. calls one helper that compares the snapshots and appends the event, and the matching
     current projection, to `audit_outbox` in the same transaction.

  `domain` declares the outbox interface, the snapshot types and the actor context helpers. The
  envelope builder lives in `internal/infrastructure/audit`.
- **Rationale**: this is the constitution's layering. Repositories already write `index_outbox`
  and `fga_outbox` in the same transaction, so an event is recorded if, and only if, the change
  commits (FR-002). Services stay free of SQL.
- **Alternatives**:
  - writing events from services: rejected, because services cannot share the repository's
    transaction without leaking `pgx.Tx`;
  - database triggers: rejected, because they cannot see the actor and they hide logic from the
    Go tests.

## R6. Saves that change nothing (clarification Q2)

- **Decision**: When the before and after snapshots are equal, no mutation is recorded. If the
  current projection still changed (for example `updated_on`), a `reindex` event with the
  unchanged revision refreshes it.
- **Rationale**: this is the clarified FR-002. A reindex adds no history, as the contract
  defines for projection-only refreshes.
- **Alternatives**: skipping the database write entirely on a no-op. Rejected: that changes API
  behavior (`updated_on`) beyond the feature's scope.

## R7. Actor capture

- **Decision**: A middleware puts the caller's actor ref in the request context, next to the
  existing index-header middleware:
  - `user:<principal>` for a person;
  - `service:<client>` for an M2M principal (`Principal.IsM2M()`, with the `@clients` suffix
    stripped).

  Background jobs (`term-status`, the bootstrap, future data-fix commands) put
  `service:<AUDIT_SERVICE_ACTOR>` in the context explicitly. When capture is on, an audited write
  with no actor in its context fails with an internal error instead of being attributed to the
  system.
- **Rationale**: the contract requires the exact Heimdall `principal`, and says missing
  authentication must never be converted into a system identity. Failing closed means a missing
  actor shows up in tests instead of in history.
- **Alternatives**: falling back to `service:<mentorship>` when no actor is found. Rejected by the
  contract.
- **No user token in events**: per the design, actors are stored unverified. The indexer's
  `jwt.actorAudiences` is not changed. If the platform team later asks for actor tokens, see the
  issue: the outbox must stay out of the Snowflake copy, and the Mentorship audience goes into
  `jwt.actorAudiences`.

## R8. "System" in the tab

- **Decision**: Mentorship's background jobs use one service ref, `service:<AUDIT_SERVICE_ACTOR>`,
  where `AUDIT_SERVICE_ACTOR` is the client name of Mentorship's own machine identity: the relay
  principal from #506, without `@clients`. Self Serve shows that one ref as "System", and shows
  any other service ref by its client name. The value is fixed when #506 lands, and is recorded
  in [contracts/audit-events.md](./contracts/audit-events.md) and in a Self Serve constant.
- **Rationale**: the spec's FR-009 says automatic term closing is shown as "System". One shared
  constant is simpler than one ref per job, and the contract binds service refs to real client
  names.
- **Alternatives**: one ref per job (for example `service:mentorship-term-status`). Rejected: it
  invents client names that are not M2M clients, and Self Serve would need a list of them.

## R9. Term deletion and program deletion

- **Decision**:
  - Deleting a term sets `status = 'deleted'` (the existing soft delete), so it is recorded as an
    `updated` mutation. The tab shows a change to status `deleted` as "deleted".
  - Deleting a program removes its terms and members by `ON DELETE CASCADE`. Before the
    `DELETE`, the repository locks the descendants (`lockProgramDescendants` exists), snapshots
    every term and member, and records a `deleted` mutation for each one and for the program,
    in the same transaction.
- **Rationale**: FR-005 requires an entry per term and member. The contract requires cascades to
  capture every removed child before deletion, as committee-service does.
- **Alternatives**: recording only the program deletion. Rejected by FR-005.

## R10. Snapshot fields (closed schemas)

- **Decision**: Three closed schemas, `mentorship_program.v1`, `mentorship_program_term.v1` and
  `mentorship_program_member.v1`. The fields are in [data-model.md](./data-model.md).
  - **Program**: every field Self Serve sends on a program update and the backend persists.
    That is name, slug, status, paid and application settings, description, logo, links, code
    of conduct, skills, task templates, project UID, `industry` (the "Technologies") and
    `cii_project_id`. Self Serve's program-update mapper
    (`apps/lfx-one/src/server/helpers/mentorship-enroll.helper.ts`) sends the last two, so
    leaving them out would let an edit to either go unrecorded (FR-001).
  - **Excluded from the program**: copied project metadata, counters, the amount raised,
    `discover_sort_rank`, and the legacy fields `color` and `lfid`.
  - **Term**: name, status and the four dates. `active_users` is excluded.
  - **Member**: member type, status and the LF username (null for an email invite). No email
    address.
- **Rationale**: this follows the design's "Snapshot fields" table and its privacy rule. Copied
  and computed values go as `reindex` (FR-006). A change to an excluded field alone records no
  mutation, which is acceptable because those fields are not edited in the admin page.
- **Alternatives**: full-row snapshots. Rejected by the contract ("Never install a permit-all
  callback").
- **Risk**: schema versions are immutable once adopted. Before #502 merges the policy, confirm
  with Product that none of the remaining excluded fields (`color`, `lfid`,
  `discover_sort_rank`) is edited in Self Serve. If one is, adding it later needs a `v2` schema.

## R11. Switches and pausing writes

- **Decision**: Five settings, all off by default:

  | Setting | Effect |
  |---|---|
  | `AUDIT_CAPTURE_ENABLED` | Write audit events, and fence `mentorship_program` out of `index_outbox` |
  | `AUDIT_BACKFILL_DISPATCH_ENABLED` | The relay delivers `backfill` rows only |
  | `AUDIT_MUTATION_DISPATCH_ENABLED` | The relay delivers every origin |
  | `AUDIT_WRITES_PAUSED` | Write routes for the three types, and `term-status`, return 503 with `Retry-After` |
  | `AUDIT_TOKEN_FILE` | Path of the mounted relay credential, read at each delivery (#506) |

  Dispatch requires capture. The chart's `validate.yaml` refuses dispatch without capture, and
  refuses dispatch without a token file.
- **Rationale**: #501 asks for three switches (capture, bootstrap delivery, change delivery).
  The rollout pauses writes from capture until the bootstrap is reconciled. Without a pause, a
  mutation captured before its resource's backfill would carry the same revision as the backfill,
  which the contract treats as a conflict. Mentorship has no existing way to pause writes, so the
  pause needs its own switch. It maps a new sentinel, `ErrWritesPaused`, to 503 in
  `respond.go`. That is a new condition, so it does not break the API contract (Principle I).
- **Alternatives**:
  - pausing at the gateway by editing Heimdall rules: rejected as error-prone, and it is not
    reversible within the environment's own config;
  - capturing writes during the bootstrap without pausing: rejected because of the revision
    conflict above.

## R12. Relay, retention and repair (clarification Q3)

- **Decision**: A second relay, `internal/infrastructure/indexer/audit_relay.go`, modeled on
  `relay.go`:
  - it claims rows with `FOR UPDATE SKIP LOCKED` in `id` order, delivering backfill rows first;
  - it reads the token file at each delivery;
  - it publishes to `lfx.index.<type>` and counts only a JetStream PubAck as sent;
  - it retries with backoff and moves a row to `dead_letter` after `AUDIT_RELAY_MAX_ATTEMPTS`.

  Every failed attempt is logged as an error naming the event ID, the type and the reason, never
  the payload. `expvar` counters match the index relay's. Sent rows are kept for
  `AUDIT_OUTBOX_RETENTION` (default 30 days), then pruned in batches. Dead-letter and pending rows
  are never pruned, and neither is each resource's newest `backfill`, which keeps
  `audit-bootstrap` idempotent and `--verify` meaningful after the retention window. The existing `outbox-repair` command gains an `audit` mode that requeues
  retained events, keeping their original event ID and content. The relay attaches fresh
  authentication at dispatch. It covers two kinds of event:
  - `dead_letter` events, which the relay gave up on;
  - `sent` events. A PubAck proves broker delivery, not history persistence, so an event the
    indexer rejected after exhausting its retries still looks `sent` here. The indexer's recovery
    procedure is to re-deliver the same immutable event from the source outbox.

  Requeueing is by event ID, or by program and time window after an exhausted-delivery alert.
- **Rationale**: the user chose logs only, with no alert (Q3). The contract still requires keeping
  the outbox as the repair source past the broker's 24-hour retention, and replaying the same
  event rather than a new one. Thirty days covers a missed weekend plus investigation time.
- **Known gap**: the platform rollout guide recommends monitoring how long events wait. Per Q3,
  Mentorship adds none in phase 1. The `expvar` counters make an alert easy to add later.
- **Alternatives**: committee-service's operator "retire" step, which confirms persistence before
  pruning. Rejected for phase 1 as too much operational process for about 7,700 rows and a few
  events a day. The retention window plays the same role.

## R13. Bootstrap

- **Decision**: A command, `cmd/audit-bootstrap`, with `--dry-run`. It walks programs, terms
  and members in pages. For each row it locks it, sets its revision to 1 if absent, and appends a
  `backfill` event: no content, the current projection, the scope, and the
  `service:<AUDIT_SERVICE_ACTOR>` actor. The dry run reports counts, and rows whose envelope
  exceeds the size limit, without writing.
  - **`--verify` is a delivery check only.** For every existing row, the newest `backfill`
    event for that resource must be `sent` and must carry the resource's current revision. That
    scopes the check to the latest bootstrap or refresh run, not to any old `sent` backfill. A `sent` row proves a JetStream PubAck, not that the indexer applied the revision
    metadata. Writes stay paused until the gate in
    [contracts/configuration.md](./contracts/configuration.md#gate-before-unpausing-writes) holds:
    no indexer handler or exhausted-delivery errors for Mentorship subjects, the platform team's
    confirmation of applied metadata, and one canary mutation per type visible in history.
  - **`--refresh`, for re-adoption after a rollback.** While capture is off, legacy writes can
    erase the indexer's revision guards, and changes go unrecorded, so the rows' revisions no
    longer match their state. `--refresh` advances every row's revision by one, which stands for
    the unrecorded changes. It then appends a fresh `backfill` (new event ID, current state) for
    every row, including rows that already had one. committee-service advances its sequence the
    same way before cutover. Re-adoption then repeats the same gate. The rollback window is
    recorded as a coverage gap in `docs/activity-log.md`.
- **Rationale**: steps 4 and 5 of the rollout guide require backfill events for every existing
  resource before mutation dispatch, and require resolving all metadata gaps before mutation
  delivery. #502 asks to check that every row was registered. The guide also says legacy writes
  may erase a preparatory guard "until the type is fenced and rechecked/rebootstrapped".
- **Alternatives**: a bootstrap built into the API at startup. Rejected: it would run on every pod
  and cannot be checked before dispatch.

## R14. Search documents for the new types

- **Decision**: `mentorship_program_term` and `mentorship_program_member` get current search
  documents, carried as `data` on their audited messages. They use `access_check_object` and
  `history_check_object` `mentorship_program:<uid>` with relation `auditor`, and `parent_refs`
  `mentorship_program:<uid>`.
- **Rationale**: the design says every audited message needs a search document, and that these
  use the same `auditor` access as the history. Nothing reads them today, so this adds a contract
  without changing an existing one.
- **Alternatives**: none. The contract requires `data`.

## R15. Self Serve reads the history directly

- **Decision**: A Self Serve server route calls
  `GET /query/resources/history?v=1&parent=mentorship_program:<uid>&page_size=100` with the
  user's token. It follows `page_token` until the end, then reverses the list. The browser renders
  the result. Actor display uses the response's `actor_profile.name`, falling back to
  `actor_profile.username` (clarification Q1). Query-service already resolves the current name at
  read time, so no extra lookup is needed for actors. Member names (the person a membership event
  is about) are resolved server-side from the snapshot's LF username, with the batch pattern
  Self Serve already uses in `FormationService.enrichFormationUserRefs`
  (`lfx.auth-service.user_metadata.read` with a TTL cache, keeping the username on failure).
  The details are in [contracts/activity-tab.md](./contracts/activity-tab.md).
- **Rationale**: query-service enforces `auditor` per event, and the design rules out a Mentorship
  endpoint. Loading everything and reversing it is what the platform team agreed (no sort option).
- **Alternatives**: "Load more" paging over newest-first pages, as #503 suggests. That is not
  possible while the endpoint returns oldest first. The tab therefore loads all pages, then shows
  the newest 100 with "Load more" over the reversed list. If query-service gains a sort option,
  real paging replaces this without changing the tab's behavior.

## R16. Rollback

- **Decision**: The migrations only add tables (`audit_outbox`, `audit_resource_revisions`). The
  down migration drops them.
  - Before go-live, the down migration is safe.
  - After go-live, rolling back the image is safe: the previous image ignores the new tables.
    But the indexer refuses that image's legacy program messages while `mentorship_program` is
    in `audit.requiredTypes`. The application rollback order is therefore:
    1. set `AUDIT_WRITES_PAUSED`;
    2. turn dispatch off, keeping the outbox;
    3. remove the three types from `audit.requiredTypes`, **and in the same change remove
       Mentorship's `mutation` and `reindex` grants for them from that environment's audit
       policy**. The indexer refuses to start with grants for types that are not required. The
       same rule is why the grants are added per environment, together with that environment's
       required types (task T065). Wait until every indexer replica is ready with this
       configuration before step 4, or a replica still requiring the types rejects the resumed
       legacy messages;
    4. turn capture off, so legacy indexing resumes;
    5. unpause writes.

    To re-adopt later, run `audit-bootstrap --refresh` and repeat the rollout from the capture
    step (R13).
  - The down migration is never run after go-live: it would delete the repair source and the
    revision lineage, and the contract forbids resetting revisions.
- **Rationale**: Principle III, and step 6 of the contract's rollout ("pause publisher delivery
  and durably retain outbox work … never downgrade pending audit work to legacy messages").
