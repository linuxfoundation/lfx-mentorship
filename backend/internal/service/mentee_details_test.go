// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/service"
)

// menteeDetailsSvc serves one application in a role; reads counts how often the details were read.
func menteeDetailsSvc(role models.ApplicationRole, members *stubMemberRepo, detailsErr error, reads *int) *service.ApplicationService {
	repo := &stubAppRepo{
		getByID: func(_ context.Context, id string) (*models.Application, error) {
			if id != "app-1" {
				return nil, domain.ErrApplicationNotFound
			}
			return &models.Application{ID: id, ProgramTermID: "term-1", UserID: "mentee-1", Role: role, Status: models.ApplicationStatusDeclined}, nil
		},
		menteeDetails: func(_ context.Context, id string) (*models.MenteeDetails, error) {
			*reads++
			return &models.MenteeDetails{UserID: "mentee-1", Application: models.MenteeDetailsApplication{ID: id}}, detailsErr
		},
	}
	return service.NewApplicationService(repo, &stubTaskRepo{}, &stubTermRepo{}, &stubProgRepo{}, members, menteeProfiles(1), &stubNotifier{})
}

func TestApplicationService_GetMenteeDetails(t *testing.T) {
	reads := 0
	got, err := menteeDetailsSvc(models.ApplicationRoleMentee, approvedMentor(), nil, &reads).GetMenteeDetails(context.Background(), "app-1", "mentor-1")
	if err != nil {
		t.Fatalf("GetMenteeDetails: %v", err)
	}
	if got.UserID != "mentee-1" || got.Application.ID != "app-1" {
		t.Fatalf("details = %+v", got)
	}
}

func TestApplicationService_GetMenteeDetails_Refusals(t *testing.T) {
	notAReviewer := &stubMemberRepo{findActiveReviewer: func(context.Context, string, string) (*models.ProgramMember, error) {
		return nil, domain.ErrProgramMemberNotFound
	}}
	for name, tc := range map[string]struct {
		id, actor string
		role      models.ApplicationRole
		members   *stubMemberRepo
		want      error
	}{
		"unknown application": {id: "app-2", actor: "mentor-1", role: models.ApplicationRoleMentee, members: approvedMentor(), want: domain.ErrApplicationNotFound},
		"mentor application":  {id: "app-1", actor: "mentor-1", role: models.ApplicationRoleMentor, members: approvedMentor(), want: domain.ErrApplicationNotFound},
		"the applicant":       {id: "app-1", actor: "mentee-1", role: models.ApplicationRoleMentee, members: notAReviewer, want: domain.ErrForbidden},
		"no actor":            {id: "app-1", role: models.ApplicationRoleMentee, members: approvedMentor(), want: domain.ErrForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			reads := 0
			_, err := menteeDetailsSvc(tc.role, tc.members, nil, &reads).GetMenteeDetails(context.Background(), tc.id, tc.actor)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v; want %v", err, tc.want)
			}
			if reads != 0 {
				t.Fatal("the details were read for a refused request")
			}
		})
	}
}

func TestApplicationService_GetMenteeDetails_RepositoryError(t *testing.T) {
	boom, reads := errors.New("boom"), 0
	if _, err := menteeDetailsSvc(models.ApplicationRoleMentee, approvedMentor(), boom, &reads).GetMenteeDetails(context.Background(), "app-1", "mentor-1"); !errors.Is(err, boom) {
		t.Fatalf("err = %v; want it wrapped", err)
	}
}
