package api

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/mhersson/contextmatrix/internal/board"
	"github.com/mhersson/contextmatrix/internal/config"
	"github.com/mhersson/contextmatrix/internal/service"
)

// createProjectRequest is the JSON body for POST /api/projects.
type createProjectRequest struct {
	Name        string              `json:"name"`
	DisplayName string              `json:"display_name,omitempty"`
	Prefix      string              `json:"prefix"`
	Repo        string              `json:"repo,omitempty"`
	BoardsRepo  string              `json:"boards_repo,omitempty"`
	States      []string            `json:"states"`
	Types       []string            `json:"types"`
	Priorities  []string            `json:"priorities"`
	Transitions map[string][]string `json:"transitions"`
}

// updateProjectRequest is the JSON body for PUT /api/projects/{project}.
type updateProjectRequest struct {
	Repo             string                    `json:"repo,omitempty"`
	States           []string                  `json:"states"`
	Types            []string                  `json:"types"`
	Priorities       []string                  `json:"priorities"`
	Transitions      map[string][]string       `json:"transitions"`
	GitHub           *board.GitHubImportConfig `json:"github,omitempty"`
	DefaultSkills    *[]string                 `json:"default_skills,omitempty"`
	GitHubCredential *string                   `json:"github_credential"`
	RemoteExecution  *remoteExecutionUpdate    `json:"remote_execution,omitempty"`
	// Verify replaces the whole struct: omitting it preserves the current
	// config; a present object replaces it (zero value clears it on the server).
	Verify *board.VerifyConfig `json:"verify,omitempty"`
	// CardDefaults replaces the whole block like Verify: omitted preserves,
	// a present object replaces (built-in values normalize it away).
	CardDefaults *board.CardDefaults `json:"card_defaults,omitempty"`
	// POC is omitted to preserve the flag; true or false sets it.
	POC *bool `json:"poc,omitempty"`
	// KnowledgeProvider/KnowledgeScope: omitted preserves, "" clears, a value
	// sets. A provider name must be one the server configures.
	KnowledgeProvider *string `json:"knowledge_provider,omitempty"`
	KnowledgeScope    *string `json:"knowledge_scope,omitempty"`
}

// remoteExecutionUpdate is the field-level merge shape for remote_execution on
// PUT /api/projects/{project}. Each pointer is applied independently: nil
// preserves the current subfield, non-nil sets it (worker_image "" clears the
// image; chat_worker_image "" clears the chat image). Omitting the whole
// object preserves the existing config.
type remoteExecutionUpdate struct {
	WorkerImage     *string `json:"worker_image"`
	ChatWorkerImage *string `json:"chat_worker_image"`
}

// projectHandlers contains handlers for project-related endpoints.
type projectHandlers struct {
	svc        *service.CardService
	taskSkills *taskSkillsLister
	// authEnabled mirrors NewRouter's cfg.AuthService != nil signal - the
	// existing multi-vs-none-mode distinction, not a new one. When false,
	// github_credential bindings are rejected outright (fail-closed).
	authEnabled bool
	// credentialExists looks up a name in the instance credential pool; nil
	// in none mode (authEnabled is false, so it is never called).
	credentialExists func(ctx context.Context, name string) (bool, error)
	// mob supplies the seat bound card_defaults.mob_participants is checked
	// against - the same config cardHandlers uses for per-card values.
	mob config.MobConfig
	// knowledgeProviders are the configured knowledge.providers names a
	// project may bind to.
	knowledgeProviders []string
}

// listProjects handles GET /api/projects.
func (h *projectHandlers) listProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := h.svc.ListProjects(r.Context())
	if err != nil {
		handleServiceError(w, r, err)

		return
	}

	writeJSON(w, http.StatusOK, projects)
}

// getProject handles GET /api/projects/{project}.
func (h *projectHandlers) getProject(w http.ResponseWriter, r *http.Request) {
	projectName := r.PathValue("project")
	if projectName == "" {
		writeError(w, http.StatusBadRequest, ErrCodeBadRequest, "project name required", "")

		return
	}

	project, err := h.svc.GetProject(r.Context(), projectName)
	if err != nil {
		handleServiceError(w, r, err)

		return
	}

	writeJSON(w, http.StatusOK, project)
}

// getProjectUsage handles GET /api/projects/{project}/usage.
func (h *projectHandlers) getProjectUsage(w http.ResponseWriter, r *http.Request) {
	projectName := r.PathValue("project")
	if projectName == "" {
		writeError(w, http.StatusBadRequest, ErrCodeBadRequest, "project name required", "")

		return
	}

	usage, err := h.svc.AggregateUsage(r.Context(), projectName)
	if err != nil {
		handleServiceError(w, r, err)

		return
	}

	writeJSON(w, http.StatusOK, usage)
}

// getProjectDashboard handles GET /api/projects/{project}/dashboard.
func (h *projectHandlers) getProjectDashboard(w http.ResponseWriter, r *http.Request) {
	projectName := r.PathValue("project")
	if projectName == "" {
		writeError(w, http.StatusBadRequest, ErrCodeBadRequest, "project name required", "")

		return
	}

	dashboard, err := h.svc.GetDashboard(r.Context(), projectName)
	if err != nil {
		handleServiceError(w, r, err)

		return
	}

	writeJSON(w, http.StatusOK, dashboard)
}

// createProject handles POST /api/projects.
func (h *projectHandlers) createProject(w http.ResponseWriter, r *http.Request) {
	if h.authEnabled {
		if requireAdmin(w, r) == nil {
			return
		}
	}

	var req createProjectRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	if req.Name == "" && req.DisplayName == "" {
		writeError(w, http.StatusBadRequest, ErrCodeBadRequest, "name or display_name is required", "")

		return
	}

	if req.Prefix == "" {
		writeError(w, http.StatusBadRequest, ErrCodeBadRequest, "prefix is required", "")

		return
	}

	cfg, err := h.svc.CreateProject(r.Context(), service.CreateProjectInput{
		Name:        req.Name,
		DisplayName: req.DisplayName,
		Prefix:      req.Prefix,
		Repo:        req.Repo,
		BoardsRepo:  req.BoardsRepo,
		States:      req.States,
		Types:       req.Types,
		Priorities:  req.Priorities,
		Transitions: req.Transitions,
	})
	if err != nil {
		handleServiceError(w, r, err)

		return
	}

	writeJSON(w, http.StatusCreated, cfg)
}

// updateProject handles PUT /api/projects/{project}.
func (h *projectHandlers) updateProject(w http.ResponseWriter, r *http.Request) {
	if h.authEnabled {
		if requireAdmin(w, r) == nil {
			return
		}
	}

	projectName := r.PathValue("project")
	if projectName == "" {
		writeError(w, http.StatusBadRequest, ErrCodeBadRequest, "project name required", "")

		return
	}

	var req updateProjectRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	// Validate default_skills against the configured task-skills directory.
	// nil pointer = field omitted, preserve current; non-nil = replace
	// (empty list means "mount nothing").
	if req.DefaultSkills != nil && len(*req.DefaultSkills) > 0 {
		available, err := h.taskSkills.Names(r.Context())
		if err != nil {
			handleServiceError(w, r, err)

			return
		}

		if err := validateSkillsAgainstAvailable(*req.DefaultSkills, available); err != nil {
			writeError(w, http.StatusBadRequest, ErrCodeValidationError, err.Error(), "")

			return
		}
	}

	// Validate github_credential: reference-only, must resolve within the
	// instance credential pool in multi mode. In none mode a real binding is
	// rejected outright rather than silently ignored - a named-but-broken
	// credential binding must never quietly fall back to the instance
	// credential.
	if req.GitHubCredential != nil && *req.GitHubCredential != "" {
		if !h.authEnabled {
			writeError(w, http.StatusUnprocessableEntity, ErrCodeValidationError,
				"credential bindings require multi-user mode", "")

			return
		}

		exists, err := h.credentialExists(r.Context(), *req.GitHubCredential)
		if err != nil {
			handleServiceError(w, r, err)

			return
		}

		if !exists {
			writeError(w, http.StatusUnprocessableEntity, ErrCodeValidationError, "unknown credential", "")

			return
		}
	}

	// card_defaults shares the per-card mob validator so a project can never
	// hand out a seat count or phase a card could not carry itself. Guests
	// are not a project default.
	if req.CardDefaults != nil {
		if err := validMob(h.mob, req.CardDefaults.MobParticipants, req.CardDefaults.MobPhases, nil); err != nil {
			writeError(w, http.StatusUnprocessableEntity, ErrCodeValidationError, "invalid card_defaults", err.Error())

			return
		}
	}

	if req.KnowledgeProvider != nil {
		name := strings.TrimSpace(*req.KnowledgeProvider)
		if name != "" && !slices.Contains(h.knowledgeProviders, name) {
			writeError(w, http.StatusUnprocessableEntity, ErrCodeValidationError, "unknown knowledge provider", "")

			return
		}
	}

	var remoteExecution *service.RemoteExecutionUpdate
	if req.RemoteExecution != nil {
		remoteExecution = &service.RemoteExecutionUpdate{
			WorkerImage:     req.RemoteExecution.WorkerImage,
			ChatWorkerImage: req.RemoteExecution.ChatWorkerImage,
		}
	}

	cfg, err := h.svc.UpdateProject(r.Context(), projectName, service.UpdateProjectInput{
		Repo:             req.Repo,
		Verify:           req.Verify,
		States:           req.States,
		Types:            req.Types,
		Priorities:       req.Priorities,
		Transitions:      req.Transitions,
		GitHub:           req.GitHub,
		DefaultSkills:    req.DefaultSkills,
		GitHubCredential: req.GitHubCredential,
		RemoteExecution:  remoteExecution,
		CardDefaults:     req.CardDefaults,
		POC:              req.POC,

		KnowledgeProvider: req.KnowledgeProvider,
		KnowledgeScope:    req.KnowledgeScope,
	})
	if err != nil {
		handleServiceError(w, r, err)

		return
	}

	writeJSON(w, http.StatusOK, cfg)
}

// recalculateCostsRequest is the JSON body for POST /api/projects/{project}/recalculate-costs.
type recalculateCostsRequest struct {
	DefaultModel string `json:"default_model"`
}

// recalculateCostsResponse is the JSON response for POST /api/projects/{project}/recalculate-costs.
type recalculateCostsResponse struct {
	CardsUpdated          int     `json:"cards_updated"`
	TotalCostRecalculated float64 `json:"total_cost_recalculated"`
}

// recalculateCosts handles POST /api/projects/{project}/recalculate-costs: it
// re-prices metered estimates and prices unpriced usage whose model now has a
// price; actual costs are never re-priced, subscription buckets never change.
func (h *projectHandlers) recalculateCosts(w http.ResponseWriter, r *http.Request) {
	if h.authEnabled {
		if requireAdmin(w, r) == nil {
			return
		}
	}

	projectName := r.PathValue("project")
	if projectName == "" {
		writeError(w, http.StatusBadRequest, ErrCodeBadRequest, "project name required", "")

		return
	}

	var req recalculateCostsRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	if req.DefaultModel == "" {
		writeError(w, http.StatusBadRequest, ErrCodeBadRequest, "default_model is required", "")

		return
	}

	result, err := h.svc.RecalculateCosts(r.Context(), projectName, req.DefaultModel)
	if err != nil {
		handleServiceError(w, r, err)

		return
	}

	writeJSON(w, http.StatusOK, recalculateCostsResponse{
		CardsUpdated:          result.CardsUpdated,
		TotalCostRecalculated: result.TotalCostRecalculated,
	})
}

// deleteProject handles DELETE /api/projects/{project}.
func (h *projectHandlers) deleteProject(w http.ResponseWriter, r *http.Request) {
	if h.authEnabled {
		if requireAdmin(w, r) == nil {
			return
		}
	}

	projectName := r.PathValue("project")
	if projectName == "" {
		writeError(w, http.StatusBadRequest, ErrCodeBadRequest, "project name required", "")

		return
	}

	if err := h.svc.DeleteProject(r.Context(), projectName); err != nil {
		handleServiceError(w, r, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}
