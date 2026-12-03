// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

import { expect, type APIRequestContext, type Page } from '@playwright/test';
import { gotoHydrated } from './fixtures';

// The Program Admin's pages in Self Serve (/mentorship/admin/<programId>).

export interface AdminProgramTerm {
  id: string;
  name: string;
  status: string;
}

/** The program's terms, as its admin reads them. */
export async function programTerms(
  request: APIRequestContext,
  programId: string,
): Promise<AdminProgramTerm[]> {
  const response = await request.get(`/api/mentorship/admin/programs/${programId}`);
  expect(response.status(), `GET admin/programs/${programId}`).toBe(200);
  return ((await response.json()) as { terms: AdminProgramTerm[] }).terms;
}

async function openAdminProgram(page: Page, programId: string): Promise<void> {
  await gotoHydrated(page, `/mentorship/admin/${programId}`);
  await expect(page.getByTestId('mentorship-current-mentees-tab')).toBeVisible();
}

/** Invites a user as a mentor from the program's Mentors tab, by LFID. */
export async function inviteMentor(page: Page, programId: string, lfid: string): Promise<void> {
  await openAdminProgram(page, programId);
  await page.getByTestId('mentorship-program-detail-tab-mentors').click();
  await expect(page.getByTestId('mentorship-mentors-tab')).toBeVisible();
  await page.getByTestId('mentorship-mentors-invite').locator('button').click();
  const dialog = page.getByTestId('mentorship-mentors-invite-dialog');
  await dialog.locator('#mentorship-mentors-invite-search').fill(lfid);
  await dialog.getByTestId(`mentorship-mentors-candidate-${lfid}`).click();
  await dialog.getByTestId('mentorship-mentors-invite-send').locator('button').click();
  await expect(page.getByText('Invitation sent.', { exact: true })).toBeVisible();
}

export type ApplicationAction = 'Accept' | 'Decline' | 'Graduate' | 'Undo';

const ACTION_DONE: Record<ApplicationAction, string> = {
  Accept: 'Application accepted',
  Decline: 'Application declined',
  Graduate: 'Mentee graduated',
  // Undo on a mentorship ended without graduating.
  Undo: 'Mentee back to Accepted',
};

/**
 * Picks an action from an application's row on the Current Mentees tab. A new application can
 * take a few seconds to reach the list, so the page is reloaded until its row shows.
 */
async function pickRowAction(
  page: Page,
  programId: string,
  applicationId: string,
  action: string,
): Promise<void> {
  const actions = page.getByTestId(`mentorship-current-mentee-actions-${applicationId}`);
  await expect(async () => {
    await openAdminProgram(page, programId);
    await expect(actions).toBeVisible({ timeout: 10_000 });
  }).toPass({ timeout: 90_000 });
  await actions.click();
  await page.getByRole('menuitem', { name: action, exact: true }).click();
}

/** Accepts, declines, graduates or undoes an ended mentorship from the application's row. */
export async function decideApplication(
  page: Page,
  programId: string,
  applicationId: string,
  action: ApplicationAction,
): Promise<void> {
  await pickRowAction(page, programId, applicationId, action);
  if (action === 'Accept') {
    await expect(page.getByTestId('mentorship-admin-accept-dialog')).toBeVisible();
    await page.locator('[data-test="mentorship-admin-accept-attendance"]').click();
    await page.getByRole('option', { name: 'Full time', exact: true }).click();
    await page.getByTestId('mentorship-admin-accept-confirm').getByRole('button').click();
  } else {
    await page
      .locator('.p-confirmdialog')
      .getByRole('button', { name: action, exact: true })
      .click();
  }
  await expect(page.getByText(ACTION_DONE[action])).toBeVisible();
}

/** The End without graduating answers the journey uses, with the status label each sets. */
export const END_REASONS = {
  droppedOut: { reason: 'The mentee left or stopped responding', label: 'Dropped out' },
  adminWithdrawn: { reason: "A reason outside the mentee's control", label: 'Withdrawn by admin' },
} as const;

export type EndReason = (typeof END_REASONS)[keyof typeof END_REASONS];

/**
 * Ends an accepted mentee's mentorship from their row with End without graduating, giving the
 * reason and, when `additionalNote` is set, the optional additional note.
 */
export async function endMentorship(
  page: Page,
  programId: string,
  applicationId: string,
  { reason, label }: EndReason,
  additionalNote?: string,
): Promise<void> {
  await pickRowAction(page, programId, applicationId, 'End without graduating');
  const dialog = page.getByTestId('mentorship-admin-end-mentorship-dialog');
  await expect(dialog).toBeVisible();
  await dialog.getByText(reason, { exact: true }).click();
  if (additionalNote) {
    await dialog.locator('[data-test="mentorship-admin-end-mentorship-note"]').fill(additionalNote);
  }
  await dialog.getByTestId('mentorship-admin-end-mentorship-confirm').getByRole('button').click();
  await expect(page.getByText(`Mentee marked ${label}`)).toBeVisible();
}

export interface AdminApplication {
  id: string;
  status: string;
  /** The reviewer note, which ending a mentorship appends its reason to. */
  note?: string;
  otherApplications?: { programId: string; status: string }[];
}

const PAGE_SIZE = 10;

/** Every application in the program, as its admin lists them on the given tab. */
async function programApplications(
  request: APIRequestContext,
  programId: string,
  type: 'current' | 'past',
): Promise<AdminApplication[]> {
  const applications: AdminApplication[] = [];
  for (let offset = 0; ; offset += PAGE_SIZE) {
    const path = `/api/mentorship/admin/programs/${programId}/mentees?type=${type}&offset=${offset}&limit=${PAGE_SIZE}`;
    const response = await request.get(path);
    expect(response.status(), `GET ${path}`).toBe(200);
    const { data, total } = (await response.json()) as { data: AdminApplication[]; total: number };
    applications.push(...data);
    if (offset + PAGE_SIZE >= total) return applications;
  }
}

/** One application in the program, as its admin reads it from either mentee tab. */
export async function adminApplication(
  request: APIRequestContext,
  programId: string,
  applicationId: string,
): Promise<AdminApplication> {
  for (const type of ['current', 'past'] as const) {
    const found = (await programApplications(request, programId, type)).find(
      ({ id }) => id === applicationId,
    );
    if (found) return found;
  }
  throw new Error(`application ${applicationId} is not listed in program ${programId}`);
}

/** Adds a term to the program that takes applications from today, as its admin. */
export async function createOpenTerm(
  request: APIRequestContext,
  programId: string,
  name: string,
): Promise<string> {
  const today = new Date();
  const start = new Date(Date.UTC(today.getUTCFullYear(), today.getUTCMonth() + 1, 1));
  const end = new Date(Date.UTC(start.getUTCFullYear(), start.getUTCMonth() + 3, 1));
  const applicationEnd = new Date(Date.UTC(start.getUTCFullYear(), start.getUTCMonth() + 1, 0));
  const day = (date: Date): string => date.toISOString().slice(0, 10);
  const response = await request.post(`/api/mentorship/admin/programs/${programId}/terms`, {
    data: {
      name,
      startDate: day(start),
      endDate: day(end),
      applicationStartDate: day(today),
      applicationEndDate: day(applicationEnd),
    },
  });
  expect(response.status(), `create term ${name}`).toBe(201);
  return ((await response.json()) as { id: string }).id;
}

async function setApplicationStatus(
  request: APIRequestContext,
  applicationId: string,
  status: 'accepted' | 'declined',
): Promise<void> {
  // Declining an accepted mentee ends their mentorship, which needs a note with the reason.
  const data =
    status === 'accepted'
      ? { status, attendanceType: 'full_time' }
      : { status, note: 'Declined by the journey test cleanup.' };
  const response = await request.patch(
    `/api/mentorship/admin/applications/${applicationId}/status`,
    { data },
  );
  expect(response.status(), `set ${applicationId} ${status}`).toBeLessThan(300);
}

const SETTLED = ['declined', 'withdrawn'];
// Statuses that end an accepted mentorship; each can only go back to accepted.
const ENDED = ['graduated', 'dropped_out', 'removed', 'admin_withdrawn'];

/**
 * Declines every application in the program, as its admin, so the program can be hidden and the
 * mentees can apply again. An ended mentorship, such as a graduation, is walked back to accepted
 * first.
 */
export async function declineAllApplications(
  request: APIRequestContext,
  programId: string,
): Promise<void> {
  for (const type of ['current', 'past'] as const) {
    for (const { id, status } of await programApplications(request, programId, type)) {
      if (SETTLED.includes(status)) continue;
      if (ENDED.includes(status)) await setApplicationStatus(request, id, 'accepted');
      await setApplicationStatus(request, id, 'declined');
    }
  }
}
