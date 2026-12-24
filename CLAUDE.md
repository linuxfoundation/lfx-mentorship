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

Before creating or updating a PR, review the entire diff and verify:

- **Clean code** — no dead code, no debug artifacts, no unnecessary complexity
- **No over-engineering** — solve the problem at hand, not hypothetical future problems
- **Best practices** — idiomatic Go, consistent with existing patterns in this repo; use named constants for repeated string/numeric values (error codes, status values, source names, event types) rather than inline literals — see **Code Style** above
- **Tests** — every non-trivial behavior is covered; error paths tested alongside happy paths
- **Clear architecture** — interfaces, packages, and responsibilities are well-defined and easy to follow
- **Terminology** — no banned terms (see **Terminology** above)
- **User docs** — updated or linked, or the PR says "No user docs impact" and why (see **Keep the user docs current** above)

## Status

Implementation in progress. The backend (Go + Chi under `backend/`, Postgres schema in `backend/db/migrations/`) and the Nuxt public site under `frontend/` both build, containerize, and have Helm charts. Run `make build`, `make test`, `make lint`, and `make license-check` from `backend/`.

Dev and prod are deployed — see **Deployment** above. The API sits behind the LFX v2 gateway: Heimdall authorizes each route against OpenFGA, and the backend accepts only Heimdall-issued JWTs. Rollout status and open items are in `docs/heimdall-fga-implementation.md` and `docs/rewrite/blockers.md`.

Tracking: [linuxfoundation/lfx-self-serve#1526](https://github.com/linuxfoundation/lfx-self-serve/issues/1526).
