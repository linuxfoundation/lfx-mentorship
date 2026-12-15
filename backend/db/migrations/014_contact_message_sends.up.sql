-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

SET LOCAL search_path TO mentorship, public;

-- When an accepted or graduated mentee last messaged their mentors or Program
-- Admin about an application, so the contact route can refuse a repeat within
-- its cooldown on every replica. One row per application: each send claims it
-- by moving sent_on forward. Only that route writes here; the message itself is
-- never stored.
--
-- Rollback plan: roll the image back first, since the contact route fails
-- without this table. The down migration then drops it; only the cooldown is
-- lost.
CREATE TABLE IF NOT EXISTS contact_message_sends (
  application_id UUID        PRIMARY KEY REFERENCES applications(id) ON DELETE CASCADE,
  sent_on        TIMESTAMPTZ NOT NULL
);

COMMIT;
