-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

SET LOCAL search_path TO mentorship, public;

-- Roll the image back first: every program read selects this column. Only the
-- "Accept mentor requests" setting is lost.
ALTER TABLE programs DROP COLUMN IF EXISTS accept_mentor_requests;

COMMIT;
