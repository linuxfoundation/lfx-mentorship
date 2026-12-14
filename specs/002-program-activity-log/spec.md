<!-- Copyright The Linux Foundation and each contributor to LFX. -->
<!-- SPDX-License-Identifier: MIT -->

# Feature Specification: Program Activity Log

**Feature Branch**: `002-program-activity-log`

**Created**: 2026-12-08

**Status**: Draft

**Input**: User description: "please check the details here https://github.com/linuxfoundation/lfx-mentorship/issues/494 and on this PR : https://github.com/linuxfoundation/lfx-mentorship/pull/504"

Sources: issue [#494](https://github.com/linuxfoundation/lfx-mentorship/issues/494) (the feature, phase 1),
PR [#504](https://github.com/linuxfoundation/lfx-mentorship/pull/504) (`docs/activity-log.md`, the design reviewed by
the platform team on 2026-12-07). This replaces [#399](https://github.com/linuxfoundation/lfx-mentorship/issues/399)
(`updated_by` columns and an email to the Program Creator).

## Clarifications

### Session 2026-12-08

- Q: In the Activity tab, how should the person who made a change be identified? → A: By the name
  in their LFX profile, falling back to their LF username when no name is available.
- Q: When an admin saves a program or term without actually changing anything, should a history
  entry be recorded? → A: No. A save that changes no recorded field creates no entry.
- Q: If changes stop reaching the history for a long time, how should the team find out? → A: From
  error logs only, with no alert. The team checks the logs when someone reports a problem.

## User Scenarios & Testing *(mandatory)*

### User Story 1 - See who changed a program and its terms (Priority: P1)

Several people can manage one program, and today nothing records which of them changed what. A
Program Admin or Project Admin opens the program's admin page and selects a new **Activity** tab.
It lists every administrative change to the program and its terms, newest first. Each entry shows
who made the change, when, and what changed. An edit names each changed field with its old and new
value, for example "Applications close: Jan 10 → Jan 24".

**Why this priority**: this is the problem the feature exists to solve. On its own it answers "who
changed this program, and when?", which is the question raised when several admins share a program.

**Independent Test**: as one admin, edit a program field, publish the program, and close a term.
Then, signed in as a second admin of the same program, open the Activity tab. All three changes are
listed, newest first, each with the first admin's name, the time, and the old and new values.

**Acceptance Scenarios**:

1. **Given** a Program Admin edits a program's application close date, **When** any admin of that
   program opens the Activity tab, **Then** an entry shows that Program Admin, the time of the edit,
   and "Applications close: <old date> → <new date>".
2. **Given** an approver publishes, rejects, hides, unhides or archives a program, **When** an admin
   opens the Activity tab, **Then** the status change is listed with the approver as the actor.
3. **Given** a term is created, edited, closed, reopened or deleted by an admin, **When** the
   Activity tab is opened, **Then** each of those changes is listed with that admin as the actor.
4. **Given** a term closes automatically because its end date passed, **When** the Activity tab is
   opened, **Then** the closing is listed with "System" as the actor.
5. **Given** an admin changes the logo or a task template, **When** the entry is shown, **Then** it
   says that field changed without showing the old and new content.
   - **Given** an admin changes the program description, **When** the admin expands the entry's
     changes, **Then** it shows the old and new description side by side, as plain text.
   - **Given** any edit, **When** the Activity tab is opened, **Then** the entry's changes start
     collapsed behind "Show changes".
   - **Given** the admin picks an action and a date range, **When** the tab reloads, **Then** it
     lists only entries with exactly that label, for that object, in that range. For example,
     "Closed" under Term lists term closings only; "Deleted" under Term includes a term deleted
     through a status change; "Removed" under Mentor or Program Admin includes both a deleted
     membership and an active mentor moved to withdrawn. With no match, it shows "No activity
     matches these filters" and a way to clear them.
6. **Given** an admin adds two skills and removes one, **When** the entry is shown, **Then** it lists
   the skills added and the skill removed.
7. **Given** a mentor, a mentee, or a signed-in user with no role on the program, **When** they try
   to read the program's activity, **Then** they are refused, and no tab or history is shown to them.

---

### User Story 2 - See who changed the program's mentors and Program Admins (Priority: P2)

The Activity tab also lists changes to who belongs to the program: a mentor or Program Admin
invited or added, a request to join approved or declined, a member removed. Actions a mentor takes
for themself (asking to join, accepting or declining an invitation, withdrawing) are recorded, but
the tab does not show them, because it is a log of administrative actions.

**Why this priority**: membership decisions are the second most common administrative action and
the most sensitive, since they decide who can manage the program. Story 1 is still useful without
this story.

**Independent Test**: as an admin, invite a mentor, approve another mentor's request, and remove a
third mentor. Have a fourth mentor withdraw. The Activity tab lists the three admin actions and does
not list the withdrawal.

**Acceptance Scenarios**:

1. **Given** an admin invites or adds a mentor or Program Admin, approves or declines a request,
   or removes a member, **When** the Activity tab is opened, **Then** the action is listed with that
   admin as the actor and names the member affected.
2. **Given** a mentor asks to join, withdraws, or accepts or declines an invitation addressed to
   their LF username, **When** the Activity tab is opened, **Then** that action is not listed.
3. **Given** a Program Admin adds or removes themself, **When** the Activity tab is opened, **Then**
   the action is listed.
4. **Given** an invitation was sent by email to someone with no LF account, **When** that person
   declines it, **Then** the decline is listed, with the name of the person who declined.

---

### User Story 3 - Existing programs are covered from go-live (Priority: P3)

The roughly 1,560 programs, 1,700 terms and 4,400 mentors and Program Admins that exist at go-live
are registered once in the history as their starting state. The first change to any of them after
go-live therefore shows a correct old value. Nothing from before go-live is imported, because the
legacy platform did not record who made changes.

**Why this priority**: without it, Stories 1 and 2 would work for new programs, but the first edit
to an existing program would show no "before" value. It is needed before the feature is turned on
in prod, not to demonstrate it.

**Independent Test**: in an environment where the feature has just been rolled out, pick a program
that existed before go-live and edit one field. The Activity tab shows the edit with the field's
value from before go-live as the old value.

**Acceptance Scenarios**:

1. **Given** the rollout in an environment is complete, **When** every existing program, term and
   member is checked, **Then** each has a starting state in the history.
2. **Given** a program that existed before go-live, **When** an admin opens its Activity tab before
   anyone has changed it, **Then** the tab shows no admin activity and no legacy history.
3. **Given** a program that existed before go-live, **When** an admin edits a field, **Then** the
   entry shows the value from before go-live as the old value.

---

### Edge Cases

- **A change that fails or is undone** records nothing. History holds only changes that took effect.
- **A save that changes nothing** (every recorded field keeps its value) records nothing.
- **The history service is temporarily unavailable**: changes keep working, and their entries are
  delivered once it recovers. None are lost or duplicated.
- **Delivery stays stuck** (for example, the platform keeps refusing an entry): every failed
  attempt is logged as an error. No alert is raised, so the tab can fall behind until someone
  reports a missing change and the team checks the logs.
- **A program is deleted**: the deletion of the program and of each of its terms and members is
  recorded. The deleted program's history can no longer be read, because its admin page and its
  access go with it.
- **Copied or computed data is refreshed** (the project's name, slug or logo, the program's
  counters, the amount raised): no history entry is created, because no one changed the program.
- **A machine client changes a program through the API**: the entry names the client as a service,
  not as a person.
- **An actor's LFX profile has no name, or cannot be found**: the entry shows their LF username.
- **An admin acts on an email-only invitation** (for example revoking it): the action is always
  shown, because a member with no LF username is never hidden.
- **The member is an email-only invitation**: the history holds no email address, so the entry
  names the member "Email invitation". The person who acted is still named.
- **An email invitation is superseded** (an admin invites the LF account behind it, and the
  email invitation is removed): the removal is shown, as "Removed" for "Email invitation", next
  to the new invitation.
- **A program is created together with its first terms**: the program and each term get their
  own "created" entry.
- **Copied data is refreshed during the rollout, before an object's starting state is
  registered**: nothing is recorded, and no other change fails because of it. The starting state
  that follows already includes the refreshed values.
- **Many changes in a short time**: each is a separate entry, in the order the changes took effect.

## Requirements *(mandatory)*

### Functional Requirements

**Recording**

- **FR-001**: The system MUST record every creation, change and deletion of a program, a term, and
  a mentor or Program Admin membership. Each entry MUST hold the actor, the time, and the object's
  state before and after the change.
- **FR-002**: An entry MUST be recorded if, and only if, its change takes effect. A change that
  fails records nothing, and a change that takes effect MUST NOT lose its entry, even when the
  history service is unavailable at that moment. A save that leaves every recorded field unchanged
  is not a change, and MUST NOT create an entry.
- **FR-003**: The system MUST record membership changes made by a mentor for themself, just like
  any other change. Hiding them is a display rule only (FR-011).
- **FR-004**: The actor MUST be recorded as follows:
  - a person: by their LF username;
  - a machine client: as a service, by its client name;
  - automatic term closing: as the system.
- **FR-005**: Deleting a program MUST record a separate deletion entry for the program and for each
  of its terms and members.
- **FR-006**: A refresh of copied or computed data (the project's name, slug and logo, program
  counters, the amount raised) MUST NOT create a history entry.
- **FR-007**: At go-live in each environment, every existing program, term and member MUST be
  registered once as a starting state. History from before go-live MUST NOT be imported.
- **FR-008**: The state recorded for a member MUST NOT include an email address. The system MUST
  NOT store a user's sign-in credentials with history entries.
- **FR-008a**: Every failed attempt to deliver an entry to the history MUST be logged as an error
  that names the object and the reason. An entry that cannot be delivered after retrying MUST
  stay in a state where the team can find it in the logs and send it again. Phase 1 adds no alert.

**Viewing**

- **FR-009**: The program admin page MUST offer an **Activity** tab, last, after **Terms**. It lists
  the program's history newest first, and each entry shows the actor, the time, the object (the
  program, a named term, or a named member) and the action. A person is shown by the name in their
  LFX profile, or by their LF username when no name is available. A service is shown by its client
  name, and automatic term closing is shown as "System".
- **FR-010**: An edit MUST name each changed field with its old and new value, behind a "Show
  changes" toggle that starts collapsed. Exceptions: the description shows its full text before and
  after, as plain text; the code of conduct, task templates, the logo and the project show only that
  they changed. Skills and technologies show what was added and removed.
- **FR-010a**: The tab MUST let the viewer filter by action (one label, grouped by program, term,
  and mentor or Program Admin) and by date range. Filtering happens on the server: query-service
  narrows by object type, action and date, and Self Serve's server keeps only the rows with the
  chosen label. A filter with no match shows its own empty state, with a way to clear the filters
  (design approved 2026-12-14).
- **FR-011**: The tab MUST hide a membership entry only when all of these hold: the entry concerns
  a mentor, the actor is that mentor (matched by LF username), and the action is asking to join,
  withdrawing, or accepting or declining an invitation. An entry whose member has no LF username
  MUST always be shown.
- **FR-012**: Only people with auditor access to the program MUST be able to read its history:
  Program Admins, Project Admins, the approver team, and the project's auditors. Mentors, mentees
  and everyone else MUST be refused. The Activity tab MUST be shown only to people who can read
  the history. A mentor who can open the program admin page MUST NOT see the tab.
- **FR-013**: The Activity tab MUST stay behind a feature flag until recording is live in prod.

**Compatibility and rollout**

- **FR-014**: Existing behavior that depends on program data, such as finding programs in search
  and controlling who can see or manage them, MUST work unchanged during and after the rollout.
  The one planned exception is the brief pause of changes to programs, terms and members during
  each environment's cutover (see Assumptions). While changes are paused, search shows the
  values from before the pause.
- **FR-015**: The rollout in each environment MUST leave no gap: no change made after the starting
  state is registered may be missing from the history, and no existing object may lack a starting
  state.

### Key Entities

- **Audited object**: a program, a term (belongs to a program), or a mentor or Program Admin
  membership (belongs to a program). The history is kept for these three kinds only.
- **History entry**: one change to one audited object. It holds the object, the program the object
  belongs to, the kind of change (created, changed or deleted), the actor, the time, and the
  object's state before and after. Entries are never edited or removed.
- **Starting state**: the go-live registration of an existing object (FR-007). The platform uses
  it as the baseline for the object's next change. It is not a history entry, and the Activity
  tab never shows it.
- **Actor**: who made a change. Either a person (LF username; their email is looked up by the
  platform), a named service, or the system.
- **Program timeline**: every history entry whose object belongs to one program, in time order.
  This is what the Activity tab shows, after hiding the entries FR-011 describes.

## Success Criteria *(mandatory)*

### Measurable Outcomes

- **SC-001**: In acceptance testing, each of the administrative actions listed in Stories 1 and 2
  appears in the Activity tab with the correct actor, time and change, with no misses.
- **SC-002**: A change appears in the Activity tab within 1 minute of being made, under normal
  operation.
- **SC-003**: Without asking anyone else, a Program Admin can find who last changed a given program
  setting, and when, in under 30 seconds.
- **SC-004**: Access tests confirm that no mentor, mentee, or user with no role on the program can
  read any part of its history.
- **SC-005**: After rollout, all existing programs, terms and members (about 7,700 in prod) have a
  starting state, and a sample of first edits after go-live shows the correct old value every time.
- **SC-006**: Refreshing copied or computed data creates no history entries.
- **SC-007**: The Activity tab shows a program's full history in under 3 seconds.

## Assumptions

- **Store and read path**: history is kept by the LFX platform's shared resource history, not by
  Mentorship. The approach was agreed with the architecture team (Architecture call of
  2026-12-03), and Jordan Evans reviewed the design on 2026-12-07. committee-service, live in prod
  since 2026-12-02, is the model to follow.
- **Blocking dependency**: the rollout waits for a service credential that lets Mentorship deliver
  history to the platform. The platform cannot issue one yet, so Mentorship builds it
  ([#506](https://github.com/linuxfoundation/lfx-mentorship/issues/506)).
- **Where the work lands**: the Activity tab is built in Self Serve
  ([#503](https://github.com/linuxfoundation/lfx-mentorship/issues/503)). Recording is done by the
  Mentorship backend ([#501](https://github.com/linuxfoundation/lfx-mentorship/issues/501)). The
  platform configuration and the rollout, dev then prod, are tracked in
  [#502](https://github.com/linuxfoundation/lfx-mentorship/issues/502).
- **Retention and integrity**: entries are kept with no expiry date, including the actor's LF
  username and email. The store is append-only but not tamper-proof. That is enough for "who
  changed what", but it is not a compliance-grade audit trail.
- **Ordering**: the platform returns history oldest first. Until it offers a sort option, the tab
  loads a program's whole history and reverses it. That is acceptable at phase 1 volumes, which are
  a few events per program.
- **Freshness**: SC-002's 1-minute target is a working default. Neither the issue nor the design sets
  one, and the platform delivers history asynchronously.
- **Project**: every program belongs to an LF project. Creating a program requires one, and all
  programs in prod have one (checked 2026-12-07).
- **Rollout pause**: changes to programs, terms and members are briefly paused in each environment
  during the cutover so that FR-015 holds.
- **Who sees the tab**: the program admin page today opens for anyone who manages the program,
  mentors included. The tab adds its own check, so only people who can read the history see it.
  A project auditor with no management role cannot open the program admin page today. They
  therefore do not see the tab, although the platform would let them read the history.
- **Scope, phase 1 only**. Out of scope:
  - mentee decisions (accepted, declined, graduated, ended without graduating), which are phase 2
    and need about 78,000 applications to be audited;
  - tasks, notes, evaluations and application answers;
  - emails about changes;
  - history from before go-live;
  - a history view for mentees or mentors;
  - reading the history of a deleted program.
- **Change ahead**: the platform feature is new and may still change.
