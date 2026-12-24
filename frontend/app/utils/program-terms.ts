// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

import type { Program, ProgramStatus, ProgramTerm } from '../types/program.types';

/** Public-facing term lifecycle shown on the program Terms tab. */
export const PROGRAM_TERM_DISPLAY_STATUSES = [
  'opens-soon',
  'accepting',
  'in-progress',
  'completed',
] as const;

export type ProgramTermDisplayStatus = (typeof PROGRAM_TERM_DISPLAY_STATUSES)[number];

/**
 * Where `now` falls against a term's application window. As in the backend
 * (`ProgramTerm.ApplicationWindow`), only the UTC calendar date of each stored
 * date counts: the window opens at 00:00 UTC on the start date and closes at
 * the end of the close date in UTC−12, 12:00 UTC the next day, so the date
 * lasts through its whole day everywhere. A term missing either date has no window.
 */
type ApplicationWindow = 'unset' | 'upcoming' | 'open' | 'closed';

/** How long after 00:00 UTC on a deadline date the deadline closes: the end of that date in UTC−12. */
const DEADLINE_CLOSE_OFFSET_MS = 36 * 60 * 60 * 1000;

function getApplicationWindow(term: ProgramTerm, now: Date): ApplicationWindow {
  const startMs = parseTime(term.applicationsStartAt);
  const closeMs = parseTime(term.applicationsCloseAt);
  if (startMs === null || closeMs === null) return 'unset';

  const nowMs = now.getTime();
  if (utcDay(nowMs) < utcDay(startMs)) return 'upcoming';
  if (nowMs >= utcDay(closeMs) + DEADLINE_CLOSE_OFFSET_MS) return 'closed';
  return 'open';
}

/** Terms currently accepting applications: status is open and today is inside the application window. */
export function getActiveTerms(terms: ProgramTerm[], now: Date = new Date()): ProgramTerm[] {
  return terms.filter(
    (term) => term.status === 'open' && getApplicationWindow(term, now) === 'open',
  );
}

export function withActiveTerms(program: Omit<Program, 'activeTerms'> | Program): Program {
  return {
    ...program,
    activeTerms: getActiveTerms(program.terms),
  };
}

export function formatTermLabel(term: ProgramTerm): string {
  return term.dateRangeLabel ? `${term.name} · ${term.dateRangeLabel}` : term.name;
}

/**
 * Maps a term to the badge state shown on the public Terms tab.
 * Prefers application-window timing over the raw open/closed status.
 */
export function getProgramTermDisplayStatus(
  term: ProgramTerm,
  now: Date = new Date(),
): ProgramTermDisplayStatus {
  if (term.status === 'closed' || term.status === 'deleted') {
    return 'completed';
  }

  switch (getApplicationWindow(term, now)) {
    case 'upcoming':
      return 'opens-soon';
    case 'open':
      return 'accepting';
    default:
      // Application window passed or unset, but the term is still open: it is running.
      return 'in-progress';
  }
}

/**
 * Catalog / program-card badge: derived from term application windows
 * the same way `GET /v1/programs/catalog` is mapped for the programs list.
 */
export function toProgramCardStatus(terms: ProgramTerm[]): ProgramStatus {
  const displays = terms.map((term) => getProgramTermDisplayStatus(term));
  if (displays.some((status) => status === 'accepting')) return 'acceptance';
  if (displays.some((status) => status === 'opens-soon')) return 'open-soon';
  if (displays.some((status) => status === 'in-progress')) return 'in-progress';
  return 'completed';
}

/** Newest term first for the Terms tab table. */
export function sortTermsNewestFirst(terms: ProgramTerm[]): ProgramTerm[] {
  return [...terms].sort((a, b) => (parseTime(b.startsAt) ?? 0) - (parseTime(a.startsAt) ?? 0));
}

/** Midnight UTC of the instant's UTC calendar day, in ms. */
function utcDay(ms: number): number {
  const day = new Date(ms);
  return Date.UTC(day.getUTCFullYear(), day.getUTCMonth(), day.getUTCDate());
}

function parseTime(iso: string | undefined): number | null {
  if (!iso) return null;
  const ms = new Date(iso).getTime();
  return Number.isNaN(ms) ? null : ms;
}
