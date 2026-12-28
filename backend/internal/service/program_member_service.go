// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package service

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/auth"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"
)

var programMemberSvcTracer = otel.Tracer("program-members-service")

const (
	minCandidateQueryLen = 2
	maxCandidates        = 10
)

var lfidPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{1,99}$`)

// errNoLFAccount marks an invite by email that no LF account uses. A mentor
// invite then becomes an email invitation; any other member is ineligible.
var errNoLFAccount = errors.New("no LF account uses email")

// errMentorRequestsClosed refuses a mentor request on a program whose mentor requests are not open.
var errMentorRequestsClosed = fmt.Errorf("%w: this program is not accepting mentor requests", domain.ErrIneligible)

// autheliaTokenPrefix marks input auth-service's Authelia backend resolves as a bearer token.
const autheliaTokenPrefix = "authelia"

// ProgramMemberService orchestrates program member reads and writes.
type ProgramMemberService struct {
	repo         domain.ProgramMemberRepository
	programRepo  domain.ProgramRepository
	users        domain.UserRepository
	directory    domain.AccountDirectory
	notifier     domain.Notifier
	inviteSecret string
}

// NewProgramMemberService returns a ProgramMemberService. A nil directory limits
// invites and candidate search to people who already have a Mentorship user.
func NewProgramMemberService(repo domain.ProgramMemberRepository, programRepo domain.ProgramRepository, users domain.UserRepository, directory domain.AccountDirectory, notifier domain.Notifier, inviteSecret string) *ProgramMemberService {
	return &ProgramMemberService{repo: repo, programRepo: programRepo, users: users, directory: directory, notifier: notifier, inviteSecret: inviteSecret}
}

func (s *ProgramMemberService) assertActiveProgramAdmin(ctx context.Context, programID, actorID string) error {
	if actorID == "" {
		return fmt.Errorf("%w: actor identity is required", domain.ErrForbidden)
	}
	if auth.IsGatewayPrincipal(ctx) {
		return nil
	}
	_, err := s.repo.FindActiveProgramAdminByProgramAndUser(ctx, programID, actorID)
	if err != nil {
		if !errors.Is(err, domain.ErrProgramMemberNotFound) {
			return fmt.Errorf("find actor membership: %w", err)
		}
		return fmt.Errorf("%w: actor must be an active program_admin", domain.ErrForbidden)
	}
	return nil
}

// memberTransitions defines the statuses a program admin may move a member
// to. A mentor's request is the mentor's to make or withdraw: an admin
// approves, declines, or deletes it, so requested/pending → withdrawn and
// withdrawn → requested are absent here and reachable only through
// WithdrawMine and RequestMentorship. An invitation is the invitee's to accept,
// through AcceptMineInvite or AcceptInvite, so an admin can only revoke it
// (invited → declined). Declined and withdrawn have no admin edge here, but
// inviting the mentor again through Create reopens them.
var memberTransitions = map[models.ProgramMemberStatus]map[models.ProgramMemberStatus]bool{
	models.ProgramMemberStatusInvited: {
		models.ProgramMemberStatusDeclined: true,
	},
	models.ProgramMemberStatusRequested: {
		models.ProgramMemberStatusApproved: true,
		models.ProgramMemberStatusDeclined: true,
		models.ProgramMemberStatusPending:  true,
	},
	models.ProgramMemberStatusApproved: {
		models.ProgramMemberStatusWithdrawn: true,
		models.ProgramMemberStatusPending:   true,
	},
	models.ProgramMemberStatusPending: {
		models.ProgramMemberStatusApproved: true,
		models.ProgramMemberStatusDeclined: true,
	},
	models.ProgramMemberStatusDeclined:  {},
	models.ProgramMemberStatusWithdrawn: {},
}

// selfWithdrawableStatuses are the statuses a mentor may withdraw their own
// row from. An active mentor is removed by a program admin, not by themselves.
var selfWithdrawableStatuses = []models.ProgramMemberStatus{
	models.ProgramMemberStatusRequested,
	models.ProgramMemberStatusPending,
}

// GetByID returns the program member with the given ID.
func (s *ProgramMemberService) GetByID(ctx context.Context, id string) (*models.ProgramMember, error) {
	ctx, span := programMemberSvcTracer.Start(ctx, "ProgramMemberService.GetByID")
	defer span.End()
	span.SetAttributes(attribute.String("member.id", id))

	m, err := s.repo.GetByID(ctx, id)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get program member: %w", err)
	}
	return m, nil
}

// ListByProgram returns paginated members for a program.
func (s *ProgramMemberService) ListByProgram(ctx context.Context, programID string, filter models.ProgramMemberFilter) ([]*models.ProgramMember, *models.PaginationMeta, error) {
	ctx, span := programMemberSvcTracer.Start(ctx, "ProgramMemberService.ListByProgram")
	defer span.End()
	span.SetAttributes(attribute.String("program.id", programID))

	members, meta, err := s.repo.ListByProgram(ctx, programID, filter)
	if err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("list program members: %w", err)
	}
	return members, meta, nil
}

func (s *ProgramMemberService) ListMentorManagement(ctx context.Context, programID string, filter models.ProgramMemberFilter) ([]*models.ProgramMentorManagementRow, *models.PaginationMeta, error) {
	var err error
	if filter.Search, err = normalizeSearch(filter.Search); err != nil {
		return nil, nil, err
	}
	return s.repo.ListMentorManagement(ctx, programID, filter)
}

// Create validates input and adds a member to a program; the caller must be an
// active Program Admin of it. A mentor is always created as "invited" and sent
// an invite token via the notifier, and a Program Admin as "approved"; a status
// in the input is rejected. Inviting a mentor whose invite is open, declined or
// withdrawn reuses their row.
func (s *ProgramMemberService) Create(ctx context.Context, programID string, input models.ProgramMemberCreateInput) (*models.ProgramMember, error) {
	ctx, span := programMemberSvcTracer.Start(ctx, "ProgramMemberService.Create")
	defer span.End()

	input.LFID = strings.TrimSpace(input.LFID)
	if input.Email != nil {
		trimmed := strings.TrimSpace(*input.Email)
		input.Email = &trimmed
	}
	// Email identifies the invitee only when no user_id or lfid does.
	var inviteeEmail string
	if input.UserID == "" && input.LFID == "" && input.Email != nil {
		inviteeEmail = *input.Email
	}
	if input.UserID == "" && input.LFID == "" && inviteeEmail == "" {
		return nil, fmt.Errorf("%w: user_id, lfid or email is required", domain.ErrInvalidInput)
	}
	if input.UserID != "" && input.LFID != "" {
		return nil, fmt.Errorf("%w: set user_id or lfid, not both", domain.ErrInvalidInput)
	}
	if inviteeEmail != "" && !isEmail(inviteeEmail) {
		return nil, fmt.Errorf("%w: email is not a valid address", domain.ErrInvalidInput)
	}
	if !input.MemberType.IsValid() {
		return nil, fmt.Errorf("%w: member_type must be program_admin or mentor", domain.ErrInvalidInput)
	}
	// The server sets the status: a mentor is invited and accepts for themselves,
	// so a caller-chosen status would skip the mentor's consent.
	if input.Status != nil {
		return nil, fmt.Errorf("%w: status is set by the server", domain.ErrInvalidInput)
	}

	if err := s.assertActiveProgramAdmin(ctx, programID, input.ActorID); err != nil {
		return nil, err
	}

	// FR-018 / FR-023: members may only be added to a published program.
	prog, err := s.programRepo.GetByID(ctx, programID)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get program: %w", err)
	}
	if prog.Status != models.ProgramStatusPublished {
		return nil, fmt.Errorf("%w: program must be published before adding members", domain.ErrInvalidInput)
	}

	// Mentors are placed in 'invited' status and notified; program_admins are 'approved' immediately.
	invite := input.MemberType == models.MemberTypeMentor
	status := models.ProgramMemberStatusApproved
	if invite {
		status = models.ProgramMemberStatusInvited
	}
	input.Status = &status

	if input.UserID == "" {
		var user *models.User
		if inviteeEmail != "" {
			user, err = s.userByEmail(ctx, inviteeEmail)
			// Someone with no LF account yet can still be invited to mentor: the invitation
			// holds their address until they sign up and accept.
			if invite && errors.Is(err, errNoLFAccount) {
				m, err := s.inviteByEmail(ctx, programID, inviteeEmail, input.ActorID)
				if err != nil {
					span.RecordError(err)
				}
				return m, err
			}
		} else {
			user, err = s.userByLFID(ctx, input.LFID)
		}
		if err != nil {
			span.RecordError(err)
			return nil, err
		}
		input.UserID = user.ID
	}
	// An email invitation for an address that now has an LF account is superseded
	// by the account invitation, but only once that invitation is written: a
	// conflict or a write failure must leave the email invitation and its link.
	supersedes := invite && inviteeEmail != ""

	if invite {
		m, err := s.reinvite(ctx, programID, input.UserID, input.ActorID)
		if err != nil {
			return nil, err
		}
		if m != nil {
			if supersedes {
				s.dropEmailInvite(ctx, programID, inviteeEmail)
			}
			return m, nil
		}
	}

	input.ID = uuid.New().String()
	m, err := s.repo.Create(ctx, programID, input)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("create program member: %w", err)
	}

	if invite {
		s.sendInvite(ctx, programID, input.UserID, input.ActorID)
	}
	if supersedes {
		s.dropEmailInvite(ctx, programID, inviteeEmail)
	}

	return m, nil
}

// reinvitableStatuses are the mentor statuses an admin can invite again.
var reinvitableStatuses = []models.ProgramMemberStatus{
	models.ProgramMemberStatusInvited,
	models.ProgramMemberStatusDeclined,
	models.ProgramMemberStatusWithdrawn,
}

// reinvite sets the user's existing mentor row back to invited and emails the
// invite again from inviterID; it returns nil, nil when the user has no mentor row yet.
func (s *ProgramMemberService) reinvite(ctx context.Context, programID, userID, inviterID string) (*models.ProgramMember, error) {
	existing, err := s.repo.FindByProgramUserAndType(ctx, programID, userID, models.MemberTypeMentor)
	if errors.Is(err, domain.ErrProgramMemberNotFound) || (err == nil && existing == nil) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lookup mentor for invite: %w", err)
	}
	if existing.Status == nil || !slices.Contains(reinvitableStatuses, *existing.Status) {
		return nil, fmt.Errorf("%w: user is already a mentor or has asked to join this program", domain.ErrConflict)
	}
	invited := models.ProgramMemberStatusInvited
	m, err := s.repo.UpdateIfStatus(ctx, existing.ID, []models.ProgramMemberStatus{*existing.Status}, models.ProgramMemberUpdateInput{Status: &invited})
	if err != nil {
		return nil, fmt.Errorf("re-invite mentor: %w", err)
	}
	s.sendInvite(ctx, programID, userID, inviterID)
	return m, nil
}

// sendInvite emails the mentor an invite link from inviterID; a signing failure is not fatal to the caller.
func (s *ProgramMemberService) sendInvite(ctx context.Context, programID, userID, inviterID string) {
	if s.inviteSecret == "" {
		return
	}
	token, err := auth.GenerateInviteToken(programID, userID, s.inviteSecret)
	if err != nil {
		trace.SpanFromContext(ctx).RecordError(err)
		return
	}
	s.notifier.NotifyMentorInvited(ctx, programID, userID, inviterID, token)
}

// inviteByEmail invites address, which no LF account uses yet, to mentor the
// program. The invitation is a mentor row with no user; inviting the address
// again resends the email and reopens a declined invitation.
func (s *ProgramMemberService) inviteByEmail(ctx context.Context, programID, address, inviterID string) (*models.ProgramMember, error) {
	invited := models.ProgramMemberStatusInvited
	existing, err := s.repo.FindEmailInvite(ctx, programID, address)
	switch {
	case err == nil:
		m := existing
		if existing.Status == nil || *existing.Status != models.ProgramMemberStatusInvited {
			from := []models.ProgramMemberStatus{models.ProgramMemberStatusDeclined}
			if m, err = s.repo.UpdateIfStatus(ctx, existing.ID, from, models.ProgramMemberUpdateInput{Status: &invited}); err != nil {
				return nil, fmt.Errorf("re-invite by email: %w", err)
			}
		}
		s.sendEmailInvite(ctx, programID, m.ID, emailOf(m), inviterID)
		return m, nil
	case !errors.Is(err, domain.ErrProgramMemberNotFound):
		return nil, fmt.Errorf("lookup email invitation: %w", err)
	}

	m, err := s.repo.Create(ctx, programID, models.ProgramMemberCreateInput{
		ID:         uuid.New().String(),
		MemberType: models.MemberTypeMentor,
		Status:     &invited,
		Email:      &address,
	})
	if err != nil {
		return nil, fmt.Errorf("create email invitation: %w", err)
	}
	s.sendEmailInvite(ctx, programID, m.ID, address, inviterID)
	return m, nil
}

// sendEmailInvite emails an email invitation's link to address; a signing failure is not fatal to the caller.
func (s *ProgramMemberService) sendEmailInvite(ctx context.Context, programID, memberID, address, inviterID string) {
	if s.inviteSecret == "" || address == "" {
		return
	}
	token, err := auth.GenerateEmailInviteToken(programID, memberID, s.inviteSecret)
	if err != nil {
		trace.SpanFromContext(ctx).RecordError(err)
		return
	}
	s.notifier.NotifyMentorInvitedByEmail(ctx, programID, address, inviterID, token)
}

// dropEmailInvite deletes the program's email invitation for address once the
// address belongs to an LF account that is invited by its account instead. A
// failure only leaves a stale row, so it is recorded and not returned.
func (s *ProgramMemberService) dropEmailInvite(ctx context.Context, programID, address string) {
	stale, err := s.repo.FindEmailInvite(ctx, programID, address)
	if errors.Is(err, domain.ErrProgramMemberNotFound) {
		return
	}
	if err == nil {
		// Deletes only while the row still has no user: the invitee may have
		// claimed it since the lookup, and that membership must stay.
		err = s.repo.DeleteEmailInvite(ctx, stale.ID)
	}
	if err != nil && !errors.Is(err, domain.ErrProgramMemberNotFound) {
		trace.SpanFromContext(ctx).RecordError(fmt.Errorf("drop superseded email invitation: %w", err))
	}
}

func (s *ProgramMemberService) userByEmail(ctx context.Context, email string) (*models.User, error) {
	if s.directory == nil {
		return nil, fmt.Errorf("%w: LF account lookup is not configured", domain.ErrUpstreamUnavailable)
	}
	username, err := s.directory.UsernameByEmail(ctx, email)
	if errors.Is(err, domain.ErrAccountNotFound) {
		return nil, fmt.Errorf("%w: %w %q", domain.ErrIneligible, errNoLFAccount, email)
	}
	if err != nil {
		return nil, fmt.Errorf("look up LF account by email: %w", err)
	}
	return s.userByLFID(ctx, username)
}

// userByLFID returns the Mentorship user for an LF account, creating it from the
// account directory when the person has never signed in; sign-in upserts the same row.
// The lookup ignores letter case; auth-service does not, so it is asked for a found user's
// stored spelling, then for the requested one if that differs: a legacy row may store a
// spelling the account does not have. The stored spelling is kept either way.
func (s *ProgramMemberService) userByLFID(ctx context.Context, lfid string) (*models.User, error) {
	requested := lfid
	user, err := s.users.GetByLFID(ctx, lfid)
	if err != nil && !errors.Is(err, domain.ErrUserNotFound) {
		return nil, fmt.Errorf("resolve lfid: %w", err)
	}
	if user != nil && user.LFID != nil {
		lfid = *user.LFID
	}
	// An existing user's stored email is never overwritten; auth-service only fills a missing one.
	if user != nil && ((user.Email != nil && strings.TrimSpace(*user.Email) != "") || s.directory == nil || !isLFID(lfid)) {
		return user, nil
	}
	if s.directory == nil {
		return nil, fmt.Errorf("%w: lfid %q has no Mentorship account; they must sign in once before they can be invited", domain.ErrIneligible, lfid)
	}
	if !isLFID(lfid) {
		return nil, fmt.Errorf("%w: lfid %q is not a valid LF username", domain.ErrInvalidInput, lfid)
	}

	input := models.UserCreateInput{LFID: &lfid}
	var account *models.LFAccount
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		email, err := s.directory.PrimaryEmail(gctx, lfid)
		if errors.Is(err, domain.ErrAccountNotFound) && requested != lfid {
			email, err = s.directory.PrimaryEmail(gctx, requested)
		}
		input.Email = &email
		return err
	})
	if user == nil {
		g.Go(func() (err error) {
			account, err = s.directory.Account(gctx, lfid)
			return err
		})
	}
	if err := g.Wait(); errors.Is(err, domain.ErrAccountNotFound) {
		return nil, fmt.Errorf("%w: lfid %q has no LF account", domain.ErrIneligible, lfid)
	} else if err != nil {
		return nil, fmt.Errorf("look up LF account: %w", err)
	}
	if account != nil {
		input.Name, input.GivenName, input.FamilyName, input.AvatarURL = validNameOrNil(account.Name), validNameOrNil(account.GivenName), validNameOrNil(account.FamilyName), account.AvatarURL
	}

	user, err = s.users.UpsertByLFID(ctx, input)
	if errors.Is(err, domain.ErrEmailInUse) {
		return nil, fmt.Errorf("%w: the primary email of lfid %q belongs to another Mentorship user", domain.ErrIneligible, lfid)
	}
	if err != nil {
		return nil, fmt.Errorf("upsert user for lfid %q: %w", lfid, err)
	}
	return user, nil
}

// SearchCandidates returns people a Program Admin can invite to a published
// program: for a whole email, only the LF account auth-service resolves it to;
// otherwise Mentorship users by name or LFID prefix, then any LF account whose
// LFID is the query.
func (s *ProgramMemberService) SearchCandidates(ctx context.Context, programID, query string) ([]*models.MentorCandidate, error) {
	ctx, span := programMemberSvcTracer.Start(ctx, "ProgramMemberService.SearchCandidates")
	defer span.End()
	span.SetAttributes(attribute.String("program.id", programID))

	query, err := normalizeSearch(query)
	if err != nil {
		return nil, err
	}
	if utf8.RuneCountInString(query) < minCandidateQueryLen {
		return nil, fmt.Errorf("%w: search must be at least %d characters", domain.ErrInvalidInput, minCandidateQueryLen)
	}

	prog, err := s.programRepo.GetByID(ctx, programID)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get program: %w", err)
	}
	if prog.Status != models.ProgramStatusPublished {
		return nil, fmt.Errorf("%w: program must be published before adding members", domain.ErrInvalidInput)
	}

	// users.email is self-editable, so only auth-service can say who owns an address.
	if isEmail(query) {
		if s.directory == nil {
			return nil, fmt.Errorf("%w: LF account lookup is not configured", domain.ErrUpstreamUnavailable)
		}
		account, err := s.lookupAccount(ctx, query)
		if errors.Is(err, domain.ErrAccountNotFound) {
			return []*models.MentorCandidate{}, nil
		}
		if err != nil {
			span.RecordError(err)
			return nil, err
		}
		return []*models.MentorCandidate{{LFID: account.Username, Name: account.Name, AvatarURL: account.AvatarURL}}, nil
	}

	users, err := s.users.SearchCandidates(ctx, query, maxCandidates)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("search users: %w", err)
	}
	candidates := make([]*models.MentorCandidate, 0, len(users)+1)
	exact := false
	for _, u := range users {
		var lfid string
		if u.LFID != nil {
			lfid = *u.LFID
		}
		// Auth-service matches an LFID case-sensitively, so only an identical one makes the lookup redundant.
		if lfid == query {
			exact = true
		}
		candidates = append(candidates, &models.MentorCandidate{LFID: lfid, Name: u.Name, AvatarURL: u.AvatarURL})
	}
	if exact || s.directory == nil {
		return candidates, nil
	}

	account, err := s.lookupAccount(ctx, query)
	if errors.Is(err, domain.ErrAccountNotFound) {
		return candidates, nil
	}
	if err != nil {
		span.RecordError(err)
		// The local matches are still useful when auth-service is unavailable; an
		// empty list would read as "no LF account".
		if len(candidates) > 0 {
			return candidates, nil
		}
		return nil, err
	}
	if len(candidates) >= maxCandidates {
		candidates = candidates[:maxCandidates-1]
	}
	return append([]*models.MentorCandidate{{LFID: account.Username, Name: account.Name, AvatarURL: account.AvatarURL}}, candidates...), nil
}

func (s *ProgramMemberService) lookupAccount(ctx context.Context, query string) (*models.LFAccount, error) {
	username := query
	switch {
	case isEmail(query):
		u, err := s.directory.UsernameByEmail(ctx, query)
		if err != nil {
			return nil, fmt.Errorf("look up LF account by email: %w", err)
		}
		username = u
	case !isLFID(query):
		return nil, domain.ErrAccountNotFound
	}
	account, err := s.directory.Account(ctx, username)
	if err != nil {
		return nil, fmt.Errorf("look up LF account: %w", err)
	}
	return account, nil
}

func isEmail(s string) bool {
	addr, err := mail.ParseAddress(s)
	return err == nil && addr.Name == "" && addr.Address == s
}

// isLFID also rejects UUIDs and Authelia opaque tokens, which auth-service would
// treat as a subject identifier and a bearer token.
func isLFID(s string) bool {
	if _, err := uuid.Parse(s); err == nil {
		return false
	}
	if strings.HasPrefix(s, autheliaTokenPrefix) {
		return false
	}
	return lfidPattern.MatchString(s)
}

// ListMine returns the caller's own memberships in any status.
func (s *ProgramMemberService) ListMine(ctx context.Context, userID string, filter models.ProgramMemberFilter) ([]*models.ProgramMembership, *models.PaginationMeta, error) {
	ctx, span := programMemberSvcTracer.Start(ctx, "ProgramMemberService.ListMine")
	defer span.End()
	span.SetAttributes(attribute.String("user.id", userID))

	if userID == "" {
		return nil, nil, fmt.Errorf("%w: caller identity is required", domain.ErrUnauthorized)
	}
	if filter.MemberType != "" && !models.MemberType(filter.MemberType).IsValid() {
		return nil, nil, fmt.Errorf("%w: member_type must be program_admin or mentor", domain.ErrInvalidInput)
	}

	memberships, meta, err := s.repo.ListByUser(ctx, userID, filter)
	if err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("list my program memberships: %w", err)
	}
	return memberships, meta, nil
}

// RequestMentorship records the caller's own request to mentor a published
// program as a requested mentor row. A withdrawn row is reopened in place, as
// the table allows one row per program, user and member type. Every other
// existing row is a conflict: a declined request cannot be re-requested,
// matching the applications rule (FR-030).
//
// A new request and a reopened one are both refused with ErrIneligible unless
// the program's mentor requests are open (#505): its Program Admin accepts them
// and it has a term that has not ended. An existing row is still a conflict, so
// an invited or requested mentor keeps that answer.
//
// No invite email is sent: the caller asked to join and needs no invitation.
// The program's active admins are told about the request instead.
func (s *ProgramMemberService) RequestMentorship(ctx context.Context, programID string, user models.UserPrincipal) (*models.ProgramMember, error) {
	ctx, span := programMemberSvcTracer.Start(ctx, "ProgramMemberService.RequestMentorship")
	defer span.End()
	span.SetAttributes(attribute.String("program.id", programID), attribute.String("user.id", user.UserID), attribute.String("lfid", user.LFID))

	if user.UserID == "" {
		return nil, fmt.Errorf("%w: caller identity is required", domain.ErrUnauthorized)
	}
	if user.LFID == "" {
		return nil, fmt.Errorf("%w: caller LFID is required", domain.ErrUnauthorized)
	}
	if _, err := uuid.Parse(programID); err != nil {
		return nil, fmt.Errorf("%w: program_id must be a UUID", domain.ErrInvalidInput)
	}

	prog, err := s.programRepo.GetByID(ctx, programID)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get program: %w", err)
	}
	// This route has no FGA program relation, so only a program visible to any
	// signed-in user may be acknowledged: published, or pending as a 400. Every
	// other status is hidden from non-owners (FR-009) and must stay a 404.
	switch prog.Status {
	case models.ProgramStatusPublished:
	case models.ProgramStatusPending:
		return nil, fmt.Errorf("%w: program must be published before requesting to mentor", domain.ErrInvalidInput)
	default:
		return nil, domain.ErrProgramNotFound
	}

	requested := models.ProgramMemberStatusRequested
	// A blank email is never written: a new row keeps it NULL so listings fall back to the
	// user's own address, and a reopened row keeps the address it already has.
	var email *string
	if user.Email != "" {
		email = &user.Email
	}
	existing, err := s.repo.FindByProgramUserAndType(ctx, programID, user.UserID, models.MemberTypeMentor)
	switch {
	case errors.Is(err, domain.ErrProgramMemberNotFound):
		if !prog.MentorRequestsOpen {
			return nil, errMentorRequestsClosed
		}
		m, err := s.repo.Create(ctx, programID, models.ProgramMemberCreateInput{
			ID:         uuid.New().String(),
			UserID:     user.UserID,
			MemberType: models.MemberTypeMentor,
			Status:     &requested,
			LFID:       user.LFID,
			Email:      email,
		})
		if err != nil {
			span.RecordError(err)
			return nil, fmt.Errorf("create mentor request: %w", err)
		}
		s.notifier.NotifyAdminMentorRequested(ctx, programID, user.UserID)
		return m, nil
	case err != nil:
		span.RecordError(err)
		return nil, fmt.Errorf("find existing mentor membership: %w", err)
	}

	if existing.Status == nil || *existing.Status != models.ProgramMemberStatusWithdrawn {
		var current models.ProgramMemberStatus
		if existing.Status != nil {
			current = *existing.Status
		}
		return nil, fmt.Errorf("%w: a mentor membership for this program is already %q", domain.ErrConflict, current)
	}
	if !prog.MentorRequestsOpen {
		return nil, errMentorRequestsClosed
	}

	m, err := s.repo.UpdateIfStatus(ctx, existing.ID, []models.ProgramMemberStatus{models.ProgramMemberStatusWithdrawn}, models.ProgramMemberUpdateInput{Status: &requested, Email: email})
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("reopen mentor request: %w", err)
	}
	s.notifier.NotifyAdminMentorRequested(ctx, programID, user.UserID)
	return m, nil
}

// WithdrawMine moves the caller's own requested or pending mentor row to
// withdrawn and tells the program's active admins. A row that is not the
// caller's mentor row is reported as not found, so member IDs cannot be probed.
func (s *ProgramMemberService) WithdrawMine(ctx context.Context, id, userID string) error {
	ctx, span := programMemberSvcTracer.Start(ctx, "ProgramMemberService.WithdrawMine")
	defer span.End()
	span.SetAttributes(attribute.String("member.id", id), attribute.String("user.id", userID))

	if userID == "" {
		return fmt.Errorf("%w: caller identity is required", domain.ErrUnauthorized)
	}
	if _, err := uuid.Parse(id); err != nil {
		return domain.ErrProgramMemberNotFound
	}

	current, err := s.repo.GetByID(ctx, id)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("get member for withdraw: %w", err)
	}
	if current.UserID != userID || current.MemberType != models.MemberTypeMentor {
		return domain.ErrProgramMemberNotFound
	}
	if current.Status == nil || !slices.Contains(selfWithdrawableStatuses, *current.Status) {
		var status models.ProgramMemberStatus
		if current.Status != nil {
			status = *current.Status
		}
		return fmt.Errorf("%w: cannot withdraw a mentor membership that is %q", domain.ErrInvalidStateTransition, status)
	}

	withdrawn := models.ProgramMemberStatusWithdrawn
	if _, err := s.repo.UpdateIfStatus(ctx, id, selfWithdrawableStatuses, models.ProgramMemberUpdateInput{Status: &withdrawn}); err != nil {
		span.RecordError(err)
		return fmt.Errorf("withdraw mentor membership: %w", err)
	}
	s.notifier.NotifyAdminMentorWithdrew(ctx, current.ProgramID, userID)
	return nil
}

// AcceptMineInvite moves the caller's own invited mentor row to approved and
// tells the program's active admins. It answers the same invitation as
// AcceptInvite, by membership ID rather than the emailed token, for a mentor
// who is signed in to LFX Self Serve.
func (s *ProgramMemberService) AcceptMineInvite(ctx context.Context, id, userID string) error {
	ctx, span := programMemberSvcTracer.Start(ctx, "ProgramMemberService.AcceptMineInvite")
	defer span.End()
	span.SetAttributes(attribute.String("member.id", id), attribute.String("user.id", userID))

	current, err := s.answerMineInvite(ctx, id, userID, models.ProgramMemberStatusApproved)
	if err != nil {
		span.RecordError(err)
		return err
	}
	s.notifier.NotifyAdminMentorAccepted(ctx, current.ProgramID, userID)
	return nil
}

// DeclineMineInvite moves the caller's own invited mentor row to declined and
// tells the program's active admins. It is the by-ID counterpart of DeclineInvite.
func (s *ProgramMemberService) DeclineMineInvite(ctx context.Context, id, userID string) error {
	ctx, span := programMemberSvcTracer.Start(ctx, "ProgramMemberService.DeclineMineInvite")
	defer span.End()
	span.SetAttributes(attribute.String("member.id", id), attribute.String("user.id", userID))

	current, err := s.answerMineInvite(ctx, id, userID, models.ProgramMemberStatusDeclined)
	if err != nil {
		span.RecordError(err)
		return err
	}
	s.notifier.NotifyAdminMentorDeclined(ctx, current.ProgramID, userID)
	return nil
}

// answerMineInvite moves the caller's own invited mentor row to status and
// returns the row as it was read. A row that is not the caller's mentor row is
// reported as not found, so member IDs cannot be probed; a row no longer
// invited, including one answered concurrently, is an invalid transition.
func (s *ProgramMemberService) answerMineInvite(ctx context.Context, id, userID string, status models.ProgramMemberStatus) (*models.ProgramMember, error) {
	if userID == "" {
		return nil, fmt.Errorf("%w: caller identity is required", domain.ErrUnauthorized)
	}
	if _, err := uuid.Parse(id); err != nil {
		return nil, domain.ErrProgramMemberNotFound
	}

	current, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("get member for invite answer: %w", err)
	}
	if current.UserID != userID || current.MemberType != models.MemberTypeMentor {
		return nil, domain.ErrProgramMemberNotFound
	}
	if current.Status == nil || *current.Status != models.ProgramMemberStatusInvited {
		var currentStatus models.ProgramMemberStatus
		if current.Status != nil {
			currentStatus = *current.Status
		}
		return nil, fmt.Errorf("%w: cannot answer an invite on a mentor membership that is %q", domain.ErrInvalidStateTransition, currentStatus)
	}

	if _, err := s.repo.UpdateIfStatus(ctx, id, []models.ProgramMemberStatus{models.ProgramMemberStatusInvited}, models.ProgramMemberUpdateInput{Status: &status}); err != nil {
		return nil, fmt.Errorf("answer mentor invite: %w", err)
	}
	return current, nil
}

// Update patches a program member, enforcing program ownership, admin authorization,
// and the status lifecycle.
func (s *ProgramMemberService) Update(ctx context.Context, programID, id string, input models.ProgramMemberUpdateInput, actorID string) (*models.ProgramMember, error) {
	ctx, span := programMemberSvcTracer.Start(ctx, "ProgramMemberService.Update")
	defer span.End()
	span.SetAttributes(attribute.String("program.id", programID), attribute.String("member.id", id), attribute.String("actor.id", actorID))

	if input.Status != nil {
		// Validate before any authorization or row lookups so bad enum values
		// consistently surface as invalid input.
		if !input.Status.IsValid() {
			return nil, fmt.Errorf("%w: invalid member status %q", domain.ErrInvalidInput, *input.Status)
		}
	}

	if err := s.assertActiveProgramAdmin(ctx, programID, actorID); err != nil {
		return nil, err
	}

	current, err := s.repo.GetByID(ctx, id)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get member: %w", err)
	}
	if current.ProgramID != programID {
		return nil, domain.ErrProgramMemberNotFound
	}
	// An email invitation has no user to approve: only its invitee can accept it,
	// so an admin may only revoke it. Its address is what the signed link was sent
	// to and what accept checks ownership of, so it cannot be changed either: to
	// invite another address, revoke this invitation and invite that one.
	if current.UserID == "" {
		if input.Email != nil {
			return nil, fmt.Errorf("%w: the address of an invitation sent by email cannot be changed; revoke it and invite the new address", domain.ErrInvalidStateTransition)
		}
		if input.Status != nil && *input.Status != models.ProgramMemberStatusDeclined {
			return nil, fmt.Errorf("%w: an invitation sent by email can only be revoked", domain.ErrInvalidStateTransition)
		}
	}

	if input.Status == nil {
		m, err := s.repo.Update(ctx, id, input)
		if err != nil {
			span.RecordError(err)
			return nil, fmt.Errorf("update program member: %w", err)
		}
		return m, nil
	}

	var currentStatus models.ProgramMemberStatus
	if current.Status != nil {
		currentStatus = *current.Status
	}
	if !memberTransitions[currentStatus][*input.Status] {
		return nil, fmt.Errorf("%w: cannot transition member from %q to %q", domain.ErrInvalidStateTransition, currentStatus, *input.Status)
	}
	// The transition was validated against currentStatus, so the write must
	// apply only while the row is still in it.
	m, err := s.repo.UpdateIfStatus(ctx, id, []models.ProgramMemberStatus{currentStatus}, input)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("update program member: %w", err)
	}
	// Revoking an invite (invited → declined) is not a reply to anything the mentor asked for.
	if currentStatus == models.ProgramMemberStatusRequested && *input.Status == models.ProgramMemberStatusDeclined {
		s.notifier.NotifyMentorDeclined(ctx, current.ProgramID, current.UserID)
	}
	if current.MemberType == models.MemberTypeMentor &&
		currentStatus == models.ProgramMemberStatusRequested &&
		*input.Status == models.ProgramMemberStatusApproved {
		s.notifier.NotifyMentorApproved(ctx, current.ProgramID, current.UserID)
	}
	return m, nil
}

// GetInvite returns the program an open mentor invitation is for. It makes the
// same checks as AcceptInvite and DeclineInvite and changes nothing: a bad or
// answered invitation is a 400, and one that is not the caller's a 403.
func (s *ProgramMemberService) GetInvite(ctx context.Context, token string, actor models.UserPrincipal) (*models.MentorInvite, error) {
	ctx, span := programMemberSvcTracer.Start(ctx, "ProgramMemberService.GetInvite")
	defer span.End()

	claims, err := auth.ParseInviteToken(token, s.inviteSecret)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", domain.ErrInvalidInput, err.Error())
	}
	span.SetAttributes(attribute.String("program.id", claims.ProgramID))

	if claims.MemberID != "" {
		_, err = s.openEmailInvite(ctx, claims, actor)
	} else if actor.UserID == "" || actor.UserID != claims.UserID {
		err = fmt.Errorf("%w: invite belongs to a different user", domain.ErrForbidden)
	} else {
		_, err = s.findInvitedMentor(ctx, claims.ProgramID, claims.UserID)
	}
	if err != nil {
		span.RecordError(err)
		return nil, err
	}

	prog, err := s.programRepo.GetByID(ctx, claims.ProgramID)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get program: %w", err)
	}
	return &models.MentorInvite{ProgramID: prog.ID, ProgramName: prog.Name}, nil
}

// AcceptInvite validates a mentor invite token and transitions the member to
// approved. A token for an email invitation makes the caller the mentor, once
// the invited address is shown to belong to the caller's LF account.
func (s *ProgramMemberService) AcceptInvite(ctx context.Context, token string, actor models.UserPrincipal) (*models.ProgramMember, error) {
	ctx, span := programMemberSvcTracer.Start(ctx, "ProgramMemberService.AcceptInvite")
	defer span.End()

	claims, err := auth.ParseInviteToken(token, s.inviteSecret)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", domain.ErrInvalidInput, err.Error())
	}
	if claims.MemberID != "" {
		m, err := s.acceptEmailInvite(ctx, claims, actor)
		if err != nil {
			span.RecordError(err)
		}
		return m, err
	}
	programID, userID, actorID := claims.ProgramID, claims.UserID, actor.UserID
	if actorID == "" || actorID != userID {
		return nil, fmt.Errorf("%w: invite belongs to a different user", domain.ErrForbidden)
	}

	span.SetAttributes(
		attribute.String("program.id", programID),
		attribute.String("user.id", userID),
	)

	// Find the invited member record.
	memberID, err := s.findInvitedMentor(ctx, programID, userID)
	if err != nil {
		span.RecordError(err)
		return nil, err
	}

	approvedStatus := models.ProgramMemberStatusApproved
	m, err := s.repo.UpdateIfStatus(ctx, memberID, []models.ProgramMemberStatus{models.ProgramMemberStatusInvited}, models.ProgramMemberUpdateInput{Status: &approvedStatus})
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("accept invite: %w", err)
	}
	s.notifier.NotifyAdminMentorAccepted(ctx, programID, userID)
	return m, nil
}

// DeclineInvite validates a mentor invite token and transitions the member to
// declined. An email invitation is declined only by the owner of its address.
func (s *ProgramMemberService) DeclineInvite(ctx context.Context, token string, actor models.UserPrincipal) error {
	ctx, span := programMemberSvcTracer.Start(ctx, "ProgramMemberService.DeclineInvite")
	defer span.End()

	claims, err := auth.ParseInviteToken(token, s.inviteSecret)
	if err != nil {
		return fmt.Errorf("%w: %s", domain.ErrInvalidInput, err.Error())
	}
	if claims.MemberID != "" {
		if err := s.declineEmailInvite(ctx, claims, actor); err != nil {
			span.RecordError(err)
			return err
		}
		return nil
	}
	programID, userID, actorID := claims.ProgramID, claims.UserID, actor.UserID
	if actorID == "" || actorID != userID {
		return fmt.Errorf("%w: invite belongs to a different user", domain.ErrForbidden)
	}

	span.SetAttributes(
		attribute.String("program.id", programID),
		attribute.String("user.id", userID),
	)

	memberID, err := s.findInvitedMentor(ctx, programID, userID)
	if err != nil {
		span.RecordError(err)
		return err
	}

	declinedStatus := models.ProgramMemberStatusDeclined
	if _, err := s.repo.UpdateIfStatus(ctx, memberID, []models.ProgramMemberStatus{models.ProgramMemberStatusInvited}, models.ProgramMemberUpdateInput{Status: &declinedStatus}); err != nil {
		span.RecordError(err)
		return fmt.Errorf("decline invite: %w", err)
	}
	s.notifier.NotifyAdminMentorDeclined(ctx, programID, userID)
	return nil
}

// acceptEmailInvite approves the caller as a mentor from an open email invitation.
func (s *ProgramMemberService) acceptEmailInvite(ctx context.Context, claims *auth.InviteClaims, actor models.UserPrincipal) (*models.ProgramMember, error) {
	invite, err := s.openEmailInvite(ctx, claims, actor)
	if err != nil {
		return nil, err
	}
	prog, err := s.programRepo.GetByID(ctx, invite.ProgramID)
	if err != nil {
		return nil, fmt.Errorf("get program: %w", err)
	}
	if prog.Status != models.ProgramStatusPublished {
		return nil, fmt.Errorf("%w: program is not published", domain.ErrConflict)
	}
	m, err := s.repo.ClaimEmailInvite(ctx, invite.ID, actor.UserID)
	if err != nil {
		return nil, fmt.Errorf("accept email invite: %w", err)
	}
	s.notifier.NotifyAdminMentorAccepted(ctx, invite.ProgramID, actor.UserID)
	return m, nil
}

// declineEmailInvite moves an open email invitation to declined.
func (s *ProgramMemberService) declineEmailInvite(ctx context.Context, claims *auth.InviteClaims, actor models.UserPrincipal) error {
	invite, err := s.openEmailInvite(ctx, claims, actor)
	if err != nil {
		return err
	}
	declined := models.ProgramMemberStatusDeclined
	if _, err := s.repo.UpdateIfStatus(ctx, invite.ID, []models.ProgramMemberStatus{models.ProgramMemberStatusInvited}, models.ProgramMemberUpdateInput{Status: &declined}); err != nil {
		return fmt.Errorf("decline email invite: %w", err)
	}
	s.notifier.NotifyAdminMentorDeclined(ctx, invite.ProgramID, actor.UserID)
	return nil
}

// openEmailInvite returns the open email invitation the token names, once the
// invited address is shown to belong to the caller. A row that is gone, already
// answered or no longer the token's is a 400, as for a user invite; an address
// the caller's LF account does not use is a 403.
func (s *ProgramMemberService) openEmailInvite(ctx context.Context, claims *auth.InviteClaims, actor models.UserPrincipal) (*models.ProgramMember, error) {
	if actor.UserID == "" || actor.LFID == "" {
		return nil, fmt.Errorf("%w: caller identity is required", domain.ErrForbidden)
	}
	invite, err := s.repo.GetByID(ctx, claims.MemberID)
	if err != nil && !errors.Is(err, domain.ErrProgramMemberNotFound) {
		return nil, fmt.Errorf("lookup email invitation: %w", err)
	}
	if invite == nil || invite.ProgramID != claims.ProgramID || invite.UserID != "" ||
		invite.MemberType != models.MemberTypeMentor || invite.Status == nil ||
		*invite.Status != models.ProgramMemberStatusInvited || emailOf(invite) == "" {
		return nil, fmt.Errorf("%w: no pending invite found for this invitation", domain.ErrInvalidInput)
	}
	if err := s.assertOwnsEmail(ctx, *invite.Email, actor.LFID); err != nil {
		return nil, err
	}
	return invite, nil
}

// assertOwnsEmail checks with auth-service that address is a verified email of
// the LF account lfid; users.email is self-editable, so it cannot say.
func (s *ProgramMemberService) assertOwnsEmail(ctx context.Context, address, lfid string) error {
	if s.directory == nil {
		return fmt.Errorf("%w: LF account lookup is not configured", domain.ErrUpstreamUnavailable)
	}
	username, err := s.directory.UsernameByEmail(ctx, address)
	if errors.Is(err, domain.ErrAccountNotFound) || (err == nil && !strings.EqualFold(username, lfid)) {
		return fmt.Errorf("%w: the invitation was sent to an email address this LF account does not use", domain.ErrForbidden)
	}
	if err != nil {
		return fmt.Errorf("look up LF account by email: %w", err)
	}
	return nil
}

// findInvitedMentor returns the ID of the user's invited mentor row on the program.
func (s *ProgramMemberService) findInvitedMentor(ctx context.Context, programID, userID string) (string, error) {
	m, err := s.repo.FindByProgramUserAndType(ctx, programID, userID, models.MemberTypeMentor)
	if err != nil && !errors.Is(err, domain.ErrProgramMemberNotFound) {
		return "", fmt.Errorf("lookup invited mentor: %w", err)
	}
	if m == nil || m.Status == nil || *m.Status != models.ProgramMemberStatusInvited {
		return "", fmt.Errorf("%w: no pending invite found for this user", domain.ErrInvalidInput)
	}
	return m.ID, nil
}

// Delete removes a program member.
func (s *ProgramMemberService) Delete(ctx context.Context, programID, id, actorID string) error {
	ctx, span := programMemberSvcTracer.Start(ctx, "ProgramMemberService.Delete")
	defer span.End()
	span.SetAttributes(attribute.String("program.id", programID), attribute.String("member.id", id), attribute.String("actor.id", actorID))

	if err := s.assertActiveProgramAdmin(ctx, programID, actorID); err != nil {
		return err
	}

	member, err := s.repo.GetByID(ctx, id)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("get member for delete: %w", err)
	}
	if member.ProgramID != programID {
		return domain.ErrProgramMemberNotFound
	}

	if err := s.repo.Delete(ctx, id); err != nil {
		span.RecordError(err)
		return fmt.Errorf("delete program member: %w", err)
	}
	return nil
}

// emailOf is the member row's email, or "" when it has none.
func emailOf(m *models.ProgramMember) string {
	if m.Email == nil {
		return ""
	}
	return *m.Email
}
