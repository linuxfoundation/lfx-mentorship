// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package infrastructure

import (
	"context"
	"log/slog"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

// LogNotifier is a stub Notifier that logs every notification via slog.
type LogNotifier struct {
	logger *slog.Logger
}

// NewLogNotifier returns a LogNotifier backed by logger.
func NewLogNotifier(logger *slog.Logger) *LogNotifier {
	return &LogNotifier{logger: logger}
}

// NotifyProgramSubmitted logs a program-submitted event.
func (n *LogNotifier) NotifyProgramSubmitted(ctx context.Context, programID, submitterID string) {
	n.logger.InfoContext(ctx, "notify: program submitted", "program_id", programID, "submitter_id", submitterID)
}

// NotifyProgramDecided logs a program-decided event.
func (n *LogNotifier) NotifyProgramDecided(ctx context.Context, programID string, status models.ProgramStatus) {
	n.logger.InfoContext(ctx, "notify: program decided", "program_id", programID, "status", status)
}

// NotifyProgramUpdated logs a program-updated event.
func (n *LogNotifier) NotifyProgramUpdated(ctx context.Context, programID, _ string) {
	n.logger.InfoContext(ctx, "notify: program updated", "program_id", programID)
}

// NotifyProfileCreated logs a profile-created event.
func (n *LogNotifier) NotifyProfileCreated(ctx context.Context, _ string, profileType models.UserProfileType) {
	n.logger.InfoContext(ctx, "notify: profile created", "profile_type", profileType)
}

// NotifyMentorInvited logs a mentor invitation event.
func (n *LogNotifier) NotifyMentorInvited(ctx context.Context, programID, userID, _, token string) {
	n.logger.InfoContext(ctx, "notify: mentor invited", "program_id", programID, "user_id", userID)
}

// NotifyMentorInvitedByEmail logs a mentor invitation sent to an address with no LF account.
func (n *LogNotifier) NotifyMentorInvitedByEmail(ctx context.Context, programID, _, _, _ string) {
	n.logger.InfoContext(ctx, "notify: mentor invited by email", "program_id", programID)
}

// NotifyMentorDeclined logs a mentor-declined event.
func (n *LogNotifier) NotifyMentorDeclined(ctx context.Context, programID, userID string) {
	n.logger.InfoContext(ctx, "notify: mentor declined", "program_id", programID, "user_id", userID)
}

// NotifyMentorApproved logs a mentor-approved event.
func (n *LogNotifier) NotifyMentorApproved(ctx context.Context, programID, userID string) {
	n.logger.InfoContext(ctx, "notify: mentor approved", "program_id", programID, "user_id", userID)
}

// NotifyAdminMentorDeclined logs a mentor-declined-invite event.
func (n *LogNotifier) NotifyAdminMentorDeclined(ctx context.Context, programID, userID string) {
	n.logger.InfoContext(ctx, "notify: mentor declined invite", "program_id", programID, "user_id", userID)
}

// NotifyAdminMentorAccepted logs a mentor-accepted-invite event.
func (n *LogNotifier) NotifyAdminMentorAccepted(ctx context.Context, programID, userID string) {
	n.logger.InfoContext(ctx, "notify: mentor accepted invite", "program_id", programID, "user_id", userID)
}

// NotifyAdminMentorRequested logs a mentor-requested event.
func (n *LogNotifier) NotifyAdminMentorRequested(ctx context.Context, programID, userID string) {
	n.logger.InfoContext(ctx, "notify: mentor requested", "program_id", programID, "user_id", userID)
}

// NotifyAdminMentorWithdrew logs a mentor-withdrew-request event.
func (n *LogNotifier) NotifyAdminMentorWithdrew(ctx context.Context, programID, userID string) {
	n.logger.InfoContext(ctx, "notify: mentor withdrew request", "program_id", programID, "user_id", userID)
}

// NotifyAdminTasksSubmitted logs a tasks-submitted event.
func (n *LogNotifier) NotifyAdminTasksSubmitted(ctx context.Context, applicationID string) {
	n.logger.InfoContext(ctx, "notify: all tasks submitted", "application_id", applicationID)
}

// NotifyMenteeApplicationReceived logs a mentee-application-received event.
func (n *LogNotifier) NotifyMenteeApplicationReceived(ctx context.Context, applicationID string) {
	n.logger.InfoContext(ctx, "notify: mentee application received", "application_id", applicationID)
}

// NotifyMenteeAccepted logs a mentee-accepted event.
func (n *LogNotifier) NotifyMenteeAccepted(ctx context.Context, applicationID, attendanceType string) {
	n.logger.InfoContext(ctx, "notify: mentee accepted", "application_id", applicationID, "attendance_type", attendanceType)
}

// NotifyMenteeDeclined logs a mentee-declined event.
func (n *LogNotifier) NotifyMenteeDeclined(ctx context.Context, applicationID string) {
	n.logger.InfoContext(ctx, "notify: mentee declined", "application_id", applicationID)
}

// NotifyMenteeWithdrawn logs a mentee-withdrawn event.
func (n *LogNotifier) NotifyMenteeWithdrawn(ctx context.Context, applicationID string) {
	n.logger.InfoContext(ctx, "notify: mentee withdrawn", "application_id", applicationID)
}

// NotifyMenteeGraduated logs a mentee-graduated event.
func (n *LogNotifier) NotifyMenteeGraduated(ctx context.Context, applicationID string) {
	n.logger.InfoContext(ctx, "notify: mentee graduated", "application_id", applicationID)
}

// SendMenteeGraduationLetter logs a graduation-letter resend.
func (n *LogNotifier) SendMenteeGraduationLetter(ctx context.Context, applicationID string) error {
	n.logger.InfoContext(ctx, "notify: mentee graduation letter sent again", "application_id", applicationID)
	return nil
}

// NotifyMenteeTaskAssigned logs a task-assigned event.
func (n *LogNotifier) NotifyMenteeTaskAssigned(ctx context.Context, taskID string) {
	n.logger.InfoContext(ctx, "notify: mentee task assigned", "task_id", taskID)
}

// NotifyMenteeTaskChangesRequested logs a changes-requested event; the reason is user content and
// stays out of the log.
func (n *LogNotifier) NotifyMenteeTaskChangesRequested(ctx context.Context, taskID, reason string) {
	n.logger.InfoContext(ctx, "notify: mentee task changes requested", "task_id", taskID, "has_reason", reason != "")
}

// NotifyMenteePrerequisiteReminder logs a prerequisite-reminder event.
func (n *LogNotifier) NotifyMenteePrerequisiteReminder(ctx context.Context, applicationID string) {
	n.logger.InfoContext(ctx, "notify: mentee prerequisite reminder", "application_id", applicationID)
}

// SendMenteeContactMessage logs a mentee's contact message; the message is user content and stays
// out of the log.
func (n *LogNotifier) SendMenteeContactMessage(ctx context.Context, message models.MenteeContactMessage) (int, error) {
	recipients := len(message.Mentors)
	if message.ProgramAdmin {
		recipients++
	}
	n.logger.InfoContext(ctx, "notify: mentee contact message", "application_id", message.ApplicationID,
		"mentor_count", len(message.Mentors), "program_admin", message.ProgramAdmin)
	return recipients, nil
}
