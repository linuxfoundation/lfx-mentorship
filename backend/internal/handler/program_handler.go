// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/auth"
)

type programService interface {
	GetByID(ctx context.Context, id string) (*models.Program, error)
	GetBySlug(ctx context.Context, slug string) (*models.Program, error)
	List(ctx context.Context, filter models.ProgramFilter) ([]*models.Program, *models.PaginationMeta, error)
	GetEnrollmentTemplate(ctx context.Context, programID string) (*models.ProgramEnrollmentTemplate, error)
	GetManagementSummary(ctx context.Context, programID string) (*models.ProgramManagementSummary, error)
	GetHeaderProjection(ctx context.Context, programID string) (*models.ProgramHeaderProjection, error)
	GetSubmitter(ctx context.Context, programID string) (*models.ProgramSubmitter, error)
	NameAvailable(ctx context.Context, name, excludeProgramID string) (bool, error)
	ListCatalog(ctx context.Context, filter models.ProgramFilter) ([]*models.ProgramCatalogItem, *models.PaginationMeta, error)
	GetCatalog(ctx context.Context, id string) (*models.ProgramCatalogItem, error)
	ListCatalogMentees(ctx context.Context, programID string) ([]*models.ProgramCatalogMentee, error)
	ListMine(ctx context.Context, userID string, filter models.AdministeredProgramFilter) ([]*models.AdministeredProgram, *models.PaginationMeta, error)
	ListByProject(ctx context.Context, projectUID string, includeSubprojects bool, filter models.AdministeredProgramFilter) ([]*models.AdministeredProgram, *models.PaginationMeta, error)
	Create(ctx context.Context, input models.ProgramCreateInput) (*models.Program, error)
	CreateEnrollment(ctx context.Context, input models.ProgramEnrollmentInput) (*models.Program, error)
	Update(ctx context.Context, id string, input models.ProgramUpdateInput) (*models.Program, error)
	Decide(ctx context.Context, id string, status models.ProgramStatus) (*models.Program, error)
	Hide(ctx context.Context, id string) (*models.Program, error)
	Unhide(ctx context.Context, id string) (*models.Program, error)
	Delete(ctx context.Context, id string) error
	ListSkills(ctx context.Context, programID string) ([]*models.ProgramSkill, error)
	AddSkill(ctx context.Context, programID string, input models.ProgramSkillCreateInput) (*models.ProgramSkill, error)
	DeleteSkill(ctx context.Context, programID, skillID, actorID string) error
	GetFundingStats(ctx context.Context, programID string) (*models.ProgramFundingStats, error)
	GetCategorizedTransactions(ctx context.Context, programID, categoryType string, subscriptionOnly bool, limit, offset int) (*models.ProgramCategorizedTransactions, error)
	GetProgramSponsors(ctx context.Context, programID, categoryType string, subscriptionOnly bool, aggregate bool) (*models.ProgramSponsors, error)
}

func parseAggregateParam(r *http.Request) bool {
	v, ok := r.URL.Query()["aggregate"]
	if !ok {
		return false
	}
	if len(v) == 0 {
		return true
	}
	raw := strings.ToLower(strings.TrimSpace(v[0]))
	if raw == "" {
		return true
	}
	return raw == "true" || raw == "1" || raw == "yes" || raw == "aggregate"
}

// ProgramHandler holds Chi handlers for the programs resource.
type ProgramHandler struct {
	svc programService
}

type enrollmentRequest struct {
	ProjectID        string                  `json:"projectId"`
	ProjectSlug      *string                 `json:"projectSlug"`
	ProjectName      *string                 `json:"projectName"`
	ProjectLogoURL   *string                 `json:"projectLogoUrl,omitempty"`
	Name             string                  `json:"name"`
	Description      *string                 `json:"description,omitempty"`
	RepositoryURL    *string                 `json:"repositoryUrl,omitempty"`
	WebsiteURL       *string                 `json:"websiteUrl,omitempty"`
	CodeOfConductURL *string                 `json:"codeOfConductUrl,omitempty"`
	Industry         *string                 `json:"industry,omitempty"`
	Skills           []string                `json:"skills"`
	CIIProjectID     *string                 `json:"ciiProjectId,omitempty"`
	LogoFileName     *string                 `json:"logoFileName,omitempty"`
	Terms            []enrollmentTermRequest `json:"terms"`
	Prerequisites    json.RawMessage         `json:"prerequisites,omitempty"`
	TermsAccepted    bool                    `json:"termsAccepted"`
	// AcceptMentorRequests is the "Accept mentor requests" setting; omitted means off.
	AcceptMentorRequests bool `json:"acceptMentorRequests"`
	// IsPaid is the answer to "This program pays a stipend". It is required: with a default,
	// false could also mean that nobody answered.
	IsPaid *bool `json:"isPaid"`
}

type enrollmentTermRequest struct {
	ID                   string `json:"id"`
	Name                 string `json:"name"`
	StartDate            string `json:"startDate"`
	EndDate              string `json:"endDate"`
	ApplicationStartDate string `json:"applicationStartDate"`
	ApplicationEndDate   string `json:"applicationEndDate"`
}

func enrollmentDate(value string) (*time.Time, error) {
	parsed, err := time.Parse("2006-01-02", value)
	if err != nil {
		return nil, err
	}
	return &parsed, nil
}

func enrollmentSlug(name string) string {
	var builder strings.Builder
	separator := false
	for _, value := range strings.ToLower(strings.TrimSpace(name)) {
		if unicode.IsLetter(value) || unicode.IsDigit(value) {
			builder.WriteRune(value)
			separator = false
		} else if !separator && builder.Len() > 0 {
			builder.WriteByte('-')
			separator = true
		}
	}
	return strings.Trim(builder.String(), "-")
}

// NewProgramHandler creates a ProgramHandler.
func NewProgramHandler(svc programService) *ProgramHandler {
	return &ProgramHandler{svc: svc}
}

// programLookup is the subset of programService needed to resolve a program
// from the {id} path parameter. Handlers for sub-resources of a program depend
// on this rather than the full service, so they can apply the same
// hidden-program rule without taking on the rest of the interface.
type programLookup interface {
	GetByID(ctx context.Context, id string) (*models.Program, error)
	GetBySlug(ctx context.Context, slug string) (*models.Program, error)
}

// resolveVisibleProgram loads the program named by the {programID} path
// parameter, or {id} on routes without one, which may be a UUID or a slug, and
// enforces FR-009: a program that is not published (pending review, hidden,
// rejected, archived) is a 404 for anonymous callers. A signed-in caller passed
// Heimdall's viewer check, which is how an approver previews a pending program
// in Self Serve; off the gateway, only the owner gets through. Every public
// read of a program or of one of its sub-resources must go through this, or an
// unpublished program stays reachable to anyone holding its ID.
func resolveVisibleProgram(w http.ResponseWriter, r *http.Request, svc programLookup) (*models.Program, bool) {
	program, ok := lookupProgram(w, r, svc)
	if !ok {
		return nil, false
	}
	if program.Status != models.ProgramStatusPublished {
		principal := auth.PrincipalFromContext(r.Context())
		if auth.IsGatewayPrincipal(r.Context()) && principal != nil && principal.UserID != "_anonymous" {
			return program, true
		}
		if !isProgramOwner(r, program) {
			Error(w, domain.ErrProgramNotFound)
			return nil, false
		}
	}
	return program, true
}

// lookupProgram loads the program named by the {programID} path parameter, or
// {id} on routes without one, which may be a UUID or a slug.
func lookupProgram(w http.ResponseWriter, r *http.Request, svc programLookup) (*models.Program, bool) {
	id := chi.URLParam(r, "programID")
	if id == "" {
		id = chi.URLParam(r, "id")
	}
	var (
		program *models.Program
		err     error
	)
	if _, parseErr := uuid.Parse(id); parseErr == nil {
		program, err = svc.GetByID(r.Context(), id)
		if err != nil {
			if !errors.Is(err, domain.ErrProgramNotFound) {
				Error(w, err)
				return nil, false
			}
			program, err = svc.GetBySlug(r.Context(), id)
			if err != nil {
				Error(w, err)
				return nil, false
			}
		}
	} else {
		program, err = svc.GetBySlug(r.Context(), id)
		if err != nil {
			Error(w, err)
			return nil, false
		}
	}
	return program, true
}

func isProgramOwner(r *http.Request, program *models.Program) bool {
	principal := auth.PrincipalFromContext(r.Context())
	return principal != nil && principal.UserID != "_anonymous" &&
		program.LFID != nil && *program.LFID != "" && *program.LFID == principal.Username
}

// List handles GET /v1/programs.
func (h *ProgramHandler) List(w http.ResponseWriter, r *http.Request) {
	limit, offset, ok := parsePaginationParams(w, r)
	if !ok {
		return
	}
	programs, meta, err := h.svc.List(r.Context(), models.ProgramFilter{
		Limit:  limit,
		Offset: offset,
		Status: string(models.ProgramStatusPublished),
		Search: r.URL.Query().Get("search"),
		// mentor_requests_open=true keeps the programs a mentor can ask to join now.
		MentorRequestsOpen: r.URL.Query().Get("mentor_requests_open") == "true",
	})
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusOK, map[string]any{"data": programs, "meta": meta})
}

// GetEnrollmentTemplate handles GET /v1/programs/{id}/enroll-template.
func (h *ProgramHandler) GetEnrollmentTemplate(w http.ResponseWriter, r *http.Request) {
	principal := auth.PrincipalFromContext(r.Context())
	if principal == nil {
		Error(w, domain.ErrUnauthorized)
		return
	}
	template, err := h.svc.GetEnrollmentTemplate(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusOK, template)
}

func catalogSortParam(r *http.Request) string {
	if v := r.URL.Query().Get("sort_by"); v != "" {
		return v
	}
	return r.URL.Query().Get("sortBy")
}

// ListCatalog handles GET /v1/programs/catalog.
func (h *ProgramHandler) ListCatalog(w http.ResponseWriter, r *http.Request) {
	limit, offset, ok := parsePaginationParams(w, r)
	if !ok {
		return
	}
	items, meta, err := h.svc.ListCatalog(r.Context(), models.ProgramFilter{
		Limit:           limit,
		Offset:          offset,
		Search:          r.URL.Query().Get("search"),
		Skill:           r.URL.Query().Get("skill"),
		DiscoveryStatus: r.URL.Query().Get("status"),
		SortBy:          catalogSortParam(r),
	})
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusOK, map[string]any{"data": items, "meta": meta})
}

// ListMine handles GET /v1/me/programs — the programs the caller administers.
// The user is always the principal; M2M principals have no local user and are
// rejected.
func (h *ProgramHandler) ListMine(w http.ResponseWriter, r *http.Request) {
	principal := auth.PrincipalFromContext(r.Context())
	if principal == nil || principal.IsM2M() {
		Error(w, domain.ErrUnauthorized)
		return
	}
	limit, offset, ok := parsePaginationParams(w, r)
	if !ok {
		return
	}
	programs, meta, err := h.svc.ListMine(r.Context(), principal.UserID, administeredProgramFilter(r, limit, offset))
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusOK, map[string]any{"data": programs, "meta": meta})
}

// ListByProject handles GET /v1/projects/{project_uid}/programs — every
// program of the project, and with include_subprojects=true of every project
// below it, for the people who manage them. Heimdall authorizes the caller on
// the project.
func (h *ProgramHandler) ListByProject(w http.ResponseWriter, r *http.Request) {
	limit, offset, ok := parsePaginationParams(w, r)
	if !ok {
		return
	}
	var includeSubprojects bool
	switch r.URL.Query().Get("include_subprojects") {
	case "", "false":
	case "true":
		includeSubprojects = true
	default:
		Error(w, fmt.Errorf("%w: include_subprojects must be true or false", domain.ErrInvalidInput))
		return
	}
	programs, meta, err := h.svc.ListByProject(r.Context(), chi.URLParam(r, "project_uid"), includeSubprojects, administeredProgramFilter(r, limit, offset))
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusOK, map[string]any{"data": programs, "meta": meta})
}

func administeredProgramFilter(r *http.Request, limit, offset int) models.AdministeredProgramFilter {
	return models.AdministeredProgramFilter{
		Limit:  limit,
		Offset: offset,
		Search: r.URL.Query().Get("search"),
		Status: models.AdministeredProgramStatus(r.URL.Query().Get("status")),
	}
}

// GetCatalog handles GET /v1/programs/{id}/catalog. The FR-009 gate keeps a
// pending program from anonymous callers; the service then serves only
// published and pending programs.
func (h *ProgramHandler) GetCatalog(w http.ResponseWriter, r *http.Request) {
	program, ok := resolveVisibleProgram(w, r, h.svc)
	if !ok {
		return
	}
	item, err := h.svc.GetCatalog(r.Context(), program.ID)
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusOK, item)
}

// ListCatalogMentees handles GET /v1/programs/{id}/mentees.
func (h *ProgramHandler) ListCatalogMentees(w http.ResponseWriter, r *http.Request) {
	program, ok := resolveVisibleProgram(w, r, h.svc)
	if !ok {
		return
	}
	mentees, err := h.svc.ListCatalogMentees(r.Context(), program.ID)
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusOK, map[string]any{"data": mentees})
}

// GetByID handles GET /v1/programs/{id}.
func (h *ProgramHandler) GetByID(w http.ResponseWriter, r *http.Request) {
	program, ok := resolveVisibleProgram(w, r, h.svc)
	if !ok {
		return
	}
	JSON(w, http.StatusOK, program)
}

// GetManagementSummary handles GET /v1/programs/{id}/management-summary.
func (h *ProgramHandler) GetManagementSummary(w http.ResponseWriter, r *http.Request) {
	if auth.PrincipalFromContext(r.Context()) == nil {
		Error(w, domain.ErrUnauthorized)
		return
	}
	summary, err := h.svc.GetManagementSummary(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusOK, summary)
}

// GetSubmitter handles GET /v1/programs/{id}/submitter.
func (h *ProgramHandler) GetSubmitter(w http.ResponseWriter, r *http.Request) {
	if auth.PrincipalFromContext(r.Context()) == nil {
		Error(w, domain.ErrUnauthorized)
		return
	}
	// The route takes the program UUID only; anything else would reach Postgres as an invalid uuid.
	id := chi.URLParam(r, "id")
	if uuid.Validate(id) != nil {
		Error(w, domain.ErrProgramNotFound)
		return
	}
	submitter, err := h.svc.GetSubmitter(r.Context(), id)
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusOK, submitter)
}

func (h *ProgramHandler) GetHeaderProjection(w http.ResponseWriter, r *http.Request) {
	program, ok := resolveVisibleProgram(w, r, h.svc)
	if !ok {
		return
	}
	projection, err := h.svc.GetHeaderProjection(r.Context(), program.ID)
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusOK, projection)
}

func (h *ProgramHandler) NameAvailable(w http.ResponseWriter, r *http.Request) {
	if auth.PrincipalFromContext(r.Context()) == nil {
		Error(w, domain.ErrUnauthorized)
		return
	}
	available, err := h.svc.NameAvailable(r.Context(), r.URL.Query().Get("name"), r.URL.Query().Get("exclude_program_id"))
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusOK, map[string]bool{"available": available})
}

// Decision applies a published or rejected decision to a pending program.
func (h *ProgramHandler) Decision(w http.ResponseWriter, r *http.Request) {
	if auth.PrincipalFromContext(r.Context()) == nil {
		Error(w, domain.ErrUnauthorized)
		return
	}
	var input models.ProgramUpdateInput
	if !decodeBody(w, r, &input) {
		return
	}
	if input.Status == nil {
		Error(w, fmt.Errorf("%w: status is required", domain.ErrInvalidInput))
		return
	}
	program, err := h.svc.Decide(r.Context(), chi.URLParam(r, "id"), *input.Status)
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusOK, program)
}

// Hide handles POST /v1/programs/{id}/hide — moves a published program to hidden.
func (h *ProgramHandler) Hide(w http.ResponseWriter, r *http.Request) {
	h.changeVisibility(w, r, h.svc.Hide)
}

// Unhide handles POST /v1/programs/{id}/unhide — moves a hidden program to published.
func (h *ProgramHandler) Unhide(w http.ResponseWriter, r *http.Request) {
	h.changeVisibility(w, r, h.svc.Unhide)
}

func (h *ProgramHandler) changeVisibility(w http.ResponseWriter, r *http.Request, change func(context.Context, string) (*models.Program, error)) {
	if auth.PrincipalFromContext(r.Context()) == nil {
		Error(w, domain.ErrUnauthorized)
		return
	}
	program, err := change(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusOK, program)
}

// ResolveID handles GET /v1/programs/resolve/{id}.
// It resolves either a UUID or slug to the canonical program UUID. The route is
// allow_all, so only published programs resolve for anyone but the owner.
func (h *ProgramHandler) ResolveID(w http.ResponseWriter, r *http.Request) {
	program, ok := lookupProgram(w, r, h.svc)
	if !ok {
		return
	}
	if program.Status != models.ProgramStatusPublished && !isProgramOwner(r, program) {
		Error(w, domain.ErrProgramNotFound)
		return
	}
	JSON(w, http.StatusOK, map[string]string{"id": program.ID})
}

// Create handles POST /v1/programs — requires JWT.
func (h *ProgramHandler) Create(w http.ResponseWriter, r *http.Request) {
	principal := auth.PrincipalFromContext(r.Context())
	if principal == nil {
		Error(w, domain.ErrUnauthorized)
		return
	}

	var request enrollmentRequest
	if !decodeBody(w, r, &request) {
		return
	}
	if !request.TermsAccepted {
		Error(w, fmt.Errorf("%w: terms_accepted must be true", domain.ErrInvalidInput))
		return
	}
	if request.IsPaid == nil {
		Error(w, fmt.Errorf("%w: isPaid is required", domain.ErrInvalidInput))
		return
	}
	terms := make([]models.ProgramTermCreateInput, 0, len(request.Terms))
	for _, term := range request.Terms {
		start, err := enrollmentDate(term.StartDate)
		if err != nil {
			Error(w, fmt.Errorf("%w: invalid term startDate", domain.ErrInvalidInput))
			return
		}
		end, err := enrollmentDate(term.EndDate)
		if err != nil {
			Error(w, fmt.Errorf("%w: invalid term endDate", domain.ErrInvalidInput))
			return
		}
		applicationStart, err := enrollmentDate(term.ApplicationStartDate)
		if err != nil {
			Error(w, fmt.Errorf("%w: invalid applicationStartDate", domain.ErrInvalidInput))
			return
		}
		applicationEnd, err := enrollmentDate(term.ApplicationEndDate)
		if err != nil {
			Error(w, fmt.Errorf("%w: invalid applicationEndDate", domain.ErrInvalidInput))
			return
		}
		terms = append(terms, models.ProgramTermCreateInput{ID: term.ID, Name: term.Name, Status: models.ProgramTermStatusOpen, StartDateTime: start, EndDateTime: end, ApplicationStartDate: applicationStart, ApplicationEndDate: applicationEnd})
	}
	enrollment := models.ProgramEnrollmentInput{
		Program: models.ProgramCreateInput{
			ProjectUID:           &request.ProjectID,
			ProjectSlug:          request.ProjectSlug,
			ProjectName:          request.ProjectName,
			ProjectLogoURL:       request.ProjectLogoURL,
			Name:                 request.Name,
			Slug:                 enrollmentSlug(request.Name),
			IsPaid:               *request.IsPaid,
			Description:          request.Description,
			RepoLink:             request.RepositoryURL,
			WebsiteURL:           request.WebsiteURL,
			CodeOfConduct:        request.CodeOfConductURL,
			Industry:             request.Industry,
			CIIProjectID:         request.CIIProjectID,
			TermsAndConditions:   request.TermsAccepted,
			AcceptMentorRequests: request.AcceptMentorRequests,
			LFID:                 &principal.Username,
		},
		Terms:         terms,
		Skills:        request.Skills,
		Prerequisites: request.Prerequisites,
	}
	enrollment.Program.CreatorUserID = principal.UserID

	program, err := h.svc.CreateEnrollment(r.Context(), enrollment)
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusCreated, program)
}

// Update handles PATCH /v1/programs/{id} — requires JWT.
func (h *ProgramHandler) Update(w http.ResponseWriter, r *http.Request) {
	principal := auth.PrincipalFromContext(r.Context())
	if principal == nil {
		Error(w, domain.ErrUnauthorized)
		return
	}

	id := chi.URLParam(r, "id")
	var input models.ProgramUpdateInput
	if !decodeBody(w, r, &input) {
		return
	}
	if input.Status != nil {
		Error(w, fmt.Errorf("%w: status transitions are handled by dedicated decision/hide/unhide routes", domain.ErrInvalidInput))
		return
	}
	input.EditorID = principal.UserID
	program, err := h.svc.Update(r.Context(), id, input)
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusOK, program)
}

// Delete handles DELETE /v1/programs/{id} — requires JWT.
func (h *ProgramHandler) Delete(w http.ResponseWriter, r *http.Request) {
	principal := auth.PrincipalFromContext(r.Context())
	if principal == nil {
		Error(w, domain.ErrUnauthorized)
		return
	}

	id := chi.URLParam(r, "id")
	if err := h.svc.Delete(r.Context(), id); err != nil {
		Error(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListSkills handles GET /v1/programs/{id}/skills.
func (h *ProgramHandler) ListSkills(w http.ResponseWriter, r *http.Request) {
	program, ok := resolveVisibleProgram(w, r, h.svc)
	if !ok {
		return
	}
	skills, err := h.svc.ListSkills(r.Context(), program.ID)
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusOK, map[string]any{"data": skills})
}

// AddSkill handles POST /v1/programs/{id}/skills — requires JWT.
func (h *ProgramHandler) AddSkill(w http.ResponseWriter, r *http.Request) {
	principal := auth.PrincipalFromContext(r.Context())
	if principal == nil {
		Error(w, domain.ErrUnauthorized)
		return
	}

	programID := chi.URLParam(r, "id")
	var input models.ProgramSkillCreateInput
	if !decodeBody(w, r, &input) {
		return
	}
	skill, err := h.svc.AddSkill(r.Context(), programID, input)
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusCreated, skill)
}

// DeleteSkill handles DELETE /v1/programs/{id}/skills/{skillId} — requires JWT.
func (h *ProgramHandler) DeleteSkill(w http.ResponseWriter, r *http.Request) {
	principal := auth.PrincipalFromContext(r.Context())
	if principal == nil {
		Error(w, domain.ErrUnauthorized)
		return
	}

	programID := chi.URLParam(r, "id")
	skillID := chi.URLParam(r, "skillId")
	if err := h.svc.DeleteSkill(r.Context(), programID, skillID, principal.UserID); err != nil {
		Error(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GetFundingStats handles GET /v1/programs/{id}/funding-stats.
func (h *ProgramHandler) GetFundingStats(w http.ResponseWriter, r *http.Request) {
	program, ok := resolveVisibleProgram(w, r, h.svc)
	if !ok {
		return
	}
	stats, err := h.svc.GetFundingStats(r.Context(), program.ID)
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusOK, stats)
}

// GetCategorizedTransactions handles GET /v1/programs/{id}/transactions.
func (h *ProgramHandler) GetCategorizedTransactions(w http.ResponseWriter, r *http.Request) {
	program, ok := resolveVisibleProgram(w, r, h.svc)
	if !ok {
		return
	}

	limit, offset, ok := parsePaginationParams(w, r)
	if !ok {
		return
	}
	if limit <= 0 {
		limit = 10
	} else if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}

	categoryType := strings.TrimSpace(r.URL.Query().Get("categoryType"))
	subscriptionOnly := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("subscriptionOnly")), "true")

	txns, err := h.svc.GetCategorizedTransactions(r.Context(), program.ID, categoryType, subscriptionOnly, limit, offset)
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusOK, txns)
}

// GetProgramSponsors handles GET /v1/programs/{id}/sponsors.
func (h *ProgramHandler) GetProgramSponsors(w http.ResponseWriter, r *http.Request) {
	program, ok := resolveVisibleProgram(w, r, h.svc)
	if !ok {
		return
	}

	categoryType := strings.TrimSpace(r.URL.Query().Get("categoryType"))
	subscriptionOnly := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("subscriptionOnly")), "true")
	aggregate := parseAggregateParam(r)

	sponsors, err := h.svc.GetProgramSponsors(r.Context(), program.ID, categoryType, subscriptionOnly, aggregate)
	if err != nil {
		Error(w, err)
		return
	}
	JSON(w, http.StatusOK, sponsors)
}
