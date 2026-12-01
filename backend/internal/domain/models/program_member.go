// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package models

import "time"

type ProgramMentorManagementRow struct {
	ID             string               `json:"id"`
	UserID         string               `json:"user_id"`
	Name           *string              `json:"name,omitempty"`
	Email          *string              `json:"email,omitempty"`
	Username       *string              `json:"username,omitempty"`
	AvatarURL      *string              `json:"avatar_url,omitempty"`
	Status         *ProgramMemberStatus `json:"status,omitempty"`
	CreatedOn      time.Time            `json:"created_on"`
	UpdatedOn      time.Time            `json:"updated_on"`
	ProfileCreated bool                 `json:"profile_created"`
	// PendingAccount marks an invitation sent by email to someone with no LF account yet;
	// such a row has an empty user_id and shows only its email.
	PendingAccount bool `json:"pending_account"`
}

// ProgramMemberStatus enumerates valid values for program_members.status.
// A turned-down mentor invite is "declined", matching ApplicationStatusDeclined;
// "rejected" is reserved for ProgramStatus (program moderation).
type ProgramMemberStatus string

const (
	ProgramMemberStatusInvited   ProgramMemberStatus = "invited"
	ProgramMemberStatusRequested ProgramMemberStatus = "requested"
	ProgramMemberStatusPending   ProgramMemberStatus = "pending"
	ProgramMemberStatusApproved  ProgramMemberStatus = "approved"
	ProgramMemberStatusDeclined  ProgramMemberStatus = "declined"
	ProgramMemberStatusWithdrawn ProgramMemberStatus = "withdrawn"
)

// IsValid reports whether the status value is one of the allowed enum members.
func (s ProgramMemberStatus) IsValid() bool {
	switch s {
	case ProgramMemberStatusInvited, ProgramMemberStatusRequested, ProgramMemberStatusPending,
		ProgramMemberStatusApproved, ProgramMemberStatusDeclined, ProgramMemberStatusWithdrawn:
		return true
	}
	return false
}

// MemberType enumerates valid values for program_members.member_type.
type MemberType string

const (
	MemberTypeProgramAdmin MemberType = "program_admin"
	MemberTypeMentor       MemberType = "mentor"
)

// IsValid reports whether the member type is one of the allowed enum members.
func (t MemberType) IsValid() bool {
	switch t {
	case MemberTypeProgramAdmin, MemberTypeMentor:
		return true
	}
	return false
}

// ProgramMember maps to the public.program_members table.
type ProgramMember struct {
	ID        string `json:"id"`
	ProgramID string `json:"program_id"`
	// UserID is empty for an invitation sent by email to someone with no LF account yet.
	UserID     string               `json:"user_id"`
	MemberType MemberType           `json:"member_type"`
	Status     *ProgramMemberStatus `json:"status,omitempty"`
	Email      *string              `json:"email,omitempty"`
	CreatedOn  time.Time            `json:"created_on"`
	UpdatedOn  time.Time            `json:"updated_on"`
}

// ProgramMemberCreateInput is the request body for adding a program member.
type ProgramMemberCreateInput struct {
	ID     string `json:"id"`
	UserID string `json:"user_id"`
	// LFID identifies the user instead of UserID; a person who has never signed in
	// gets a user created from their LF account.
	LFID       string     `json:"lfid,omitempty"`
	MemberType MemberType `json:"member_type"`
	// Status is set by the server when it writes the row; ProgramMemberService.Create
	// rejects a request that sets it.
	Status *ProgramMemberStatus `json:"status,omitempty"`
	// Email is stored on the member and, when neither UserID nor LFID is set, identifies the invitee's LF account.
	Email *string `json:"email,omitempty"`
	// ActorID is the caller's user ID: Create requires an active Program Admin of
	// the program, and a mentor invite email names them as the inviter. Not persisted.
	ActorID string `json:"-"`
}

// ProgramMembership is one of the caller's own program_members rows, joined to
// the program's name. It omits user_id and email: the caller already knows both.
type ProgramMembership struct {
	ID          string               `json:"id"`
	ProgramID   string               `json:"program_id"`
	ProgramName string               `json:"program_name"`
	MemberType  MemberType           `json:"member_type"`
	Status      *ProgramMemberStatus `json:"status,omitempty"`
	CreatedOn   time.Time            `json:"created_on"`
	UpdatedOn   time.Time            `json:"updated_on"`
}

// ProgramMembershipRequestInput is the request body for a mentor's own request
// to join a program. The user is always the principal, never the body.
type ProgramMembershipRequestInput struct {
	ProgramID string `json:"program_id"`
}

// ProgramMemberUpdateInput is the request body for updating a program member.
type ProgramMemberUpdateInput struct {
	Status *ProgramMemberStatus `json:"status,omitempty"`
	Email  *string              `json:"email,omitempty"`
}

// UserPrincipal is the signed-in caller who asks to mentor a program.
type UserPrincipal struct {
	LFID   string `json:"lfid"`
	UserID string `json:"user_id"`
	Email  string `json:"email"`
}

// MentorInvite is the program an open mentor invitation is for, shown to the
// invitee before they accept or decline.
type MentorInvite struct {
	ProgramID   string `json:"program_id"`
	ProgramName string `json:"program_name"`
}
