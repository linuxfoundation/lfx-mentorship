-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

SET LOCAL search_path TO mentorship, public;

-- When a graduate last had their completion letter emailed on request, so the
-- resend route can refuse a repeat within its cooldown on every replica. One
-- row per application: each send claims it by moving sent_on forward. Only that
-- route writes here; the letter sent at graduation does not.
--
-- Rollback plan: roll the image back first, since the resend route fails
-- without this table. The down migration then drops it; only the cooldown is
-- lost.
CREATE TABLE IF NOT EXISTS completion_letter_sends (
  application_id UUID        PRIMARY KEY REFERENCES applications(id) ON DELETE CASCADE,
  sent_on        TIMESTAMPTZ NOT NULL
);

COMMIT;
