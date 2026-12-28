// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package email

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"go.opentelemetry.io/otel"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
	"golang.org/x/time/rate"
)

// pageSize is the largest page the member and task repositories serve.
const pageSize = 100

// mentorPageSize is the largest page the mentor management listing serves.
const mentorPageSize = 50

// lookupTimeout bounds one notification's recipient and template lookups so a stuck dependency
// cannot hold shutdown. Sends are not under it: they wait their turn under the send rate, and each
// request is bounded by the client's own timeout.
const lookupTimeout = 30 * time.Second

// sendConcurrency caps parallel sends per notification, so slow recipients cannot starve the rest of the deadline.
const sendConcurrency = 5

// maxConcurrentDispatches caps notifications resolving and sending at once across the notifier, so a
// bulk operation that notifies hundreds of mentees cannot exhaust the database pool or flood NATS.
const maxConcurrentDispatches = 10

// A throttled send is tried up to throttleAttempts times, the wait doubling from throttleRetryBase,
// so a send waits at most 15s in backoff.
const (
	throttleAttempts  = 5
	throttleRetryBase = time.Second
)

// profilePageSize is the largest page the profile listing serves.
const profilePageSize = 100

var notifierTracer = otel.Tracer("email-notifier")

const (
	greetingFallback = "there"
	menteeFallback   = "A mentee"
	mentorFallback   = "A mentor"
	inviterFallback  = "A program administrator"
	reviewGreeting   = "LF Mentorship team"
)

const (
	// monthLayout renders a term as the legacy acceptance and graduation emails did.
	monthLayout = "January 2006"
	// dateLayout renders a calendar date in task and graduation emails.
	dateLayout = "January 2, 2006"
)

// supportDeskURL is the LF support desk the legacy program rejection email pointed program admins at.
const supportDeskURL = "https://jira.linuxfoundation.org/servicedesk/customer/portal/4/group/31"

// Self Serve pages the email buttons open.
const (
	// selfServeMentorshipPath is the Self Serve lens where program admins, mentors, and mentees manage mentorships.
	selfServeMentorshipPath = "/mentorship"
	// selfServeAdminProgramPath, followed by a program ID, is the program admin's program page.
	selfServeAdminProgramPath = selfServeMentorshipPath + "/admin/"
	// selfServeProgramReviewPath, followed by a program ID, is where LF staff confirm a publish or reject decision.
	selfServeProgramReviewPath = selfServeMentorshipPath + "/program-review/"
	// selfServeMentorInvitesPath is the Self Serve page where an invited mentor accepts or declines.
	selfServeMentorInvitesPath = selfServeMentorshipPath + "/mentor/invites"
	// selfServeMentorProfilePath is the mentor profile form; a mentor who already has a profile is sent on to their programs.
	selfServeMentorProfilePath = selfServeMentorshipPath + "/mentor"
	// selfServeLoginPath signs in, or signs up through the LF login page's sign-up link, then
	// opens the page in its returnTo parameter.
	selfServeLoginPath = "/login"
	// selfServeMentorOwnProfilePath is where a mentor views and edits their own profile.
	selfServeMentorOwnProfilePath = selfServeMentorshipPath + "/mentor/profile"
	// selfServeMenteeOverviewPath is the mentee's home page in Self Serve.
	selfServeMenteeOverviewPath = selfServeMentorshipPath + "/mentee/overview"
	// selfServeMenteeTasksPath is where a mentee works through their tasks.
	selfServeMenteeTasksPath = selfServeMentorshipPath + "/mentee/tasks"
)

// Values of the program-review page's decision query parameter.
const (
	reviewDecisionApprove = "approve"
	reviewDecisionReject  = "reject"
)

// Sender delivers one rendered Message.
type Sender interface {
	Send(ctx context.Context, msg Message) (Receipt, error)
}

// NotifierConfig holds link targets and staff inboxes.
type NotifierConfig struct {
	PublicSiteURL string
	SelfServeURL  string
	// ReviewInboxes are the LF staff inboxes that review submitted programs; each gets its own copy.
	ReviewInboxes []string
	// AllowedRecipients, when set, are the only addresses mail goes to; every other send is suppressed.
	AllowedRecipients []string
	// CopyInbox is the LF staff inbox sent every mentee acceptance, with the mentee's country,
	// and a copy of every other email except prerequisite reminders, with the original recipient in the subject.
	CopyInbox string
	// SendRate caps sends per second from this process, keeping bulk runs under the SES sending
	// rate that every service shares. Each API pod and the reminder job pace separately, so
	// SendRate × API pods + the job's rate must stay under that limit; 0 leaves sends unpaced.
	SendRate float64
}

// Repositories are the lookups the Notifier needs to resolve recipients and template data.
type Repositories struct {
	Users        domain.UserRepository
	Profiles     domain.UserProfileRepository
	Programs     domain.ProgramRepository
	Terms        domain.ProgramTermRepository
	Members      domain.ProgramMemberRepository
	Applications domain.ApplicationRepository
	Tasks        domain.TaskRepository
}

// Notifier implements domain.Notifier by emailing through the email service.
// Sends run in the background so they never delay or fail the triggering request.
type Notifier struct {
	sender        Sender
	repos         Repositories
	publicURL     string
	selfServeURL  string
	reviewInboxes []string
	// allowedRecipients holds lowercased addresses; nil sends to everyone.
	allowedRecipients map[string]bool
	copyInbox         string
	logger            *slog.Logger
	wg                sync.WaitGroup
	// dispatches holds one slot per notification in progress, up to maxConcurrentDispatches.
	dispatches chan struct{}
	// limiter paces every send the notifier makes, retries included.
	limiter *rate.Limiter
	// throttleBackoff is the first retry delay for a throttled send; tests shorten it.
	throttleBackoff time.Duration
	lookupTimeout   time.Duration
}

var _ domain.Notifier = (*Notifier)(nil)

// NewNotifier returns a Notifier that sends through sender.
func NewNotifier(sender Sender, repos Repositories, cfg NotifierConfig, logger *slog.Logger) *Notifier {
	limit := rate.Inf
	if cfg.SendRate > 0 {
		limit = rate.Limit(cfg.SendRate)
	}
	return &Notifier{
		sender:        sender,
		repos:         repos,
		publicURL:     strings.TrimRight(cfg.PublicSiteURL, "/"),
		selfServeURL:  strings.TrimRight(cfg.SelfServeURL, "/"),
		reviewInboxes: cfg.ReviewInboxes,
		logger:        logger,
		dispatches:    make(chan struct{}, maxConcurrentDispatches),

		allowedRecipients: recipientSet(cfg.AllowedRecipients),
		copyInbox:         cfg.CopyInbox,
		limiter:           rate.NewLimiter(limit, 1),
		throttleBackoff:   throttleRetryBase,
		lookupTimeout:     lookupTimeout,
	}
}

// recipientSet lowercases addrs for case-insensitive matching; it is nil when addrs is empty.
func recipientSet(addrs []string) map[string]bool {
	if len(addrs) == 0 {
		return nil
	}
	set := make(map[string]bool, len(addrs))
	for _, a := range addrs {
		set[strings.ToLower(a)] = true
	}
	return set
}

// recipientAllowed reports whether the lowercased addr may receive mail. A plus-addressed
// recipient (user+tag@domain) matches its listed base address, so test accounts need no listing.
func (n *Notifier) recipientAllowed(addr string) bool {
	if n.allowedRecipients == nil || n.allowedRecipients[addr] {
		return true
	}
	at := strings.LastIndex(addr, "@")
	if at < 0 {
		return false
	}
	base, _, tagged := strings.Cut(addr[:at], "+")
	return tagged && n.allowedRecipients[base+addr[at:]]
}

// Wait blocks until in-flight notifications finish or ctx ends.
func (n *Notifier) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		n.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// NotifyMentorInvited emails the invited mentor a link to accept or decline, naming the admin who invited them.
func (n *Notifier) NotifyMentorInvited(ctx context.Context, programID, userID, inviterID, token string) {
	n.dispatch(ctx, templateMentorInvited, func(ctx context.Context) ([]Message, error) {
		program, err := n.repos.Programs.GetByID(ctx, programID)
		if err != nil {
			return nil, fmt.Errorf("get program: %w", err)
		}
		user, to, err := n.recipient(ctx, userID)
		if err != nil {
			return nil, err
		}
		msg, err := render(templateMentorInvited, to, "You are invited to become a mentor for the "+subjectName(program.Name)+" mentorship program.", templateData{
			RecipientName: firstName(user),
			ProgramName:   program.Name,
			InviterName:   n.inviterName(ctx, inviterID),
			InviteURL:     n.selfServeLink(selfServeMentorInvitesPath + "?token=" + url.QueryEscape(token)),
			ProfileURL:    n.selfServeLink(selfServeMentorProfilePath),
			LFID:          deref(user.LFID),
		})
		return []Message{msg}, err
	})
}

// NotifyMentorInvitedByEmail emails an invitation to address, which no LF account uses yet. It lists
// the three steps in order: create an LF account with this address, create a mentor profile, then
// answer the invitation. The link only works for an account that uses the address.
func (n *Notifier) NotifyMentorInvitedByEmail(ctx context.Context, programID, address, inviterID, token string) {
	n.dispatch(ctx, templateMentorInvitedNoAccount, func(ctx context.Context) ([]Message, error) {
		program, err := n.repos.Programs.GetByID(ctx, programID)
		if err != nil {
			return nil, fmt.Errorf("get program: %w", err)
		}
		to := strings.TrimSpace(address)
		if to == "" {
			return nil, errors.New("email invitation has no address")
		}
		inviter := n.inviterName(ctx, inviterID)
		msg, err := render(templateMentorInvitedNoAccount, to, subjectName(inviter)+" invited you to mentor "+subjectName(program.Name), templateData{
			RecipientName: greetingFallback,
			ProgramName:   program.Name,
			ProgramURL:    n.programURL(program),
			InviterName:   inviter,
			InviteeEmail:  to,
			SignUpURL:     n.selfServeLink(selfServeLoginPath + "?returnTo=" + url.QueryEscape(selfServeMentorProfilePath)),
			ProfileURL:    n.selfServeLink(selfServeMentorProfilePath),
			InviteURL:     n.selfServeLink(selfServeMentorInvitesPath + "?token=" + url.QueryEscape(token)),
		})
		return []Message{msg}, err
	})
}

// inviterName is the inviting admin's name. The inviter is context for the mentor; an unknown or
// unnamed inviter, or a failed lookup, must not hold back the invite.
func (n *Notifier) inviterName(ctx context.Context, inviterID string) string {
	if inviterID == "" {
		return inviterFallback
	}
	inviter, err := n.user(ctx, inviterID)
	if err != nil {
		n.logger.WarnContext(ctx, "mentor inviter unavailable", "error", err)
		return inviterFallback
	}
	return fullName(inviter, inviterFallback)
}

// NotifyMentorDeclined tells the mentor a program admin declined their request.
func (n *Notifier) NotifyMentorDeclined(ctx context.Context, programID, userID string) {
	n.dispatch(ctx, templateMentorDeclined, func(ctx context.Context) ([]Message, error) {
		program, err := n.repos.Programs.GetByID(ctx, programID)
		if err != nil {
			return nil, fmt.Errorf("get program: %w", err)
		}
		user, to, err := n.recipient(ctx, userID)
		if err != nil {
			return nil, err
		}
		msg, err := render(templateMentorDeclined, to, "Your mentor request for "+subjectName(program.Name)+" was declined", templateData{
			RecipientName: firstName(user),
			ProgramName:   program.Name,
			ProgramURL:    n.programURL(program),
		})
		return []Message{msg}, err
	})
}

// NotifyMentorApproved tells the mentor a program admin approved their request.
func (n *Notifier) NotifyMentorApproved(ctx context.Context, programID, userID string) {
	n.dispatch(ctx, templateMentorApproved, func(ctx context.Context) ([]Message, error) {
		program, err := n.repos.Programs.GetByID(ctx, programID)
		if err != nil {
			return nil, fmt.Errorf("get program: %w", err)
		}
		user, to, err := n.recipient(ctx, userID)
		if err != nil {
			return nil, err
		}
		link := n.selfServeLink(selfServeMentorProfilePath)
		msg, err := render(templateMentorApproved, to, "Your mentor request for "+subjectName(program.Name)+" was approved", templateData{
			RecipientName: firstName(user),
			ProgramName:   program.Name,
			ProgramURL:    link,
			ManageURL:     link,
		})
		return []Message{msg}, err
	})
}

// NotifyAdminMentorAccepted tells every active program admin that an invited mentor accepted.
func (n *Notifier) NotifyAdminMentorAccepted(ctx context.Context, programID, userID string) {
	n.notifyAdminsOfMentor(ctx, templateAdminMentorAccepted, programID, userID, func(mentor, program string) string {
		return mentor + " accepted your invitation to become a mentor for the " + program + " mentorship project."
	})
}

// NotifyAdminMentorDeclined tells every active program admin that an invited mentor declined.
func (n *Notifier) NotifyAdminMentorDeclined(ctx context.Context, programID, userID string) {
	n.notifyAdminsOfMentor(ctx, templateAdminMentorDeclined, programID, userID, func(mentor, program string) string {
		return mentor + " declined your mentor invitation for " + program
	})
}

// NotifyAdminMentorRequested tells every active program admin that a mentor asked to join the program.
func (n *Notifier) NotifyAdminMentorRequested(ctx context.Context, programID, userID string) {
	n.notifyAdminsOfMentor(ctx, templateAdminMentorRequested, programID, userID, func(mentor, program string) string {
		return "A new mentor submitted request to join " + program + " mentorship program."
	})
}

// NotifyAdminMentorWithdrew tells every active program admin that a mentor withdrew their request to join.
func (n *Notifier) NotifyAdminMentorWithdrew(ctx context.Context, programID, userID string) {
	n.notifyAdminsOfMentor(ctx, templateAdminMentorWithdrew, programID, userID, func(mentor, program string) string {
		return mentor + " withdrew a request to join your program as a mentor."
	})
}

// notifyAdminsOfMentor tells every active program admin what a mentor did; subject builds the
// subject line from the mentor's and the program's names.
func (n *Notifier) notifyAdminsOfMentor(ctx context.Context, name, programID, userID string, subject func(mentor, program string) string) {
	n.dispatch(ctx, name, func(ctx context.Context) ([]Message, error) {
		program, err := n.repos.Programs.GetByID(ctx, programID)
		if err != nil {
			return nil, fmt.Errorf("get program: %w", err)
		}
		mentor, err := n.user(ctx, userID)
		if err != nil {
			return nil, fmt.Errorf("get mentor: %w", err)
		}
		admins, err := n.activeAdmins(ctx, program.ID, name)
		if err != nil {
			return nil, err
		}
		mentorName := fullName(mentor, mentorFallback)
		return adminMessages(admins, name, subject(subjectName(mentorName), subjectName(program.Name)), templateData{
			ProgramName: program.Name,
			ManageURL:   n.adminProgramURL(program.ID),
			MentorName:  mentorName,
			MentorEmail: n.mentorEmail(ctx, programID, mentor),
		})
	})
}

// mentorEmail is the address on the mentor's program_members row, which records the email the
// mentor asked or was invited with, falling back to their account email. A mentor-role
// application has no member row, and a failed lookup must not hold back the notice.
func (n *Notifier) mentorEmail(ctx context.Context, programID string, mentor *models.User) string {
	member, err := n.repos.Members.FindByProgramUserAndType(ctx, programID, mentor.ID, models.MemberTypeMentor)
	switch {
	case err == nil:
		if email := strings.TrimSpace(deref(member.Email)); email != "" {
			return email
		}
	case !errors.Is(err, domain.ErrProgramMemberNotFound):
		n.logger.WarnContext(ctx, "mentor member email unavailable", "user_id", mentor.ID, "error", err)
	}
	return strings.TrimSpace(deref(mentor.Email))
}

// NotifyProgramSubmitted tells every active program admin their program is in review, and the
// LF staff review inbox that it awaits a decision.
func (n *Notifier) NotifyProgramSubmitted(ctx context.Context, programID, submitterID string) {
	n.dispatch(ctx, templateProgramSubmitted, func(ctx context.Context) ([]Message, error) {
		program, err := n.repos.Programs.GetByID(ctx, programID)
		if err != nil {
			return nil, fmt.Errorf("get program: %w", err)
		}
		admins, err := n.activeAdmins(ctx, program.ID, templateProgramSubmitted)
		if err != nil {
			return nil, err
		}
		return adminMessages(admins, templateProgramSubmitted, "Your submission to the LFX Mentorship is pending approval.", templateData{
			ProgramName: program.Name,
			ManageURL:   n.adminProgramURL(program.ID),
		})
	})
	n.dispatch(ctx, templateProgramReview, func(ctx context.Context) ([]Message, error) {
		program, err := n.repos.Programs.GetByID(ctx, programID)
		if err != nil {
			return nil, fmt.Errorf("get program: %w", err)
		}
		data := templateData{
			RecipientName: reviewGreeting,
			ProgramName:   program.Name,
			ProgramURL:    n.programReviewURL(program.ID, ""),
			ApproveURL:    n.programReviewURL(program.ID, reviewDecisionApprove),
			RejectURL:     n.programReviewURL(program.ID, reviewDecisionReject),
		}
		// The submitter is context for the reviewer; a failed lookup must not hold back the notice.
		if submitterID != "" {
			submitter, err := n.user(ctx, submitterID)
			if err != nil {
				n.logger.WarnContext(ctx, "program submitter unavailable", "user_id", submitterID, "error", err)
			} else {
				data.SubmitterName = fullName(submitter, deref(submitter.LFID))
				data.SubmitterEmail = strings.TrimSpace(deref(submitter.Email))
			}
		}
		msgs := make([]Message, 0, len(n.reviewInboxes))
		for _, to := range n.reviewInboxes {
			msg, err := render(templateProgramReview, to, "LFX Mentorship program submission is pending your review.", data)
			if err != nil {
				return nil, err
			}
			msgs = append(msgs, msg)
		}
		return msgs, nil
	})
}

// NotifyProgramDecided tells every active program admin their program was published or rejected.
func (n *Notifier) NotifyProgramDecided(ctx context.Context, programID string, status models.ProgramStatus) {
	var name, subject string
	switch status {
	case models.ProgramStatusPublished:
		name, subject = templateProgramApproved, "Your submission for the LFX Mentorship has been approved."
	case models.ProgramStatusRejected:
		name, subject = templateProgramRejected, "Your program submission to the LFX Mentorship was rejected."
	default:
		n.logger.WarnContext(ctx, "program decision has no email", "program_id", programID, "status", status)
		return
	}
	n.dispatch(ctx, name, func(ctx context.Context) ([]Message, error) {
		program, err := n.repos.Programs.GetByID(ctx, programID)
		if err != nil {
			return nil, fmt.Errorf("get program: %w", err)
		}
		admins, err := n.activeAdmins(ctx, program.ID, name)
		if err != nil {
			return nil, err
		}
		return adminMessages(admins, name, subject, templateData{
			ProgramName: program.Name,
			ManageURL:   n.adminProgramURL(program.ID),
			SupportURL:  supportDeskURL,
		})
	})
}

// NotifyProgramUpdated confirms to the editor that their changes to the program were saved.
func (n *Notifier) NotifyProgramUpdated(ctx context.Context, programID, editorID string) {
	n.dispatch(ctx, templateProgramUpdated, func(ctx context.Context) ([]Message, error) {
		program, err := n.repos.Programs.GetByID(ctx, programID)
		if err != nil {
			return nil, fmt.Errorf("get program: %w", err)
		}
		user, to, err := n.recipient(ctx, editorID)
		if err != nil {
			return nil, err
		}
		msg, err := render(templateProgramUpdated, to, "Your update was successful.", templateData{
			RecipientName: firstName(user),
			ProgramName:   program.Name,
			ManageURL:     n.adminProgramURL(program.ID),
		})
		return []Message{msg}, err
	})
}

// NotifyProfileCreated welcomes a user who created their mentor or mentee profile.
func (n *Notifier) NotifyProfileCreated(ctx context.Context, userID string, profileType models.UserProfileType) {
	var name, subject string
	switch profileType {
	case models.UserProfileTypeMentor:
		name, subject = templateMentorProfileCreated, "Your LFX Mentorship mentor profile was successfully created."
	case models.UserProfileTypeMentee:
		name, subject = templateMenteeProfileCreated, "Your LFX Mentorship mentee profile was successfully created."
	default:
		n.logger.WarnContext(ctx, "profile type has no email", "profile_type", profileType)
		return
	}
	n.dispatch(ctx, name, func(ctx context.Context) ([]Message, error) {
		user, to, err := n.recipient(ctx, userID)
		if err != nil {
			return nil, err
		}
		msg, err := render(name, to, subject, templateData{
			RecipientName: firstName(user),
			ManageURL:     n.selfServeLink(selfServeMentorOwnProfilePath),
			ProgramURL:    n.publicURL + "/programs",
		})
		return []Message{msg}, err
	})
}

// NotifyAdminTasksSubmitted tells every active program admin that a mentee's application is ready for review.
func (n *Notifier) NotifyAdminTasksSubmitted(ctx context.Context, applicationID string) {
	n.dispatch(ctx, templateAdminTasksSubmitted, func(ctx context.Context) ([]Message, error) {
		app, term, program, err := n.applicationContext(ctx, applicationID)
		if err != nil {
			return nil, err
		}
		mentee, err := n.user(ctx, app.UserID)
		if err != nil {
			return nil, fmt.Errorf("get mentee: %w", err)
		}
		admins, err := n.activeAdmins(ctx, program.ID, templateAdminTasksSubmitted)
		if err != nil {
			return nil, err
		}
		return adminMessages(admins, templateAdminTasksSubmitted, "A new mentee submitted application to join "+subjectName(program.Name)+" mentorship program.", templateData{
			ProgramName: program.Name,
			ManageURL:   n.adminProgramURL(program.ID),
			TermName:    term.Name,
			MenteeName:  fullName(mentee, menteeFallback),
		})
	})
}

// NotifyMenteeAccepted congratulates the mentee and tells every active program admin and HR.
func (n *Notifier) NotifyMenteeAccepted(ctx context.Context, applicationID, attendanceType string) {
	attendance := attendanceLabel(models.AttendanceType(attendanceType))
	n.dispatch(ctx, templateMenteeAccepted, func(ctx context.Context) ([]Message, error) {
		app, term, program, err := n.applicationContext(ctx, applicationID)
		if err != nil {
			return nil, err
		}
		user, to, err := n.recipient(ctx, app.UserID)
		if err != nil {
			return nil, err
		}
		msg, err := render(templateMenteeAccepted, to, "Congratulations! You were accepted to "+subjectName(program.Name)+" mentorship program.", templateData{
			RecipientName:  firstName(user),
			ProgramName:    program.Name,
			ManageURL:      n.selfServeLink(selfServeMenteeOverviewPath),
			TermName:       term.Name,
			AttendanceType: attendance,
		})
		return []Message{msg}, err
	})
	n.dispatch(ctx, templateAdminMenteeAccepted, func(ctx context.Context) ([]Message, error) {
		app, term, program, err := n.applicationContext(ctx, applicationID)
		if err != nil {
			return nil, err
		}
		mentee, err := n.user(ctx, app.UserID)
		if err != nil {
			return nil, fmt.Errorf("get mentee: %w", err)
		}
		menteeName := fullName(mentee, menteeFallback)
		subject := "A new mentee was accepted to " + subjectName(program.Name) + " mentorship program."
		admins, err := n.activeAdmins(ctx, program.ID, templateAdminMenteeAccepted)
		if err != nil {
			return nil, err
		}
		data := templateData{
			ProgramName:    program.Name,
			ManageURL:      n.selfServeLink(selfServeMentorshipPath),
			TermStart:      termDate(term.StartDateTime, monthLayout),
			TermEnd:        termDate(term.EndDateTime, monthLayout),
			MenteeName:     menteeName,
			MenteeEmail:    strings.TrimSpace(deref(mentee.Email)),
			AttendanceType: attendance,
			ProgramAdmins:  adminContacts(admins),
		}
		msgs, err := adminMessages(admins, templateAdminMenteeAccepted, subject, data)
		if err != nil {
			return nil, err
		}
		data.MenteeCountry = n.menteeCountry(ctx, app.UserID)
		hr, err := render(templateAdminMenteeAccepted, n.copyInbox, subject, data)
		if err != nil {
			return nil, err
		}
		// HR goes first: dispatch keeps the first message per address, and a copy inbox that is
		// also an admin must still get the notice with the country of residence.
		return append([]Message{hr}, msgs...), nil
	})
}

// NotifyMenteeApplicationReceived confirms the application to the mentee and lists the prerequisite tasks to complete.
func (n *Notifier) NotifyMenteeApplicationReceived(ctx context.Context, applicationID string) {
	n.dispatch(ctx, templateMenteeApplicationReceived, func(ctx context.Context) ([]Message, error) {
		app, term, program, err := n.applicationContext(ctx, applicationID)
		if err != nil {
			return nil, err
		}
		user, to, err := n.recipient(ctx, app.UserID)
		if err != nil {
			return nil, err
		}
		tasks, err := n.prerequisiteTasks(ctx, app.ID, term, false)
		if err != nil {
			return nil, err
		}
		link := selfServeMenteeOverviewPath
		if len(tasks) > 0 {
			link = selfServeMenteeTasksPath
		}
		msg, err := render(templateMenteeApplicationReceived, to, "Your application to "+subjectName(program.Name)+" mentorship program was received.", templateData{
			RecipientName: firstName(user),
			ProgramName:   program.Name,
			ManageURL:     n.selfServeLink(link),
			Tasks:         tasks,
		})
		return []Message{msg}, err
	})
}

// NotifyMenteePrerequisiteReminder reminds the mentee of the prerequisite tasks they have not yet
// submitted, as the legacy reminder job did. It sends nothing when every prerequisite is submitted.
func (n *Notifier) NotifyMenteePrerequisiteReminder(ctx context.Context, applicationID string) {
	n.dispatch(ctx, templateMenteePrerequisiteReminder, func(ctx context.Context) ([]Message, error) {
		app, term, program, err := n.applicationContext(ctx, applicationID)
		if err != nil {
			return nil, err
		}
		tasks, err := n.prerequisiteTasks(ctx, app.ID, term, true)
		if err != nil || len(tasks) == 0 {
			return nil, err
		}
		user, to, err := n.recipient(ctx, app.UserID)
		if err != nil {
			return nil, err
		}
		msg, err := render(templateMenteePrerequisiteReminder, to, "Complete your prerequisite tasks for "+subjectName(program.Name), templateData{
			RecipientName:      firstName(user),
			ProgramName:        program.Name,
			TermName:           term.Name,
			ApplicationEndDate: termDate(term.ApplicationEndDate, dateLayout),
			ManageURL:          n.selfServeLink(selfServeMenteeTasksPath),
			Tasks:              tasks,
		})
		return []Message{msg}, err
	})
}

// prerequisiteTasks lists the application's named prerequisite tasks, only those still to submit
// when pendingOnly is set. A task without its own due date is due when the term's applications close.
func (n *Notifier) prerequisiteTasks(ctx context.Context, applicationID string, term *models.ProgramTerm, pendingOnly bool) ([]taskItem, error) {
	tasks, err := n.applicationTasks(ctx, applicationID)
	if err != nil {
		return nil, err
	}
	applicationEnd := termDate(term.ApplicationEndDate, dateLayout)
	var items []taskItem
	for _, task := range tasks {
		if task.Category == nil || *task.Category != models.TaskCategoryPrerequisite {
			continue
		}
		if pendingOnly && (task.Status == models.TaskStatusSubmitted || task.Status == models.TaskStatusComplete) {
			continue
		}
		name := strings.TrimSpace(deref(task.Name))
		if name == "" {
			continue
		}
		due := dueDate(task.DueDate)
		if due == "" {
			due = applicationEnd
		}
		items = append(items, taskItem{Name: name, DueDate: due})
	}
	return items, nil
}

// NotifyMenteeDeclined tells the mentee their application was declined.
func (n *Notifier) NotifyMenteeDeclined(ctx context.Context, applicationID string) {
	n.dispatch(ctx, templateMenteeDeclined, func(ctx context.Context) ([]Message, error) {
		app, _, program, err := n.applicationContext(ctx, applicationID)
		if err != nil {
			return nil, err
		}
		user, to, err := n.recipient(ctx, app.UserID)
		if err != nil {
			return nil, err
		}
		msg, err := render(templateMenteeDeclined, to, "Your application to "+subjectName(program.Name)+" mentorship wasn't accepted.", templateData{
			RecipientName: firstName(user),
			ProgramName:   program.Name,
			ManageURL:     n.selfServeLink(selfServeMenteeOverviewPath),
		})
		return []Message{msg}, err
	})
}

// NotifyMenteeWithdrawn confirms the withdrawal to the mentee and tells every active program admin.
func (n *Notifier) NotifyMenteeWithdrawn(ctx context.Context, applicationID string) {
	n.dispatch(ctx, templateMenteeWithdrawn, func(ctx context.Context) ([]Message, error) {
		app, _, program, err := n.applicationContext(ctx, applicationID)
		if err != nil {
			return nil, err
		}
		user, to, err := n.recipient(ctx, app.UserID)
		if err != nil {
			return nil, err
		}
		msg, err := render(templateMenteeWithdrawn, to, "Your application to "+subjectName(program.Name)+" mentorship program was withdrawn.", templateData{
			RecipientName: firstName(user),
			ProgramName:   program.Name,
			ManageURL:     n.selfServeLink(selfServeMenteeOverviewPath),
		})
		return []Message{msg}, err
	})
	n.dispatch(ctx, templateAdminMenteeWithdrawn, func(ctx context.Context) ([]Message, error) {
		app, term, program, err := n.applicationContext(ctx, applicationID)
		if err != nil {
			return nil, err
		}
		mentee, err := n.user(ctx, app.UserID)
		if err != nil {
			return nil, fmt.Errorf("get mentee: %w", err)
		}
		admins, err := n.activeAdmins(ctx, program.ID, templateAdminMenteeWithdrawn)
		if err != nil {
			return nil, err
		}
		menteeName := fullName(mentee, menteeFallback)
		return adminMessages(admins, templateAdminMenteeWithdrawn, "A mentee application to "+subjectName(program.Name)+" mentorship was withdrawn.", templateData{
			ProgramName: program.Name,
			ManageURL:   n.adminProgramURL(program.ID),
			TermName:    term.Name,
			MenteeName:  menteeName,
		})
	})
}

// NotifyMenteeGraduated sends the mentee a letter certifying they completed the program.
func (n *Notifier) NotifyMenteeGraduated(ctx context.Context, applicationID string) {
	n.dispatch(ctx, templateMenteeGraduated, func(ctx context.Context) ([]Message, error) {
		msg, err := n.graduationLetter(ctx, applicationID)
		if err != nil {
			return nil, err
		}
		return []Message{msg}, nil
	})
}

// SendMenteeGraduationLetter sends the mentee a new issue of their graduation letter and waits for
// the send, so the caller learns whether it went out. The copy for the copy inbox still goes in the
// background, and its failure is only logged.
func (n *Notifier) SendMenteeGraduationLetter(ctx context.Context, applicationID string) error {
	ctx, span := notifierTracer.Start(ctx, "email.send "+templateMenteeGraduated)
	defer span.End()

	lookupCtx, cancel := context.WithTimeout(ctx, n.lookupTimeout)
	msg, err := n.graduationLetter(lookupCtx, applicationID)
	cancel()
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("build graduation letter: %w", err)
	}
	if n.copyInbox != "" {
		n.dispatch(ctx, templateMenteeGraduated, func(context.Context) ([]Message, error) {
			return n.copies([]Message{msg}), nil
		})
	}
	if !n.recipientAllowed(strings.ToLower(msg.To)) {
		n.logger.InfoContext(ctx, "email notification suppressed", "notification", templateMenteeGraduated)
		return nil
	}
	receipt, err := n.send(ctx, msg)
	if err != nil {
		span.RecordError(err)
		return fmt.Errorf("%w: send graduation letter: %w", domain.ErrUpstreamUnavailable, err)
	}
	n.logger.InfoContext(ctx, "email notification sent", "notification", templateMenteeGraduated, "email_id", receipt.EmailID)
	return nil
}

// graduationLetter builds the mentee's graduation letter from current data, dated today. It links
// the mentee's public page only when that page lists the mentorship: the program is published and
// the term is not deleted.
func (n *Notifier) graduationLetter(ctx context.Context, applicationID string) (Message, error) {
	app, term, program, err := n.applicationContext(ctx, applicationID)
	if err != nil {
		return Message{}, err
	}
	user, to, err := n.recipient(ctx, app.UserID)
	if err != nil {
		return Message{}, err
	}
	mentors, err := n.mentorNames(ctx, program.ID)
	if err != nil {
		return Message{}, err
	}
	var profileURL string
	if program.Status == models.ProgramStatusPublished && term.Status != models.ProgramTermStatusDeleted {
		profileURL = n.publicURL + "/mentees/" + url.PathEscape(app.UserID)
	}
	return render(templateMenteeGraduated, to, "Congratulations! You have graduated from "+subjectName(program.Name)+" mentorship program.", templateData{
		Letter:             true,
		IssuedDate:         time.Now().UTC().Format(dateLayout),
		MenteeName:         fullName(user, deref(user.LFID)),
		ProgramName:        program.Name,
		ProgramDescription: strings.TrimSpace(deref(program.Description)),
		TermStart:          termDate(term.StartDateTime, monthLayout),
		TermEnd:            termDate(term.EndDateTime, monthLayout),
		MentorNames:        mentors,
		ProfileURL:         profileURL,
	})
}

// NotifyMenteeTaskAssigned tells the task's assignee a reviewer assigned them a task.
func (n *Notifier) NotifyMenteeTaskAssigned(ctx context.Context, taskID string) {
	n.dispatch(ctx, templateMenteeTaskAssigned, func(ctx context.Context) ([]Message, error) {
		task, err := n.repos.Tasks.GetByID(ctx, taskID)
		if err != nil {
			return nil, fmt.Errorf("get task: %w", err)
		}
		if task.ApplicationID == nil {
			return nil, fmt.Errorf("task %s has no application", taskID)
		}
		_, _, program, err := n.applicationContext(ctx, *task.ApplicationID)
		if err != nil {
			return nil, err
		}
		user, to, err := n.recipient(ctx, task.AssigneeID)
		if err != nil {
			return nil, err
		}
		msg, err := render(templateMenteeTaskAssigned, to, "You were assigned a new task for "+subjectName(program.Name)+" mentorship program.", templateData{
			RecipientName: firstName(user),
			ProgramName:   program.Name,
			ManageURL:     n.selfServeLink(selfServeMenteeTasksPath),
			TaskName:      deref(task.Name),
			TaskCreatedOn: task.CreatedOn.UTC().Format(dateLayout),
			TaskDueDate:   dueDate(task.DueDate),
		})
		return []Message{msg}, err
	})
}

// NotifyMenteeTaskChangesRequested tells the task's assignee a reviewer sent their submitted task
// back, with the reason when there is one.
func (n *Notifier) NotifyMenteeTaskChangesRequested(ctx context.Context, taskID, reason string) {
	n.dispatch(ctx, templateMenteeTaskChangesRequested, func(ctx context.Context) ([]Message, error) {
		task, err := n.repos.Tasks.GetByID(ctx, taskID)
		if err != nil {
			return nil, fmt.Errorf("get task: %w", err)
		}
		if task.ApplicationID == nil {
			return nil, fmt.Errorf("task %s has no application", taskID)
		}
		_, _, program, err := n.applicationContext(ctx, *task.ApplicationID)
		if err != nil {
			return nil, err
		}
		user, to, err := n.recipient(ctx, task.AssigneeID)
		if err != nil {
			return nil, err
		}
		msg, err := render(templateMenteeTaskChangesRequested, to, "Changes requested on your task for "+subjectName(program.Name)+" mentorship program.", templateData{
			RecipientName: firstName(user),
			ProgramName:   program.Name,
			ManageURL:     n.selfServeLink(selfServeMenteeTasksPath),
			TaskName:      deref(task.Name),
			TaskDueDate:   dueDate(task.DueDate),
			Reason:        reason,
		})
		return []Message{msg}, err
	})
}

// menteeCountry returns the country of residence on the user's mentee profile, or "" when unknown.
// HR uses it for stipend verification; a failed lookup must not hold back the notice.
func (n *Notifier) menteeCountry(ctx context.Context, userID string) string {
	profiles, _, err := n.repos.Profiles.List(ctx, models.UserProfileFilter{
		UserID:      userID,
		ProfileType: string(models.UserProfileTypeMentee),
		Limit:       1,
	})
	if err != nil {
		n.logger.WarnContext(ctx, "mentee country unavailable", "user_id", userID, "error", err)
		return ""
	}
	if len(profiles) == 0 || len(profiles[0].Address) == 0 {
		return ""
	}
	var address struct {
		Country string `json:"country"`
	}
	if err := json.Unmarshal(profiles[0].Address, &address); err != nil {
		n.logger.WarnContext(ctx, "mentee profile address is not an object", "user_id", userID, "error", err)
		return ""
	}
	return countryName(address.Country)
}

// countryName expands an ISO 3166-1 alpha-2 code to "English name (CODE)"; the code keeps it
// unambiguous where CLDR names differ from the legacy table. Any other value is returned as stored.
func countryName(country string) string {
	country = strings.TrimSpace(country)
	if len(country) != 2 {
		return country
	}
	region, err := language.ParseRegion(country)
	if err != nil || !region.IsCountry() {
		return country
	}
	return display.English.Regions().Name(region) + " (" + region.String() + ")"
}

// dispatch resolves and sends a notification in the background, logging any failure.
func (n *Notifier) dispatch(ctx context.Context, notification string, build func(context.Context) ([]Message, error)) {
	// The triggering request's context is cancelled when it returns; keep its values (trace) only.
	ctx = context.WithoutCancel(ctx)
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		// The deadline starts once a slot is free, so a queued notification is not timed out for waiting.
		n.dispatches <- struct{}{}
		defer func() { <-n.dispatches }()
		// Chi's recoverer does not cover this goroutine; a panic here would take down the API.
		defer func() {
			if r := recover(); r != nil {
				n.logger.ErrorContext(ctx, "email notification panicked", "notification", notification, "panic", r)
			}
		}()
		ctx, span := notifierTracer.Start(ctx, "email.notify "+notification)
		defer span.End()

		lookupCtx, cancel := context.WithTimeout(ctx, n.lookupTimeout)
		msgs, err := build(lookupCtx)
		cancel()
		if err != nil {
			span.RecordError(err)
			n.logger.ErrorContext(ctx, "email notification not sent", "notification", notification, "error", err)
			return
		}
		if len(msgs) == 0 {
			n.logger.WarnContext(ctx, "email notification has no recipients", "notification", notification)
			return
		}
		seen := make(map[string]bool, len(msgs))
		unique := make([]Message, 0, len(msgs))
		for _, msg := range msgs {
			addr := strings.ToLower(msg.To)
			if seen[addr] {
				continue
			}
			seen[addr] = true
			unique = append(unique, msg)
		}
		slots := make(chan struct{}, sendConcurrency)
		var sends sync.WaitGroup
		if notification != templateMenteePrerequisiteReminder {
			// Reminders go out in daily bulk; copying them would double the batch against the SES rate.
			unique = append(unique, n.copies(unique)...)
		}
		for _, msg := range unique {
			if !n.recipientAllowed(strings.ToLower(msg.To)) {
				n.logger.InfoContext(ctx, "email notification suppressed", "notification", notification)
				continue
			}
			slots <- struct{}{}
			sends.Add(1)
			go func() {
				defer sends.Done()
				defer func() { <-slots }()
				defer func() {
					if r := recover(); r != nil {
						n.logger.ErrorContext(ctx, "email notification panicked", "notification", notification, "panic", r)
					}
				}()
				receipt, err := n.send(ctx, msg)
				if err != nil {
					span.RecordError(err)
					n.logger.ErrorContext(ctx, "email notification not sent", "notification", notification, "error", err)
					return
				}
				n.logger.InfoContext(ctx, "email notification sent", "notification", notification, "email_id", receipt.EmailID)
			}()
		}
		sends.Wait()
	}()
}

// send paces msg under the notifier's send rate and retries it with exponential backoff while SES
// throttles it. Each retry waits a random time between half and all of the current delay, so
// sends throttled together do not retry together. ctx carries no deadline of its own: a send that
// has waited its turn must not expire for having waited, and the client bounds each request.
func (n *Notifier) send(ctx context.Context, msg Message) (Receipt, error) {
	delay := n.throttleBackoff
	for attempt := 1; ; attempt++ {
		if err := n.limiter.Wait(ctx); err != nil {
			return Receipt{}, fmt.Errorf("wait for send rate: %w", err)
		}
		receipt, err := n.sender.Send(ctx, msg)
		if !errors.Is(err, ErrThrottled) || attempt == throttleAttempts {
			return receipt, err
		}
		wait := delay/2 + rand.N(delay/2+1)
		n.logger.WarnContext(ctx, "email send throttled; retrying", "attempt", attempt, "retry_in", wait.String())
		select {
		case <-ctx.Done():
			return Receipt{}, fmt.Errorf("%w: %w", err, ctx.Err())
		case <-time.After(wait):
		}
		delay *= 2
	}
}

// copySubjectPrefix starts a copy's subject, followed by the original recipient and "] ".
const copySubjectPrefix = "[Sent to "

// copies returns a copy of each message for the copy inbox, naming the original recipient in the subject.
// Copies are built before the allowlist applies, so a listed copy inbox also shows suppressed mail.
func (n *Notifier) copies(msgs []Message) []Message {
	var out []Message
	for _, msg := range msgs {
		if strings.EqualFold(msg.To, n.copyInbox) {
			continue
		}
		out = append(out, Message{To: n.copyInbox, Subject: truncate(copySubjectPrefix+msg.To+"] "+msg.Subject, maxSubjectLength), HTML: msg.HTML, Text: msg.Text})
	}
	return out
}

// recipientUser is a resolved user with a usable email address.
type recipientUser struct {
	user  *models.User
	email string
}

// activeMembers lists every active member of the program with the given type.
func (n *Notifier) activeMembers(ctx context.Context, programID string, memberType models.MemberType) ([]*models.ProgramMember, error) {
	var members []*models.ProgramMember
	for {
		page, meta, err := n.repos.Members.ListByProgram(ctx, programID, models.ProgramMemberFilter{
			Limit:      pageSize,
			Offset:     len(members),
			MemberType: string(memberType),
			Status:     string(models.ProgramMemberStatusApproved),
		})
		if err != nil {
			return nil, err
		}
		members = append(members, page...)
		if len(page) == 0 || meta == nil || len(members) >= meta.Total {
			return members, nil
		}
	}
}

// applicationTasks lists every task on the application, a page at a time.
func (n *Notifier) applicationTasks(ctx context.Context, applicationID string) ([]*models.Task, error) {
	var tasks []*models.Task
	for {
		page, meta, err := n.repos.Tasks.ListByApplication(ctx, applicationID, models.TaskFilter{Limit: pageSize, Offset: len(tasks)})
		if err != nil {
			return nil, fmt.Errorf("list application tasks: %w", err)
		}
		tasks = append(tasks, page...)
		if len(page) == 0 || meta == nil || len(tasks) >= meta.Total {
			return tasks, nil
		}
	}
}

// mentorNames lists the program's active mentors by name, or LFID when unnamed. The mentor
// management listing joins each mentor's user, so this costs one query per page, not per mentor.
func (n *Notifier) mentorNames(ctx context.Context, programID string) ([]string, error) {
	var rows []*models.ProgramMentorManagementRow
	for {
		page, meta, err := n.repos.Members.ListMentorManagement(ctx, programID, models.ProgramMemberFilter{
			Limit:  mentorPageSize,
			Offset: len(rows),
			Status: string(models.ProgramMemberStatusApproved),
		})
		if err != nil {
			return nil, fmt.Errorf("list program mentors: %w", err)
		}
		rows = append(rows, page...)
		if len(page) == 0 || meta == nil || len(rows) >= meta.Total {
			break
		}
	}
	var names []string
	for _, row := range rows {
		name := strings.TrimSpace(deref(row.Name))
		if name == "" {
			name = strings.TrimSpace(deref(row.Username))
		}
		if name != "" {
			names = append(names, name)
		}
	}
	return names, nil
}

// activeAdmins resolves every active admin of the program, skipping any without an email address.
func (n *Notifier) activeAdmins(ctx context.Context, programID, notification string) ([]recipientUser, error) {
	members, err := n.activeMembers(ctx, programID, models.MemberTypeProgramAdmin)
	if err != nil {
		return nil, fmt.Errorf("list program admins: %w", err)
	}
	var admins []recipientUser
	for _, m := range members {
		user, to, err := n.recipient(ctx, m.UserID)
		if err != nil {
			n.logger.WarnContext(ctx, "skipping program admin email", "notification", notification, "user_id", m.UserID, "error", err)
			continue
		}
		admins = append(admins, recipientUser{user: user, email: to})
	}
	return admins, nil
}

// adminMessages renders one message per admin.
func adminMessages(admins []recipientUser, name, subject string, data templateData) ([]Message, error) {
	msgs := make([]Message, 0, len(admins))
	for _, admin := range admins {
		data.RecipientName = firstName(admin.user)
		msg, err := render(name, admin.email, subject, data)
		if err != nil {
			return nil, err
		}
		msgs = append(msgs, msg)
	}
	return msgs, nil
}

// adminContacts lists each admin's name and email, as the legacy acceptance notice did for HR.
func adminContacts(admins []recipientUser) []adminContact {
	contacts := make([]adminContact, 0, len(admins))
	for _, admin := range admins {
		contacts = append(contacts, adminContact{Name: fullName(admin.user, ""), Email: admin.email})
	}
	return contacts
}

// user returns userID's account, filling each missing email, given name and family name from the
// newest profile that has it: a sign-in without identity claims leaves the account's NULL while the
// profile holds what the user typed. An account with a full name needs no name parts. A failed
// profile lookup keeps what was filled so far.
func (n *Notifier) user(ctx context.Context, userID string) (*models.User, error) {
	return n.resolveUser(ctx, userID, false)
}

// resolveUser is user, except that when strict a failed profile lookup is returned rather than
// logged, so a caller that must not drop a recipient never mistakes it for a missing address.
func (n *Notifier) resolveUser(ctx context.Context, userID string, strict bool) (*models.User, error) {
	user, err := n.repos.Users.GetByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	filled := *user
	fields := []profileFallback{{&filled.Email, func(p *models.UserProfile) *string { return p.Email }}}
	if strings.TrimSpace(deref(user.Name)) == "" {
		fields = append(fields,
			profileFallback{&filled.GivenName, func(p *models.UserProfile) *string { return p.FirstName }},
			profileFallback{&filled.FamilyName, func(p *models.UserProfile) *string { return p.LastName }})
	}
	missing := func() bool {
		for _, f := range fields {
			if strings.TrimSpace(deref(*f.account)) == "" {
				return true
			}
		}
		return false
	}
	for offset := 0; missing(); {
		page, meta, err := n.repos.Profiles.List(ctx, models.UserProfileFilter{UserID: userID, Limit: profilePageSize, Offset: offset})
		if err != nil {
			if strict {
				return nil, fmt.Errorf("profile fallback for user %s: %w", userID, err)
			}
			n.logger.WarnContext(ctx, "profile fallback unavailable", "user_id", userID, "error", err)
			break
		}
		for _, p := range page {
			for _, f := range fields {
				if v := strings.TrimSpace(deref(f.profile(p))); v != "" && strings.TrimSpace(deref(*f.account)) == "" {
					*f.account = &v
				}
			}
		}
		offset += len(page)
		if len(page) == 0 || meta == nil || offset >= meta.Total {
			break
		}
	}
	return &filled, nil
}

// profileFallback pairs a user field with the profile field that fills it when it is blank.
type profileFallback struct {
	account **string
	profile func(*models.UserProfile) *string
}

func (n *Notifier) recipient(ctx context.Context, userID string) (*models.User, string, error) {
	user, err := n.user(ctx, userID)
	if err != nil {
		return nil, "", fmt.Errorf("get user %s: %w", userID, err)
	}
	to := strings.TrimSpace(deref(user.Email))
	if to == "" {
		return nil, "", fmt.Errorf("user %s has no email address", userID)
	}
	return user, to, nil
}

func (n *Notifier) applicationContext(ctx context.Context, applicationID string) (*models.Application, *models.ProgramTerm, *models.Program, error) {
	app, err := n.repos.Applications.GetByID(ctx, applicationID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("get application: %w", err)
	}
	term, err := n.repos.Terms.GetByID(ctx, app.ProgramTermID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("get program term: %w", err)
	}
	program, err := n.repos.Programs.GetByID(ctx, term.ProgramID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("get program: %w", err)
	}
	return app, term, program, nil
}

func (n *Notifier) programURL(program *models.Program) string {
	ref := program.Slug
	if ref == "" {
		ref = program.ID
	}
	return n.publicURL + "/programs/" + url.PathEscape(ref)
}

// selfServeLink is the Self Serve page at path.
func (n *Notifier) selfServeLink(path string) string {
	return n.selfServeURL + path
}

// adminProgramURL is the program admin's page for the program.
func (n *Notifier) adminProgramURL(programID string) string {
	return n.selfServeLink(selfServeAdminProgramPath + url.PathEscape(programID))
}

// programReviewURL opens the LF staff review page for the program, with decision preselected
// when it is non-empty.
func (n *Notifier) programReviewURL(programID, decision string) string {
	if decision != "" {
		decision = "?decision=" + decision
	}
	return n.selfServeLink(selfServeProgramReviewPath + url.PathEscape(programID) + decision)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// firstName is the greeting name, matching the legacy templates' FNAME.
func firstName(user *models.User) string {
	for _, s := range []*string{user.GivenName, user.Name} {
		if v := cleanName(deref(s)); v != "" {
			return v
		}
	}
	return greetingFallback
}

// fullName is the user's display name, or fallback. Names are cleaned before one is chosen, so a name
// that holds nothing but a URL scheme gives way to the next one instead of rendering as blank.
func fullName(user *models.User, fallback string) string {
	if v := cleanName(deref(user.Name)); v != "" {
		return v
	}
	var parts []string
	for _, s := range []*string{user.GivenName, user.FamilyName} {
		if v := cleanName(deref(s)); v != "" {
			parts = append(parts, v)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, " ")
	}
	return fallback
}

// termDate renders a term boundary in layout, or "" when it is unset.
func termDate(t *time.Time, layout string) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(layout)
}

// dueDate renders a task's YYYY-MM-DD due date in dateLayout; any other value is returned as stored.
func dueDate(value *string) string {
	d, err := time.Parse(time.DateOnly, deref(value))
	if err != nil {
		return deref(value)
	}
	return d.Format(dateLayout)
}

func attendanceLabel(t models.AttendanceType) string {
	switch t {
	case models.AttendanceTypeFullTime:
		return "full-time"
	case models.AttendanceTypePartTime:
		return "part-time"
	default:
		return ""
	}
}
