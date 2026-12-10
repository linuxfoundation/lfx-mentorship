-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

SET LOCAL search_path TO mentorship, public;

-- LF usernames are unique ignoring letter case, but users.lfid was unique only
-- as spelled, so a lookup in another case missed the user and an invite could
-- create a second row for the other spelling (issue #499). The API now matches
-- lfid ignoring case; this index enforces it and is the upsert's arbiter.
--
-- Legacy left rows that differ only by case. Within each such group, drop the
-- rows nothing points at, keeping the one in use or, among unused ones, the most
-- recently updated. A group where more than one row is in use still fails the
-- index below, to be merged by hand: this never deletes a profile, membership,
-- application, task (quarantined ones included, whose table has no foreign keys
-- to stop the delete), approver or program submitter.
WITH duplicates AS (
  SELECT u.id,
         used,
         row_number() OVER (PARTITION BY lower(u.lfid) ORDER BY used DESC, u.updated_on DESC, u.id) AS rank
    FROM users u
   CROSS JOIN LATERAL (
     SELECT EXISTS (SELECT 1 FROM user_profiles WHERE user_id = u.id)
         OR EXISTS (SELECT 1 FROM program_members WHERE user_id = u.id)
         OR EXISTS (SELECT 1 FROM applications WHERE user_id = u.id)
         OR EXISTS (SELECT 1 FROM tasks WHERE assignee_id = u.id OR owner_id = u.id)
         OR EXISTS (SELECT 1 FROM quarantined_tasks WHERE assignee_id = u.id OR owner_id = u.id)
         OR EXISTS (SELECT 1 FROM mentorship_approver_team_members WHERE user_id = u.id)
         OR EXISTS (SELECT 1 FROM programs WHERE lfid = u.lfid) AS used
   ) r
   WHERE lower(u.lfid) IN (
     SELECT lower(lfid) FROM users WHERE lfid IS NOT NULL GROUP BY 1 HAVING count(*) > 1
   )
)
DELETE FROM users
 WHERE id IN (SELECT id FROM duplicates WHERE rank > 1 AND NOT used);

CREATE UNIQUE INDEX IF NOT EXISTS users_lfid_lower_key ON users (lower(lfid));

COMMIT;
