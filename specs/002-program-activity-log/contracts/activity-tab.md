<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# Contract: Self Serve Activity tab (lfx-self-serve, #503)

**Repo**: linuxfoundation/lfx-self-serve. Paths are relative to `apps/lfx-one/src/` unless they
start with `packages/`. They follow the survey of that repo. Reconfirm them on its `main` before
starting.

**Reads**: `GET /query/resources/history?v=1&parent=mentorship_program:<uid>&page_size=100` on
lfx-v2-query-service, narrowed when a filter is set by `type`, `filters_or=action:...`,
`date_field=occurred_at`, `date_from` and `date_to` ("Filters" below), with the signed-in user's token ([read contract](https://github.com/linuxfoundation/lfx-v2-query-service/blob/main/docs/audit-history-query.md)).
It does not read any Mentorship REST endpoint.

## Access

The program admin page loads for anyone with `manager` on the program, and that includes
mentors. Query-service does not refuse a mentor's history request. It hides every event the
caller is not an `auditor` for, so a mentor would see an empty tab. Self Serve therefore checks
`mentorship_program:<uid>#auditor` itself, with `AccessCheckService.checkSingleAccessStrict`
(`server/services/access-check.service.ts`):

| Viewer | Admin page | Activity tab |
|---|---|---|
| Program Admin, Project Admin, approver team (`auditor` and `manager`) | Opens | Shown |
| Mentor (`manager`, not `auditor`) | Opens | Hidden. The `activity` route returns 403 |
| A project auditor with no management role (`auditor`, not `manager`) | No access, as today | Not reachable. They can still read the history through the platform endpoint |
| Anyone else | No access | Not reachable |

## Server route (new, three-file pattern)

| Route | Returns |
|---|---|
| `GET /api/mentorship/admin/programs/:programId/activity/access` | `{ canView: boolean }`, the result of the auditor check. A failed check is `false` |
| `GET /api/mentorship/admin/programs/:programId/activity` | The activity, below. Returns 403 without calling query-service when the auditor check fails |

| Layer | File | Responsibility |
|---|---|---|
| Route | `server/routes/mentorship-admin.route.ts` | `GET /api/mentorship/admin/programs/:programId/activity` |
| Controller | `server/controllers/mentorship-admin.controller.ts` | `requireUuidParam`, `logger.startOperation`/`success`, bare `next(error)` |
| Service | `server/services/mentorship-activity.service.ts` | Pages through query-service with `microserviceProxy.proxyRequest(req, 'LFX_V2_SERVICE', '/query/resources/history', 'GET', {parent, page_size: 100, page_token, ...filters})`, using the user's token (never M2M). The filters are `type` and `filters_or` from the chosen action and `date_field`/`date_from`/`date_to` from the range. Follows `page_token` until it is absent (at most 50 pages, then `truncated: true`), keeps the rows with the chosen label, then reverses the list. Resolves member display names (below). Returns `MentorshipProgramActivity[]` |

**Action filter values**: the request value names the object and the label, so the same label under two objects ("Created",
"Edited") stays distinct. `MENTORSHIP_ACTIVITY_ACTION_FILTERS` in `packages/shared/src/constants/` holds this table:

| Group | Values (`action=`) | Upstream `type` | Upstream actions (`filters_or`) |
|---|---|---|---|
| Program | `program-created`; `program-edited`, `-approved`, `-rejected`, `-hidden`, `-unhidden`, `-archived` | `mentorship_program` | `created`; the rest `updated` |
| Term | `term-created`; `term-edited`, `-closed`, `-reopened`; `term-deleted` | `mentorship_program_term` | `created`; `updated`; `updated` and `deleted` |
| Mentor or Program Admin | `member-invited`, `-added`; `member-request-approved`, `-request-declined`; `member-removed` | `mentorship_program_member` | `created`; `updated`; `updated` and `deleted` |

Each value's label is the text after the group, as mapping rule 2 words it ("Request approved"). The server keeps the rows of
that type whose label is exactly that label. The hidden self-service labels have no value.

**Validation**: the controller accepts `action` only as one of the values above, and `from` and `to` only as RFC 3339 instants with an offset, a real calendar date
and time, and at most millisecond precision, with `from` no later than `to`. Anything else, or a repeated parameter, is a 400
before any upstream call. Only the normalized values reach query-service.

**Response**: `{ data: MentorshipProgramActivity[], truncated?: true }`, newest first. Errors:

| Upstream response | Route response |
|---|---|
| 400 or 403 | A custom error class, which the controller passes to `next(error)` |
| 503 | `{ error }`, which the tab shows as its unavailable state |

**Member names**: collect the distinct `username` values from member snapshots. Resolve them with
the batch pattern in `FormationService.enrichFormationUserRefs`: `settleInBatches`, with a
deadline, over `lfx.auth-service.user_metadata.read` and its TTL cache. A failed lookup keeps the
username. Actor names are **not** looked up: query-service already returns
`actor_profile.name`.

## Shared types and constants (`packages/shared/src/`)

| Item | File |
|---|---|
| `MentorshipProgramActivity`: `{ id, occurredAt, subject, objectName, action, label, actor: { kind: 'person' \| 'service' \| 'system', displayName, avatarUrl }, changes: FieldChange[] }` | `interfaces/mentorship-activity.interface.ts` |
| `FieldChange`: `{ field, label, kind: 'value' \| 'text' \| 'changed-only' \| 'set', before?, after?, added?, removed? }` | same |
| `MENTORSHIP_ACTIVITY_SYSTEM_ACTOR_REF`, `service:<client>` from #506 | `constants/mentorship-activity.constants.ts` |
| Field labels and the long-text field list | `constants/mentorship-activity.constants.ts` |
| `MENTORSHIP_ACTIVITY_LOG_FLAG` feature flag (`mentorship-activity-log`), default off, gating the tab in the browser only, as `mentorship-enabled` gates the Mentorship sidebar; the routes stay open and the `auditor` check is the authorization boundary | `constants/feature-flags.constants.ts` |
| A new entry `{ value: 'activity', label: 'Activity' }` placed last, after `terms`, with no count | `MENTORSHIP_PROGRAM_DETAIL_TABS` |

## Mapping rules (pure functions in `packages/shared/src/utils/mentorship-activity.utils.ts`)

0. **Entries with no content**: skip any history entry with no `content` before mapping. Per the
   read contract, the endpoint returns only mutations and historical imports. A starting-state
   (`backfill`) or projection-only (`reindex`) event appends no history, so none should arrive.
   The skip is a guard, so the tab never shows an empty "Edited" row or fails on a missing
   `content`. A program with no changes since go-live therefore shows the empty state (spec
   Story 3, scenario 2).
1. **Actor**:

   | Actor | Kind | `displayName` |
   |---|---|---|
   | `actor_ref === MENTORSHIP_ACTIVITY_SYSTEM_ACTOR_REF` | `system` | "System" |
   | any other `service:<client>` | `service` | `<client>` |
   | a person | `person` | `actor_profile.name`, else `actor_profile.username`, else the principal from the ref (clarification Q1) |

2. **Label**: by object type and action. For members, use the status transition table in
   [data-model.md](../data-model.md#how-the-tab-reads-membership-events). For programs:
   - `created` is "Created";
   - a change to `status` is labeled by the new status: published as "Approved", rejected as
     "Rejected", hidden as "Hidden", from hidden to published as "Unhidden", archived as
     "Archived";
   - any other change is "Edited".

   For terms:
   - `created` is "Created";
   - status `open` to `closed` is "Closed", and `closed` to `open` is "Reopened";
   - a change to status `deleted`, or a `deleted` action, is "Deleted";
   - any other change is "Edited".

   An unknown status shows the raw value, never a guessed label.
3. **Changes**: compare `content.before` and `content.after` field by field.
   - `description` is `text`: its full `before` and `after`, converted from the stored HTML to
     plain text. History strings are never rendered as HTML.
   - `code_of_conduct`, `task_templates`, `logo_url` and `project_uid` are `changed-only`.
     The snapshot holds the project's ID, not its name, so a move reads "Project changed".
   - `skills` is `set`, with `added` and `removed`. So is `industry` (label "Technologies"),
     after splitting the stored comma-separated value the way Self Serve already does
     (`splitTechnologies`).
   - `cii_project_id` is `value`, labelled "CII project ID".
   - Every other field is `value`, with `before` and `after` formatted. Dates use the user's
     locale, for example "Applications close: Jan 10 → Jan 24".
4. **Hiding** (spec FR-011): drop a member event only when all of these hold:
   - `member_type` is `mentor`;
   - the label is one of "Asked to join", "Withdrew", "Accepted invitation" or "Declined
     invitation";
   - `actor_ref === 'user:' + username`, taking `username` from `after`, or from `before` for a
     deletion.

   An event whose `username` is null is never hidden.
5. **Member name**: resolve the snapshot `username` to a display name on the server, falling back
   to the username when the lookup fails. A null `username` is an email invitation. It is named
   "Email invitation", with no lookup, because snapshots hold no email address. A deleted email
   invitation (for example one superseded when an admin invites the LF account) is "Removed"
   for "Email invitation".

## Component

- **Location**: `app/modules/mentorship/admin/program-detail/components/activity-tab/` (new),
  modeled on `mentors-tab.component.ts`:
  - `programId` through `input.required`;
  - OnPush;
  - `toObservable` → `switchMap` → `catchError` → `takeUntilDestroyed`;
  - `lfx-*` wrappers only.
- **Rendering**: follows the approved design (2026-12-14). Rows are precomputed in a `computed`
  and grouped under day headers ("Today", "Yesterday", then dates), one card per event:
  `lfx-person-avatar` (initials when there is no photo, a gear for System), the actor, the label
  and the object, and `<time>` with a title: relative today, the clock time on older days. An
  edit's changes sit behind a "Show changes" toggle that starts collapsed. A description change
  shows the before and after text side by side, with "Show full text".
- **Paging**: the tab shows the newest 100 rows, and "Load more" reveals the next 100 from the
  already loaded list. The pattern comes from `org-easycla-activity-log.component.ts`.
- **Filters**: an action select, grouped by object type (program, term, mentor or Program
  Admin) with the labels of mapping rule 2, and a date range ("All time" by default). Each change
  calls the `activity` route again with `action` and `from`/`to` query parameters. The route
  narrows the query-service call by `type`, `filters`/`filters_or` (`action:...`) and
  `date_field=occurred_at` with RFC 3339 bounds from the user's local dates, then keeps only the
  rows with the chosen label. Several labels share one upstream action, so the label filter is
  what makes the result exact: a term deletion arrives as `updated` (status `deleted`), and a
  removed mentor as `updated` or `deleted`.
- **States**: loading, empty ("No activity yet"), no match for the filters (with "Clear
  filters"), unavailable (with a retry), and loaded.
- **Truncated**: query-service returns history oldest first with no sort option, so a read that
  stops at the 50-page cap (5,000 entries) is missing the newest ones. The route then answers
  `truncated: true`, and the tab shows a notice above the list (or in place of "No activity
  matches these filters"): "Only part of this program's history could be loaded. Narrow the date
  range to see recent activity." A narrower range is applied by query-service before paging, so
  the newest entries are always reachable. The cap stays because one program's history is far
  smaller today; reading without a limit would make every filter change unbounded.
- **Feature flag and access**: `program-detail.component` adds the tab only when
  `featureFlagService.getBooleanFlag(MENTORSHIP_ACTIVITY_LOG_FLAG, false)` is true and the `access`
  route returns `canView: true`. The header must accept a tab without `countKey`.
- **Test IDs**: `mentorship-activity-tab-*`.

## Tests (lfx-self-serve suites)

| Suite | Covers |
|---|---|
| `yarn workspace @lfx-one/shared test` | the actor, label, diff and hiding functions, including the email-invite decline and an admin acting on themself; the `text` kind for the description and `project_uid` as `changed-only`; every filter option resolving to its type, label and upstream actions |
| `yarn test:server` | the routes and controller: the auditor check (403 and `canView: false`), paging across `page_token`, reversal, the page cap with `truncated`, upstream 503, name lookup failure keeping the username, a null username named "Email invitation"; the filters narrowing the upstream query, label-exact filtering of a term deletion (`updated`, status `deleted`) and a removed mentor (`updated` or `deleted`), and a 400 for each invalid `action`, `from` or `to` |
| `yarn test:app` | the tab with mocked service: states (including no filter match), the truncated notice with rows and with none, "Load more", changes collapsed by default, the filters calling the service, the flag off hiding the tab; the order assertion in `mentorship.utils.spec.ts` |
| `yarn e2e` | `mentorship-admin-program-activity.spec.ts` and `-robust.spec.ts` with stubbed history, synthetic fixtures only, including an action filter and a date range |
