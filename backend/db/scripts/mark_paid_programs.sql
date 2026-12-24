-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

-- One-time marking of the existing programs that pay a stipend
-- (linuxfoundation/lfx-mentorship#520, Phase 1 of #516, approved by the PM on
-- 2026-12-11). The legacy platform had no such field, so the import left
-- programs.is_paid false on every program, and the Stipend tab and the public
-- stipend line in the same epic read it.
--
-- The rule: a published or hidden program whose terms have all ended is paid
-- when the Ledger shows money paid out for it (program_funding_stats
-- .amount_spent > 0). In the prod replica synced on 2026-12-23 that was
-- 1,121 published programs (2 of them have no term) and 41 hidden ones.
--
--   * Hidden programs follow the same rule: they have no public page, but
--     their accepted and graduated mentees would get the Stipend tab, and a
--     payout shows that the program paid them.
--   * A program with a term that has not ended, or has no end date, is left
--     unchanged: a payout comes after the midterm, so the rule cannot decide
--     it yet. Its Program Admin answers instead, in Self Serve or in the
--     admins' spreadsheet. The dry run lists these programs.
--   * Pending and rejected programs are left unchanged: they have no mentees.
--   * Only false values change, so a second run, or a program a Program Admin
--     has already marked, changes nothing. Nothing is set back to false.
--   * As a guard, the transaction rolls back if the rule would mark a program
--     with "unpaid" in its name. None matched in the same replica.
--
-- Dry run, the default. It prints the counts before and after, the programs
-- left to their Program Admins, and the number of programs marked, and rolls
-- back:
--
--   psql "$PROD_DSN" -v ON_ERROR_STOP=1 -f backend/db/scripts/mark_paid_programs.sql
--
-- Apply:
--
--   psql "$PROD_DSN" -v ON_ERROR_STOP=1 -v apply=1 -f backend/db/scripts/mark_paid_programs.sql
--
-- Run it as the role migrations run as: it disables the set_updated_on
-- trigger for its own update, which needs the table's owner. updated_on is
-- kept because the sitemap and each program's search document carry it, and
-- marking a program is not an edit by anyone.
--
-- Run it on dev, then on prod, before the public page change in the same epic
-- (#522) is released: that change hides the stipend line on every program
-- still marked unpaid.
--
-- No other write is needed. A program's search document does not carry
-- is_paid, access does not depend on it, so no FGA marker is written, and
-- cached API responses expire within 5 minutes. No activity log entry is
-- written, as for the other scripts here: the program's next save records the
-- new value as its before-state. No email is sent.

BEGIN;
SET LOCAL search_path TO mentorship;

-- The API keeps serving while this runs, so both tables are locked first,
-- in the order the API locks them (program, then term). Otherwise an answer
-- a Program Admin saves, or a term end date moved later, between the
-- snapshots below and the update would be overwritten or missed: a term
-- update that changes only dates does not lock its program. Writes wait
-- until the end; reads continue. The timeout keeps this from queueing the
-- API behind a long transaction.
SET LOCAL lock_timeout = '5s';
LOCK TABLE programs, program_terms IN EXCLUSIVE MODE;

-- A term counts as running until its end date has passed; one with no end
-- date never ends.
CREATE TEMP TABLE running_programs ON COMMIT DROP AS
SELECT DISTINCT program_id AS id
FROM program_terms
WHERE status <> 'deleted' AND (end_date_time IS NULL OR end_date_time > NOW());

CREATE TEMP TABLE to_mark ON COMMIT DROP AS
SELECT p.id
FROM programs p
JOIN program_funding_stats f ON f.program_id = p.id
WHERE p.status IN ('published', 'hidden')
  AND NOT p.is_paid
  AND f.amount_spent > 0
  AND p.id NOT IN (SELECT id FROM running_programs);

\echo 'before:'
SELECT status, is_paid, count(*) AS programs
FROM programs
GROUP BY status, is_paid
ORDER BY status, is_paid;

\echo 'left to their Program Admins (published or hidden, unpaid, with a term that has not ended):'
SELECT p.id, p.name, p.status, p.created_on::date AS created_on,
       COALESCE(f.amount_spent, 0) AS amount_spent
FROM programs p
LEFT JOIN program_funding_stats f ON f.program_id = p.id
WHERE p.status IN ('published', 'hidden')
  AND NOT p.is_paid
  AND p.id IN (SELECT id FROM running_programs)
ORDER BY p.status, p.created_on, p.name;

DO $$
DECLARE names text;
BEGIN
  SELECT string_agg(p.name, '; ' ORDER BY p.name) INTO names
  FROM programs p
  WHERE p.id IN (SELECT id FROM to_mark) AND p.name ILIKE '%unpaid%';
  IF names IS NOT NULL THEN
    RAISE EXCEPTION 'the rule would mark programs named unpaid: %; nothing was changed', names;
  END IF;
END $$;

ALTER TABLE programs DISABLE TRIGGER set_updated_on;

\echo 'programs marked paid:'
UPDATE programs
SET is_paid = true
WHERE id IN (SELECT id FROM to_mark);

ALTER TABLE programs ENABLE TRIGGER set_updated_on;

\echo 'after:'
SELECT status, is_paid, count(*) AS programs
FROM programs
GROUP BY status, is_paid
ORDER BY status, is_paid;

-- Only a true value commits: -v apply=0 is a dry run like no apply at all.
\if :{?apply}
\else
  \set apply false
\endif
\if :apply
  COMMIT;
  \echo 'Applied.'
\else
  ROLLBACK;
  \echo 'Dry run: rolled back. Pass -v apply=1 to commit.'
\endif
