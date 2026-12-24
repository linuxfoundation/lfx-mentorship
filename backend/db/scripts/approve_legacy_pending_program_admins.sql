-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

-- One-time approval of the Program Admins the legacy platform left pending
-- (linuxfoundation/lfx-self-serve-ops#2105). The transaction rolls back unless
-- exactly 748 admins match, the count in prod on 2026-11-30 once Meshery's
-- admin was approved through the API, so a second run changes nothing.
--
-- Jobspring created every program's admin row as pending and read it back by
-- that status. It approved the row only when a program was approved after
-- 2024-08-15, and a one-off run on 2024-09-04 approved the admins created in
-- 2024 before then; every older admin stayed pending. The import kept that
-- status, and v2 counts a Program Admin only when approved, so these admins
-- see no programs on their Admin page, hold no writer tuple in OpenFGA and
-- get no admin emails.
--
-- Dry run, the default. It prints each step's row count and rolls back:
--
--   psql "$PROD_DSN" -v ON_ERROR_STOP=1 -f backend/db/scripts/approve_legacy_pending_program_admins.sql
--
-- Apply:
--
--   psql "$PROD_DSN" -v ON_ERROR_STOP=1 -v apply=1 -f backend/db/scripts/approve_legacy_pending_program_admins.sql
--
-- In one transaction:
--   * Every pending program_admin row of a program with no approved Program
--     Admin becomes approved. v2 creates admins approved, so these rows are
--     the legacy ones; a program that already has an approved admin is left
--     alone.
--   * Each of their programs gets an outbox marker, so the relay republishes
--     the program's access with the admin as a writer. Program search
--     documents do not carry admins, so none is rewritten.
--
-- Plain SQL because the API approves a member one call at a time, and only for
-- someone who already manages the program. The relay rebuilds a program's
-- whole access from its approved members, so a program with no LF project, or
-- with an approved member whose user has no LF username, raises an exception
-- and nothing is changed: its access could not be published, and a later run
-- would no longer find its admin.

BEGIN;
SET LOCAL search_path TO mentorship;

-- The API keeps serving while this runs, so program_members is locked first:
-- a member change committed between the snapshot below and the update would
-- otherwise be overwritten. Writes wait until the end; reads continue. The
-- timeout keeps this from queueing the API behind a long transaction.
SET LOCAL lock_timeout = '5s';
LOCK TABLE program_members IN EXCLUSIVE MODE;

\echo 'pending Program Admins:'
CREATE TEMP TABLE pending_admins ON COMMIT DROP AS
SELECT pm.id, pm.program_id, pm.user_id
FROM program_members pm
WHERE pm.member_type = 'program_admin' AND pm.status = 'pending'
  AND NOT EXISTS (
    SELECT 1 FROM program_members a
    WHERE a.program_id = pm.program_id AND a.member_type = 'program_admin' AND a.status = 'approved'
  );

\echo 'by program status:'
SELECT p.status AS program_status, count(*) AS admins
FROM pending_admins a
JOIN programs p ON p.id = a.program_id
GROUP BY p.status
ORDER BY p.status;

DO $$
DECLARE n int;
BEGIN
  SELECT count(*) INTO n FROM pending_admins;
  IF n <> 748 THEN
    RAISE EXCEPTION 'expected 748 pending Program Admins, found %; nothing was changed', n;
  END IF;

  -- The members checked are those approved once the update below runs.
  SELECT count(*) INTO n
  FROM programs p
  WHERE p.id IN (SELECT program_id FROM pending_admins)
    AND (NULLIF(p.lf_project_uid, '') IS NULL OR EXISTS (
      SELECT 1 FROM program_members m
      LEFT JOIN users u ON u.id = m.user_id
      WHERE m.program_id = p.id
        AND (m.status = 'approved' OR m.id IN (SELECT id FROM pending_admins))
        AND NULLIF(u.lfid, '') IS NULL
    ));
  IF n <> 0 THEN
    RAISE EXCEPTION '% programs have no LF project or a member with no LF username; nothing was changed', n;
  END IF;
END $$;

\echo 'Program Admins approved:'
UPDATE program_members pm
SET status = 'approved', updated_on = NOW()
FROM pending_admins a
WHERE pm.id = a.id;

-- The same upsert the API uses to enqueue an object marker.
\echo 'FGA markers enqueued:'
INSERT INTO fga_outbox (marker_kind, object_type, object_uid, desired_operation)
SELECT DISTINCT 'object', 'mentorship_program', program_id::text, 'update_access' FROM pending_admins
ON CONFLICT (object_type, object_uid) WHERE marker_kind = 'object'
DO UPDATE SET
  desired_operation = EXCLUDED.desired_operation,
  generation = fga_outbox.generation + 1,
  state = CASE WHEN fga_outbox.state = 'in_flight' THEN 'in_flight' ELSE 'pending' END,
  claimed_generation = CASE WHEN fga_outbox.state = 'in_flight' THEN fga_outbox.claimed_generation ELSE NULL END,
  claimed_at = CASE WHEN fga_outbox.state = 'in_flight' THEN fga_outbox.claimed_at ELSE NULL END,
  attempts = 0,
  next_attempt_at = NOW(),
  last_error = NULL,
  updated_on = NOW();

-- Only a true value commits: -v apply=0 is a dry run like no apply at all.
\if :{?apply}
\else
  \set apply false
\endif
\if :apply
  COMMIT;
  \echo 'Applied.'
\else
  ROLLBACK;
  \echo 'Dry run: rolled back. Pass -v apply=1 to commit.'
\endif
