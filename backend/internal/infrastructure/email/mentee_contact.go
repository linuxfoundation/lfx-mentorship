// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package email

import (
	"context"
	"fmt"
	"strings"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

// SendMenteeContactMessage emails the mentee's message to each chosen mentor and, when asked, every
// approved Program Admin. It resolves the recipients and renders the emails before returning, so a
// lookup failure, or nobody with an email address, is reported to the caller. A recipient with no
// email address is skipped. The emails and their copies for the copy inbox then go in the
// background, like every other notification: the shared send rate paces them, so waiting for a
// dozen recipients would outlast the request, and a send failure is only logged. It returns how many
// recipients it addressed.
func (n *Notifier) SendMenteeContactMessage(ctx context.Context, contact models.MenteeContactMessage) (int, error) {
	ctx, span := notifierTracer.Start(ctx, "email.build "+templateMenteeContactMessage)
	defer span.End()

	lookupCtx, cancel := context.WithTimeout(ctx, n.lookupTimeout)
	msgs, err := n.menteeContactMessages(lookupCtx, contact)
	cancel()
	if err != nil {
		span.RecordError(err)
		return 0, fmt.Errorf("build mentee contact message: %w", err)
	}
	if len(msgs) == 0 {
		return 0, fmt.Errorf("%w: no recipient has an email address", domain.ErrUpstreamUnavailable)
	}
	n.dispatch(ctx, templateMenteeContactMessage, func(context.Context) ([]Message, error) {
		return msgs, nil
	})
	return len(msgs), nil
}

// Role labels for the recipients each contact message lists.
const (
	contactRoleMentor       = "Mentor"
	contactRoleProgramAdmin = "Program Admin"
)

// contactAddressee is one recipient of a contact message and how the others see them listed.
type contactAddressee struct {
	recipientUser
	label string
}

// menteeContactMessages renders one message per distinct recipient address: the chosen mentors, then
// the program's approved Program Admins when asked. Each names the mentee, with their address to
// reply to, and everyone else the message went to, by name and role.
func (n *Notifier) menteeContactMessages(ctx context.Context, contact models.MenteeContactMessage) ([]Message, error) {
	app, term, program, err := n.applicationContext(ctx, contact.ApplicationID)
	if err != nil {
		return nil, err
	}
	mentee, menteeEmail, err := n.recipient(ctx, app.UserID)
	if err != nil {
		return nil, err
	}

	var addressees []contactAddressee
	seen := make(map[string]bool)
	add := func(userID, fallbackName, role string) error {
		r, ok, err := n.contactRecipient(ctx, userID)
		if err != nil || !ok {
			return err
		}
		addr := strings.ToLower(r.email)
		if seen[addr] {
			return nil
		}
		seen[addr] = true
		label := role
		if name := cleanName(fullName(r.user, fallbackName)); name != "" {
			label = name + " (" + role + ")"
		}
		addressees = append(addressees, contactAddressee{recipientUser: r, label: label})
		return nil
	}
	for _, mentor := range contact.Mentors {
		if err := add(mentor.UserID, mentor.Name, contactRoleMentor); err != nil {
			return nil, err
		}
	}
	if contact.ProgramAdmin {
		members, err := n.activeMembers(ctx, program.ID, models.MemberTypeProgramAdmin)
		if err != nil {
			return nil, fmt.Errorf("list program admins: %w", err)
		}
		for _, m := range members {
			if err := add(m.UserID, "", contactRoleProgramAdmin); err != nil {
				return nil, err
			}
		}
	}

	menteeName := fullName(mentee, menteeFallback)
	subject := "Message from " + subjectName(menteeName) + " about the " + subjectName(program.Name) + " mentorship program"
	data := templateData{
		MenteeName:        menteeName,
		MenteeEmail:       menteeEmail,
		ProgramName:       program.Name,
		TermName:          term.Name,
		ApplicationStatus: app.Status.Label(),
		Message:           contact.Message,
		ReplyURL:          "mailto:" + menteeEmail,
	}
	msgs := make([]Message, 0, len(addressees))
	for i, r := range addressees {
		others := make([]string, 0, len(addressees)-1)
		for j, o := range addressees {
			if j != i {
				others = append(others, o.label)
			}
		}
		data.RecipientName = firstName(r.user)
		data.AlsoSentTo = strings.Join(others, ", ")
		msg, err := render(templateMenteeContactMessage, r.email, subject, data)
		if err != nil {
			return nil, err
		}
		msgs = append(msgs, msg)
	}
	return msgs, nil
}

// contactRecipient resolves one recipient of a contact message. Unlike the best-effort notifications,
// a failed lookup (the account or its profile fallback) fails the message, so a chosen mentor or admin
// is never dropped silently; only a user found with no email address is skipped (ok is false). The
// error drops any not-found sentinel, so a recipient whose record is gone is a 500, not the caller's
// 404.
func (n *Notifier) contactRecipient(ctx context.Context, userID string) (recipientUser, bool, error) {
	user, err := n.resolveUser(ctx, userID, true)
	if err != nil {
		return recipientUser{}, false, fmt.Errorf("resolve contact recipient %s: %v", userID, err)
	}
	to := strings.TrimSpace(deref(user.Email))
	if to == "" {
		n.logger.WarnContext(ctx, "skipping contact message recipient with no email address", "notification", templateMenteeContactMessage, "user_id", userID)
		return recipientUser{}, false, nil
	}
	return recipientUser{user: user, email: to}, true, nil
}
