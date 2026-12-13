// Package api provides HTTP handlers for the ContextMatrix REST API.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	protocol "github.com/mhersson/contextmatrix-protocol"
	"github.com/mhersson/contextmatrix/internal/auth"
	"github.com/mhersson/contextmatrix/internal/backend"
	"github.com/mhersson/contextmatrix/internal/backend/sessionlog"
	"github.com/mhersson/contextmatrix/internal/board"
	"github.com/mhersson/contextmatrix/internal/chat"
	"github.com/mhersson/contextmatrix/internal/config"
	"github.com/mhersson/contextmatrix/internal/ctxlog"
	"github.com/mhersson/contextmatrix/internal/events"
	"github.com/mhersson/contextmatrix/internal/githubauth"
	"github.com/mhersson/contextmatrix/internal/images"
	"github.com/mhersson/contextmatrix/internal/lock"
	mcpserver "github.com/mhersson/contextmatrix/internal/mcp"
	"github.com/mhersson/contextmatrix/internal/metrics"
	"github.com/mhersson/contextmatrix/internal/playbookrun"
	"github.com/mhersson/contextmatrix/internal/sentinel"
	"github.com/mhersson/contextmatrix/internal/service"
	"github.com/mhersson/contextmatrix/internal/storage"
)

// maxRequestBodySize caps every inbound request body. MCP card payloads are
// the largest legitimate input, so the global cap is sized to that envelope.
const maxRequestBodySize = 5 * 1024 * 1024 // 5 MB

// Error codes for machine-parseable error responses.
//
// The code → HTTP-status mapping is part of the public API contract:
//
//   - ErrCodeBadRequest         → 400 (malformed input: bad JSON, missing
//     path/query param, unknown filter value)
//   - ErrCodeValidationError    → 422 (mutation body semantically invalid:
//     unknown type, unknown state, bad autonomous combo, empty message, ...)
//
// Do not reuse ErrCodeValidationError for 400-class failures - clients
// disambiguate by code, and collapsing the two broke that.
const (
	ErrCodeProjectNotFound      = "PROJECT_NOT_FOUND"
	ErrCodeCardNotFound         = "CARD_NOT_FOUND"
	ErrCodeParentNotFound       = "PARENT_NOT_FOUND"
	ErrCodeCardExists           = "CARD_EXISTS"
	ErrCodeInvalidTransition    = "INVALID_TRANSITION"
	ErrCodeValidationError      = "VALIDATION_ERROR"
	ErrCodeAlreadyClaimed       = "ALREADY_CLAIMED"
	ErrCodeNotClaimed           = "NOT_CLAIMED"
	ErrCodeAgentMismatch        = "AGENT_MISMATCH"
	ErrCodeDependenciesNotMet   = "DEPENDENCIES_NOT_MET"
	ErrCodeProjectExists        = "PROJECT_EXISTS"
	ErrCodeProjectHasCards      = "PROJECT_HAS_CARDS"
	ErrCodeInternalError        = "INTERNAL_ERROR"
	ErrCodeBadRequest           = "BAD_REQUEST"
	ErrCodeHumanOnlyField       = "HUMAN_ONLY_FIELD"
	ErrCodeProtectedBranch      = "PROTECTED_BRANCH"
	ErrCodeInvalidSignature     = "INVALID_SIGNATURE"
	ErrCodeCardNotVetted        = "CARD_NOT_VETTED"
	ErrCodeReviewAttemptsCapped = "REVIEW_ATTEMPTS_CAPPED"
	ErrCodeContentTooLarge      = "CONTENT_TOO_LARGE"
	ErrCodeSyncDisabled         = "SYNC_DISABLED"
	ErrCodeSyncError            = "SYNC_ERROR"
	// ErrCodeRemoteUnreachable -> 503: a shared-board write that must reach
	// the boards remote before it is acknowledged could not. The board is
	// unchanged and the caller may retry.
	ErrCodeRemoteUnreachable = "REMOTE_UNREACHABLE"
	ErrCodeNoGitHubRepo      = "NO_GITHUB_REPO"
	// ErrCodeTooManySubscribers indicates the global SSE subscriber cap has
	// been reached; the client should back off and retry later. Mirrors the
	// per-session ErrCodeTooManyChats used by the chat hub.
	ErrCodeTooManySubscribers = "TOO_MANY_SUBSCRIBERS"

	// Multi-user auth. UNAUTHORIZED → 401 (no/expired session; the SPA
	// redirects to login). RATE_LIMITED → 429 with a Retry-After header.
	// LOGIN_BUSY → 503 with Retry-After: 1 when the argon2id concurrency
	// gate is saturated - server-saturation, not a per-account lockout, so
	// it stays distinct from RATE_LIMITED.
	ErrCodeUnauthorized = "UNAUTHORIZED"
	ErrCodeRateLimited  = "RATE_LIMITED"
	ErrCodeLoginBusy    = "LOGIN_BUSY"

	// FORBIDDEN → 403: authenticated but lacking rights (non-admin on an
	// admin route). Distinct from AGENT_MISMATCH (card-claim ownership).
	ErrCodeForbidden = "FORBIDDEN"

	// USER_NOT_FOUND → 404: unknown username on an admin user-management
	// route. Deliberately distinct from ErrCodeCardNotFound - no card-flavored
	// code should leak into the auth/admin surface (brief's adaptation note).
	ErrCodeUserNotFound = "USER_NOT_FOUND"

	// Image upload + retrieval. Status mapping:
	//   IMAGE_NOT_FOUND        → 404 (unknown id or malformed id segment)
	//   IMAGE_UNSUPPORTED      → 415 (format not in png/jpeg/gif/webp)
	//   IMAGE_ANIMATED         → 415 (multi-frame GIF)
	//   IMAGE_MISSING_FILE     → 400 (multipart form missing `file` field)
	//   IMAGE_INVALID_PAYLOAD  → 400 (malformed multipart body or read failure)
	// Oversize uploads share the global CONTENT_TOO_LARGE (413) so clients
	// can disambiguate by status, not by code, on size-related rejections.
	ErrCodeImageNotFound       = "IMAGE_NOT_FOUND"
	ErrCodeImageUnsupported    = "IMAGE_UNSUPPORTED"
	ErrCodeImageAnimated       = "IMAGE_ANIMATED"
	ErrCodeImageMissingFile    = "IMAGE_MISSING_FILE"
	ErrCodeImageInvalidPayload = "IMAGE_INVALID_PAYLOAD"

	// Playbooks. NOT_FOUND -> 404 (unknown playbook / entry id).
	// ENTRY_EXISTS -> 409 (duplicate card entry). RUN_ACTIVE -> 409 (change
	// refused during a run, or a hand run on a card the run owns). LOCKED
	// -> 409 (playbook-owned card setting changed by hand). CARD_OWNED,
	// PROJECT_NO_REPO, CARD_NOT_VETTED and CARD_FORCE_FAILED -> 422
	// (make-runnable validation; the last names the cards that would not
	// take the settings, cards forced before them keep theirs).
	// NOT_RUNNABLE -> 409 (run state on a playbook that is not runnable).
	// RUN_INACTIVE -> 409 (stop with no active run). MOVE_DURING_RUN -> 409
	// (entry reorder while a run is running or waiting).
	ErrCodePlaybookNotFound      = "PLAYBOOK_NOT_FOUND"
	ErrCodePlaybookEntryNotFound = "PLAYBOOK_ENTRY_NOT_FOUND"
	ErrCodePlaybookEntryExists   = "PLAYBOOK_ENTRY_EXISTS"
	// ErrCodePlaybookFollowupNotFound -> 404 (unknown follow-up id).
	ErrCodePlaybookFollowupNotFound = "PLAYBOOK_FOLLOWUP_NOT_FOUND"
	ErrCodePlaybookRunActive        = "PLAYBOOK_RUN_ACTIVE"
	ErrCodePlaybookLocked           = "PLAYBOOK_LOCKED"
	ErrCodePlaybookCardOwned        = "PLAYBOOK_CARD_OWNED"
	ErrCodePlaybookProjectNoRepo    = "PLAYBOOK_PROJECT_NO_REPO"
	ErrCodePlaybookCardNotVetted    = "PLAYBOOK_CARD_NOT_VETTED"
	ErrCodePlaybookCardForce        = "PLAYBOOK_CARD_FORCE_FAILED"
	ErrCodePlaybookNotRunnable      = "PLAYBOOK_NOT_RUNNABLE"
	ErrCodePlaybookRunInactive      = "PLAYBOOK_RUN_INACTIVE"
	ErrCodePlaybookMoveDuringRun    = "PLAYBOOK_MOVE_DURING_RUN"

	// PLAYBOOK_UNCHECK_DURING_RUN -> 409 (a done manual entry unchecked while
	// a run is running or waiting). CARD_REOPEN_DURING_RUN -> 409 (a card
	// leaving done or not_planned while a playbook holding it has such a run;
	// details name the playbook).
	ErrCodePlaybookUncheckDuringRun = "PLAYBOOK_UNCHECK_DURING_RUN"
	ErrCodeCardReopenDuringRun      = "CARD_REOPEN_DURING_RUN"
)

// APIError is the standard error response format.
type APIError struct {
	Error   string `json:"error"`
	Code    string `json:"code"`
	Details string `json:"details,omitempty"`
}

// RouterConfig holds all dependencies for creating the HTTP router.
type RouterConfig struct {
	Service *service.CardService
	Bus     *events.Bus
	Syncer  Syncer
	Backend TaskBackend // nil when no task backend is configured
	// AgentBackendCfg is the resolved agent backend entry. nil when Backend is
	// nil; normalized to an empty config at construction so handlers can read
	// fields without nil checks (an empty APIKey fails callback auth closed).
	AgentBackendCfg     *config.AgentBackendConfig
	MCPAPIKey           string
	GitHubTokenProvider githubauth.TokenGenerator
	// WorkerDeniedRepoURLs are the git remotes CM pushes to itself (boards,
	// task-skills). The worker git-credentials endpoint refuses their repo
	// names.
	WorkerDeniedRepoURLs   []string
	TaskSkillsDir          string // absolute path to the task-skills directory; empty disables the skills selector
	TaskSkillsGitRemoteURL string // configured git remote URL for the task-skills repo; fallback when dir is not a checkout
	GitHubAPIBaseURL       string
	GitHubAllowedHosts     []string
	SessionManager         *sessionlog.Manager // optional; enables card-scoped SSE log path
	// InstanceID and SharedBoards describe this server's place among the
	// instances sharing a boards repo, for the app-config payload. Empty and
	// false on a private board.
	InstanceID   string
	SharedBoards bool
	// BoardsRepos lists every configured boards repository in config order
	// for the app-config payload, so the UI can group projects and offer
	// the repo at creation time.
	BoardsRepos []BoardsRepoInfo
	Theme       string             // active color palette ("everforest", "catppuccin", "github", "ayu", or "copper")
	Version     string             // build version string for display
	Build       protocol.BuildInfo // this binary's build: the contextmatrix entry of GET /api/about
	MCPHandler  http.Handler       // optional; registered at POST/GET/DELETE /mcp when set
	ChatManager *chat.Manager      // optional; enables /api/chats routes
	ChatHub     *chat.SSEHub       // optional; required when ChatManager is set
	// ChatBackendCfg is the dedicated "chat" backend entry. Its HMAC key
	// authenticates GET /api/chat/task-skills-source (the chat service's
	// pointer fetch). nil when no dedicated chat backend is configured.
	ChatBackendCfg *config.ChatBackendConfig
	// ChatWorkerAPIKey is the chat entry's api_key - the same secret
	// cmd/contextmatrix/wire_chat.go used to mint
	// StartChatOpts.GitCredentialsToken. GET /api/worker/git-credentials
	// verifies bearer tokens against this exact value, so mint and verify
	// never disagree. Empty with no architect key disables the route
	// regardless of ChatManager.
	ChatWorkerAPIKey string
	// ArchitectBackendCfg is the architect backend entry; feeds
	// architect_enabled in app config and supplies the architect key for
	// GET /api/worker/git-credentials. nil when not configured.
	ArchitectBackendCfg *config.ArchitectBackendConfig
	// ImageStore is required in production - main.go always opens a
	// SQLite-backed store and wires it in unconditionally. Tests that do
	// not exercise /api/images may omit it; the routes are then unregistered
	// and the body-limit envelope still treats /api/images as a 404.
	ImageStore images.Store

	// Catalog is the candidate catalog. Nothing in the router reads it.
	Catalog catalogProvider
	// Blacklist is the endpoint blacklist every card trigger and model run
	// kind on the endpoint channel carries (a failed read sends none); it also
	// marks blacklisted entries in the model pickers (best-effort: a failed
	// read serves the list without flags).
	Blacklist blacklistReader
	// BlacklistAdmin supplies the list, add and delist surface for the admin
	// model-blacklist endpoints (GET and POST /api/admin/model-blacklist,
	// DELETE /api/admin/model-blacklist/{slug...}). Separate from Blacklist
	// (slug-only, trigger path) so neither consumer widens the other's
	// interface; in main.go both are the same opstore handle.
	BlacklistAdmin blacklistAdminStore
	// ModelRows backs the global rows (GET /api/admin/model-rows,
	// PUT /api/admin/model-rows/{channel}) and a project's
	// (GET and PUT /api/projects/{project}/model-rows); the routes are
	// registered only when it is set. The puts check a new endpoint entry
	// against ModelLister and ModelBlacklistEntries. ModelRowsConfig is what
	// the routes report.
	ModelRows       modelRowsStore
	ModelRowsConfig ModelRowsConfig

	// SelectorAdmin supplies the stored per-role tier ladders and the price
	// headroom the admin selector endpoints read and write. In main.go it is
	// the same opstore handle as BlacklistAdmin.
	SelectorAdmin selectorAdminStore
	// SelectorCatalog backs the admin selector candidates and preview
	// endpoints. Set with Catalog in main.go, under the same guard, so a
	// typed-nil *modelcatalog.Builder is never boxed; nil makes both
	// endpoints answer 503.
	SelectorCatalog selectorCatalog
	// SelectorReasoningEffort is llm_endpoint.reasoning_effort, echoed on the
	// admin candidates response. Empty when unset.
	SelectorReasoningEffort string

	// ChatEndpointModels, when non-nil, is the raw (uncached) upstream fetch for
	// the openai-endpoint model list. Set when llm_endpoint.type == "openai".
	// NewRouter wraps it with a TTL cache via newCachedEndpointFetcher. The
	// neutral EndpointModelView keeps modelcatalog independent of the api package.
	ChatEndpointModels func(context.Context) ([]EndpointModelView, error)

	// ServedModels, when non-nil, returns the picker/validation model set from
	// the catalog builder: the vendor-screened OpenRouter list, or the
	// endpoint's served list. Feeds the openrouter-mode chat picker and
	// GET /api/models.
	ServedModels func(context.Context) []ServedModelView
	// ServedModelsSource labels ServedModels for GET /api/models: "openrouter"
	// or "endpoint". Empty when ServedModels is nil.
	ServedModelsSource string
	// ModelLister backs GET /api/models?channel (the endpoint list and the
	// Claude Code list) and the selection.models of every card trigger and
	// model run kind. A nil value or a nil receiver means no catalog: the
	// endpoint list is then unavailable.
	ModelLister modelLister
	// RunModelRows supplies the model rows every card trigger and model run
	// kind carries, read so that an unreadable row runs the channel default
	// instead of failing the run. nil sends no rows.
	RunModelRows modelRowsReader
	// ModelBlacklistEntries supplies the blacklist flags and reasons on the
	// endpoint list (best-effort) and the model-rows puts' check of a new
	// endpoint entry (a read failure fails that put).
	ModelBlacklistEntries blacklistEntriesReader
	// ClaudeCodeDefaultModel is claude_code.default_model: listed after the
	// aliases on the Claude Code list when it is not one of them, and the
	// model of a card trigger or model run kind on the claude_code channel.
	ClaudeCodeDefaultModel string
	// ValidateChatModel, when non-nil, reports whether a model slug is in the
	// served set (fail-open on an empty catalog).
	ValidateChatModel func(context.Context, string) bool
	// ClaudeCodeCatalog, when non-nil, lists and sizes Claude Code models for
	// the chat picker. A nil value or a nil receiver means no catalog: the
	// picker offers claude_code.default_model alone.
	ClaudeCodeCatalog ClaudeCodeCatalog
	// ChatModelPriced, when non-nil, reports whether CM can price a model;
	// GET /api/chats/models flags the endpoint channel's entries it rejects
	// as unpriced, never a Claude Code entry.
	ChatModelPriced func(model string) bool

	// AuthService enables multi-user mode: the session guard middleware and
	// the /api/auth/* routes are installed only when it is non-nil. A nil
	// AuthService leaves the router byte-for-byte identical to single-user
	// CM - that is the auth.mode "none" guarantee.
	AuthService *auth.Service
	// AuthMode is surfaced in GET /api/app/config ("multi"/"none"); empty
	// is reported as "none".
	AuthMode string
	// CredentialExists looks up a name in the instance credential pool, for
	// validating .board.yaml github_credential bindings on project update.
	// nil in none mode (mirrors AuthService's nil-in-none-mode contract).
	CredentialExists func(ctx context.Context, name string) (bool, error)
	// ProviderForProject resolves the token provider for a project's GitHub
	// operations: the project's binding when set (fail-closed on a broken
	// one), else the instance provider. main.go wires it in both auth modes;
	// nil defaults to GitHubTokenProvider and GitHubAPIBaseURL for every
	// project.
	ProviderForProject func(ctx context.Context, project string) (githubauth.TokenGenerator, string /*apiBase*/, error)
	// LLMChannel selects the card-trigger endpoint, candidates and model,
	// and the chat model picker, by the global LLM channel mode. Required
	// whenever cards are run or chats served: it is the only endpoint source.
	LLMChannel LLMChannelResolver
	// LLMChannelState, LLMChannelStore and ConfiguredBackend back
	// /api/llm-channel; ConfiguredBackend lists the backend kinds declared
	// under backends:. LLMChannelCards defaults to Service. The routes are
	// registered only when LLMChannelState and LLMChannelStore are set.
	LLMChannelState   LLMChannelState
	LLMChannelStore   LLMChannelStore
	LLMChannelCards   LLMChannelCards
	ConfiguredBackend []string
	// Sentinel is nil without an execution backend. The Sentinel routes are
	// registered only when SentinelStore is set.
	Sentinel      *sentinel.Controller
	SentinelStore SentinelStore
	// SentinelCards defaults to Service.
	SentinelCards SentinelCards
	// CardRuns records the mode each card run started in; nil skips it.
	CardRuns CardRunRecorder
	// Mob bounds the card-level mob session fields (participants range, phase
	// set, guest-name registry) and feeds the trigger-time re-clamp. Zero
	// value disables mob sessions (MaxParticipants 0 → only 0 validates).
	Mob config.MobConfig
	// KnowledgeProviders are the configured knowledge.providers names: the
	// set a project's knowledge_provider is validated against, and what app
	// config lists.
	KnowledgeProviders []string
	// Playbooks is optional; playbook routes are registered only when set.
	Playbooks *service.PlaybookService
	// PlaybookRunner drives runnable playbooks; nil disables Play and Stop.
	PlaybookRunner *playbookrun.Runner
	// PlaybookPins serves the per-user playbook pin routes and the list's
	// pinned flag; nil disables both.
	PlaybookPins PlaybookPinStore
	// MCPCardRunner is the slot the run_card MCP tool's runner is bound into;
	// the router fills it with mcpRunCard when a task backend is configured.
	// MCP is built before the router, so the slot starts empty.
	MCPCardRunner *mcpserver.RunnerSlot
	// Jira probes the Jira site for GET /api/jira/status; nil reports Jira as
	// not configured. Assign only a non-nil client: a typed nil in this
	// interface would defeat the nil check.
	Jira JiraStatusClient
	// JiraInfo is the non-secret Jira configuration the status endpoint reports.
	JiraInfo JiraInfo
	// JiraWriteback reports whether Jira status writeback is paused; nil when
	// writeback is off. Assign only a non-nil worker (typed-nil gotcha).
	JiraWriteback JiraWritebackStatus
	// JiraImport serves the epic preview and import routes. Nil when Jira
	// is not configured or playbooks are disabled; the routes then answer
	// 404 JIRA_NOT_CONFIGURED. Assign only a non-nil service, as with Jira.
	JiraImport JiraImporter
	// Attention serves GET /api/attention; the route is registered only when set.
	Attention AttentionLister
}

// EndpointModelView is the api-package projection of modelcatalog.EndpointModel
// used to thread the endpoint model list from main.go through RouterConfig into
// chatHandlers without introducing a modelcatalog→api import cycle.
type EndpointModelView struct {
	ID        string
	Label     string
	MaxTokens int
}

// ServedModelView is the api-package projection of modelcatalog.ServedModel
// (same pattern as EndpointModelView - keeps modelcatalog independent of api).
type ServedModelView struct {
	ID            string
	ContextWindow int
}

// NewRouter creates a new HTTP router with all API routes registered.
// Returns http.Handler (wraps mux with metrics and other middleware).
func NewRouter(cfg RouterConfig) http.Handler {
	mux := http.NewServeMux()

	// Normalize a nil agent entry to an empty config so the handler set can
	// read fields without nil checks. The empty APIKey makes every callback
	// authentication fail closed; the routes behind the Backend-nil gates are
	// unregistered or 503 anyway.
	agentCfg := cfg.AgentBackendCfg
	if agentCfg == nil {
		agentCfg = &config.AgentBackendConfig{}
	}

	if cfg.ProviderForProject == nil {
		instance, apiBase := cfg.GitHubTokenProvider, cfg.GitHubAPIBaseURL
		cfg.ProviderForProject = func(context.Context, string) (githubauth.TokenGenerator, string, error) {
			return instance, apiBase, nil
		}
	}

	// Create handlers
	taskSkillsLister := newTaskSkillsLister(cfg.TaskSkillsDir)
	tsh := &taskSkillHandlers{lister: taskSkillsLister}

	ph := &projectHandlers{
		svc:              cfg.Service,
		taskSkills:       taskSkillsLister,
		authEnabled:      cfg.AuthService != nil,
		credentialExists: cfg.CredentialExists,
		mob:              cfg.Mob,

		knowledgeProviders: cfg.KnowledgeProviders,
	}
	ch := &cardHandlers{svc: cfg.Service, taskSkills: taskSkillsLister, mob: cfg.Mob}
	ah := &agentHandlers{svc: cfg.Service}
	acth := &activityHandlers{svc: cfg.Service}
	eh := newEventHandlers(cfg.Bus)
	sh := &syncHandlers{syncer: cfg.Syncer}
	// taskBackend is surfaced in GET /api/app/config: the agent backend is
	// the only task backend, so its presence is the Backend wiring itself.
	taskBackendName := ""
	if cfg.Backend != nil {
		taskBackendName = config.BackendNameAgent
	}

	// chatBackendConfigured reports whether a dedicated chat backend entry is
	// enabled with both url and api_key set. This is the single source of
	// truth for "a chat backend is configured": it feeds chat_enabled in app
	// config below and the images route's chat probe client further down -
	// both express the same condition, so it is computed once here.
	chatBackendConfigured := cfg.ChatBackendCfg.IsEnabled() && cfg.ChatBackendCfg.APIKey != "" && cfg.ChatBackendCfg.URL != ""

	architectBackendConfigured := cfg.ArchitectBackendCfg.IsEnabled() && cfg.ArchitectBackendCfg.APIKey != "" && cfg.ArchitectBackendCfg.URL != ""

	abh := &aboutHandlers{build: cfg.Build}
	if cfg.Backend != nil {
		abh.backends = append(abh.backends, &aboutBackend{name: config.BackendNameAgent, prober: cfg.Backend})
	}

	if chatBackendConfigured {
		abh.backends = append(abh.backends, &aboutBackend{
			name:   config.BackendNameChat,
			prober: backend.NewClient(cfg.ChatBackendCfg.URL, cfg.ChatBackendCfg.APIKey),
		})
	}

	if architectBackendConfigured {
		abh.backends = append(abh.backends, &aboutBackend{
			name:   config.BackendNameArchitect,
			prober: backend.NewClient(cfg.ArchitectBackendCfg.URL, cfg.ArchitectBackendCfg.APIKey),
		})
	}

	ach := &appConfigHandlers{
		theme:                  cfg.Theme,
		version:                cfg.Version,
		taskBackend:            taskBackendName,
		favorites:              extractFavorites(agentCfg.Favorites),
		authMode:               cfg.AuthMode,
		mobMaxParticipants:     cfg.Mob.MaxParticipants,
		mobDefaultParticipants: cfg.Mob.DefaultParticipants,
		mobGuestNames:          mobGuestNames(cfg.Mob.Guests),
		mobExecuteCheckpoints:  cfg.Mob.ExecuteCheckpoints(),
		chatEnabled:            chatBackendConfigured,
		architectEnabled:       architectBackendConfigured,
		jiraEnabled:            cfg.Jira != nil,
		instanceID:             cfg.InstanceID,
		sharedBoards:           cfg.SharedBoards,
		boardsRepos:            cfg.BoardsRepos,
		knowledgeProviders:     cfg.KnowledgeProviders,
	}
	bh := &branchHandlers{
		svc:                cfg.Service,
		allowedHosts:       cfg.GitHubAllowedHosts,
		newBranchClient:    defaultBranchClient,
		providerForProject: cfg.ProviderForProject,
	}

	// Health check
	mux.HandleFunc("GET /healthz", handleHealthz)

	// Readiness check
	rdhz := &readinessHandlers{svc: cfg.Service}

	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if cfg.Service == nil {
			// No card service wired - a router built for narrower coverage
			// (e.g. auth-only or task-skills-only tests) has nothing to
			// report on, so readiness trivially holds rather than panicking
			// on a nil svc inside handleReadyz.
			writeJSON(w, http.StatusOK, readyzResponse{Status: "ok"})

			return
		}

		rdhz.handleReadyz(w, r)
	})

	// SSE events
	mux.HandleFunc("GET /api/events", eh.streamEvents)

	// Project routes
	mux.HandleFunc("GET /api/projects", ph.listProjects)
	mux.HandleFunc("POST /api/projects", ph.createProject)
	mux.HandleFunc("GET /api/projects/{project}", ph.getProject)
	mux.HandleFunc("PUT /api/projects/{project}", ph.updateProject)
	mux.HandleFunc("DELETE /api/projects/{project}", ph.deleteProject)

	// Card routes
	mux.HandleFunc("GET /api/projects/{project}/cards", ch.listCards)
	mux.HandleFunc("POST /api/projects/{project}/cards", ch.createCard)
	mux.HandleFunc("GET /api/projects/{project}/cards/{id}", ch.getCard)
	mux.HandleFunc("PATCH /api/projects/{project}/cards/{id}", ch.patchCard)
	mux.HandleFunc("DELETE /api/projects/{project}/cards/{id}", ch.deleteCard)

	// Playbook routes - registered only when the playbook subsystem is wired
	// (see RouterConfig.Playbooks; nil in single-binary configs where the
	// boards dir cannot host a playbooks/ directory).
	if cfg.Playbooks != nil {
		pbh := &playbookHandlers{svc: cfg.Playbooks, runner: cfg.PlaybookRunner, pins: cfg.PlaybookPins}
		mux.HandleFunc("GET /api/playbooks", pbh.list)
		mux.HandleFunc("POST /api/playbooks", pbh.create)
		mux.HandleFunc("GET /api/playbooks/{id}", pbh.get)
		mux.HandleFunc("PATCH /api/playbooks/{id}", pbh.patch)
		mux.HandleFunc("DELETE /api/playbooks/{id}", pbh.delete)
		mux.HandleFunc("POST /api/playbooks/{id}/entries", pbh.addEntry)
		mux.HandleFunc("PATCH /api/playbooks/{id}/entries/{entryId}", pbh.patchEntry)
		mux.HandleFunc("DELETE /api/playbooks/{id}/entries/{entryId}", pbh.deleteEntry)
		mux.HandleFunc("POST /api/playbooks/{id}/followups", pbh.addFollowup)
		mux.HandleFunc("PATCH /api/playbooks/{id}/followups/{followupId}", pbh.patchFollowup)
		mux.HandleFunc("DELETE /api/playbooks/{id}/followups/{followupId}", pbh.deleteFollowup)
		mux.HandleFunc("POST /api/playbooks/{id}/run", pbh.run)
		mux.HandleFunc("POST /api/playbooks/{id}/stop", pbh.stop)

		if cfg.PlaybookPins != nil {
			mux.HandleFunc("PUT /api/playbooks/{id}/pin", pbh.pin(true))
			mux.HandleFunc("DELETE /api/playbooks/{id}/pin", pbh.pin(false))
		}
	}

	// Agent routes
	mux.HandleFunc("POST /api/projects/{project}/cards/{id}/claim", ah.claimCard)
	mux.HandleFunc("POST /api/projects/{project}/cards/{id}/release", ah.releaseCard)
	mux.HandleFunc("POST /api/projects/{project}/cards/{id}/force-release", ah.forceReleaseCard)

	// Project usage, dashboard, and activity feed
	mux.HandleFunc("GET /api/projects/{project}/usage", ph.getProjectUsage)
	mux.HandleFunc("GET /api/projects/{project}/dashboard", ph.getProjectDashboard)
	mux.HandleFunc("POST /api/projects/{project}/recalculate-costs", ph.recalculateCosts)
	mux.HandleFunc("GET /api/projects/{project}/activity", acth.getActivity)

	// Branch listing
	mux.HandleFunc("GET /api/projects/{project}/branches", bh.listBranches)

	// App config
	mux.HandleFunc("GET /api/app/config", ach.getAppConfig)
	mux.HandleFunc("GET /api/about", abh.getAbout)

	// Jira status and import: always registered so the web can learn Jira is off.
	jiraH := &jiraHandlers{client: cfg.Jira, info: cfg.JiraInfo, writeback: cfg.JiraWriteback}
	mux.HandleFunc("GET /api/jira/status", jiraH.getStatus)

	jih := &jiraImportHandlers{importer: cfg.JiraImport}
	mux.HandleFunc("GET /api/jira/epics/{key}/preview", jih.preview)
	mux.HandleFunc("POST /api/jira/epics/{key}/import", jih.importEpic)
	mux.HandleFunc("GET /api/jira/imports/{id}", jih.getImport)

	// Admin model-blacklist: registered in both auth modes (open in none
	// mode; admin-gated in multi via blacklistAdminHandlers.gate) - same
	// trust posture as project management above. The DELETE route uses a
	// rest wildcard because model slugs contain a slash.
	if cfg.BlacklistAdmin != nil {
		bh := &blacklistAdminHandlers{
			store:       cfg.BlacklistAdmin,
			authEnabled: cfg.AuthService != nil,
		}
		mux.HandleFunc("GET /api/admin/model-blacklist", bh.list)
		mux.HandleFunc("POST /api/admin/model-blacklist", bh.add)
		mux.HandleFunc("DELETE /api/admin/model-blacklist/{slug...}", bh.delist)
	}

	// Model rows: the global routes have the model-blacklist's trust posture;
	// a project's rows read like the project and save like its config.
	if cfg.ModelRows != nil {
		mrh := &modelRowsHandlers{
			store:       cfg.ModelRows,
			svc:         cfg.Service,
			validator:   modelRowValidator{lister: cfg.ModelLister, blacklist: cfg.ModelBlacklistEntries},
			cfg:         cfg.ModelRowsConfig,
			authEnabled: cfg.AuthService != nil,
		}
		mux.HandleFunc("GET /api/admin/model-rows", mrh.getGlobal)
		mux.HandleFunc("PUT /api/admin/model-rows/{channel}", mrh.putGlobal)
		mux.HandleFunc("GET /api/projects/{project}/model-rows", mrh.getProject)
		mux.HandleFunc("PUT /api/projects/{project}/model-rows", mrh.putProject)
	}

	// Admin selector: same trust posture as model-blacklist. The ladder
	// routes never touch the catalog, so a CM without an AA key still serves
	// and stores its ladders; candidates and preview answer 503 until the
	// catalog has refreshed once.
	if cfg.SelectorAdmin != nil {
		selh := &selectorAdminHandlers{
			store:           cfg.SelectorAdmin,
			catalog:         cfg.SelectorCatalog,
			blacklist:       cfg.Blacklist,
			favorites:       agentCfg.Favorites,
			reasoningEffort: cfg.SelectorReasoningEffort,
			authEnabled:     cfg.AuthService != nil,
			channel:         cfg.LLMChannel,
		}
		mux.HandleFunc("GET /api/admin/selector/ladders", selh.getLadders)
		mux.HandleFunc("PUT /api/admin/selector/ladders", selh.putLadders)
		mux.HandleFunc("GET /api/admin/selector/candidates", selh.getCandidates)
		mux.HandleFunc("POST /api/admin/selector/preview", selh.preview)
	}

	if cfg.LLMChannelState != nil && cfg.LLMChannelStore != nil {
		cards := cfg.LLMChannelCards
		if cards == nil && cfg.Service != nil {
			cards = cfg.Service
		}

		lh := &llmChannelHandlers{
			state:       cfg.LLMChannelState,
			store:       cfg.LLMChannelStore,
			cards:       cards,
			backends:    cfg.ConfiguredBackend,
			authEnabled: cfg.AuthService != nil,
			now:         time.Now,
		}
		mux.HandleFunc("GET /api/llm-channel", lh.get)
		mux.HandleFunc("PUT /api/admin/llm-channel", lh.put)
	}

	if cfg.Attention != nil {
		mux.HandleFunc("GET /api/attention", (&attentionHandlers{attn: cfg.Attention}).list)
	}

	if cfg.SentinelStore != nil {
		cards := cfg.SentinelCards
		if cards == nil && cfg.Service != nil {
			cards = cfg.Service
		}

		sh := &sentinelHandlers{ctl: cfg.Sentinel, store: cfg.SentinelStore, cards: cards, bus: cfg.Bus, authEnabled: cfg.AuthService != nil}
		mux.HandleFunc("GET /api/sentinel", sh.get)
		mux.HandleFunc("PUT /api/admin/sentinel", sh.put)
		mux.HandleFunc("GET /api/projects/{project}/cards/{id}/sentinel", sh.cardRun)
	}

	// Auth routes - only in multi mode.
	if cfg.AuthService != nil {
		authh := &authHandlers{svc: cfg.AuthService}
		mux.HandleFunc("POST /api/auth/login", authh.login)
		mux.HandleFunc("POST /api/auth/logout", authh.logout)
		mux.HandleFunc("GET /api/auth/session", authh.getSession)
		mux.HandleFunc("GET /api/auth/token/{token}", authh.inspectToken)
		mux.HandleFunc("POST /api/auth/token/{token}", authh.redeemToken)
		mux.HandleFunc("POST /api/auth/password", authh.changePassword)

		adh := &adminHandlers{svc: cfg.AuthService}
		if cfg.Service != nil {
			// Method-value note: cfg.Service.ListProjects on a nil *CardService
			// would still bind to a non-nil func value that panics on call - so
			// this must stay behind the nil check, not become an unconditional
			// assignment.
			adh.listProjectConfigs = cfg.Service.ListProjects
		}

		mux.HandleFunc("GET /api/admin/users", adh.listUsers)
		mux.HandleFunc("POST /api/admin/users", adh.createUser)
		mux.HandleFunc("PATCH /api/admin/users/{username}", adh.patchUser)
		mux.HandleFunc("POST /api/admin/users/{username}/invite", adh.regenerateLink)

		// User roster - session-gated any role (not admin-gated); feeds the
		// web UI's assignee picker. ch.users doubles as the none-mode signal
		// for assignee validation added in a later task.
		ch.users = cfg.AuthService
		uh := &userHandlers{users: cfg.AuthService}
		mux.HandleFunc("GET /api/users", uh.listUsers)

		mux.HandleFunc("GET /api/admin/credentials", adh.listCredentials)
		mux.HandleFunc("POST /api/admin/credentials", adh.createCredential)
		mux.HandleFunc("PUT /api/admin/credentials/{name}", adh.putCredential)
		mux.HandleFunc("DELETE /api/admin/credentials/{name}", adh.deleteCredential)
	}

	// Chat administration - metadata + lifecycle only; no transcript
	// routes exist on this surface by design (docs/api-reference.md).
	// Registered in both auth modes with the model-selection trust posture:
	// admin-gated in multi, open in none. Mirrors the ChatManager gate on
	// the /api/chats block below.
	if cfg.ChatManager != nil {
		adminChh := &adminChatHandlers{mgr: cfg.ChatManager, authEnabled: cfg.AuthService != nil}
		mux.HandleFunc("GET /api/admin/chats", adminChh.listChats)
		mux.HandleFunc("POST /api/admin/chats/{id}/end", adminChh.endChat)
		mux.HandleFunc("DELETE /api/admin/chats/{id}", adminChh.deleteChat)
	}

	// Task-skills (used by project default + per-card skill selectors in the UI)
	mux.HandleFunc("GET /api/task-skills", tsh.listTaskSkills)

	// Model catalog for the card pin pickers - available regardless of chat
	// mode; returns source "none" when no catalog builder is configured.
	mch := &modelCatalogHandlers{
		served: cfg.ServedModels, source: cfg.ServedModelsSource, blacklist: cfg.Blacklist,
		lister: cfg.ModelLister, entries: cfg.ModelBlacklistEntries, claudeCodeDefault: cfg.ClaudeCodeDefaultModel,
	}
	mux.HandleFunc("GET /api/models", mch.listModels)

	// Sync routes
	mux.HandleFunc("POST /api/sync", sh.triggerSync)
	mux.HandleFunc("GET /api/sync", sh.getSyncStatus)

	// Backend routes
	rh := &backendHandlers{
		svc:                    cfg.Service,
		backend:                cfg.Backend,
		backendCfg:             agentCfg,
		mcpAPIKey:              cfg.MCPAPIKey,
		sessionManager:         cfg.SessionManager,
		replayCache:            backend.NewSignatureCache(),
		models:                 cfg.ModelLister,
		modelRows:              cfg.RunModelRows,
		blacklist:              cfg.Blacklist,
		claudeCodeDefaultModel: cfg.ClaudeCodeDefaultModel,
		mob:                    cfg.Mob,
		taskSkillsDir:          cfg.TaskSkillsDir,
		taskSkillsGitRemoteURL: cfg.TaskSkillsGitRemoteURL,
		providerForProject:     cfg.ProviderForProject,
		llmChannel:             cfg.LLMChannel,
		cardRuns:               cfg.CardRuns,
		runKinds:               cfg.Sentinel,
		instanceTokenProvider:  cfg.GitHubTokenProvider,
	}

	// A nil *PlaybookService must stay a nil interface.
	if cfg.Playbooks != nil {
		rh.handRuns = cfg.Playbooks
	}

	if cfg.PlaybookRunner != nil && cfg.Backend != nil {
		cfg.PlaybookRunner.SetLauncher(rh.playbookLaunch)
		cfg.PlaybookRunner.SetStopper(rh.playbookStop)
	}

	if cfg.MCPCardRunner != nil && cfg.Backend != nil {
		cfg.MCPCardRunner.Set(rh.mcpRunCard)
	}

	if cfg.Sentinel != nil {
		cfg.Sentinel.SetRunKindBase(rh.runKindBase)
		cfg.Sentinel.SetGuidanceBase(rh.guidanceBase)
		cfg.Sentinel.SetGitHub(&sentinelGitHub{providerForProject: rh.providerForProject})
		cfg.Sentinel.SetRelauncher(rh.sentinelRelaunch)
	}

	mux.HandleFunc("POST /api/projects/{project}/cards/{id}/run", rh.runCard)
	mux.HandleFunc("POST /api/projects/{project}/cards/{id}/stop", rh.stopCard)
	mux.HandleFunc("POST /api/projects/{project}/cards/{id}/message", rh.messageCard)
	mux.HandleFunc("POST /api/projects/{project}/cards/{id}/promote", rh.promoteCard)
	mux.HandleFunc("POST /api/projects/{project}/stop-all", rh.stopAll)
	// Backend-callback endpoints mount at the fixed config.AgentCallbackPath
	// (the agent repo hardcodes it). The HMAC key is selected by path at
	// registration time - each handler set closes over exactly one backend's
	// key + replay cache, resolved before any card lookup.
	//
	// GET /api/worker/logs and /api/backend/health are BROWSER-facing (the
	// web UI's EventSource and capacity meter), not backend callbacks -
	// they mount at fixed literal paths. So does the backend-called
	// GET /api/v1/cards/.../autonomous.
	if cfg.Backend != nil {
		mux.HandleFunc("POST "+config.AgentCallbackPath+"/status", rh.workerStatusUpdate)
		mux.HandleFunc("GET "+config.AgentCallbackPath+"/task-skills-source", rh.getTaskSkillsSource)
		mux.HandleFunc("GET "+config.AgentCallbackPath+"/git-credentials", rh.getGitCredentials)
		mux.HandleFunc("GET /api/worker/logs", rh.streamWorkerLogs)
		mux.HandleFunc("GET /api/backend/health", rh.getBackendHealth)
		mux.HandleFunc("GET /api/v1/cards/{project}/{id}/autonomous", rh.getCardAutonomous)
	}

	// Per-backend worker-image lists for the project-settings dropdowns.
	// Registered unconditionally: per-backend availability is decided inside
	// the handler (503 BACKEND_DISABLED), since a path-param pattern registers
	// all-or-nothing. The chat side gets its own signed-GET client - the chat
	// manager deliberately never exposes its webhook client.
	imh := &imagesHandlers{
		authEnabled: cfg.AuthService != nil,
	}
	if cfg.Backend != nil {
		imh.agent = cfg.Backend
	}

	if chatBackendConfigured {
		imh.chat = backend.NewClient(cfg.ChatBackendCfg.URL, cfg.ChatBackendCfg.APIKey)
	}

	mux.HandleFunc("GET /api/backends/{backend}/images", imh.listImages)

	// Chat routes - registered only when both the manager and hub are wired.
	if cfg.ChatManager != nil && cfg.ChatHub != nil {
		chh := newChatHandlers(cfg.ChatManager, cfg.ChatHub, cfg.ChatBackendCfg)
		chh.blacklist = cfg.Blacklist
		chh.llmChannel = cfg.LLMChannel

		if cfg.ChatEndpointModels != nil {
			emFn := cfg.ChatEndpointModels
			raw := func(ctx context.Context) ([]chatModelEntry, error) {
				views, err := emFn(ctx)
				if err != nil {
					return nil, err
				}

				models := make([]chatModelEntry, len(views))

				for i, v := range views {
					models[i] = chatModelEntry{ID: v.ID, Label: v.Label, MaxTokens: int64(v.MaxTokens)}
				}

				return models, nil
			}
			chh.endpointModels = newCachedEndpointFetcher(raw, endpointModelCacheTTL)
		}

		if cfg.ServedModels != nil {
			smFn := cfg.ServedModels
			chh.servedModels = func(ctx context.Context) []chatModelEntry {
				views := smFn(ctx)
				models := make([]chatModelEntry, len(views))

				for i, v := range views {
					models[i] = chatModelEntry{ID: v.ID, Label: v.ID, MaxTokens: int64(v.ContextWindow)}
				}

				return models
			}
		}

		chh.validateModel = cfg.ValidateChatModel
		chh.claudeCatalog = cfg.ClaudeCodeCatalog
		chh.priced = cfg.ChatModelPriced

		if architectBackendConfigured {
			chh.architectDefault = cfg.ArchitectBackendCfg.DefaultModel
			chh.architect = newArchitectUpstream(cfg.ArchitectBackendCfg.URL, cfg.ArchitectBackendCfg.APIKey)
			chh.live = newBlueprintLive(chh.architect, chh.hub)
		}

		mux.HandleFunc("GET /api/chats", chh.listChats)
		mux.HandleFunc("POST /api/chats", chh.createChat)
		mux.HandleFunc("GET /api/chats/{id}", chh.getChat)
		mux.HandleFunc("PATCH /api/chats/{id}", chh.patchChat)
		mux.HandleFunc("DELETE /api/chats/{id}", chh.deleteChat)
		mux.HandleFunc("POST /api/chats/{id}/open", chh.openChat)
		mux.HandleFunc("POST /api/chats/{id}/end", chh.endChat)
		mux.HandleFunc("POST /api/chats/{id}/clear", chh.clearChat)
		mux.HandleFunc("POST /api/chats/{id}/messages", chh.sendMessage)
		mux.HandleFunc("POST /api/chats/{id}/cap", chh.setCostCap)
		mux.HandleFunc("POST /api/chats/{id}/mode", chh.setMode)
		mux.HandleFunc("GET /api/chats/{id}/messages", chh.listMessages)
		mux.HandleFunc("GET /api/chats/{id}/stream", chh.streamChat)
		mux.HandleFunc("GET /api/chats/{id}/blueprint", chh.getBlueprint)
		mux.HandleFunc("GET /api/chats/{id}/blueprint/artifacts/{stage}/{version}", chh.getBlueprintArtifact)
		mux.HandleFunc("GET /api/chats/models", chh.listModels)
	}

	// Chat backend callback (HMAC-signed): the dedicated chat service fetches
	// the task-skills git pointer and clones it itself, mirroring the agent.
	// Registered only when a dedicated chat backend entry is enabled and keyed
	// (IsEnabled is nil-safe: an absent entry is nil → disabled).
	if cfg.ChatBackendCfg.IsEnabled() && cfg.ChatBackendCfg.APIKey != "" {
		cbh := &chatBackendHandlers{
			apiKey:                 cfg.ChatBackendCfg.APIKey,
			replayCache:            backend.NewSignatureCache(),
			taskSkillsDir:          cfg.TaskSkillsDir,
			taskSkillsGitRemoteURL: cfg.TaskSkillsGitRemoteURL,
			instanceTokenProvider:  cfg.GitHubTokenProvider,
		}
		mux.HandleFunc("GET "+config.ChatCallbackPath+"/task-skills-source", cbh.getTaskSkillsSource)
	}

	// Worker git-credentials: chat workers and the architect fetch per-repo
	// git credentials on demand, authenticated by the deterministic
	// per-session bearer minted at session start
	// (ChatStartPayload.GitCredentialsToken), not HMAC and not the session
	// cookie. Registered when a chat manager (session lookup) is wired and at
	// least one keyed backend can mint tokens: the chat entry, the architect
	// entry, or both. The architect key comes from the same entry wireChat
	// mints from, so mint and verify cannot disagree.
	architectWorkerAPIKey := ""
	if cfg.ArchitectBackendCfg.IsEnabled() && cfg.ArchitectBackendCfg.APIKey != "" {
		architectWorkerAPIKey = cfg.ArchitectBackendCfg.APIKey
	}

	if cfg.ChatManager != nil && (cfg.ChatWorkerAPIKey != "" || architectWorkerAPIKey != "") {
		wch := newWorkerCredentialsHandlers(cfg, architectWorkerAPIKey)

		mux.HandleFunc("GET /api/worker/git-credentials", wch.getGitCredentials)
	}

	// bodyLimitOverrides maps a registered mux pattern (e.g.
	// "POST /api/images") to a per-route body cap. Populated by
	// registerWithBodyLimit so the pattern, handler, and limit are written
	// together in one place - there is no second literal to keep in sync.
	//
	// Invariant: overrides only RAISE the cap above maxRequestBodySize. The
	// short-circuit in bodyLimitN (skipping the mux.Handler walk when
	// ContentLength fits the global cap) relies on this - a smaller override
	// would be silently ignored for declared-length requests. Enforced at
	// registration so a too-small override panics at server startup, before
	// any traffic arrives, with a message pointing at the dependent code.
	bodyLimitOverrides := map[string]int64{}
	registerWithBodyLimit := func(pattern string, limit int64, handler http.Handler) {
		validateOverrideLimit(pattern, limit)
		mux.Handle(pattern, handler)
		bodyLimitOverrides[pattern] = limit
	}

	// Image upload + retrieval. ImageStore is required in production (see
	// RouterConfig.ImageStore); the nil branch keeps tests that don't need
	// image routes from having to wire a SQLite store. The upload route is
	// registered via registerWithBodyLimit so the larger envelope cap and
	// the route literal travel together.
	if cfg.ImageStore != nil {
		ih := newImageHandlers(cfg.ImageStore)
		registerWithBodyLimit("POST /api/images", imageUploadEnvelopeBytes, http.HandlerFunc(ih.upload))
		mux.HandleFunc("GET /api/images/{id}", ih.get)
	}

	// MCP server routes - registered on the inner mux so they share the
	// same middleware chain as every other route (recovery, requestID,
	// observe, bodyLimit, ...).
	if cfg.MCPHandler != nil {
		mux.Handle("POST /mcp", cfg.MCPHandler)
		mux.Handle("GET /mcp", cfg.MCPHandler)
		mux.Handle("DELETE /mcp", cfg.MCPHandler)
	}

	// bodyLimit is built per-router so the override lookup walks this mux's
	// registered patterns via mux.Handler(r) - that lets templated routes opt
	// in to per-route caps in the future without changing the middleware.
	bodyLimit := bodyLimitN(maxRequestBodySize, mux, bodyLimitOverrides)

	// Apply middleware chain. First entry is outermost:
	//   recovery -> securityHeaders -> requestID -> observe -> bodyLimit -> csrfGuard -> mux
	// requestID runs before observe so the request_id is in-context when the
	// request log line fires. observe sits inside recovery so any panic's
	// stack trace is logged with the request's context. csrfGuard sits just
	// outside the mux so route handlers run only when the header check
	// passes (or the path is exempt).
	middlewares := []func(http.Handler) http.Handler{recovery, securityHeaders, requestID, observe, bodyLimit, csrfGuard}

	// Session guard sits innermost - just outside the mux - so machine
	// channels and probes are exempted with the same path logic as the CSRF
	// guard, and every gated handler sees the identity context.
	if cfg.AuthService != nil {
		middlewares = append(middlewares, sessionGuard(cfg.AuthService))
	}

	return chain(mux, middlewares...)
}

// csrfGuard rejects browser-initiated cross-origin POST/PUT/PATCH/DELETE
// requests by requiring an X-Requested-With: contextmatrix header on every
// non-safe method. Browsers refuse to set arbitrary custom headers in a
// "simple request"; a CORS preflight is required, and we serve no permissive
// CORS for state-changing routes - so a missing header is a strong signal of
// a cross-origin attempt that bypassed the SOP.
//
// Exempt paths:
//   - GET / HEAD / OPTIONS (read-only)
//   - /api/agent/*, /api/chat/* - HMAC-signed backend-callback space; no browser POST path here
//   - /mcp           - Bearer-authed MCP endpoint
//   - /healthz, /readyz - probe endpoints, no body
//
// The web UI sets the header on every fetch via web/src/api/client.ts.
func csrfGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if csrfExempt(r) {
			next.ServeHTTP(w, r)

			return
		}

		if r.Header.Get("X-Requested-With") != "contextmatrix" {
			writeError(w, http.StatusForbidden, ErrCodeBadRequest,
				"missing X-Requested-With header", "")

			return
		}

		next.ServeHTTP(w, r)
	})
}

// csrfExempt reports whether the request is excluded from the CSRF guard.
// The branches are intentionally narrow - any new state-changing route must
// opt in to the guard, not out.
func csrfExempt(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}

	path := r.URL.Path

	switch {
	case path == "/healthz" || path == "/readyz":
		return true
	case strings.HasPrefix(path, "/api/agent/"),
		strings.HasPrefix(path, "/api/chat/"):
		return true
	case path == "/mcp":
		return true
	}

	return false
}

// observe records RED metrics and emits a per-request log line. Health probes
// (/healthz, /readyz) are skipped entirely to avoid log spam. SSE endpoints
// are logged but excluded from the REST latency histogram because their
// connection lifetime (minutes to hours) would drown out real latency signal.
func observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			next.ServeHTTP(w, r)

			return
		}

		// For MCP requests, stash an MCPCall pointer in context so that the
		// inner mcpRequestInfoMiddleware can populate method/tool after parsing
		// the JSON-RPC body. We hold the pointer here so we can read it back
		// after ServeHTTP returns to append mcp_method/mcp_tool to the log line.
		var mcpCall *ctxlog.MCPCall

		if r.URL.Path == "/mcp" {
			var ctx context.Context

			ctx, mcpCall = ctxlog.WithMCPCall(r.Context())
			r = r.WithContext(ctx)
		}

		rw := &responseWriter{ResponseWriter: w, statusCode: http.StatusOK}
		start := time.Now()

		next.ServeHTTP(rw, r)

		dur := time.Since(start)

		attrs := []any{
			"method", r.Method,
			"path", redactPath(r.URL.Path),
			"status", rw.statusCode,
			"duration_ms", dur.Milliseconds(),
		}
		if mcpCall != nil && mcpCall.Method != "" {
			attrs = append(attrs, "mcp_method", mcpCall.Method)
			if mcpCall.Tool != "" {
				attrs = append(attrs, "mcp_tool", mcpCall.Tool)
			}
		}

		ctxlog.Logger(r.Context()).Info("request", attrs...)

		// SSE streams would pollute the REST latency histogram and the
		// path label set - skip them entirely for metrics. MCP Streamable
		// HTTP GET /mcp is a long-lived SSE connection for the same reason.
		// Chat session SSE streams (/api/chats/{id}/stream) follow the same
		// pattern - match by suffix since the id is variable.
		if r.URL.Path == "/api/events" || r.URL.Path == "/api/worker/logs" ||
			(r.Method == http.MethodGet && r.URL.Path == "/mcp") ||
			(r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/chats/") &&
				strings.HasSuffix(r.URL.Path, "/stream")) {
			return
		}

		// r.Pattern is set by http.ServeMux on matched routes. Unmatched
		// routes (404s, bogus paths) collapse to a single "unmatched"
		// label value so an attacker cannot explode label cardinality by
		// hitting /foo/<random>.
		pattern := r.Pattern
		if pattern == "" {
			pattern = "unmatched"
		}

		metrics.HTTPRequestsTotal.WithLabelValues(r.Method, pattern, strconv.Itoa(rw.statusCode)).Inc()
		metrics.HTTPRequestDuration.WithLabelValues(r.Method, pattern).Observe(dur.Seconds())
	})
}

// redactPath masks path segments that carry secrets. One-time tokens travel
// in the URL (/api/auth/token/<raw>); the raw value must never reach a log
// line. Metrics are unaffected - they label by r.Pattern, not the raw path.
func redactPath(path string) string {
	if strings.HasPrefix(path, "/api/auth/token/") {
		return "/api/auth/token/[redacted]"
	}

	return path
}

// chain applies middleware in order (first middleware is outermost).
func chain(h http.Handler, middlewares ...func(http.Handler) http.Handler) http.Handler {
	for _, middleware := range slices.Backward(middlewares) {
		h = middleware(h)
	}

	return h
}

// requestIDPattern bounds client-supplied X-Request-ID to a safe length and
// charset. Anything else gets a fresh UUID so untrusted input can neither
// bloat log lines nor smuggle unexpected characters into downstream systems.
var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// requestID honors a client-supplied X-Request-ID header when it matches
// requestIDPattern, otherwise generates a UUID. The id is echoed in the
// response header and stashed in a request-scoped logger in context.
func requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if !requestIDPattern.MatchString(id) {
			id = uuid.New().String()
		}

		w.Header().Set("X-Request-ID", id)
		ctx := ctxlog.WithRequestID(r.Context(), id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// recovery recovers from panics and returns 500.
func recovery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if err := recover(); err != nil {
				ctxlog.Logger(r.Context()).Error("panic recovered",
					"error", err,
					"stack", string(debug.Stack()),
					"path", redactPath(r.URL.Path),
				)
				writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "internal server error", "")
			}
		}()

		next.ServeHTTP(w, r)
	})
}

// securityHeaders adds standard security headers to all responses.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

// validateOverrideLimit panics if a per-route body-limit override is not
// strictly greater than maxRequestBodySize. The short-circuit in bodyLimitN
// skips the override lookup whenever ContentLength fits the global cap, so a
// smaller override would be silently ignored for declared-length requests.
// Fails closed at server startup, before any traffic arrives.
func validateOverrideLimit(pattern string, limit int64) {
	if limit <= maxRequestBodySize {
		panic(fmt.Sprintf(
			"bodyLimitOverrides[%q] = %d must be greater than global cap %d "+
				"(short-circuit in bodyLimitN assumes overrides only raise the cap)",
			pattern, limit, maxRequestBodySize,
		))
	}
}

// bodyLimitN returns a middleware that caps request body size to maxBytes.
// Requests whose Content-Length exceeds the limit are rejected immediately with 413.
// For streaming requests without Content-Length, http.MaxBytesReader enforces the
// limit when the body is read; bodyLimitN wraps the ResponseWriter to intercept the
// first write after a body-too-large error and ensure a 413 status is sent.
//
// overrides maps a registered mux pattern (e.g. "POST /api/images") to a
// per-route cap. The pattern is recovered from mux.Handler(r), which returns
// the pattern that would dispatch the request - so templated routes opt in
// by registering with the same pattern they use on the mux. Requests that do
// not match any registered pattern fall through to maxBytes.
func bodyLimitN(maxBytes int64, mux *http.ServeMux, overrides map[string]int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			limit := maxBytes

			// Skip the O(n_routes) mux.Handler(r) pattern walk when no
			// override could possibly raise the cap: either there are no
			// overrides at all, or the request advertises a Content-Length
			// that already fits in the global cap (overrides only raise
			// it). Streaming requests (ContentLength < 0) must still walk
			// the mux so a route override can apply via MaxBytesReader.
			needOverrideLookup := len(overrides) > 0 && (r.ContentLength < 0 || r.ContentLength > maxBytes)
			if mux != nil && needOverrideLookup {
				if _, pattern := mux.Handler(r); pattern != "" {
					if override, ok := overrides[pattern]; ok {
						limit = override
					}
				}
			}

			// Reject immediately when Content-Length is declared and over limit.
			if r.ContentLength > limit {
				writeError(w, http.StatusRequestEntityTooLarge, ErrCodeContentTooLarge, "request body too large", "")

				return
			}

			if r.Body != nil {
				r.Body = http.MaxBytesReader(w, r.Body, limit)
			}

			next.ServeHTTP(w, r)
		})
	}
}

// responseWriter wraps http.ResponseWriter to capture status code.
type responseWriter struct {
	http.ResponseWriter
	statusCode int
}

func (rw *responseWriter) WriteHeader(code int) {
	rw.statusCode = code
	rw.ResponseWriter.WriteHeader(code)
}

// Unwrap returns the underlying ResponseWriter, enabling http.ResponseController
// to reach the connection for SetWriteDeadline/SetReadDeadline calls.
func (rw *responseWriter) Unwrap() http.ResponseWriter {
	return rw.ResponseWriter
}

// Flush implements http.Flusher by delegating to the underlying writer.
func (rw *responseWriter) Flush() {
	if f, ok := rw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// writeJSON writes a JSON response with the given status code.
func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	if err := json.NewEncoder(w).Encode(data); err != nil {
		slog.Error("failed to encode response", "error", err)
	}
}

func writeError(w http.ResponseWriter, status int, code, message, details string) {
	writeJSON(w, status, APIError{
		Error:   message,
		Code:    code,
		Details: details,
	})
}

// decodeJSON decodes the request body into dst; on failure it writes the
// canonical 400 response and reports false.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, ErrCodeBadRequest, "invalid JSON body", sanitizeErrorDetails(err))

		return false
	}

	return true
}

// decodeJSONAllowEmpty is decodeJSON for endpoints that treat an empty body
// as valid; dst keeps its zero value when the body is empty.
func decodeJSONAllowEmpty(w http.ResponseWriter, r *http.Request, dst any) bool {
	err := json.NewDecoder(r.Body).Decode(dst)
	if err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, ErrCodeBadRequest, "invalid JSON body", sanitizeErrorDetails(err))

		return false
	}

	return true
}

func validationDetails(err error) string {
	if ve, ok := errors.AsType[*board.ValidationError](err); ok {
		return ve.Error()
	}

	return ""
}

// handleServiceError maps service/storage errors to HTTP responses.
//
// Ordering is load-bearing: specific "resource not found" sentinels must be
// matched before generic board.Err* validation sentinels. ValidationError
// wraps a board.Err* sentinel, so errors.Is(err, board.ErrInvalidType) can
// also be true for a ValidationError that semantically represents a missing
// parent - without explicit ordering, the parent-not-found case would fall
// into the generic 422 branch and lie to the caller.
//
// The raw error is logged once at the top with the request's correlation ID
// so operators retain full context even when the client-facing message is
// sanitized or generic. Every branch that surfaces err.Error() as response
// details routes through sanitizeErrorDetails so filesystem paths / go-git
// transport messages don't leak to untrusted callers.
func handleServiceError(w http.ResponseWriter, r *http.Request, err error) {
	ctxlog.Logger(r.Context()).Error("service error", "error", err.Error())

	switch {
	// --- Not-found sentinels (404) ---
	case errors.Is(err, storage.ErrProjectNotFound):
		writeError(w, http.StatusNotFound, ErrCodeProjectNotFound, "project not found", "")
	case errors.Is(err, storage.ErrCardNotFound):
		writeError(w, http.StatusNotFound, ErrCodeCardNotFound, "card not found", "")
	case errors.Is(err, board.ErrParentNotFound):
		writeError(w, http.StatusNotFound, ErrCodeParentNotFound, "parent card not found", validationDetails(err))
	case errors.Is(err, storage.ErrPlaybookNotFound):
		writeError(w, http.StatusNotFound, ErrCodePlaybookNotFound, "playbook not found", "")
	case errors.Is(err, service.ErrPlaybookEntryNotFound):
		writeError(w, http.StatusNotFound, ErrCodePlaybookEntryNotFound, "playbook entry not found", "")
	case errors.Is(err, service.ErrPlaybookFollowupNotFound):
		writeError(w, http.StatusNotFound, ErrCodePlaybookFollowupNotFound, "playbook follow-up not found", "")

	// --- Conflict sentinels (409) ---
	case errors.Is(err, storage.ErrProjectExists):
		writeError(w, http.StatusConflict, ErrCodeProjectExists, "project already exists", "")
	case errors.Is(err, storage.ErrProjectHasCards):
		writeError(w, http.StatusConflict, ErrCodeProjectHasCards, "project has cards", sanitizeErrorDetails(err))
	case errors.Is(err, storage.ErrCardExists):
		writeError(w, http.StatusConflict, ErrCodeCardExists, "card already exists", "")
	case errors.Is(err, board.ErrDependenciesNotMet):
		writeError(w, http.StatusConflict, ErrCodeDependenciesNotMet, "dependencies not met", validationDetails(err))
	case errors.Is(err, board.ErrInvalidTransition):
		writeError(w, http.StatusConflict, ErrCodeInvalidTransition, "invalid state transition", validationDetails(err))
	case errors.Is(err, service.ErrReviewAttemptsCapped):
		writeError(w, http.StatusConflict, ErrCodeReviewAttemptsCapped, "review attempts limit reached", sanitizeErrorDetails(err))
	case errors.Is(err, lock.ErrAlreadyClaimed):
		writeError(w, http.StatusConflict, ErrCodeAlreadyClaimed, "card already claimed", sanitizeErrorDetails(err))
	case errors.Is(err, lock.ErrNotClaimed):
		writeError(w, http.StatusConflict, ErrCodeNotClaimed, "card is not claimed", "")
	case errors.Is(err, service.ErrCardTerminal):
		writeError(w, http.StatusConflict, ErrCodeInvalidTransition, "card is in a terminal state", sanitizeErrorDetails(err))
	case errors.Is(err, service.ErrWorkerActive):
		writeError(w, http.StatusConflict, ErrCodeWorkerConflict, "card has a queued or running worker",
			fmt.Sprintf("stop the worker first; with the reconcile sweep enabled, a worker that no longer exists "+
				"is marked failed automatically once its card has gone %d minutes without a change",
				int(backend.StaleWorkerGrace.Minutes())))
	case errors.Is(err, service.ErrDuplicateCardEntry):
		writeError(w, http.StatusConflict, ErrCodePlaybookEntryExists, "card already in playbook", sanitizeErrorDetails(err))
	case errors.Is(err, service.ErrPlaybookRunActive):
		writeError(w, http.StatusConflict, ErrCodePlaybookRunActive, "playbook run is active", detailsAfter(err, service.ErrPlaybookRunActive))
	case errors.Is(err, service.ErrPlaybookMoveDuringRun):
		writeError(w, http.StatusConflict, ErrCodePlaybookMoveDuringRun,
			"entries cannot be reordered while the playbook run is active", "stop the run to reorder entries")
	case errors.Is(err, service.ErrPlaybookUncheckDuringRun):
		writeError(w, http.StatusConflict, ErrCodePlaybookUncheckDuringRun,
			"entries cannot be unchecked while the playbook run is active", "stop the run to uncheck entries")
	case errors.Is(err, service.ErrCardReopenDuringRun):
		writeError(w, http.StatusConflict, ErrCodeCardReopenDuringRun,
			"card cannot be reopened while its playbook run is active", reopenDetails(err))
	case errors.Is(err, service.ErrPlaybookNotRunnable):
		writeError(w, http.StatusConflict, ErrCodePlaybookNotRunnable, "playbook is not runnable", sanitizeErrorDetails(err))
	case errors.Is(err, service.ErrPlaybookLocked):
		writeError(w, http.StatusConflict, ErrCodePlaybookLocked, "card settings are locked by a runnable playbook", sanitizeErrorDetails(err))
	case errors.Is(err, playbookrun.ErrRunInactive):
		writeError(w, http.StatusConflict, ErrCodePlaybookRunInactive, "playbook run is not active", sanitizeErrorDetails(err))

	// --- Forbidden sentinels (403) ---
	case errors.Is(err, service.ErrProtectedBranch):
		writeError(w, http.StatusForbidden, ErrCodeProtectedBranch, "pushing to main/master is never allowed", "")
	case errors.Is(err, lock.ErrAgentMismatch):
		writeError(w, http.StatusForbidden, ErrCodeAgentMismatch, "agent does not own this card", sanitizeErrorDetails(err))
	case errors.Is(err, service.ErrCardNotVetted):
		writeError(w, http.StatusForbidden, ErrCodeCardNotVetted,
			"card not vetted", "externally imported cards must be vetted by a human before agents can claim them")
	case errors.Is(err, service.ErrPromoteRequiresHuman):
		writeError(w, http.StatusForbidden, ErrCodeHumanOnlyField,
			"promote requires a human agent", "agent_id must start with \"human:\"")
	case errors.Is(err, service.ErrForceReleaseRequiresHuman):
		writeError(w, http.StatusForbidden, ErrCodeHumanOnlyField,
			"force-release requires a human agent", "agent_id must start with \"human:\"")

	// --- Remote unavailable (503) - shared boards only ---
	case errors.Is(err, service.ErrRemoteUnreachable):
		writeError(w, http.StatusServiceUnavailable, ErrCodeRemoteUnreachable,
			"boards remote unreachable; retry shortly", remoteUnreachableDetails(err))
	case errors.Is(err, playbookrun.ErrNoBackend):
		writeError(w, http.StatusServiceUnavailable, ErrCodeBackendDisabled, "no execution backend is configured", "")

	// --- Bad gateway (502) - the backend rejected or could not complete a call ---
	case errors.Is(err, playbookrun.ErrStopWorker):
		writeError(w, http.StatusBadGateway, ErrCodeBackendUnavailable,
			"playbook run stopped but the worker could not be killed", sanitizeErrorDetails(err))

	// --- Bad-request sentinels (400) ---
	case errors.Is(err, storage.ErrInvalidPath):
		writeError(w, http.StatusBadRequest, ErrCodeBadRequest, "invalid path", sanitizeErrorDetails(err))
	case errors.Is(err, storage.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, ErrCodeBadRequest, "invalid input", sanitizeErrorDetails(err))

	// --- Validation sentinels (422) - mutation body shape/semantics ---
	case errors.Is(err, service.ErrPlaybookCardOwned):
		writeError(w, http.StatusUnprocessableEntity, ErrCodePlaybookCardOwned, "card belongs to another runnable playbook", sanitizeErrorDetails(err))
	case errors.Is(err, service.ErrPlaybookProjectNoRepo):
		writeError(w, http.StatusUnprocessableEntity, ErrCodePlaybookProjectNoRepo, "project has no GitHub repository", sanitizeErrorDetails(err))
	case errors.Is(err, service.ErrPlaybookCardNotVetted):
		writeError(w, http.StatusUnprocessableEntity, ErrCodePlaybookCardNotVetted, "cards must be vetted before the playbook can run", sanitizeErrorDetails(err))
	case errors.Is(err, service.ErrPlaybookCardForce):
		writeError(w, http.StatusUnprocessableEntity, ErrCodePlaybookCardForce, "could not apply playbook settings to cards", sanitizeErrorDetails(err))
	case errors.Is(err, service.ErrInvalidPlaybookEntry), errors.Is(err, service.ErrInvalidPlaybookFollowup), errors.Is(err, board.ErrInvalidPlaybook):
		writeError(w, http.StatusUnprocessableEntity, ErrCodeValidationError, "invalid playbook input", sanitizeErrorDetails(err))
	case errors.Is(err, board.ErrInvalidProjectConfig),
		errors.Is(err, board.ErrMissingStalledState),
		errors.Is(err, board.ErrMissingStalledTransitions),
		errors.Is(err, board.ErrMissingNotPlannedState),
		errors.Is(err, board.ErrMissingNotPlannedTransitions):
		writeError(w, http.StatusUnprocessableEntity, ErrCodeValidationError, "invalid project config", sanitizeErrorDetails(err))
	case errors.Is(err, board.ErrInvalidType), errors.Is(err, board.ErrInvalidState), errors.Is(err, board.ErrInvalidPriority),
		errors.Is(err, board.ErrInvalidExternalURL), errors.Is(err, board.ErrInvalidWorkerStatus),
		errors.Is(err, board.ErrInvalidPhase):
		writeError(w, http.StatusUnprocessableEntity, ErrCodeValidationError, "validation error", validationDetails(err))
	case errors.Is(err, service.ErrInvalidPRUrl):
		writeError(w, http.StatusUnprocessableEntity, ErrCodeValidationError, "invalid PR URL", sanitizeErrorDetails(err))
	case errors.Is(err, service.ErrInvalidBranch):
		writeError(w, http.StatusUnprocessableEntity, ErrCodeValidationError, "invalid branch name", sanitizeErrorDetails(err))
	case errors.Is(err, service.ErrInvalidModelPin):
		writeError(w, http.StatusUnprocessableEntity, ErrCodeValidationError, "model pin not in catalog", sanitizeErrorDetails(err))
	case errors.Is(err, service.ErrFieldTooLong):
		writeError(w, http.StatusUnprocessableEntity, ErrCodeValidationError, "field exceeds maximum length", sanitizeErrorDetails(err))
	case errors.Is(err, service.ErrInvalidVerify):
		writeError(w, http.StatusUnprocessableEntity, ErrCodeValidationError, "invalid verify config", sanitizeErrorDetails(err))

	default:
		slog.Error("unhandled error", "error", err)
		writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "internal server error", "")
	}
}

// handleHealthz responds to health checks.
func handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// newWorkerCredentialsHandlers wires the worker git-credentials handlers from
// the router config; a function so a test can pin the deny-list wiring.
func newWorkerCredentialsHandlers(cfg RouterConfig, architectKey string) *workerCredentialsHandlers {
	wch := &workerCredentialsHandlers{
		chatAPIKey:         cfg.ChatWorkerAPIKey,
		architectAPIKey:    architectKey,
		liveness:           cfg.ChatManager,
		providerForProject: cfg.ProviderForProject,
		instanceProvider:   cfg.GitHubTokenProvider,
		deniedRepoNames:    workerDeniedRepoNames(cfg.WorkerDeniedRepoURLs),
	}

	if cfg.Service != nil {
		wch.listProjects = cfg.Service.ListProjects
	}

	return wch
}
