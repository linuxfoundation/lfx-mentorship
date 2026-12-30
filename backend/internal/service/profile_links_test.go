// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/service"
)

// saveProfileLinks are the three profile writes, each sending links.
func saveProfileLinks(svc *service.UserProfileService, links string) map[string]func() error {
	ctx := context.Background()
	create := models.UserProfileCreateInput{UserID: "u1", ProfileType: "mentor", ProfileLinks: json.RawMessage(links)}
	return map[string]func() error{
		"create": func() error {
			_, err := svc.Create(ctx, create)
			return err
		},
		"upsert": func() error {
			_, _, err := svc.Upsert(ctx, create)
			return err
		},
		"update": func() error {
			_, err := svc.Update(ctx, "prof1", models.UserProfileUpdateInput{ProfileLinks: json.RawMessage(links)})
			return err
		},
	}
}

func TestProfileLinksMustBeWebAddresses(t *testing.T) {
	for links, field := range map[string]string{
		`{"githubProfileLink":"https://github.com/x"}`:                  "",
		`{"githubProfileLink":"http://github.com/x"}`:                   "",
		`{"githubProfileLink":"github.com/x"}`:                          "",
		`{"githubProfileLink":"","linkedinProfileLink":" "}`:            "",
		`{"githubProfileLink":null}`:                                    "",
		`{"other":"javascript:alert(1)"}`:                               "",
		`null`:                                                          "",
		`{"githubProfileLink":"javascript:alert(1)"}`:                   "profile_links.githubProfileLink",
		`{"linkedinProfileLink":"data:text/html,x"}`:                    "profile_links.linkedinProfileLink",
		`{"linkedinProfileLink":"https://"}`:                            "profile_links.linkedinProfileLink",
		`{"githubProfileLink":"alice"}`:                                 "profile_links.githubProfileLink",
		`{"githubProfileLink":1}`:                                       "profile_links.githubProfileLink",
		`{"githubProfileLink":{"url":"https://github.com/x"}}`:          "profile_links.githubProfileLink",
		`{"githubProfileLink":"github.com/x","linkedinProfileLink":[]}`: "profile_links.linkedinProfileLink",
	} {
		for name, save := range saveProfileLinks(newUserProfileSvc(&stubUserProfileRepo{}), links) {
			err := save()
			if field == "" && err != nil {
				t.Errorf("%s %s: err = %v; want it saved", name, links, err)
			}
			if field != "" && (!errors.Is(err, domain.ErrInvalidInput) || !strings.Contains(err.Error(), field)) {
				t.Errorf("%s %s: err = %v; want ErrInvalidInput naming %s", name, links, err, field)
			}
		}
	}
}

// Self Serve sends the stored links back when it syncs the LFX profile, so an old invalid link must
// not block the save; changing it to another invalid one, or adding one, must.
func TestStoredInvalidProfileLinkCanBeSentBack(t *testing.T) {
	stored := &models.UserProfile{ID: "prof1", ProfileLinks: json.RawMessage(`{"linkedinProfileLink": "see my CV", "githubProfileLink": "https://github.com/x"}`)}
	repo := &stubUserProfileRepo{
		getByID: func(context.Context, string) (*models.UserProfile, error) { return stored, nil },
		list: func(_ context.Context, f models.UserProfileFilter) ([]*models.UserProfile, *models.PaginationMeta, error) {
			if f.UserID != "u1" || f.ProfileType != "mentor" {
				t.Errorf("stored links read with %+v; want the caller's profile of that type", f)
			}
			return []*models.UserProfile{stored}, &models.PaginationMeta{}, nil
		},
	}
	for links, saved := range map[string]bool{
		`{"linkedinProfileLink":"see my CV","githubProfileLink":"https://github.com/new"}`:    true,
		`{"linkedinProfileLink":"javascript:alert(1)"}`:                                       false,
		`{"linkedinProfileLink":"see my CV","githubProfileLink":"javascript:alert(1)"}`:       false,
		`{"linkedinProfileLink":"https://linkedin.com/in/x","githubProfileLink":"see my CV"}`: false,
	} {
		saves := saveProfileLinks(newUserProfileSvc(repo), links)
		for _, name := range []string{"upsert", "update"} {
			err := saves[name]()
			if saved && err != nil {
				t.Errorf("%s %s: err = %v; want it saved", name, links, err)
			}
			if !saved && !errors.Is(err, domain.ErrInvalidInput) {
				t.Errorf("%s %s: err = %v; want ErrInvalidInput", name, links, err)
			}
		}
		// A new profile holds no links yet.
		if err := saves["create"](); !errors.Is(err, domain.ErrInvalidInput) {
			t.Errorf("create %s: err = %v; want ErrInvalidInput", links, err)
		}
	}
}

func TestProfileLinksStoredReadErrorIsReturned(t *testing.T) {
	boom := errors.New("boom")
	repo := &stubUserProfileRepo{
		getByID: func(context.Context, string) (*models.UserProfile, error) { return nil, domain.ErrUserProfileNotFound },
		list: func(context.Context, models.UserProfileFilter) ([]*models.UserProfile, *models.PaginationMeta, error) {
			return nil, nil, boom
		},
	}
	saves := saveProfileLinks(newUserProfileSvc(repo), `{"githubProfileLink":"alice"}`)
	if err := saves["update"](); !errors.Is(err, domain.ErrUserProfileNotFound) {
		t.Errorf("update err = %v; want ErrUserProfileNotFound", err)
	}
	if err := saves["upsert"](); !errors.Is(err, boom) {
		t.Errorf("upsert err = %v; want the read error", err)
	}
}
