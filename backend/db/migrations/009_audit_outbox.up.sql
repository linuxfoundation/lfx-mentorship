-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

SET LOCAL search_path TO mentorship, public;

-- Program activity log (specs/002-program-activity-log). Each change to a
-- program, term or member is captured as an immutable audit event in the same
-- transaction as the change, and a relay publishes it to the indexer as a
-- schema-version-2 index message. index_outbox keeps one row per object, so it
-- cannot carry history; audit_outbox keeps one row per event.
--
-- Rollback plan (constitution Principle III):
-- * Before go-live (no audit event delivered yet): the down migration drops
--   both tables. Nothing else depends on them, and the previous image ignores
--   them, so rolling the image back needs no schema rollback.
-- * After go-live: never run the down migration. It would delete the repair
--   source for undelivered events and the revision lineage, which the audit
--   contract forbids resetting. Roll back the application instead, in this
--   order (research R16): pause writes (AUDIT_WRITES_PAUSED), turn dispatch
--   off, remove the three types from the indexer's audit.requiredTypes
--   together with Mentorship's policy grants, turn capture off, unpause.
--   Re-adoption later uses audit-bootstrap --refresh.

CREATE TABLE IF NOT EXISTS audit_outbox (
  id                BIGINT       GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  event_id          TEXT         NOT NULL UNIQUE,
  object_type       TEXT         NOT NULL,
  object_uid        UUID         NOT NULL,
  program_uid       UUID         NOT NULL,
  origin            TEXT         NOT NULL,
  resource_revision BIGINT       NOT NULL CHECK (resource_revision >= 1),
  message           JSONB        NOT NULL,
  state             TEXT         NOT NULL DEFAULT 'pending',
  attempts          INTEGER      NOT NULL DEFAULT 0,
  next_attempt_at   TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  claimed_at        TIMESTAMPTZ,
  last_error        TEXT,
  created_on        TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
  sent_on           TIMESTAMPTZ,
  CONSTRAINT audit_outbox_object_type_check
    CHECK (object_type IN ('mentorship_program', 'mentorship_program_term', 'mentorship_program_member')),
  CONSTRAINT audit_outbox_origin_check
    CHECK (origin IN ('mutation', 'reindex', 'backfill')),
  CONSTRAINT audit_outbox_state_check
    CHECK (state IN ('pending', 'in_flight', 'sent', 'dead_letter'))
);

-- The relay claims due rows in id order; sent rows stay until pruned, so the
-- claim index covers only the rows the relay can pick up.
CREATE INDEX IF NOT EXISTS idx_audit_outbox_claim
  ON audit_outbox (next_attempt_at, id)
  WHERE state IN ('pending', 'in_flight');

CREATE INDEX IF NOT EXISTS idx_audit_outbox_prune
  ON audit_outbox (state, sent_on);

CREATE INDEX IF NOT EXISTS idx_audit_outbox_program
  ON audit_outbox (program_uid, id);

-- The last authoritative business revision of each audited resource. There is
-- no foreign key: a row outlives its resource, so a deleted resource's pending
-- event keeps its revision and a reused identity never restarts at 1.
CREATE TABLE IF NOT EXISTS audit_resource_revisions (
  resource_type TEXT   NOT NULL,
  resource_uid  UUID   NOT NULL,
  revision      BIGINT NOT NULL CHECK (revision >= 1),
  PRIMARY KEY (resource_type, resource_uid),
  CONSTRAINT audit_resource_revisions_type_check
    CHECK (resource_type IN ('mentorship_program', 'mentorship_program_term', 'mentorship_program_member'))
);

COMMIT;
