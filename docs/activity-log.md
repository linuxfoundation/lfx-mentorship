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

A new **Activity** tab next to **Mentors** on the program admin page in Self
Serve, newest first. It shows admin actions only:

| Object | Shown as | Done by |
|---|---|---|
| Program | Created; edited (which fields, including logo and skills); approved or rejected; hidden or unhidden; archived | Program Admin, Project Admin, approver team |
| Term | Created; edited; closed; reopened; deleted | Admin, or "System" for the `term-status` job |
| Mentor or Program Admin | Invited or added; request approved or declined; removed | Admin |

- An edit names each changed field with its old and new value, for example
  "Applications close: Jan 10 → Jan 24". The platform returns the full object
  before and after the change, and Self Serve compares the two. Long text
  (description, code of conduct, task templates) and the logo show only that
  they changed. Skills show what was added or removed.
- The history endpoint returns oldest first. Until it has a sort option, the
  tab loads the program's whole history and reverses it. A program has few
  events in this phase.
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

The publisher policy lives in
[AuditPolicyConfigMap.yaml](https://github.com/linuxfoundation/lfx-v2-argocd/blob/main/custom-resources/lfx-v2-indexer-service/AuditPolicyConfigMap.yaml),
one file for dev and prod. Per environment, dev first, following steps 4 to 6
of audit-rollout.md:

1. Pause changes to programs, terms and members. Stop the old-style index
   messages for programs and let the queued ones drain.
2. Turn capture on. Add the three types to the indexer's `audit.requiredTypes`
   and wait until every indexer replica has the setting.
3. Run the bootstrap and deliver only its `backfill` events. Check that every
   existing row was registered.
4. Turn mutation dispatch on and allow changes again.

The rollout waits for the relay credential, described below.

## Answers from the platform team

Jordan Evans, 2026-12-07, in the review of this file and in
[Slack](https://linuxfoundation.slack.com/archives/C04DWU3FVMW/p1796688096842379?thread_ts=1796182955.561639&cid=C04DWU3FVMW).

1. **Relay credential.** We plan the token-file option from committee-audit.md:
   a Heimdall service token mounted from a Secret. Nothing on the platform
   issues or refreshes such a token yet, and the platform team recommends
   against reusing the Heimdall signing key. A PR is welcome, so Mentorship
   builds it:
   [linuxfoundation/lfx-mentorship#506](https://github.com/linuxfoundation/lfx-mentorship/issues/506).
2. **Sort order.** The history endpoint returns oldest first and has no sort
   option. A PR that adds one is welcome. It is optional for us: the tab
   reverses the history itself.
