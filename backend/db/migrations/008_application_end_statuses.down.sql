-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

SET LOCAL search_path TO mentorship, public;

-- Restores the constraint without the three statuses that end a mentorship
-- without graduating. Rows already in them are not rewritten, so the re-add
-- fails while any exist: a Program Admin's decision is not silently undone.
LOCK TABLE applications IN ACCESS EXCLUSIVE MODE;

ALTER TABLE applications DROP CONSTRAINT IF EXISTS applications_status_check;
ALTER TABLE applications ADD CONSTRAINT applications_status_check
  CHECK (status IN ('pending', 'accepted', 'declined', 'withdrawn', 'graduated'));

COMMIT;
