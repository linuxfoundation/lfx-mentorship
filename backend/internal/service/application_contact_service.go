// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package service

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"go.opentelemetry.io/otel/attribute"
)

// contactMentorPageSize is the largest page the mentor management listing serves.
const contactMentorPageSize = 50

// contactMessageCooldown is how long after one contact message another is refused for the same
// application, so one mentee cannot flood their mentors, the Program Admin, the staff copy inbox or
// the shared send rate. A failed send does not count.
const contactMessageCooldown = 2 * time.Minute

// ListContacts returns who the caller may message about their own accepted or graduated mentee
// application: the program's approved mentors and whether it has an approved Program Admin. It
// never returns an email address or the admin's name. Any other application is reported as not
// found, so IDs cannot be probed.
func (s *ApplicationService) ListContacts(ctx context.Context, id, actorID string) (*models.ApplicationContacts, error) {
	ctx, span := applicationSvcTracer.Start(ctx, "ApplicationService.ListContacts")
	defer span.End()
	span.SetAttributes(attribute.String("application.id", id))

	_, term, err := s.contactableApplication(ctx, id, actorID)
	if err != nil {
		span.RecordError(err)
		return nil, err
	}
	mentors, err := s.approvedMentorContacts(ctx, term.ProgramID)
	if err != nil {
		span.RecordError(err)
		return nil, err
	}
	hasAdmin, err := s.hasApprovedProgramAdmin(ctx, term.ProgramID)
	if err != nil {
		span.RecordError(err)
		return nil, err
	}
	return &models.ApplicationContacts{Mentors: mentors, HasProgramAdmin: hasAdmin}, nil
}

// SendContactMessage emails the caller's message to the chosen approved mentors of the program and,
// when asked, its approved Program Admin. The caller must own the accepted or graduated mentee
// application, as for ListContacts. Every mentor ID must name an approved mentor of the program;
// the client never sends an email address. A message within contactMessageCooldown of the last one
// for the application is refused with ErrTooManyRequests. The message is neither stored nor logged.
func (s *ApplicationService) SendContactMessage(ctx context.Context, id, actorID string, input models.ApplicationContactInput) error {
	ctx, span := applicationSvcTracer.Start(ctx, "ApplicationService.SendContactMessage")
	defer span.End()
	span.SetAttributes(attribute.String("application.id", id))

	message, mentorIDs, err := validateContactInput(input)
	if err != nil {
		return err
	}
	app, term, err := s.contactableApplication(ctx, id, actorID)
	if err != nil {
		span.RecordError(err)
		return err
	}
	mentors, err := s.chosenMentors(ctx, term.ProgramID, mentorIDs)
	if err != nil {
		span.RecordError(err)
		return err
	}
	if input.ProgramAdmin {
		hasAdmin, err := s.hasApprovedProgramAdmin(ctx, term.ProgramID)
		if err != nil {
			span.RecordError(err)
			return err
		}
		if !hasAdmin {
			return fmt.Errorf("%w: the program has no Program Admin to contact", domain.ErrInvalidInput)
		}
	}
	claimed, err := s.repo.ClaimContactMessageSend(ctx, app.ID, contactMessageCooldown)
	if err != nil {
		span.RecordError(err)
		return err
	}
	if !claimed {
		return fmt.Errorf("%w: a message was sent for this application in the last %d minutes; try again later",
			domain.ErrTooManyRequests, int(contactMessageCooldown.Minutes()))
	}
	sent, err := s.notifier.SendMenteeContactMessage(ctx, models.MenteeContactMessage{
		ApplicationID: app.ID,
		Mentors:       mentors,
		ProgramAdmin:  input.ProgramAdmin,
		Message:       message,
	})
	if err != nil {
		span.RecordError(err)
		// A failed send must not hold the cooldown; the request may already be canceled.
		if releaseErr := s.repo.ReleaseContactMessageSend(context.WithoutCancel(ctx), app.ID); releaseErr != nil {
			span.RecordError(releaseErr)
		}
		return fmt.Errorf("send contact message: %w", err)
	}
	slog.InfoContext(ctx, "mentee contact message sent",
		"user_id", actorID, "application_id", app.ID, "program_id", term.ProgramID, "recipient_count", sent)
	return nil
}

// validateContactInput returns the trimmed message and the distinct mentor member IDs, refusing a
// blank or too-long message, too many mentors, or no recipient at all.
func validateContactInput(input models.ApplicationContactInput) (string, []string, error) {
	message := strings.TrimSpace(input.Message)
	if message == "" {
		return "", nil, fmt.Errorf("%w: message is required", domain.ErrInvalidInput)
	}
	if utf8.RuneCountInString(message) > models.MaxContactMessageLength {
		return "", nil, fmt.Errorf("%w: message must be at most %d characters", domain.ErrInvalidInput, models.MaxContactMessageLength)
	}
	seen := make(map[string]bool, len(input.MentorMemberIDs))
	var ids []string
	for _, raw := range input.MentorMemberIDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) > models.MaxContactMentors {
		return "", nil, fmt.Errorf("%w: at most %d mentors may be contacted", domain.ErrInvalidInput, models.MaxContactMentors)
	}
	if len(ids) == 0 && !input.ProgramAdmin {
		return "", nil, fmt.Errorf("%w: choose at least one recipient", domain.ErrInvalidInput)
	}
	return message, ids, nil
}

// contactableApplication returns the caller's own mentee application and its term, refusing any
// application that is not accepted or graduated.
func (s *ApplicationService) contactableApplication(ctx context.Context, id, actorID string) (*models.Application, *models.ProgramTerm, error) {
	if actorID == "" {
		return nil, nil, fmt.Errorf("%w: actor identity is required", domain.ErrForbidden)
	}
	app, err := s.GetByID(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if app.UserID != actorID || app.Role != models.ApplicationRoleMentee {
		return nil, nil, fmt.Errorf("%w: not the caller's mentee application", domain.ErrApplicationNotFound)
	}
	if app.Status != models.ApplicationStatusAccepted && app.Status != models.ApplicationStatusGraduated {
		return nil, nil, fmt.Errorf("%w: a %s application cannot contact its mentors or Program Admin", domain.ErrInvalidStateTransition, app.Status)
	}
	term, err := s.termRepo.GetByID(ctx, app.ProgramTermID)
	if err != nil {
		return nil, nil, fmt.Errorf("get program term: %w", err)
	}
	return app, term, nil
}

// approvedMentorContacts lists the program's approved mentors with an LF account, by name, or LF
// username when unnamed.
func (s *ApplicationService) approvedMentorContacts(ctx context.Context, programID string) ([]models.ApplicationMentorContact, error) {
	contacts := []models.ApplicationMentorContact{}
	for offset := 0; ; {
		page, meta, err := s.memberRepo.ListMentorManagement(ctx, programID, models.ProgramMemberFilter{
			Limit:  contactMentorPageSize,
			Offset: offset,
			Status: string(models.ProgramMemberStatusApproved),
		})
		if err != nil {
			return nil, fmt.Errorf("list program mentors: %w", err)
		}
		for _, row := range page {
			if row.UserID == "" {
				continue
			}
			name := ""
			if row.Name != nil {
				name = strings.TrimSpace(*row.Name)
			}
			if name == "" && row.Username != nil {
				name = strings.TrimSpace(*row.Username)
			}
			contacts = append(contacts, models.ApplicationMentorContact{MemberID: row.ID, Name: name, UserID: row.UserID})
		}
		offset += len(page)
		if len(page) == 0 || meta == nil || offset >= meta.Total {
			return contacts, nil
		}
	}
}

// chosenMentors resolves each member ID to an approved mentor of the program, refusing any other ID.
func (s *ApplicationService) chosenMentors(ctx context.Context, programID string, ids []string) ([]models.ApplicationMentorContact, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	approved, err := s.approvedMentorContacts(ctx, programID)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]models.ApplicationMentorContact, len(approved))
	for _, m := range approved {
		byID[m.MemberID] = m
	}
	chosen := make([]models.ApplicationMentorContact, 0, len(ids))
	for _, id := range ids {
		m, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("%w: %s is not an approved mentor of the program", domain.ErrInvalidInput, id)
		}
		chosen = append(chosen, m)
	}
	return chosen, nil
}

// hasApprovedProgramAdmin reports whether the program has at least one approved Program Admin.
func (s *ApplicationService) hasApprovedProgramAdmin(ctx context.Context, programID string) (bool, error) {
	page, meta, err := s.memberRepo.ListByProgram(ctx, programID, models.ProgramMemberFilter{
		Limit:      1,
		MemberType: string(models.MemberTypeProgramAdmin),
		Status:     string(models.ProgramMemberStatusApproved),
	})
	if err != nil {
		return false, fmt.Errorf("list program admins: %w", err)
	}
	if meta != nil {
		return meta.Total > 0, nil
	}
	return len(page) > 0, nil
}
