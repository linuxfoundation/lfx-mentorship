// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package email

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		"Kernel <Dev>":              "Kernel <Dev>",
		"J.R. O'Neil":               "J.R. O'Neil",
		"Go v1.26":                  "Go v1.26",
		"Node.js":                   "Node.\u200bjs",
		"https://evil.test/login":   "evil.\u200btest/login",
		"HTTP://www.evil.co.uk":     "www.\u200bevil.\u200bco.\u200buk",
		"hthttps://tps://evil.test": "evil.\u200btest",
		"Ada\r\nBcc:\tx":            "Ada Bcc: x",
		"":                          "",
		"https:https:////1.2.3.4/x": "https: //1.\u200b2.\u200b3.\u200b4/x",
		"http://192.168.10.1/login": "192.\u200b168.\u200b10.\u200b1/login",
		"evil。test":                 "evil。\u200btest",
		"evil．test":                 "evil．\u200btest",
		"evil｡test":                 "evil｡\u200btest",
		"1。2。3。4":                   "1。\u200b2。\u200b3。\u200b4",
		"evil.भारत":                 "evil.\u200bभारत",
		"Ada\u202Eevil":             "Ada evil",
	} {
		if got := cleanName(in); got != want {
			t.Errorf("cleanName(%q) = %q, want %q", in, got, want)
		}
	}

	atCap := strings.Repeat("é", maxEmailNameLength)
	if got := cleanName(atCap); got != atCap {
		t.Errorf("a name at the cap was changed to %q", got)
	}
	if got := cleanName(atCap + "é"); utf8.RuneCountInString(got) != maxEmailNameLength || !strings.HasSuffix(got, "é…") {
		t.Errorf("a name over the cap became %d characters: %q", utf8.RuneCountInString(got), got)
	}
}

// Names stored before the service rejected URLs must still not reach an inbox as links.
func TestNotify_StoredNamesAreNotLinks(t *testing.T) {
	f := newFixture()
	f.program.Name = "Re-verify at https://program.evil.test\r\n" + strings.Repeat("x", 300)
	f.users.users["mentor"].Name = strPtr("Click https://user.evil.test")
	f.users.users["admin1"].Name = strPtr("https://admin.evil.test")
	f.members.members = []*models.ProgramMember{{UserID: "admin1"}}

	f.n.NotifyProgramSubmitted(context.Background(), "p1", "mentor")
	f.n.NotifyAdminMentorAccepted(context.Background(), "p1", "mentor")
	f.n.NotifyMenteeAccepted(context.Background(), "a1", "")

	sent := f.wait(t)
	if len(sent) != 6 {
		t.Fatalf("sent %d messages, want 6", len(sent))
	}
	for _, msg := range sent {
		if strings.ContainsAny(msg.Subject, "\r\n") || utf8.RuneCountInString(msg.Subject) > maxSubjectLength {
			t.Errorf("subject to %s is not one bounded line: %q", msg.To, msg.Subject)
		}
		for part, body := range map[string]string{"subject": msg.Subject, "text": msg.Text, "html": msg.HTML} {
			if strings.Contains(body, "evil.test") || strings.Contains(body, "https://program") || strings.Contains(body, "https://user") || strings.Contains(body, "https://admin") {
				t.Errorf("%s to %s carries a name as a link:\n%s", part, msg.To, body)
			}
		}
	}
	mustContain(t, "review text", byRecipient(sent)[testReviewInbox].Text, "by Click user."+linkBreak+"evil."+linkBreak+"test (mentor@linuxfoundation.org)")
}

// A long program name must not push the outcome out of the subject, in the email or in its copy.
func TestNotify_LongProgramNameKeepsOutcomeInSubject(t *testing.T) {
	for outcome, notify := range map[string]func(*Notifier){
		" was approved": func(n *Notifier) { n.NotifyMentorApproved(context.Background(), "p1", "mentor") },
		" was declined": func(n *Notifier) { n.NotifyMentorDeclined(context.Background(), "p1", "mentor") },
	} {
		f := newFixture()
		f.program.Name = strings.Repeat("x", maxEmailNameLength)

		notify(f.n)

		originals, copies := copiesByOriginal(t, f.waitAll(t))
		want := "Your mentor request for " + strings.Repeat("x", maxSubjectNameLength-1) + "…" + outcome
		if got := originals["mentor@linuxfoundation.org"].Subject; got != want {
			t.Errorf("subject = %q, want %q", got, want)
		}
		if got := copies["mentor@linuxfoundation.org"].Subject; got != want {
			t.Errorf("copy subject = %q, want %q", got, want)
		}
	}
}

func TestNotify_LongNamesKeepWholeAdminSubject(t *testing.T) {
	name := strings.Repeat("x", maxSubjectNameLength-1) + "…"
	for want, notify := range map[string]func(*Notifier){
		name + " accepted your invitation to become a mentor for the " + name + " mentorship project.": func(n *Notifier) {
			n.NotifyAdminMentorAccepted(context.Background(), "p1", "mentor")
		},
		"A new mentee submitted application to join " + name + " mentorship program.": func(n *Notifier) {
			n.NotifyAdminTasksSubmitted(context.Background(), "a1")
		},
		"A mentee application to " + name + " mentorship was withdrawn.": func(n *Notifier) {
			n.NotifyMenteeWithdrawn(context.Background(), "a1")
		},
	} {
		f := newFixture()
		f.program.Name = strings.Repeat("x", maxEmailNameLength)
		f.users.users["mentor"].Name = strPtr(strings.Repeat("x", maxEmailNameLength))
		f.members.members = []*models.ProgramMember{{UserID: "admin1"}}

		notify(f.n)

		if got := byRecipient(f.wait(t))["admin1@linuxfoundation.org"].Subject; got != want {
			t.Errorf("subject = %q, want %q", got, want)
		}
	}
}

func TestCopies_CapsSubjectWithPrefix(t *testing.T) {
	n := &Notifier{copyInbox: testCopyInbox}

	got := n.copies([]Message{{To: "mentor@linuxfoundation.org", Subject: strings.Repeat("x", maxSubjectLength)}})

	if len(got) != 1 || utf8.RuneCountInString(got[0].Subject) != maxSubjectLength {
		t.Fatalf("copies = %+v, want one with a subject of %d characters", got, maxSubjectLength)
	}
	mustContain(t, "copy subject", got[0].Subject, "[Sent to mentor@linuxfoundation.org] xxx")
}

// A stored name that cleans to nothing must not leave a blank where a fallback exists.
func TestNames_FallBackWhenCleanedToNothing(t *testing.T) {
	blank := strPtr("https://")
	user := &models.User{Name: blank, GivenName: strPtr("Ada"), FamilyName: strPtr("Lovelace")}
	if got := fullName(user, "ada-lfid"); got != "Ada Lovelace" {
		t.Errorf("fullName = %q, want the given and family names", got)
	}
	user = &models.User{Name: blank, GivenName: blank}
	if got := fullName(user, "ada-lfid"); got != "ada-lfid" {
		t.Errorf("fullName = %q, want the fallback", got)
	}
	if got := firstName(user); got != greetingFallback {
		t.Errorf("firstName = %q, want %q", got, greetingFallback)
	}
}

// Reviewers must still see who submitted a program, and their address, when the name cleans to nothing.
func TestNotifyProgramSubmitted_BlankSubmitterNameKeepsEmail(t *testing.T) {
	f := newFixture()
	f.users.users["mentor"] = &models.User{
		ID: "mentor", LFID: strPtr("momentor"), Name: strPtr("https://"), Email: strPtr("mentor@linuxfoundation.org"),
	}

	f.n.NotifyProgramSubmitted(context.Background(), "p1", "mentor")

	mustContain(t, "review text", byRecipient(f.wait(t))[testReviewInbox].Text, "by momentor (mentor@linuxfoundation.org)")
}

func TestWithCleanNames_CleansEveryName(t *testing.T) {
	const name, want = "a.test", "a." + linkBreak + "test"
	got := templateData{
		RecipientName: name, ProgramName: name, TermName: name, MenteeName: name, MentorName: name,
		InviterName: name, SubmitterName: name, AlsoSentTo: name,
	}.withCleanNames()

	for field, value := range map[string]string{
		"RecipientName": got.RecipientName, "ProgramName": got.ProgramName, "TermName": got.TermName,
		"MenteeName": got.MenteeName, "MentorName": got.MentorName, "InviterName": got.InviterName,
		"SubmitterName": got.SubmitterName, "AlsoSentTo": got.AlsoSentTo,
	} {
		if value != want {
			t.Errorf("%s = %q, want %q", field, value, want)
		}
	}
}

func TestWithCleanNames_LeavesCallerDataUnchanged(t *testing.T) {
	data := templateData{MentorNames: []string{"a.test"}, ProgramAdmins: []adminContact{{Name: "b.test", Email: "b@example.org"}}}

	got := data.withCleanNames()

	if data.MentorNames[0] != "a.test" || data.ProgramAdmins[0].Name != "b.test" {
		t.Errorf("caller's data changed: %+v", data)
	}
	if got.MentorNames[0] != "a."+linkBreak+"test" || got.ProgramAdmins[0] != (adminContact{Name: "b." + linkBreak + "test", Email: "b@example.org"}) {
		t.Errorf("cleaned = %+v", got)
	}
}
