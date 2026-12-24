-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

SET LOCAL search_path TO mentorship, public;

-- Roll the image back first: the completion letter route fails without this
-- table. Only the cooldown on resending the letter is lost.
DROP TABLE IF EXISTS completion_letter_sends;

COMMIT;
