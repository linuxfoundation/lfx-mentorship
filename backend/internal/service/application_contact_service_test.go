// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package service_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/service"
)

func strPtr(s string) *string { return &s }

// contactSvc serves app on term-1 of prog-1, whose approved mentors are mentors and whose approved
// Program Admin count is admins.
func contactSvc(app *models.Application, mentors []*models.ProgramMentorManagementRow, admins int, notifier *stubNotifier) *service.ApplicationService {
	return contactSvcWithRepo(app, mentors, admins, notifier, &stubAppRepo{})
}

// contactSvcWithRepo is contactSvc on repo, which serves app; its cooldown stubs are the caller's.
func contactSvcWithRepo(app *models.Application, mentors []*models.ProgramMentorManagementRow, admins int, notifier *stubNotifier, repo *stubAppRepo) *service.ApplicationService {
	repo.getByID = func(_ context.Context, id string) (*models.Application, error) {
		if id != app.ID {
			return nil, domain.ErrApplicationNotFound
		}
		return app, nil
	}
	terms := &stubTermRepo{getByID: func(_ context.Context, id string) (*models.ProgramTerm, error) {
		return &models.ProgramTerm{ID: id, ProgramID: "prog-1", Name: "2026 Term 1"}, nil
	}}
	members := &stubMemberRepo{
		listMentors: func(_ context.Context, programID string, f models.ProgramMemberFilter) ([]*models.ProgramMentorManagementRow, *models.PaginationMeta, error) {
			if programID != "prog-1" || f.Status != string(models.ProgramMemberStatusApproved) {
				return nil, nil, fmt.Errorf("unexpected mentor listing %s %+v", programID, f)
			}
			end := min(f.Offset+f.Limit, len(mentors))
			return mentors[f.Offset:end], &models.PaginationMeta{Total: len(mentors)}, nil
		},
		listByProgram: func(_ context.Context, programID string, f models.ProgramMemberFilter) ([]*models.ProgramMember, *models.PaginationMeta, error) {
			if programID != "prog-1" || f.MemberType != string(models.MemberTypeProgramAdmin) || f.Status != string(models.ProgramMemberStatusApproved) {
				return nil, nil, fmt.Errorf("unexpected member listing %s %+v", programID, f)
			}
			var page []*models.ProgramMember
			if admins > 0 {
				page = []*models.ProgramMember{{ID: "admin-member-1", UserID: "admin-1"}}
			}
			return page, &models.PaginationMeta{Total: admins}, nil
		},
	}
	return service.NewApplicationService(repo, &stubTaskRepo{}, terms, &stubProgRepo{}, members, menteeProfiles(1), notifier)
}

func contactMentors() []*models.ProgramMentorManagementRow {
	return []*models.ProgramMentorManagementRow{
		{ID: "member-1", UserID: "mentor-1", Name: strPtr("Ada Lovelace"), Email: strPtr("ada@example.com")},
		{ID: "member-2", UserID: "mentor-2", Username: strPtr("grace")},
		// An email invite not yet claimed has no account to message.
		{ID: "member-3", Email: strPtr("invitee@example.com"), PendingAccount: true},
	}
}

func acceptedMenteeApp() *models.Application {
	return &models.Application{ID: "app-1", ProgramTermID: "term-1", UserID: "mentee-1", Role: models.ApplicationRoleMentee, Status: models.ApplicationStatusAccepted}
}

func TestApplicationService_ListContacts(t *testing.T) {
	for _, status := range []models.ApplicationStatus{models.ApplicationStatusAccepted, models.ApplicationStatusGraduated} {
		t.Run(string(status), func(t *testing.T) {
			app := acceptedMenteeApp()
			app.Status = status
			svc := contactSvc(app, contactMentors(), 1, &stubNotifier{})

			got, err := svc.ListContacts(context.Background(), "app-1", "mentee-1")
			if err != nil {
				t.Fatalf("ListContacts: %v", err)
			}
			want := []models.ApplicationMentorContact{
				{MemberID: "member-1", Name: "Ada Lovelace", UserID: "mentor-1"},
				{MemberID: "member-2", Name: "grace", UserID: "mentor-2"},
			}
			if fmt.Sprint(got.Mentors) != fmt.Sprint(want) || !got.HasProgramAdmin {
				t.Fatalf("contacts = %+v, want mentors %+v and a Program Admin", got, want)
			}
		})
	}
}

func TestApplicationService_ListContacts_NobodyToContact(t *testing.T) {
	svc := contactSvc(acceptedMenteeApp(), nil, 0, &stubNotifier{})

	got, err := svc.ListContacts(context.Background(), "app-1", "mentee-1")
	if err != nil {
		t.Fatalf("ListContacts: %v", err)
	}
	if got.Mentors == nil || len(got.Mentors) != 0 || got.HasProgramAdmin {
		t.Fatalf("contacts = %+v, want an empty mentor list and no Program Admin", got)
	}
}

func TestApplicationService_ListContacts_Refusals(t *testing.T) {
	for name, tc := range contactRefusals() {
		t.Run(name, func(t *testing.T) {
			app := tc.app
			app.ID = "app-1"
			svc := contactSvc(&app, contactMentors(), 1, &stubNotifier{})

			if _, err := svc.ListContacts(context.Background(), tc.id, tc.actorID); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

type contactRefusal struct {
	app     models.Application
	id      string
	actorID string
	want    error
}

func contactRefusals() map[string]contactRefusal {
	mentee := func(userID string, role models.ApplicationRole, status models.ApplicationStatus) models.Application {
		return models.Application{ProgramTermID: "term-1", UserID: userID, Role: role, Status: status}
	}
	accepted := models.ApplicationStatusAccepted
	return map[string]contactRefusal{
		"no actor":            {app: mentee("mentee-1", models.ApplicationRoleMentee, accepted), id: "app-1", want: domain.ErrForbidden},
		"missing application": {app: mentee("mentee-1", models.ApplicationRoleMentee, accepted), id: "app-2", actorID: "mentee-1", want: domain.ErrApplicationNotFound},
		"another user's":      {app: mentee("mentee-2", models.ApplicationRoleMentee, accepted), id: "app-1", actorID: "mentee-1", want: domain.ErrApplicationNotFound},
		"mentor application":  {app: mentee("mentee-1", models.ApplicationRoleMentor, accepted), id: "app-1", actorID: "mentee-1", want: domain.ErrApplicationNotFound},
		"pending":             {app: mentee("mentee-1", models.ApplicationRoleMentee, models.ApplicationStatusPending), id: "app-1", actorID: "mentee-1", want: domain.ErrInvalidStateTransition},
		"withdrawn":           {app: mentee("mentee-1", models.ApplicationRoleMentee, models.ApplicationStatusWithdrawn), id: "app-1", actorID: "mentee-1", want: domain.ErrInvalidStateTransition},
		"dropped out":         {app: mentee("mentee-1", models.ApplicationRoleMentee, models.ApplicationStatusDroppedOut), id: "app-1", actorID: "mentee-1", want: domain.ErrInvalidStateTransition},
	}
}

func TestApplicationService_SendContactMessage(t *testing.T) {
	notifier := &stubNotifier{}
	svc := contactSvc(acceptedMenteeApp(), contactMentors(), 1, notifier)

	err := svc.SendContactMessage(context.Background(), "app-1", "mentee-1", models.ApplicationContactInput{
		MentorMemberIDs: []string{" member-2 ", "member-1", "member-2", ""},
		ProgramAdmin:    true,
		Message:         "  Where is my certificate?\n",
	})
	if err != nil {
		t.Fatalf("SendContactMessage: %v", err)
	}
	if len(notifier.contactMessages) != 1 {
		t.Fatalf("contact messages = %d, want 1", len(notifier.contactMessages))
	}
	got := notifier.contactMessages[0]
	want := models.MenteeContactMessage{
		ApplicationID: "app-1",
		Mentors: []models.ApplicationMentorContact{
			{MemberID: "member-2", Name: "grace", UserID: "mentor-2"},
			{MemberID: "member-1", Name: "Ada Lovelace", UserID: "mentor-1"},
		},
		ProgramAdmin: true,
		Message:      "Where is my certificate?",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("message = %+v, want %+v", got, want)
	}
}

func TestApplicationService_SendContactMessage_ProgramAdminOnly(t *testing.T) {
	notifier := &stubNotifier{}
	app := acceptedMenteeApp()
	app.Status = models.ApplicationStatusGraduated
	svc := contactSvc(app, nil, 1, notifier)

	if err := svc.SendContactMessage(context.Background(), "app-1", "mentee-1", models.ApplicationContactInput{ProgramAdmin: true, Message: "Hi"}); err != nil {
		t.Fatalf("SendContactMessage: %v", err)
	}
	if len(notifier.contactMessages) != 1 || len(notifier.contactMessages[0].Mentors) != 0 || !notifier.contactMessages[0].ProgramAdmin {
		t.Fatalf("contact messages = %+v, want one to the Program Admin only", notifier.contactMessages)
	}
}

func TestApplicationService_SendContactMessage_InvalidInput(t *testing.T) {
	tooMany := make([]string, models.MaxContactMentors+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("member-%d", i)
	}
	for name, tc := range map[string]struct {
		input  models.ApplicationContactInput
		admins int
	}{
		"blank message":        {input: models.ApplicationContactInput{MentorMemberIDs: []string{"member-1"}, Message: " \n "}, admins: 1},
		"message too long":     {input: models.ApplicationContactInput{MentorMemberIDs: []string{"member-1"}, Message: strings.Repeat("é", models.MaxContactMessageLength+1)}, admins: 1},
		"no recipient":         {input: models.ApplicationContactInput{MentorMemberIDs: []string{" "}, Message: "Hi"}, admins: 1},
		"too many mentors":     {input: models.ApplicationContactInput{MentorMemberIDs: tooMany, Message: "Hi"}, admins: 1},
		"unknown mentor":       {input: models.ApplicationContactInput{MentorMemberIDs: []string{"member-1", "member-9"}, Message: "Hi"}, admins: 1},
		"pending invite":       {input: models.ApplicationContactInput{MentorMemberIDs: []string{"member-3"}, Message: "Hi"}, admins: 1},
		"no Program Admin":     {input: models.ApplicationContactInput{ProgramAdmin: true, Message: "Hi"}, admins: 0},
		"admin with no admins": {input: models.ApplicationContactInput{MentorMemberIDs: []string{"member-1"}, ProgramAdmin: true, Message: "Hi"}, admins: 0},
	} {
		t.Run(name, func(t *testing.T) {
			notifier := &stubNotifier{}
			svc := contactSvc(acceptedMenteeApp(), contactMentors(), tc.admins, notifier)

			if err := svc.SendContactMessage(context.Background(), "app-1", "mentee-1", tc.input); !errors.Is(err, domain.ErrInvalidInput) {
				t.Fatalf("err = %v, want ErrInvalidInput", err)
			}
			if len(notifier.contactMessages) != 0 {
				t.Fatalf("invalid request sent %+v", notifier.contactMessages)
			}
		})
	}
}

func TestApplicationService_SendContactMessage_MaxLengthAccepted(t *testing.T) {
	notifier := &stubNotifier{}
	svc := contactSvc(acceptedMenteeApp(), contactMentors(), 0, notifier)

	input := models.ApplicationContactInput{MentorMemberIDs: []string{"member-1"}, Message: strings.Repeat("é", models.MaxContactMessageLength)}
	if err := svc.SendContactMessage(context.Background(), "app-1", "mentee-1", input); err != nil {
		t.Fatalf("a message of exactly %d characters: %v", models.MaxContactMessageLength, err)
	}
}

func TestApplicationService_SendContactMessage_Refusals(t *testing.T) {
	for name, tc := range contactRefusals() {
		t.Run(name, func(t *testing.T) {
			notifier := &stubNotifier{}
			app := tc.app
			app.ID = "app-1"
			svc := contactSvc(&app, contactMentors(), 1, notifier)

			err := svc.SendContactMessage(context.Background(), tc.id, tc.actorID, models.ApplicationContactInput{ProgramAdmin: true, Message: "Hi"})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if len(notifier.contactMessages) != 0 {
				t.Fatalf("refused request sent %+v", notifier.contactMessages)
			}
		})
	}
}

// contactCooldown records the cooldown claims and releases a contactSvcWithRepo repo sees.
type contactCooldown struct {
	claims    []string
	cooldowns []time.Duration
	releases  []string
	held      bool
}

func (c *contactCooldown) repo() *stubAppRepo {
	return &stubAppRepo{
		claimContact: func(_ context.Context, id string, cooldown time.Duration) (bool, error) {
			c.claims = append(c.claims, id)
			c.cooldowns = append(c.cooldowns, cooldown)
			if c.held {
				return false, nil
			}
			c.held = true
			return true, nil
		},
		releaseContact: func(_ context.Context, id string) error {
			c.releases = append(c.releases, id)
			c.held = false
			return nil
		},
	}
}

func TestApplicationService_SendContactMessage_Cooldown(t *testing.T) {
	notifier := &stubNotifier{}
	cooldown := &contactCooldown{}
	svc := contactSvcWithRepo(acceptedMenteeApp(), contactMentors(), 1, notifier, cooldown.repo())
	input := models.ApplicationContactInput{ProgramAdmin: true, Message: "Hi"}

	if err := svc.SendContactMessage(context.Background(), "app-1", "mentee-1", input); err != nil {
		t.Fatalf("first message: %v", err)
	}
	if err := svc.SendContactMessage(context.Background(), "app-1", "mentee-1", input); !errors.Is(err, domain.ErrTooManyRequests) {
		t.Fatalf("second message err = %v, want ErrTooManyRequests", err)
	}
	if len(notifier.contactMessages) != 1 {
		t.Fatalf("contact messages = %d, want only the first", len(notifier.contactMessages))
	}
	if cooldown.cooldowns[0] != 2*time.Minute {
		t.Fatalf("cooldown = %s, want 2m", cooldown.cooldowns[0])
	}
}

// Invalid requests and refused callers never claim the cooldown, so they cannot lock a mentee out.
func TestApplicationService_SendContactMessage_RefusalsDoNotClaim(t *testing.T) {
	cooldown := &contactCooldown{}
	svc := contactSvcWithRepo(acceptedMenteeApp(), contactMentors(), 0, &stubNotifier{}, cooldown.repo())

	_ = svc.SendContactMessage(context.Background(), "app-1", "mentee-1", models.ApplicationContactInput{Message: "Hi"})
	_ = svc.SendContactMessage(context.Background(), "app-1", "mentee-2", models.ApplicationContactInput{MentorMemberIDs: []string{"member-1"}, Message: "Hi"})
	_ = svc.SendContactMessage(context.Background(), "app-1", "mentee-1", models.ApplicationContactInput{MentorMemberIDs: []string{"member-9"}, Message: "Hi"})
	_ = svc.SendContactMessage(context.Background(), "app-1", "mentee-1", models.ApplicationContactInput{ProgramAdmin: true, Message: "Hi"})
	if len(cooldown.claims) != 0 {
		t.Fatalf("claims = %v, want none", cooldown.claims)
	}
}

func TestApplicationService_SendContactMessage_ReportsSendFailure(t *testing.T) {
	notifier := &stubNotifier{contactMessageErr: fmt.Errorf("%w: no recipient has an email address", domain.ErrUpstreamUnavailable)}
	cooldown := &contactCooldown{}
	svc := contactSvcWithRepo(acceptedMenteeApp(), contactMentors(), 1, notifier, cooldown.repo())
	input := models.ApplicationContactInput{ProgramAdmin: true, Message: "Hi"}

	err := svc.SendContactMessage(context.Background(), "app-1", "mentee-1", input)
	if !errors.Is(err, domain.ErrUpstreamUnavailable) {
		t.Fatalf("err = %v, want ErrUpstreamUnavailable", err)
	}
	// The failed send does not hold the cooldown, so the mentee can try again at once.
	if fmt.Sprint(cooldown.releases) != "[app-1]" {
		t.Fatalf("releases = %v, want [app-1]", cooldown.releases)
	}
	notifier.contactMessageErr = nil
	if err := svc.SendContactMessage(context.Background(), "app-1", "mentee-1", input); err != nil {
		t.Fatalf("retry after a failed send: %v", err)
	}
}

func TestApplicationService_SendContactMessage_ReportsClaimFailure(t *testing.T) {
	notifier := &stubNotifier{}
	dbErr := errors.New("database down")
	repo := &stubAppRepo{claimContact: func(context.Context, string, time.Duration) (bool, error) { return false, dbErr }}
	svc := contactSvcWithRepo(acceptedMenteeApp(), contactMentors(), 1, notifier, repo)

	err := svc.SendContactMessage(context.Background(), "app-1", "mentee-1", models.ApplicationContactInput{ProgramAdmin: true, Message: "Hi"})
	if !errors.Is(err, dbErr) {
		t.Fatalf("err = %v, want the claim error", err)
	}
	if len(notifier.contactMessages) != 0 {
		t.Fatalf("sent without a claim: %+v", notifier.contactMessages)
	}
}
