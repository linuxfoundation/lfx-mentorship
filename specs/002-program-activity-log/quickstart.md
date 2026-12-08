<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# Quickstart: validating the Program Activity Log

This guide proves the feature end to end. Commands for the Mentorship backend run from
`backend/`, and commands for Self Serve from the lfx-self-serve repo root. Wire formats are in
[contracts/audit-events.md](./contracts/audit-events.md), settings in
[contracts/configuration.md](./contracts/configuration.md), and tab behavior in
[contracts/activity-tab.md](./contracts/activity-tab.md).

## 1. Mentorship backend: local suites (constitution Principle IV)

Prerequisites: Go 1.26, a local Postgres for tests, and `TEST_DATABASE_DSN` set (see the Makefile).

```bash
make lint license-check
make test                 # unit: snapshots, diffs, actor refs, envelope validation, relay
make test-integration     # Postgres: each write path → exactly one event, cascades, revisions, relay claims
make test-e2e             # API + real JetStream: audited messages on lfx.index.* with the right actor
```

Expected:

| Suite | Expected results |
|---|---|
| Unit | Snapshots validate against the three closed schemas with the indexer SDK's validator. Member snapshots contain no `@`. A no-op save yields no mutation |
| Integration | For every write path listed in contracts/audit-events.md, one change produces exactly one `audit_outbox` row with the expected origin, action, actor and revision |
| Integration | A transaction forced to fail after the insert leaves no row |
| Integration | Deleting a program with 2 terms and 3 members yields 6 `deleted` rows |
| Integration | A counter refresh yields a `reindex` row with an unchanged revision |
| Integration | With capture on and no actor in the context, the write fails |
| E2E | With capture and mutation dispatch on, `PATCH` on a term's application end date publishes one version 2 message on `lfx.index.mentorship_program_term`. `actor_ref` is `user:<e2e principal>`, and the before and after dates match |
| E2E | Every published message names `mentorship_program:<uid>` with relation `auditor` for history |
| E2E | With capture on, no `mentorship_program` row is written to `index_outbox` |
| Integration | Creating a program through enrollment with 2 terms records 1 program `created` event and 2 term `created` events |
| Integration | A counter refresh for a program with no revision row yet records nothing and does not fail |
| E2E | With writes paused, the same `PATCH` returns 503 with `Retry-After` |

## 2. Mentorship backend: switches off changes nothing

Deploy with every `AUDIT_*` setting at its default. The existing e2e suite passes unchanged, and
program search shows edits as before. Principle I: the previous behavior stays as it was.

## 3. Dev rollout check (#502, after #506)

Follow the rollout in `docs/activity-log.md`. In order:

1. **Pause writes and turn capture on.** Set `audit.writesPaused=true` and
   `audit.captureEnabled=true`. Do not go on to step 2 until all of these hold, as rollout step 4
   of the indexer's audit-rollout.md requires:
   - **every writer is fenced**: every API pod, and the `term-status` and `program-project-sync`
     CronJobs, run with the new settings (no pod from before the change is left);
   - a program edit returns 503;
   - `index_outbox` has no `pending` or `in_flight` `mentorship_program` rows;
   - **the legacy deliveries have drained through the indexer**: its consumer has no
     undelivered or unacknowledged messages on `lfx.index.mentorship_program`, and no handler
     errors for it since capture turned on. Check with the platform team. A PubAck alone is
     not enough, because a legacy message still queued when the type becomes required is
     rejected. A rejected delete cannot be repaired by the bootstrap, since its row is gone.
2. **Mark the types required.** In one change for this environment only, add the three types
   to the indexer's `audit.requiredTypes` and add Mentorship's grants to this environment's
   audit policy. The indexer refuses to start with grants for types that are not required. Wait
   for every replica to be ready.
3. **Bootstrap and deliver the backfill.** Run, in order:
   1. `audit-bootstrap --dry-run`: the counts match the database, and no row is oversized;
   2. `audit-bootstrap`;
   3. set `audit.backfillDispatchEnabled=true`;
   4. `audit-bootstrap --verify`: no gaps. This proves delivery only.
4. **Reconcile with the indexer.** Writes stay paused until the gate in
   [contracts/configuration.md](./contracts/configuration.md#gate-before-unpausing-writes) holds:
   - no handler or exhausted-delivery errors for `lfx.index.mentorship_program*` since step 3;
   - the platform team confirms the applied revision metadata.
5. **Deliver changes and unpause writes, with a canary.** At a quiet time, set
   `audit.mutationDispatchEnabled=true` and `audit.writesPaused=false`. Make one change per type
   straight away. If any is missing from history, or has an unexpected revision, set
   `audit.writesPaused=true` again and reconcile.
6. **Verify.** As a Program Admin, edit a term's application close date. Within 1 minute
   (SC-002):

   ```bash
   curl -s -H "Authorization: Bearer $USER_TOKEN" \
     "$LFX_API/query/resources/history?v=1&parent=mentorship_program:$PROGRAM_UID" | jq '.events[-1]'
   ```

   The newest event is a `mentorship_program_term` `updated` event, with your
   `actor_profile.username`, the old and new `application_end_date`, and `actor_verified: false`.
7. **Check access.** The same request with a mentor's token returns no events for the program
   (SC-004).

Record the actual coverage start time in `docs/activity-log.md`.

## 4. Self Serve (#503)

From the lfx-self-serve root, with the `mentorship-activity-log` flag enabled through the e2e
override key:

```bash
yarn lint && yarn check-types
yarn workspace @lfx-one/shared test
yarn test:server
yarn test:app
yarn e2e --grep "mentorship-admin-program-activity"
```

Then open the program admin page against dev, with the flag on, and check:

| Check | Expected |
|---|---|
| Tab position | "Activity" is next to "Mentors" |
| Edit from section 3, step 6 | It shows "Applications close: \<old\> → \<new\>", with your name |
| A program with no changes since go-live | The empty state, with no "Edited" rows |
| Automatic term closing | Shown as "System" |
| A mentor's own withdrawal | Not shown |
| An admin removing a mentor | Shown |
| An email invitation declined | Shown, with the decliner's name, for "Email invitation" |
| Signed in as a mentor of the program | The page opens, with no Activity tab |
| Full history | Loads in under 3 seconds (SC-007) |

## 5. Rollback rehearsal (dev, before prod)

Run the application rollback order in [research.md R16](./research.md#r16-rollback). Remove
Mentorship's policy grants in the same change as the required types. Check that:

- the indexer restarts cleanly;
- program search updates resume through the legacy path;
- `audit_outbox` still holds every undelivered row.

Then re-adopt. Make a few program edits while capture is off, then follow section 3 with
`audit-bootstrap --refresh` in place of `audit-bootstrap` in step 3.2. Check that:

- every row gets a new backfill at its advanced revision;
- the section 3 step 4 gate holds;
- the first change after re-adoption shows the state from after the rollback as its old value.

Record the rollback window as a coverage gap in `docs/activity-log.md`.
