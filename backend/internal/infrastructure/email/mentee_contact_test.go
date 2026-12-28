// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package email

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

// contactFixture is a fixture whose accepted mentee application has two approved Program Admins, one
// of them unnamed.
func contactFixture() *fixture {
	f := newFixture()
	f.users.users["admin1"].Name = strPtr("Ada Admin")
	f.n.repos.Applications = &applicationRepoStub{app: &models.Application{
		ID: "a1", ProgramTermID: "t1", UserID: "mentee", Role: models.ApplicationRoleMentee, Status: models.ApplicationStatusAccepted,
	}}
	f.members.members = []*models.ProgramMember{{ID: "m-admin1", UserID: "admin1"}, {ID: "m-admin2", UserID: "admin2"}}
	return f
}

func contactMessage(programAdmin bool, mentorUserIDs ...string) models.MenteeContactMessage {
	msg := models.MenteeContactMessage{ApplicationID: "a1", ProgramAdmin: programAdmin, Message: "Where is my <b>certificate</b>?\nThanks"}
	for _, id := range mentorUserIDs {
		msg.Mentors = append(msg.Mentors, models.ApplicationMentorContact{MemberID: "m-" + id, Name: id, UserID: id})
	}
	return msg
}

func TestSendMenteeContactMessage(t *testing.T) {
	f := contactFixture()

	sent, err := f.n.SendMenteeContactMessage(context.Background(), contactMessage(true, "mentor"))
	if err != nil {
		t.Fatalf("SendMenteeContactMessage: %v", err)
	}
	if sent != 3 {
		t.Fatalf("recipients = %d, want 3", sent)
	}

	all := byRecipient(f.waitAll(t))
	// Each recipient sees everyone else, by name and role; an unnamed admin by role alone.
	alsoSentTo := map[string]string{
		"mentor@linuxfoundation.org": "Ada Admin (Program Admin), Program Admin",
		"admin1@linuxfoundation.org": "Mo Mentor (Mentor), Program Admin",
		"admin2@linuxfoundation.org": "Mo Mentor (Mentor), Ada Admin (Program Admin)",
	}
	for to, others := range alsoSentTo {
		msg, ok := all[to]
		if !ok {
			t.Fatalf("no email to %s: %+v", to, all)
		}
		if msg.Subject != "Message from Mia Mentee about the Kernel <Dev> mentorship program" {
			t.Fatalf("subject = %q", msg.Subject)
		}
		mustContain(t, "text", msg.Text,
			"Mia Mentee, a mentee in the Kernel <Dev> mentorship program, sent you a message.",
			"Mentee: Mia Mentee\nMentee Email: mentee@linuxfoundation.org\nProgram: Kernel <Dev>\nTerm: Fall 2026\nApplication Status: Accepted\nAlso Sent To: "+others+"\n",
			"Message:\nWhere is my <b>certificate</b>?\nThanks\n",
			"This email cannot be replied to. To answer, email Mia Mentee at mentee@linuxfoundation.org.",
		)
		mustContain(t, "html", msg.HTML,
			"Where is my &lt;b&gt;certificate&lt;/b&gt;?",
			`href="mailto:mentee@linuxfoundation.org"`,
			"Kernel &lt;Dev&gt;",
			"<strong>This email cannot be replied to.</strong>",
		)
		if strings.Contains(msg.HTML, "<b>certificate</b>") {
			t.Fatalf("html did not escape the message:\n%s", msg.HTML)
		}
	}
	if !strings.HasPrefix(all["mentor@linuxfoundation.org"].Text, "Hi Mo,") && !strings.HasPrefix(all["mentor@linuxfoundation.org"].Text, "Hi Mo Mentor,") {
		t.Fatalf("mentor greeting:\n%s", all["mentor@linuxfoundation.org"].Text)
	}
	if copied := all[testCopyInbox]; !strings.HasPrefix(copied.Subject, copySubjectPrefix) {
		t.Fatalf("copy = %+v, want copies to the copy inbox", copied)
	}
	if copies := len(f.sender.sent) - len(f.wait(t)); copies != 3 {
		t.Fatalf("copies = %d, want one per recipient", copies)
	}
}

func TestSendMenteeContactMessage_MentorsOnly(t *testing.T) {
	f := contactFixture()

	if _, err := f.n.SendMenteeContactMessage(context.Background(), contactMessage(false, "mentor")); err != nil {
		t.Fatalf("SendMenteeContactMessage: %v", err)
	}
	sent := f.wait(t)
	if len(sent) != 1 || sent[0].To != "mentor@linuxfoundation.org" {
		t.Fatalf("sent = %+v, want the mentor only", sent)
	}
	// The only recipient has nobody else to list.
	if strings.Contains(sent[0].Text, "Also Sent To") || strings.Contains(sent[0].HTML, "Also Sent To") {
		t.Fatalf("lists other recipients when there are none:\n%s", sent[0].Text)
	}
}

// A name is capped before its role is added, so the role of a recipient with a long name still shows.
func TestSendMenteeContactMessage_CapsEachListedName(t *testing.T) {
	f := contactFixture()
	f.users.users["mentor"].Name = strPtr(strings.Repeat("x", maxEmailNameLength+1))

	if _, err := f.n.SendMenteeContactMessage(context.Background(), contactMessage(true, "mentor")); err != nil {
		t.Fatalf("SendMenteeContactMessage: %v", err)
	}
	msg := byRecipient(f.waitAll(t))["admin1@linuxfoundation.org"]
	mustContain(t, "text", msg.Text, "Also Sent To: "+strings.Repeat("x", maxEmailNameLength-1)+"… (Mentor), Program Admin\n")
}

func TestSendMenteeContactMessage_OneEmailPerAddress(t *testing.T) {
	f := contactFixture()
	// The mentor is also a Program Admin of the program.
	f.members.members = append(f.members.members, &models.ProgramMember{ID: "m-mentor-admin", UserID: "mentor"})

	sent, err := f.n.SendMenteeContactMessage(context.Background(), contactMessage(true, "mentor"))
	if err != nil {
		t.Fatalf("SendMenteeContactMessage: %v", err)
	}
	if sent != 3 {
		t.Fatalf("recipients = %d, want 3", sent)
	}
	got := f.wait(t)
	if len(got) != 3 {
		t.Fatalf("sent = %+v, want one email per address", got)
	}
	// The mentor is listed once, as a mentor, and never to themselves.
	mustContain(t, "text", byRecipient(got)["admin1@linuxfoundation.org"].Text, "Also Sent To: Mo Mentor (Mentor), Program Admin\n")
	mustContain(t, "text", byRecipient(got)["mentor@linuxfoundation.org"].Text, "Also Sent To: Ada Admin (Program Admin), Program Admin\n")
}

func TestSendMenteeContactMessage_SkipsRecipientWithoutEmail(t *testing.T) {
	f := contactFixture()

	sent, err := f.n.SendMenteeContactMessage(context.Background(), contactMessage(false, "noaddr", "mentor"))
	if err != nil {
		t.Fatalf("SendMenteeContactMessage: %v", err)
	}
	if sent != 1 {
		t.Fatalf("recipients = %d, want 1", sent)
	}
	msgs := f.wait(t)
	if len(msgs) != 1 || msgs[0].To != "mentor@linuxfoundation.org" {
		t.Fatalf("sent = %+v, want the mentor with an address only", msgs)
	}
}

// The emails go in the background, so a send failure is only logged: the others still go out.
func TestSendMenteeContactMessage_SendFailuresAreOnlyLogged(t *testing.T) {
	f := contactFixture()
	f.sender.failFor = map[string]bool{"admin1@linuxfoundation.org": true}

	sent, err := f.n.SendMenteeContactMessage(context.Background(), contactMessage(true, "mentor"))
	if err != nil {
		t.Fatalf("a send failure was reported: %v", err)
	}
	if sent != 3 {
		t.Fatalf("recipients = %d, want 3", sent)
	}
	got := byRecipient(f.wait(t))
	if _, ok := got["mentor@linuxfoundation.org"]; !ok {
		t.Fatalf("sent = %+v, want the mentor's email", got)
	}
	if _, ok := got["admin2@linuxfoundation.org"]; !ok {
		t.Fatalf("sent = %+v, want the other admin's email", got)
	}
}

func TestSendMenteeContactMessage_ReportsBuildFailures(t *testing.T) {
	t.Run("no recipient has an address", func(t *testing.T) {
		f := contactFixture()
		f.members.members = nil
		_, err := f.n.SendMenteeContactMessage(context.Background(), contactMessage(true, "noaddr"))
		if !errors.Is(err, domain.ErrUpstreamUnavailable) {
			t.Fatalf("err = %v, want ErrUpstreamUnavailable", err)
		}
		if all := f.waitAll(t); len(all) != 0 {
			t.Fatalf("sent = %+v, want nothing", all)
		}
	})
	// A lookup failure fails the message, unlike a user with no address, so a chosen recipient is never dropped silently.
	t.Run("mentor lookup fails", func(t *testing.T) {
		f := contactFixture()
		_, err := f.n.SendMenteeContactMessage(context.Background(), contactMessage(true, "mentor", "missing-user"))
		// Not ErrUserNotFound, which the handler would answer as the caller's 404.
		if err == nil || errors.Is(err, domain.ErrUserNotFound) {
			t.Fatalf("err = %v, want a lookup error without the not-found sentinel", err)
		}
		if all := f.waitAll(t); len(all) != 0 {
			t.Fatalf("sent = %+v, want nothing", all)
		}
	})
	t.Run("program admin lookup fails", func(t *testing.T) {
		f := contactFixture()
		f.members.members = append(f.members.members, &models.ProgramMember{ID: "m-missing", UserID: "missing-user"})
		_, err := f.n.SendMenteeContactMessage(context.Background(), contactMessage(true, "mentor"))
		if err == nil || errors.Is(err, domain.ErrUserNotFound) {
			t.Fatalf("err = %v, want a lookup error without the not-found sentinel", err)
		}
		if all := f.waitAll(t); len(all) != 0 {
			t.Fatalf("sent = %+v, want nothing", all)
		}
	})
	// A recipient whose address would come from their profile is not skipped when that lookup fails.
	t.Run("profile fallback fails", func(t *testing.T) {
		f := contactFixture()
		f.users.users["mentor"].Email = nil
		f.profiles.err = errors.New("database down")
		_, err := f.n.SendMenteeContactMessage(context.Background(), contactMessage(false, "mentor"))
		if err == nil || errors.Is(err, domain.ErrUpstreamUnavailable) {
			t.Fatalf("err = %v, want the profile lookup error", err)
		}
		if all := f.waitAll(t); len(all) != 0 {
			t.Fatalf("sent = %+v, want nothing", all)
		}
	})
	t.Run("mentee has no email", func(t *testing.T) {
		f := contactFixture()
		f.users.users["mentee"].Email = nil
		_, err := f.n.SendMenteeContactMessage(context.Background(), contactMessage(true, "mentor"))
		if err == nil || errors.Is(err, domain.ErrUpstreamUnavailable) {
			t.Fatalf("err = %v, want a build error", err)
		}
		if all := f.waitAll(t); len(all) != 0 {
			t.Fatalf("sent = %+v, want nothing", all)
		}
	})
}

func TestSendMenteeContactMessage_SuppressedRecipients(t *testing.T) {
	f := contactFixture()
	f.n.allowedRecipients = recipientSet([]string{"admin1@linuxfoundation.org"})

	if _, err := f.n.SendMenteeContactMessage(context.Background(), contactMessage(true, "mentor")); err != nil {
		t.Fatalf("SendMenteeContactMessage: %v", err)
	}
	got := f.wait(t)
	if !slices.EqualFunc(got, []Message{{To: "admin1@linuxfoundation.org"}}, func(a, b Message) bool { return a.To == b.To }) {
		t.Fatalf("sent = %+v, want only the allowed recipient", got)
	}
}
