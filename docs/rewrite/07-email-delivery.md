<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# Mentorship Rewrite — 07: Email Delivery

Status: Approved — reviewed 2026-09-22; amended 2026-10-19 (see Decision log)
Related: [02-target-architecture.md](./02-target-architecture.md) (Integrations table, records the same rail), [01-current-system.md](./01-current-system.md) (legacy Mandrill setup), 09 mentor invitations (draft, [lfx-mentorship#177](https://github.com/linuxfoundation/lfx-mentorship/pull/177) — changes the invitation rows below)
Decision ticket: [linuxfoundation/lfx-self-serve#2188](https://github.com/linuxfoundation/lfx-self-serve/issues/2188)

The rewrite needs transactional email — mentor invitations, application decisions, task notifications. Legacy ([jobspring](https://github.com/linuxfoundation/jobspring)) sends via **Mandrill**, synchronously inside HTTP handlers, with about 47 templates authored in Mailchimp's editor and hand-synced by `curl`. This doc records what replaces it, and which of those templates the rewrite owes for feature parity.

## Decisions

| # | Question | Decision |
| --- | --- | --- |
| 1 | Delivery rail | **[lfx-v2-email-service](https://github.com/linuxfoundation/lfx-v2-email-service)** — NATS request/reply on `lfx.email-service.send_email`, via its Go client `pkg/api`. Not SendGrid, not a direct SES/Mandrill client. |
| 2 | Template ownership | **This repo.** Go `html/template` renders an HTML and a plain-text body per notification; no externally hosted templates. |
| 3 | Legacy template scope | **The [parity checklist](#parity-checklist) is the target**: every legacy template with a live send in jobspring whose trigger exists in the rewrite — 24 of 46. Excluded: employer-portal templates, the `SpecialRecipients` CC hack, and templates legacy no longer sends. |
| 4 | Keep Mandrill? | **No.** Mandrill is legacy-only. Mentorship holds no provider credentials of any kind. |

## Why this rail

- **No service sends its own email.** email-service owns the SMTP credentials, the sender and recipient allowlists, and bounce tracking. It runs in dev, staging, and prod, and [invite](https://github.com/linuxfoundation/lfx-v2-invite-service), [project](https://github.com/linuxfoundation/lfx-v2-project-service), [committee](https://github.com/linuxfoundation/lfx-v2-committee-service), [formation](https://github.com/linuxfoundation/lfx-v2-formation-service), and [member](https://github.com/linuxfoundation/lfx-v2-member-service) services already use it, so there is a pattern to copy.
- **SendGrid (COPS-433) is newsletter-only.** It is a provider switch inside newsletter-service, chosen for bulk-mail needs such as click tracking and per-publication sender reputation. There is no shared SendGrid rail to join.
- **In-repo templates are forced by the contract.** The relay accepts only pre-rendered mail. That also fixes legacy's worst trait: templates that were unversioned, unreviewed, and drifted from the code filling them.

The full research is in the comments on [linuxfoundation/lfx-self-serve#2188](https://github.com/linuxfoundation/lfx-self-serve/issues/2188).

## Contract

`pkg/api.SendEmailRequest` — `to`, `subject`, `html`, `text` all required; optional `from` (domain-allowlisted), `from_display_name` (a free display-name string — **no domain check**), `reply_to` (domain-allowlisted), `group_id`. Success replies `SendEmailResponse{email_id, group_id}`; failure replies `SendEmailErrorResponse{error}`.

**Sender identity.** Mentorship does not set `from`, so mail goes from the platform default — `noreply@lfx.linuxfoundation.org` in prod, already allowlisted. It sets only `from_display_name`, to `LFX Mentorship` (the relay default is `LFX Self Serve`). Confirm the sending domain with Cloud Ops before the first non-dev send.

| Limit | Consequence for Mentorship |
| --- | --- |
| **No send retry** | A refused send is lost unless the caller re-publishes. Mentorship does not in v1. |
| **Accepted is not delivered** | A success reply means SES accepted the message. Bounces arrive later on `lfx.email-service.email_failed` ([email-service#29](https://github.com/linuxfoundation/lfx-v2-email-service/pull/29)), a core-NATS publish. See [Bounces](#bounces). |
| No attachments, CC, or BCC | Nothing on the checklist needs them. One message per recipient. |
| Non-prod recipient allowlist | Dev and staging deliver only to `linuxfoundation.org`. A blocked recipient gets a normal success reply with empty `email_id` and `group_id`, not an error — treat it as sent, and test with `linuxfoundation.org` addresses, including the staff inboxes. |
| Headers | The relay strips CR/LF and encodes the subject, so no header sanitiser is needed here. |
| Names | Program, term, and people's names are user-written and mailed from the platform's own address. The API rejects a program or person name with a control character or a URL, and `render` cleans all three: it drops URL schemes, puts a zero-width space after the dots of a domain or IPv4 address so mail clients do not link it, and caps names and subjects at 255 characters. A name inside a subject is capped at 100, so the wording after it is never cut off. |

## Parity checklist

02 promises "same email notifications" as legacy. This table is what that means. Source: every `Send*` method under jobspring [`backend/email/`](https://github.com/linuxfoundation/jobspring/tree/main/backend/email) and its call sites on `main` as of 2026-09-29. A template counts as **live** when at least one call site is not commented out. Legacy copy is a content starting point, not a contract.

Status column: **hook** — a `Notifier` method exists but delivers nothing yet; **none** — the rewrite transition exists with no `Notifier` call, unless the row says the transition is missing; **cron** — needs a scheduled job; **done** — template and send shipped. Update the column as rows ship.

| Legacy template | To | Rewrite trigger | Status |
| --- | --- | --- | --- |
| **Programs** | | | |
| `admin-mentorship-submission-confirmation` | Program Admin | program created as `pending` | done: `NotifyProgramSubmitted` from `Create`/`CreateEnrollment` |
| `communitybridge-review-mentorship-submission` | LF staff review inbox | program created as `pending` — the notification-only replacement for the signed approval link ([02](./02-target-architecture.md)) | done: `NotifyProgramSubmitted` — to `EMAIL_REVIEW_INBOX`, names the submitter, and links to Self Serve with no approve or reject links |
| `admin-mentorship-submission-approved` | Program Admin | program `pending → published` | done: `NotifyProgramDecided` from `Decide`; `Unhide` (`hidden → published`) sends nothing |
| `admin-mentorship-submission-rejected` | Program Admin | program `pending → rejected` | done: `NotifyProgramDecided` from `Decide` — links the legacy LF support desk, still to be confirmed current; a rejected program is final, so the copy does not invite a resubmission |
| `admin-project-edited-notification` | Program Admin | Program Admin edits a program that is not `rejected` | none |
| **Mentors** | | | |
| `mentor-project-invite` | invited mentor | mentor added to a program (`invited`) | done: `NotifyMentorInvited` — links to Self Serve `/mentorship/mentor/invites?token=…`; the link does not expire, and inviting the same person again re-sends it. An address with no LF account gets `mentor_invited_no_account` (`NotifyMentorInvitedByEmail`) instead: create an LF account with that address, create a mentor profile, then answer ([09](./09-mentor-invitations.md#email-invitations)) |
| `admin-mentor-accepted` | active Program Admins | mentor accepts the invite (`invited → approved`) | done: `NotifyAdminMentorAccepted` from `AcceptInvite` |
| `admin-mentor-declined` | active Program Admins | mentor declines the invite (`invited → declined`) | done: `NotifyAdminMentorDeclined` from `DeclineInvite` |
| `mentor-admin-declined` | mentor | Program Admin declines a mentor's request (`requested → declined`); revoking an invite (`invited → declined`) sends nothing | done: `NotifyMentorDeclined` after the write — from the member `Update` |
| `mentor_approved` (new, no legacy row) | mentor | Program Admin approves a mentor's request (`requested → approved`) | done: `NotifyMentorApproved` after the write — from the member `Update` ([#382](https://github.com/linuxfoundation/lfx-mentorship/issues/382)) |
| `admin-new-mentor-request` | active Program Admins | mentor requests to join a program | done: `NotifyAdminMentorRequested` — from `RequestMentorship` (a new `requested` member row, or a `withdrawn` one reopened). The apply route takes mentee applications only |
| `admin-mentor-withdrew-request` | active Program Admins | mentor request `→ withdrawn` | done: `NotifyAdminMentorWithdrew` — from `WithdrawMine` (`requested`/`pending → withdrawn`) |
| `admin-mentor-removed-project` | active Program Admins | active mentor leaves (member `approved → withdrawn`) | none — transition missing: only a Program Admin can withdraw a member today, so mentors need a way to leave |
| **Mentee applications** | | | |
| `mentee-application-received` | mentee | application created with role `mentee`; lists the prerequisite tasks | done: `NotifyMenteeApplicationReceived` — on a new application and on a reapplication |
| `admin-review-mentee-application` | active Program Admins | last prerequisite task submitted | done: `NotifyAdminTasksSubmitted` — counts `submitted` and `complete`, fires only when `tasks_submitted` first turns true |
| `mentee-mentorship-accepted` | mentee | application `→ accepted` | done: `NotifyMenteeAccepted` |
| `hr-mentee-accepted` | LF staff copy inbox and the Program Admin | application `→ accepted`; carries attendance type and term dates | done: `NotifyMenteeAccepted` — also lists the active Program Admins; the copy-inbox notice alone carries the mentee's country of residence |
| `mentee-application-declined` | mentee | application `→ declined` | done: `NotifyMenteeDeclined` — from `Update`, and for each mentee in a bulk decline or a term close |
| `mentee-application-withdrawn` | mentee | application `→ withdrawn` | done: `NotifyMenteeWithdrawn` — on self-withdrawal and both assisted withdrawals |
| `admin-mentee-application-withdrawn` | active Program Admins | application `→ withdrawn` | done: `NotifyMenteeWithdrawn` |
| `mentee-mentee-graduated-v2` | mentee | application `accepted → graduated` | done: `NotifyMenteeGraduated` — a certificate letter naming the term dates and the program's active mentors |
| **Tasks** | | | |
| `mentee-new-task-assigned-v2` | mentee | task created for an application by a reviewer | done: `NotifyMenteeTaskAssigned` from `TaskService.Create`; prerequisite tasks cloned at application time are listed in the receipt instead |
| `mentee_contact_message` (new, no legacy row) | chosen approved mentors and/or active Program Admins | an accepted or graduated mentee sends a message from Self Serve | done: `SendMenteeContactMessage` from `ApplicationService.SendContactMessage`; the recipients are resolved while the mentee waits and the emails go in the background; one message per application every 2 minutes; names the mentee's address to reply to, since Reply-To is limited to `linuxfoundation.org` ([#509](https://github.com/linuxfoundation/lfx-mentorship/issues/509)) |
| `mentee_task_changes_requested` (new, no legacy row) | accepted mentee | a review sends a task back (`submitted → incomplete`), with the reviewer's reason | done: `NotifyMenteeTaskChangesRequested` from `TaskService.Update`; an applicant whose prerequisite is sent back gets nothing ([#381](https://github.com/linuxfoundation/lfx-mentorship/issues/381)) |
| **Profiles** | | | |
| `mentee-new-profile-submitted` | mentee | first mentee profile saved | none |
| `mentor-mentorship-profile-submitted` | mentor | first mentor profile saved | none |
| **Scheduled** | | | |
| `mentee-incomplete-prerequisite-reminder` | mentee | pending application with incomplete prerequisite tasks, before the term's application deadline | cron — the rewrite has no such CronJob yet |

Three rows are confirmation-only mail (`admin-project-edited-notification` and the two profile confirmations). They are in scope by the rule above; product may cut them without loss of function.

**Not ported.**

- **Employer portal (6)**, dropped with the feature ([02](./02-target-architecture.md)): `organization-employer-profile-confirmation`, `communitybridge-review-organization-profile`, `organization-employer-profile-approved`, `organization-employer-profile-rejected`, `mentor-employer-recommendation`, `admin-new-mentor-invited-notice`. The HR acceptance notice is *not* in this group — it is an LF-staff notification and stays.
- **Already dead in legacy (16)** — every call site commented out, so users stopped receiving them long ago: `admin-mentee-accepted`, `admin-mentee-application-accepted`, `admin-mentee-application-received`, `admin-mentee-graduated`, `admin-mentorship-project-invite`, `admin-new-task-assigned-v2`, `admin-task-status-changed-v2`, `mentee-mentee-graduated` (superseded by `-v2`), `mentee-task-status-changed-v2`, `mentor-mentee-accepted`, `mentor-mentee-application-received`, `mentor-mentee-application-withdrawn`, `mentor-mentee-graduated`, `mentor-mentorship-application-submitted`, `mentor-new-task-assigned-v2`, `mentor-task-status-change-v2`. Notably, **no task-status-change email is live** in legacy, and mentors receive no application or task mail at all.
- **`SpecialRecipients`** — the prod-only CC of two contractor addresses on acceptance mail. A configurable staff inbox covers the need.

## Implementation shape

[`domain.Notifier`](../../backend/internal/domain/notifier.go) is the swap point. The email implementation lives in [`internal/infrastructure/email`](../../backend/internal/infrastructure/email/) and is wired whenever the NATS URL is set.

- **Transport.** Reuse the NATS connection the backend already opens for `FGA_NATS_URL` ([`server.go`](../../backend/cmd/mentorship-api/server.go)). No new client, URL, or flag. Without the URL, the existing [`LogNotifier`](../../backend/internal/infrastructure/notifier.go) stays wired.
- **Recipients.** `Notifier` methods take the domain models the service already holds. The email implementation looks up addresses — the user, the program's active Program Admins, the staff inboxes from config — then renders and sends. A user with no email is logged and skipped. 09 uses the same shape. The v1 methods still take IDs and the notifier loads the models itself; moving them to models is a follow-up.
- **Interface changes.** Split `NotifyMentorDeclined` in two: a Program Admin declining a mentor mails the mentor (`NotifyMentorDeclined`); a mentor declining an invite mails the Program Admins (`NotifyAdminMentorDeclined`). `NotifyAdminMentorAccepted` sends `admin-mentor-accepted`. `NotifyAdminTasksSubmitted` sends `admin-review-mentee-application`. `NotifyMenteeAccepted` sends `mentee-mentorship-accepted` and `hr-mentee-accepted`. Every other trigger adds one method when its feature ships, and that method sends all of the trigger's rows.
- **Templates.** HTML and text per row, embedded with `//go:embed`, a shared layout, and a subject per template. Copy the adapter and loader from invite-service ([`email_sender.go`](https://github.com/linuxfoundation/lfx-v2-invite-service/blob/main/internal/infrastructure/nats/email_sender.go), [`templates.go`](https://github.com/linuxfoundation/lfx-v2-invite-service/blob/main/internal/infrastructure/smtp/templates.go)).
- **Sends.** Run each send in a detached goroutine (context from `context.WithoutCancel`), log failures, and never fail the business operation. member-service makes the same best-effort send inline in its HTTP path; Mentorship detaches because one event can mail several recipients (the mentee, the HR inbox, every active Program Admin), and inline sends would add a round trip each to the response. `Server.Shutdown` waits for in-flight sends within its existing timeout, then closes NATS and the database pool; whatever is still queued is abandoned and logged (`in-flight email notifications abandoned at shutdown`). Since sends are paced (below), a rollout during a large bulk operation can abandon minutes of queued mail. No outbox in v1; a durable queue is the follow-up if that loss is not acceptable.
- **Pacing and throttling.** Every service shares one SES sending rate, and on 2026-10-31 the prerequisite-reminder batch exceeded it (then 14 per second in prod) and lost 99 sends ([#406](https://github.com/linuxfoundation/lfx-mentorship/issues/406)); prod has since been raised to 50 per second ([lfx-self-serve-ops#1263](https://github.com/linuxfoundation/lfx-self-serve-ops/issues/1263)). Each process paces its own sends to `EMAIL_SEND_RATE`, so the budget is `EMAIL_SEND_RATE × maxReplicas + prerequisiteReminderCronJob.sendRate`, with room left for other services. The chart defaults, 1/s per API pod (ten at most) and 4/s for the job, total 14/s so they fit an account still at the SES starting rate; prod raises them in its ArgoCD values. A rollout at the ceiling briefly adds the default 25% surge and pods still draining their queue; that overshoot is accepted rather than budgeted, and the throttled sends are retried. Waiting for the rate is not under the 30-second lookup deadline, so a slow batch is delayed rather than dropped; each request is bounded by the client's own timeout. At 1/s per pod a bulk operation is slow: declining 300 mentees queues about 600 sends with their copies, roughly 10 minutes on one pod. A send the email service answers with `sending throttled` ([email-service#51](https://github.com/linuxfoundation/lfx-v2-email-service/pull/51), v0.2.5) is retried with exponential backoff (5 attempts from 1s, jittered, at most 15s of waiting); any other failure is logged and not retried.
- **Config.** New required values, guarded in `templates/validate.yaml` and at startup when the NATS URL is set: `PUBLIC_SITE_URL` and `SELF_SERVE_URL` for links (management pages live in Self Serve, per [02](./02-target-architecture.md)), `EMAIL_COPY_INBOX` (see Copies of sent mail), and `EMAIL_REVIEW_INBOX`, the comma-separated LF staff inboxes told about each program submitted for review. The HR notice goes out once per acceptance, without legacy's once-per-program dedupe.
- **Testing on real data.** Optional `EMAIL_ALLOWED_RECIPIENTS`, a comma-separated list of addresses: when set, only those addresses get mail, and every other send, the copy inbox included, is logged as suppressed. A plus-addressed variant of a listed address (`user+tag@domain`) matches too, so test accounts need no listing. Set it in prod while testing before go-live, since the email service's own recipient-domain filter is shared by every LFX service and is open in prod. Empty sends to everyone; a value with no addresses, such as `,`, fails startup rather than sending to everyone. To send nothing, list a single unused address.
- **Copies of sent mail.** Legacy relied on Mandrill's activity log, which keeps message content for 30 days; email-service keeps only the recipient, subject, and delivery status. `EMAIL_COPY_INBOX` is one staff inbox, a Google Group readable on the web (`lfx-mentorship-dev@linuxfoundation.org` in dev and staging, `lfx-mentorship-sent@linuxfoundation.org` in prod). It gets the HR notice for every acceptance and a copy of every other email except prerequisite reminders, with the subject prefixed `[Sent to <recipient>]`. Reminders go out in daily bulk, and copying them doubled the batch against the SES rate. A message already addressed to the copy inbox, such as the HR notice or a review notice when the review inbox is the same group, is not copied again. Copies are made before `EMAIL_ALLOWED_RECIPIENTS` applies, so during prod testing a listed copy inbox shows the mail real users would have received; an unlisted one gets nothing. No copies are stored in the database.
- **HR notice content.** The mentee's country of residence comes from the mentee profile address and is rendered as `Name (CODE)`, e.g. `India (IN)`; the code keeps it unambiguous where current English names differ from legacy's table. It goes only to the copy inbox: Program Admins cannot read a mentee's address anywhere else in the rewrite.
- **Not in v1:** storing `email_id`, subscribing to `email_failed`, `reply_to`, a custom `from`, CC.

### Bounces

Reacting to a bounce is the sender's job, not the relay's. For v1 we accept the gap: every notification has a UI path that shows the same state. The one risk is a bounced mentor invitation, which leaves the mentor with no signal. If that matters, store the returned `email_id` on the invitation, subscribe to `email_failed`, and show delivery state to the Program Admin. No other consumer does this yet.

## Out of scope

- **HMAC-signed approval links.** Program approval happens in Self Serve, so its email is a notification only.
- **Bulk and marketing mail**, and with it unsubscribe handling.

## Decision log

| Date | Decision |
| --- | --- |
| 2026-09-22 | Approved on [lfx-mentorship#166](https://github.com/linuxfoundation/lfx-mentorship/pull/166). The email-service author and the platform lead confirmed decision 1 — "the point is to have a central service for this purpose" — and that COPS-433 does not move new consumers to SendGrid. API gaps go to the email-service team, not local workarounds. Retry stays the caller's job until the service adds it. Mentorship uses the shared `lfx.linuxfoundation.org` sending domain, pending Cloud Ops. |
| 2026-09-28 | email-service publishes bounce and delivery events ([email-service#29](https://github.com/linuxfoundation/lfx-v2-email-service/pull/29)), closing the push-on-bounce ask from the review. |
| 2026-09-29 | Decision 3 replaced by the parity checklist. Earlier pairings of `NotifyAdminTasksSubmitted`, `NotifyMenteeAccepted`, and `NotifyMentorDeclined` with `admin-new-task-assigned-v2`, `admin-mentee-accepted`, and `mentor-admin-declined` alone withdrawn. Reuse the NATS connection, resolve recipients in the notifier, detach sends with no outbox and drain them on shutdown, keep the HR notice, defer bounce handling. |
| 2026-10-01 | First seven checklist rows shipped. The staff review inbox is deferred to the program-submission rows. The mentee's country of residence goes to the HR inbox only, as `Name (CODE)`. |
| 2026-10-07 | `EMAIL_ALLOWED_RECIPIENTS` added so prod can be tested on real data without mailing real users. It filters in the notifier, because the email service's recipient-domain filter is platform-wide and open in prod. |
| 2026-10-13 | Twelve more checklist rows shipped: the program, mentor-request, mentee-application, and task-assigned rows. `EMAIL_REVIEW_INBOX` added for the staff review notice. Bulk declines, including a term close, mail each declined mentee. Mentor-role applications are a live path, so they trigger the mentor-request rows alongside `RequestMentorship`. Still open: the three confirmation-only rows, `admin-mentor-removed-project` (needs a mentor self-leave flow), and the prerequisite reminder CronJob. |
| 2026-10-19 | `EMAIL_COPY_INBOX` added so Support and Engineering can see every email sent, replacing Mandrill's activity log. A Google Group per environment, requested in [lfx-self-serve#3529](https://github.com/linuxfoundation/lfx-self-serve/issues/3529), rather than a `sent_emails` table, SES Mail Manager archiving, or BCC (which email-service does not offer). It replaces `EMAIL_HR_INBOX`: the HR notice goes to the same group, and `menteedocs@linuxfoundation.org` is no longer sent anything. Legacy mailed that address only the first acceptance of each program, and the people who act on acceptances read the group. |
| 2026-11-03 | Sends paced to `EMAIL_SEND_RATE` and throttled sends retried with backoff, after the 2026-10-31 reminder batch exceeded the shared SES rate ([#406](https://github.com/linuxfoundation/lfx-mentorship/issues/406)). Prerequisite reminders are no longer copied to `EMAIL_COPY_INBOX`: the copies doubled the batch, and Support can see a reminder's content from any mentee's task list. The `sending throttled` reply comes from [email-service#51](https://github.com/linuxfoundation/lfx-v2-email-service/pull/51), released in v0.2.5. Prod's SES rate was raised from 14 to 50 per second the same day ([lfx-self-serve-ops#1263](https://github.com/linuxfoundation/lfx-self-serve-ops/issues/1263)). |
| 2026-11-10 | A review that sends a submitted task back emails the mentee, with the reason from the optional `reason` on `PATCH /v1/tasks/{id}/review` ([#381](https://github.com/linuxfoundation/lfx-mentorship/issues/381)). An enhancement, not parity: legacy sent no task-status email. Accepted mentees only, to keep the volume down; the reason is not stored. |
| 2026-11-20 | When a Program Admin approves a mentor's request (`requested → approved`), `NotifyMentorApproved` emails the mentor with a link to Self Serve `/mentorship/mentor` ([#382](https://github.com/linuxfoundation/lfx-mentorship/issues/382)). An enhancement, not parity. |
