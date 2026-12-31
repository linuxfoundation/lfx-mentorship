<!--
Copyright The Linux Foundation and each contributor to LFX.
SPDX-License-Identifier: MIT
-->

# LFX Mentorship Architecture

Scope: how Mentorship fits into the LFX platform. It covers who calls the service, what the
service calls, how each connection is authenticated and authorized, and what data the service
owns. The design of the code inside the service is not covered.

**Exists** means deployed in production today. **Planned** means not deployed yet. In the
diagrams, solid lines exist and dashed lines are planned.

## Overview

LFX Mentorship runs mentorship programs. A Program Admin creates a program and its terms, LF staff
approve it, mentees apply and work through tasks, and mentors review them.

Mentorship's PostgreSQL database is the source of truth for programs, terms, program members,
applications, tasks, and mentee and mentor profiles. Other systems are the source of truth for
data Mentorship only uses:

| Data | Source of truth |
|---|---|
| LF accounts (username, email, name, picture) | Auth0, read through lfx-v2-auth-service |
| LF projects, and who manages a project | lfx-v2-project-service |
| Donations and spending for a program | Ledger |

This repo owns three deployed components:

| Component | What it is |
|---|---|
| Mentorship API | A backend service (Go) behind the LFX API gateway. It also runs the relays that send its outboxes |
| Public site | A server-side-rendered (SSR) Nuxt app at `mentorship.linuxfoundation.org`. It has no sign-in and holds no user tokens. It shows programs, mentors, mentees and the user guides |
| Jobs | Four CronJobs and two Helm hook Jobs, listed under [Integrations](#integrations) |

Every signed-in screen is in LFX Self Serve, which this repo does not own. Self Serve is an SSR
app: the browser holds a session cookie, and its UI backend holds the user's tokens and calls the
Mentorship API with the user's access token.

## System context

Solid lines exist today. Dashed lines are planned.

```mermaid
flowchart LR
    subgraph people["People"]
        visitor(["Visitor, not signed in"])
        user(["Mentee, mentor, Program Admin, approver"])
    end

    subgraph selfserve["LFX Self Serve (SSR app)"]
        ssui["UI backend<br/>holds the user's tokens"]
    end

    subgraph idp["Identity provider"]
        auth0["Auth0"]
    end

    subgraph gw["LFX API gateway"]
        heimdall["Traefik + Heimdall"]
        openfga[("OpenFGA")]
    end

    subgraph ment["Mentorship (this repo)"]
        site["Public site<br/>Nuxt SSR, no sign-in"]
        api["Mentorship API<br/>and outbox relays"]
        jobs["CronJobs and<br/>Helm hook Jobs"]
    end

    subgraph stores["Mentorship stores"]
        pg[("PostgreSQL<br/>database mentorship")]
        logos[("S3 logos bucket")]
        files[("S3 attachments bucket")]
        cdn["CloudFront"]
        secret["Kubernetes Secret<br/>from AWS Secrets Manager"]
    end

    subgraph platform["LFX platform services"]
        fgasync["fga-sync"]
        indexer["indexer-service"]
        query["query-service"]
        project["project-service"]
        authsvc["auth-service"]
        email["email-service"]
        dd["Datadog agent"]
    end

    subgraph other["Other systems"]
        cf["Crowdfunding API"]
        ledger["Ledger API"]
        fivetran["Fivetran"]
        snow[("Snowflake")]
    end

    visitor -->|"HTTPS, anonymous,<br/>public pages only"| site
    visitor -->|"HTTPS, anonymous"| cdn
    cdn -->|"Origin Access Control,<br/>read only"| logos
    user -->|"HTTPS, session cookie"| ssui
    ssui -->|"OIDC sign-in"| auth0
    ssui -->|"HTTPS, user's access token,<br/>one Heimdall rule per route"| heimdall
    heimdall -->|"relation check"| openfga
    heimdall -->|"HTTP, Heimdall-signed JWT,<br/>audience lfx-mentorship-backend"| api
    site -->|"HTTP in cluster, no credential,<br/>public routes only (interim)"| api
    site -.->|"HTTPS, anonymous,<br/>Heimdall public rules"| heimdall
    api -->|"HTTP in cluster,<br/>fetch JWKS, no credential"| heimdall
    secret -->|"environment variables<br/>at pod start"| api
    secret -->|"environment variables<br/>at pod start"| jobs
    api -->|"TLS, database role<br/>mentorship"| pg
    jobs -->|"TLS, database role<br/>mentorship"| pg
    api -->|"IAM role through IRSA,<br/>read and write"| logos
    api -->|"IAM role through IRSA,<br/>read and write"| files
    api -->|"NATS JetStream lfx.fga-sync.*,<br/>no client credential"| fgasync
    api -->|"NATS request lfx.access_check.*,<br/>no client credential"| fgasync
    fgasync -->|"writes tuples"| openfga
    api -->|"NATS JetStream lfx.index.*,<br/>service token in the message"| indexer
    api -.->|"audited index messages,<br/>Heimdall-issued service token"| indexer
    api -.->|"HTTP in cluster, Kubernetes<br/>service-account token"| heimdall
    indexer -->|"search documents"| query
    ssui -.->|"HTTPS, user's access token,<br/>list reads"| heimdall
    heimdall -.->|"HTTP, Heimdall-signed JWT,<br/>results filtered by OpenFGA"| query
    api -->|"NATS request lfx.projects-api.*,<br/>no client credential"| project
    jobs -->|"NATS request lfx.projects-api.*,<br/>no client credential"| project
    api -->|"NATS request lfx.auth-service.*,<br/>no client credential"| authsvc
    authsvc -.->|"NATS event lfx.user_profile.updated,<br/>no client credential"| api
    api -->|"NATS request lfx.email-service.send_email,<br/>no client credential"| email
    jobs -->|"NATS request lfx.email-service.send_email,<br/>no client credential"| email
    api -->|"OTLP in cluster,<br/>no credential"| dd
    api -->|"HTTPS, no credential,<br/>public route"| cf
    jobs -->|"HTTPS, API key"| ledger
    fivetran -->|"logical replication, role fivetran,<br/>SELECT on schema mentorship"| pg
    fivetran -->|"hourly load"| snow
    snow -->|"batch read by<br/>Crowdfunding"| cf
```

## Integrations

`<domain>` is the cluster domain, for example `v2.cluster.lfx.dev` in production.

### Inbound

| System | Purpose | Protocol | Authentication and authorization | Status |
|---|---|---|---|---|
| Self Serve UI backend | Every signed-in action: profiles, applying, managing programs, tasks | HTTPS to `lfx-api.<domain>/mentorship/v1/...`, through Traefik and Heimdall | The user's Auth0 access token, issued for the gateway audience. Heimdall validates it and checks one OpenFGA relation per route | Exists |
| Heimdall | Forwards each authorized request | HTTP, in cluster | A JWT signed by Heimdall (PS256, issuer `heimdall`, audience `lfx-mentorship-backend`, `principal` claim). The API validates the signature, issuer, audience and time claims on every request | Exists |
| Public site server | Reads public data to render pages | HTTP to the API's Kubernetes Service, in cluster | No credential. The API treats a request with no token as anonymous and serves public routes only | Exists, interim |
| Public site server | The same reads, through the gateway | HTTPS to `lfx-api.<domain>/mentorship/v1/...` | Anonymous. Heimdall applies the public rules and signs a JWT for the anonymous principal | Planned |
| Visitors, to the public site | Public pages | HTTPS, through the cluster ingress | Anonymous. The site serves public data only | Exists |
| Visitors, to CloudFront | Program logos and profile pictures | HTTPS | Anonymous. CloudFront reads the private bucket with Origin Access Control | Exists |
| Machine clients | None today | The same gateway path as Self Serve | An Auth0 client-credentials token; the principal is `<client_id>@clients`. The same rules apply as for a user. No machine client holds a Mentorship relation today | Exists, unused |
| Fivetran, to PostgreSQL | Copies the `mentorship` schema to Snowflake every hour | PostgreSQL logical replication | Database role `fivetran`, with `SELECT` on the schema's tables only | Exists, production only |
| auth-service | Refreshes a user's name and picture when their LF profile changes | NATS event `lfx.user_profile.updated` | No client credential (see NATS under [Outbound credentials](#outbound-credentials)) | Planned |

The service has no webhooks and consumes no events today.

### Outbound

| System | Purpose | Protocol or subject | Authentication and authorization | Status |
|---|---|---|---|---|
| PostgreSQL (owned) | System of record | TLS | Database role `mentorship`, password | Exists |
| S3 logos and attachments buckets (owned) | Stored files | AWS SDK over HTTPS | IAM role `lfx-mentorship-backend`, through the pod's service account (IRSA). Read and write on these two buckets | Exists |
| fga-sync | Publishes access tuples | NATS JetStream `lfx.fga-sync.update_access`, `.delete_access`, `.member_put`, `.member_remove` | No client credential | Exists |
| fga-sync | Asks whether a user holds a relation | NATS request/reply `lfx.access_check.request`, `lfx.access_check.read_tuples` | No client credential | Exists |
| indexer-service | Publishes search documents | NATS JetStream `lfx.index.mentorship_program`, `lfx.index.mentorship_application`, `lfx.index.mentorship_task` | A service token in each message | Exists |
| indexer-service | Publishes the change history of programs, terms and members | NATS JetStream, audited index messages | A short-lived Heimdall-issued token for `lfx-mentorship@clients` (see the next row) | Planned |
| Heimdall | Gets the service token that the relays present to indexer-service | HTTP, in cluster | The pod's Kubernetes service-account token. A platform rule maps that service account to the principal `lfx-mentorship@clients` and one audience, and denies a service account that is not listed. The rule is not shipped ([lfx-v2-helm#199](https://github.com/linuxfoundation/lfx-v2-helm/pull/199)) | Planned |
| project-service | Reads the slug, name and logo of a program's project, and a project's sub-projects | NATS request/reply `lfx.projects-api.get_slug`, `.get_name`, `.get_logo`, `.list_projects` | No client credential | Exists |
| auth-service | Looks up one LF account by username or by verified email | NATS request/reply `lfx.auth-service.user_metadata.read`, `.user_emails.read`, `.email_to_username` | No client credential | Exists |
| email-service | Sends every email | NATS request/reply `lfx.email-service.send_email` | No client credential | Exists |
| Crowdfunding API | Donations and sponsors shown on a program page | HTTPS `GET lfx-api.<domain>/crowdfunding/initiatives/{id}/transactions` | None. It is a public route | Exists |
| Ledger API | Totals raised and spent per program, refreshed every hour | HTTPS | API key sent as a bearer token | Exists |
| Heimdall | Fetches the keys that verify Heimdall's JWTs | HTTP, in cluster | None | Exists |
| Datadog agent | Traces | OTLP over HTTP, in cluster | None | Exists |

Self Serve's planned reads from query-service do not pass through this service. They go through
the gateway like every other call, and are in the diagram because they replace lists this service
serves today (see [Lists](#lists)).

### Jobs owned by this repo

| Job | Runs | Calls |
|---|---|---|
| `migrate` | Helm hook, before each install and upgrade | PostgreSQL |
| `approver-admin sync` | Helm hook, after each install and upgrade | PostgreSQL. The relay then publishes the membership changes |
| `program-funding-stats-sync` | Every hour | Ledger API, PostgreSQL |
| `term-status` | Four times a day | PostgreSQL |
| `program-project-sync` | Weekly | project-service, PostgreSQL |
| `prerequisite-reminder` | Daily | PostgreSQL, email-service |

**Migrations run in a Helm hook, not at application startup.** This is an exception to the platform
position that a service migrates when it starts. The hook runs once per release, before any new
pod starts, so several replicas never race to change the schema. If it fails, the rollout stops
and the old pods keep serving. Crowdfunding deploys the same way.

## Inbound authentication and authorization

### How a request is authenticated

1. Self Serve sends the user's Auth0 access token to the gateway.
2. Heimdall validates the token. For a route that allows visitors, a request with no token becomes
   the anonymous principal `_anonymous`.
3. Heimdall checks the route's rule against OpenFGA (next section).
4. Heimdall signs a new JWT for this service and forwards the request. The `principal` claim is
   the user's LF username. The user's Auth0 token stops at Heimdall.
5. The API validates that JWT. On a route that needs a signed-in user it then finds the
   caller's `users` row by LF username and answers `401` when there is none. Public routes skip
   that lookup, and a machine client has no row. `PUT /mentorship/v1/me` creates the row; Self
   Serve calls it once per login.

**The interim path skips steps 1 to 4.** The public site's server calls the API's Kubernetes
Service directly, with no token. The API treats any request with no `Authorization` header as
anonymous: routes that need a user answer `401`, and public routes return published programs and
publicly listable profiles only (an unpublished program is a `404`). No NetworkPolicy limits who
in the cluster can do the same. Planned: the public site calls the gateway, the API refuses
requests that carry no Heimdall JWT, and a NetworkPolicy admits only the gateway
([#225](https://github.com/linuxfoundation/lfx-mentorship/issues/225)).

**The path prefix is interim.** Paths start with `/mentorship/v1`, with generic entity names
beneath it (`/programs`, `/applications`, `/tasks`). Planned, with no date: entity paths at the
API root with globally unique names, for example `/mentorship_programs/{uid}`, which is the
platform position.

### OpenFGA types and relations

Mentorship expects these types in the platform model. The model file lives in lfx-v2-helm.

```
type project   # owned by project-service; Mentorship only reads these two relations
  define mentorship_program_admin: [user]
  define mentorship_program_creator: writer_guard or mentorship_program_admin

type mentorship_approver_team
  define member: [user]

type mentorship_program
  define project: [project]
  define writer: [user] or writer_guard from project or mentorship_program_admin from project
  define mentor: [user]
  define manager: writer or mentor
  define global_mentorship_approver: [mentorship_approver_team#member]
  define approver: global_mentorship_approver
  define auditor: [user] or approver or writer or auditor_guard from project
  define viewer: [user:*] or auditor

type mentorship_application
  define mentorship_program: [mentorship_program]
  define mentee: [user]
  define manager: writer from mentorship_program
  define writer: mentee or manager
  define reviewer: manager or mentor from mentorship_program
  define auditor: writer or reviewer

type mentorship_task
  define mentorship_application: [mentorship_application]
  define assignee: [user]
  define manager: reviewer from mentorship_application
  define auditor: assignee or manager
```

Tuples this service writes, all through fga-sync, with LF usernames as subjects:

| Object | Tuples |
|---|---|
| `mentorship_program` | `project` (its LF project), `writer` (approved Program Admins), `mentor` (approved mentors), `global_mentorship_approver` (the approver team), and `viewer` for `user:*` only while the program is published |
| `mentorship_application` | `mentorship_program` (its program), `mentee` (the applicant) |
| `mentorship_task` | `mentorship_application` (its application), `assignee` (the mentee) |
| `mentorship_approver_team:global` | `member` (each approver) |

Notes on the model:

- **Program Admins on a project.** `project#mentorship_program_admin` lets someone manage every
  program of one project without being a project writer. project-service stores it, publishes it
  and exposes it in the project's permission settings. Mentorship writes no tuple on `project`.
- **Approvers.** Today the approvers are the members of `mentorship_approver_team:global`, a type
  Mentorship owns. The roster is a list of LF usernames in the service's deployment values, and a
  Job copies it to the database after each deploy. Planned: the approvers become a platform
  `team:` that LFX Product Support manages, each program grants that team
  `global_mentorship_approver`, and the own type, the roster and the Job are removed
  ([#448](https://github.com/linuxfoundation/lfx-mentorship/issues/448)).
- **LF staff reach programs through the project, not through a grant on each object.** A program
  takes `writer` and `auditor` from the `writer_guard` and `auditor_guard` of its own project,
  which is where the platform's global teams are granted. Only write access goes further down: a
  program's `writer` manages its applications and their tasks. The project's auditors and the
  approvers can read a program, but not its applications or tasks. This is an exception to
  granting global teams on every object, for two reasons.
  The hop from an object to its own project is the one the platform's other project children use
  (committees, meetings, votes, surveys). And there are about 76,000 applications and 254,000
  tasks: a team grant on each would add a tuple per object and a full republish whenever a team
  grant changes. No Mentorship object needs to hide from staff individually.
- **Tasks.** A task is its own type because the API addresses a task by its own ID. Its relations
  add no access that the application does not already express: the assignee is always the
  application's mentee, and a task's `manager` is the application's `reviewer`. Without the type,
  every task route would have to name the application too, so that the gateway can check it from
  the URL.

### What each route checks

Paths are under `/mentorship/v1`. Each rule checks one relation on the object named in the URL.

| Routes | Who may call | Heimdall check |
|---|---|---|
| Public lists and totals: `GET /programs`, `/programs/catalog`, `/mentors`, `/mentees`, their summaries, `/funding-stats/total`. One profile: `GET /mentors/{id}`, `/mentees/{id}`. Slug lookup: `GET /programs/resolve/{id}` | Anyone | None (`allow_all`) |
| A program page: `GET /programs/{id}` and its terms, skills, mentors, mentees, funding, donations, sponsors and logo | Anyone | `viewer` on the program |
| Apply: `POST /programs/{id}/terms/{id}/applications` | Signed in | `viewer` on the program |
| Manage a program: edit, hide, delete, skills, terms, members, mentor invitations, bulk decline | Signed in | `writer` on the program |
| Program lists for admins and mentors: applications, tasks and past mentees of a term, the management summary | Signed in | `manager` on the program |
| See who submitted a program: `GET /programs/{id}/submitter` | Signed in | `auditor` on the program |
| Approve or reject a program: `POST /programs/{id}/decision` | Signed in | `member` on `mentorship_approver_team:global`. Planned: `approver` on the program |
| A project's programs: `GET /projects/{uid}/programs` | Signed in | `mentorship_program_creator` on the project |
| Read an application and its tasks | Signed in | `auditor` on the application |
| Withdraw, reapply, contact the program's admins and mentors | Signed in | `mentee` on the application |
| Add a task, write a note or an evaluation, read the mentee's details: `GET /applications/{id}/mentee-details` | Signed in | `reviewer` on the application |
| Accept, decline or remove an application | Signed in | `manager` on the application |
| Read a task, download its file | Signed in | `auditor` on the task |
| Edit, review or delete a task | Signed in | `manager` on the task |
| Submit a task, upload or delete its file | Signed in | `assignee` on the task |
| The caller's own records: `/me`, `/me/profiles`, `/me/applications`, `/me/programs`, `/me/mentor-programs`, `/me/program-memberships` | Signed in | None (`allow_all`). The service takes the target from the `principal`, never from the request |
| Create a program: `POST /programs` | Signed in | None (`allow_all`) |
| Answer a mentor invitation: `/mentor-invites/{token}`, `/accept`, `/decline` | Signed in | None (`allow_all`) |
| Upload a program logo: `POST /programs/{id}/logo-upload` | Signed in | None (`allow_all`) |

### Checks the service makes itself

Heimdall authorizes the object named in the URL. The service adds only what the gateway cannot
check:

- **A child belongs to its parent.** Where a route names a parent and a child (a program and a
  term, member or skill), the rule checks the parent, and the service rejects a child that belongs
  to another parent.
- **`/me` routes act on the caller only.** The ones that take a row ID verify the row is the
  caller's.
- **State rules.** For example, only a published program accepts applications and invitations.
- **Public routes return public data only.** The public lists hold published programs and
  listable profiles. The slug lookup (`GET /programs/resolve/{id}`) answers with a program's ID
  only when the program is published or the caller submitted it, and with `404` otherwise.

Four routes have no relation to check at the gateway. Each is an exception with its own control:

| Route | Why the gateway cannot check a relation | Control |
|---|---|---|
| Create a program | The program does not exist yet, and any signed-in user may propose one | A new program is `pending`. It is not public and accepts nothing until an approver publishes it. Its LF project must exist in project-service |
| Answer a mentor invitation | The invitee holds no relation on the program yet | The signed link and the check that the caller is the invitee (see [Mentor invitation](#mentor-invitation)) |
| Upload a program logo | Self Serve uploads the logo right after it creates the program, and the creator's `writer` tuple may not have reached OpenFGA yet | The service allows the upload when the caller is the program's stored Program Admin, and otherwise asks fga-sync whether the caller holds `writer` on the program. Planned: a `writer` check at the gateway, once the tuples of a new program arrive without that delay ([#394](https://github.com/linuxfoundation/lfx-mentorship/issues/394)) |
| `/me` routes | The object is the caller | The target comes from the `principal` |

`GET /projects/{uid}/programs` is checked on the project at the gateway. When the caller asks to
include sub-projects, the service also asks fga-sync which sub-projects the caller may manage and
returns only those. A gateway rule cannot do this: it checks the one object named in the URL, and
the sub-projects are not in it. Planned: the list moves to query-service, which filters every
program by the caller's relations, and this check is removed
([#541](https://github.com/linuxfoundation/lfx-mentorship/issues/541)).

Two responses also list a mentee's applications to other programs, which the gateway does not
check:

- `GET /applications/{id}/mentee-details` is checked for `reviewer` on the one application in the
  URL. Its response lists the same mentee's applications to other programs, in every status: the
  program's name, the status, the date, and whether the prerequisite tasks are done.
- `GET /programs/{id}/applications` is checked for `manager` on the program. Each row lists the
  applicant's applications to other programs that are pending, accepted or ended: the program's
  name and the status. Declined and withdrawn ones are left out.

The service returns these lists to every caller who passes the check on the first application
or program. A note or an evaluation from another program is never returned. This is an exception
to checking every entity under its own permission, and it is a product decision: the people who
review a mentee see where else that mentee applied. The Mentorship product manager approved it
on 2026-12-28, in the story that added the mentee details and kept the list in the applicant
rows ([#556](https://github.com/linuxfoundation/lfx-mentorship/issues/556)). The mentee profile
form tells mentees that the Program Admins and mentors of the programs they apply to see the
other programs they applied to. Self Serve cannot build the lists from routes that each check
their own application: a reviewer holds no relation on an application to a program they do not
manage or mentor.

### Lists

Platform rule: a service serves single objects, and lists come from query-service, which filters
every result by the caller's OpenFGA relations.

| Lists | Served by | Status |
|---|---|---|
| Public lists: programs, the catalog, mentors, mentees, totals, and the public parts of a program page | This service | Exists, and stays. They are an exception: every row is public, so there is nothing for OpenFGA to filter; the catalog is sorted by term dates that are computed at read time; and moving them would put mentee and mentor profiles into the platform-wide search index |
| Lists under one program or application that the gateway has already checked: applications, tasks, past mentees, members, terms | This service | Exists. Planned: query-service |
| The caller's own lists: `/me/applications`, `/me/programs`, `/me/mentor-programs`, `/me/program-memberships` | This service | Exists. Planned: query-service. The method is not settled: only approved members hold a grant, so a list built from the caller's direct grants would miss invited, requested, declined and withdrawn memberships ([#541](https://github.com/linuxfoundation/lfx-mentorship/issues/541)) |
| A project's programs | This service | Exists. Planned: query-service |

Indexed resource types, published by this service today:

| Type | Read relation on the document | Public |
|---|---|---|
| `mentorship_program` | `viewer` on the program | Only while published |
| `mentorship_application` | `auditor` on the application | No |
| `mentorship_task` | `auditor` on the task | No |

Before Self Serve can read its lists from query-service, the documents must carry what the lists
show: term dates and counts per program. Application documents hold the applicant's user ID, not
a name or an email, so a list of applicants also needs a source for display names.

Only programs, applications and tasks have search documents. A list of anything else can move
only after its type is indexed. The planned change history adds documents for terms and program
members ([#494](https://github.com/linuxfoundation/lfx-mentorship/issues/494)).

### Local authentication bypass

For local development the API can skip JWT validation and run every request as a fixed principal.
It needs two environment variables together: `DISABLED_MOCK_LOCAL_PRINCIPAL` (the principal) and
`ALLOW_MOCK_LOCAL_PRINCIPAL_BYPASS=true`. The API refuses to start with the first and not the
second. The Helm chart refuses to render if either is set, unless `allowLocalAuthBypass=true` is
passed, which no deployed values file does. These two layers are the whole control today.
Planned: the binary also refuses to start with the bypass when Heimdall validation is configured,
which it is in every deployed environment
([#225](https://github.com/linuxfoundation/lfx-mentorship/issues/225)).

## Outbound credentials

Every outbound call uses the service's own authority. The service never forwards a user's token:
the Heimdall JWT is valid for this service only and stops here. User data still leaves the
service, as data and never as a credential: LF usernames in tuples and access checks, a username
or an email address in auth-service lookups, the recipient's address and names in emails, and user
IDs in index documents.

| Credential | Used for | What it allows | How it reaches the service | Rotation |
|---|---|---|---|---|
| Database password, role `mentorship` | PostgreSQL | The `mentorship` database | lfx-v2-opentofu creates the database and the role and stores the credential in AWS Secrets Manager. External Secrets Operator copies it to a Kubernetes Secret and re-reads it every 10 minutes. Pods read it as environment variables and restart when it changes | Automatic, every 30 days, by AWS Secrets Manager (set in lfx-v2-opentofu) |
| IAM role `lfx-mentorship-backend` | S3 | Read, write and delete objects in the two Mentorship buckets | IRSA: the pod's service account gets short-lived AWS credentials. Nothing is stored | Automatic |
| `INDEXER_SERVICE_TOKEN` | Index messages | The indexer accepts a message that carries it | 1Password, then lfx-secrets-management, AWS Secrets Manager, External Secrets Operator and the Kubernetes Secret | By hand, with no schedule. It is a long-lived token that other first-party services also hold. Planned: replaced by the Heimdall-issued token described below |
| `LEDGER_API_KEY` | Ledger API | Reading transactions. The Crowdfunding backend uses the same key | The same chain | By hand, with no schedule. The Ledger accepts only API keys today, not a federated or signed-JWT credential |
| `MENTOR_INVITE_SECRET` | Signing mentor invitation links (HMAC-SHA256). It is never sent anywhere | Creating and verifying links | The same chain. The API refuses to start without it | By hand, with no schedule. Rotating it voids every open invitation link |
| None | NATS | The platform's NATS accepts any connection from inside the cluster, so this service can publish or request on any subject. That holds for every service on the platform | — | — |
| None | Crowdfunding API, Heimdall JWKS, Datadog agent | Public or in-cluster reads and telemetry | — | — |

The planned change history relay will present a Heimdall-issued token for
`lfx-mentorship@clients`. Nothing on the platform issues such a token today. The platform team's
open proposal is one Heimdall rule that exchanges a service's Kubernetes service-account token
for a short-lived Heimdall JWT, with the principal and the audience fixed per service account
([lfx-v2-helm#199](https://github.com/linuxfoundation/lfx-v2-helm/pull/199)). The relay will ask for
a new token when the old one expires, so no long-lived token is stored
([#506](https://github.com/linuxfoundation/lfx-mentorship/issues/506)). The service will not hold
the Heimdall signing key. Once the token exists, the search document relay presents it too, and
`INDEXER_SERVICE_TOKEN` is removed.

## Flows

### Writes and the two outboxes

A database commit and a NATS publish cannot be made atomic, so every change that affects access
or search goes through an outbox.

```mermaid
sequenceDiagram
    participant C as Caller, through Heimdall
    participant API as Mentorship API
    participant PG as PostgreSQL
    participant R as Relays, in each API pod
    participant JS as NATS JetStream
    participant F as fga-sync
    participant I as indexer-service

    C->>API: write, for example accept an application
    API->>PG: one transaction: change the rows, mark the object in fga_outbox, store a document in index_outbox
    API-->>C: 200
    par FGA relay, every second
        R->>PG: claim pending markers
        R->>PG: read the object's current rows
        R->>JS: publish lfx.fga-sync.* with the object's full current access
        JS-->>R: acknowledged
        R->>PG: delete the marker if the object has not changed since the claim
    and Index relay, every second
        R->>PG: claim pending documents
        R->>JS: publish lfx.index.* with the stored document and the service token
        JS-->>R: acknowledged
        R->>PG: mark the document sent if it has not been replaced since the claim
    end
    JS->>F: deliver, one message at a time, in stream order
    F->>F: write the tuples to OpenFGA
    JS->>I: deliver
    I->>I: write the document to the search index
```

Rules:

- **What an FGA marker means.** A marker says "this object's access changed". It holds no
  payload. The relay builds the message from the rows as they are when it sends, and the message
  carries the object's full access (`update_access`). Changes to one mentor or approver are sent
  as `member_put` or `member_remove`, also decided from the current rows.
- **Ordering.** Because each message carries the full current state, the last message sent for
  an object is correct whatever was sent before it. fga-sync applies all four subjects in one
  global order.
- **No order between the two relays.** The FGA relay and the index relay run independently. A
  document can reach the search index before its tuples reach OpenFGA, or after. query-service
  checks access when it answers, so a private document that arrives first is not shown to
  someone whose tuple has not arrived yet.
- **Duplicates.** Sending the same state twice is harmless: fga-sync replaces an object's tuples
  and ignores a tuple that is already there.
- **Late events.** A retry never replays an old payload. A marker retried after a later removal
  sends the state with the removal applied, so a retry cannot give back access that was taken
  away. The one exception is the stalled relay described under concurrent writes below. A change
  that arrives while a marker is being sent leaves the marker in place for another pass.
- **Deletes.** Deleting a program, application or task queues `delete_access` for it and for
  every application and task beneath it, plus an index delete. The marker keeps the object's key
  after the row is gone.
- **Failure.** A failed publish is retried after one minute. After ten attempts the marker stays
  in the table as a dead letter with its last error, and a counter reports it. An operator fixes
  the cause and puts that one marker back in the queue with the `outbox-repair` command. Nothing
  is dropped silently, and nothing republishes everything on a timer. A member with no LF
  username cannot be put in a tuple, so that marker fails and becomes a dead letter.
- **Index documents.** `index_outbox` holds one row per object: the latest document, built in
  the same transaction as the change. A later change replaces the stored document, so an older
  document never waits in the queue behind a newer one. Retries and dead letters work as for FGA
  markers. Once JetStream has acknowledged a message, redelivery is the stream's job, and the
  order in which documents are applied is indexer-service's. Without the service token the relay
  sends nothing and the documents wait.
- **Concurrent writes and old values.** A document row is unique per object. Access markers are
  of two kinds: one per object for a whole-object change, and one per object, relation and LF
  username for a membership change, so several markers can wait for one program. Every row
  carries a generation number that each change raises. Relays in different pods claim rows with
  `FOR UPDATE SKIP LOCKED`, so two relays do not send the same row at once. For access markers a
  relay also takes a lock per object, skips an object that already has a marker in flight, and
  takes one marker per object in a batch, so two messages about one object are never sent at the
  same time. After a publish, the relay clears the row only if the generation is still the one
  it claimed. If a change landed in between, the row stays queued and the next pass sends the
  newer state, so an older value is followed by the newer one and never the other way round. One
  gap remains. A relay that claims a row and then stalls for more than five minutes loses its
  claim to another relay. If it wakes up and publishes anyway, its older message can arrive
  after the newer one. For a search document that means stale data. For access it can put back
  a tuple that a later change removed. Nothing detects this; the next change to that object
  corrects it.
- **Delay.** Tuples and documents arrive after the API has answered, usually within seconds. To
  keep the next request from being denied, the API waits up to 10 seconds after it creates a
  program or an application, until fga-sync reports the creator's tuple, and then answers. If the
  wait runs out it answers anyway.
- **Synchronization tactics.** Tuples and documents are derived from PostgreSQL.
  - *Event-driven refresh:* every change queues its own marker and document, as above. It is the
    only tactic that runs on its own.
  - *Backfill:* the legacy import queued a marker and a document for every imported object, and
    one-off data scripts do the same for the objects they change, through the same outboxes.
  - *Convergence repair:* none. Nothing compares OpenFGA or the search index with PostgreSQL, and
    no command republishes every object. An operator can requeue a single dead letter.

  This covers every change the service makes: PostgreSQL is the only source of these tuples and
  documents, each write queues in its own transaction, and a failure stays visible as a dead
  letter. It does not cover a tuple or a document that is lost or changed outside the service.
  Repairing that needs a republish of every object, which does not exist.

### Mentor invitation

A Program Admin invites a mentor by LF account or by email address. The invitee answers from a
link in an email, so the link travels outside Self Serve.

```mermaid
sequenceDiagram
    actor PA as Program Admin
    participant SS as Self Serve
    participant H as Heimdall
    participant API as Mentorship API
    participant AS as auth-service
    participant E as email-service
    actor M as Invitee

    PA->>SS: invite a person or an email address
    SS->>H: POST /programs/{id}/members, with the admin's token
    H->>API: forward if the admin holds writer on the program
    API->>AS: find the LF account, if there is one
    API->>API: store the invitation, status invited
    API-)E: email with one link to accept or decline in Self Serve
    E-)M: email
    M->>SS: open the link and sign in
    SS->>H: POST /mentor-invites/{token}/accept, with the invitee's token
    H->>API: forward, signed-in callers only
    API->>API: check the signature, that the invitation is open, and that the caller is the invitee
    API->>AS: for an email invitation, check that the caller owns the invited address
    API->>API: one transaction: approve the mentor and queue the mentor tuple
    API-->>SS: 200
    API-)E: email to the Program Admins
```

| Question | Answer |
|---|---|
| Audience | One person: the invited LF account, or the owner of the invited email address |
| What the link can do | Show the program's name, accept, or decline. One invitation on one program, nothing else |
| What the link contains | The program ID and either the invitee's user ID or the invitation's row ID, signed with HMAC-SHA256. The payload is readable and holds nothing else |
| Recipient binding | The caller must be signed in. For an account invitation, the caller must be the user named in the link. For an email invitation, auth-service must confirm that the invited address is a verified address of the caller's LF account |
| A leaked link | A caller who is not signed in gets `401` at the gateway. Anyone signed in as someone else gets `403` and learns nothing. The link is not a credential: it works only together with the invitee's own sign-in |
| Expiry | None. The link works only while the invitation is open. After an accept, a decline, a revoke or a removal it answers `400` |
| Revocation | The Program Admin revokes or removes the invitation, and the link stops working because the invitation is closed. The link itself is not cancelled. An account invitation's link signs the program and the user, so it works again whenever the admin invites the same person again. An email invitation's link signs the invitation's row: it works again when the admin invites the address again after a revoke or a decline, and it stays dead after a removal, because the new invitation is a new row. Rotating `MENTOR_INVITE_SECRET` voids every link at once |
| Who can send | A caller with `writer` on a published program. A program is published only after LF staff approve it |
| Limits on sending | One open invitation per person or address per program. Every email goes through email-service at a capped send rate and is copied to a staff inbox. Inviting again resends the email. There is no cooldown on that, and no cap on how many people one program invites. This is an accepted risk: only a Program Admin of a program that LF staff approved can send, the email is a fixed template, and it names the admin who sent it. The contact form and the completion letter do have a cooldown, because any mentee can use them |
| Finding the invitee | Today the picker (`GET /programs/{id}/mentor-candidates`, `writer` on a published program) returns the LF username, name and picture of Mentorship users whose name or username matches, and of the LF account whose username or verified email is exactly the search text. The first part reaches every Mentorship user, applicants included. The second tells an admin whether an LF account exists. Planned ([#540](https://github.com/linuxfoundation/lfx-mentorship/issues/540)): the picker searches only the public mentor directory; for anyone else the admin invites an exact email address or LF username and learns about the account only from the invitation itself |
| Partial failure: the email is not sent | The invitation exists and shows as invited. The admin invites again to resend |
| Partial failure: auth-service is down | An email invitation cannot be accepted and answers `503`. Nothing changes, and the invitee tries again later |
| Partial failure: the tuple is late | The mentor is approved in one transaction together with the outbox marker. Until fga-sync applies it, the gateway denies the mentor's routes. The outbox rules above apply |
| Partial failure: the admin email fails | It is logged. The acceptance stands |

## Data held

### PostgreSQL

Database `mentorship`, schema `mentorship`, on the shared LFX v2 RDS instance. lfx-v2-opentofu
provisions the database, its role and the Fivetran grants. Backup and retention are the common
platform ones.

| Data | Sensitive content |
|---|---|
| `users`: one row per person, keyed by a UUID | LF username, email, name, picture URL |
| `user_profiles`: mentee and mentor profiles | Mentee profiles hold phone, address, demographic and socioeconomic answers |
| `programs`, `program_terms`, `program_skills`, `program_members` | Invitations by email hold the invited address |
| `applications`, `tasks` | Reviewer notes and evaluations; the keys of submitted files |
| `mentorship_approver_team_members` | The approvers' LF usernames |
| `program_funding_stats` | None. A cache of Ledger totals, rebuilt every hour |
| Outboxes, relay bookkeeping and send logs: `fga_outbox`, `index_outbox`, `object_deletions`, `audit_outbox`, `audit_resource_revisions`, `audit_program_refreshes`, `contact_message_sends`, `completion_letter_sends` | LF usernames in markers, and copies of index documents waiting to be sent. The stored `authorization` header is redacted. The `audit_*` tables belong to the planned change history, which is switched off |
| `quarantined_tasks` | Imported legacy tasks with no matching application. No route serves them |

Not stored: passwords, Auth0 tokens, Heimdall JWTs and payment data. A profile has no resume
field. A resume that a program asks for as a prerequisite is a task file in the attachments
bucket.

Deletion:

- A user can delete their own row only while nothing else refers to it, such as a membership,
  an application or a task. The profiles go with it. A profile picture stays in the logos bucket
  (see [S3](#s3)).
- Deleting a program removes its terms, members, applications and tasks, their tuples, their
  index documents and their files.
- Nothing purges old applications, tasks or profiles on a schedule.

Fivetran copies the schema to Snowflake. The tables and columns it copies are chosen in the
Fivetran dashboard, and the Snowflake models are owned by lf-dbt.

### S3

| Bucket | Holds | Access |
|---|---|---|
| `lfx-v2-mentorship-logos-public-<env>` | Program logos and profile pictures. Nothing sensitive | The bucket is private. CloudFront serves it publicly. Every upload gets a new key. Uploads go through the API, up to 2 MB |
| `lfx-v2-mentorship-attachments-<env>` | Files that mentees submit for tasks. These can be personal | Private, with no CDN. Upload and download go through the API only (`assignee` to upload, `auditor` on the task to download), up to 20 MB |

lfx-v2-opentofu provisions both buckets, CloudFront and the IAM role, the standard platform way.
Old object versions expire after 30 days. When a row drops a program logo or a task file, the
same transaction queues the file in `object_deletions`, and a relay deletes it from S3 and retries
on failure. Profile pictures are not covered. They are copies imported from the legacy system,
and deleting a user or a profile removes the rows but leaves the picture in the bucket. Nothing
deletes these objects.

### The user key

The user key is the LF username. It is the `principal` in the Heimdall JWT, the subject of every
tuple (`user:{lfid}`), and unique in `users` without regard to letter case.

- **Legacy users.** The import kept each legacy user's ID and the LF username the legacy system
  had for them. A sign-in finds its row by LF username. An imported row with no LF username is
  never matched to a sign-in.
- **Why the API exposes `user_id`.** Rows refer to a person by the UUID, and public pages address
  a mentor or mentee by it (`/mentors/{id}`). The public mentor and mentee responses carry the
  `user_id`, name, picture and profile text, and no LF username or email address. A public program
  response does carry the LF username of the person who submitted the program. Planned: the field
  is removed, and the submitter is served only by the route that checks `auditor` on the program
  ([#553](https://github.com/linuxfoundation/lfx-mentorship/issues/553)).
- **Why the service keeps a copy of name, email and picture.** Public pages list many mentors and
  mentees to visitors who have no token, and auth-service answers for one account per request.
  Reminder emails are sent by a job, with no user present. Imported profiles also hold names and
  pictures that the LF directory does not have.
- **How the copy stays fresh.** At each Self Serve login, `PUT /me` replaces the name and picture
  with the LF directory's, and the email with the verified one from the token or else the
  directory's primary address. Someone who does not sign in keeps the old values. Planned: the
  service also refreshes a row when auth-service publishes `lfx.user_profile.updated`
  ([#436](https://github.com/linuxfoundation/lfx-mentorship/issues/436)). auth-service publishes
  that event today; this service does not consume it yet.

## What the service owns and does not own

Owns:

- The REST API under `/mentorship/v1`.
- Every tuple on `mentorship_program`, `mentorship_application`, `mentorship_task` and
  `mentorship_approver_team`. PostgreSQL is their source of truth.
- The index documents of the three indexed types.
- The `mentorship` database and the two buckets.
- The text of its emails. It renders them and email-service delivers them.

Does not own:

- The OpenFGA model file (lfx-v2-helm) or any tuple on `project` (project-service).
- LF accounts and sign-in (Auth0, auth-service, Self Serve).
- The gateway rules engine, NATS, fga-sync, the indexer and query-service.
- The Ledger and the Crowdfunding API. Crowdfunding reads Mentorship data only from Snowflake, so
  it does not depend on this service at request time. This service does call Crowdfunding at
  request time for a program's donations and sponsors, and answers `503` for those two routes
  when Crowdfunding is down.
- Self Serve's screens and the Snowflake models.

Platform capabilities and how Mentorship uses them:

| Capability | Use |
|---|---|
| query-service | Planned for every list that depends on the caller. Not for the public lists (see [Lists](#lists)) |
| email-service | Used for every email. Mentorship has no email sender of its own |
| auth-service | Used for LF account lookups |
| Platform resource history | Planned for the program change history. Mentorship adds no audit table to read from and no list route |
| Platform object storage | Used: private buckets, uploads through the API, CloudFront only for public files |
| invite-service | Not used. It sends its own email and has no decline. A mentor invitation can be accepted or declined, its state is a row in the program's member list, and most invitees already have an LF account |

## Planned changes

| Change | Tracking |
|---|---|
| The public site reads through the gateway, and the API refuses requests with no Heimdall JWT. A NetworkPolicy that admits only the gateway follows, as defence in depth | [#225](https://github.com/linuxfoundation/lfx-mentorship/issues/225), with [lfx-v2-argocd#1852](https://github.com/linuxfoundation/lfx-v2-argocd/pull/1852) and [lfx-v2-argocd#1853](https://github.com/linuxfoundation/lfx-v2-argocd/pull/1853) for dev |
| Approvers become a platform team | [#448](https://github.com/linuxfoundation/lfx-mentorship/issues/448) |
| Program change history through the platform's resource history | [#494](https://github.com/linuxfoundation/lfx-mentorship/issues/494) |
| User rows refresh on `lfx.user_profile.updated` | [#436](https://github.com/linuxfoundation/lfx-mentorship/issues/436) |
| Lists that depend on the caller move to query-service | [#541](https://github.com/linuxfoundation/lfx-mentorship/issues/541). The scope is agreed with the architecture team first |
| The mentor picker searches only the public mentor directory | [#540](https://github.com/linuxfoundation/lfx-mentorship/issues/540) |
| The logo upload is checked at the gateway | [#394](https://github.com/linuxfoundation/lfx-mentorship/issues/394) |
| Public program responses no longer carry the submitter's LF username | [#553](https://github.com/linuxfoundation/lfx-mentorship/issues/553) |
| A Heimdall-issued service token replaces `INDEXER_SERVICE_TOKEN` | [#506](https://github.com/linuxfoundation/lfx-mentorship/issues/506), once the platform's service-token rule ships ([lfx-v2-helm#199](https://github.com/linuxfoundation/lfx-v2-helm/pull/199)) |
| The binary refuses the local authentication bypass when Heimdall validation is configured | [#225](https://github.com/linuxfoundation/lfx-mentorship/issues/225) |
| API paths move to entity names at the API root | Not scheduled |
