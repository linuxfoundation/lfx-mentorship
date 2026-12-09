// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

//go:build integration

package db

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
)

const auditTestNewProject = "00000000-0000-0000-0000-0000000000b2"

// liveCapture records with the real snapshot schemas.
func liveCapture() *AuditCapture {
	return NewAuditCapture(audit.Settings{CaptureEnabled: true}, audit.NewBuilder(audit.DefaultSchemas()...))
}

type auditEvent struct {
	ObjectType  string
	ObjectUID   string
	Origin      string
	Revision    int64
	Action      string
	Actor       string
	ScopeAfter  []string
	ScopeBefore []string
	Before      map[string]any
	After       map[string]any
}

// auditEvents reads every captured event, oldest first.
func auditEvents(t *testing.T, pool *pgxpool.Pool) []auditEvent {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT object_type, object_uid::text, origin, resource_revision, message FROM audit_outbox ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []auditEvent
	for rows.Next() {
		var e auditEvent
		var message []byte
		if err := rows.Scan(&e.ObjectType, &e.ObjectUID, &e.Origin, &e.Revision, &message); err != nil {
			t.Fatal(err)
		}
		var m struct {
			Action string `json:"action"`
			Audit  struct {
				Attribution struct {
					ActorRef string `json:"actor_ref"`
				} `json:"attribution"`
				Scope struct {
					Before []string `json:"before"`
					After  []string `json:"after"`
				} `json:"scope"`
				Content *struct {
					Before map[string]any `json:"before"`
					After  map[string]any `json:"after"`
				} `json:"content"`
			} `json:"audit"`
		}
		if err := json.Unmarshal(message, &m); err != nil {
			t.Fatal(err)
		}
		e.Action, e.Actor = m.Action, m.Audit.Attribution.ActorRef
		e.ScopeBefore, e.ScopeAfter = m.Audit.Scope.Before, m.Audit.Scope.After
		if m.Audit.Content != nil {
			e.Before, e.After = m.Audit.Content.Before, m.Audit.Content.After
		}
		out = append(out, e)
	}
	return out
}

// mutations keeps the mutation events of one object type.
func mutations(events []auditEvent, objectType domain.AuditObjectType) []auditEvent {
	var out []auditEvent
	for _, e := range events {
		if e.ObjectType == string(objectType) && e.Origin == string(domain.AuditOriginMutation) {
			out = append(out, e)
		}
	}
	return out
}

func resetAuditOutbox(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `TRUNCATE audit_outbox`); err != nil {
		t.Fatal(err)
	}
}

func programRepoWithCapture(pool *pgxpool.Pool) *ProgramRepository {
	repo := NewProgramRepository(pool)
	repo.SetAuditCapture(liveCapture())
	return repo
}

func TestAuditProgramIntegration_Create(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	repo := programRepoWithCapture(pool)
	project := "00000000-0000-0000-0000-000000000099"
	created, err := repo.Create(captureCtx(), models.ProgramCreateInput{
		ID: "00000000-0000-0000-0000-0000000000c1", CreatorUserID: fixture.UserID, ProjectUID: &project,
		Name: "Created Program", Slug: "created-program", Status: models.ProgramStatusPending,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := mutations(auditEvents(t, pool), domain.AuditObjectProgram)
	if len(got) != 1 || got[0].ObjectUID != created.ID || got[0].Action != "created" || got[0].Revision != 1 || got[0].Actor != "user:fixture-user" {
		t.Fatalf("program events = %+v; want one created event at revision 1 by user:fixture-user", got)
	}
	if got[0].Before != nil || got[0].After["name"] != "Created Program" || len(got[0].ScopeAfter) != 1 || got[0].ScopeAfter[0] != "project:"+project {
		t.Fatalf("created event = %+v", got[0])
	}
}

func TestAuditProgramIntegration_UpdateStatusAndProjectMove(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	repo := programRepoWithCapture(pool)
	ctx := captureCtx()

	name := "Renamed Program"
	if _, _, err := repo.Update(ctx, fixture.ProgramID, models.ProgramUpdateInput{Name: &name}, models.PrerequisiteChanges{}); err != nil {
		t.Fatal(err)
	}
	archived := models.ProgramStatusArchived
	if _, _, err := repo.Update(ctx, fixture.ProgramID, models.ProgramUpdateInput{Status: &archived}, models.PrerequisiteChanges{}); err != nil {
		t.Fatal(err)
	}
	project, slug, projectName := auditTestNewProject, "new-project", "New Project"
	if _, _, err := repo.Update(ctx, fixture.ProgramID, models.ProgramUpdateInput{ProjectUID: &project, ProjectSlug: &slug, ProjectName: &projectName}, models.PrerequisiteChanges{}); err != nil {
		t.Fatal(err)
	}
	got := mutations(auditEvents(t, pool), domain.AuditObjectProgram)
	if len(got) != 3 {
		t.Fatalf("program mutations = %+v; want 3", got)
	}
	if got[0].Before["name"] != "Fixture Program" || got[0].After["name"] != "Renamed Program" || got[0].Revision != 1 {
		t.Fatalf("rename event = %+v", got[0])
	}
	if got[1].Before["status"] != "published" || got[1].After["status"] != "archived" || got[1].Revision != 2 {
		t.Fatalf("status event = %+v", got[1])
	}
	move := got[2]
	if move.ScopeBefore[0] != "project:00000000-0000-0000-0000-000000000099" || move.ScopeAfter[0] != "project:"+auditTestNewProject || move.After["project_uid"] != auditTestNewProject {
		t.Fatalf("project move = %+v; want both scopes", move)
	}
}

func TestAuditProgramIntegration_SkillsAndLogo(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	programs := programRepoWithCapture(pool)
	files := NewFileRepository(pool)
	files.SetAuditCapture(liveCapture())
	ctx := captureCtx()

	skill, err := programs.AddSkill(ctx, fixture.ProgramID, models.ProgramSkillCreateInput{Skill: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if err := programs.DeleteSkill(ctx, fixture.ProgramID, skill.ID); err != nil {
		t.Fatal(err)
	}
	const logo = "https://cdn.example.org/mentorship/fixture-logo.png"
	var pendingID string
	if err := pool.QueryRow(context.Background(), `INSERT INTO object_deletions (bucket, locator) VALUES ('logos', $1) RETURNING id`, logo).Scan(&pendingID); err != nil {
		t.Fatal(err)
	}
	if err := files.ReplaceProgramLogo(ctx, domain.FileReplacement{RowID: fixture.ProgramID, Next: logo, PendingDeletionID: pendingID}); err != nil {
		t.Fatal(err)
	}
	if err := files.ClearProgramLogo(ctx, fixture.ProgramID, logo); err != nil {
		t.Fatal(err)
	}
	got := mutations(auditEvents(t, pool), domain.AuditObjectProgram)
	if len(got) != 4 {
		t.Fatalf("program mutations = %+v; want 4", got)
	}
	if skills, _ := got[0].After["skills"].([]any); len(skills) != 1 || skills[0] != "go" {
		t.Fatalf("add skill event = %+v", got[0])
	}
	if skills, _ := got[1].After["skills"].([]any); len(skills) != 0 {
		t.Fatalf("delete skill event = %+v", got[1])
	}
	if got[2].Before["logo_url"] != nil || got[2].After["logo_url"] != logo || got[3].After["logo_url"] != nil {
		t.Fatalf("logo events = %+v %+v", got[2], got[3])
	}
}

func TestAuditProgramIntegration_RefreshesAreReindexes(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	repo := programRepoWithCapture(pool)
	ctx := captureCtx()
	name := "Renamed"
	if _, _, err := repo.Update(ctx, fixture.ProgramID, models.ProgramUpdateInput{Name: &name}, models.PrerequisiteChanges{}); err != nil {
		t.Fatal(err)
	}
	resetAuditOutbox(t, pool)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := enqueueProgramIndexByID(ctx, tx, repo.audit, fixture.ProgramID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// The write only queues the refresh; the refresher captures it after commit.
	if got := auditEvents(t, pool); len(got) != 0 {
		t.Fatalf("the write captured %+v; want only a queued refresh", got)
	}
	if n, err := NewAuditRefresher(pool, repo.audit, "service:lfx-mentorship").RunOnce(ctx); err != nil || n != 1 {
		t.Fatalf("RunOnce = (%d, %v); want 1", n, err)
	}
	got := auditEvents(t, pool)
	if len(got) != 1 || got[0].Origin != "reindex" || got[0].Revision != 1 || got[0].Before != nil || got[0].Actor != "service:lfx-mentorship" {
		t.Fatalf("refresh = %+v; want one reindex at the unchanged revision 1", got)
	}
	var queued int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM audit_program_refreshes`).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("queued refreshes = %d (%v); want 0", queued, err)
	}
}

// A refresh waits for a program change in progress and records the revision that change committed,
// so a rename racing an acceptance cannot leave the acceptance's counts behind a newer revision.
func TestAuditProgramIntegration_RefreshWaitsForAProgramChange(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO audit_resource_revisions (resource_type, resource_uid, revision) VALUES ('mentorship_program', $1, 1)`, fixture.ProgramID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO audit_program_refreshes (program_uid) VALUES ($1)`, fixture.ProgramID); err != nil {
		t.Fatal(err)
	}
	// A rename holds the program and moves it to revision 2.
	rename, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rename.Rollback(ctx) }()
	if _, err := rename.Exec(ctx, `SELECT id FROM programs WHERE id = $1 FOR UPDATE`, fixture.ProgramID); err != nil {
		t.Fatal(err)
	}
	if _, err := rename.Exec(ctx, `UPDATE programs SET name = 'Renamed meanwhile' WHERE id = $1`, fixture.ProgramID); err != nil {
		t.Fatal(err)
	}
	if _, err := rename.Exec(ctx, `UPDATE audit_resource_revisions SET revision = 2 WHERE resource_uid = $1`, fixture.ProgramID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := NewAuditRefresher(pool, liveCapture(), "service:lfx-mentorship").RunOnce(ctx)
		done <- err
	}()
	time.Sleep(300 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("the refresh finished (%v) while the program change held the program", err)
	default:
	}
	if err := rename.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got := auditEvents(t, pool)
	if len(got) != 1 || got[0].Origin != "reindex" || got[0].Revision != 2 {
		t.Fatalf("refresh = %+v; want a reindex at the committed revision 2", got)
	}
}

func TestAuditProgramIntegration_NoOpAndFailedUpdates(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	repo := programRepoWithCapture(pool)
	ctx := captureCtx()
	same := "Fixture Program"
	if _, _, err := repo.Update(ctx, fixture.ProgramID, models.ProgramUpdateInput{Name: &same}, models.PrerequisiteChanges{}); err != nil {
		t.Fatal(err)
	}
	if got := mutations(auditEvents(t, pool), domain.AuditObjectProgram); len(got) != 0 {
		t.Fatalf("a save that changed nothing recorded %+v", got)
	}
	hidden, expected := models.ProgramStatusHidden, models.ProgramStatusPending
	_, _, err := repo.Update(ctx, fixture.ProgramID, models.ProgramUpdateInput{Status: &hidden, ExpectedStatus: &expected}, models.PrerequisiteChanges{})
	if !errors.Is(err, domain.ErrInvalidStateTransition) {
		t.Fatalf("Update with a stale expected status = %v; want ErrInvalidStateTransition", err)
	}
	if got := auditEvents(t, pool); len(got) != 0 {
		t.Fatalf("a failed update recorded %+v", got)
	}
}

func TestAuditProgramIntegration_RefreshIsCapturedOnceAcrossReplicas(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO audit_resource_revisions (resource_type, resource_uid, revision) VALUES ('mentorship_program', $1, 1)`, fixture.ProgramID); err != nil {
		t.Fatal(err)
	}
	var requested time.Time
	if err := pool.QueryRow(ctx, `INSERT INTO audit_program_refreshes (program_uid) VALUES ($1) RETURNING requested_on`, fixture.ProgramID).Scan(&requested); err != nil {
		t.Fatal(err)
	}
	// Two replicas read the same request; the second runs after the first has handled it.
	first := NewAuditRefresher(pool, liveCapture(), "service:lfx-mentorship")
	second := NewAuditRefresher(pool, liveCapture(), "service:lfx-mentorship")
	stale := queuedRefresh{programID: fixture.ProgramID, requestedOn: requested}
	actorCtx := domain.ContextWithAuditActor(ctx, "service:lfx-mentorship")
	if err := first.refresh(actorCtx, stale); err != nil {
		t.Fatal(err)
	}
	if err := second.refresh(actorCtx, stale); err != nil {
		t.Fatal(err)
	}
	if got := auditEvents(t, pool); len(got) != 1 {
		t.Fatalf("events = %+v; want one refresh, not one per replica", got)
	}
}

func TestAuditProgramIntegration_FailingRefreshesDoNotStarveTheQueue(t *testing.T) {
	pool := integrationPool(t)
	fixture := seedIntegrationFixture(t, pool)
	ctx := context.Background()
	const broken = "00000000-0000-0000-0000-0000000000f1"
	if _, err := pool.Exec(ctx, `INSERT INTO programs (id, name, slug, status) VALUES ($1, 'No Project', 'no-project', 'published')`, broken); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO audit_resource_revisions (resource_type, resource_uid, revision) VALUES ('mentorship_program', $1, 1), ('mentorship_program', $2, 1)`, broken, fixture.ProgramID); err != nil {
		t.Fatal(err)
	}
	// The program with no project is queued first.
	if _, err := pool.Exec(ctx, `INSERT INTO audit_program_refreshes (program_uid, requested_on) VALUES ($1, NOW() - interval '1 minute'), ($2, NOW())`, broken, fixture.ProgramID); err != nil {
		t.Fatal(err)
	}
	refresher := NewAuditRefresher(pool, liveCapture(), "service:lfx-mentorship")
	refresher.batch = 1
	for i := 0; i < 2; i++ {
		if _, err := refresher.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	got := auditEvents(t, pool)
	if len(got) != 1 || got[0].ObjectUID != fixture.ProgramID {
		t.Fatalf("events = %+v; want the healthy program's refresh", got)
	}
	var queued int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM audit_program_refreshes`).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("queued = %d (%v); want the unrefreshable request dropped and the other handled", queued, err)
	}
}
