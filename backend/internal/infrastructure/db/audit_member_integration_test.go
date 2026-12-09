// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

//go:build integration

package db

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

const (
	auditMentorUserID = "00000000-0000-0000-0000-0000000000a5"
	auditMentorLFID   = "audit-mentor"
)

func seedAuditMentor(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `INSERT INTO users (id, lfid, name) VALUES ($1, $2, 'Audit Mentor')`, auditMentorUserID, auditMentorLFID); err != nil {
		t.Fatal(err)
	}
}

func memberRepoWithCapture(pool *pgxpool.Pool) *ProgramMemberRepository {
	repo := NewProgramMemberRepository(pool)
	repo.SetAuditCapture(liveCapture())
	return repo
}

func statusPtr(s models.ProgramMemberStatus) *models.ProgramMemberStatus { return &s }

func mentorCtx() context.Context {
	return domain.ContextWithAuditActor(context.Background(), "user:"+auditMentorLFID)
}

func TestAuditMemberIntegration_AdminAndSelfServiceChanges(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	seedAuditMentor(t, pool)
	repo := memberRepoWithCapture(pool)
	admin := captureCtx()

	// The mentor asks to join, withdraws, asks again; an admin approves, then removes them.
	m, err := repo.Create(mentorCtx(), fixture.ProgramID, models.ProgramMemberCreateInput{
		ID: "00000000-0000-0000-0000-0000000000a6", UserID: auditMentorUserID, MemberType: models.MemberTypeMentor, Status: statusPtr(models.ProgramMemberStatusRequested),
	})
	if err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		ctx  context.Context
		from models.ProgramMemberStatus
		to   models.ProgramMemberStatus
	}{
		{mentorCtx(), models.ProgramMemberStatusRequested, models.ProgramMemberStatusWithdrawn},
		{mentorCtx(), models.ProgramMemberStatusWithdrawn, models.ProgramMemberStatusRequested},
		{admin, models.ProgramMemberStatusRequested, models.ProgramMemberStatusApproved},
	}
	for _, step := range steps {
		if _, err := repo.UpdateIfStatus(step.ctx, m.ID, []models.ProgramMemberStatus{step.from}, models.ProgramMemberUpdateInput{Status: statusPtr(step.to)}); err != nil {
			t.Fatalf("%s → %s: %v", step.from, step.to, err)
		}
	}
	if err := repo.Delete(admin, m.ID); err != nil {
		t.Fatal(err)
	}

	got := mutations(auditEvents(t, pool), domain.AuditObjectProgramMember)
	want := []struct{ action, before, after, actor string }{
		{"created", "", "requested", "user:" + auditMentorLFID},
		{"updated", "requested", "withdrawn", "user:" + auditMentorLFID},
		{"updated", "withdrawn", "requested", "user:" + auditMentorLFID},
		{"updated", "requested", "approved", "user:fixture-user"},
		{"deleted", "approved", "", "user:fixture-user"},
	}
	if len(got) != len(want) {
		t.Fatalf("member events = %+v; want %d", got, len(want))
	}
	for i, w := range want {
		before, _ := got[i].Before["status"].(string)
		after, _ := got[i].After["status"].(string)
		if got[i].Action != w.action || before != w.before || after != w.after || got[i].Actor != w.actor {
			t.Errorf("event %d = %s %q→%q by %s; want %s %q→%q by %s", i, got[i].Action, before, after, got[i].Actor, w.action, w.before, w.after, w.actor)
		}
	}
	if got[0].After["username"] != auditMentorLFID || got[0].After["member_type"] != "mentor" {
		t.Fatalf("created snapshot = %+v", got[0].After)
	}
	for _, e := range got {
		for _, side := range []map[string]any{e.Before, e.After} {
			if _, ok := side["email"]; ok {
				t.Fatalf("a member snapshot carries an email: %+v", side)
			}
		}
	}
}

func TestAuditMemberIntegration_EmailInvitations(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	seedAuditMentor(t, pool)
	repo := memberRepoWithCapture(pool)
	admin := captureCtx()
	email := "invitee@example.org"

	// An invitation the invitee claims with no mentor row of their own: one row changes.
	invite, err := repo.Create(admin, fixture.ProgramID, models.ProgramMemberCreateInput{
		ID: "00000000-0000-0000-0000-0000000000b6", MemberType: models.MemberTypeMentor, Status: statusPtr(models.ProgramMemberStatusInvited), Email: &email,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ClaimEmailInvite(mentorCtx(), invite.ID, auditMentorUserID); err != nil {
		t.Fatal(err)
	}
	got := mutations(auditEvents(t, pool), domain.AuditObjectProgramMember)
	if len(got) != 2 || got[0].After["username"] != nil || got[1].Action != "updated" || got[1].Before["username"] != nil ||
		got[1].After["username"] != auditMentorLFID || got[1].After["status"] != "approved" {
		t.Fatalf("invite and claim = %+v", got)
	}

	// A second program: the invitee already asked to join, so the claim approves that row and
	// deletes the invitation, two changed rows.
	resetAuditOutbox(t, pool)
	const other = "00000000-0000-0000-0000-0000000000b7"
	if _, err := pool.Exec(context.Background(), `INSERT INTO programs (id, lf_project_uid, name, slug, status) VALUES ($1, '00000000-0000-0000-0000-000000000099', 'Other', 'other', 'published')`, other); err != nil {
		t.Fatal(err)
	}
	request, err := repo.Create(mentorCtx(), other, models.ProgramMemberCreateInput{
		ID: "00000000-0000-0000-0000-0000000000b8", UserID: auditMentorUserID, MemberType: models.MemberTypeMentor, Status: statusPtr(models.ProgramMemberStatusRequested),
	})
	if err != nil {
		t.Fatal(err)
	}
	secondInvite, err := repo.Create(admin, other, models.ProgramMemberCreateInput{
		ID: "00000000-0000-0000-0000-0000000000b9", MemberType: models.MemberTypeMentor, Status: statusPtr(models.ProgramMemberStatusInvited), Email: &email,
	})
	if err != nil {
		t.Fatal(err)
	}
	resetAuditOutbox(t, pool)
	if _, err := repo.ClaimEmailInvite(mentorCtx(), secondInvite.ID, auditMentorUserID); err != nil {
		t.Fatal(err)
	}
	got = mutations(auditEvents(t, pool), domain.AuditObjectProgramMember)
	if len(got) != 2 || got[0].Action != "deleted" || got[0].ObjectUID != secondInvite.ID ||
		got[1].Action != "updated" || got[1].ObjectUID != request.ID || got[1].After["status"] != "approved" {
		t.Fatalf("claim reusing a row = %+v; want the invitation deleted and the request approved", got)
	}

	// Revoking an email invitation.
	resetAuditOutbox(t, pool)
	third, err := repo.Create(admin, fixture.ProgramID, models.ProgramMemberCreateInput{
		ID: "00000000-0000-0000-0000-0000000000ba", MemberType: models.MemberTypeMentor, Status: statusPtr(models.ProgramMemberStatusInvited), Email: strPtrDB("other@example.org"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.DeleteEmailInvite(admin, third.ID); err != nil {
		t.Fatal(err)
	}
	got = mutations(auditEvents(t, pool), domain.AuditObjectProgramMember)
	if len(got) != 2 || got[1].Action != "deleted" || got[1].Before["username"] != nil || got[1].Actor != "user:fixture-user" {
		t.Fatalf("revoked invitation = %+v", got)
	}
}

func strPtrDB(s string) *string { return &s }

func TestAuditMemberIntegration_ProgramLifecycle(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	programs := programRepoWithCapture(pool)
	project := "00000000-0000-0000-0000-000000000099"
	created, err := programs.Create(captureCtx(), models.ProgramCreateInput{
		ID: "00000000-0000-0000-0000-0000000000c5", CreatorUserID: fixture.UserID, ProjectUID: &project,
		Name: "Member Program", Slug: "member-program", Status: models.ProgramStatusPending,
	})
	if err != nil {
		t.Fatal(err)
	}
	events := auditEvents(t, pool)
	members := mutations(events, domain.AuditObjectProgramMember)
	if len(members) != 1 || members[0].After["member_type"] != "program_admin" || members[0].After["username"] != "fixture-user" {
		t.Fatalf("creator membership = %+v", members)
	}
	if events[0].ObjectType != string(domain.AuditObjectProgram) {
		t.Fatalf("first event = %+v; want the program before its creator's membership", events[0])
	}

	// Two more members: a mentor and an email invitation.
	seedAuditMentor(t, pool)
	const mentorID, inviteID = "00000000-0000-0000-0000-0000000000c6", "00000000-0000-0000-0000-0000000000c7"
	if _, err := pool.Exec(context.Background(), `INSERT INTO program_members (id, program_id, user_id, member_type, status) VALUES ($1, $2, $3, 'mentor', 'approved')`, mentorID, created.ID, auditMentorUserID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `INSERT INTO program_members (id, program_id, member_type, status, email) VALUES ($1, $2, 'mentor', 'invited', 'cascade@example.org')`, inviteID, created.ID); err != nil {
		t.Fatal(err)
	}
	var creatorID string
	if err := pool.QueryRow(context.Background(), `SELECT id FROM program_members WHERE program_id = $1 AND member_type = 'program_admin'`, created.ID).Scan(&creatorID); err != nil {
		t.Fatal(err)
	}

	resetAuditOutbox(t, pool)
	if err := programs.Delete(captureCtx(), created.ID); err != nil {
		t.Fatal(err)
	}
	members = mutations(auditEvents(t, pool), domain.AuditObjectProgramMember)
	deleted := map[string]int{}
	for _, e := range members {
		if e.Action != "deleted" || e.After != nil {
			t.Fatalf("member event %+v; want only deletions", e)
		}
		deleted[e.ObjectUID]++
	}
	if len(members) != 3 || deleted[creatorID] != 1 || deleted[mentorID] != 1 || deleted[inviteID] != 1 {
		t.Fatalf("members deleted with the program = %v; want exactly one deletion each for %s, %s and %s", deleted, creatorID, mentorID, inviteID)
	}
}

// A claim that changes two rows records both events, so a failure after them must roll back
// both rows and both events.
func TestAuditMemberIntegration_FailedTwoRowClaimLeavesNothing(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	ctx := context.Background()
	// A caller with no LF username: the access marker written after both events fails.
	const caller = "00000000-0000-0000-0000-0000000000d5"
	const requestID, inviteID = "00000000-0000-0000-0000-0000000000d6", "00000000-0000-0000-0000-0000000000d7"
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, name) VALUES ($1, 'No LFID')`, caller); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO program_members (id, program_id, user_id, member_type, status) VALUES ($1, $2, $3, 'mentor', 'requested')`, requestID, fixture.ProgramID, caller); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO program_members (id, program_id, member_type, status, email) VALUES ($1, $2, 'mentor', 'invited', 'nolfid@example.org')`, inviteID, fixture.ProgramID); err != nil {
		t.Fatal(err)
	}
	repo := memberRepoWithCapture(pool)
	if _, err := repo.ClaimEmailInvite(captureCtx(), inviteID, caller); err == nil {
		t.Fatal("ClaimEmailInvite succeeded for a caller with no LF username; want the marker failure")
	}
	var invites, requested, outbox, revisions int
	if err := pool.QueryRow(ctx, `SELECT
		(SELECT COUNT(*) FROM program_members WHERE id = $1 AND status = 'invited' AND user_id IS NULL),
		(SELECT COUNT(*) FROM program_members WHERE id = $2 AND status = 'requested'),
		(SELECT COUNT(*) FROM audit_outbox),
		(SELECT COUNT(*) FROM audit_resource_revisions)`, inviteID, requestID).Scan(&invites, &requested, &outbox, &revisions); err != nil {
		t.Fatal(err)
	}
	if invites != 1 || requested != 1 || outbox != 0 || revisions != 0 {
		t.Fatalf("after the failed claim: invitation %d, request %d, outbox %d, revisions %d; want 1, 1, 0, 0", invites, requested, outbox, revisions)
	}
}
