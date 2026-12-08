<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# Contract: Mentorship audit configuration (operators and ArgoCD values)

These are the backend environment variables and chart values for the audit feature. Everything
is off by default, so deploying the code changes nothing until #502 switches it on. Each new
required combination gets a guard in `charts/lfx-mentorship-backend/templates/validate.yaml`.

| Env var | Chart value | Default | Meaning |
|---|---|---|---|
| `AUDIT_CAPTURE_ENABLED` | `audit.captureEnabled` | `false` | Writes to the three types append audit events. `mentorship_program` stops using `index_outbox` |
| `AUDIT_BACKFILL_DISPATCH_ENABLED` | `audit.backfillDispatchEnabled` | `false` | The relay delivers `backfill` rows only |
| `AUDIT_MUTATION_DISPATCH_ENABLED` | `audit.mutationDispatchEnabled` | `false` | The relay delivers all origins, backfill rows first |
| `AUDIT_WRITES_PAUSED` | `audit.writesPaused` | `false` | Writes to the three types return 503 with `Retry-After: 300`. The `term-status` CronJob exits without changes |
| `AUDIT_TOKEN_FILE` | `audit.tokenSecretName`, `audit.tokenSecretKey` (default `authorization`) | unset | Path to the mounted Heimdall service token (#506), read at each delivery |
| `AUDIT_SERVICE_ACTOR` | `audit.serviceActor` | unset | Client name for background actors (`service:<value>`). It must equal the token's principal without `@clients` |
| `AUDIT_RELAY_MAX_ATTEMPTS` | `audit.relayMaxAttempts` | `10` | Attempts before `dead_letter` |
| `AUDIT_RELAY_INTERVAL` | `audit.relayInterval` | `1s` | Relay poll interval |
| `AUDIT_OUTBOX_RETENTION` | `audit.outboxRetention` | `720h` | How long `sent` rows are kept before pruning |

## Render-time guards (`validate.yaml`)

- `captureEnabled` requires `serviceActor`.
- Either dispatch switch requires `captureEnabled` and `tokenSecretName`.
- `outboxRetention` must parse as a positive duration of at least `48h`, which is longer than the
  broker's 24-hour retention.

## Commands

| Command | Purpose |
|---|---|
| `audit-bootstrap --dry-run` | Count rows per type, and list rows whose envelope would exceed the size limit. Writes nothing |
| `audit-bootstrap` | Append one `backfill` event per existing program, term and member that has none. Safe to run again |
| `audit-bootstrap --verify` | Compare source row counts with `sent` backfill rows per type, and list any gaps |
| `outbox-repair audit --event-id <id>` | Requeue one `dead_letter` audit event with its original bytes |
