// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package domain

import (
	"context"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
)

// Notifier is a swap point for notification delivery (email, events, etc.).
type Notifier interface {
	// NotifyProgramSubmitted tells program admins their new program is in review, and the LF staff
	// review inbox that it awaits a decision.
	NotifyProgramSubmitted(ctx context.Context, programID, submitterID string)
	// NotifyProgramDecided tells program admins their program was published or rejected.
	NotifyProgramDecided(ctx context.Context, programID string, status models.ProgramStatus)
	// NotifyProgramUpdated confirms to the editor that their changes to the program were saved.
	NotifyProgramUpdated(ctx context.Context, programID, editorID string)
	// NotifyProfileCreated welcomes a user who created their mentor or mentee profile.
	NotifyProfileCreated(ctx context.Context, userID string, profileType models.UserProfileType)
	// NotifyMentorInvited emails the invited mentor a link to answer, naming inviterID as the inviter.
	NotifyMentorInvited(ctx context.Context, programID, userID, inviterID, token string)
	// NotifyMentorInvitedByEmail emails someone with no LF account yet the steps to
	// sign up and answer an invitation sent to address, naming inviterID as the inviter.
	NotifyMentorInvitedByEmail(ctx context.Context, programID, address, inviterID, token string)
	// NotifyMentorDeclined tells the mentor a program admin declined their request.
	NotifyMentorDeclined(ctx context.Context, programID, userID string)
	// NotifyMentorApproved tells the mentor a program admin approved their request.
	NotifyMentorApproved(ctx context.Context, programID, userID string)
	// NotifyAdminMentorDeclined tells program admins the mentor declined their invite.
	NotifyAdminMentorDeclined(ctx context.Context, programID, userID string)
	// NotifyAdminMentorAccepted tells program admins the mentor accepted their invite.
	NotifyAdminMentorAccepted(ctx context.Context, programID, userID string)
	// NotifyAdminMentorRequested tells program admins a mentor asked to join their program.
	NotifyAdminMentorRequested(ctx context.Context, programID, userID string)
	// NotifyAdminMentorWithdrew tells program admins a mentor withdrew their request to join.
	NotifyAdminMentorWithdrew(ctx context.Context, programID, userID string)
	NotifyAdminTasksSubmitted(ctx context.Context, applicationID string)
	// NotifyMenteeApplicationReceived confirms a mentee application and lists its prerequisite tasks.
	NotifyMenteeApplicationReceived(ctx context.Context, applicationID string)
	NotifyMenteeAccepted(ctx context.Context, applicationID, attendanceType string)
	// NotifyMenteeDeclined tells the mentee their application was declined.
	NotifyMenteeDeclined(ctx context.Context, applicationID string)
	// NotifyMenteeWithdrawn confirms the withdrawal to the mentee and tells program admins.
	NotifyMenteeWithdrawn(ctx context.Context, applicationID string)
	// NotifyMenteeGraduated sends the mentee a letter certifying they completed the program.
	NotifyMenteeGraduated(ctx context.Context, applicationID string)
	// SendMenteeGraduationLetter sends the mentee a new issue of their graduation letter, built from
	// current data, and returns once it is sent: unlike the Notify methods, it reports a failure.
	SendMenteeGraduationLetter(ctx context.Context, applicationID string) error
	// SendMenteeContactMessage emails a mentee's message to each chosen mentor and, when asked, every
	// approved Program Admin. It resolves the recipients and builds the emails before returning how
	// many recipients it addressed, and reports a failure when it cannot build them or nobody has an
	// email address. The emails then go in the background, like the Notify methods.
	SendMenteeContactMessage(ctx context.Context, message models.MenteeContactMessage) (int, error)
	// NotifyMenteeTaskAssigned tells the mentee a reviewer assigned them a task.
	NotifyMenteeTaskAssigned(ctx context.Context, taskID string)
	// NotifyMenteeTaskChangesRequested tells an accepted mentee a reviewer sent their submitted
	// task back, with the reviewer's reason when there is one ("" for none).
	NotifyMenteeTaskChangesRequested(ctx context.Context, taskID, reason string)
	// NotifyMenteePrerequisiteReminder reminds the mentee of the prerequisite tasks they have not
	// yet submitted.
	NotifyMenteePrerequisiteReminder(ctx context.Context, applicationID string)
}
