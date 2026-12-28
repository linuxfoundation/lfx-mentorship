// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package email

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
)

const (
	// maxEmailNameLength caps a program's or person's name in an email, in characters. It matches
	// the cap on stored names, so it mostly shortens names stored before that cap.
	maxEmailNameLength = 255
	// maxSubjectLength caps a subject, in characters; one that holds two long names passes it.
	maxSubjectLength = 255
)

// linkBreak is a zero-width space. After a domain's dot it stops mail clients from turning the
// domain into a link, and leaves the name looking the same.
const linkBreak = "\u200b"

var (
	urlSchemePattern = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://`)
	// The second character may be a combining mark, as in the domain .भारत.
	domainDotPattern = regexp.MustCompile(`\.(\pL[\pL\pM])`)
)

// unlink makes user-written text safe to mail from the platform's own address: it turns control
// characters into spaces, drops URL schemes, and breaks domains so mail clients do not link them.
// The service layer rejects new names with a URL, but not bare domains, and older rows may hold either.
func unlink(s string) string {
	s = strings.Map(func(r rune) rune {
		if domain.IsNameControl(r) {
			return ' '
		}
		return r
	}, s)
	// A space, so the text on either side cannot join into another scheme.
	s = urlSchemePattern.ReplaceAllString(s, " ")
	s = domainDotPattern.ReplaceAllString(s, "."+linkBreak+"$1")
	return strings.Join(strings.Fields(s), " ")
}

// truncate shortens s to limit characters, ending it with an ellipsis when it was longer.
func truncate(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit-1]) + "…"
}

func cleanName(name string) string {
	return truncate(unlink(name), maxEmailNameLength)
}

// withCleanNames returns d with every program, term, and person name cleaned. The slices are copied
// because the caller renders the same data for several recipients.
func (d templateData) withCleanNames() templateData {
	for _, name := range []*string{&d.RecipientName, &d.ProgramName, &d.TermName, &d.MenteeName, &d.MentorName, &d.InviterName, &d.SubmitterName} {
		*name = cleanName(*name)
	}
	d.AlsoSentTo = unlink(d.AlsoSentTo) // a list of names, so the cap on one does not apply

	mentors := make([]string, len(d.MentorNames))
	for i, name := range d.MentorNames {
		mentors[i] = cleanName(name)
	}
	d.MentorNames = mentors

	admins := make([]adminContact, len(d.ProgramAdmins))
	for i, admin := range d.ProgramAdmins {
		admins[i] = adminContact{Name: cleanName(admin.Name), Email: admin.Email}
	}
	d.ProgramAdmins = admins
	return d
}
