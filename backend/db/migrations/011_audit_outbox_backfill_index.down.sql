-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

SET LOCAL search_path TO mentorship, public;

-- Only a speed-up: dropping it changes no behavior and loses no data.
DROP INDEX IF EXISTS idx_audit_outbox_backfill;

COMMIT;
