-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

SET LOCAL search_path TO mentorship, public;

-- Program activity log (specs/002-program-activity-log): requests to refresh a
-- program's search document after copied or computed data changed (counters,
-- project metadata). A write records the request in its own transaction; a
-- worker then locks the program, reads its revision and document together and
-- captures one reindex event. Refreshing after commit, under the program lock,
-- keeps a concurrent rename or graduation from leaving a stale count in search.
-- One row per program: concurrent requests merge.
--
-- Rollback plan (constitution Principle III): first roll the image back, or turn
-- audit capture off, so nothing writes to this table any more: with capture on,
-- counter-changing writes queue requests here and would fail without it. Then
-- the down migration drops the table. A request still queued is lost, so that
-- program's counters stay stale in search until its next change; no history is
-- affected. The previous image ignores the table.
CREATE TABLE IF NOT EXISTS audit_program_refreshes (
  program_uid  UUID        PRIMARY KEY,
  requested_on TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX IF NOT EXISTS idx_audit_program_refreshes_requested
  ON audit_program_refreshes (requested_on);

COMMIT;
