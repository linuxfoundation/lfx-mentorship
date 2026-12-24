-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

SET LOCAL search_path TO mentorship, public;

-- A Program Admin can end an accepted mentee's mentorship without graduating
-- them: dropped_out (the mentee left or stopped responding), removed (the
-- program asked them to stop) and admin_withdrawn (a reason outside the
-- mentee's control). No row changes, so nothing is re-indexed.
--
-- ALTER TABLE takes ACCESS EXCLUSIVE on applications anyway; taking it up
-- front keeps the drop and the re-add one step for the old pods still serving.
LOCK TABLE applications IN ACCESS EXCLUSIVE MODE;

ALTER TABLE applications DROP CONSTRAINT IF EXISTS applications_status_check;
ALTER TABLE applications ADD CONSTRAINT applications_status_check
  CHECK (status IN ('pending', 'accepted', 'declined', 'withdrawn', 'graduated', 'dropped_out', 'removed', 'admin_withdrawn'));

COMMIT;
