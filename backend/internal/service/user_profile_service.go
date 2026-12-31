// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/google/uuid"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
)

var userProfileSvcTracer = otel.Tracer("user-profiles-service")

// UserProfileService orchestrates user profile reads and writes.
type UserProfileService struct {
	repo     domain.UserProfileRepository
	notifier domain.Notifier
}

// NewUserProfileService returns a UserProfileService.
func NewUserProfileService(repo domain.UserProfileRepository, notifier domain.Notifier) *UserProfileService {
	return &UserProfileService{repo: repo, notifier: notifier}
}

// GetByID returns the user profile with the given ID.
func (s *UserProfileService) GetByID(ctx context.Context, id string) (*models.UserProfile, error) {
	ctx, span := userProfileSvcTracer.Start(ctx, "UserProfileService.GetByID")
	defer span.End()
	span.SetAttributes(attribute.String("profile.id", id))

	p, err := s.repo.GetByID(ctx, id)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get user profile: %w", err)
	}
	return p, nil
}

// GetBySlug returns the user profile with the given slug.
func (s *UserProfileService) GetBySlug(ctx context.Context, slug string) (*models.UserProfile, error) {
	ctx, span := userProfileSvcTracer.Start(ctx, "UserProfileService.GetBySlug")
	defer span.End()
	span.SetAttributes(attribute.String("profile.slug", slug))

	p, err := s.repo.GetBySlug(ctx, slug)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("get user profile by slug: %w", err)
	}
	return p, nil
}

// List returns a paginated list of user profiles.
func (s *UserProfileService) List(ctx context.Context, filter models.UserProfileFilter) ([]*models.UserProfile, *models.PaginationMeta, error) {
	ctx, span := userProfileSvcTracer.Start(ctx, "UserProfileService.List")
	defer span.End()

	profiles, meta, err := s.repo.List(ctx, filter)
	if err != nil {
		span.RecordError(err)
		return nil, nil, fmt.Errorf("list user profiles: %w", err)
	}
	return profiles, meta, nil
}

// Create validates input and creates a user profile.
// For mentee profiles, an eligibility gate is enforced: a user may not hold
// more than one active mentee profile.
func (s *UserProfileService) Create(ctx context.Context, input models.UserProfileCreateInput) (*models.UserProfile, error) {
	ctx, span := userProfileSvcTracer.Start(ctx, "UserProfileService.Create")
	defer span.End()

	var err error
	if input.ProfileLinks, err = withoutResumeLink(input.ProfileLinks); err != nil {
		return nil, err
	}
	if err := s.validateCreateInput(ctx, input, true); err != nil {
		return nil, err
	}
	if err := validateProfileLinks(input.ProfileLinks, nil); err != nil {
		return nil, err
	}
	if input.ID == "" {
		input.ID = uuid.New().String()
	}

	p, err := s.repo.Create(ctx, input)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("create user profile: %w", err)
	}
	s.notifier.NotifyProfileCreated(ctx, p.UserID, models.UserProfileType(p.ProfileType))
	return p, nil
}

// Upsert atomically creates or replaces a profile for one user and profile type.
func (s *UserProfileService) Upsert(ctx context.Context, input models.UserProfileCreateInput) (*models.UserProfile, bool, error) {
	ctx, span := userProfileSvcTracer.Start(ctx, "UserProfileService.Upsert")
	defer span.End()
	var err error
	if input.ProfileLinks, err = withoutResumeLink(input.ProfileLinks); err != nil {
		return nil, false, err
	}
	if err := s.validateCreateInput(ctx, input, false); err != nil {
		return nil, false, err
	}
	if err := validateProfileLinks(input.ProfileLinks, func() (json.RawMessage, error) {
		profiles, _, err := s.repo.List(ctx, models.UserProfileFilter{UserID: input.UserID, ProfileType: input.ProfileType, Limit: 1})
		if err != nil || len(profiles) == 0 {
			return nil, err
		}
		return profiles[0].ProfileLinks, nil
	}); err != nil {
		return nil, false, err
	}
	if input.ID == "" {
		input.ID = uuid.New().String()
	}
	p, inserted, err := s.repo.UpsertByUserAndType(ctx, input)
	if err != nil {
		span.RecordError(err)
		return nil, false, fmt.Errorf("upsert user profile: %w", err)
	}
	// Only a new profile is welcomed; replacing an existing one is an edit.
	if inserted {
		s.notifier.NotifyProfileCreated(ctx, p.UserID, models.UserProfileType(p.ProfileType))
	}
	return p, inserted, nil
}

func (s *UserProfileService) validateCreateInput(ctx context.Context, input models.UserProfileCreateInput, enforceUnique bool) error {
	if input.UserID == "" {
		return fmt.Errorf("%w: user_id is required", domain.ErrInvalidInput)
	}
	if err := validateProfileNames(input.FirstName, input.LastName); err != nil {
		return err
	}
	if err := validateSkillSet(input.SkillSet); err != nil {
		return err
	}
	if err := validateRichText("introduction", input.Introduction); err != nil {
		return err
	}
	if input.ProfileType == "" {
		return fmt.Errorf("%w: profile_type is required", domain.ErrInvalidInput)
	}
	if input.ProfileType != "mentor" && input.ProfileType != "mentee" {
		return fmt.Errorf("%w: profile_type must be mentor or mentee", domain.ErrInvalidInput)
	}
	if input.ProfileType == "mentee" {
		if !input.AgeEligible {
			return fmt.Errorf("%w: age eligibility must be confirmed", domain.ErrIneligible)
		}
		if !input.WorkEligible {
			return fmt.Errorf("%w: work eligibility must be confirmed", domain.ErrIneligible)
		}
		if !enforceUnique {
			return nil
		}
		count, err := s.repo.CountActiveMenteeProfiles(ctx, input.UserID)
		if err != nil {
			return fmt.Errorf("check mentee eligibility: %w", err)
		}
		if count > 0 {
			return fmt.Errorf("%w: user already has an active mentee profile", domain.ErrIneligible)
		}
	}
	return nil
}

// withoutResumeLink drops profile_links.resumeLink, since resumes are not a file class; a
// client echoing a migrated profile back still saves.
func withoutResumeLink(profileLinks json.RawMessage) (json.RawMessage, error) {
	if len(profileLinks) == 0 {
		return profileLinks, nil
	}
	var links map[string]json.RawMessage
	if err := json.Unmarshal(profileLinks, &links); err != nil {
		return nil, fmt.Errorf("%w: profile_links must be an object", domain.ErrInvalidInput)
	}
	if _, ok := links["resumeLink"]; !ok {
		return profileLinks, nil
	}
	delete(links, "resumeLink")
	return json.Marshal(links)
}

// profileLinkKeys are the profile_links keys that the public pages and Mentee details link to.
var profileLinkKeys = []string{"linkedinProfileLink", "githubProfileLink"}

// validateProfileLinks requires each link in profileLinks to be blank or a web address (see
// models.ProfileLinkURL). An invalid link that the profile already holds is let through, so a client
// that sends the stored links back can still save. stored reads those links, and is nil for a new
// profile; it is called only when a link is invalid.
func validateProfileLinks(profileLinks json.RawMessage, stored func() (json.RawMessage, error)) error {
	if len(profileLinks) == 0 {
		return nil
	}
	var links map[string]any
	if err := json.Unmarshal(profileLinks, &links); err != nil {
		return fmt.Errorf("%w: profile_links must be an object", domain.ErrInvalidInput)
	}
	var current map[string]any
	for _, key := range profileLinkKeys {
		link, isString := links[key].(string)
		if links[key] == nil || (isString && (strings.TrimSpace(link) == "" || models.ProfileLinkURL(link) != "")) {
			continue
		}
		if stored != nil && current == nil {
			raw, err := stored()
			if err != nil {
				return fmt.Errorf("get stored profile links: %w", err)
			}
			if len(raw) > 0 {
				// A stored value that is not an object holds no links to compare with.
				_ = json.Unmarshal(raw, &current)
			}
		}
		if held, ok := current[key]; !ok || !reflect.DeepEqual(held, links[key]) {
			return fmt.Errorf("%w: profile_links.%s must be an http(s) address, such as https://example.org/name", domain.ErrInvalidInput, key)
		}
	}
	return nil
}

// skillSetLists are the skill_set keys holding skill names; the public mentee and
// mentor directories read skills.
var skillSetLists = []string{"skills", "improvementSkills"}

// validateSkillSet requires skill_set to be an object whose skill lists, when
// present, are arrays of non-empty strings.
func validateSkillSet(skillSet json.RawMessage) error {
	if len(skillSet) == 0 {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(skillSet, &fields); err != nil {
		return fmt.Errorf("%w: skill_set must be an object", domain.ErrInvalidInput)
	}
	for _, key := range skillSetLists {
		raw, ok := fields[key]
		if !ok {
			continue
		}
		var skills []*string
		if err := json.Unmarshal(raw, &skills); err != nil {
			return fmt.Errorf("%w: skill_set.%s must be an array of strings", domain.ErrInvalidInput, key)
		}
		for _, skill := range skills {
			if skill == nil || strings.TrimSpace(*skill) == "" {
				return fmt.Errorf("%w: skill_set.%s must contain only non-empty strings", domain.ErrInvalidInput, key)
			}
		}
	}
	return nil
}

// Update applies changes to the user profile with the given ID.
func (s *UserProfileService) Update(ctx context.Context, id string, input models.UserProfileUpdateInput) (*models.UserProfile, error) {
	ctx, span := userProfileSvcTracer.Start(ctx, "UserProfileService.Update")
	defer span.End()
	span.SetAttributes(attribute.String("profile.id", id))

	if err := validateProfileNames(input.FirstName, input.LastName); err != nil {
		return nil, err
	}
	if err := validateSkillSet(input.SkillSet); err != nil {
		return nil, err
	}
	if err := validateRichText("introduction", input.Introduction); err != nil {
		return nil, err
	}
	var err error
	if input.ProfileLinks, err = withoutResumeLink(input.ProfileLinks); err != nil {
		return nil, err
	}
	if err := validateProfileLinks(input.ProfileLinks, func() (json.RawMessage, error) {
		profile, err := s.repo.GetByID(ctx, id)
		if err != nil {
			return nil, err
		}
		return profile.ProfileLinks, nil
	}); err != nil {
		return nil, err
	}
	p, err := s.repo.Update(ctx, id, input)
	if err != nil {
		span.RecordError(err)
		return nil, fmt.Errorf("update user profile: %w", err)
	}
	return p, nil
}

// Delete removes the user profile with the given ID.
func (s *UserProfileService) Delete(ctx context.Context, id string) error {
	ctx, span := userProfileSvcTracer.Start(ctx, "UserProfileService.Delete")
	defer span.End()
	span.SetAttributes(attribute.String("profile.id", id))

	if err := s.repo.Delete(ctx, id); err != nil {
		span.RecordError(err)
		return fmt.Errorf("delete user profile: %w", err)
	}
	return nil
}
