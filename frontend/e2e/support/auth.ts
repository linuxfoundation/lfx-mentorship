// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

import { errors, type Locator, type Page } from '@playwright/test';
import type { Credentials } from '../users';

const AUTH0_URL = /auth0\.com/;

// The cookie consent banner covers the sign-in button, and the bottom of Self Serve pages.
export const HIDE_COOKIE_BANNER =
  '#transcend-consent-manager { display: none !important; pointer-events: none !important; }';

// Enters a credential without Playwright recording it: fill() and type() title their report
// steps with the text (`Fill "<value>"`), and reports are uploaded from CI. Evaluate steps are
// titled without their arguments; the setup project also turns traces off.
async function enterCredential(field: Locator, value: string): Promise<void> {
  await field.evaluate((input: HTMLInputElement, text: string) => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, text);
    input.dispatchEvent(new Event('input', { bubbles: true }));
    input.dispatchEvent(new Event('change', { bubbles: true }));
  }, value);
}

// The sign-in page adds this alert when it rejects a sign-in, e.g. "Wrong credentials".
const SIGN_IN_ERROR = '.alert.error';
// Well inside the setup project's 60s test timeout, so a stuck sign-in fails with this file's
// message rather than a bare test timeout, even after a slow page load before the click.
const LEAVE_SIGN_IN_TIMEOUT = 15_000;

// Waits for the page to leave the sign-in form for the app or the consent screen. A rejected
// sign-in fails with the page's own message, and one stuck on another Auth0 screen names it.
async function leaveSignInForm(page: Page, username: string): Promise<void> {
  const error = page.locator(SIGN_IN_ERROR);
  const outcome = await Promise.race([
    page
      .waitForURL((url) => !AUTH0_URL.test(url.href) || url.pathname.startsWith('/u/consent'), {
        // The redirect itself, not the next page's load event, ends the sign-in form.
        waitUntil: 'commit',
        timeout: LEAVE_SIGN_IN_TIMEOUT,
      })
      .then(() => 'left' as const),
    error.waitFor({ timeout: LEAVE_SIGN_IN_TIMEOUT }).then(() => 'rejected' as const),
  ]).catch((err: unknown) => {
    if (err instanceof errors.TimeoutError) return 'stuck' as const;
    throw err;
  });
  if (outcome === 'rejected') {
    // The message reaches the public CI log, so it must not carry the account's username.
    const message = (await error.innerText())
      .trim()
      .replace(new RegExp(username.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'), 'gi'), '<username>');
    throw new Error(`The LFX sign-in page rejected the sign-in: "${message}"`);
  }
  if (outcome === 'stuck') {
    throw new Error(`Sign-in did not finish: still on Auth0 at ${new URL(page.url()).pathname}`);
  }
}

/** Signs in on the LFX sign-in page; the page must be on it, or redirecting to it. */
export async function signIn(page: Page, { username, password }: Credentials): Promise<void> {
  await page.waitForURL(AUTH0_URL);
  await page.addStyleTag({ content: HIDE_COOKIE_BANNER });
  await enterCredential(page.getByRole('textbox', { name: 'Username or Email' }), username);
  await enterCredential(page.getByRole('textbox', { name: 'Password' }), password);
  // The banner can mount after the form, so hide it again just before clicking.
  await page.addStyleTag({ content: HIDE_COOKIE_BANNER });
  // Exact: the page's "Sign in with GitLab" (and similar) buttons also contain "sign in".
  await page.getByRole('button', { name: 'SIGN IN', exact: true }).click();
  await leaveSignInForm(page, username);
  // Auth0 may ask for consent after an account's first sign-in.
  const consent = page.getByRole('button', { name: /accept|authorize|allow/i }).first();
  if (new URL(page.url()).pathname.startsWith('/u/consent')) await consent.click();
  await page.waitForURL((url) => !AUTH0_URL.test(url.href));
}
