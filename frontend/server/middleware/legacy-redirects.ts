// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

import { defineEventHandler, getRequestURL, sendRedirect } from 'h3';

// The legacy host (mentorship.lfx.linuxfoundation.org) redirects here keeping the path,
// so project websites, docs and old emails still arrive with the legacy app's URL shapes.
// Program ids are kept by the import, and both sites key mentees and mentors by user id.
const RE_LEGACY_PROGRAM = /^\/project\/([^/]+)(?:\/.*)?$/;
// Legacy mentee links can carry the program as a ",{projectId}" suffix.
const LEGACY_MENTEE_PREFIX = '/mentee/';
const MAX_LEGACY_MENTEE_SEGMENT_LENGTH = 256;
const RE_LEGACY_MENTOR = /^\/mentor\/([^/]+)\/?$/;
// Signed-in flows with no page on the public site; their tokens are legacy-only, so the query is dropped.
const RE_LEGACY_FLOW =
  /^\/(?:project\/applied|mentee\/(?:applications|tasks)|participate|profile|email)(?:\/.*)?$/;

// Signed-in flows that legacy emails and bookmarks link to and that Self Serve now serves. They are
// checked before RE_LEGACY_FLOW, which sends the rest home, and drop the query for the same reason,
// except the approval decision, which is carried over.
const RE_LEGACY_APPROVAL = /^\/email\/process-approval\/?$/;
// Self Serve's program-review page needs the decision and shows an invalid link without one;
// legacy approval emails send it as action=approve|decline.
const LEGACY_APPROVAL_DECISIONS = new Map([
  ['approve', 'approve'],
  ['decline', 'reject'],
]);
// The pathname is already percent-encoded, so the captured program id is safe to forward as is.
const RE_LEGACY_PROGRAM_MENTEES = /^\/project\/([^/]+)\/mentees\/?$/;
const SELF_SERVE_FLOWS: ReadonlyArray<readonly [RegExp, string]> = [
  // Includes the old invitation links, /participate/mentor/join|decline/{id}.
  [/^\/participate\/mentor(?:\/.*)?$/, '/mentorship/mentor'],
  [/^\/profile\/mentor\/edit\/?$/, '/mentorship/mentor/profile'],
  [/^\/mentee\/tasks\/?$/, '/mentorship/mentee/tasks'],
  [/^\/(?:mentee\/applications|project\/applied)\/?$/, '/mentorship/mentee'],
];

// The mentee id of a legacy /mentee/{id}[,{projectId}] path, or undefined. Plain string
// operations keep the cost linear in the path length, and over-long segments are ignored.
export function legacyMenteeId(pathname: string): string | undefined {
  if (!pathname.toLowerCase().startsWith(LEGACY_MENTEE_PREFIX)) return undefined;
  let segment = pathname.slice(LEGACY_MENTEE_PREFIX.length);
  if (segment.endsWith('/')) segment = segment.slice(0, -1);
  if (!segment || segment.length > MAX_LEGACY_MENTEE_SEGMENT_LENGTH || segment.includes('/')) {
    return undefined;
  }
  if (segment.startsWith(',')) return undefined;
  const separators = [segment.indexOf(','), segment.toLowerCase().indexOf('%2c', 1)].filter(
    (index) => index !== -1,
  );
  const id = separators.length ? segment.slice(0, Math.min(...separators)) : segment;
  return id || undefined;
}

// The Self Serve path a legacy signed-in link maps to, or undefined when it has none.
function selfServePath(pathname: string, searchParams: URLSearchParams): string | undefined {
  if (RE_LEGACY_APPROVAL.test(pathname)) {
    const programId = searchParams.get('id');
    if (!programId) return undefined;
    const path = `/mentorship/program-review/${encodeURIComponent(programId)}`;
    const decision = LEGACY_APPROVAL_DECISIONS.get(searchParams.get('action') ?? '');
    return decision ? `${path}?decision=${decision}` : path;
  }
  const programMentees = RE_LEGACY_PROGRAM_MENTEES.exec(pathname);
  if (programMentees) return `/mentorship/admin/${programMentees[1]}`;
  return SELF_SERVE_FLOWS.find(([pattern]) => pattern.test(pathname))?.[1];
}

export default defineEventHandler((event) => {
  const method = event.method.toUpperCase();
  if (method !== 'GET' && method !== 'HEAD') return;

  const { pathname, search, searchParams } = getRequestURL(event);
  const selfServe = selfServePath(pathname, searchParams);
  if (selfServe) {
    const base = useRuntimeConfig(event).public.selfServeUrl.replace(/\/$/, '');
    // 302, so browsers do not cache a redirect into another app's routes.
    return sendRedirect(event, `${base}${selfServe}`, 302);
  }
  // Checked first: /project/applied and /mentee/tasks would otherwise read as ids.
  if (RE_LEGACY_FLOW.test(pathname)) return sendRedirect(event, '/', 301);

  const program = RE_LEGACY_PROGRAM.exec(pathname);
  if (program) return sendRedirect(event, `/programs/${program[1]}${search}`, 301);
  const menteeId = legacyMenteeId(pathname);
  if (menteeId) return sendRedirect(event, `/mentees/${menteeId}${search}`, 301);
  const mentor = RE_LEGACY_MENTOR.exec(pathname);
  if (mentor) return sendRedirect(event, `/mentors/${mentor[1]}${search}`, 301);
});
