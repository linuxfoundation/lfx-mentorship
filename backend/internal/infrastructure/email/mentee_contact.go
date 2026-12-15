// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package email

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

// SendMenteeContactMessage emails the mentee's message to each chosen mentor and, when asked, every
// approved Program Admin, waiting for the sends so the mentee learns whether it went out. A recipient
// with no email address is skipped. It returns how many recipients it addressed, and an error only
// when none of their emails was sent; a partial failure is only logged. The copies for the copy
// inbox go in the background, as for every notification.
func (n *Notifier) SendMenteeContactMessage(ctx context.Context, contact models.MenteeContactMessage) (int, error) {
	ctx, span := notifierTracer.Start(ctx, "email.send "+templateMenteeContactMessage)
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
	if n.copyInbox != "" {
		// One dispatch per copy: dispatch keeps one message per address, and every copy goes to the
		// copy inbox.
		for _, c := range n.copies(msgs) {
			n.dispatch(ctx, templateMenteeContactMessage, func(context.Context) ([]Message, error) {
				return []Message{c}, nil
			})
		}
	}

	var (
		mu     sync.Mutex
		failed int
		sends  sync.WaitGroup
		slots  = make(chan struct{}, sendConcurrency)
	)
	for _, msg := range msgs {
		if !n.recipientAllowed(strings.ToLower(msg.To)) {
			n.logger.InfoContext(ctx, "email notification suppressed", "notification", templateMenteeContactMessage)
			continue
		}
		slots <- struct{}{}
		sends.Add(1)
		go func() {
			defer sends.Done()
			defer func() { <-slots }()
			fail := func() {
				mu.Lock()
				failed++
				mu.Unlock()
			}
			// Chi's recoverer does not cover this goroutine; a panic here would take down the API.
			defer func() {
				if r := recover(); r != nil {
					n.logger.ErrorContext(ctx, "email notification panicked", "notification", templateMenteeContactMessage, "panic", r)
					fail()
				}
			}()
			receipt, err := n.send(ctx, msg)
			if err != nil {
				span.RecordError(err)
				n.logger.ErrorContext(ctx, "email notification not sent", "notification", templateMenteeContactMessage, "error", err)
				fail()
				return
			}
			n.logger.InfoContext(ctx, "email notification sent", "notification", templateMenteeContactMessage, "email_id", receipt.EmailID)
		}()
	}
	sends.Wait()
	if failed == len(msgs) {
		return 0, fmt.Errorf("%w: no contact message was sent", domain.ErrUpstreamUnavailable)
	}
	return len(msgs), nil
}

// menteeContactMessages renders one message per distinct recipient address: the chosen mentors, then
// the program's approved Program Admins when asked. Each names the mentee, with their address to
// reply to, and everyone the message went to.
func (n *Notifier) menteeContactMessages(ctx context.Context, contact models.MenteeContactMessage) ([]Message, error) {
	app, term, program, err := n.applicationContext(ctx, contact.ApplicationID)
	if err != nil {
		return nil, err
	}
	mentee, menteeEmail, err := n.recipient(ctx, app.UserID)
	if err != nil {
		return nil, err
	}

	var recipients []recipientUser
	sentTo := make([]string, 0, len(contact.Mentors)+1)
	for _, mentor := range contact.Mentors {
		user, to, err := n.recipient(ctx, mentor.UserID)
		if err != nil {
			n.logger.WarnContext(ctx, "skipping mentor email", "notification", templateMenteeContactMessage, "user_id", mentor.UserID, "error", err)
			continue
		}
		recipients = append(recipients, recipientUser{user: user, email: to})
		sentTo = append(sentTo, fullName(user, mentor.Name))
	}
	if contact.ProgramAdmin {
		admins, err := n.activeAdmins(ctx, program.ID, templateMenteeContactMessage)
		if err != nil {
			return nil, err
		}
		recipients = append(recipients, admins...)
		if len(admins) > 0 {
			sentTo = append(sentTo, models.ContactProgramAdminLabel)
		}
	}

	menteeName := fullName(mentee, menteeFallback)
	subject := "Message from " + menteeName + " about the " + program.Name + " mentorship program"
	data := templateData{
		MenteeName:        menteeName,
		MenteeEmail:       menteeEmail,
		ProgramName:       program.Name,
		TermName:          term.Name,
		ApplicationStatus: app.Status.Label(),
		SentTo:            strings.Join(sentTo, ", "),
		Message:           contact.Message,
		ReplyURL:          "mailto:" + menteeEmail,
	}
	seen := make(map[string]bool, len(recipients))
	msgs := make([]Message, 0, len(recipients))
	for _, r := range recipients {
		addr := strings.ToLower(r.email)
		if seen[addr] {
			continue
		}
		seen[addr] = true
		data.RecipientName = firstName(r.user)
		msg, err := render(templateMenteeContactMessage, r.email, subject, data)
		if err != nil {
			return nil, err
		}
		msgs = append(msgs, msg)
	}
	return msgs, nil
}
