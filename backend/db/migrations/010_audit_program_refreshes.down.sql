-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

SET LOCAL search_path TO mentorship, public;

-- Roll the image back, or turn audit capture off, first: with capture on, writes
-- queue requests here and fail once the table is gone. Queued refresh requests
-- are then lost, so the affected programs' counters stay stale in search until
-- their next change. No history is lost.
DROP TABLE IF EXISTS audit_program_refreshes;

COMMIT;
