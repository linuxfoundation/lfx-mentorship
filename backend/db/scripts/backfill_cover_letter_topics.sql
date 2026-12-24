-- Copyright The Linux Foundation and each contributor to LFX.
-- SPDX-License-Identifier: MIT

-- One-time fix of the standard Cover Letter prerequisite stored without its
-- four topics (linuxfoundation/lfx-mentorship#496, reported in
-- linuxfoundation/lfx-self-serve-ops#2450). Self Serve sent only the first
-- line of the description until linuxfoundation/lfx-self-serve#6699
-- (2026-12-05), so programs created or saved there before then store
-- "A letter to the program covering the following topics:" and nothing after
-- it, and so do the Cover Letter tasks cloned from them.
--
-- Re-saving a program fixes its template and only the tasks a mentee has yet
-- to submit (applyPrerequisiteChanges). This fixes the rest: the templates
-- still short, and every Cover Letter task with the short text, submitted,
-- complete or on a withdrawn application included. In the prod replica on
-- 2026-12-15 that was 12 programs and 2,456 tasks; the dry run prints the
-- current counts. Only rows holding exactly the short text change, so a
-- second run changes nothing.
--
-- Dry run, the default. It prints each step's row count and rolls back:
--
--   psql "$PROD_DSN" -v ON_ERROR_STOP=1 -f backend/db/scripts/backfill_cover_letter_topics.sql
--
-- Apply:
--
--   psql "$PROD_DSN" -v ON_ERROR_STOP=1 -v apply=1 -f backend/db/scripts/backfill_cover_letter_topics.sql
--
-- Run it as the role migrations run as: it disables the set_updated_on
-- triggers for its own updates, which needs the tables' owner.
--
-- In one transaction:
--   * Each short Cover Letter template and task gets the description Self
--     Serve now sends: the sentence, a blank line, and the four topics, each
--     on a line starting with "- ".
--   * updated_on is kept. Self Serve shows a submitted task's updated_on as
--     its submission date, and the text change is not an edit by anyone.
--   * Each changed task gets a fresh search document, which carries its
--     description. A program's search document carries neither its templates
--     nor a new updated_on, so it is left as it is, and the description does
--     not affect access, so no FGA marker is written.
--
-- No activity log entry is written, as for the other scripts here: the
-- program's next save records the full text as its before-state.

BEGIN;
SET LOCAL search_path TO mentorship;

-- The API keeps serving while this runs, so both tables are locked first: a
-- program save or task submission committed between the snapshots below and
-- the updates would otherwise be overwritten. Writes wait until the end;
-- reads continue. The timeout keeps this from queueing the API behind a long
-- transaction.
SET LOCAL lock_timeout = '5s';
LOCK TABLE programs, tasks IN EXCLUSIVE MODE;

-- The full text is what Self Serve sends (toMentorshipPrerequisiteDescription,
-- MENTORSHIP_COVER_LETTER_PROMPTS).
CREATE TEMP TABLE cover_letter (short_text text, full_text text) ON COMMIT DROP;
INSERT INTO cover_letter VALUES (
  'A letter to the program covering the following topics:',
  E'A letter to the program covering the following topics:\n\n'
  || E'- How did you find out about our mentorship program?\n'
  || E'- Why are you interested in this program?\n'
  || E'- What experience and knowledge/skills do you have that are applicable to this program?\n'
  || '- What do you hope to get out of this mentorship experience?'
);

-- Templates and tasks are matched by name as PrerequisiteKey matches them.
CREATE TEMP TABLE short_programs ON COMMIT DROP AS
SELECT p.id
FROM programs p, cover_letter c
WHERE jsonb_typeof(p.task_templates) = 'array' AND EXISTS (
  SELECT 1 FROM jsonb_array_elements(p.task_templates) e
  WHERE lower(btrim(e->>'name')) = 'cover letter' AND e->>'description' = c.short_text
);

CREATE TEMP TABLE short_tasks ON COMMIT DROP AS
SELECT t.id
FROM tasks t, cover_letter c
WHERE t.category = 'prerequisite'
  AND lower(btrim(t.name)) = 'cover letter'
  AND t.description = c.short_text;

\echo 'by program (templates still short, and tasks with the short text):'
SELECT p.name AS program, p.status,
       p.id IN (SELECT id FROM short_programs) AS template_short,
       count(s.id) AS tasks,
       count(s.id) FILTER (WHERE t.status IN ('submitted', 'complete')) AS submitted_or_complete
FROM programs p
LEFT JOIN program_terms pt ON pt.program_id = p.id
LEFT JOIN tasks t ON t.program_term_id = pt.id
LEFT JOIN short_tasks s ON s.id = t.id
GROUP BY p.id, p.name, p.status
HAVING p.id IN (SELECT id FROM short_programs) OR count(s.id) > 0
ORDER BY count(s.id) DESC, p.name;

ALTER TABLE programs DISABLE TRIGGER set_updated_on;
ALTER TABLE tasks DISABLE TRIGGER set_updated_on;

-- Rebuilds the array in its order, changing only the short Cover Letter items.
\echo 'program templates fixed:'
UPDATE programs p
SET task_templates = (
  SELECT jsonb_agg(
           CASE WHEN lower(btrim(e->>'name')) = 'cover letter' AND e->>'description' = c.short_text
                THEN jsonb_set(e, '{description}', to_jsonb(c.full_text))
                ELSE e END
           ORDER BY ord)
  FROM jsonb_array_elements(p.task_templates) WITH ORDINALITY AS x(e, ord)
)
FROM cover_letter c
WHERE p.id IN (SELECT id FROM short_programs);

\echo 'tasks fixed:'
UPDATE tasks t
SET description = c.full_text
FROM cover_letter c
WHERE t.id IN (SELECT id FROM short_tasks);

ALTER TABLE tasks ENABLE TRIGGER set_updated_on;
ALTER TABLE programs ENABLE TRIGGER set_updated_on;

DO $$
DECLARE n int;
BEGIN
  SELECT count(*) INTO n
  FROM programs p, cover_letter c
  WHERE jsonb_typeof(p.task_templates) = 'array' AND EXISTS (
    SELECT 1 FROM jsonb_array_elements(p.task_templates) e
    WHERE lower(btrim(e->>'name')) = 'cover letter' AND e->>'description' = c.short_text
  );
  IF n <> 0 THEN
    RAISE EXCEPTION '% programs still store the short Cover Letter; nothing was changed', n;
  END IF;

  SELECT count(*) INTO n
  FROM tasks t, cover_letter c
  WHERE t.category = 'prerequisite' AND lower(btrim(t.name)) = 'cover letter' AND t.description = c.short_text;
  IF n <> 0 THEN
    RAISE EXCEPTION '% Cover Letter tasks still have the short text; nothing was changed', n;
  END IF;
END $$;

-- The documents match those the API writes (application_task_index.go).
\echo 'task search documents enqueued:'
INSERT INTO index_outbox (object_type, object_uid, action, headers, data, indexing_config)
SELECT
  'mentorship_task',
  t.id,
  'updated',
  '{}'::jsonb,
  jsonb_strip_nulls(jsonb_build_object(
    'id', t.id,
    'application_id', t.application_id,
    'assignee_id', t.assignee_id,
    'name', t.name,
    'description', t.description,
    'category', t.category,
    'prerequisite', COALESCE(t.category = 'prerequisite', false),
    'status', t.status,
    'custom', t.custom,
    'submit_file', t.submit_file,
    'has_file', COALESCE(t.file, '') <> '',
    'due_date', t.due_date,
    'created_on', t.created_on,
    'updated_on', t.updated_on
  )),
  jsonb_build_object(
    'object_id', t.id,
    'access_check_object', 'mentorship_task:' || t.id::text,
    'access_check_relation', 'auditor',
    'history_check_object', 'mentorship_application:' || t.application_id::text,
    'history_check_relation', 'auditor',
    'parent_refs', jsonb_build_array('mentorship_application:' || t.application_id::text),
    'sort_name', COALESCE(t.name, ''),
    'name_and_aliases', jsonb_build_array(COALESCE(t.name, ''), COALESCE(t.category, '')),
    'public', false,
    'tags', jsonb_build_array(
      'status:' || t.status,
      'category:' || COALESCE(t.category, ''),
      'assignee_id:' || t.assignee_id::text
    )
  )
FROM tasks t
WHERE t.id IN (SELECT id FROM short_tasks)
ON CONFLICT (object_type, object_uid) DO UPDATE SET
  action = EXCLUDED.action,
  headers = EXCLUDED.headers,
  data = EXCLUDED.data,
  indexing_config = EXCLUDED.indexing_config,
  generation = index_outbox.generation + 1,
  state = CASE WHEN index_outbox.state = 'in_flight' THEN 'in_flight' ELSE 'pending' END,
  claimed_generation = CASE WHEN index_outbox.state = 'in_flight' THEN index_outbox.claimed_generation ELSE NULL END,
  claimed_at = CASE WHEN index_outbox.state = 'in_flight' THEN index_outbox.claimed_at ELSE NULL END,
  attempts = 0,
  next_attempt_at = NOW(),
  sent_on = NULL;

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
