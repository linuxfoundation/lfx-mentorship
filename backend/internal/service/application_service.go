// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/auth"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
)

var applicationSvcTracer = otel.Tracer("applications-service")

// ApplicationService orchestrates application reads and writes.
type ApplicationService struct {
	repo        domain.ApplicationRepository
	taskRepo    domain.TaskRepository
	termRepo    domain.ProgramTermRepository
	programRepo domain.ProgramRepository
	memberRepo  domain.ProgramMemberRepository
	profileRepo domain.UserProfileRepository
	notifier    domain.Notifier
	access      domain.AccessWaiter
}

// prerequisiteFromTemplate returns the template as applications clone it.
func prerequisiteFromTemplate(t models.TaskTemplate) models.PrerequisiteTemplate {
	var description *string
	if t.Description != nil && strings.TrimSpace(*t.Description) != "" {
		trimmed := strings.TrimSpace(*t.Description)
		description = &trimmed
	}
	return models.PrerequisiteTemplate{
		Name:        strings.TrimSpace(t.Name),
		Description: description,
		SubmitFile:  cloneSubmitFile(t.SubmitFile),
		DueDate:     cloneDueDate(t.DueDate),
		Custom:      bool(t.Custom),
	}
}

// cloneSubmitFile keeps a template's submitFile only when it is "required". Templates saved before
// the migration and update normalized them may hold "" or another value, cloned as no upload.
func cloneSubmitFile(value *string) *string {
	if value == nil || *value != taskSubmitFileRequired {
		return nil
	}
	return value
}

// cloneDueDate keeps a template's due date only when it is a YYYY-MM-DD date, as
// tasks_due_date_check requires; anything else is cloned as no due date, as the migration does.
func cloneDueDate(value *string) *string {
	if value == nil || validateDueDate(value) != nil {
		return nil
	}
	return value
}

// NewApplicationService returns an ApplicationService.
func NewApplicationService(
	repo domain.ApplicationRepository,
	taskRepo domain.TaskRepository,
	termRepo domain.ProgramTermRepository,
	programRepo domain.ProgramRepository,
	memberRepo domain.ProgramMemberRepository,
	profileRepo domain.UserProfileRepository,
	notifier domain.Notifier,
) *ApplicationService {
	return &ApplicationService{repo: repo, taskRepo: taskRepo, termRepo: termRepo, programRepo: programRepo, memberRepo: memberRepo, profileRepo: profileRepo, notifier: notifier}
}

// SetAccessWaiter makes Create respond only once the applicant can read the
// new application, or the waiter gives up.
func (s *ApplicationService) SetAccessWaiter(access domain.AccessWaiter) {
	s.access = access
}

func (s *ApplicationService) isActiveReviewer(ctx context.Context, programID, actorID string) (bool, error) {
	if auth.IsGatewayPrincipal(ctx) {
		return true, nil
	}
	_, err := s.memberRepo.FindActiveReviewerByProgramAndUser(ctx, programID, actorID)
	if err != nil {
		if errors.Is(err, domain.ErrProgramMemberNotFound) {
			return false, nil
		}
		return false, fmt.Errorf("find program member: %w", err)
	}
	return true, nil
}

// requireProgramAdmin refuses unless the actor is an active program admin of the term's program:
// the relation Heimdall checks on the status, delete, bulk-decline and assisted-withdrawal routes.
// A gateway principal has already passed that check, so it is not repeated.
func (s *ApplicationService) requireProgramAdmin(ctx context.Context, programTermID, actorID string) error {
	if auth.IsGatewayPrincipal(ctx) {
		return nil
	}
	if actorID == "" {
		return fmt.Errorf("%w: actor identity is required", domain.ErrForbidden)
	}
	term, err := s.termRepo.GetByID(ctx, programTermID)
	if err != nil {
		return fmt.Errorf("get program term for program admin check: %w", err)
	}
	if _, err := s.memberRepo.FindActiveProgramAdminByProgramAndUser(ctx, term.ProgramID, actorID); errors.Is(err, domain.ErrProgramMemberNotFound) {
		return fmt.Errorf("%w: actor must be an active program_admin", domain.ErrForbidden)
	} else if err != nil {
		return fmt.Errorf("verify program admin: %w", err)
	}
	return nil
}

// errMentorApplicationStatus refuses any status change of a mentor application. Mentors join and
// leave a program only through its members, so an application never grants or revokes a mentor's
// membership; the only mentor applications are records imported from legacy.
var errMentorApplicationStatus = fmt.Errorf("%w: a mentor application's status cannot change; mentors join and leave a program through its members", domain.ErrInvalidStateTransition)

// applicationTransitions maps current → allowed next statuses.
var applicationTransitions = map[models.ApplicationStatus][]models.ApplicationStatus{
	models.ApplicationStatusPending: {
		models.ApplicationStatusAccepted,
		models.ApplicationStatusDeclined,
		models.ApplicationStatusWithdrawn,
	},
	// "accepted" is the enrolled state: a mentee stays accepted for the whole
	// term and moves straight to "graduated" at the end. There is no separate
	// "active" applications.status — "active" survives only as a display label
	// (see models.MenteeStatus) and as a program_members.status value.
	// A Program Admin either graduates an accepted mentee or ends the mentorship without
	// graduating them, with a note giving the reason (see models.ApplicationStatus.EndsWithoutGraduating).
	// An accepted mentee cannot be withdrawn: admin_withdrawn takes that place.
	models.ApplicationStatusAccepted: {
		models.ApplicationStatusGraduated,
		models.ApplicationStatusDroppedOut,
		models.ApplicationStatusRemoved,
		models.ApplicationStatusAdminWithdrawn,
		models.ApplicationStatusDeclined,
	},
	// A program admin can walk back an end state: re-open a declined or withdrawn
	// application, or return an ended mentorship to accepted (see Update).
	models.ApplicationStatusDeclined:       {models.ApplicationStatusPending},
	models.ApplicationStatusWithdrawn:      {models.ApplicationStatusPending},
	models.ApplicationStatusGraduated:      {models.ApplicationStatusAccepted},
	models.ApplicationStatusDroppedOut:     {models.ApplicationStatusAccepted},
	models.ApplicationStatusRemoved:        {models.ApplicationStatusAccepted},
	models.ApplicationStatusAdminWithdrawn: {models.ApplicationStatusAccepted},
}

// statusNoteEntry formats a status-change note for the application's private note: the date, the
// new status and who set it, so the entries appended over time read as a history.
func statusNoteEntry(now time.Time, status models.ApplicationStatus, actor, note string) string {
	return fmt.Sprintf("[%s] %s by %s: %s", now.UTC().Format(time.DateOnly), status.Label(), actor, note)
}

// GetByID returns the application with the given ID.
func (s *ApplicationService) GetByID(ctx context.Context, id string) (*models.Application, error) {
	ctx, span := applicationSvcTracer.Start(ctx, "ApplicationService.GetByID")
	defer span.End()
	span.SetAttributes(attribute.String("application.id", id))

	a, err := s.repo.GetByID(ctx, id)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get application: %w", err)
	}
	return a, nil
}

// GetByIDForActor returns one application when the actor is the applicant or an active reviewer.
func (s *ApplicationService) GetByIDForActor(ctx context.Context, id, actorID string) (*models.Application, error) {
	if actorID == "" {
		return nil, fmt.Errorf("%w: actor identity is required", domain.ErrForbidden)
	}
	app, err := s.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if app.UserID == actorID {
		return app, nil
	}
	term, err := s.termRepo.GetByID(ctx, app.ProgramTermID)
	if err != nil {
		return nil, fmt.Errorf("get program term for application access check: %w", err)
	}
	allowed, err := s.isActiveReviewer(ctx, term.ProgramID, actorID)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, fmt.Errorf("%w: actor is not allowed to access this application", domain.ErrForbidden)
	}
	return app, nil
}

// GetMenteeDetails returns what the reviewers of a mentee application read about the applicant. A
// mentor application is reported as not found: the details are of a mentee profile.
func (s *ApplicationService) GetMenteeDetails(ctx context.Context, id, actorID string) (*models.MenteeDetails, error) {
	ctx, span := applicationSvcTracer.Start(ctx, "ApplicationService.GetMenteeDetails")
	defer span.End()
	span.SetAttributes(attribute.String("application.id", id))

	app, err := s.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if app.Role != models.ApplicationRoleMentee {
		return nil, domain.ErrApplicationNotFound
	}
	if err := s.requireReviewer(ctx, app, actorID); err != nil {
		return nil, err
	}
	details, err := s.repo.GetMenteeDetails(ctx, id)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get mentee details: %w", err)
	}
	return details, nil
}

// ListByProgramTerm returns paginated applications for a program term.
func (s *ApplicationService) ListByProgramTerm(ctx context.Context, programTermID string, filter models.ApplicationFilter) ([]*models.Application, *models.PaginationMeta, error) {
	ctx, span := applicationSvcTracer.Start(ctx, "ApplicationService.ListByProgramTerm")
	defer span.End()
	span.SetAttributes(attribute.String("term.id", programTermID))

	apps, meta, err := s.repo.ListByProgramTerm(ctx, programTermID, filter)
	if err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("list applications: %w", err)
	}
	return apps, meta, nil
}

func (s *ApplicationService) ListByProgram(ctx context.Context, programID string, filter models.ProgramApplicationFilter) ([]*models.ProgramApplicationRow, *models.PaginationMeta, error) {
	if filter.Type == "" {
		filter.Type = models.ProgramApplicationTypeAll
	}
	if !filter.Type.IsValid() {
		return nil, nil, fmt.Errorf("%w: type must be current, past, or all", domain.ErrInvalidInput)
	}
	if filter.Status != "" && !filter.Status.IsValid() {
		return nil, nil, fmt.Errorf("%w: status must be applied, tasks_submitted, or an application status", domain.ErrInvalidInput)
	}
	var err error
	if filter.Search, err = normalizeSearch(filter.Search); err != nil {
		return nil, nil, err
	}
	return s.repo.ListByProgram(ctx, programID, filter)
}

// ListByProgramTermForActor returns term applications constrained by actor privileges.
func (s *ApplicationService) ListByProgramTermForActor(ctx context.Context, programTermID string, filter models.ApplicationFilter, actorID string) ([]*models.Application, *models.PaginationMeta, error) {
	if actorID == "" {
		return nil, nil, fmt.Errorf("%w: actor identity is required", domain.ErrForbidden)
	}
	term, err := s.termRepo.GetByID(ctx, programTermID)
	if err != nil {
		return nil, nil, fmt.Errorf("get program term for application list access check: %w", err)
	}
	allowed, err := s.isActiveReviewer(ctx, term.ProgramID, actorID)
	if err != nil {
		return nil, nil, err
	}
	if !allowed {
		filter.UserID = actorID
	}
	return s.ListByProgramTerm(ctx, programTermID, filter)
}

// ListByUser returns paginated applications for a user.
func (s *ApplicationService) ListByUser(ctx context.Context, userID string, filter models.ApplicationFilter) ([]*models.Application, *models.PaginationMeta, error) {
	ctx, span := applicationSvcTracer.Start(ctx, "ApplicationService.ListByUser")
	defer span.End()
	span.SetAttributes(attribute.String("user.id", userID))

	apps, meta, err := s.repo.ListByUser(ctx, userID, filter)
	if err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("list user applications: %w", err)
	}
	return apps, meta, nil
}

// Create validates input and creates a mentee application, or a reapplication after a withdrawal.
// Mentors do not apply here: they request to join a program through its members (FR-023).
// Guards enforced:
//   - The term takes applications now (FR-016, ProgramTerm.AcceptsApplications).
//   - The applicant has a mentee profile, created only once the eligibility criteria are
//     confirmed (FR-025, FR-028).
//   - Reapplication only from withdrawn, never from declined, up to the withdrawal limit (FR-030).
//   - Under lock, in the repository: the program is published, and the applicant holds no
//     accepted or graduated mentee application, and has fewer than
//     MaxPendingMenteeApplications pending in open terms.
func (s *ApplicationService) Create(ctx context.Context, programTermID string, input models.ApplicationCreateInput) (*models.Application, error) {
	ctx, span := applicationSvcTracer.Start(ctx, "ApplicationService.Create")
	defer span.End()

	if input.UserID == "" {
		return nil, fmt.Errorf("%w: user_id is required", domain.ErrInvalidInput)
	}
	if input.Role == "" {
		input.Role = models.ApplicationRoleMentee
	}
	if input.Role != models.ApplicationRoleMentee {
		return nil, fmt.Errorf("%w: role must be mentee; mentors request to join a program through its members", domain.ErrInvalidInput)
	}
	if input.AttendanceType != nil && !input.AttendanceType.IsValid() {
		return nil, fmt.Errorf("%w: attendance_type must be full_time or part_time", domain.ErrInvalidInput)
	}
	input.Status = models.ApplicationStatusPending // applications always start as pending

	// Application window guard (FR-016): term must be open and now within the window.
	term, err := s.termRepo.GetByID(ctx, programTermID)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get program term: %w", err)
	}
	if term.Status != models.ProgramTermStatusOpen {
		return nil, fmt.Errorf("%w: applications are not open for this term", domain.ErrIneligible)
	}
	switch term.ApplicationWindow(time.Now()) {
	case models.ApplicationWindowUnset:
		return nil, fmt.Errorf("%w: this term has no application window", domain.ErrIneligible)
	case models.ApplicationWindowUpcoming:
		return nil, fmt.Errorf("%w: application window has not opened yet", domain.ErrIneligible)
	case models.ApplicationWindowClosed:
		return nil, fmt.Errorf("%w: application window has closed", domain.ErrIneligible)
	}

	profiles, err := s.profileRepo.CountActiveMenteeProfiles(ctx, input.UserID)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("check mentee profile: %w", err)
	}
	if profiles == 0 {
		return nil, fmt.Errorf("%w: create a mentee profile, confirming the eligibility criteria, before applying", domain.ErrIneligible)
	}

	// Reapply guard: no existing non-terminal application for this term+user.
	existing, err := s.repo.FindByTermAndUser(ctx, programTermID, input.UserID, input.Role)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("check duplicate application: %w", err)
	}
	// Reapply guard (FR-030): allow only from withdrawn, never from declined.
	if existing != nil {
		if existing.Status == models.ApplicationStatusDeclined {
			return nil, fmt.Errorf("%w: reapplication is not permitted from a declined application", domain.ErrConflict)
		}
		if existing.Status != models.ApplicationStatusWithdrawn {
			return nil, fmt.Errorf("%w: an application for this term already exists (status: %s)", domain.ErrConflict, existing.Status)
		}
		withdrawn, err := s.repo.CountWithdrawnByTermAndUser(ctx, programTermID, input.UserID, input.Role)
		if err != nil {
			span.RecordError(err)
			return nil, fmt.Errorf("count withdrawn applications: %w", err)
		}
		if withdrawn >= models.MaxWithdrawnApplicationsPerTerm {
			return nil, fmt.Errorf("%w: reapplication limit reached: you have withdrawn %d applications for this term and cannot apply to it again", domain.ErrIneligible, withdrawn)
		}
		input.ID = uuid.New().String()
		tasks, err := s.prerequisiteTasks(ctx, programTermID, input, term.ProgramID)
		if err != nil {
			return nil, fmt.Errorf("prepare reapplication prerequisite tasks: %w", err)
		}
		a, err := s.repo.ReapplyWithTasks(ctx, existing.ID, programTermID, input, tasks)
		if err != nil {
			return nil, fmt.Errorf("reapply application: %w", err)
		}
		s.notifier.NotifyMenteeApplicationReceived(ctx, a.ID)
		awaitCreatorAccess(ctx, s.access, applicationFGAObjectPrefix+a.ID, applicationCreatorRelation)
		return a, nil
	}

	input.ID = uuid.New().String()
	tasks, err := s.prerequisiteTasks(ctx, programTermID, input, term.ProgramID)
	if err != nil {
		return nil, fmt.Errorf("prepare prerequisite tasks: %w", err)
	}
	a, err := s.repo.CreateWithTasks(ctx, programTermID, input, tasks)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("create application: %w", err)
	}
	s.notifier.NotifyMenteeApplicationReceived(ctx, a.ID)
	awaitCreatorAccess(ctx, s.access, applicationFGAObjectPrefix+a.ID, applicationCreatorRelation)
	return a, nil
}

func (s *ApplicationService) prerequisiteTasks(ctx context.Context, programTermID string, input models.ApplicationCreateInput, programID string) ([]models.TaskCreateInput, error) {
	prog, err := s.programRepo.GetByID(ctx, programID)
	if err != nil {
		return nil, fmt.Errorf("get program task templates: %w", err)
	}
	if len(prog.TaskTemplates) == 0 {
		return nil, nil
	}
	// Program update requires a name; decodePrerequisites skips one saved before it did.
	prerequisites, err := decodePrerequisites(prog.TaskTemplates)
	if err != nil {
		return nil, fmt.Errorf("decode program task templates: %w", err)
	}
	tasks := make([]models.TaskCreateInput, 0, len(prerequisites))
	for _, p := range prerequisites {
		tasks = append(tasks, p.NewTask(uuid.New().String(), programTermID, input.UserID))
	}
	return tasks, nil
}

// withCurrentPrerequisites has the update of a re-opened mentee application add a task for each of
// the program's prerequisites it has none of, and pins the templates they were read from.
func (s *ApplicationService) withCurrentPrerequisites(ctx context.Context, programTermID string, input *models.ApplicationUpdateInput) error {
	term, err := s.termRepo.GetByID(ctx, programTermID)
	if err != nil {
		return fmt.Errorf("get program term for re-open: %w", err)
	}
	prog, err := s.programRepo.GetByID(ctx, term.ProgramID)
	if err != nil {
		return fmt.Errorf("get program task templates for re-open: %w", err)
	}
	prerequisites, err := decodePrerequisites(prog.TaskTemplates)
	if err != nil {
		return fmt.Errorf("decode program task templates: %w", err)
	}
	input.AddMissingPrerequisites = true
	input.Prerequisites = prerequisites
	input.ExpectedTaskTemplates = prog.TaskTemplates
	return nil
}

// Update applies status changes to an application.
// Enforces the state machine defined in applicationTransitions.
// When accepting, attendance_type is required, except when returning an ended mentorship to
// accepted, which keeps the stored one. Re-opening a mentee application adds any prerequisite task
// it is missing. Ending an accepted mentee's mentorship without graduating them requires a note,
// which is appended to the private note with the date, the status and the actor.
// A mentee is notified when their application is accepted, declined, withdrawn (by them or by an
// admin), or graduated, but not when they are marked dropped out or removed, nor when a program
// admin returns their mentorship to accepted or re-opens their application.
// A mentor application's status never changes.
func (s *ApplicationService) Update(ctx context.Context, id string, input models.ApplicationUpdateInput) (*models.Application, error) {
	ctx, span := applicationSvcTracer.Start(ctx, "ApplicationService.Update")
	defer span.End()
	span.SetAttributes(attribute.String("application.id", id))

	if input.Status != nil && !input.Status.IsValid() {
		return nil, fmt.Errorf("%w: invalid status %q", domain.ErrInvalidInput, *input.Status)
	}
	if input.AttendanceType != nil && !input.AttendanceType.IsValid() {
		return nil, fmt.Errorf("%w: attendance_type must be full_time or part_time", domain.ErrInvalidInput)
	}
	if input.Note != nil {
		if input.Status == nil {
			return nil, fmt.Errorf("%w: note is sent with a status change", domain.ErrInvalidInput)
		}
		if trimmed := strings.TrimSpace(*input.Note); trimmed == "" {
			input.Note = nil
		} else {
			input.Note = &trimmed
		}
	}

	if input.Status != nil || input.ReviewerNote != nil || input.Evaluation != nil {
		current, err := s.repo.GetByID(ctx, id)
		if err != nil {
			span.RecordError(err)
			return nil, fmt.Errorf("get application for update: %w", err)
		}

		if input.ActorID == "" {
			return nil, fmt.Errorf("%w: actor identity is required", domain.ErrForbidden)
		}
		if input.Status == nil {
			if err := s.requireReviewer(ctx, current, input.ActorID); err != nil {
				return nil, err
			}
		} else {
			next := *input.Status
			// A status change is a program admin decision, as the application's manager relation
			// has it at the gateway; mentors review but do not decide.
			if next != models.ApplicationStatusWithdrawn || input.ActorID != current.UserID {
				if err := s.requireProgramAdmin(ctx, current.ProgramTermID, input.ActorID); err != nil {
					return nil, err
				}
			} else if input.Note != nil {
				// The note lands in the private note, which only the program's reviewers write.
				return nil, fmt.Errorf("%w: only a program admin adds a note with a status change", domain.ErrForbidden)
			}
			if current.Role == models.ApplicationRoleMentor {
				return nil, errMentorApplicationStatus
			}
			allowed := applicationTransitions[current.Status]
			ok := false
			for _, candidate := range allowed {
				if candidate == next {
					ok = true
					break
				}
			}
			if !ok {
				return nil, fmt.Errorf("%w: cannot transition application from %q to %q", domain.ErrInvalidStateTransition, current.Status, next)
			}
			// The transition was validated against current.Status, so the write must apply only while the row still has it.
			input.ExpectedStatus = &current.Status

			// Withdrawal guard: only the applicant may self-withdraw.
			if next == models.ApplicationStatusWithdrawn && input.ActorID != "" && current.UserID != input.ActorID {
				return nil, fmt.Errorf("%w: only the applicant may withdraw their application", domain.ErrForbidden)
			}

			// Ending an accepted mentee's mentorship without graduating them needs the reason, for
			// the program's admins and mentors who read the private note.
			if current.Status == models.ApplicationStatusAccepted && next.EndsWithoutGraduating() && input.Note == nil {
				return nil, fmt.Errorf("%w: a note is required to end a mentorship as %s", domain.ErrInvalidInput, next.Label())
			}
			if input.Note != nil {
				actor := input.ActorName
				if actor == "" {
					actor = input.ActorID
				}
				entry := statusNoteEntry(time.Now(), next, actor, *input.Note)
				input.NoteEntry = &entry
			}

			// Returning an ended mentorship to accepted keeps the attendance type the mentee was
			// accepted with, even a legacy graduate's empty one, so any sent with it is ignored and
			// none is required.
			if current.Status.EndsMentorship() {
				input.AttendanceType = nil
			} else if next == models.ApplicationStatusAccepted {
				// Accept guard: attendance_type is required when accepting.
				attType := input.AttendanceType
				if attType == nil {
					attType = current.AttendanceType
				}
				if attType == nil || *attType == "" {
					return nil, fmt.Errorf("%w: attendance_type is required when accepting an application", domain.ErrInvalidInput)
				}
			}

			// A program's prerequisite edits reach only its pending applications, so a re-opened
			// mentee application gets a task for any prerequisite added while it was closed.
			if next == models.ApplicationStatusPending {
				if err := s.withCurrentPrerequisites(ctx, current.ProgramTermID, &input); err != nil {
					return nil, err
				}
			}
		}
	}

	a, err := s.repo.Update(ctx, id, input)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("update application: %w", err)
	}

	// Post-update side-effects.
	if input.Status != nil {
		switch *input.Status {
		case models.ApplicationStatusAccepted:
			// A mentorship returned to accepted sends nothing: the mentee was accepted before, and was
			// told about the earlier change, if at all, when it was made.
			if input.ExpectedStatus != nil && input.ExpectedStatus.EndsMentorship() {
				break
			}
			attType := ""
			if a.AttendanceType != nil {
				attType = string(*a.AttendanceType)
			}
			s.notifier.NotifyMenteeAccepted(ctx, id, attType)
		case models.ApplicationStatusDeclined:
			s.notifier.NotifyMenteeDeclined(ctx, id)
		case models.ApplicationStatusWithdrawn, models.ApplicationStatusAdminWithdrawn:
			s.notifier.NotifyMenteeWithdrawn(ctx, id)
		case models.ApplicationStatusGraduated:
			s.notifier.NotifyMenteeGraduated(ctx, id)
		case models.ApplicationStatusDroppedOut, models.ApplicationStatusRemoved:
			// Deliberately silent: telling a mentee they dropped out or were removed can be
			// sensitive, so the Program Admin contacts them case by case.
		}
	}
	return a, nil
}

func (s *ApplicationService) requireReviewer(ctx context.Context, application *models.Application, actorID string) error {
	if actorID == "" {
		return fmt.Errorf("%w: reviewer identity is required", domain.ErrForbidden)
	}
	term, err := s.termRepo.GetByID(ctx, application.ProgramTermID)
	if err != nil {
		return fmt.Errorf("get program term for reviewer check: %w", err)
	}
	allowed, err := s.isActiveReviewer(ctx, term.ProgramID, actorID)
	if err != nil {
		return err
	}
	if !allowed {
		return fmt.Errorf("%w: actor is not an active program reviewer", domain.ErrForbidden)
	}
	return nil
}

// Delete removes an application and its authorization descendants. Only a program admin may delete.
func (s *ApplicationService) Delete(ctx context.Context, id, actorID string) error {
	application, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return fmt.Errorf("get application for delete: %w", err)
	}
	if err := s.requireProgramAdmin(ctx, application.ProgramTermID, actorID); err != nil {
		return err
	}
	if err := s.repo.Delete(ctx, id); err != nil {
		return fmt.Errorf("delete application: %w", err)
	}
	return nil
}

// WithdrawForMentee performs a staff-assisted withdrawal authorized by the
// active program admin of the application's parent program.
func (s *ApplicationService) WithdrawForMentee(ctx context.Context, id, actorID string) (*models.Application, error) {
	if actorID == "" {
		return nil, fmt.Errorf("%w: actor identity is required", domain.ErrForbidden)
	}
	application, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("get application for assisted withdrawal: %w", err)
	}
	if err := s.requireProgramAdmin(ctx, application.ProgramTermID, actorID); err != nil {
		return nil, err
	}
	return s.assistedWithdraw(ctx, application)
}

// WithdrawForMenteeAfterGatewayAuthorization applies the state transition after
// Heimdall has verified the caller's manager relation on the application.
func (s *ApplicationService) WithdrawForMenteeAfterGatewayAuthorization(ctx context.Context, id string) (*models.Application, error) {
	application, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("get application for assisted withdrawal: %w", err)
	}
	return s.assistedWithdraw(ctx, application)
}

// assistedWithdraw withdraws a pending application on the mentee's behalf, notifying them unless it was
// already withdrawn. Any other status is refused: a declined or graduated application is a final outcome,
// and withdrawing it would let the mentee reapply to the term, which FR-030 forbids after a decline; an
// accepted mentee's mentorship ends through Update, as admin_withdrawn or another end status with a note.
// The write applies only while the row keeps the status read before it, so a concurrent change fails
// rather than being overwritten and notified twice.
func (s *ApplicationService) assistedWithdraw(ctx context.Context, application *models.Application) (*models.Application, error) {
	if application.Role == models.ApplicationRoleMentor {
		return nil, errMentorApplicationStatus
	}
	if application.Status != models.ApplicationStatusPending && application.Status != models.ApplicationStatusWithdrawn {
		return nil, fmt.Errorf("%w: cannot withdraw a %s application", domain.ErrInvalidStateTransition, application.Status)
	}
	status := models.ApplicationStatusWithdrawn
	updated, err := s.repo.Update(ctx, application.ID, models.ApplicationUpdateInput{Status: &status, ExpectedStatus: &application.Status})
	if err != nil {
		return nil, fmt.Errorf("assisted withdrawal: %w", err)
	}
	if application.Status != models.ApplicationStatusWithdrawn {
		s.notifier.NotifyMenteeWithdrawn(ctx, updated.ID)
	}
	return updated, nil
}

// BulkDeclineByTerm moves all pending applications in a term to declined and notifies each mentee.
// Only a program admin may bulk-decline.
func (s *ApplicationService) BulkDeclineByTerm(ctx context.Context, termID, actorID string) (int, error) {
	ctx, span := applicationSvcTracer.Start(ctx, "ApplicationService.BulkDeclineByTerm")
	defer span.End()
	span.SetAttributes(attribute.String("term.id", termID))

	if err := s.requireProgramAdmin(ctx, termID, actorID); err != nil {
		return 0, err
	}

	declined, err := s.repo.BulkDeclineByTerm(ctx, termID)
	if err != nil {
		span.RecordError(err)
		return 0, fmt.Errorf("bulk decline: %w", err)
	}
	notifyMenteesDeclined(ctx, s.notifier, declined)
	return len(declined), nil
}

// completionLetterCooldown is how long after one completion letter send another is refused for the
// same application, so one user cannot flood their inbox, the staff copy inbox or the send rate.
const completionLetterCooldown = 10 * time.Minute

// SendCompletionLetter emails the caller a new issue of the graduation letter for their own
// graduated mentee application, waiting for the send. Program and term status do not matter: a
// graduate of a hidden program or a closed or deleted term gets the letter too. The application
// does not change and nothing else is sent. An application that is not the caller's mentee
// application is reported as not found, so IDs cannot be probed. A send within
// completionLetterCooldown of the last one is refused with ErrTooManyRequests; a failed send does
// not count.
func (s *ApplicationService) SendCompletionLetter(ctx context.Context, id, actorID string) error {
	ctx, span := applicationSvcTracer.Start(ctx, "ApplicationService.SendCompletionLetter")
	defer span.End()
	span.SetAttributes(attribute.String("application.id", id))

	if actorID == "" {
		return fmt.Errorf("%w: actor identity is required", domain.ErrForbidden)
	}
	app, err := s.GetByID(ctx, id)
	if err != nil {
		return err
	}
	if app.UserID != actorID || app.Role != models.ApplicationRoleMentee {
		return fmt.Errorf("%w: not the caller's mentee application", domain.ErrApplicationNotFound)
	}
	if app.Status != models.ApplicationStatusGraduated {
		return fmt.Errorf("%w: a %s application has no completion letter", domain.ErrInvalidStateTransition, app.Status)
	}
	claimed, err := s.repo.ClaimCompletionLetterSend(ctx, app.ID, completionLetterCooldown)
	if err != nil {
		span.RecordError(err)
		return err
	}
	if !claimed {
		return fmt.Errorf("%w: the completion letter was sent in the last %d minutes; try again later",
			domain.ErrTooManyRequests, int(completionLetterCooldown.Minutes()))
	}
	if err := s.notifier.SendMenteeGraduationLetter(ctx, app.ID); err != nil {
		span.RecordError(err)
		// A failed send must not hold the cooldown; the request may already be canceled.
		if releaseErr := s.repo.ReleaseCompletionLetterSend(context.WithoutCancel(ctx), app.ID); releaseErr != nil {
			span.RecordError(releaseErr)
		}
		return fmt.Errorf("send completion letter: %w", err)
	}
	return nil
}

// notifyMenteesDeclined tells the mentee of each bulk-declined application.
func notifyMenteesDeclined(ctx context.Context, notifier domain.Notifier, declined []*models.Application) {
	for _, a := range declined {
		notifier.NotifyMenteeDeclined(ctx, a.ID)
	}
}

// ListPastMenteesByTerm returns accepted/graduated applications for a term.
func (s *ApplicationService) ListPastMenteesByTerm(ctx context.Context, termID string) ([]*models.Application, error) {
	ctx, span := applicationSvcTracer.Start(ctx, "ApplicationService.ListPastMenteesByTerm")
	defer span.End()
	span.SetAttributes(attribute.String("term.id", termID))

	apps, err := s.repo.ListPastMenteesByTerm(ctx, termID)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("list past mentees: %w", err)
	}
	return apps, nil
}
