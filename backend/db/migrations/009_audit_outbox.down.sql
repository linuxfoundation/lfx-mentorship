-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

BEGIN;

SET LOCAL search_path TO mentorship, public;

-- Safe only before go-live, while no audit event has been delivered. After
-- go-live, never run this: it deletes the repair source for undelivered events
-- and the revision lineage, which must never reset. Roll the application back
-- instead, following the order in 009_audit_outbox.up.sql.
DROP TABLE IF EXISTS audit_outbox;
DROP TABLE IF EXISTS audit_resource_revisions;

COMMIT;
