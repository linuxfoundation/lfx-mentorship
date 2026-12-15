// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package models

// MaxContactMessageLength caps, in characters, the message a mentee sends their mentors or Program
// Admin.
const MaxContactMessageLength = 2000

// MaxContactMentors caps how many mentor member IDs one contact message may name. Programs have at
// most a dozen approved mentors; the cap only bounds a malformed request.
const MaxContactMentors = 50

// ContactProgramAdminLabel names the Program Admin recipient in the email. The admin's own name is
// never shown to the mentee, so the label stands in for it.
const ContactProgramAdminLabel = "Program Admin"

// ApplicationMentorContact is an approved mentor of the program that a mentee may message. It carries
// no email address; UserID stays on the server to address the email.
type ApplicationMentorContact struct {
	MemberID string `json:"member_id"`
	Name     string `json:"name"`
	UserID   string `json:"-"`
}

// ApplicationContacts is who an accepted or graduated mentee may message about their application:
// the program's approved mentors, and whether it has an approved Program Admin. The admin is not
// named.
type ApplicationContacts struct {
	Mentors         []ApplicationMentorContact `json:"mentors"`
	HasProgramAdmin bool                       `json:"has_program_admin"`
}

// ApplicationContactInput is the body of a mentee's contact message: the mentors chosen by member
// ID, whether to include the Program Admin, and the plain-text message.
type ApplicationContactInput struct {
	MentorMemberIDs []string `json:"mentor_member_ids"`
	ProgramAdmin    bool     `json:"program_admin"`
	Message         string   `json:"message"`
}

// MenteeContactMessage is a validated contact message, as the notifier sends it.
type MenteeContactMessage struct {
	ApplicationID string
	Mentors       []ApplicationMentorContact
	ProgramAdmin  bool
	Message       string
}
