<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# Contract: Mentorship audited index messages

**Producer**: lfx-mentorship backend (the audit relay).
**Consumers**:

- lfx-v2-indexer-service: history plus the current search documents;
- lfx-v2-query-service: `/query/resources/history`, and `/query/resources` for program search;
- lfx-self-serve: the Activity tab reads what query-service returns.

The owner contract is the indexer's [audit-v2-contract.md](https://github.com/linuxfoundation/lfx-v2-indexer-service/blob/main/docs/audit-v2-contract.md).
This file pins Mentorship's choices within it. A change to anything here is a contract change
under constitution Principle I.

## Publisher identity

| Item | Value | Fixed by |
|---|---|---|
| `audit.publisher` | `mentorship-service` | This plan. It must match the policy entry in #502 |
| Dispatch principal | `<client>@clients`, the relay's Heimdall service token | #506. Read from `AUDIT_TOKEN_FILE` at each delivery |
| Background actor ref | `service:<client>`, where `<client>` is the dispatch principal without `@clients` (`AUDIT_SERVICE_ACTOR`) | #506. Self Serve shows this ref as "System" |

## Subjects and actions

| Object type | Subject | Actions |
|---|---|---|
| `mentorship_program` | `lfx.index.mentorship_program` (existing subject; the messages become version 2) | `created`, `updated`, `deleted` |
| `mentorship_program_term` | `lfx.index.mentorship_program_term` (new) | `created`, `updated`, `deleted` (`deleted` only by a program cascade) |
| `mentorship_program_member` | `lfx.index.mentorship_program_member` (new) | `created`, `updated`, `deleted` |

## Envelope

The fields are as in the owner contract. Mentorship sets:

| Field | Value |
|---|---|
| `schema_version` | `2` |
| `action` | as above |
| `headers` | `null` when stored; `{"authorization": "Bearer <service token>"}` at dispatch only |
| `data` | the current search document (below) for `created`/`updated`; the bare UID string for `deleted` |
| `indexing_config` | as below, always complete, deletes included |
| `audit.event_id` | a UUID, assigned once in the source transaction |
| `audit.occurred_at` | the source transaction's time (RFC3339, UTC) |
| `audit.resource_revision` | from `audit_resource_revisions` (see [data-model.md](../data-model.md)) |
| `audit.origin` | `mutation`, `reindex` or `backfill`. Mentorship never sends `historical_import` or `sync_echo` |
| `audit.attribution.actor_ref` / `effective_actor_ref` | equal: `user:<principal>` or `service:<client>`. No actor JWTs are sent |
| `audit.scope` | program: `project:<project_uid>`; term and member: `mentorship_program:<program_uid>`. `created` sets `after` only, `deleted` sets `before` only, and `updated` sets both. A program moved to another project records both projects |
| `audit.content` | for mutations only: `{"schema": "<type>.v1", "representation": "snapshots", "before": …, "after": …}`, with sides by action as in the owner contract. Projection-only origins omit it |

### `indexing_config` by type

| Key | Program | Term | Member |
|---|---|---|---|
| `object_id` | program UID | term UID | member UID |
| `access_check_object` / `relation` | `mentorship_program:<uid>` / `viewer` (unchanged) | `mentorship_program:<program_uid>` / `auditor` | `mentorship_program:<program_uid>` / `auditor` |
| `history_check_object` / `relation` | `mentorship_program:<uid>` / `auditor` (unchanged) | `mentorship_program:<program_uid>` / `auditor` | `mentorship_program:<program_uid>` / `auditor` |
| `parent_refs` | `project:<project_uid>` (unchanged) | `mentorship_program:<program_uid>` | `mentorship_program:<program_uid>` |
| `public`, `tags`, `sort_name`, `name_and_aliases` | unchanged from `NewProgramIndexConfig` | `public: false`, `tags: ["status:<status>"]`, `sort_name: <name>` | `public: false`, `tags: ["member_type:<type>", "status:<status>"]` |

### `data` (current search documents)

- **Program**: exactly today's `ProgramIndexDocument`, with the same field names, stats and
  skills. Program search keeps working unchanged (spec FR-014). The only change is the envelope
  around it.
- **Term** (new): `id`, `program_uid`, `name`, `status`, `start_date_time`, `end_date_time`,
  `application_start_date`, `application_end_date`, `created_on`, `updated_on`.
- **Member** (new): `id`, `program_uid`, `member_type`, `status`, `username` (nullable),
  `created_on`, `updated_on`. There is no email address, as in the snapshot.

The snapshot schemas (`content.before`/`after`) are defined field by field in
[data-model.md](../data-model.md#snapshot-schemas). They are mirrored as closed schemas in the
indexer policy (#502).

## Which origin each write path uses

| Write path | Origin |
|---|---|
| Program create, update, status change, logo replace or clear, skill add or remove, project move, delete | `mutation` |
| Term create (including each term created by program enrollment), update, close (by an admin or by `term-status`), reopen, soft delete | `mutation` |
| Term or member removed by a program delete | `mutation` (`deleted`), one per row |
| Member invite, add, request (including a renewed request after a withdrawal), approve, decline, accept, withdraw, remove, claim of an email invitation | `mutation`, one per changed member row. A claim that reuses the mentor's existing row records two: the email invitation `deleted` and the existing row `updated` |
| Bulk term edits sent with a program update (`replaceOpenTerms`) | `mutation`, one per term added, changed or soft-deleted |
| Program counters after application changes, project metadata sync (`program-project-sync`), a member's username changed in `users` | `reindex`, revision unchanged. Nothing is sent for a resource with no revision row yet (before the bootstrap) |
| Funding stats sync (`program-funding-stats-sync`) | Nothing: it writes only `program_funding_stats`, which is in neither a snapshot nor the program search document |
| A save whose snapshot is unchanged | `reindex` if the projection changed, otherwise nothing |
| `audit-bootstrap` | `backfill`, once per existing row |

## Example: a Program Admin changes the application close date

This is a term `updated` event, as stored (headers null):

```json
{
  "action": "updated",
  "headers": null,
  "data": {"id": "7c1e…", "program_uid": "b2a9…", "name": "2027 Term 1", "status": "open",
           "start_date_time": "2027-01-15T00:00:00Z", "end_date_time": "2027-04-15T00:00:00Z",
           "application_start_date": "2026-12-01T00:00:00Z",
           "application_end_date": "2027-01-24T00:00:00Z",
           "created_on": "2026-11-20T10:02:11Z", "updated_on": "2026-12-08T14:30:00Z"},
  "indexing_config": {"object_id": "7c1e…",
    "access_check_object": "mentorship_program:b2a9…", "access_check_relation": "auditor",
    "history_check_object": "mentorship_program:b2a9…", "history_check_relation": "auditor",
    "parent_refs": ["mentorship_program:b2a9…"], "public": false,
    "tags": ["status:open"], "sort_name": "2027 Term 1"},
  "schema_version": 2,
  "audit": {
    "publisher": "mentorship-service",
    "event_id": "0f4c2d1e-…",
    "occurred_at": "2026-12-08T14:30:00Z",
    "resource_revision": 3,
    "origin": "mutation",
    "attribution": {"actor_ref": "user:jdoe", "effective_actor_ref": "user:jdoe"},
    "scope": {"before": ["mentorship_program:b2a9…"], "after": ["mentorship_program:b2a9…"]},
    "content": {"schema": "mentorship_program_term.v1", "representation": "snapshots",
      "before": {"name": "2027 Term 1", "status": "open",
                 "start_date_time": "2027-01-15T00:00:00Z", "end_date_time": "2027-04-15T00:00:00Z",
                 "application_start_date": "2026-12-01T00:00:00Z",
                 "application_end_date": "2027-01-10T00:00:00Z"},
      "after":  {"name": "2027 Term 1", "status": "open",
                 "start_date_time": "2027-01-15T00:00:00Z", "end_date_time": "2027-04-15T00:00:00Z",
                 "application_start_date": "2026-12-01T00:00:00Z",
                 "application_end_date": "2027-01-24T00:00:00Z"}}
  }
}
```

## Compatibility notes (Principle I)

- **Program search**: the `lfx.index.mentorship_program` `data` and the ordinary access config
  are unchanged. Only the envelope version changes, coordinated with the indexer through
  `audit.requiredTypes` in the rollout (#502).
- **New subjects and types**: these are additive. Nothing reads them today except the history
  endpoint.
- **The Mentorship REST API is unchanged**, apart from one new condition: `503` with
  `Retry-After` while `AUDIT_WRITES_PAUSED` is on, decided in `respond.go`.
- **Changing the snapshot schemas**: an adopted schema is immutable. Changing fields needs `.v2`
  and a policy review.
