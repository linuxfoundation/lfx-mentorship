-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

SET LOCAL search_path TO mentorship, public;

-- Roll the image back first: the contact message route fails without this
-- table. Only the cooldown on messaging mentors and the Program Admin is lost.
DROP TABLE IF EXISTS contact_message_sends;

COMMIT;
