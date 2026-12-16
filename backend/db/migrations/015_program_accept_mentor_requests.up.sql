-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

SET LOCAL search_path TO mentorship, public;

-- Whether a Program Admin accepts mentor requests on the program (#505). Off by
-- default, for new programs and for every existing one: a mentor can ask to join
-- only once a Program Admin turns it on, and only while the program has a term
-- that has not ended. Invitations do not depend on it.
--
-- Rollback plan: roll the image back first, since every program read selects
-- this column. The down migration then drops it; the setting is lost and mentor
-- requests behave as before #505.
ALTER TABLE programs
  ADD COLUMN IF NOT EXISTS accept_mentor_requests BOOLEAN NOT NULL DEFAULT false;

COMMIT;
