-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

SET LOCAL search_path TO mentorship, public;

-- Program activity log (specs/002-program-activity-log): finds each resource's
-- backfill events. Retention pruning keeps every resource's newest backfill, so
-- that audit-bootstrap stays idempotent and --verify keeps its evidence after
-- the retention window; this index serves that check, the bootstrap's skip check
-- and the verify query. Backfills are about one row per resource, so it is small.
--
-- Rollback plan (constitution Principle III): the down migration drops the
-- index. Nothing depends on it for correctness, only for speed, so the image
-- need not be rolled back first.
CREATE INDEX IF NOT EXISTS idx_audit_outbox_backfill
  ON audit_outbox (object_type, object_uid, id)
  WHERE origin = 'backfill';

COMMIT;
