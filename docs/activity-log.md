<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# Program activity log

Status: reviewed by the platform team (Jordan Evans, 2026-12-07), who agrees
with the approach.
Tracking: [linuxfoundation/lfx-mentorship#494](https://github.com/linuxfoundation/lfx-mentorship/issues/494).

## Goal

Program Admins and Project Admins can see who changed a program and when.
Several people can manage one program today, and nothing records who did what.

## How it works

Mentorship uses the platform's resource history. It adds no audit table to read
from and no list endpoint of its own.

1. The backend writes an audit event in the same database transaction as each
   change, into an append-only outbox.
2. A relay publishes the events to the indexer as audited (schema version 2)
   index messages. The indexer keeps them in its history index.
3. Self Serve reads them with
   `GET /query/resources/history?v=1&parent=mentorship_program:<uid>`.

Contracts: [audit-v2-contract.md](https://github.com/linuxfoundation/lfx-v2-indexer-service/blob/main/docs/audit-v2-contract.md),
[audit-rollout.md](https://github.com/linuxfoundation/lfx-v2-indexer-service/blob/main/docs/audit-rollout.md),
[audit-history-query.md](https://github.com/linuxfoundation/lfx-v2-query-service/blob/main/docs/audit-history-query.md).
The model to copy is committee-service:
[committee-audit.md](https://github.com/linuxfoundation/lfx-v2-committee-service/blob/main/docs/committee-audit.md).

## Audited types

| Type | Indexed today | Scope | Snapshot fields |
|---|---|---|---|
| `mentorship_program` | Yes | `project:<uid>` | Every field an admin can edit: name, status, description, logo, links, skills, task templates, paid and application settings, project |
| `mentorship_program_term` | No, new | `mentorship_program:<uid>` | Name, status, term dates, application dates |
| `mentorship_program_member` | No, new | `mentorship_program:<uid>` | Member type (`mentor` or `program_admin`), status, LF username |

- Terms and members are types of their own, as `committee_member` and
  `committee_settings` are. Their scope names the program, so one `parent=`
  query returns the whole timeline. The read contract shows this same shape for
  committees.
- Every program belongs to an LF project, so its scope is never empty. The
  backend requires a project on create, and all 1,566 programs in prod have
  one (checked 2026-12-07).
- All three use `mentorship_program:<uid>` with relation `auditor` for history
  access. Our index messages already set this on programs. The read contract
  refuses `viewer` and needs an object that exists in the permission model;
  this meets both.
- Snapshots carry no email address. An invitation sent by email to someone
  with no LF account has a null username.
- The two new types also get a search document, because every audited message
  needs one. Nothing reads these documents today. They use the same `auditor`
  access as the history.

## What is recorded

- Every change to the three types is a `mutation` with a before and after
  snapshot. This includes a mentor's own changes to their membership (ask to
  join, accept or decline an invite, withdraw). The platform records every
  change to an audited type, so the backend does not filter by actor.
- Deleting a program also deletes its terms and members. Each of them gets its
  own event.
- The actor is the gateway principal: `user:<principal>` for a person, and
  `service:<client name>` for a machine client, whose principal ends in
  `@clients`. The `term-status` job, which closes ended terms, also records a
  service actor.
- Refreshes of copied or computed data go as `reindex` and add no history: the
  project's name, slug and logo, the program counters, the amount raised.
- Existing rows are registered once with a bootstrap command (`backfill`),
  about 7,700 rows in prod. History starts at go-live. Nothing older is
  imported, because the legacy platform recorded no actors.
- The backend does not send the acting user's token. Actors are stored as
  unverified, with their LF username and the email the indexer looks up. The
  audit outbox therefore holds no tokens. The contract allows this: an event
  without the token is stored as unverified, never rejected.

## What the Activity tab shows

A new **Activity** tab, last after **Terms**, on the program admin page in Self
Serve, newest first and grouped by day. It shows admin actions only:

| Object | Shown as | Done by |
|---|---|---|
| Program | Created; edited (which fields, including logo and skills); approved or rejected; hidden or unhidden; archived | Program Admin, Project Admin, approver team |
| Term | Created; edited; closed; reopened; deleted | Admin, or "System" for the `term-status` job |
| Mentor or Program Admin | Invited or added; request approved or declined; removed | Admin |

- An edit names each changed field with its old and new value, for example
  "Applications close: Jan 10 → Jan 24". The platform returns the full object
  before and after the change, and Self Serve compares the two. The changes
  start collapsed. A description edit shows the old and new text side by side,
  as plain text. The code of conduct, task templates, the logo and the project
  show only that they changed. Skills show what was added or removed.
- Two filters: the action (a label such as "Approved" or "Closed", grouped by
  program, term and member) and a date range. Query-service narrows the read
  by type, action and date, and Self Serve's server keeps the matching labels.
- The history endpoint returns oldest first. Until it has a sort option, the
  tab loads the program's whole history and reverses it. A program has few
  events in this phase. The read stops at 50 pages (5,000 entries), which
  leaves out the newest ones; the tab then shows a notice asking for a
  narrower date range, which query-service applies before paging.
- Four changes are recorded but not shown: a mentor asks to join, withdraws,
  or accepts or declines an invite. The tab hides a `mentor` event only when
  the actor is that mentor and the change is one of these four. An admin who
  adds or removes themself is shown.
- The tab matches the actor to the mentor by LF username. An invitation sent
  by email has none until it is accepted, so declining one is shown, with the
  name of the person who declined. An event whose member has no LF username is
  never hidden, so no admin action is hidden by mistake.
- Only people with `auditor` on the program can read the history: Program
  Admins, Project Admins, the approver team and the project's auditors. Mentors
  and mentees cannot.
- The tab is behind a feature flag until the backend is live in prod.

## Not included

- Mentee decisions (accepted, declined, graduated, ended without graduating).
  They need applications to be audited, about 78,000 rows in prod. This is
  phase 2 of the Epic.
- Tasks, notes, evaluations and application answers.
- Emails about changes.
- The history of a deleted program. Deleting a program removes its access and
  its admin page, so its history can no longer be read. The deletion is still
  recorded.

## Rollout

Everything is off by default: with every switch at its default, the backend
behaves as before.

### Switches

Set them in the backend's Helm values, under `audit`, in
[lfx-v2-argocd](https://github.com/linuxfoundation/lfx-v2-argocd). The chart
passes each one to the API pods and to the `term-status` and
`program-project-sync` jobs as the `AUDIT_*` variable shown.

| Value | Variable | Effect |
|---|---|---|
| `captureEnabled` | `AUDIT_CAPTURE_ENABLED` | Record an audit event with every change, and stop sending programs through the old index path. Needs `serviceActor` |
| `writesPaused` | `AUDIT_WRITES_PAUSED` | Refuse changes to programs, terms and members with 503 and `Retry-After` |
| `backfillDispatchEnabled` | `AUDIT_BACKFILL_DISPATCH_ENABLED` | Deliver the bootstrap's `backfill` events only |
| `mutationDispatchEnabled` | `AUDIT_MUTATION_DISPATCH_ENABLED` | Deliver every event, backfill first |
| `serviceActor` | `AUDIT_SERVICE_ACTOR` | Client name of Mentorship's machine identity. Background changes are recorded as `service:<serviceActor>` |
| `tokenSecretName` | `AUDIT_TOKEN_FILE` | Secret with the relay's Heimdall service token ([#506](https://github.com/linuxfoundation/lfx-mentorship/issues/506)). Needed by either dispatch switch |
| `outboxRetention` | `AUDIT_OUTBOX_RETENTION` | How long delivered events stay as the repair source, in whole hours, at least `48h` (default `720h`). Each row's newest `backfill` is always kept |

The chart refuses to render if a dispatch switch is on without capture or the
token Secret, or if capture is on without `serviceActor`.

### Steps

The publisher policy lives in
[AuditPolicyConfigMap.yaml](https://github.com/linuxfoundation/lfx-v2-argocd/blob/main/custom-resources/lfx-v2-indexer-service/AuditPolicyConfigMap.yaml),
one file for dev and prod. Per environment, dev first, following steps 4 to 6
of audit-rollout.md. Each step must hold before the next one starts.

1. **Pause writes and turn capture on.** Set `writesPaused` and
   `captureEnabled`. Then check that:
   - every API pod and both CronJobs run with the new settings;
   - a program edit returns 503;
   - `index_outbox` has no `pending` or `in_flight` `mentorship_program` rows;
   - the indexer's consumer has nothing left undelivered or unacknowledged on
     `lfx.index.mentorship_program`, **and** has logged no handler or
     exhausted-delivery errors for it since capture turned on. Any such error
     is reconciled first. Check with the platform team: an empty queue doesn't
     prove the legacy messages were applied, the indexer rejects a legacy
     message still queued once the type is required, and the bootstrap can't
     repair a failed delete, because its row is gone.
2. **Mark the types required.** In one change for this environment only, add
   the three types to the indexer's `audit.requiredTypes` and add Mentorship's
   grants to this environment's audit policy. The indexer refuses to start with
   grants for types that are not required. Wait until every replica is ready.
3. **Bootstrap.** Run the `audit-bootstrap` Job, one mode per sync, by setting
   `auditBootstrapJob.enabled=true` and `auditBootstrapJob.mode`. Turn the Job
   off again afterwards.
   1. `dry-run`: the counts match the database, and no row is reported as
      unregistrable (too large, or a program with no LF project).
   2. `run`: one `backfill` per existing program, term and member.
   3. Set `backfillDispatchEnabled`.
   4. `verify`: no gaps. This proves delivery to the broker, not that the
      indexer applied the events.
4. **Reconcile with the indexer.** Writes stay paused until the indexer has
   logged no handler or exhausted-delivery errors for
   `lfx.index.mentorship_program*` since step 3, and the platform team confirms
   the applied revisions for the three types.
5. **Deliver changes and unpause, with a canary.** At a quiet time, set
   `mutationDispatchEnabled` and clear `writesPaused`. Make one change per type
   straight away. Each must appear in the history with the expected revision.
   If one doesn't, pause writes again and reconcile before retrying.

Record the coverage start time in this file. The rollout waits for the relay
credential, described below.

### Repair

`outbox-repair --outbox audit` requeues retained events with their original
event ID and content. The relay adds fresh authentication when it sends them.

- `--event-id <id>` requeues one event that is `dead_letter`, or `sent` but
  later rejected by the indexer after its retries ran out.
- `--program <uid> --since <RFC 3339 time>` requeues every retained event of a
  program from that time, to reconcile after an exhausted-delivery alert from
  the indexer.

### Rollback

The down migrations are safe only before go-live. After go-live, never run
them: they would delete the repair source and the revision history, and the
contract forbids resetting revisions. Roll back the application instead, in
this order:

1. Set `writesPaused`.
2. Turn both dispatch switches off. Undelivered events stay in the outbox.
3. In one change, remove the three types from the indexer's
   `audit.requiredTypes` **and** remove Mentorship's grants for them from that
   environment's audit policy. Wait until every indexer replica is ready with
   this configuration: a replica that still requires the types rejects the
   legacy messages that step 4 resumes, and an update or delete can be lost
   once its retries run out.
4. Turn `captureEnabled` off. Program search updates go through the old path
   again.
5. Clear `writesPaused`.

The time between rollback and re-adoption is a gap in the history: record it
in this file. To re-adopt, repeat the steps above with the `refresh` bootstrap
mode in place of `run`. A refresh advances every row's revision and registers
its current state again.

### No raw SQL changes while capture is on

While capture is on, change programs, terms and members only through the
backend's own write paths, which record each change. Don't run one-off SQL
scripts against these tables, like those in `backend/db/scripts/`: a change
made in SQL records no event, so the history and search silently miss it, and
the next recorded change shows the wrong old value. If a data fix is
unavoidable, add a backend command that goes through the audited write paths.

## Answers from the platform team

Jordan Evans, 2026-12-07, in the review of this file and in
[Slack](https://linuxfoundation.slack.com/archives/C04DWU3FVMW/p1796688096842379?thread_ts=1796182955.561639&cid=C04DWU3FVMW).

1. **Relay credential.** *Superseded on 2026-12-14, see below.* We planned the token-file option from committee-audit.md:
   a Heimdall service token mounted from a Secret. Nothing on the platform
   issues or refreshes such a token yet, and the platform team recommends
   against reusing the Heimdall signing key. A PR is welcome, so Mentorship
   builds it:
   [linuxfoundation/lfx-mentorship#506](https://github.com/linuxfoundation/lfx-mentorship/issues/506).
2. **Sort order.** The history endpoint returns oldest first and has no sort
   option. A PR that adds one is welcome. It is optional for us: the tab
   reverses the history itself.

Update from Jordan Evans, 2026-12-14, in
[#lfx-one-app-dev](https://linuxfoundation.slack.com/archives/C092UM0JHS9/p1797271721830079):

- **Relay credential.** Heimdall mints the relay's service token, and the relay asks Heimdall
  for a fresh one as it needs it; the token file is dropped. The token lives a few minutes, and
  a delivery that fails on it is retried later with a new one. The client is
  `lfx-mentorship@clients`. Jordan offered to help add token minting to Heimdall (#506).
- **Indexer policy.** One ConfigMap per environment, so dev can be cut over before prod
  (linuxfoundation/lfx-v2-argocd#2403).
- **Publisher entry.** Confirmed as planned, including the bootstrap's `backfill` events
  (action `updated`, no content, revision 1).
- **Dev cutover.** Any time; give the platform team a heads-up before anything that breaks dev.
  We check the applied revision metadata in the dev cluster ourselves.
