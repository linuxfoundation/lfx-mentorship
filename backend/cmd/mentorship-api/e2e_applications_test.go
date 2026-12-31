// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

//go:build e2e

package main

import (
	"encoding/csv"
	"net/http"
	"strings"
	"testing"

	emailapi "github.com/linuxfoundation/lfx-v2-email-service/pkg/api"
)

type application struct {
	ID             string  `json:"id"`
	ProgramTermID  string  `json:"program_term_id"`
	UserID         string  `json:"user_id"`
	Role           string  `json:"role"`
	Status         string  `json:"status"`
	AttendanceType *string `json:"attendance_type"`
	TasksSubmitted bool    `json:"tasks_submitted"`
}

type task struct {
	ID            string  `json:"id"`
	ApplicationID *string `json:"application_id"`
	ProgramTermID *string `json:"program_term_id"`
	AssigneeID    string  `json:"assignee_id"`
	OwnerID       *string `json:"owner_id"`
	CreatedBy     *string `json:"created_by"`
	Name          string  `json:"name"`
	Category      string  `json:"category"`
	Status        string  `json:"status"`
	SubmitFile    *string `json:"submit_file"`
	File          *string `json:"file"`
	DueDate       *string `json:"due_date"`
	Custom        bool    `json:"custom"`
}

func applicationsPath(p *program) string {
	return "/programs/" + p.ID + "/terms/" + p.TermID + "/applications"
}

// signInMentee signs a user in and registers their mentee profile, which applying requires.
func signInMentee(t *testing.T, lfid string) *actor {
	t.Helper()
	a := signIn(t, lfid)
	registerMentee(t, a)
	return a
}

// apply submits a mentee application for p's open term.
func apply(t *testing.T, mentee *actor, p *program) application {
	t.Helper()
	var app application
	mentee.mustJSON(t, http.MethodPost, applicationsPath(p), map[string]any{"role": "mentee"}, http.StatusCreated, &app)
	return app
}

// tasksOf lists an application's tasks as the caller.
func tasksOf(t *testing.T, a *actor, applicationID string) []task {
	t.Helper()
	var page struct {
		Data []task `json:"data"`
	}
	a.mustJSON(t, http.MethodGet, "/applications/"+applicationID+"/tasks", nil, http.StatusOK, &page)
	return page.Data
}

func TestE2EMenteeJourney(t *testing.T) {
	reset(t)
	admin := signIn(t, "admin")
	p := publishProgram(t, admin, "Journey Program")
	mentor := signIn(t, "mentor")
	inviteMentor(t, p, mentor)
	mentee := signIn(t, "mentee")
	registerMentee(t, mentee)

	var app application
	mentee.mustJSON(t, http.MethodPost, applicationsPath(p), map[string]any{"role": "mentee", "attendance_type": "full_time", "user_id": admin.ID}, http.StatusCreated, &app)
	if app.Status != "pending" || app.UserID != mentee.ID || app.AttendanceType != nil {
		t.Fatalf("application: %+v", app)
	}

	tasks := tasksOf(t, mentee, app.ID)
	if len(tasks) != 1 || tasks[0].Category != "prerequisite" || tasks[0].Status != "incomplete" || tasks[0].SubmitFile == nil {
		t.Fatalf("prerequisite tasks: %+v", tasks)
	}
	prereq := tasks[0]

	t.Run("the applicant sees their application", func(t *testing.T) {
		var mine struct {
			Data []struct {
				application
				Program struct {
					IsPaid bool `json:"is_paid"`
				} `json:"program"`
			} `json:"data"`
		}
		mentee.mustJSON(t, http.MethodGet, "/me/applications?role=mentee&status=pending", nil, http.StatusOK, &mine)
		// The program was enrolled as paying a stipend (enrollmentBody).
		if len(mine.Data) != 1 || mine.Data[0].ID != app.ID || !mine.Data[0].Program.IsPaid {
			t.Fatalf("my applications: %+v", mine)
		}
		mentee.call(t, http.MethodGet, "/me/applications?limit=x", nil).expect(http.StatusBadRequest)
		var got application
		mentee.mustJSON(t, http.MethodGet, "/applications/"+app.ID, nil, http.StatusOK, &got)
		mentee.call(t, http.MethodGet, "/applications/00000000-0000-4000-8000-000000000000", nil).expect(http.StatusNotFound)
		anonymous().call(t, http.MethodGet, "/applications/"+app.ID, nil).expect(http.StatusUnauthorized)
	})

	t.Run("the applicant cannot edit the application", func(t *testing.T) {
		// Its dates come from the term, and every other field has a dedicated route.
		mentee.call(t, http.MethodPatch, "/applications/"+app.ID, map[string]any{"start_date_time": at(20)}).expect(http.StatusMethodNotAllowed)
	})

	t.Run("submitting the prerequisite", func(t *testing.T) {
		mentee.call(t, http.MethodPatch, "/tasks/"+prereq.ID+"/submission", map[string]any{"status": "complete"}).expect(http.StatusConflict)
		mentee.mustJSON(t, http.MethodPatch, "/tasks/"+prereq.ID+"/submission", map[string]any{"status": "in_progress"}, http.StatusOK, &prereq)
		if prereq.Status != "in_progress" {
			t.Fatalf("after in_progress: %+v", prereq)
		}
		mentee.call(t, http.MethodPatch, "/tasks/"+prereq.ID+"/submission", map[string]any{"status": "in_progress"}).expect(http.StatusConflict)
		// The task requires a file, so it cannot be submitted without one.
		mentee.call(t, http.MethodPatch, "/tasks/"+prereq.ID+"/submission", map[string]any{"status": "submitted"}).expect(http.StatusBadRequest)
		mentor.call(t, http.MethodPatch, "/tasks/"+prereq.ID+"/submission", map[string]any{"status": "submitted"}).expect(http.StatusBadRequest)
		// Uploading the file submits the task.
		uploadTaskFile(t, mentee, prereq.ID, "intro.pdf", pdfBytes()).expect(http.StatusCreated)
		mentee.mustJSON(t, http.MethodGet, "/tasks/"+prereq.ID, nil, http.StatusOK, &prereq)
		if prereq.Status != "submitted" {
			t.Fatalf("after upload: %+v", prereq)
		}
		// Only the assignee may take a submitted task back to in_progress and submit it again.
		mentor.call(t, http.MethodPatch, "/tasks/"+prereq.ID+"/submission", map[string]any{"status": "in_progress"}).expect(http.StatusForbidden)
		mentee.mustJSON(t, http.MethodPatch, "/tasks/"+prereq.ID+"/submission", map[string]any{"status": "in_progress"}, http.StatusOK, &prereq)
		mentor.call(t, http.MethodPatch, "/tasks/"+prereq.ID+"/submission", map[string]any{"status": "submitted"}).expect(http.StatusForbidden)
		mentee.mustJSON(t, http.MethodPatch, "/tasks/"+prereq.ID+"/submission", map[string]any{"status": "submitted"}, http.StatusOK, &prereq)

		var got application
		mentee.mustJSON(t, http.MethodGet, "/applications/"+app.ID, nil, http.StatusOK, &got)
		if !got.TasksSubmitted {
			t.Fatalf("application not flagged tasks_submitted")
		}
		msg := awaitEmail(t, admin.Email, "A new mentee submitted application to join Journey Program", 1)
		if !strings.Contains(msg.Text, "Spring") {
			t.Fatalf("tasks-submitted email lacks the term: %s", msg.Text)
		}
		// Only active program admins are told; mentors are not.
		awaitEmailsSent(t)
		if n := len(e2e.fakes.emailsTo(mentor.Email)); n != 1 {
			t.Fatalf("mentor got %d emails; want only the invite", n)
		}
	})

	t.Run("submission and review validation", func(t *testing.T) {
		mentee.call(t, http.MethodPatch, "/tasks/"+prereq.ID+"/submission", map[string]any{}).expect(http.StatusBadRequest)
		mentee.call(t, http.MethodPatch, "/tasks/"+prereq.ID+"/submission", map[string]any{"status": "in_progress", "file": "x"}).expect(http.StatusBadRequest)
		mentee.call(t, http.MethodPatch, "/tasks/"+prereq.ID+"/submission", map[string]any{"status": "bogus"}).expect(http.StatusBadRequest)
		mentor.call(t, http.MethodPatch, "/tasks/"+prereq.ID+"/review", map[string]any{}).expect(http.StatusBadRequest)
		mentor.call(t, http.MethodPatch, "/tasks/"+prereq.ID+"/review", map[string]any{"status": "in_progress"}).expect(http.StatusBadRequest)
		// application_status is no longer a task field, so a review carrying only it has no status.
		mentor.call(t, http.MethodPatch, "/tasks/"+prereq.ID+"/review", map[string]any{"application_status": "accepted"}).expect(http.StatusBadRequest)
		// Nobody reviews their own task.
		mentee.call(t, http.MethodPatch, "/tasks/"+prereq.ID+"/review", map[string]any{"status": "complete"}).expect(http.StatusForbidden)
		mentee.call(t, http.MethodPatch, "/tasks/"+prereq.ID+"/submission", map[string]any{"status": "complete"}).expect(http.StatusForbidden)
		mentor.call(t, http.MethodPatch, "/tasks/00000000-0000-4000-8000-000000000000/review", map[string]any{"status": "complete"}).expect(http.StatusNotFound)
		anonymous().call(t, http.MethodPatch, "/tasks/"+prereq.ID+"/review", map[string]any{"status": "complete"}).expect(http.StatusUnauthorized)
	})

	t.Run("a submitted file can be replaced but not removed", func(t *testing.T) {
		mentee.call(t, http.MethodDelete, "/tasks/"+prereq.ID+"/file", nil).expect(http.StatusConflict)
		uploadTaskFile(t, mentee, prereq.ID, "intro-v2.txt", []byte("plain text submission\n")).expect(http.StatusCreated)
	})

	mentor.mustJSON(t, http.MethodPatch, "/tasks/"+prereq.ID+"/review", map[string]any{"status": "complete"}, http.StatusOK, &prereq)
	if prereq.Status != "complete" {
		t.Fatalf("after review: %+v", prereq)
	}
	uploadTaskFile(t, mentee, prereq.ID, "late.pdf", pdfBytes()).expect(http.StatusConflict)

	t.Run("reviewer notes and evaluation", func(t *testing.T) {
		var eval struct {
			Evaluation string `json:"evaluation"`
		}
		mentor.mustJSON(t, http.MethodPut, "/applications/"+app.ID+"/evaluation", map[string]any{"evaluation": "Strong candidate"}, http.StatusOK, &eval)
		if eval.Evaluation != "Strong candidate" {
			t.Fatalf("evaluation: %+v", eval)
		}
		mentor.call(t, http.MethodPut, "/applications/"+app.ID+"/evaluation", map[string]any{"evaluation": "x", "status": "accepted"}).expect(http.StatusBadRequest)
		mentor.call(t, http.MethodPut, "/applications/"+app.ID+"/evaluation", map[string]any{}).expect(http.StatusBadRequest)
		var note struct {
			Note *string `json:"note"`
		}
		admin.mustJSON(t, http.MethodGet, "/applications/"+app.ID+"/note", nil, http.StatusOK, &note)
		if note.Note != nil {
			t.Fatalf("note before write: %v", *note.Note)
		}
		admin.mustJSON(t, http.MethodPut, "/applications/"+app.ID+"/note", map[string]any{"reviewer_note": "Interview done"}, http.StatusOK, &note)
		admin.mustJSON(t, http.MethodGet, "/applications/"+app.ID+"/note", nil, http.StatusOK, &note)
		if note.Note == nil || *note.Note != "Interview done" {
			t.Fatalf("note: %+v", note)
		}
		admin.call(t, http.MethodPut, "/applications/"+app.ID+"/note", map[string]any{"reviewer_note": "x", "evaluation": "y"}).expect(http.StatusBadRequest)
		admin.call(t, http.MethodGet, "/applications/00000000-0000-4000-8000-000000000000/note", nil).expect(http.StatusNotFound)
		anonymous().call(t, http.MethodGet, "/applications/"+app.ID+"/note", nil).expect(http.StatusUnauthorized)
		anonymous().call(t, http.MethodPut, "/applications/"+app.ID+"/evaluation", map[string]any{"evaluation": "x"}).expect(http.StatusUnauthorized)
	})

	t.Run("mentee details", func(t *testing.T) {
		path := "/applications/" + app.ID + "/mentee-details"
		for _, reviewer := range []*actor{admin, mentor} {
			var details struct {
				UserID            string   `json:"user_id"`
				Email             string   `json:"email"`
				Introduction      string   `json:"introduction"`
				Country           string   `json:"country"`
				Skills            []string `json:"skills"`
				HasPublicPage     bool     `json:"has_public_page"`
				Note              string   `json:"note"`
				OtherApplications []any    `json:"other_applications"`
				Application       struct {
					ID                string `json:"id"`
					Status            string `json:"status"`
					PrerequisitesDone bool   `json:"prerequisites_done"`
				} `json:"application"`
			}
			reviewer.mustJSON(t, http.MethodGet, path, nil, http.StatusOK, &details)
			if details.UserID != mentee.ID || details.Email != mentee.Email || details.Introduction != "Hi, I am mentee" || details.Country != "KE" ||
				len(details.Skills) != 2 || details.HasPublicPage || details.Note != "Interview done" || len(details.OtherApplications) != 0 {
				t.Fatalf("mentee details: %+v", details)
			}
			if details.Application.ID != app.ID || details.Application.Status != "pending" || !details.Application.PrerequisitesDone {
				t.Fatalf("mentee details application: %+v", details.Application)
			}
		}
		// Heimdall refuses the applicant and everyone else without reviewer; see ruleset_test.go.
		anonymous().call(t, http.MethodGet, path, nil).expect(http.StatusUnauthorized)
		admin.call(t, http.MethodGet, "/applications/00000000-0000-4000-8000-000000000000/mentee-details", nil).expect(http.StatusNotFound)
	})

	t.Run("program-level application views", func(t *testing.T) {
		var rows struct {
			Data []struct {
				ApplicationID  string `json:"application_id"`
				Status         string `json:"status"`
				TasksSubmitted int    `json:"tasks_submitted"`
				TasksTotal     int    `json:"tasks_total"`
				Note           string `json:"note"`
			} `json:"data"`
		}
		admin.mustJSON(t, http.MethodGet, "/programs/"+p.ID+"/applications", nil, http.StatusOK, &rows)
		if len(rows.Data) != 1 || rows.Data[0].ApplicationID != app.ID || rows.Data[0].TasksTotal != 1 || rows.Data[0].Note != "Interview done" {
			t.Fatalf("program applications: %+v", rows)
		}
		for _, q := range []string{"type=current", "type=all&status=tasks_submitted", "status=pending&term=" + p.TermID, "search=mentee"} {
			admin.mustJSON(t, http.MethodGet, "/programs/"+p.ID+"/applications?"+q, nil, http.StatusOK, &rows)
			if len(rows.Data) != 1 {
				t.Fatalf("?%s: %+v", q, rows)
			}
		}
		admin.mustJSON(t, http.MethodGet, "/programs/"+p.ID+"/applications?type=past", nil, http.StatusOK, &rows)
		if len(rows.Data) != 0 {
			t.Fatalf("past: %+v", rows)
		}
		admin.call(t, http.MethodGet, "/programs/"+p.ID+"/applications?type=future", nil).expect(http.StatusBadRequest)
		admin.call(t, http.MethodGet, "/programs/"+p.ID+"/applications?status=bogus", nil).expect(http.StatusBadRequest)
		admin.call(t, http.MethodGet, "/programs/"+p.ID+"/applications?limit=x", nil).expect(http.StatusBadRequest)
		anonymous().call(t, http.MethodGet, "/programs/"+p.ID+"/applications", nil).expect(http.StatusUnauthorized)

		var termApps struct {
			Data []application `json:"data"`
		}
		admin.mustJSON(t, http.MethodGet, applicationsPath(p)+"?role=mentee", nil, http.StatusOK, &termApps)
		if len(termApps.Data) != 1 {
			t.Fatalf("term applications: %+v", termApps)
		}
		admin.call(t, http.MethodGet, applicationsPath(p)+"?offset=x", nil).expect(http.StatusBadRequest)
		other := publishProgram(t, admin, "Unrelated Program")
		admin.call(t, http.MethodGet, "/programs/"+other.ID+"/terms/"+p.TermID+"/applications", nil).expect(http.StatusNotFound)

		var termTasks struct {
			Data []task `json:"data"`
		}
		admin.mustJSON(t, http.MethodGet, "/programs/"+p.ID+"/terms/"+p.TermID+"/tasks?status=complete", nil, http.StatusOK, &termTasks)
		if len(termTasks.Data) != 1 {
			t.Fatalf("term tasks: %+v", termTasks)
		}
		admin.call(t, http.MethodGet, "/programs/"+other.ID+"/terms/"+p.TermID+"/tasks", nil).expect(http.StatusNotFound)
		admin.call(t, http.MethodGet, "/programs/"+p.ID+"/terms/"+p.TermID+"/tasks?limit=x", nil).expect(http.StatusBadRequest)

		res := admin.call(t, http.MethodGet, applicationsPath(p)+"/export?tasks_submitted=true", nil).expect(http.StatusOK)
		if ct := res.Header.Get("Content-Type"); ct != "text/csv" {
			t.Fatalf("export content type %q", ct)
		}
		records, err := csv.NewReader(strings.NewReader(string(res.Body))).ReadAll()
		if err != nil || len(records) != 2 || records[1][0] != app.ID {
			t.Fatalf("export: %v %q", err, res.Body)
		}
		res = admin.call(t, http.MethodGet, applicationsPath(p)+"/export?tasks_submitted=false", nil).expect(http.StatusOK)
		if records, _ := csv.NewReader(strings.NewReader(string(res.Body))).ReadAll(); len(records) != 1 {
			t.Fatalf("filtered export: %q", res.Body)
		}
		admin.call(t, http.MethodGet, "/programs/"+other.ID+"/terms/"+p.TermID+"/applications/export", nil).expect(http.StatusNotFound)
	})

	// A second program the mentee applies to before being accepted into the first.
	second := publishProgram(t, admin, "Second Journey Program")
	secondApp := apply(t, mentee, second)

	t.Run("acceptance", func(t *testing.T) {
		admin.call(t, http.MethodPatch, "/applications/"+app.ID+"/status", map[string]any{"status": "accepted"}).expect(http.StatusBadRequest)
		admin.call(t, http.MethodPatch, "/applications/"+app.ID+"/status", map[string]any{"status": "accepted", "attendance_type": "weekends"}).expect(http.StatusBadRequest)
		admin.call(t, http.MethodPatch, "/applications/"+app.ID+"/status", map[string]any{}).expect(http.StatusBadRequest)
		admin.call(t, http.MethodPatch, "/applications/"+app.ID+"/status", map[string]any{"status": "bogus"}).expect(http.StatusBadRequest)
		admin.call(t, http.MethodPatch, "/applications/"+app.ID+"/status", map[string]any{"status": "graduated"}).expect(http.StatusConflict)
		admin.mustJSON(t, http.MethodPatch, "/applications/"+app.ID+"/status", map[string]any{"status": "accepted", "attendance_type": "part_time"}, http.StatusOK, &app)
		if app.Status != "accepted" || app.AttendanceType == nil || *app.AttendanceType != "part_time" {
			t.Fatalf("accepted: %+v", app)
		}
		awaitEmail(t, mentee.Email, "Congratulations", 1)
		awaitEmail(t, admin.Email, "A new mentee was accepted to", 1)
		// The copy inbox gets the HR notice itself and a copy of the admin's notice; only the former carries the country.
		awaitEmail(t, e2eCopyInbox, "A new mentee was accepted to", 2)
		var hr emailapi.SendEmailRequest
		for _, e := range emailsAbout(e2eCopyInbox, "A new mentee was accepted to") {
			if !strings.HasPrefix(e.Subject, "[Sent to ") {
				hr = e
			}
		}
		if !strings.Contains(hr.Text, "Kenya") || !strings.Contains(hr.Text, mentee.Email) {
			t.Fatalf("HR notice lacks the country or mentee email: %s", hr.Text)
		}
		// An accepted program cannot be hidden.
		admin.call(t, http.MethodPost, "/programs/"+p.ID+"/hide", nil).expect(http.StatusConflict)
	})

	t.Run("a mentee holds one accepted mentorship", func(t *testing.T) {
		res := admin.call(t, http.MethodPatch, "/applications/"+secondApp.ID+"/status", map[string]any{"status": "accepted", "attendance_type": "full_time"}).expect(http.StatusUnprocessableEntity)
		if !strings.Contains(res.errorMessage(), "accepted mentorship") {
			t.Fatalf("got %q", res.errorMessage())
		}
		third := publishProgram(t, admin, "Third Journey Program")
		res = mentee.call(t, http.MethodPost, applicationsPath(third), map[string]any{"role": "mentee"}).expect(http.StatusUnprocessableEntity)
		if !strings.Contains(res.errorMessage(), "accepted mentorship") {
			t.Fatalf("got %q", res.errorMessage())
		}
	})

	t.Run("custom tasks on an accepted application", func(t *testing.T) {
		// The body's term, owner and creator are ignored: the task lands in its application's term,
		// attributed to the caller.
		var custom task
		mentor.mustJSON(t, http.MethodPost, "/applications/"+app.ID+"/tasks", map[string]any{
			"assignee_id": mentee.ID, "name": "Weekly report", "category": "non_prerequisite", "custom": true, "due_date": day(30),
			"program_term_id": second.TermID, "owner_id": admin.ID, "created_by": admin.ID,
		}, http.StatusCreated, &custom)
		if custom.Status != "incomplete" || !custom.Custom {
			t.Fatalf("custom task: %+v", custom)
		}
		if custom.ProgramTermID == nil || *custom.ProgramTermID != p.TermID ||
			custom.OwnerID == nil || *custom.OwnerID != mentor.ID || custom.CreatedBy == nil || *custom.CreatedBy != mentor.ID {
			t.Fatalf("custom task term/owner/creator not bound to the route and caller: %+v", custom)
		}
		mentor.call(t, http.MethodPost, "/applications/"+app.ID+"/tasks", map[string]any{"name": "x"}).expect(http.StatusBadRequest)
		mentor.call(t, http.MethodPost, "/applications/"+app.ID+"/tasks", map[string]any{"assignee_id": mentor.ID}).expect(http.StatusBadRequest)
		mentor.call(t, http.MethodPost, "/applications/"+app.ID+"/tasks", map[string]any{"assignee_id": mentee.ID, "status": "bogus"}).expect(http.StatusBadRequest)
		mentor.call(t, http.MethodPost, "/applications/"+app.ID+"/tasks", map[string]any{"assignee_id": mentee.ID, "category": "bogus"}).expect(http.StatusBadRequest)
		mentor.call(t, http.MethodPost, "/applications/"+app.ID+"/tasks", map[string]any{"assignee_id": mentee.ID, "due_date": "tomorrow"}).expect(http.StatusBadRequest)
		mentor.call(t, http.MethodPost, "/applications/00000000-0000-4000-8000-000000000000/tasks", map[string]any{"assignee_id": mentee.ID}).expect(http.StatusNotFound)

		var edited task
		mentor.mustJSON(t, http.MethodPatch, "/tasks/"+custom.ID, map[string]any{"name": "Weekly status report", "status": "submitted", "due_date": ""}, http.StatusOK, &edited)
		if edited.Name != "Weekly status report" || edited.Status != "submitted" || edited.DueDate != nil {
			t.Fatalf("edited: %+v", edited)
		}
		mentee.call(t, http.MethodPatch, "/tasks/"+custom.ID, map[string]any{"name": "x"}).expect(http.StatusForbidden)
		mentor.call(t, http.MethodPatch, "/tasks/"+custom.ID, map[string]any{"file": "x"}).expect(http.StatusBadRequest)
		mentor.call(t, http.MethodPatch, "/tasks/"+custom.ID, map[string]any{"category": "bogus"}).expect(http.StatusBadRequest)
		mentor.call(t, http.MethodPatch, "/tasks/"+custom.ID, map[string]any{"due_date": "soon"}).expect(http.StatusBadRequest)
		mentor.call(t, http.MethodPatch, "/tasks/00000000-0000-4000-8000-000000000000", map[string]any{"name": "x"}).expect(http.StatusNotFound)

		var got task
		mentee.mustJSON(t, http.MethodGet, "/tasks/"+custom.ID, nil, http.StatusOK, &got)
		mentor.mustJSON(t, http.MethodGet, "/tasks/"+custom.ID, nil, http.StatusOK, &got)
		mentor.call(t, http.MethodGet, "/tasks/00000000-0000-4000-8000-000000000000", nil).expect(http.StatusNotFound)
		if n := len(tasksOf(t, mentor, app.ID)); n != 2 {
			t.Fatalf("application has %d tasks; want 2", n)
		}
		mentor.call(t, http.MethodGet, "/applications/"+app.ID+"/tasks?limit=x", nil).expect(http.StatusBadRequest)
		mentor.call(t, http.MethodGet, "/applications/00000000-0000-4000-8000-000000000000/tasks", nil).expect(http.StatusNotFound)

		mentee.call(t, http.MethodDelete, "/tasks/"+custom.ID, nil).expect(http.StatusForbidden)
		mentor.call(t, http.MethodDelete, "/tasks/"+custom.ID, nil).expect(http.StatusNoContent)
		mentor.call(t, http.MethodDelete, "/tasks/"+custom.ID, nil).expect(http.StatusNotFound)
		anonymous().call(t, http.MethodDelete, "/tasks/"+prereq.ID, nil).expect(http.StatusUnauthorized)
	})

	t.Run("ending without graduating", func(t *testing.T) {
		// An accepted mentee is no longer withdrawn: their mentorship ends with a reason instead.
		admin.call(t, http.MethodPost, "/applications/"+app.ID+"/withdraw-for-mentee", nil).expect(http.StatusConflict)
		admin.call(t, http.MethodPatch, "/applications/"+app.ID+"/status", map[string]any{"status": "withdrawn"}).expect(http.StatusConflict)
		res := admin.call(t, http.MethodPatch, "/applications/"+app.ID+"/status", map[string]any{"status": "dropped_out"}).expect(http.StatusBadRequest)
		if !strings.Contains(res.errorMessage(), "note") {
			t.Fatalf("got %q; want the missing note named", res.errorMessage())
		}

		awaitEmailsSent(t)
		sent := len(e2e.fakes.emailsTo(mentee.Email))
		admin.mustJSON(t, http.MethodPatch, "/applications/"+app.ID+"/status", map[string]any{"status": "dropped_out", "note": "Stopped responding."}, http.StatusOK, &app)
		if app.Status != "dropped_out" {
			t.Fatalf("dropped out: %+v", app)
		}
		var note struct {
			Note string `json:"note"`
		}
		admin.mustJSON(t, http.MethodGet, "/applications/"+app.ID+"/note", nil, http.StatusOK, &note)
		if !strings.Contains(note.Note, "Dropped out by ") || !strings.HasSuffix(note.Note, ": Stopped responding.") {
			t.Fatalf("private note = %q; want the dated entry", note.Note)
		}
		// The mentee is not emailed, leaves the program page, and cannot apply to another mentorship.
		awaitEmailsSent(t)
		if n := len(e2e.fakes.emailsTo(mentee.Email)); n != sent {
			t.Fatalf("mentee got %d emails; want none for dropping out", n-sent)
		}
		var mentees struct {
			Data []any `json:"data"`
		}
		anonymous().mustJSON(t, http.MethodGet, "/programs/"+p.ID+"/mentees", nil, http.StatusOK, &mentees)
		if len(mentees.Data) != 0 {
			t.Fatalf("catalog mentees: %+v", mentees)
		}
		other := publishProgram(t, admin, "Other Dropped Out Program")
		res = mentee.call(t, http.MethodPost, applicationsPath(other), map[string]any{"role": "mentee"}).expect(http.StatusUnprocessableEntity)
		if !strings.Contains(res.errorMessage(), "dropped out") {
			t.Fatalf("got %q", res.errorMessage())
		}

		// A program admin can return the mentee to accepted, which sends nothing either.
		admin.mustJSON(t, http.MethodPatch, "/applications/"+app.ID+"/status", map[string]any{"status": "accepted"}, http.StatusOK, &app)
		if app.Status != "accepted" || app.AttendanceType == nil || *app.AttendanceType != "part_time" {
			t.Fatalf("dropping out undone: %+v", app)
		}
		awaitEmailsSent(t)
		if n := len(e2e.fakes.emailsTo(mentee.Email)); n != sent {
			t.Fatalf("mentee got %d emails; want none for the undo", n-sent)
		}
	})

	t.Run("graduation", func(t *testing.T) {
		admin.mustJSON(t, http.MethodPatch, "/applications/"+app.ID+"/status", map[string]any{"status": "graduated"}, http.StatusOK, &app)
		if app.Status != "graduated" {
			t.Fatalf("graduated: %+v", app)
		}
		// A program admin can undo the graduation (Heimdall's manager rule keeps others off the route).
		// The mentee keeps the attendance type they were accepted with, whatever the request sends,
		// and is not told they were accepted again.
		admin.mustJSON(t, http.MethodPatch, "/applications/"+app.ID+"/status", map[string]any{"status": "accepted", "attendance_type": "full_time"}, http.StatusOK, &app)
		if app.Status != "accepted" || app.AttendanceType == nil || *app.AttendanceType != "part_time" {
			t.Fatalf("graduation undone: %+v", app)
		}
		awaitEmailsSent(t)
		if n := len(emailsAbout(mentee.Email, "You were accepted to")); n != 1 {
			t.Fatalf("mentee got %d acceptance emails; want only the first", n)
		}
		admin.mustJSON(t, http.MethodPatch, "/applications/"+app.ID+"/status", map[string]any{"status": "graduated"}, http.StatusOK, &app)
		var past struct {
			Data []application `json:"data"`
		}
		admin.mustJSON(t, http.MethodGet, "/programs/"+p.ID+"/terms/"+p.TermID+"/past-mentees", nil, http.StatusOK, &past)
		if len(past.Data) != 1 || past.Data[0].ID != app.ID {
			t.Fatalf("past mentees: %+v", past)
		}
		other := publishProgram(t, admin, "Other Graduation Program")
		admin.call(t, http.MethodGet, "/programs/"+other.ID+"/terms/"+p.TermID+"/past-mentees", nil).expect(http.StatusNotFound)
		// As in legacy, a graduated mentee cannot apply again, but an application made before
		// graduating can still be accepted.
		res := mentee.call(t, http.MethodPost, applicationsPath(other), map[string]any{"role": "mentee"}).expect(http.StatusUnprocessableEntity)
		if !strings.Contains(res.errorMessage(), "graduated") {
			t.Fatalf("got %q", res.errorMessage())
		}
		admin.mustJSON(t, http.MethodPatch, "/applications/"+secondApp.ID+"/status", map[string]any{"status": "accepted", "attendance_type": "full_time"}, http.StatusOK, nil)
		var mentees struct {
			Data []any `json:"data"`
		}
		anonymous().mustJSON(t, http.MethodGet, "/programs/"+p.ID+"/mentees", nil, http.StatusOK, &mentees)
		if len(mentees.Data) != 1 {
			t.Fatalf("catalog mentees: %+v", mentees)
		}
	})

	t.Run("deleting the application removes its tasks", func(t *testing.T) {
		admin.call(t, http.MethodDelete, "/applications/"+app.ID, nil).expect(http.StatusNoContent)
		admin.call(t, http.MethodGet, "/applications/"+app.ID, nil).expect(http.StatusNotFound)
		admin.call(t, http.MethodDelete, "/applications/"+app.ID, nil).expect(http.StatusNotFound)
		if n := dbCount(t, "SELECT count(*) FROM tasks WHERE application_id = $1", app.ID); n != 0 {
			t.Fatalf("%d tasks left", n)
		}
	})
}

// Mentors join and leave a program only through its members; applications are for mentees. The apply
// route takes mentee applications only, and a mentor application imported from legacy is a fixed
// record: no application route grants a mentor membership, or seems to revoke one while it stays.
func TestE2EMentorApplication(t *testing.T) {
	reset(t)
	admin := signIn(t, "admin")
	p := publishProgram(t, admin, "Mentor Application Program")
	volunteer := signIn(t, "mentor-applicant")
	mentor := signIn(t, "mentor")

	volunteer.call(t, http.MethodPost, applicationsPath(p), map[string]any{"role": "mentor"}).expect(http.StatusBadRequest)

	// A pending mentor application is neither accepted nor withdrawn, and grants nothing.
	pendingID := "00000000-0000-4000-8000-0000000000a1"
	dbExec(t, `INSERT INTO applications (id, program_term_id, user_id, role, status) VALUES ($1, $2, $3, 'mentor', 'pending')`, pendingID, p.TermID, volunteer.ID)
	res := admin.call(t, http.MethodPatch, "/applications/"+pendingID+"/status", map[string]any{"status": "accepted", "attendance_type": "full_time"}).expect(http.StatusConflict)
	if !strings.Contains(res.errorMessage(), "members") {
		t.Fatalf("got %q; want the admin pointed at the program's members", res.errorMessage())
	}
	volunteer.call(t, http.MethodPost, "/applications/"+pendingID+"/withdraw", nil).expect(http.StatusConflict)
	if n := dbCount(t, "SELECT count(*) FROM program_members WHERE user_id = $1", volunteer.ID); n != 0 {
		t.Fatalf("mentor applicant has %d memberships; want none", n)
	}

	// An approved mentor's accepted application can be neither declined nor withdrawn: the mentor is
	// removed through the program's members, so their access never outlives what the admin sees.
	acceptedID := "00000000-0000-4000-8000-0000000000a2"
	dbExec(t, `INSERT INTO program_members (id, program_id, user_id, member_type, status) VALUES ('00000000-0000-4000-8000-0000000000a3', $1, $2, 'mentor', 'approved')`, p.ID, mentor.ID)
	dbExec(t, `INSERT INTO applications (id, program_term_id, user_id, role, status, attendance_type) VALUES ($1, $2, $3, 'mentor', 'accepted', 'full_time')`, acceptedID, p.TermID, mentor.ID)
	admin.call(t, http.MethodPatch, "/applications/"+acceptedID+"/status", map[string]any{"status": "declined"}).expect(http.StatusConflict)
	admin.call(t, http.MethodPost, "/applications/"+acceptedID+"/withdraw-for-mentee", nil).expect(http.StatusConflict)
	if n := dbCount(t, "SELECT count(*) FROM applications WHERE role = 'mentor' AND ((id = $1 AND status = 'pending') OR (id = $2 AND status = 'accepted'))", pendingID, acceptedID); n != 2 {
		t.Fatalf("%d of 2 mentor applications kept their status", n)
	}
	awaitEmailsSent(t)
	if n := len(e2e.fakes.emailsTo(volunteer.Email)) + len(e2e.fakes.emailsTo(mentor.Email)); n != 0 {
		t.Fatalf("mentors got %d emails; want none", n)
	}
}

func TestE2EApplicationGuards(t *testing.T) {
	reset(t)
	admin := signIn(t, "admin")
	p := publishProgram(t, admin, "Guarded Program")
	mentee := signInMentee(t, "mentee")

	t.Run("create validation", func(t *testing.T) {
		mentee.call(t, http.MethodPost, applicationsPath(p), map[string]any{"role": "observer"}).expect(http.StatusBadRequest)
		noProfile := signIn(t, "no-profile").call(t, http.MethodPost, applicationsPath(p), map[string]any{"role": "mentee"}).expect(http.StatusUnprocessableEntity)
		if !strings.Contains(noProfile.errorMessage(), "mentee profile") {
			t.Fatalf("got %q", noProfile.errorMessage())
		}
		other := publishProgram(t, admin, "Other Guarded Program")
		mentee.call(t, http.MethodPost, "/programs/"+other.ID+"/terms/"+p.TermID+"/applications", map[string]any{"role": "mentee"}).expect(http.StatusNotFound)
		mentee.call(t, http.MethodPost, "/programs/"+p.ID+"/terms/00000000-0000-4000-8000-000000000000/applications", map[string]any{"role": "mentee"}).expect(http.StatusNotFound)
		anonymous().call(t, http.MethodPost, applicationsPath(p), map[string]any{"role": "mentee"}).expect(http.StatusUnauthorized)

		var future term
		admin.mustJSON(t, http.MethodPost, "/programs/"+p.ID+"/terms", termBody("Future", 30, 40, 50, 90), http.StatusCreated, &future)
		res := mentee.call(t, http.MethodPost, "/programs/"+p.ID+"/terms/"+future.ID+"/applications", map[string]any{"role": "mentee"}).expect(http.StatusUnprocessableEntity)
		if !strings.Contains(res.errorMessage(), "not opened yet") {
			t.Fatalf("got %q", res.errorMessage())
		}
		var past term
		admin.mustJSON(t, http.MethodPost, "/programs/"+p.ID+"/terms", termBody("Past window", -10, -5, 10, 90), http.StatusCreated, &past)
		mentee.call(t, http.MethodPost, "/programs/"+p.ID+"/terms/"+past.ID+"/applications", map[string]any{"role": "mentee"}).expect(http.StatusUnprocessableEntity)
		admin.mustJSON(t, http.MethodPost, "/programs/"+p.ID+"/terms/"+future.ID+"/close", nil, http.StatusOK, nil)
		mentee.call(t, http.MethodPost, "/programs/"+p.ID+"/terms/"+future.ID+"/applications", map[string]any{"role": "mentee"}).expect(http.StatusUnprocessableEntity)
	})

	app := apply(t, mentee, p)
	mentee.call(t, http.MethodPost, applicationsPath(p), map[string]any{"role": "mentee"}).expect(http.StatusConflict)

	t.Run("only the applicant withdraws", func(t *testing.T) {
		admin.call(t, http.MethodPost, "/applications/"+app.ID+"/withdraw", nil).expect(http.StatusForbidden)
		admin.call(t, http.MethodPatch, "/applications/"+app.ID+"/status", map[string]any{"status": "withdrawn"}).expect(http.StatusForbidden)
		admin.call(t, http.MethodPost, "/applications/"+app.ID+"/reapply", nil).expect(http.StatusForbidden)
	})

	t.Run("withdraw and reapply up to the limit", func(t *testing.T) {
		current := app
		for i := 1; i <= 3; i++ {
			var withdrawn application
			mentee.mustJSON(t, http.MethodPost, "/applications/"+current.ID+"/withdraw", nil, http.StatusOK, &withdrawn)
			if withdrawn.Status != "withdrawn" {
				t.Fatalf("withdraw %d: %+v", i, withdrawn)
			}
			mentee.call(t, http.MethodPost, "/applications/"+current.ID+"/withdraw", nil).expect(http.StatusConflict)
			if i == 3 {
				res := mentee.call(t, http.MethodPost, "/applications/"+current.ID+"/reapply", nil).expect(http.StatusUnprocessableEntity)
				if !strings.Contains(res.errorMessage(), "reapplication limit") {
					t.Fatalf("got %q", res.errorMessage())
				}
				break
			}
			var again application
			mentee.mustJSON(t, http.MethodPost, "/applications/"+current.ID+"/reapply", nil, http.StatusCreated, &again)
			if again.Status != "pending" {
				t.Fatalf("reapply %d: %+v", i, again)
			}
			if n := len(tasksOf(t, mentee, again.ID)); n != 1 {
				t.Fatalf("reapplication has %d prerequisite tasks", n)
			}
			current = again
		}
		mentee.call(t, http.MethodPost, "/applications/00000000-0000-4000-8000-000000000000/reapply", nil).expect(http.StatusNotFound)
	})

	t.Run("a declined applicant cannot reapply", func(t *testing.T) {
		other := signInMentee(t, "declined-mentee")
		declined := apply(t, other, p)
		// hold is no longer an application status.
		admin.call(t, http.MethodPatch, "/applications/"+declined.ID+"/status", map[string]any{"status": "hold"}).expect(http.StatusBadRequest)
		admin.mustJSON(t, http.MethodPatch, "/applications/"+declined.ID+"/status", map[string]any{"status": "declined"}, http.StatusOK, nil)
		res := other.call(t, http.MethodPost, "/applications/"+declined.ID+"/reapply", nil).expect(http.StatusConflict)
		if !strings.Contains(res.errorMessage(), "conflict") {
			t.Fatalf("got %q", res.errorMessage())
		}
		// Nor can an admin clear the decline by withdrawing it, which would reopen reapplying.
		admin.call(t, http.MethodPost, "/applications/"+declined.ID+"/withdraw-for-mentee", nil).expect(http.StatusConflict)
		// An admin can reopen it.
		admin.mustJSON(t, http.MethodPatch, "/applications/"+declined.ID+"/status", map[string]any{"status": "pending"}, http.StatusOK, nil)
	})

	t.Run("assisted withdrawal", func(t *testing.T) {
		helped := signInMentee(t, "helped-mentee")
		a := apply(t, helped, p)
		var withdrawn application
		admin.mustJSON(t, http.MethodPost, "/applications/"+a.ID+"/withdraw-for-mentee", nil, http.StatusOK, &withdrawn)
		if withdrawn.Status != "withdrawn" {
			t.Fatalf("assisted withdrawal: %+v", withdrawn)
		}
		admin.call(t, http.MethodPost, "/applications/00000000-0000-4000-8000-000000000000/withdraw-for-mentee", nil).expect(http.StatusNotFound)
		anonymous().call(t, http.MethodPost, "/applications/"+a.ID+"/withdraw-for-mentee", nil).expect(http.StatusUnauthorized)
	})

	t.Run("bulk decline and closing a term decline pending applications", func(t *testing.T) {
		for _, lfid := range []string{"bulk-a", "bulk-b"} {
			apply(t, signInMentee(t, lfid), p)
		}
		var res struct {
			DeclinedCount int `json:"declined_count"`
		}
		admin.mustJSON(t, http.MethodPost, applicationsPath(p)+"/bulk-decline", nil, http.StatusOK, &res)
		if res.DeclinedCount < 2 {
			t.Fatalf("bulk decline: %+v", res)
		}
		other := publishProgram(t, admin, "Bulk Other Program")
		admin.call(t, http.MethodPost, "/programs/"+other.ID+"/terms/"+p.TermID+"/applications/bulk-decline", nil).expect(http.StatusNotFound)

		late := apply(t, signInMentee(t, "bulk-c"), p)
		admin.mustJSON(t, http.MethodPost, "/programs/"+p.ID+"/terms/"+p.TermID+"/close", nil, http.StatusOK, nil)
		var got application
		admin.mustJSON(t, http.MethodGet, "/applications/"+late.ID, nil, http.StatusOK, &got)
		if got.Status != "declined" {
			t.Fatalf("closing the term left %+v", got)
		}
	})
}
