// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

// Package domain defines shared domain errors and repository contracts.
package domain

import "errors"

// Sentinel errors — mapped to HTTP status codes in handler/respond.go.
var (
	ErrUserNotFound          = errors.New("user not found")
	ErrUserProfileNotFound   = errors.New("user profile not found")
	ErrMenteeNotFound        = errors.New("mentee not found")
	ErrMentorNotFound        = errors.New("mentor not found")
	ErrProgramNotFound       = errors.New("program not found")
	ErrProgramTermNotFound   = errors.New("program term not found")
	ErrProgramMemberNotFound = errors.New("program member not found")
	ErrApplicationNotFound   = errors.New("application not found")
	ErrTaskNotFound          = errors.New("task not found")
	ErrFileNotFound          = errors.New("file not found")
	ErrAccountNotFound       = errors.New("LF account not found")
	ErrProjectNotFound       = errors.New("project not found")
	ErrInitiativeNotFound    = errors.New("crowdfunding initiative not found")

	ErrInvalidInput        = errors.New("invalid input")
	ErrPayloadTooLarge     = errors.New("payload too large")
	ErrUnsupportedMedia    = errors.New("unsupported media type")
	ErrRangeNotSatisfiable = errors.New("range not satisfiable")
	ErrUnauthorized        = errors.New("unauthorized")
	ErrForbidden           = errors.New("forbidden")
	ErrConflict            = errors.New("resource conflict")
	ErrEmailInUse          = errors.New("email already belongs to another user")
	ErrUpstreamUnavailable = errors.New("upstream service unavailable")
	// ErrTooManyRequests rejects a repeat of an action that is limited to once per cooldown, or an
	// upload while others hold the memory set aside for them.
	ErrTooManyRequests = errors.New("too many requests")
	// ErrWritesPaused rejects a change to a program, term or member while AUDIT_WRITES_PAUSED is
	// on during the activity log cutover.
	ErrWritesPaused = errors.New("changes are paused for maintenance")

	ErrInvalidStateTransition = errors.New("invalid state transition")
	ErrStateLocked            = errors.New("state transition blocked by guard condition")
	ErrIneligible             = errors.New("eligibility criteria not met")
)
