-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

-- One-time update of the mentees left Accepted on six ended Linux kernel terms
-- to Withdrawn by admin, asked for by their Program Admin on 2026-12-08
-- (linuxfoundation/lfx-mentorship#486). The transaction rolls back unless
-- exactly 137 mentees match, the count in prod on 2026-12-08, so a second run
-- changes nothing.
--
-- These mentees were never graduated and stayed Accepted after their term
-- ended. An Accepted mentee cannot apply to another program, and keeps the
-- term from closing.
--
-- Dry run, the default. It prints each step's row count and rolls back:
--
--   psql "$PROD_DSN" -v ON_ERROR_STOP=1 -f backend/db/scripts/withdraw_accepted_linux_kernel_mentees.sql
--
-- Apply:
--
--   psql "$PROD_DSN" -v ON_ERROR_STOP=1 -v apply=1 -f backend/db/scripts/withdraw_accepted_linux_kernel_mentees.sql
--
-- In one transaction, the writes the API makes for the same status change:
--   * Each Accepted mentee application on the six terms becomes
--     admin_withdrawn, and the reason is appended to its private note in the
--     format the API uses.
--   * Each application gets an FGA outbox marker and a fresh search document.
--
-- Plain SQL on purpose: the API emails the mentee and every Program Admin on
-- each withdrawal, and these mentees should not get an email years after
-- their term. The Program Admin chose the update without emails.
--
-- A program's search document carries its mentee count. It is not rewritten
-- here: the term-status job closes each term once it has no Pending or
-- Accepted mentee left, and that refreshes it. Self Serve reads the count
-- from the API.
--
-- A term that is missing or has not ended, or a mentee with no LF username,
-- raises an exception and nothing is changed.

BEGIN;
SET LOCAL search_path TO mentorship;

-- The API keeps serving while this runs, so applications is locked first: a
-- status change committed between the snapshot below and the update would
-- otherwise be overwritten. Writes wait until the end; reads continue. The
-- timeout keeps this from queueing the API behind a long transaction.
SET LOCAL lock_timeout = '5s';
LOCK TABLE applications IN EXCLUSIVE MODE;

-- Taken from prod on 2026-12-08. The 2026 summer term is left out: its
-- mentees are still finishing.
CREATE TEMP TABLE ended_terms (id uuid PRIMARY KEY) ON COMMIT DROP;
INSERT INTO ended_terms (id) VALUES
  ('95093887-d1bc-4ece-8c7d-8bdfbb6064d9'), -- Bug Fixing Summer Unpaid 2023, ended 2023-11-15
  ('e3a50676-5f6b-4b25-9f87-47c11a968542'), -- Bug Fixing Spring Unpaid 2025, ended 2025-05-16
  ('20d8a258-d772-433d-860a-9d3ed2733703'), -- Bug Fixing Spring Unpaid 2025, ended 2025-08-16
  ('5a71a3dc-a0d9-4ae1-87a2-5672f126b30f'), -- Bug Fixing Summer Unpaid 2025, ended 2025-11-15
  ('f2188dab-d3d1-4edf-8879-486e1881d38e'), -- Fall Unpaid 2025, ended 2025-11-15
  ('d3e75ae9-f6cc-4d37-bb5b-77f1095da679'); -- Spring Unpaid 2026, ended 2026-08-16

\echo 'Accepted mentees on the ended terms:'
CREATE TEMP TABLE withdrawn_mentees ON COMMIT DROP AS
SELECT a.id, a.program_term_id, a.user_id
FROM applications a
WHERE a.program_term_id IN (SELECT id FROM ended_terms)
  AND a.role = 'mentee' AND a.status = 'accepted';

\echo 'by term:'
SELECT p.name AS program, pt.name AS term, pt.end_date_time::date AS ended, count(*) AS mentees
FROM withdrawn_mentees w
JOIN program_terms pt ON pt.id = w.program_term_id
JOIN programs p ON p.id = pt.program_id
GROUP BY p.name, pt.name, pt.end_date_time
ORDER BY pt.end_date_time, p.name, pt.name;

DO $$
DECLARE n int;
BEGIN
  SELECT count(*) INTO n
  FROM ended_terms e
  JOIN program_terms pt ON pt.id = e.id
  WHERE pt.status <> 'deleted' AND pt.end_date_time < NOW();
  IF n <> 6 THEN
    RAISE EXCEPTION 'expected 6 ended terms, found %; nothing was changed', n;
  END IF;

  SELECT count(*) INTO n FROM withdrawn_mentees;
  IF n <> 137 THEN
    RAISE EXCEPTION 'expected 137 Accepted mentees, found %; nothing was changed', n;
  END IF;

  -- The relay publishes an application's access under the mentee's LF username.
  SELECT count(*) INTO n
  FROM withdrawn_mentees w
  LEFT JOIN users u ON u.id = w.user_id
  WHERE NULLIF(u.lfid, '') IS NULL;
  IF n <> 0 THEN
    RAISE EXCEPTION '% mentees have no LF username; nothing was changed', n;
  END IF;
END $$;

-- The note entry statusNoteEntry writes (application_service.go), appended as
-- the API appends it. The set_updated_on trigger stamps updated_on.
\echo 'mentees set to Withdrawn by admin:'
UPDATE applications a
SET status = 'admin_withdrawn',
    reviewer_note = concat_ws(E'\n\n', NULLIF(a.reviewer_note, ''),
      '[' || to_char(NOW() AT TIME ZONE 'UTC', 'YYYY-MM-DD') || '] Withdrawn by admin by the LFX team: '
      || 'Set in bulk at the Program Admin''s request. The mentee was still Accepted after the term ended.')
FROM withdrawn_mentees w
WHERE a.id = w.id;

-- The same upsert the API uses to enqueue an object marker.
\echo 'FGA markers enqueued:'
INSERT INTO fga_outbox (marker_kind, object_type, object_uid, desired_operation)
SELECT 'object', 'mentorship_application', id::text, 'update_access' FROM withdrawn_mentees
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

-- The documents match those the API writes (application_task_index.go).
\echo 'search documents enqueued:'
INSERT INTO index_outbox (object_type, object_uid, action, headers, data, indexing_config)
SELECT
  'mentorship_application',
  a.id,
  'updated',
  '{}'::jsonb,
  jsonb_strip_nulls(jsonb_build_object(
    'id', a.id,
    'program_term_id', a.program_term_id,
    'user_id', a.user_id,
    'role', a.role,
    'status', a.status,
    'attendance_type', a.attendance_type,
    'tasks_submitted', a.tasks_submitted,
    'created_on', a.created_on,
    'updated_on', a.updated_on
  )),
  jsonb_build_object(
    'object_id', a.id,
    'access_check_object', 'mentorship_application:' || a.id::text,
    'access_check_relation', 'auditor',
    'history_check_object', 'mentorship_program:' || pt.program_id::text,
    'history_check_relation', 'auditor',
    'parent_refs', jsonb_build_array('mentorship_program:' || pt.program_id::text),
    'sort_name', a.user_id::text,
    'name_and_aliases', jsonb_build_array(a.user_id::text, a.role),
    'public', false,
    'tags', jsonb_build_array('role:' || a.role, 'status:' || a.status)
  )
FROM applications a
JOIN withdrawn_mentees w ON w.id = a.id
JOIN program_terms pt ON pt.id = a.program_term_id
ON CONFLICT (object_type, object_uid) DO UPDATE SET
  action = EXCLUDED.action,
  headers = EXCLUDED.headers,
  data = EXCLUDED.data,
  indexing_config = EXCLUDED.indexing_config,
  generation = index_outbox.generation + 1,
  state = CASE WHEN index_outbox.state = 'in_flight' THEN 'in_flight' ELSE 'pending' END,
  claimed_generation = CASE WHEN index_outbox.state = 'in_flight' THEN index_outbox.claimed_generation ELSE NULL END,
  claimed_at = CASE WHEN index_outbox.state = 'in_flight' THEN index_outbox.claimed_at ELSE NULL END,
  attempts = 0,
  next_attempt_at = NOW(),
  sent_on = NULL;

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
