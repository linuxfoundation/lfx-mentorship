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
| `AUDIT_OUTBOX_RETENTION` | `audit.outboxRetention` | `720h` | How long `sent` rows are kept before pruning. Each resource's newest `backfill` is always kept |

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
| `audit-bootstrap --refresh` | For re-adoption after a rollback: advance every row's revision by one, and append a fresh `backfill` (new event ID, current state) for every row, including rows that already had one |
| `audit-bootstrap --verify` | Delivery check only. For every existing row, the **newest** `backfill` event for that resource must be `sent` and must carry the resource's current revision in `audit_resource_revisions`. Lists any row that fails, per type. After `--refresh`, an older `sent` backfill therefore cannot hide a newer one that is still pending. A `sent` row proves a JetStream PubAck, not that the indexer applied it |
| `outbox-repair audit --event-id <id>` | Requeue one retained audit event, `dead_letter` or `sent`, with its original event ID and content. The relay attaches fresh authentication |
| `outbox-repair audit --program <uid> --since <time>` | Requeue every retained event for a program from that time, to reconcile after an indexer exhausted-delivery alert |

## Gate before unpausing writes

`--verify` alone does not end the bootstrap. Before turning mutation dispatch on and unpausing
writes, all of the following must hold (rollout step 5 of the indexer's audit-rollout.md):

1. `audit-bootstrap --verify` reports no gaps;
2. the indexer logged no handler or exhausted-delivery errors for `lfx.index.mentorship_program*`
   since the bootstrap started;
3. the platform team confirms the applied revision metadata for the three types;
4. at a quiet time, turn mutation dispatch on and unpause writes, then make one canary change per
   type straight away. Each must show in `GET /query/resources/history` with the expected
   revision. If one does not, pause writes again and reconcile before retrying. This is the
   canary in step 6 of the indexer's audit-rollout.md.
