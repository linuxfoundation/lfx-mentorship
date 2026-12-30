<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

This repo hosts the LFX Mentorship platform — a Kubernetes-native rewrite of the legacy serverless Mentorship system ([jobspring](https://github.com/linuxfoundation/jobspring) backend + [lfx-mentorship-upgrade](https://github.com/linuxfoundation/lfx-mentorship-upgrade) frontend).

**Read `docs/rewrite/` before making changes** — it is the approved architecture:

- `docs/rewrite/01-current-system.md` — the legacy platform being replaced
- `docs/rewrite/02-target-architecture.md` — target architecture (start here)
- `docs/rewrite/03-migration-plan.md` — migration phases and open questions

## Conventions

- **Follow [lfx-crowdfunding](https://github.com/linuxfoundation/lfx-crowdfunding)** — it is the explicit template for this rewrite: same monorepo layout (`backend/` Go + Chi, `frontend/` Nuxt 4 BFF), same layered backend design (domain/service/handler/infrastructure), same deployment model (Helm charts in-repo, ArgoCD GitOps). When unsure how to structure something, look at how lfx-crowdfunding does it.
- **License headers**: every file needs the MIT/SPDX header (`Copyright The Linux Foundation and each contributor to LFX.` / `SPDX-License-Identifier: MIT`) — enforced by CI.
- **DCO**: sign off every commit (`git commit --signoff`) — enforced by CI.
- **Scope**: the goal is feature parity with the legacy platform. Scope exclusions (employer portal, Elasticsearch, a Mentorship-owned email sender, and others) are listed in `docs/rewrite/02-target-architecture.md` — do not reintroduce them. Transactional email goes through [lfx-v2-email-service](https://github.com/linuxfoundation/lfx-v2-email-service) over NATS; never add a Mandrill, SES, or SendGrid client here.

## Architecture

Monorepo: Go backend + Nuxt frontend, following the lfx-crowdfunding layout.

```
backend/          Go 1.26 · Chi v5 · pgx v5 (Postgres) · OpenTelemetry
  cmd/            entrypoint
  internal/
    domain/       models + repository interfaces + sentinel errors
    service/      business logic and validation
    handler/      HTTP handlers, routing, error mapping
    infrastructure/  Postgres repository implementations
  db/migrations/  SQL schema (source of truth for CHECK constraints)
  charts/         Helm chart
  Dockerfile      distroless image — mentorship-api, migrate, funding-stats-sync
frontend/         Nuxt 4 · Vue 3 · TypeScript
  charts/         Helm chart
  Dockerfile      Nitro server image
specs/            feature specs and task lists
```

**Layering rule**: `handler` → `service` → `domain` (interfaces) ← `infrastructure`. Handlers do no business logic; services never touch SQL; repositories return domain models, not driver types. `domain` imports nothing from the other layers. Services reach `infrastructure` only through the interfaces `domain` declares — the one exception is `infrastructure/auth`, a stateless token helper.

**Errors**: services return sentinel errors from `internal/domain` wrapped with `%w`. Not-found is per entity (`ErrUserNotFound`, `ErrProgramNotFound`, `ErrApplicationNotFound`, …); the rest are shared (`ErrInvalidInput`, `ErrIneligible`, `ErrConflict`, `ErrInvalidStateTransition`, `ErrStateLocked`, `ErrForbidden`, `ErrUnauthorized`, `ErrUpstreamUnavailable`). `handler.Error` maps them, plus Postgres SQLSTATEs, to HTTP status codes — `internal/handler/respond.go` is the single place status codes are decided, so add new mappings there rather than writing status codes in handlers.

**User docs** — the guides served at `/docs` on the public site live in `frontend/docs/user/` (one `index.md` per page, with frontmatter), not at the repo root as in lfx-crowdfunding: the frontend image is built from `frontend/`, so the docs must sit inside it to ship. Support syncs this folder into Intercom as the "LFX Mentorship" collection, so keep the path stable.

**Keep the user docs current** — a change that alters what a user sees or can do updates the matching article in the same PR: `frontend/docs/user/` here for the public site and the FAQs, `docs/user/mentorship/` in [lfx-self-serve](https://github.com/linuxfoundation/lfx-self-serve) for Self Serve screens (that repo's `.claude/rules/development-rules.md` covers its own PRs). A backend change surfaced in Self Serve links the Self Serve PR that carries the docs, and still checks the FAQs here. State it in the PR description: the doc files changed, the linked PR, or "No user docs impact" with a one-line reason. A feature still behind a flag is not documented as available.

**Commands** — from `backend/`: `make build`, `make test`, `make lint`, `make license-check`, `make db-migrate`. From `frontend/`: `pnpm dev`, `pnpm build`, `pnpm lint`, `pnpm format:check`, `pnpm test:e2e:smoke` and `pnpm test:e2e:journey` (Playwright against a deployed environment — see `frontend/e2e/README.md`). The frontend is pnpm-only and needs **Node 22+** (the toolchain uses `node:sqlite`, which Node 20 does not have).

## Deployment

Both services ship as container images and Helm charts, deployed to the LFX v2 cluster by ArgoCD from [lfx-v2-argocd](https://github.com/linuxfoundation/lfx-v2-argocd) (`values/{global,dev,prod}/lfx-mentorship-{backend,frontend}.yaml`). A push to `main` publishes `:development` images that dev tracks by digest; a `v*.*.*` tag publishes semver images and signed OCI charts, which prod pins.

- **Base images are digest-pinned** — Chainguard Go to build, `gcr.io/distroless/static-debian12:nonroot` to run. Distroless has no shell and already ships CA certificates; keep it that way rather than reaching for alpine to install packages. It runs as uid 65532, matching the charts' `securityContext`.
- **Migrations run automatically** as a Helm `pre-install`/`pre-upgrade` hook Job (`cmd/migrate`, embedding `db/migrations` via `iofs`), so schema changes land before new pods serve traffic. The hook deliberately uses the default ServiceAccount and mounts no ConfigMap — on a first install, pre-install hooks run before the chart's own ServiceAccount and ConfigMap exist.
- **`templates/validate.yaml` is the render-time guard rail.** It fails the render when required config is missing, rather than letting pods crash-loop. Add a guard there when you add required config.
- **Never set `DISABLED_MOCK_LOCAL_PRINCIPAL` or `ALLOW_MOCK_LOCAL_PRINCIPAL_BYPASS` in a deployed environment** — together they disable authentication entirely. The chart refuses to render unless `allowLocalAuthBypass=true` is passed explicitly, which is for local kind/minikube only and must never appear in an ArgoCD values file.
- **Secrets** come from AWS Secrets Manager via External Secrets Operator, synced from 1Password by [lfx-secrets-management](https://github.com/linuxfoundation/lfx-secrets-management). RDS credentials are CloudOps-managed under `/cloudops/rds-managed/lfx-v2/mentorship` and referenced directly. Never commit a secret value to any repo.

## Terminology

The legacy platform used inconsistent vocabulary for the same concepts. The rewrite standardises it. **These terms are banned in new code, comments, docs, tests, and UI copy:**

| Do not use | Use instead | Why |
|---|---|---|
| `maintainer` | **Program Admin** (`program_admin` in code/schema) | "Maintainer" means an upstream project maintainer elsewhere in LFX; here the role administers a mentorship program. The `program_members.member_type` column already encodes `program_admin`. |
| `apprentice` | **mentee** | Legacy synonym for the same role. The schema, API, and product copy all use "mentee". |

Two further rules on status vocabulary:

- **`declined` is the shared term for a turned-down application**, for both mentor and mentee roles — `applications` unifies them via a `role` column, so the status vocabulary must not fork by role.
- **`rejected` is reserved for `ProgramStatus`** (program moderation) and must not be reused for applications or members.

The one exception: `docs/rewrite/01-current-system.md` and other passages *describing the legacy system* may use the old terms where they are historically accurate. Do not rewrite history — the ban applies to anything describing the new system.

**User-facing names** (UI copy, emails, user docs), as confirmed by the PM in [#lfx-mentorship-rewrite](https://linuxfoundation.slack.com/archives/C0BK7NQ3Q6Q/p1795118785403879): the sign-in account is the **LF account** and its username the **LF username** (`lfid` stays in code and the API); the shared profile is the **LFX profile**; the role profiles are the **mentee profile** and **mentor profile**, and their text is the **Introduction** (the LFX profile has its own "About Me"). Do not write "LFX account", "LF ID", "Linux Foundation ID" or "Mentorship account".

## Code Style

Status, role, and category fields are **named string types with constants and an `IsValid()` method**, not plain `string` (see `internal/domain/models/`). When adding a field backed by a fixed set of values:

- Define the type and its constants alongside the model, mirroring `ProgramStatus` in `program.go`.
- Keep every constant in sync with the column's `CHECK` constraint in `backend/db/migrations/`.
- **Validate external input at the service boundary** with `IsValid()`, returning `domain.ErrInvalidInput`. Do not rely on the database constraint alone — several denormalised columns have no constraint, and a constraint violation yields a generic message rather than one naming the field.

## PR Self-Review Checklist

Before creating a PR, review the entire diff and verify the points below. When updating one, check only your new changes against them; this self-check is not a local review round (see **Post-PR review** below).

- **Clean code** — no dead code, no debug artifacts, no unnecessary complexity
- **No over-engineering** — solve the problem at hand, not hypothetical future problems
- **Best practices** — idiomatic Go, consistent with existing patterns in this repo; use named constants for repeated string/numeric values (error codes, status values, source names, event types) rather than inline literals — see **Code Style** above
- **Tests** — every non-trivial behavior is covered; error paths tested alongside happy paths
- **Clear architecture** — interfaces, packages, and responsibilities are well-defined and easy to follow
- **Terminology** — no banned terms (see **Terminology** above)
- **User docs** — updated or linked, or the PR says "No user docs impact" and why (see **Keep the user docs current** above)

## Pre-PR review

> **IMPORTANT — follow this exactly.** When the implementation is complete
> and committed and you are about to open a PR:
>
> 1. **Review once.** Load `/lfx-skills:lfx-pre-pr-review` with the Skill
>    tool and follow it: it tells you how to launch the reviewers. You run
>    **one** review round of the whole branch and land **all accepted
>    findings in exactly one fix commit** (none if there is nothing to fix).
>    Do not work from memory: **load the skill before launching the
>    reviewers**.
> 2. **Preflight.** Run the `Preflight` checks below and make them pass. They
>    are deterministic checks, not a review: fix what they report in its own
>    commit(s), as many as it takes, and rerun them — never the reviewers.
> 3. **Open the PR.** From then on there are **no local reviews of any
>    kind** — iterate only on the PR's bot and human feedback, still running
>    tests and checks. See **Post-PR review** below.

- KB review skill: `none`
- Preflight: the commands below, for each side the branch changes. They mirror `.github/workflows/ci-backend.yml` and `ci-frontend.yml`; update both together.
  - `backend/`: `make license-check`, `make lint`, `make test`, `make build`, then the database suites, which CI runs on every backend change:
    - `make test-integration` and `make test-e2e`, with `TEST_DATABASE_DSN` set. Both apply the migrations themselves.
    - Then `python -m pytest -q` from `backend/db/scripts/`, with `MIGRATION_TEST_PG_DSN` set to the same database, which now has the migrations. Use a virtualenv with the `pytest`, `boto3` and `psycopg2-binary` versions pinned in `ci-backend.yml`. Without the DSN the database tests are skipped, not passed.
  - `frontend/`: `pnpm lint`, `pnpm format:check`, `pnpm test`, `pnpm build`.
  - Every branch: `git log --format='%h %G? %(trailers:key=Signed-off-by)' origin/main..HEAD` shows a good signature (`G`) and a sign-off on every commit.

Point these DSNs at a throwaway local database, never a shared or port-forwarded one: the suites truncate its tables, and nothing checks the host first.

If a check cannot run on your machine, say so in the PR description instead of reporting it as passed.

## Post-PR review

Once the PR exists, never run a local review of any kind (see **Pre-PR review** above). PR iteration uses Copilot and every other configured GitHub code-review agent/bot.

1. After every push, wait for the configured GitHub reviewers to finish reviewing the current head, then enumerate every unresolved review thread. Collect compatible feedback into a batch rather than making one-comment-at-a-time commits.
2. Work in an isolated background task when safe so the developer can continue. Never allow two writers to edit the same worktree or race commits or pushes; otherwise handle the feedback synchronously.
3. Verify every finding against the current head, actual runtime/API contracts, repository guidance, and approved PR scope. Never assume a bot is correct and never silently ignore a finding.
4. For a genuine in-scope issue, make the smallest focused fix and validate it. Otherwise, tell the developer why and post an evidence-backed rebuttal. Escalate architecture, security, ownership, and excluded-surface questions instead of guessing.
5. Comment before resolving every thread. For a fix, cite the fix commit and validation evidence; for a rebuttal, give the reason and evidence. Every thread must end fixed-and-explained or rebutted-and-explained.
6. Group compatible fixes into one signed/DCO commit, push, wait for reviews on the new head, and repeat until no unresolved actionable threads remain and required checks are green.
7. Do not merge as part of this automated iteration. Merge only after a separate explicit human instruction.

## Status

Implementation in progress. The backend (Go + Chi under `backend/`, Postgres schema in `backend/db/migrations/`) and the Nuxt public site under `frontend/` both build, containerize, and have Helm charts. Run `make build`, `make test`, `make lint`, and `make license-check` from `backend/`.

Dev and prod are deployed — see **Deployment** above. The API sits behind the LFX v2 gateway: Heimdall authorizes each route against OpenFGA, and the backend accepts only Heimdall-issued JWTs. Rollout status and open items are in `docs/heimdall-fga-implementation.md` and `docs/rewrite/blockers.md`.

Tracking: [linuxfoundation/lfx-self-serve#1526](https://github.com/linuxfoundation/lfx-self-serve/issues/1526).
