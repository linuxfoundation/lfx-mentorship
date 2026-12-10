-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

SET LOCAL search_path TO mentorship, public;

-- The up migration's upsert arbiter: roll the image back before this, or every
-- upsert by LFID fails for want of a matching unique index. Duplicate rows the
-- up migration deleted are not restored.
DROP INDEX IF EXISTS users_lfid_lower_key;

COMMIT;
