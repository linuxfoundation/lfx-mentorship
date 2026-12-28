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
	// maxSubjectNameLength caps a name inside a subject, in characters. Two names at the cap fit in
	// maxSubjectLength with the longest wording, so an ending such as "was approved" is never cut off.
	maxSubjectNameLength = 80
	// maxSubjectLength caps a whole subject, in characters, with the prefix on a copy included.
	maxSubjectLength = 255
)

// linkBreak is a zero-width space. After a domain's dot it stops mail clients from turning the
// domain into a link, and leaves the name looking the same.
const linkBreak = "\u200b"

var (
	urlSchemePattern = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://`)
	// dotPattern matches a dot and the three characters browsers also read as one in a host.
	dotPattern = regexp.MustCompile(`[.。．｡]`)
	// The second character may be a combining mark, as in the domain .भारत.
	domainDotPattern = regexp.MustCompile(`([.。．｡])(\pL[\pL\pM])`)
	ipv4Pattern      = regexp.MustCompile(`\d{1,3}(?:[.。．｡]\d{1,3}){3}`)
)

// unlink makes user-written text safe to mail from the platform's own address: it turns control
// characters into spaces, drops URL schemes, and breaks domains and IPv4 addresses so mail clients
// do not link them.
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
	s = domainDotPattern.ReplaceAllString(s, "${1}"+linkBreak+"${2}")
	s = ipv4Pattern.ReplaceAllStringFunc(s, func(ip string) string {
		return dotPattern.ReplaceAllString(ip, "${0}"+linkBreak)
	})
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

// subjectName cleans a name for use inside a subject.
func subjectName(name string) string {
	return truncate(unlink(name), maxSubjectNameLength)
}

// withCleanNames returns d with every program, term, and person name cleaned. The slices are copied
// because the caller renders the same data for several recipients.
func (d templateData) withCleanNames() templateData {
	for _, name := range []*string{&d.RecipientName, &d.ProgramName, &d.TermName, &d.MenteeName, &d.MentorName, &d.InviterName, &d.SubmitterName} {
		*name = cleanName(*name)
	}
	d.AlsoSentTo = unlink(d.AlsoSentTo) // a list whose names were capped one by one, so it has no cap of its own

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
