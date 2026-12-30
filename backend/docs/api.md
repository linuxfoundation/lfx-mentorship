# LFX Mentorship API — Developer Reference

## Status Mapping

Program creation persists the canonical backend status `pending`. The public site
shows published programs only; approvers review a `pending` program in Self Serve.

**Base URL**: `https://lfx-api.<environment>/mentorship/v1` through the Heimdall gateway.
**Content-Type**: `application/json` for all request and response bodies  
**Module**: `github.com/linuxfoundation/lfx-v2-mentorship-service`

Gateway traffic uses Heimdall-signed JWTs and receives object authorization
from the gateway RuleSet/OpenFGA model.

### Gateway route changes

The gateway-authorized API uses canonical resource paths:

- Self-service user and profile mutations use `/me` and `/me/profiles`.
- User application reads use `/me/applications`; a graduate emails their completion letter again with `/me/applications/{id}/completion-letter`.
- An accepted or graduated mentee lists who they may message with `GET /applications/{id}/contacts` and messages them with `POST /applications/{id}/contacts/message`.
- The reviewers of an application read about its applicant with `GET /applications/{id}/mentee-details`.
- Mentor self-service program requests use `/me/program-memberships`.
- Program admins list their programs with `/me/programs`.
- Project admins list a project's programs with `/projects/{project_uid}/programs`, and a foundation's with `include_subprojects=true`.
- Mentors list the programs they mentor with `/me/mentor-programs`.
- Program-admin collection reads use Query Service
  `/query/resources?v=1&type=mentorship_program&filter_grants=direct`.
- Term-scoped routes use `/programs/{programUID}/terms/{termID}`.
- Profile records with duplicate profile types use `/me/profiles/by-id/{id}`.
- Application lifecycle operations are split into dedicated status, withdrawal,
  reapply, note, and evaluation routes.
- Task submission and reviewer operations use dedicated `/submission` and
  `/review` routes.

The legacy ID-addressed identity writes and un-nested term paths are not part of
the gateway contract. Program slugs must first be resolved through
`GET /programs/resolve/{id}` before calling an FGA-checked UID route.

### Authorization roster management

The approver roster has no HTTP API. It is managed only from inside the cluster
with `/app/approver-admin`, shipped in the backend image. Each change is
persisted with its FGA membership marker in one transaction, and the outbox
relay publishes precise membership additions and removals directly to the
platform FGA stream.

- **Declared in Helm values (normal path).** Set `approverTeam.enabled: true`
  and list the LFIDs in `approverTeam.members` in the environment's values file
  in lfx-v2-argocd. A post-install/post-upgrade Job runs
  `approver-admin sync <lfid>...`, adding the missing members and removing any
  not listed, so the values file is the record of who may publish or reject
  programs. Changing the roster is an ArgoCD PR. The Deployment carries a
  `checksum/approver-team` annotation over the list, so a roster-only change
  shows as OutOfSync and the hook runs on the next sync; ArgoCD does not
  count hooks themselves when deciding that. Check the hook Job's result after
  each roster change.
- **One-off.** Run the same binary as a Job built from the backend Deployment,
  which has the image, the Secret and the pod security settings. (The sync Job
  itself is deleted once it succeeds, so it cannot be copied.) The recipe below
  lists the roster; change the `command` for `add`, `remove` or `sync`. A
  finished Job is immutable and `apply` would reuse it, so each run deletes the
  previous one first:

  ```bash
  NS=mentorship-backend
  kubectl -n "$NS" delete job approver-admin --ignore-not-found
  kubectl -n "$NS" get deploy lfx-mentorship-backend -o json | jq '{
    apiVersion: "batch/v1", kind: "Job",
    metadata: {name: "approver-admin", namespace: .metadata.namespace},
    spec: {backoffLimit: 0, ttlSecondsAfterFinished: 3600, template: {spec: {
      restartPolicy: "Never",
      automountServiceAccountToken: false,
      securityContext: .spec.template.spec.securityContext,
      imagePullSecrets: (.spec.template.spec.imagePullSecrets // []),
      containers: [.spec.template.spec.containers[0]
        | {name: "approver-admin", image, imagePullPolicy, securityContext, env, envFrom,
           command: ["/app/approver-admin", "list"]}]}}}}' \
    | kubectl create -f -
  kubectl -n "$NS" wait --for=condition=complete --timeout=120s job/approver-admin
  kubectl -n "$NS" logs job/approver-admin
  ```

  Subcommands: `list`, `add <lfid>...`, `remove <lfid>...`, `sync <lfid>...`.
  Make lasting changes in the values file: a one-off `add` is undone by the next
  sync unless the LFID is also in `approverTeam.members`.

An LFID must already have a Mentorship user: each approver signs in to Self
Serve once first. The command applies every other change, then exits non-zero
naming the LFIDs it could not find. `sync` refuses an empty list.

For local PostgreSQL-backed outbox tests, start `docker compose up -d`, create
an isolated `mentorship_test` database, and run:

```bash
TEST_DATABASE_DSN='postgres://mentorship:mentorship@localhost:5433/mentorship_test?sslmode=disable' make test-integration
```

---

## Table of Contents

1. [Architecture Overview](#1-architecture-overview)
2. [Authentication](#2-authentication)
3. [Common Patterns](#3-common-patterns)
4. [Error Reference](#4-error-reference)
5. [Health Probes](#5-health-probes)
6. [Users](#6-users)
7. [User Profiles](#7-user-profiles)
8. [Programs](#8-programs)
9. [Program Terms](#9-program-terms)
10. [Program Members (Mentors)](#10-program-members-mentors)
11. [Mentor Invite Tokens](#11-mentor-invite-tokens)
12. [Applications](#12-applications)
13. [Tasks](#13-tasks)
14. [Files](#14-files)
15. [Domain State Machines](#15-domain-state-machines)
16. [Business Rule Reference](#16-business-rule-reference)
17. [Frontend Integration Guide](#17-frontend-integration-guide)

---

## 1. Architecture Overview

The service is a single Go HTTP binary backed by a PostgreSQL database.  
It follows a 4-layer architecture:

```
Handler  →  Service  →  Repository  →  PostgreSQL (pgx/v5)
```

- **Handlers** (`internal/handler/`) decode HTTP requests, call one service method, encode the response.
- **Services** (`internal/service/`) enforce business rules, state machines, and guard conditions.
- **Repositories** (`internal/infrastructure/db/`) execute SQL; return typed domain objects.
- **Domain** (`internal/domain/`) defines model structs, repository interfaces, and sentinel errors.

### Entity Relationship (summary)

```
users
  └── user_profiles           (1:many; profile_type = mentor | mentee)

programs
  ├── program_skills           (many:1)
  ├── program_funding_stats    (1:1)
  ├── program_terms            (1:many)
  │     └── applications       (1:many; per term per user)
  │           └── tasks        (1:many; category = prerequisite)
  └── program_members          (1:many; program admins + mentors)

tasks                          (also created directly by program admins:
                                category = non_prerequisite)
```

---

## 2. Authentication

### JWT Bearer Token

Clients send their identity-provider bearer token to the shared gateway. After
authorizing the request, Heimdall forwards a service-audience JWT to this
backend. Backend consumers do not obtain or submit the Heimdall JWT directly.

| Env var | Description |
|---|---|
| `HEIMDALL_JWKS_URL` | Heimdall JWKS endpoint |
| `HEIMDALL_JWT_AUDIENCE` | Expected `aud` claim |
| `HEIMDALL_JWT_ISSUER` | Expected `iss` claim |

The JWT must contain the `principal` claim. The service resolves human
principals to its local user record where workflow behavior needs a local ID.

#### Local Development Bypass

Set `ALLOW_MOCK_LOCAL_PRINCIPAL_BYPASS=true` and
`DISABLED_MOCK_LOCAL_PRINCIPAL=<user-id>` to inject a static principal without a
real JWT. **Never set these in production.**

### Public vs. Authenticated Endpoints

| Symbol | Meaning |
|---|---|
| 🔓 | No JWT required |
| 🔒 | `Authorization: Bearer <token>` required |
| 🪙 | Signed invite token in the path, plus `Authorization: Bearer <token>` for the invited user |

---

## 3. Common Patterns

### Pagination

All list endpoints accept optional query parameters:

| Parameter | Type | Default | Max | Description |
|---|---|---|---|---|
| `limit` | integer | 20 | 100 | Number of items per page |
| `offset` | integer | 0 | — | Zero-based row offset |

All list responses include a `meta` object:

```json
{
  "data": [...],
  "meta": {
    "total": 42,
    "limit": 20,
    "offset": 0
  }
}
```

### PATCH Semantics

All `PATCH` endpoints use **partial update semantics**: only fields present in the request body are updated. Omitted fields retain their current database value. Fields with `null` JSON values explicitly clear the column where the column is nullable.

### Timestamps

All timestamps are ISO-8601 strings with UTC timezone (e.g. `"2026-08-20T10:00:00Z"`).  
Date-only fields use `"YYYY-MM-DD"` format.

### Request Body Limit

All request bodies are capped at **1 MB**.

### Person Pictures

Where a person is listed in a role, their `avatar_url` is the `logo_url` of their profile for that role (mentor or mentee), falling back to `users.avatar_url` when that is null or empty. This covers the mentor and mentee directories and profiles, `GET /v1/summary`, the program catalog, the program mentee list, the application list, and member management. `GET /v1/me` returns the stored `users.avatar_url`, and the mentor candidate search returns the stored `users.avatar_url`, or the auth-service avatar for an account found there.

---

## 4. Error Reference

All errors return a JSON body:

```json
{ "error": "<human-readable message>" }
```

| HTTP Status | Condition |
|---|---|
| `400 Bad Request` | Missing required field, invalid enum value, malformed JSON |
| `401 Unauthorized` | Missing or invalid JWT |
| `403 Forbidden` | Authenticated but not permitted (e.g. wrong actor for task submission) |
| `404 Not Found` | Resource does not exist (or hidden program for non-owner) |
| `409 Conflict` | Duplicate resource, invalid state transition, guard blocked transition, or a concurrent write won |
| `413 Payload Too Large` | Upload over the file class's size cap |
| `415 Unsupported Media Type` | Upload whose bytes are not an allowed type for its file class |
| `416 Range Not Satisfiable` | Download `Range` outside the object |
| `429 Too Many Requests` | A repeat inside an action's cooldown, or an upload past the memory set aside for uploads |
| `422 Unprocessable Entity` | Eligibility or business constraint failure |
| `503 Service Unavailable` | Database unavailable (`/readyz`), or object storage unavailable or not configured (file routes only) |
| `500 Internal Server Error` | Unexpected server fault |

---

## 5. Health Probes

| Method | Path | Auth | Description |
|---|---|---|---|
| `GET` | `/livez` | 🔓 | Liveness — always 200 |
| `GET` | `/healthz` | 🔓 | Alias for livez |
| `GET` | `/readyz` | 🔓 | Readiness — pings DB; 503 if unreachable |

---

## 6. Users

Users represent LFX SSO identities.  

### User Object

```json
{
  "id":          "uuid",
  "email":       "user@example.com",
  "lfid":        "lf-username",
  "name":        "Alice Smith",
  "given_name":  "Alice",
  "family_name": "Smith",
  "avatar_url":  "https://...",
  "created_on":  "2026-01-01T00:00:00Z",
  "updated_on":  "2026-01-01T00:00:00Z"
}
```

All fields except `id`, `created_on`, and `updated_on` are optional.

### Endpoints

#### `GET /v1/users` 🔒

List users with optional search.

**Query parameters**

| Parameter | Description |
|---|---|
| `search` | Case-insensitive substring match on `name`, `email`, or `lfid` |
| `limit` / `offset` | Pagination |

**Response** `200`
```json
{ "data": [<User>, ...], "meta": { "total": 1, "limit": 20, "offset": 0 } }
```

---

#### `GET /v1/users/{id}` 🔒

Get a single user by UUID.

**Response** `200` → `<User>`  
**Errors** `404`

---

#### `POST /v1/users` 🔒

Create a user record. The caller must supply an `id` (UUID from the SSO system).

**Request body**
```json
{
  "id":          "uuid",           // required
  "email":       "user@example.com",
  "lfid":        "lf-username",
  "name":        "Alice Smith",
  "given_name":  "Alice",
  "family_name": "Smith",
  "avatar_url":  "https://..."
}
```

**Response** `201` → `<User>`  
**Errors** `400`, `409` (duplicate id/email/lfid)

---

#### `PATCH /v1/users/{id}` 🔒

Update mutable user fields.

**Request body** (all optional)
```json
{
  "email":       "new@example.com",
  "lfid":        "new-lfid",
  "name":        "New Name",
  "given_name":  "New",
  "family_name": "Name",
  "avatar_url":  "https://..."
}
```

**Response** `200` → `<User>`  
**Errors** `400`, `404`

---

#### `DELETE /v1/users/{id}` 🔒

Hard-delete a user record.

**Response** `204`  
**Errors** `403`, `404`

---

#### `GET /v1/users/{userId}/applications` 🔒

List all applications submitted by a user across all programs.

**Query parameters**

| Parameter | Values | Description |
|---|---|---|
| `status` | `pending\|accepted\|declined\|withdrawn\|graduated\|dropped_out\|removed\|admin_withdrawn` | Filter by status |
| `role` | `mentor\|mentee` | Filter by role |
| `limit` / `offset` | — | Pagination |

**Response** `200`
```json
{ "data": [<Application>, ...], "meta": {...} }
```

---

## 7. User Profiles

User profiles represent a participant's mentorship identity. `profile_type = mentee` or `mentor`.

### UserProfile Object

```json
{
  "id":                  "uuid",
  "user_id":             "uuid",
  "profile_type":        "mentee",
  "slug":                "alice-smith",
  "first_name":          "Alice",
  "last_name":           "Smith",
  "email":               "alice@example.com",
  "phone":               "+1-555-0100",
  "logo_url":            "https://...",
  "introduction":        "I am a software engineer...",
  "terms_and_conditions": true,
  "address": {
    "country": "US",
    "city": "San Francisco",
    "address1": "123 Main St",
    "zipCode": "94105"
  },
  "demographics": {
    "gender": "female",
    "race": "Asian",
    "age": 25
  },
  "socioeconomics": {
    "income": "50000-75000",
    "educationLevel": "bachelor"
  },
  "skill_set": {
    "skills": ["Go", "Python"],
    "improvementSkills": ["Kubernetes"],
    "comments": "Eager to learn cloud-native"
  },
  "profile_links": {
    "linkedinProfileLink": "https://linkedin.com/in/alice",
    "githubProfileLink":   "https://github.com/alice"
  },
  "created_on": "2026-01-01T00:00:00Z",
  "updated_on": "2026-01-01T00:00:00Z"
}
```

The `address`, `demographics`, `socioeconomics`, `skill_set`, and `profile_links` fields are free-form JSON objects stored as JSONB. `skill_set` must be an object or `null`, and `skill_set.skills` and `skill_set.improvementSkills` must each be absent, `null`, or an array of non-empty strings; any other shape is rejected with `400`.

`profile_links.linkedinProfileLink` and `profile_links.githubProfileLink` must each be absent, blank, or a web address: `http` or `https` with a host and no user name, or an address typed without a scheme, such as `github.com/alice`. Anything else is rejected with a `400` that names the field, except a value the profile already holds, so a client can send the stored links back. Profile routes return the links as stored; the public mentee and mentor pages and Mentee details return them as `linkedin_url` and `github_url`, with `https://` added to an address without a scheme, and leave out a stored link that is not a web address.

### Endpoints

#### `GET /v1/user-profiles` 🔒

**Query parameters**

| Parameter | Values | Description |
|---|---|---|
| `user_id` | UUID | Filter to one user's profiles |
| `profile_type` | `mentor\|mentee` | Filter by type |
| `limit` / `offset` | — | Pagination |

**Response** `200`
```json
{ "data": [<UserProfile>, ...], "meta": {...} }
```

---

#### `GET /v1/user-profiles/{id}` 🔒

**Response** `200` → `<UserProfile>`  
**Errors** `404`

---

#### `GET /v1/user-profiles/slug/{slug}` 🔒

Look up a profile by its unique slug.

**Response** `200` → `<UserProfile>`  
**Errors** `404`

---

#### `POST /v1/user-profiles` 🔒

Create a user profile.

**Eligibility gate (mentee only)**: A user may not hold more than one active `mentee` profile. The request is rejected with `422` if the user already has one.

**Request body**
```json
{
  "id":           "uuid",           // required; caller-supplied UUID
  "user_id":      "uuid",           // required
  "profile_type": "mentee",         // required; "mentor" | "mentee"
  "slug":         "alice-smith",
  "first_name":   "Alice",
  "last_name":    "Smith",
  "email":        "alice@example.com",
  "phone":        "+1-555-0100",
  "introduction": "...",          // at most 18,000 characters, also on update
  "terms_and_conditions": true,
  "address":       { ... },
  "skill_set":     { "skills": ["Go"], "improvementSkills": [], "comments": "" },
  "profile_links": { "githubProfileLink": "https://github.com/alice", ... },
  "demographics":  { ... },
  "socioeconomics":{ ... }
}
```

**Response** `201` → `<UserProfile>`  
**Errors** `400`, `409` (duplicate id/slug), `422` (eligibility gate)

---

#### `PATCH /v1/user-profiles/{id}` 🔒

Update mutable profile fields (all optional).

**Response** `200` → `<UserProfile>`  
**Errors** `400`, `404`

---

#### `DELETE /v1/user-profiles/{id}` 🔒

Hard-delete a profile.

**Response** `204`  
**Errors** `404`

---

## 8. Programs

Programs are the top-level entity for a mentorship offering.

### Program Object

```json
{
  "id":                  "uuid",
  "name":                "CNCF Mentorship 2026",
  "slug":                "cncf-mentorship-2026",
  "status":              "published",
  "is_paid":             true,
  "description":         "...",
  "logo_url":            "https://...",
  "website_url":         "https://...",
  "repo_link":           "https://github.com/cncf/mentorship",
  "code_of_conduct":     "https://...",
  "industry":            "Cloud Native",
  "color":               "#0078D7",
  "lfid":                "alice",
  "cii_project_id":      "12345",
  "accept_applications": true,
  "terms_and_conditions": true,
  "discover_sort_rank":  1,
  "accept_mentor_requests": true,
  "mentor_requests_open": true,
  "amount_raised":       50000.00,
  "task_templates": [
    {
      "name": "Contribution PR",
      "description": "Submit a pull request to the project repository",
      "submitFile": null,
      "dueDate": null
    }
  ],
  "created_on": "2026-01-01T00:00:00Z",
  "updated_on": "2026-01-01T00:00:00Z"
}
```

`accept_mentor_requests` is the Program Admin's "Accept mentor requests" setting,
`false` by default. `mentor_requests_open` is derived on read: `true` while the
program is `published`, the setting is on, and the program has an `open` term
whose `end_date_time` is in the future. It is the rule
[`POST /v1/me/program-memberships`](#post-v1meprogram-memberships-) applies, so
requests close by themselves after the last term ends and open again when a new
term is added.

**Status lifecycle**: `pending → published | rejected`;
`published ↔ hidden`; `published | hidden → archived`. See [§15](#15-domain-state-machines).

| Status | Meaning |
|---|---|
| `pending` | Awaiting reviewer decision |
| `published` | Live; accepts applications |
| `hidden` | Soft-hidden; only visible to owner |
| `rejected` | Reviewer declined |
| `archived` | Completed; read-only |

### Program Skill Object

```json
{
  "id":         "uuid",
  "program_id": "uuid",
  "skill":      "Go",
  "created_on": "2026-01-01T00:00:00Z",
  "updated_on": "2026-01-01T00:00:00Z"
}
```

### Program Funding Stats Object

```json
{
  "id":            "uuid",
  "program_id":    "uuid",
  "amount_raised": 50000.00,
  "amount_spent":  0.00,
  "created_on":    "2026-01-01T00:00:00Z",
  "updated_on":    "2026-01-01T00:00:00Z"
}
```

### Program Transaction Object

```json
{
  "id": "txn-1",
  "type": "donation",
  "amount_cents": 5000,
  "date": "2026-01-01T00:00:00Z",
  "category": "Mentorship",
  "recurring": false,
  "initiative_name": "Kubernetes Contributors",
  "donor_name": "Open Source Org",
  "donor_type": "organization",
  "donor_logo_url": "https://example.com/logo.png",
  "donor_username": ""
}
```

### Program Categorized Transactions Object

```json
{
  "individual_transactions": [<ProgramTransaction>, ...],
  "organization_transactions": [<ProgramTransaction>, ...],
  "total_count": 42,
  "limit": 10,
  "offset": 0
}
```

### Program Sponsor Object

```json
{
  "id": "gmc",
  "name": "GMC",
  "logo_url": "https://example.com/logo.png",
  "amount_cents": 250000
}
```

### Endpoints

#### `GET /v1/programs` 🔓

Always returns `published` programs.

**Query parameters**

| Parameter | Values | Description |
|---|---|---|
| `search` | string | Case-insensitive match on program name |
| `mentor_requests_open` | `true` | Only programs a mentor can ask to join now (`mentor_requests_open` is `true`); any other value is ignored |
| `limit` / `offset` | — | Pagination |

**Response** `200`
```json
{ "data": [<Program>, ...], "meta": {...} }
```

---

#### `GET /v1/programs/catalog` 🔓

Paginated public catalog of programs with nested skills, terms, and active mentors in a single response. The existing `GET /v1/programs`, `/skills`, `/terms`, and `/members` endpoints are unchanged.

**Query parameters**

| Parameter | Values | Description |
|---|---|---|
| `search` | string | Case-insensitive match on program name|
| `skill` | string | Case-insensitive exact match on a program skill (`all` is ignored) |
| `status` | `acceptance\|in-progress\|completed` | Public discovery status derived from terms. Omit or `all` for every published program. |
| `sort_by` / `sortBy` | `accepting_first\|completed_first\|name_asc\|name_desc\|updated_oldest\|updated_newest` | Sort order. Defaults to `accepting_first`. |
| `limit` / `offset` | — | Pagination |

Always returns `status = published` programs. Pending, hidden, and other statuses are omitted.

Through the gateway this is the one service-owned collection route: Heimdall authenticates optionally and applies `allow_all`, so the published pin in the service is the only filter.

**Response** `200`
```json
{
  "data": [
    {
      "id": "uuid",
      "name": "Kubernetes Contributors",
      "slug": "kubernetes-contributors",
      "status": "published",
      "is_paid": true,
      "description": "...",
      "logo_url": "https://...",
      "repo_link": "https://github.com/...",
      "created_on": "2026-01-01T00:00:00Z",
      "updated_on": "2026-01-01T00:00:00Z",
      "skills": ["Go", "Kubernetes"],
      "terms": [
        {
          "id": "uuid",
          "program_id": "uuid",
          "name": "Spring 2026",
          "status": "open",
          "start_date_time": "2026-03-02T00:00:00Z",
          "end_date_time": "2026-05-25T00:00:00Z",
          "application_start_date": "2025-11-03T00:00:00Z",
          "application_end_date": "2026-01-15T00:00:00Z",
          "discovery_label": "Apply Now"
        }
      ],
      "mentors": [
        {
          "id": "uuid",
          "user_id": "uuid",
          "name": "Jane Mentor",
          "avatar_url": "https://...",
          "introduction": "I mentor kernel contributors..."
        }
      ]
    }
  ],
  "meta": { "total": 42, "limit": 20, "offset": 0 }
}
```

Nested `terms` omit soft-deleted terms. Nested `mentors` are `member_type = mentor` and `status = approved`, joined to `users` for name and to the mentor `user_profiles` row for `introduction`. `avatar_url` follows [Person Pictures](#person-pictures).

LF project / foundation is not included yet — `programs.lfid` remains the owner username.

---

#### `GET /v1/programs/{id}/catalog` 🔓

Same catalog shape as `GET /v1/programs/catalog` for a single program (UUID or slug). Serves `published` and `pending` programs only; any other status is `404`. A `pending` program follows the FR-009 rule of `GET /v1/programs/{id}`: `404` to anonymous callers, served to approvers previewing it in Self Serve.

**Response** `200` → `<ProgramCatalogItem>`  
**Errors** `404`

---

#### `GET /v1/programs/{id}/mentees` 🔓

Public list of accepted and graduated mentees for a program (UUID or slug). Hidden programs follow the same FR-009 404 rule as `GET /v1/programs/{id}`. Pending, declined, and withdrawn applications are omitted, as are mentorships that ended without graduating (`dropped_out`, `removed`, `admin_withdrawn`).

**Response** `200`
```json
{
  "data": [
    {
      "user_id": "uuid",
      "name": "Alex Mentee",
      "avatar_url": "https://...",
      "introduction": "I contribute to Kubernetes...",
      "status": "accepted",
      "term_id": "uuid",
      "term_name": "Spring 2026"
    }
  ]
}
```

`status` is the application status: `accepted` or `graduated`. Display fields come from `users` and the mentee `user_profiles` row; `avatar_url` follows [Person Pictures](#person-pictures). `term_name` is `program_terms.name`.

**Errors** `404`

---

#### `GET /v1/mentees` 🔓

Paginated public directory of mentees on **published** programs. Includes `accepted` and `graduated` applications only. Pending, declined, and withdrawn applications are omitted, as are mentorships that ended without graduating (`dropped_out`, `removed`, `admin_withdrawn`) and mentees with no enrollment. The list is one row per mentee.

The response `status` is the stored application status — `accepted` or `graduated`. Note the asymmetry with the `status` **query parameter** below, which accepts `active` as a filter alias selecting `accepted` rows; `active` is never returned in a response body.

`GET /v1/user-profiles` and `GET /v1/programs/{id}/mentees` are unchanged.

**Query parameters**

| Parameter | Values | Description |
|---|---|---|
| `search` | string | Case-insensitive match on mentee name |
| `skill` | string | Case-insensitive exact match on a mentee profile skill (`all` is ignored) |
| `status` | `active\|graduated` | `active` selects `accepted` applications. Omit or `all` for every listed mentee. Other values return `400` |
| `limit` / `offset` | — | Pagination |

**Response** `200`
```json
{
  "data": [
    {
      "user_id": "uuid",
      "name": "Alex Mentee",
      "avatar_url": "https://...",
      "introduction": "I contribute to Kubernetes...",
      "skills": ["Go", "Kubernetes"],
      "status": "accepted",
      "joined_at": "2024-01-15T00:00:00Z",
      "program": {
        "id": "uuid",
        "name": "Kubernetes Contributors",
        "slug": "kubernetes-contributors",
        "logo_url": "https://...",
        "project_name": "Kubernetes"
      },
      "mentors": [
        {
          "id": "uuid",
          "user_id": "uuid",
          "name": "Jane Mentor",
          "avatar_url": "https://...",
          "introduction": "I mentor kernel contributors..."
        }
      ]
    }
  ],
  "meta": { "total": 12, "limit": 20, "offset": 0 }
}
```

`meta.total` is the filtered count. Unfiltered header totals live on `GET /v1/mentees/summary`. Email is not included. `program.project_name` is the name of the LF project that owns the program, omitted when the program has none; the mentee and mentor detail `programs` carry it the same way.

---

#### `GET /v1/mentees/summary` 🔓

Unfiltered directory totals for the header (“18 mentees across 7 programs”). Ignores search, skill, and status. Call once; it does not change when the list is filtered.

**Response** `200`
```json
{
  "mentee_count": 18,
  "program_count": 7
}
```

---

#### `GET /v1/mentees/{id}` 🔓

Public mentee profile by **user ID**. Programs, skills, terms, and mentors are loaded in separate queries and returned in one response.

Only mentees in the directory have a profile here: an `accepted` or `graduated` mentee application on a published program, in a term that is not deleted. Applying does not make a mentee public. Program Admins and mentors read an applicant through [`GET /v1/applications/{id}/mentee-details`](#get-v1applicationsidmentee-details-) instead.

**Response** `200` → list item fields plus:
```json
{
  "user_id": "uuid",
  "name": "Alex Mentee",
  "avatar_url": "https://...",
  "introduction": "...",
  "skills": ["Go"],
  "status": "accepted",
  "joined_at": "2024-01-15T00:00:00Z",
  "program": { "id": "uuid", "name": "Kubernetes Contributors", "slug": "kubernetes-contributors", "project_name": "Kubernetes" },
  "mentors": [],
  "github_url": "https://github.com/alex",
  "linkedin_url": "https://linkedin.com/in/alex",
  "programs": [
    {
      "id": "uuid",
      "name": "Kubernetes Contributors",
      "slug": "kubernetes-contributors",
      "description": "...",
      "logo_url": "https://...",
      "project_name": "Kubernetes",
      "status": "accepted",
      "skills": ["Go", "Kubernetes"],
      "terms": [
        {
          "id": "uuid",
          "name": "Spring 2026",
          "start_date_time": "2026-03-02T00:00:00Z",
          "end_date_time": "2026-05-25T00:00:00Z",
          "application_status": "accepted"
        }
      ],
      "mentors": []
    }
  ]
}
```

**Errors** `400` when `{id}` is not a UUID. `404` when the user is not in the Mentees directory.

---

#### `GET /v1/mentors` 🔓

Paginated public directory of **active** mentors on **published** programs. Invited, pending, declined, and withdrawn memberships are omitted, as are mentor-profile-only users with no membership. The list is one row per mentor.

`GET /v1/user-profiles` and `GET /v1/programs/{id}/members` are unchanged.

**Query parameters**

| Parameter | Values | Description |
|---|---|---|
| `search` | string | Case-insensitive match on mentor name |
| `skill` | string | Case-insensitive exact match on a mentor profile skill (`all` is ignored) |
| `limit` / `offset` | — | Pagination |

**Response** `200`
```json
{
  "data": [
    {
      "user_id": "uuid",
      "name": "Jane Mentor",
      "avatar_url": "https://...",
      "introduction": "I mentor kernel contributors...",
      "skills": ["Go", "Kubernetes"],
      "joined_at": "2024-01-15T00:00:00Z"
    }
  ],
  "meta": { "total": 8, "limit": 20, "offset": 0 }
}
```

`meta.total` is the filtered count. Unfiltered header totals live on `GET /v1/mentors/summary`. Email is not included.

---

#### `GET /v1/mentors/summary` 🔓

Unfiltered directory totals for the header (“8 mentors across 7 programs”). Ignores search and skill. Call once; it does not change when the list is filtered.

**Response** `200`
```json
{
  "mentor_count": 8,
  "program_count": 7
}
```

---

#### `GET /v1/mentors/{id}` 🔓

Public mentor profile by **user ID**. Programs, mentees, and profile links are loaded in separate queries and returned in one response.

**Response** `200` → list item fields plus:
```json
{
  "user_id": "uuid",
  "name": "Jane Mentor",
  "avatar_url": "https://...",
  "introduction": "...",
  "skills": ["Go"],
  "joined_at": "2024-01-15T00:00:00Z",
  "github_url": "https://github.com/jane",
  "linkedin_url": "https://linkedin.com/in/jane",
  "stats": { "programs_mentoring": 2, "current_mentees": 3, "mentees_graduated": 1 },
  "programs": [
    {
      "id": "uuid",
      "name": "Kubernetes Contributors",
      "slug": "kubernetes-contributors",
      "description": "...",
      "logo_url": "https://...",
      "project_name": "Kubernetes",
      "skills": ["Go", "Kubernetes"],
      "terms": [
        {
          "id": "uuid",
          "name": "Spring 2026",
          "status": "open",
          "start_date_time": "2026-03-02T00:00:00Z",
          "end_date_time": "2026-05-25T00:00:00Z",
          "application_start_date": "2026-01-15T00:00:00Z",
          "application_end_date": "2026-02-28T00:00:00Z"
        }
      ],
      "mentors": []
    }
  ],
  "current_mentees": [
    {
      "user_id": "uuid",
      "name": "Alex Mentee",
      "introduction": "...",
      "program_name": "Kubernetes Contributors",
      "term_name": "Spring 2026",
      "status": "active"
    }
  ],
  "graduated_mentees": []
}
```

**Errors** `400` when `{id}` is not a UUID. `404` when the user is not an active mentor on a published program.

---

#### `GET /v1/summary` 🔓

Aggregated marketing/landing counts plus a small graduated-mentee preview. All counts are scoped to programs with `status = "published"`.

- `program_count` — number of published programs.
- `accepting_program_count` — subset of published programs with at least one open term whose `application_start_date` ≤ `NOW()` ≤ `application_end_date`.
- `project_count` — distinct LF projects (`lf_project_uid`) that own at least one published program.
- `mentor_count` — distinct users who are an `approved` `mentor` member of any published program.
- `graduated_mentee_count` — distinct users with at least one mentee application in status `graduated` on a non-deleted term of a published program.
- `stipends_paid` — total amount spent by published programs.
- `graduated_mentee_users` — up to four most recently graduated mentees (`name`, `avatar_url`) for the landing hero.

**Response** `200`
```json
{
  "program_count": 18,
  "accepting_program_count": 3,
  "project_count": 5,
  "mentor_count": 7,
  "graduated_mentee_count": 42,
  "stipends_paid": 12500.00,
  "graduated_mentee_users": [
    { "name": "Alex Mentee", "avatar_url": "https://..." },
    { "name": "Sam Graduate", "avatar_url": "https://..." }
  ]
}
```

---

#### `GET /v1/programs/{id}` 🔓

Fetch a program by UUID or slug.

> **FR-009**: Only a `published` program is public. Any other status (`pending`, `hidden`, `rejected`, `archived`) returns `404` to anonymous callers. A signed-in caller has passed Heimdall's `viewer` check on the program — this is how an approver previews a `pending` program in Self Serve — and gets it, as does the owner (`principal.Username` matches `program.lfid`).

**Response** `200` → `<Program>`  
**Errors** `404`

---

#### `GET /v1/programs/{id}/submitter` 🔒

The user who submitted the program (`programs.lfid`), with their name, email and avatar from `users`. The gateway requires program `auditor`, which the program's Program Admins and the approver team hold, so a reviewer can contact the submitter. Users granted `auditor` on the program directly and the project's auditors (project `auditor`, `global_writer` and `global_auditor`) also hold it, so they can read the email too. Mentors do not. `{id}` must be the program UUID. The public program reads never carry the email.

`name` falls back to the given and family names when `users.name` is blank. A submitter with no `users` row returns `lfid` alone; `name`, `email` and `avatar_url` are left out when they have no value.

**Response** `200`
```json
{ "lfid": "janedoe", "name": "Jane Doe", "email": "jane.doe@example.org", "avatar_url": "https://…" }
```
**Errors** `401`, `403`, `404` (program not found, or the program has no submitter LFID)

---

#### `GET /v1/programs/resolve/{id}` 🔓

Resolve a program UUID or slug to the canonical program UUID.

> Only `published` programs resolve, except for the program's LFID owner; everyone else receives `404`.

**Response** `200`
```json
{ "id": "program-uuid" }
```
**Errors** `404`

---

#### `POST /v1/programs` 🔒

Create a program with its first terms, skills, and prerequisites in one transaction. New programs start in `pending` status and the slug is derived from `name`.

The backend reads the project's slug, name, and logo from Project Service by `projectId` and stores them with the program, where they feed its search index snapshot (`project_slug`, `project_name`, `project_logo_url`). It ignores the `projectSlug`, `projectName`, and `projectLogoUrl` the caller sends, except when `FGA_NATS_URL` is unset in local development, where it stores them as sent.

**Request body**
```json
{
  "projectId":        "7cad5a8d-19d0-41a4-81a6-043453daf9ee", // required; Project Service UUID
  "projectSlug":      "cncf",                                 // required only without FGA_NATS_URL
  "projectName":      "Cloud Native Computing Foundation",   // required only without FGA_NATS_URL
  "projectLogoUrl":   "https://...",                          // optional; http(s)
  "name":             "CNCF Mentorship 2026",                 // required; must be unique
  "description":      "...",                                  // at most 18,000 characters
  "repositoryUrl":    "https://github.com/cncf/mentorship",   // absolute http(s) URL
  "websiteUrl":       "https://...",                          // optional; absolute http(s) URL
  "codeOfConductUrl": "https://...",                          // optional; absolute http(s) URL
  "industry":         "Cloud Native",                         // optional
  "ciiProjectId":     "12345",
  "skills":           ["Go"],                                 // required; at least one
  "terms": [                                                  // required; 1–4 terms
    { "name": "Spring 2026", "startDate": "2026-03-01", "endDate": "2026-05-31",
      "applicationStartDate": "2026-01-15", "applicationEndDate": "2026-02-15" }
  ],
  "prerequisites": [
    { "name": "Contribution PR", "description": "...", "required": true, "requireFile": false, "dueDate": null }
  ],
  "termsAccepted":    true,                                   // required; must be true
  "acceptMentorRequests": false,                              // optional; "Accept mentor requests", default false
  "isPaid":           true                                    // required; "This program pays a stipend", true or false
}
```

**Response** `201` → `<Program>`  
**Errors** `400` (including a missing or `null` `isPaid`, a `projectId` with no Project Service project, two required prerequisites with the same name ignoring case, or a link that is not an absolute `http(s)` URL, such as `github.com/org/repo` without `https://`; the message names the field, for example `repositoryUrl must be an absolute http(s) URL`), `409` (duplicate name or slug), `503` (Project Service unavailable)

---

#### `PATCH /v1/programs/{id}` 🔒

Update program fields. Status cannot be changed here: a body with `status` returns
`400`; use [`POST /v1/programs/{id}/decision`](#post-v1programsiddecision-),
[`POST /v1/programs/{id}/hide`](#post-v1programsidhide-) and
[`POST /v1/programs/{id}/unhide`](#post-v1programsidunhide-).

**Request body** (all optional)
```json
{
  "name":        "Updated Name",
  "description": "Updated description", // at most 18,000 characters
  "repo_link":   "https://...",
  "lfid":        "alice", // the program's creator: set while empty; once set, the same LFID in any case is kept and another is a 400
  "skills":      ["Go", "Kubernetes"],
  "accept_mentor_requests": true, // the "Accept mentor requests" setting
  "is_paid":     true, // "This program pays a stipend"; omitted keeps the saved answer
  "terms": [
    {
      "id":                     "b3c1...",
      "name":                   "Fall 2026",
      "application_start_date": "2026-07-01T00:00:00Z",
      "application_end_date":   "2026-07-31T00:00:00Z",
      "start_date_time":        "2026-09-01T00:00:00Z",
      "end_date_time":          "2026-11-30T00:00:00Z"
    },
    { "name": "Spring 2027", "application_start_date": "...", "application_end_date": "...", "start_date_time": "...", "end_date_time": "..." }
  ],
  "project_uid":      "7cad5a8d-19d0-41a4-81a6-043453daf9ee",
  "project_slug":     "new-project",
  "project_name":     "New Project",
  "project_logo_url": "https://...",
  "task_templates": [...]
}
```

The `project_*` fields move the program to another LF project. When any is
present, `project_uid` (a Project Service UUID) is required, and, as on create,
the backend reads the new project's slug, name, and logo from Project Service and
ignores the `project_slug`, `project_name`, and `project_logo_url` sent. When
`FGA_NATS_URL` is unset in local development it stores them as sent instead:
`project_slug` and `project_name` are then required, and an omitted or blank
`project_logo_url` clears the logo. Omit all four to leave the project unchanged.
Moving a program changes who can manage it, since access is inherited from the
project.

`skills` replaces the program's full skill set: skills not in the list are removed
and new ones are added. Entries are trimmed and de-duplicated case-insensitively; at
least one is required. Omit `skills` to leave them unchanged. The `<Program>`
response does not include skills; read them from
[`GET /v1/programs/{id}/skills`](#get-v1programsidskills-). The program's search
index snapshot is refreshed with the new skills in the same transaction.

`terms` is the program's full set of open terms, applied in the same transaction:
an entry with an `id` updates that open term's name and four dates, an entry
without one creates a new `open` term, and any open term not listed is deleted.
Closed terms are never listed and are left unchanged. Every entry needs a name and
all four dates, with the application window ending after it starts and before the
term starts; 1 to 4 entries are allowed. Term status is not changed here; use the
term close and reopen routes. Omit `terms` to leave them unchanged. The
`<Program>` response does not include terms; read them from
[`GET /v1/programs/{id}/terms`](#get-v1programsidterms-).

`task_templates` replaces the program's prerequisite templates, the list each new
mentee application clones into `prerequisite` tasks. Each entry is
`{name, description, submitFile, dueDate, custom}`: `name` is required and trimmed,
`submitFile` is `"required"` or blank, and `dueDate` is a `YYYY-MM-DD` date or blank.
Blank values are stored as `null`. Names must be unique, ignoring case. An entry that
leaves out `custom` keeps the flag of the current template with the same name (ignoring
case), or `false` for a new one. Omit `task_templates` to leave them unchanged.

The edit also reaches the prerequisite tasks of the program's pending mentee
applications, in the same transaction. Templates and tasks are matched by name
(ignoring case), and only what the edit changed is applied: a removed template deletes
its tasks, an edited template rewrites them, and an added template becomes an
`incomplete` task on every pending application without one of that name. A `submitted`
or `complete` task is never changed, and neither is a task a mentor, program admin, or
service created for one applicant; only tasks cloned from the templates are, and a task of
the same name already present, however it was created, keeps an added template from
adding another. A removed template keeps any task the mentee has uploaded a
file for; an edited template still updates it. Renaming a template
removes the old name and adds the new one. If another save changed the templates after
this request read them, the update fails with `409`. Saving unchanged
templates changes no task, so a task a reviewer deleted is not added back. Program
admins are emailed for each application a removal left with every prerequisite task
done, or with none left, as they are when its last task is submitted. Accepted, declined, and withdrawn
applications keep their tasks.

**Response** `200` → `<Program>`  
**Errors** `400` (including an `id` that is not an open term of the program, a
`project_uid` with no Project Service project, two `task_templates` with the same name
ignoring case, an `lfid` other than the one already set, or a `repo_link`, `website_url`
or `code_of_conduct` that is not blank and not an absolute `http(s)` URL; the message
names the field), `404`, `409` (removing an
open term that has applications, or `task_templates` changed by another save after this
request read them), `503` (Project Service unavailable)

---

#### `POST /v1/programs/{id}/decision` 🔒

Publish or reject a `pending` program. Approver team only.

**Request body**
```json
{ "status": "published" }
```

`status` is required and must be `published` or `rejected`.

**Response** `200` → `<Program>`  
**Guard** (publishing only): a linked LF project, `description`, `repo_link` and
`logo_url` are non-empty; at least 1 skill tag; at least 1 open term. Rejecting has
no guard. `rejected` is final: no transition leaves it.

**Errors** `400` (missing or other `status`), `404`, `409` (program is not `pending`, or
the publication guard blocked)

---

#### `POST /v1/programs/{id}/hide` 🔒

Take a `published` program out of public view (`→ hidden`). No request body.
Program admins only (`writer` on the program).

**Guard**: the program has no pending, accepted, or graduated applications.

**Response** `200` → `<Program>`  
**Errors** `401`, `404`, `409` (program is not `published`, or it has active applications)

---

#### `POST /v1/programs/{id}/unhide` 🔒

Make a `hidden` program public again (`→ published`). No request body. Program
admins only (`writer` on the program). Only a `hidden` program can be unhidden: an
`archived` program stays archived, and a `pending` program is published only
through [`POST /v1/programs/{id}/decision`](#post-v1programsiddecision-).

**Response** `200` → `<Program>`  
**Errors** `401`, `404`, `409` (program is not `hidden`)

---

#### `DELETE /v1/programs/{id}` 🔒

Hard-delete a program and all child records.

**Response** `204`  
**Errors** `404`

---

#### `GET /v1/programs/{id}/skills` 🔓

**Response** `200`
```json
{ "data": [<ProgramSkill>, ...] }
```

---

#### `POST /v1/programs/{id}/skills` 🔒

Add a skill tag to a program.

**Request body**
```json
{ "skill": "Kubernetes" }
```

**Response** `201` → `<ProgramSkill>`  
**Errors** `400`, `409` (duplicate skill)

---

#### `DELETE /v1/programs/{id}/skills/{skillId}` 🔒

Remove a skill tag.

**Response** `204`  
**Errors** `404`

---

#### `GET /v1/programs/{id}/funding-stats` 🔓

**Response** `200` → `<ProgramFundingStats>`  
**Errors** `404`

---

#### `GET /v1/funding-stats/total` 🔓

Returns the total amount raised and spent across published programs.

**Response** `200`

```json
{
  "amount_raised": 500.00,
  "amount_spent": 165.50
}
```

**Errors** `500`

---

#### `GET /v1/programs/{id}/transactions` 🔓

Returns categorized donation transactions for a mentorship program by proxying the Crowdfunding category-transactions contract.

`{id}` accepts either program UUID or slug.

**Query parameters**

| Parameter | Values | Description |
|---|---|---|
| `categoryType` | string | Donation category filter (default: `mentorship`) |
| `subscriptionOnly` | `true\|false` | When `true`, include recurring-only transactions |
| `aggregate` | `true\|1\|yes\|aggregate` | When present/truthy, pages through all transactions and returns totals across the full dataset; otherwise only the first upstream page is aggregated |
| `aggregate` | `true\|1\|yes\|aggregate` | When present/truthy, pages through all transactions (`limit=2000`) and returns sponsors aggregated by organization plus one combined `Individual donors` row |
| `limit` / `offset` | — | Pagination (default `limit=10`, `offset=0`, max `limit=100`) |

**Response** `200` → `<ProgramCategorizedTransactions>`

**Errors**

- `400` invalid pagination parameters
- `404` program not found, or Crowdfunding has no initiative for it
- `503` upstream unavailable (Crowdfunding client not configured or upstream failure)

---

#### `GET /v1/programs/{id}/sponsors` 🔓

Returns sponsor cards aggregated in the mentorship backend from crowdfunding transactions.

`{id}` accepts either program UUID or slug.

**Query parameters**

| Parameter | Values | Description |
|---|---|---|
| `categoryType` | string | Donation category filter (default: `mentorship`) |
| `subscriptionOnly` | `true\|false` | When `true`, include recurring-only transactions |

**Response** `200`

```json
{ "data": [<ProgramSponsor>, ...], "crowdfunding_initiative": true }
```

`crowdfunding_initiative` is `false` when Crowdfunding has no initiative for the program yet; `data` is then empty and the program cannot take donations.

**Errors**

- `404` program not found
- `503` upstream unavailable (Crowdfunding client not configured or upstream failure)

---

## 9. Program Terms

A term is a time-bounded run of a program. Programs may have at most **4 open terms** simultaneously.

### ProgramTerm Object

```json
{
  "id":                    "uuid",
  "program_id":            "uuid",
  "name":                  "Spring 2026",
  "status":                "open",
  "start_date_time":       "2026-03-01T00:00:00Z",
  "end_date_time":         "2026-06-30T23:59:59Z",
  "application_start_date": "2026-01-15T00:00:00Z",
  "application_end_date":   "2026-02-15T23:59:59Z",
  "discovery_label":       "Apply Now",
  "created_on":            "2026-01-01T00:00:00Z",
  "updated_on":            "2026-01-01T00:00:00Z"
}
```

The `discovery_label` field is **computed on read** and not stored in the database:

| Condition | Label |
|---|---|
| `status != "open"` | `"Completed"` |
| `status == "open"` and no application dates set | `"In Progress"` |
| `status == "open"` and `now < application_start_date` | `"Coming Soon"` |
| `status == "open"` and `now` within window | `"Apply Now"` |
| `status == "open"` and `now > application_end_date` | `"In Progress"` |

**Status lifecycle**: `open ↔ closed | deleted`

### Endpoints

#### `GET /v1/programs/{id}/terms` 🔓

**Query parameters**

| Parameter | Values | Description |
|---|---|---|
| `status` | `open\|closed` | Filter by status; any other value returns `400`. Deleted terms are never listed |
| `limit` / `offset` | — | Pagination |

**Response** `200`
```json
{ "data": [<ProgramTermWithLabel>, ...], "meta": {...} }
```

---

#### `GET /v1/program-terms/{id}` 🔓

**Response** `200` → `<ProgramTermWithLabel>`  
**Errors** `404`

---

#### `POST /v1/programs/{id}/terms` 🔒

Create a term under a program. Defaults to `status = "open"`.

**Request body**
```json
{
  "name":                  "Spring 2026",    // required
  "status":                "open",
  "start_date_time":       "2026-03-01T00:00:00Z",
  "end_date_time":         "2026-06-30T23:59:59Z",
  "application_start_date": "2026-01-15T00:00:00Z",
  "application_end_date":   "2026-02-15T23:59:59Z"
}
```

**Guard**: Creating an `open` term fails with `409` if the program already has 4 open terms.

**Response** `201` → `<ProgramTerm>`  
**Errors** `400`, `409` (open-term cap exceeded)

---

#### `PATCH /v1/program-terms/{id}` 🔒

Update term fields and/or status.

**Request body** (all optional)
```json
{
  "name":                  "Spring 2026 Updated",
  "status":                "closed",
  "start_date_time":       "2026-03-01T00:00:00Z",
  "end_date_time":         "2026-06-30T23:59:59Z",
  "application_start_date": "2026-01-15T00:00:00Z",
  "application_end_date":   "2026-02-15T23:59:59Z"
}
```

**Status transition guards**:

| Transition | Guard condition |
|---|---|
| `closed → open` (reopen) | `end_date_time` must still be in the future; open-term cap must not be reached |
| `open → closed` | No application on this term has `status = "accepted"` |

**Response** `200` → `<ProgramTerm>`  
**Errors** `400`, `404`, `409`

---

#### `DELETE /v1/program-terms/{id}` 🔒

Soft-delete a term by setting its `status = "deleted"`.

**Response** `204`  
**Errors** `404`

---

## 10. Program Members (Mentors)

Tracks the relationship between a user and a program as either `program_admin` or `mentor`.

### ProgramMember Object

```json
{
  "id":          "uuid",
  "program_id":  "uuid",
  "user_id":     "uuid",
  "member_type": "mentor",
  "status":      "invited",
  "email":       "mentor@example.com",
  "created_on":  "2026-01-01T00:00:00Z",
  "updated_on":  "2026-01-01T00:00:00Z"
}
```

**`member_type` values**: `program_admin`, `mentor`

**`status` values**: `invited`, `requested`, `pending`, `approved`, `declined`, `withdrawn`

| Status | Meaning |
|---|---|
| `invited` | Program Admin sent an invitation; awaiting mentor response |
| `requested` | Mentor self-requested participation; awaiting program_admin approval |
| `pending` | Manual hold set by program_admin |
| `approved` | Member is confirmed and participating |
| `declined` | Invitation or request was declined |
| `withdrawn` | Removed from the program, or the mentor withdrew their own request |

### Endpoints

#### `GET /v1/programs/{id}/members` 🔓

Public roster. Returns `approved` members only, with `email` omitted from every row.
`{id}` may be a UUID or a slug. A hidden program returns `404`, matching
`GET /v1/programs/{id}`. The owner exception described under FR-009 does not
apply on this route yet — see the note there.

There is no `status` filter: the status is pinned to `approved` so an anonymous
caller cannot widen the roster to `invited`, `requested`, `pending`, `declined`,
or `withdrawn` members.

**Query parameters**

| Parameter | Values | Description |
|---|---|---|
| `member_type` | `program_admin\|mentor` | Filter by type |
| `limit` / `offset` | — | Pagination |

**Response** `200`
```json
{ "data": [<ProgramMember>, ...], "meta": {...} }
```

**Errors** `404`

---

#### `POST /v1/programs/{id}/members` 🔒

Add a member to a program. The caller must be an active Program Admin of the
program (`403` otherwise). The server sets the new row's status, so a `status`
in the body is a `400`: a mentor is always invited and accepts for themselves.

**Invitation flow** (`member_type = "mentor"`):
- Record is created with `status = "invited"`.
- A signed invite token is generated and dispatched via `NotifyMentorInvited`.
- If the user already has a mentor row on the program that is `invited`,
  `declined` or `withdrawn`, that row is set back to `invited` and the invite
  email is sent again; no new row is created. This is how an invite is resent,
  and how a declined or revoked mentor is invited again.

**Email invitation flow** (`member_type = "mentor"`, only `email` set, no LF account uses it):
- Record is created with `status = "invited"`, the trimmed `email` and **no
  `user_id`** (`""` in responses). The email goes to that address through
  `NotifyMentorInvitedByEmail` (`mentor_invited_no_account`): create an LF
  account with this address, create a mentor profile, then answer the invitation.
- Its token names the member row instead of a user (see
  [Mentor Invite Tokens](#11-mentor-invite-tokens)); accepting it after signing
  up sets `user_id` to the caller.
- Inviting the same address again (compared without case) resends the email and
  reopens a `declined` invitation; no new row is created.
- Once the address belongs to an LF account, inviting it invites that account as
  above and deletes the program's email invitation for the address.
- Such a row is only ever `invited` or `declined` (a database check enforces it),
  so it has no OpenFGA relation and is not indexed.

A mentor asking to join a program does so through
`POST /v1/me/program-memberships`, not this route.

**Program Admin flow** (`member_type = "program_admin"`):
- Record is created with `status = "approved"`.

**Request body** (identify the person with exactly one of `user_id`, `lfid` or, when neither is set, `email`; sending `user_id` and `lfid` together is a `400`)
```json
{
  "lfid":        "alice",      // or "user_id": "uuid", or only "email"; surrounding whitespace is trimmed
  "member_type": "mentor",     // required; "program_admin" | "mentor"
  "email":       "mentor@example.com"
}
```

Anyone with an LF account can be invited, whether or not they have used
Mentorship, and a mentor can also be invited by an email no LF account uses yet
(above). An `email` is resolved to its LF account through auth-service,
matching the account's primary or linked verified emails. An `lfid` must match the LF
username exactly, including case. A person who already has a Mentorship user is
invited as that user and the invite email goes to their stored email, without
calling auth-service; only a user with no stored email, or a blank one, gets the account's
primary email filled in from auth-service. Otherwise a user is created from
auth-service (LFID, name, avatar and primary email), the invite email goes to
that primary email, and their first sign-in updates that same row.

**Response** `201` → `<ProgramMember>` (the existing row when a mentor is invited again)  
**Errors** `400` (including a `status` in the body), `403` (the caller is not an active Program Admin of the program), `404` (program not found), `409` (the user already has a row of this `member_type` on the program that cannot be invited again: any program admin row, or a mentor row that is `approved`, `requested` or `pending`), `422` (no LF account has that `lfid`, or that `email` for a `program_admin`, or another Mentorship user already holds the account's primary email), `503` (auth-service is unreachable when it is needed)

---

#### `GET /v1/programs/{id}/mentor-candidates?search=` 🔒

Typeahead for the invite dialog; requires program `writer`, and the program must
be published. `search` must be at least 2 characters. A whole email is resolved
only through auth-service and returns at most the one LF account that owns it,
because Mentorship users can edit their stored email. Any other `search` returns
up to 10 Mentorship users matching part of a name or an LFID prefix; when none
is an exact LFID match and `search` is an LFID, the matching LF account from
auth-service is listed first. If auth-service fails for a non-email `search`,
the local matches are still returned, or `503` when there are none. Emails are never returned.

**Response** `200`
```json
{ "data": [ { "lfid": "alice", "name": "Alice Example", "avatar_url": "https://…" } ] }
```
**Errors** `400` (search too short, or the program is not published), `401`, `403`, `404` (program not found), `503` (auth-service is unreachable for an email `search`, or for an LFID `search` with no local matches)

---

#### `PATCH /v1/programs/{id}/members/{memberId}` 🔒

Update a member's status or email.

**Request body**
```json
{
  "status": "approved",
  "email":  "new@example.com"
}
```

When this endpoint moves a mentor's request to `approved` (`requested → approved`), `NotifyMentorApproved` is triggered. When it moves a mentor's request to `declined` (`requested → declined`), `NotifyMentorDeclined` is triggered. Revoking an invite (`invited → declined`) sends no email.

A mentor's request belongs to the mentor: only they can create it or withdraw
it, through the [mentor self-service](#mentor-self-service) routes. A program
admin approves a request (`approved`), declines it (`declined`), or deletes it.
This endpoint therefore refuses `requested`/`pending` → `withdrawn` and
`withdrawn` → `requested` with `409`.

An invitation belongs to its invitee: only they accept it, through the accept
routes. A program admin can only revoke it (`invited → declined`), so any other
status for an `invited` row is `409`.

An email invitation (a mentor row with no `user_id`) is revoked the same way.
Its `email` cannot be changed either (`409`), alone or with `status`: the signed
link was sent to that address and accept checks ownership of it. To invite
another address, revoke the invitation and invite the new one.

**Response** `200` → `<ProgramMember>`  
**Errors** `400`, `403`, `404`, `409` (transition not allowed)

---

#### `DELETE /v1/programs/{id}/members/{memberId}` 🔒

Deletes the member row, in any status, and returns `204`. Removing an active
member also removes their OpenFGA relation. Deleting an invited, declined or
withdrawn mentor frees the user to be invited again. To remove an active mentor
but keep the record, `PATCH` the status to `withdrawn` instead.

**Response** `204`  
**Errors** `403`, `404`

---

### Program admin self-service

#### AdministeredProgram Object

One row of the caller's programs list. `stats` counts the whole program and
matches `GET /v1/programs/{id}/header`.

```json
{
  "id":           "uuid",
  "slug":         "gridflow",
  "name":         "GridFlow: Time-Series Ingestion Pipeline",
  "project_uid":  "uuid",
  "project_name": "LF Energy",
  "logo_url":     "https://...",
  "status":       "published",
  "admin_status": "accepting",
  "stats":        { "mentors": 2, "mentees": 3, "graduated": 6 },
  "created_on":   "2026-01-01T00:00:00Z",
  "updated_on":   "2026-01-01T00:00:00Z"
}
```

`admin_status` groups `status` with the program's terms, ignoring deleted
terms:

| `admin_status` | When |
|---|---|
| `pending_review` | `status` is `pending` |
| `completed` | `status` is `published`, the program has a closed term, and no term is open |
| `accepting` | `status` is `published` and an open term is inside its application window |
| `in_progress` | `status` is `published`, no open term is taking applications, and an open term is inside its term window |
| `upcoming` | `status` is `published`, no open term is taking applications or running, and either an open term's application window has not opened yet or the program has no terms |
| `in_progress` | `status` is `published` and none of the above matches: an open term whose applications have closed but which has not started, which has ended without being closed, or which has no dates. The public catalog labels these terms "In Progress" too |
| `rejected` | `status` is `rejected` |
| `hidden` | `status` is `archived` or `hidden` |

The rows for a published program are checked in order, and the first match
wins. A program with one term taking applications and another already running
is `accepting`. The application window opens at 00:00 UTC on its start date and
closes at 12:00 UTC the day after its end date, as it does for applying. The term window compares
`start_date_time` and `end_date_time` with the current time.

#### `GET /v1/me/programs` 🔒

Lists the programs the caller is an active `program_admin` of, ordered by
`admin_status` (`accepting`, `in_progress`, `upcoming`, `pending_review`,
`completed`, `hidden`, then `rejected`), then by name. The user is always the principal. The gateway requires only a signed-in user
(`oidc`); see the [route matrix](../../docs/rewrite/06-route-matrix.md) for why
this is not yet a Query Service collection.

**Query parameters**

| Parameter | Values | Description |
|---|---|---|
| `search` | — | Case-insensitive match on program or project name |
| `status` | `accepting\|in_progress\|upcoming\|pending_review\|completed\|rejected\|hidden` | Filter by `admin_status` |
| `limit` / `offset` | — | Pagination (default 20, max 100) |

**Response** `200`
```json
{ "data": [<AdministeredProgram>, ...], "meta": {...} }
```

**Errors** `400` (unknown `status`, non-integer `limit`/`offset`), `401` (no principal, or a machine-to-machine client)

#### `GET /v1/projects/{project_uid}/programs` 🔒

Lists every program of the project, in any status, for the Project lens in
Self Serve. It takes the same query parameters, returns the same
`AdministeredProgram` rows, and uses the same order as
[`GET /v1/me/programs`](#get-v1meprograms-), but it does not depend on who
administers a program. The gateway checks `mentorship_program_creator` on
`project:{project_uid}`, which is project `writer_guard` or the project's
`mentorship_program_admin`: exactly the users who hold `writer` on every
program of the project through the project.

With `include_subprojects=true` the list also covers the programs of every
project below `project_uid` in Project Service's hierarchy, at any depth, so a
foundation lists all its sub-projects' programs. Each row's `project_uid` and
`project_name` say which project it belongs to. Project Service only answers
each project's parent, so the API asks it about the projects that have
programs and walks up, one request per level of nesting.

The gateway checks only `project_uid`, and that check does not cover the
sub-projects: a foundation writer holds `writer` on every sub-project through
`writer from parent`, but the foundation's `mentorship_program_admin` does not
pass down. So the API keeps only the sub-projects on which the caller has
`mentorship_program_creator`, asking fga-sync about all of them in one
request before the list is paged. A foundation writer sees every sub-project's
programs; a foundation program admin sees the foundation's own programs and
those of the sub-projects they administer.

**Query parameters** as for `GET /v1/me/programs`, plus:

| Parameter | Values | Description |
|---|---|---|
| `include_subprojects` | `true\|false` | Also list the programs of every project below `project_uid` (default `false`) |

**Errors** `400` (`project_uid` not a UUID, unknown `status`, `include_subprojects` other than `true` or `false`, non-integer `limit`/`offset`), `401` (no principal, or with `include_subprojects=true` no username to check), `403` at the gateway (no access to the project), `503` (with `include_subprojects=true`, Project Service or fga-sync did not answer)

---

### Mentor programs

#### MentoredProgram Object

One row of the caller's mentor programs list. `project_name` and `logo_url`
are omitted when absent.

```json
{
  "id":           "uuid",
  "slug":         "example-program",
  "name":         "Example Program",
  "project_name": "Example Project",
  "logo_url":     "https://...",
  "status":       "accepting",
  "stats":        { "mentees": 3, "applicants": 12, "tasks_to_review": 2 }
}
```

`status` is the [`admin_status`](#administeredprogram-object) of a published
program: `accepting`, `in_progress`, `upcoming`, or `completed`, with the same
rule.

`stats` counts the program's `open` terms only; closed and deleted terms are
not counted, so a `completed` program has zero `stats`:

- `applicants`: mentee applications, one per user per term (a withdrawn application kept beside its reapplication is not counted twice)
- `mentees`: mentee applications whose status is `accepted` or `graduated`. Matches `mentees` in `GET /v1/programs/{id}/management-summary`.
- `tasks_to_review`: `submitted` tasks of `accepted` mentees. A graduated mentee's leftover submission and a mentor-role application's tasks are not counted.

#### `GET /v1/me/mentor-programs` 🔒

Lists the `published` programs the caller is an `approved` mentor of, ordered by
`status` (`accepting`, `in_progress`, `upcoming`, then `completed`), then by name. The user
is always the principal. The gateway requires only a signed-in user (`oidc`);
see the [route matrix](../../docs/rewrite/06-route-matrix.md) for why this is
not a Query Service collection. A caller who mentors no programs gets `200`
with an empty `data` array.

**Query parameters**

| Parameter | Values | Description |
|---|---|---|
| `limit` | `0`–`100` | Page size; omitted or `0` means the default of 20 |
| `offset` | `0` or more | Rows to skip |

**Response** `200`
```json
{ "data": [<MentoredProgram>, ...], "meta": {...} }
```

**Errors** `400` (non-integer `limit`/`offset`, `limit` negative or above 100, negative `offset`), `401` (no principal, or a machine-to-machine client)

---

### Mentor self-service

These routes let a signed-in user ask to mentor a program and track or withdraw
that request. The gateway requires only a signed-in user (`oidc`), with no
OpenFGA program relation: the caller usually has no role on the program yet.
The service scopes every read and write to the caller, taking the user from the
principal and never from the request.

#### ProgramMembership Object

The caller's view of one of their own `program_members` rows. `email` is omitted.

```json
{
  "id":           "uuid",
  "program_id":   "uuid",
  "program_name": "Example Program",
  "member_type":  "mentor",
  "status":       "requested",
  "created_on":   "2026-01-01T00:00:00Z",
  "updated_on":   "2026-01-01T00:00:00Z"
}
```

#### `GET /v1/me/program-memberships` 🔒

Lists the caller's program memberships in any status, newest first.

**Query parameters**

| Parameter | Values | Description |
|---|---|---|
| `member_type` | `program_admin\|mentor` | Filter by type |
| `limit` / `offset` | — | Pagination |

**Response** `200`
```json
{ "data": [<ProgramMembership>, ...], "meta": {...} }
```

**Errors** `400` (unknown `member_type`), `401`

---

#### `POST /v1/me/program-memberships` 🔒

Requests to mentor a program. Creates a `mentor` row for the caller with
`status = "requested"`. If the caller already has a `withdrawn` mentor row for
the program, that row is reset to `requested` instead. No invite email is sent.
Both are refused unless the program's `mentor_requests_open` is `true`. Invitations
by a Program Admin, and approving or declining a request already waiting, do not
depend on it.

**Request body**
```json
{ "program_id": "uuid" }
```

**Response** `201` → `<ProgramMember>`

**Errors**

| Status | When |
|---|---|
| `400` | `program_id` is not a UUID, or the program is `pending` |
| `401` | No signed-in user |
| `404` | The program does not exist, or is not visible to every signed-in user (`rejected`, `archived`, `hidden`) |
| `409` | The caller already has a mentor row in `invited`, `requested`, `pending`, `approved`, or `declined`, or the row changed concurrently |
| `422` | The program is not accepting mentor requests: `accept_mentor_requests` is off, or it has no term that has not ended. Message: `eligibility criteria not met: this program is not accepting mentor requests` |

---

#### `POST /v1/me/program-memberships/{id}/withdraw` 🔒

Withdraws the caller's own mentor request, moving it from `requested` or
`pending` to `withdrawn`.

**Response** `204`

**Errors**

| Status | When |
|---|---|
| `401` | No signed-in user |
| `404` | No mentor row with this ID belongs to the caller. Rows owned by other users return `404`, not `403`, so IDs cannot be probed. |
| `409` | The row is in any status other than `requested` or `pending`, including when it changed concurrently |

---

#### `POST /v1/me/program-memberships/{id}/accept` 🔒

Accepts an invitation to mentor a program, moving the caller's own mentor row
from `invited` to `approved`, and emails the program's active Program Admins
(`NotifyAdminMentorAccepted`). It answers the same invitation as
`POST /v1/mentor-invites/{token}/accept`, by membership ID instead of the
emailed token, so a signed-in mentor can answer from LFX Self Serve.

**Response** `204`

**Errors**

| Status | When |
|---|---|
| `401` | No signed-in user |
| `404` | No mentor row with this ID belongs to the caller. Rows owned by other users return `404`, not `403`, so IDs cannot be probed. |
| `409` | The row is in any status other than `invited`, including when it changed concurrently |

---

#### `POST /v1/me/program-memberships/{id}/decline` 🔒

Declines an invitation to mentor a program, moving the caller's own mentor row
from `invited` to `declined`, and emails the program's active Program Admins
(`NotifyAdminMentorDeclined`). The by-ID counterpart of
`POST /v1/mentor-invites/{token}/decline`.

**Response** `204`

**Errors** as for accept

---

## 11. Mentor Invite Tokens

These endpoints are called by the LFX Self Serve page that the invite email links to (`/mentorship/mentor/invites?token=…`). Each needs the signed token **and** the invitee's JWT. A user token says which program and user it was issued for, and the caller must be that user. An email invitation's token names its member row instead, and the invited address must be a verified email of the caller's LF account: auth-service's `email_to_username` must resolve it to the caller's LFID (compared without case).

### Token Format

`base64url(JSON {program_id, user_id}) + "." + base64url(HMAC-SHA256 signature)`, or `{program_id, member_id}` for an email invitation; exactly one of `user_id` and `member_id` is set. The signing secret is set via the `MENTOR_INVITE_SECRET` environment variable. Tokens do not expire and are not stored: one works until its member row leaves `invited`, and a row invited again makes the same link work again. Only the invited user, signed in, can use it. Rotating the secret invalidates every outstanding link. Links issued while tokens carried an `exp` claim still verify; the claim is ignored.

---

#### `GET /v1/mentor-invites/{token}` 🪙

Names the program an open invitation is for, so the invite page can show it before the invitee answers. It makes the same token, caller and open-invitation checks as accept and changes nothing. The program is named whatever its status.

**Response** `200`

```json
{ "program_id": "uuid", "program_name": "string" }
```

**Errors** `400` (invalid token, or no pending invite — including one already answered), `401` (no JWT), `403` (the token belongs to another user, or the invited address is not a verified email of the caller's LF account), `503` (auth-service is unreachable for an email invitation)

---

#### `POST /v1/mentor-invites/{token}/accept` 🪙

Accept a mentor invitation. No request body.

**Effect**: Sets the matching `program_members` record's `status` from `invited` to `approved`, and emails the program's active Program Admins (`NotifyAdminMentorAccepted`).

For an email invitation the program must still be published. The invitation row
gets the caller's `user_id` and is approved. If the caller already has a mentor
row on the program that is not `approved` (`invited`, `requested`, `pending`,
`declined` or `withdrawn`), that row is approved instead and the invitation row
is deleted. This covers an invitee who asked to join the program while creating
their mentor profile.

**Response** `200` → `<ProgramMember>`  
**Errors** `400` (invalid token, or no pending invite — including one already answered), `401` (no JWT), `403` (the token belongs to another user, or the invited address is not a verified email of the caller's LF account), `409` (the row changed concurrently; for an email invitation, also the program is no longer published or the caller is already an `approved` mentor on it), `503` (auth-service is unreachable for an email invitation)

---

#### `POST /v1/mentor-invites/{token}/decline` 🪙

Decline a mentor invitation. No request body.

**Effect**: Sets `status` from `invited` to `declined`, and emails the program's active Program Admins (`NotifyAdminMentorDeclined`). An email invitation is declined only by the owner of the invited address, as for accept; its row keeps no `user_id`.

**Response** `204`  
**Errors** as for accept

---

## 12. Applications

An application represents a mentee's (or mentor's) request to join a specific program term.

### Application Object

```json
{
  "id":                "uuid",
  "program_term_id":   "uuid",
  "user_id":           "uuid",
  "role":              "mentee",
  "status":            "pending",
  "attendance_type":   null,
  "tasks_submitted":   false,
  "created_on":        "2026-01-15T00:00:00Z",
  "updated_on":        "2026-01-15T00:00:00Z"
}
```

**`role` values**: `mentee`, `mentor`. New applications are always `mentee`; `mentor` rows exist only as applications imported from legacy.

**`status` lifecycle**: `pending → accepted | declined | withdrawn`, then `accepted → graduated | dropped_out | removed | admin_withdrawn | declined`. See [Application Status](#application-status) for every move.

| Status | Set by | Meaning |
|---|---|---|
| `pending` | System (on create) | Awaiting program_admin review |
| `accepted` | Program Admin | Mentee selected and enrolled for the term; `attendance_type` required |
| `graduated` | Program Admin | Mentee completed the program |
| `dropped_out` | Program Admin | Mentorship ended without graduating: the mentee left or stopped responding. The mentee cannot apply again |
| `removed` | Program Admin | Mentorship ended without graduating: the program asked the mentee to stop due to poor performance. The mentee cannot apply again |
| `admin_withdrawn` | Program Admin | "Withdrawn by admin": mentorship ended without graduating for a reason outside the mentee's control. The mentee can apply again |
| `declined` | Program Admin / bulk-decline | Not selected, or accepted by mistake |
| `withdrawn` | Mentee (self) / Program Admin (assisted) | A pending application exited; a Program Admin withdraws only a `pending` application |

`dropped_out`, `removed` and `admin_withdrawn` are not public: those mentees are left out of the program page and the mentee directory.

**`attendance_type` values**: `full_time`, `part_time` — **required** when `status = "accepted"`

**`tasks_submitted`**: Automatically set to `true` by the system when all `prerequisite` tasks on this application reach `submitted` or `complete`.

**`program` and `term`**: `GET /v1/me/applications` also embeds the application's program and term:

```json
"program": { "id": "uuid", "name": "Kubernetes Contributors", "slug": "kubernetes-contributors", "logo_url": "https://...", "project_name": "Kubernetes", "is_paid": true },
"term":    { "id": "uuid", "name": "Spring 2026", "status": "open", "start_date": "...", "end_date": "...", "application_start_date": "...", "application_end_date": "..." }
```

`is_paid` is the program's "This program pays a stipend" answer.

### Endpoints

#### `GET /v1/program-terms/{id}/applications` 🔒

List applications for a term.

This endpoint is authenticated and actor-scoped:
- Active `mentor` and `program_admin` members on the owning program can list all term applications.
- Other authenticated callers are restricted to their own applications only.
- For non-reviewers, supplying `user_id` cannot widen access; the service pins filtering to the caller.

**Query parameters**

| Parameter | Values | Description |
|---|---|---|
| `status` | Any application status | Filter |
| `role` | `mentor\|mentee` | Filter |
| `user_id` | UUID | Filter to a specific applicant |
| `limit` / `offset` | — | Pagination |

**Response** `200`
```json
{ "data": [<Application>, ...], "meta": {...} }
```

**Errors** `401`, `403`

---

#### `GET /v1/applications/{id}` 🔒

**Response** `200` → `<Application>`  
**Errors** `401`, `403`, `404`

---

#### `GET /v1/applications/{id}/mentee-details` 🔒

What the Program Admins and mentors of a program read about a mentee who applied
to it. It opens for a mentee application in any status, on a program in any
status.

Heimdall checks `reviewer` on `mentorship_application:{id}`, as for the reviewer
note: Program Admins, the program's approved mentors, and writers of its LF
project or parent foundation. The applicant does not hold it.

**Response** `200`
```json
{
  "user_id": "uuid",
  "name": "Amara Okafor",
  "email": "amara@example.com",
  "avatar_url": "https://...",
  "introduction": "...",
  "country": "KE",
  "skills": ["Flask", "Python"],
  "improvement_skills": ["Testing"],
  "additional_notes": "...",
  "linkedin_url": "https://linkedin.com/in/amara",
  "github_url": "https://github.com/amara",
  "has_public_page": false,
  "application": {
    "id": "uuid",
    "status": "pending",
    "created_on": "2026-11-14T09:00:00Z",
    "prerequisites_done": true,
    "program": { "id": "uuid", "name": "WIEOS" },
    "term": { "id": "uuid", "name": "2027 Spring" }
  },
  "note": "...",
  "other_applications": [
    {
      "status": "declined",
      "created_on": "2026-02-18T09:00:00Z",
      "prerequisites_done": false,
      "program": { "id": "uuid", "name": "Meshery" }
    }
  ]
}
```

The field list is fixed. The response never carries demographics, income, a phone
number, the rest of the address, or a reviewer note from another program.

- `name`, `email` and `avatar_url` fall back between the account and the mentee profile as in the applicant list. A field the mentee left empty is omitted; `skills`, `improvement_skills` and `other_applications` are then `[]`.
- `country` is the country of residence as stored: an ISO 3166-1 alpha-2 code, or free text on some profiles imported from legacy.
- `improvement_skills` is **Areas to Improve** in the UI, and `note` is the reviewer note of this application.
- `linkedin_url` and `github_url` are always `http` or `https` addresses. A stored link that is not a web address is omitted, as on the public mentee and mentor pages.
- `prerequisites_done` is `true` when no prerequisite task is outstanding. It splits `pending` into **Applied** and **Tasks Completed**, by the same rule as the applicant list's `status` filter.
- `has_public_page` is `true` when the mentee is in the Mentees directory: an `accepted` or `graduated` application on a published program, in a term that is not deleted.
- `other_applications` lists the mentee's applications in other programs, in every status, newest first.

**Errors**

| Status | When |
|---|---|
| `401` | No signed-in user |
| `403` | The caller is not a reviewer of the application |
| `404` | No application with this ID, or it is a mentor application |

---

#### `POST /v1/program-terms/{id}/applications` 🔒

Submit an application to a term.

**Guards enforced**:
1. Only mentees apply: `role` is optional, defaults to `mentee`, and any other value is a `400`. Mentors request to join through `POST /v1/programs/{id}/members`.
2. Term must have `status = "open"`.
3. Today must fall within the application window: both `application_start_date` and `application_end_date` set, opens at 00:00 UTC on the start date and closes at 12:00 UTC the day after the end date (the end of the end date in UTC−12), whatever time of day either date was stored with. A term missing either date takes no applications.
4. The caller must have a mentee profile, created only after confirming the eligibility criteria.
5. No existing non-withdrawn application for this user+term (reapplication from `declined` is permanently blocked; reapplication from `withdrawn` is allowed while the window is open).
6. Fewer than 3 withdrawn applications for this user+term — once a user has withdrawn 3, no further application to the term is accepted.
7. The program must be `published`.
8. The caller holds no other mentee application `accepted`, `graduated`, `dropped_out` or `removed`, in any term, ended or not (`422`, with a message naming which). `admin_withdrawn` and `declined` do not block.

**After creation**: The program's `task_templates` JSONB array is cloned as individual `prerequisite` tasks linked to the new application. While the application is pending, later template edits reach those tasks too; see [`PATCH /v1/programs/{id}`](#patch-v1programsid-).

**Reapplication** creates a new `pending` application under a new ID and keeps
the withdrawn one, unchanged, as history — its reviewer note, evaluation, and
tasks stay on it. A user may therefore hold several withdrawn applications for a
term, but at most one that is not withdrawn.

**Request body**
```json
{
  "role": "mentee"    // optional; only "mentee" is accepted
}
```

The applicant is always the caller. `attendance_type` is ignored; a Program
Admin sets it on acceptance.

**Response** `201` → `<Application>`  
**Errors** `400` (role other than `mentee`), `401`, `409` (duplicate / blocked reapplication), `422` (window closed or unset, term not open, no mentee profile, program not published, reapplication limit reached, already holds an accepted mentorship or has graduated)

---

#### `DELETE /v1/applications/{id}` 🔒

> **FR-039**: This endpoint does **not** delete the record. It sets `status = "withdrawn"` and returns `204`. Only the applicant can withdraw their own application.

**Response** `204`  
**Errors** `401`, `403`, `404`

---

#### `POST /v1/me/applications/{id}/completion-letter` 🔒

Emails the caller their graduation letter again (template `mentee_graduated`),
for their own `graduated` mentee application. The letter is built again from
current data, as at graduation: today's date, the program name and description,
the term by month and year, and the program's approved mentors. It links the
mentee's public page (`/mentees/{user_id}` on the public site) only when the
program is `published` and the term is not `deleted`.

Program and term status are not checked, so a graduate of a `hidden` program or
a `closed` or `deleted` term gets the letter too. The application does not
change, and nothing else is sent. The call returns once the email service has
taken the letter; the copy for the staff copy inbox goes in the background.

The letter is sent at most once every 10 minutes per application, across all
replicas. A send that fails does not count, so the caller can retry at once.

**Response** `204`

**Errors**

| Status | When |
|---|---|
| `401` | No signed-in user |
| `404` | No mentee application with this ID belongs to the caller. Applications owned by other users return `404`, not `403`, so IDs cannot be probed. |
| `409` | The application is not `graduated` |
| `429` | The letter was already sent for this application in the last 10 minutes |
| `503` | The email service did not take the letter |

---

#### `GET /v1/applications/{id}/contacts` 🔒

Lists who the caller may message about their own `accepted` or `graduated`
mentee application: the program's `approved` mentors with an LF account, by
name (or LF username when unnamed), and whether the program has an `approved`
Program Admin. It never returns an email address, and never the admin's name.

Heimdall checks `mentee` on `mentorship_application:{id}`; the service also
requires the application to be the caller's own.

**Response** `200`
```json
{
  "mentors": [{ "member_id": "6f1c…", "name": "Ada Lovelace" }],
  "has_program_admin": true
}
```

`mentors` is `[]` when the program has none.

**Errors**

| Status | When |
|---|---|
| `401` | No signed-in user |
| `403` | The caller is not the application's mentee (Heimdall) |
| `404` | No mentee application with this ID belongs to the caller |
| `409` | The application is not `accepted` or `graduated` |

---

#### `POST /v1/applications/{id}/contacts/message` 🔒

Emails the caller's message to the chosen mentors and, when asked, every
`approved` Program Admin of the program (template `mentee_contact_message`), for
the caller's own `accepted` or `graduated` mentee application. Nothing is
stored.

Each recipient gets one email with the message, the mentee's name and email
address, the program, the term, the application status, and everyone else the
message went to, as "Name (Mentor)" or "Name (Program Admin)". The email cannot
be replied to —
lfx-v2-email-service allows Reply-To only on `linuxfoundation.org` addresses —
so it tells the recipient to email the mentee and links a `mailto:`. A
recipient with no email address is skipped; one address gets one email.

The call resolves the recipients and builds the emails, then returns; the
emails and their copies for the staff copy inbox go in the background, paced by
the shared `EMAIL_SEND_RATE` like every other notification, and a send failure is
only logged. Each send logs the sender, the application and the recipient count,
never the message.

One message is accepted per application every 2 minutes, across all replicas
(table `contact_message_sends`). A request refused before sending (`400`, `404`,
`409`) or a send that fails (`503`) does not count, so the caller can retry at
once.

A database failure while reading the application, the members or the recipients
is a `500`, as on every other route.

**Request body**
```json
{
  "mentor_member_ids": ["6f1c…"],   // approved mentors of the program, from GET …/contacts; at most 50
  "program_admin": true,
  "message": "Plain text, 1 to 2,000 characters after trimming"
}
```

**Response** `204`

**Errors**

| Status | When |
|---|---|
| `400` | Blank or over-long message, no recipient, more than 50 mentors, a member ID that is not an approved mentor of the program, or `program_admin` when the program has no approved Program Admin |
| `401` | No signed-in user |
| `403` | The caller is not the application's mentee (Heimdall) |
| `404` | No mentee application with this ID belongs to the caller |
| `409` | The application is not `accepted` or `graduated` |
| `429` | A message was already sent for this application in the last 2 minutes |
| `503` | No recipient has an email address, so nobody could be emailed |

---

#### `POST /v1/program-terms/{id}/applications/bulk-decline` 🔒

Decline all `pending` mentee applications for a term in one action.

**Response** `200`
```json
{ "declined": 7 }
```

**Errors** `401`, `404`

---

#### `GET /v1/program-terms/{id}/applications/export` 🔒

Export applications as a CSV file, optionally filtered by status.

**Query parameters**

| Parameter | Description |
|---|---|
| `status` | Filter to a specific application status |
| `limit` / `offset` | Pagination (default limit 20) |

**Response** `200`  
`Content-Type: text/csv`  
`Content-Disposition: attachment; filename="applications.csv"`

**CSV columns**: `id`, `user_id`, `role`, `status`, `attendance_type`, `tasks_submitted`, `created_on`

---

#### `GET /v1/program-terms/{id}/past-mentees` 🔒

Read-only list of accepted/graduated mentees for a (typically closed) term.

**Response** `200`
```json
{ "data": [<Application>, ...] }
```

---

## 13. Tasks

Tasks represent units of work assigned to a mentee. They are either:

- **prerequisite** — cloned from `program.task_templates` when an application is created, and kept in step with template edits while it is pending; must all reach `submitted` or `complete` before `tasks_submitted` is set.
- **non_prerequisite** — assigned manually by a program_admin or mentor to an accepted mentee.

### Task Object

```json
{
  "id":                  "uuid",
  "application_id":      "uuid",
  "program_term_id":     "uuid",
  "assignee_id":         "uuid",
  "owner_id":            "uuid",
  "name":                "Submit a contribution PR",
  "description":         "Open a PR in the project repo fixing a good-first-issue",
  "category":            "prerequisite",
  "status":              "incomplete",
  "custom":              false,
  "submit_file":         null,
  "file":                "/mentorship/v1/tasks/{id}/file-download",
  "due_date":            "2026-02-10",
  "created_by":          "alice",
  "created_on":          "2026-01-15T00:00:00Z",
  "updated_on":          "2026-01-15T00:00:00Z"
}
```

**`category` values**: `prerequisite`, `non_prerequisite`

**`file`** is the download route of the submission, present only when one is
uploaded. The stored object key never appears in a response or the search index,
which carries a `has_file` flag instead. See [Files](#14-files).

**`status` lifecycle**: the mentee moves `incomplete → in_progress → submitted`, a
reviewer completes; a mentor or program admin can also set any status directly.

**`due_date`** is an ISO 8601 date string (`YYYY-MM-DD`) for compatibility with
legacy task data. Writes with any other format are rejected with `400`.
Consumers performing date arithmetic should parse it as a
date rather than comparing it to a PostgreSQL timestamp directly.

Backward moves are made by a reviewer only.

### Endpoints

#### `GET /v1/applications/{id}/tasks` 🔒

**Query parameters**

| Parameter | Description |
|---|---|
| `status` | Filter by task status |
| `assignee_id` | Filter by assignee UUID |
| `limit` / `offset` | Pagination |

**Response** `200`
```json
{ "data": [<Task>, ...], "meta": {...} }
```

**Errors** `401`, `403`, `404`

---

#### `GET /v1/program-terms/{id}/tasks` 🔒

List all tasks for a program term across all applications.

This endpoint is authenticated and actor-scoped:
- Active `mentor` and `program_admin` members on the owning program can list all term tasks.
- Other authenticated callers are restricted to tasks assigned to themselves.
- For non-reviewers, supplying `assignee_id` cannot widen access; the service pins `assignee_id` to the caller.

**Query parameters**: same as above.

**Response** `200`
```json
{ "data": [<Task>, ...], "meta": {...} }
```

**Errors** `401`, `403`

---

#### `GET /v1/tasks/{id}` 🔒

**Response** `200` → `<Task>`  
**Errors** `401`, `403`, `404`

---

#### `POST /v1/applications/{id}/tasks` 🔒

Create a non-prerequisite task and assign it to an accepted mentee.

The task's `program_term_id` is the application's term, and its `owner_id` and
`created_by` are the caller; body values for those fields are ignored.

**Request body**
```json
{
  "assignee_id":    "uuid",             // required
  "name":           "Write a blog post",
  "description":    "Summarise your learning",
  "category":       "non_prerequisite",
  "status":         "incomplete",       // defaults to "incomplete"
  "custom":         true,
  "submit_file":    "required",
  "due_date":       "2026-05-01"
}
```

**Response** `201` → `<Task>`  
**Errors** `400`, `401`, `404`

---

#### `PATCH /v1/tasks/{id}` 🔒

A mentor's or program admin's full edit of a task: its content, its file
requirement, and its status.

**Request body** (all optional)
```json
{
  "name":        "Updated task name",
  "description": "Updated description",
  "category":    "non_prerequisite",
  "custom":      true,
  "status":      "in_progress",
  "submit_file": "required",
  "due_date":    "2026-05-15"
}
```

An omitted field is left unchanged. An empty string clears `submit_file` (no file
required) or `due_date`.

**Actor**: an active `mentor` or `program_admin` of the task's program, who is not
the task's assignee. Every other caller gets `403`, whatever fields the body holds.

**Status**: the caller may set any of `incomplete`, `in_progress`, `submitted` or
`complete`, from any current status — for example reopen a completed task, or
complete one that was never submitted. The one refusal is a task left `submitted`
while it requires a file and has none: setting `status: "submitted"`, or turning
`submit_file` on for a `submitted` task, returns `400` until the mentee uploads the
file. Moving the task to another status in the same request is allowed.

`file` is rejected with `400`: the submission is written by
`POST /v1/tasks/{id}/file-upload`. So is `reason`: a reason for sending a task back
goes with a review, through `PATCH /v1/tasks/{id}/review`.

**Side effect**: when a new `status` or `category` leaves every `prerequisite` task
on the application `submitted` or `complete`, the system:
1. Sets `applications.tasks_submitted = true`.
2. Fires `NotifyAdminTasksSubmitted` to notify the program admin.

`tasks_submitted` records the first full submission. Moving a task back out of
`submitted` or `complete` leaves it set; the applicants list reads the tasks
themselves.

**Response** `200` → `<Task>`  
**Errors** `400`, `401`, `403`, `404`, `409` (withdrawn application)

---

#### `PATCH /v1/tasks/{id}/submission` 🔒

The assignee (mentee) moves their task forward.

**Request body**: `{ "status": "in_progress" | "submitted" }`

| Transition | Required actor |
|---|---|
| `incomplete → in_progress` | Task **assignee** only |
| `in_progress → submitted` | Task **assignee** only; a required file must be uploaded first |

Any other transition returns `409`. `file` is rejected with `400`. The
`tasks_submitted` side effect above applies.

**Response** `200` → `<Task>`  
**Errors** `400`, `401`, `403`, `404`, `409`

---

#### `PATCH /v1/tasks/{id}/review` 🔒

A reviewer's decision on a submitted task.

**Request body** (`status` is required)
```json
{
  "status":              "complete" | "incomplete",
  "reason":              "Please add tests and resubmit."
}
```

`reason` is optional: why the reviewer sends the task back. It is accepted only with
`status: "incomplete"`, and at most 2000 characters after trimming; otherwise `400`.
It is emailed to the mentee and not stored.

The caller must be an active `mentor` or `program_admin` of the task's program, and
not its assignee.

| Transition | Required actor |
|---|---|
| `submitted → complete` | Reviewer |
| Any state → `incomplete` (reset) | Reviewer |

Any other `status` value returns `400`: the assignee's own steps go through
`PATCH /v1/tasks/{id}/submission`, and `PATCH /v1/tasks/{id}` sets any status.
Completing a task that is not `submitted` returns `409`.

**Side effect**: a reset of a `submitted` task (`submitted → incomplete`) fires
`NotifyMenteeTaskChangesRequested`, emailing the mentee that the task is back in their
To Do list, with the `reason` when one is given. Only a mentee whose application is
`accepted` is emailed; an applicant whose prerequisite task is sent back is not. A
reset of a task that was not `submitted` sends nothing. The email is best effort: a
failed lookup skips it and leaves the review saved.

**Response** `200` → `<Task>`  
**Errors** `400`, `401`, `403`, `404`, `409`

---

#### `DELETE /v1/tasks/{id}` 🔒

Hard-delete a task.

**Response** `204`  
**Errors** `401`, `403`, `404`

---

## 14. Files

File payloads live in S3-compatible storage, never in a response body or the
search index. The design is [02 §object storage](../../docs/rewrite/02-target-architecture.md#object-storage)
and the authorization is [06 §file routes](../../docs/rewrite/06-route-matrix.md#file-routes),
both added by #161.

- **Program logos** go to the public bucket. The column stores the full
  CDN URL, returned as `public_url`. PNG or JPEG only (never SVG), at most 2 MB.
- **Task submissions** go to the private bucket. The column stores the object key,
  which responses replace with the download route. PDF, DOC, DOCX or plain text,
  at most 20 MB.
- The type is identified from the payload bytes, not the declared `Content-Type`.
  An unsupported type returns `415`; an oversized body `413`.
- Uploads are held in memory while they are stored, so each API pod caps them: one user can
  have 21 MiB in flight, all users together 63 MiB. An upload past either cap is refused with
  `429` before its body is read; retry once the others finish.
  Every upload counts as at least 512 KiB. A task file's part must start within the first
  16 KiB of the body, or the upload is a `400`.
- Every upload writes a fresh `{uuid}-{filename}` key and never overwrites. The
  superseded object, and any upload that never commits, are deleted through the
  `object_deletions` queue.
- These routes are the only writers of `programs.logo_url` and `tasks.file`. The
  generic program and task routes reject those fields with `400`.
- Profile logos are not stored here: another service hosts them, and the profile
  create and update routes take its URL as `logo_url`. Profile writes drop
  `profile_links.resumeLink` rather than reject it, since resumes are not a file
  class and a client may echo back a migrated profile.
- An archived program's logo cannot change (`409`); a rejected program's logo stays editable.
- `logo-upload` is the one route whose relation (`writer` on the program) the service checks
  rather than the gateway, so a new program's creator is not blocked while the FGA tuple
  propagates: an approved program admin, else fga-sync's answer for the inherited project
  roles. A caller who is neither gets `403` before the body is read; fga-sync unreachable is `503`.

| Route | Body | Response |
|---|---|---|
| `POST /v1/programs/{id}/logo-upload` 🔒 | raw image | `201` `{ public_url, filename, content_type, size }` |
| `DELETE /v1/programs/{id}/logo` 🔒 | — | `204` |
| `GET /v1/programs/{id}/logo-download` 🔓 | — | `200` image; a fallback to `public_url` |
| `POST /v1/tasks/{id}/file-upload` 🔒 | `multipart/form-data`, part `file` | `201` `{ filename, content_type, size }` |
| `GET /v1/tasks/{id}/file-download` 🔒 | — | `200`/`206` attachment, `Cache-Control: private, no-store`, `Range` supported |
| `DELETE /v1/tasks/{id}/file` 🔒 | — | `204`; only while `incomplete` or `in_progress` |

A task file can be uploaded until the task is `complete`; once `submitted` it is
replaced through `file-upload`, never deleted, so a task that requires a file
always keeps one. A task whose application is `withdrawn` keeps its file: upload and
delete return `409`. A concurrent upload to the same record returns `409`, as does an
upload that took longer than the 15-minute grace period to save. A `Range` outside
the object returns `416`. An upload that cannot succeed (task not found, caller not the
assignee, task `complete`, storage not configured) is refused before its body is read.

---

## 15. Domain State Machines

### Program Status

```
pending ──────┬──► published ◄──► hidden
              │          │              │
              │          └──► archived ◄┘
              │
              └──► rejected
```

| From | To | Notes |
|---|---|---|
| `pending` | `published` | `POST /programs/{id}/decision`; reviewer approves. Guard: a linked LF project, description, repo_link, logo_url, ≥1 skill and ≥1 open term |
| `pending` | `rejected` | `POST /programs/{id}/decision`; reviewer declines |
| `published` | `hidden` | `POST /programs/{id}/hide`; no pending/accepted/graduated applications |
| `published` | `archived` | Program complete |
| `hidden` | `published` | `POST /programs/{id}/unhide` |
| `hidden` | `archived` | Program complete while hidden |

### Program Term Status

```
open ◄──── closed
  │
  ▼
deleted
```

| From | To | Guard |
|---|---|---|
| `open` | `closed` | No `accepted` applications on this term |
| `closed` | `open` | `end_date_time` is still in the future; fewer than 4 open terms on program |
| `open` | `deleted` | (soft delete) |

### Application Status

```
pending ──► accepted ──► graduated | dropped_out | removed | admin_withdrawn
  │            │   ▲                         │
  │            │   └─────────────────────────┘ (undo, mentee only)
  │            └──► declined
  │
  └──► declined ──► pending
  └──► withdrawn ──► pending
```

`accepted` is the enrolled state for the whole term; there is no intermediate
`active` application status.

| From | To | Actor | Notes |
|---|---|---|---|
| `pending` | `accepted` | Program Admin | `attendance_type` required |
| `pending` | `declined` | Program Admin | |
| `pending` | `withdrawn` | **Applicant only** | Self-withdrawal |
| `accepted` | `graduated` | Program Admin | Manual; never automatic |
| `accepted` | `dropped_out` | Program Admin | End without graduating: the mentee left or stopped responding. `note` required. No email |
| `accepted` | `removed` | Program Admin | End without graduating: poor performance. `note` required. No email |
| `accepted` | `admin_withdrawn` | Program Admin | End without graduating: a reason outside the mentee's control. `note` required. Sends the withdrawn email |
| `accepted` | `declined` | Program Admin | The mentee was accepted by mistake. `note` required. Sends the decline email |
| `declined` | `pending` | Program Admin | Re-open a declined application; no email. See **Re-opening** below |
| `withdrawn` | `pending` | Program Admin | Re-open a withdrawn application; no email. See **Re-opening** below. `409` while the applicant holds another active (not withdrawn) application in the term, even at the pending limit |
| `graduated` | `accepted` | Program Admin | Undo a mentee's graduation; no email. Keeps the stored `attendance_type`, even an empty one imported from legacy; one sent with the request is ignored. `422` if the mentee holds another accepted mentorship or the term is no longer open |
| `dropped_out`, `removed`, `admin_withdrawn` | `accepted` | Program Admin | Undo ending the mentorship, with the same rules as undoing a graduation |

An accepted mentee cannot be moved to `withdrawn`, by the status route or by `withdraw-for-mentee` (`409`): `admin_withdrawn` takes its place.

**Status note.** `PATCH /v1/applications/{id}/status` takes an optional `note`, which is **required** (`400` when missing or blank) when an `accepted` application moves to `dropped_out`, `removed`, `admin_withdrawn` or `declined`. The note is appended to the application's private note (`GET /v1/applications/{id}/note`) as `[YYYY-MM-DD] <Status> by <admin name>: <note>`, separated from earlier text by a blank line; it never replaces what is there. Program mentors can read the private note, so it should not hold health or family details.

**Mentor applications.** Applications are for mentees; mentors join and leave a program through its members (`/v1/programs/{id}/members`). A mentor application imported from legacy keeps its status: a status change, self-withdrawal or `withdraw-for-mentee` on one is `409`. It also takes no part in the term and program checks: bulk decline and closing a term decline only pending mentee applications, and only mentee applications keep a term from closing or a program from being hidden.

**Re-opening** a declined or withdrawn application (`→ pending`) is checked like a new application:

- The term must be open, and the program not hidden (`422`).
- The applicant must hold no other active (not withdrawn) application in the term (`409`), checked before the pending limit.
- A mentee application counts toward the three pending applications a mentee may hold in open terms (`422` when they already hold three).
- A mentee application gets an incomplete task for each of the program's current prerequisites it has no task of, so a prerequisite added while it was declined or withdrawn reaches it; a name stored twice gets one task. Its existing tasks are kept as they are, since they may carry a reviewer's change for that applicant. `409` if the prerequisites change while the re-open is in flight.

### Task Status

```
incomplete ──► in_progress ──► submitted ──► complete
    ▲               │               │
    │               └───────────────┘ (reset by reviewer)
    └─────────────────────────────────
```

| From | To | Actor |
|---|---|---|
| `incomplete` | `in_progress` | Assignee (mentee) |
| `in_progress` | `submitted` | Assignee (mentee) |
| `submitted` | `complete` | Reviewer (non-assignee) |
| Any | `incomplete` | Reviewer (non-assignee) — reset |
| Any | Any | Reviewer (non-assignee) — full edit through `PATCH /v1/tasks/{id}` |

---

## 16. Business Rule Reference

| ID | Rule | Where enforced |
|---|---|---|
| FR-003 | Max 4 open terms per program | `ProgramTermService.Create`, `.Update` |
| FR-004 | Submission requires all required fields + ≥1 open term | `ProgramService.Update` |
| FR-008 | Hide blocked while pending/accepted/graduated apps exist | `ProgramService.Update` |
| FR-009 | Unpublished programs return 404 to anonymous callers | `handler.resolveVisibleProgram`, used by `ProgramHandler.GetByID`, `ProgramHandler.GetCatalog` and the program sub-resources |
| FR-013 | Close term blocked while accepted apps exist | `ProgramTermService.Update` |
| FR-014 | Reopen term only if end_date in the future | `ProgramTermService.Update` |
| FR-016 | Apply only when term is open AND within window | `ApplicationService.Create` |
| FR-017 | Discovery label derived from status + window | `ProgramTerm.DiscoveryLabel()` |
| FR-022 | Admin removal deletes the member row, in any status | `ProgramMemberHandler.Delete` |
| FR-025 | One active mentee profile per user max | `UserProfileService.Create` |
| FR-029 | New applications start at status=pending | `ApplicationService.Create` |
| FR-030 | No reapplication from declined; withdrawn OK while window open | `ApplicationService.Create` |
| — | Mentee accepted/graduated on one program cannot apply to another | `ApplicationService.Create` |
| FR-032 | Task templates cloned on application create, and template edits applied to pending applications | `ApplicationService.Create`, `ProgramService.Update` |
| FR-033 | Task status transitions restricted by actor role | `TaskService.Update` |
| FR-034 | tasks_submitted auto-set + admin notified when all prereqs done | `TaskService.Update` |
| FR-035 | Task completion never changes application status | `TaskService.Update` |
| FR-036 | attendance_type required to accept application | `ApplicationService.Update` |
| FR-039 | Only applicant can withdraw own application | `ApplicationService.Update` |
| FR-044 | Bulk decline affects only pending applications | `ApplicationRepository.BulkDeclineByTerm` |

---

## 17. Frontend Integration Guide

### Authentication Flow

1. Send API requests through the shared gateway.
2. Include the identity-provider `Authorization: Bearer <token>` on protected requests; Heimdall replaces it before forwarding to the backend.
3. On `401` response, refresh the session or redirect to login.

### Suggested Page Flows

#### Discovery / Program Listing

```
GET /v1/programs?status=published&limit=20
→ Render list of cards with discovery_label from each term
```

For each program card, fetch its open terms:
```
GET /v1/programs/{id}/terms?status=open
→ Use term.discovery_label to show "Apply Now", "Coming Soon", etc.
```

Alternatively, a single catalog request includes skills, terms, and active mentors:
```
GET /v1/programs/catalog?limit=20
```

#### Program Detail Page

```
GET /v1/programs/{id}
GET /v1/programs/{id}/terms
GET /v1/programs/{id}/skills
GET /v1/programs/{id}/members?member_type=mentor
GET /v1/programs/{id}/transactions?categoryType=mentorship&limit=25&offset=0
```

Alternatively, the same nested shape in one request:
```
GET /v1/programs/{id}/catalog
```

#### Mentees Directory

```
GET /v1/mentees/summary
→ Header: mentee_count and program_count (call once; not affected by filters)

GET /v1/mentees?search=&skill=&status=&limit=20&offset=0
→ Card list: name, introduction, skills, featured program, mentors, joined_at
```

```
GET /v1/mentees/{user_id}
→ Profile: same card fields plus github_url, linkedin_url, and programs[]
```

Do not compose the directory from `GET /v1/user-profiles` or by calling `GET /v1/programs/{id}/mentees` for every program.

#### Mentors Directory

```
GET /v1/mentors/summary
→ Header: mentor_count and program_count (call once; not affected by filters)

GET /v1/mentors?search=&skill=&limit=20&offset=0
→ Card list: name, introduction, skills, joined_at
```

```
GET /v1/mentors/{user_id}
→ Profile: same card fields plus github_url, linkedin_url, stats, programs[], current_mentees[], and graduated_mentees[]
```

Do not compose the directory from `GET /v1/user-profiles` or by calling `GET /v1/programs/{id}/members` for every program.

#### Landing Page

```
GET /v1/summary
→ Hero and stats: program_count, accepting_program_count, project_count,
  mentor_count, graduated_mentee_count, stipends_paid, and
  graduated_mentee_users (up to four avatars)
```

#### Applying to a Term (Mentee)

1. Check that the user has a mentee profile:
   ```
   GET /v1/user-profiles?user_id=<uid>&profile_type=mentee
   ```
2. If no profile exists, create one (enforce eligibility checks client-side before calling):
   ```
   POST /v1/user-profiles
   ```
3. Submit the application:
   ```
   POST /v1/program-terms/{termId}/applications
   Body: { "role": "mentee" }
   ```
4. Poll / display the returned `status` and `tasks_submitted` flag.

#### Mentee Task Workflow

```
GET /v1/applications/{appId}/tasks

# Start work
PATCH /v1/tasks/{taskId}/submission  Body: { "status": "in_progress" }

# Submit: upload the file first when the task requires one
POST /v1/tasks/{taskId}/file-upload  Body: multipart/form-data, part "file"
PATCH /v1/tasks/{taskId}/submission  Body: { "status": "submitted" }
```

When all prerequisite tasks reach `submitted`/`complete`, the application's `tasks_submitted` flag is set to `true` — poll `GET /v1/applications/{id}` to detect this change.

#### Program Admin: Accept / Decline Applications

```
# List pending applications for a term
GET /v1/program-terms/{termId}/applications?status=pending

# Accept
PATCH /v1/applications/{id}/status
Body: { "status": "accepted", "attendance_type": "full_time" }

# Decline
PATCH /v1/applications/{id}/status
Body: { "status": "declined" }

# End an accepted mentee's mentorship without graduating them
# (status: dropped_out | removed | admin_withdrawn | declined; note required)
PATCH /v1/applications/{id}/status
Body: { "status": "dropped_out", "note": "Stopped responding after week 3." }

# Bulk decline all pending
POST /v1/program-terms/{termId}/applications/bulk-decline
```

#### Program Admin: Invite a Mentor

```
POST /v1/programs/{programId}/members
Body: { "user_id": "<mentorUserId>", "member_type": "mentor" }
```

The system sends an email containing a link to LFX Self Serve like:
```
https://app.lfx.dev/mentorship/mentor/invites?token=<signed-token>
```

The Self Serve invite page calls, as the signed-in mentor:
```
GET  /v1/mentor-invites/{token}
POST /v1/mentor-invites/{token}/accept
POST /v1/mentor-invites/{token}/decline
```

#### Mentor Self-Request

```
POST /v1/programs/{programId}/members
Body: { "user_id": "<uid>", "member_type": "mentor", "status": "requested" }
```

The program_admin then approves or declines:
```
PATCH /v1/programs/{programId}/members/{memberId}
Body: { "status": "approved" }   // approve
Body: { "status": "declined" } // decline
```

#### Program Creation Workflow (Program Admin)

1. Create program in pending:
   ```
   POST /v1/programs
   ```
2. Add skill tags:
   ```
   POST /v1/programs/{id}/skills  Body: { "skill": "Go" }
   ```
3. Create at least one open term:
   ```
   POST /v1/programs/{id}/terms
   Body: { "name": "Spring 2026", "application_start_date": "...", "application_end_date": "..." }
   ```
4. Ensure `lfid`, `description`, `repo_link`, `logo_url` are set on the program:
   ```
   PATCH /v1/programs/{id}
   Body: { "lfid": "alice", "description": "...", "repo_link": "...", "logo_url": "..." }
   ```
5. The program stays `pending` until an approver publishes or rejects it with
   `POST /v1/programs/{id}/decision`. Publishing returns `409` with a descriptive error if
   any required field or guard condition is not met.

#### CSV Export

```
GET /v1/program-terms/{termId}/applications/export?status=accepted
→ Triggers CSV download with columns:
  id, user_id, role, status, attendance_type, tasks_submitted, created_on
```

### Optimistic UI and Polling

The API does not support WebSocket or SSE. For reactive UI:

- After mutating state (PATCH application, PATCH task), re-fetch the resource to show the latest state.
- For `tasks_submitted`, poll `GET /v1/applications/{id}` after each task update.
- The `meta.total` from list endpoints provides accurate counts for progress indicators.

### Pagination Conventions

```typescript
// TypeScript helper
interface PagedResponse<T> {
  data: T[];
  meta: { total: number; limit: number; offset: number };
}

function nextOffset(meta: PagedResponse<unknown>['meta']): number | null {
  return meta.offset + meta.limit < meta.total
    ? meta.offset + meta.limit
    : null;
}
```

### Error Handling Conventions

```typescript
async function apiFetch(url: string, opts?: RequestInit) {
  const res = await fetch(url, opts);
  if (!res.ok) {
    const body = await res.json().catch(() => ({ error: res.statusText }));
    throw new ApiError(res.status, body.error);
  }
  return res.json();
}

class ApiError extends Error {
  constructor(public status: number, message: string) {
    super(message);
  }
  get isNotFound()     { return this.status === 404; }
  get isConflict()     { return this.status === 409; }
  get isIneligible()   { return this.status === 422; }
  get isUnauthorized() { return this.status === 401; }
}
```

### Environment Variables Reference

| Variable | Required | Default | Description |
|---|---|---|---|
| `PORT` | No | `8080` | HTTP listen port |
| `DB_HOST`, `DB_USER`, `DB_PASSWORD`, `DB_NAME` | Yes in deployments | — | Discrete PostgreSQL connection settings |
| `DB_PORT` | No | `5432` | PostgreSQL port |
| `DB_SSLMODE` | No | `require` | PostgreSQL TLS mode |
| `DATABASE_DSN` | Local/CI alternative | — | Used only when discrete `DB_*` values are absent |
| `DB_MAX_CONNS` | No | `10` | pgxpool max connections |
| `DB_MIN_CONNS` | No | `2` | pgxpool min connections |
| `HEIMDALL_JWKS_URL` | Yes | — | Heimdall JWKS endpoint |
| `HEIMDALL_JWT_AUDIENCE` | Yes | — | Expected JWT `aud` claim |
| `HEIMDALL_JWT_ISSUER` | Yes | — | Expected JWT `iss` claim |
| `FGA_NATS_URL` | Yes for relays | — | Shared NATS URL for FGA and index publishing, notification email via lfx-v2-email-service, and project lookups via lfx-v2-project-service |
| `PUBLIC_SITE_URL` | When `FGA_NATS_URL` is set | — | Public Mentorship site that user-facing email links point at |
| `SELF_SERVE_URL` | When `FGA_NATS_URL` is set | — | LFX Self Serve base URL for management links in email |
| `EMAIL_COPY_INBOX` | When `FGA_NATS_URL` is set | — | LF staff inbox sent every mentee acceptance and a copy of every other email except prerequisite reminders, subject prefixed `[Sent to <recipient>]`; must be in `EMAIL_ALLOWED_RECIPIENTS` when that is set |
| `EMAIL_REVIEW_INBOX` | When `FGA_NATS_URL` is set | — | Comma-separated LF staff inboxes, each sent every program submitted for review |
| `EMAIL_SEND_RATE` | No | `1` | Notification emails sent per second **per pod**; the limiter is per process. Keep `EMAIL_SEND_RATE × autoscaling.maxReplicas + prerequisiteReminderCronJob.sendRate` under the SES rate every service shares (50/s in prod), with room for other services. The chart's defaults give 1 × 10 + 4 = 14, which fits an account still at the SES starting rate; raise them per environment. A rollout at the ceiling briefly adds the 25% surge and draining pods; throttled sends are retried with backoff. The reminder job uses `prerequisiteReminderCronJob.sendRate` (default `4`), falling back to this when that is empty |
| `FGA_RELAY_BATCH_SIZE` | No | `50` | FGA/index claim batch size |
| `FGA_RELAY_INTERVAL` | No | `1s` | Relay polling interval |
| `FGA_RELAY_RETRY_DELAY` | No | `1m` | FGA retry delay |
| `FGA_RELAY_MAX_ATTEMPTS` | No | `10` | FGA attempts before dead letter |
| `INDEXER_SERVICE_TOKEN` | No | — | Service credential stamped on index messages; secret value |
| `INDEX_RELAY_RETRY_DELAY` | No | `1m` | Index publish retry delay |
| `INDEX_RELAY_MAX_ATTEMPTS` | No | `10` | Index attempts before dead letter |
| `MENTOR_INVITE_SECRET` | Yes | — | HMAC secret for mentor invite tokens |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | No | — | OpenTelemetry collector endpoint |
| `ALLOW_MOCK_LOCAL_PRINCIPAL_BYPASS` | No | `false` | Enable local dev JWT bypass |
| `DISABLED_MOCK_LOCAL_PRINCIPAL` | No | — | Static user ID for bypass mode |

Provision `INDEXER_SERVICE_TOKEN` in the backend Secret through Secrets Manager.
Without it the index relay idles and leaves outbox rows pending rather than
publishing messages the indexer would drop.
