package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/mhersson/contextmatrix/internal/config"
	"github.com/mhersson/contextmatrix/internal/ctxlog"
	"github.com/mhersson/contextmatrix/internal/modelcatalog"
	"github.com/mhersson/contextmatrix/internal/modelrows"
	"github.com/mhersson/contextmatrix/internal/opstore/sqlite"
	"github.com/mhersson/contextmatrix/internal/service"
)

// ErrCodeChannelNotFound -> 404: a model-rows route named a channel other
// than endpoint or claude_code.
const ErrCodeChannelNotFound = "CHANNEL_NOT_FOUND"

// modelRowsStore reads and replaces model rows. Implemented by
// opstore/sqlite.Store.
type modelRowsStore interface {
	ModelRows(ctx context.Context, project string) (modelrows.Scope, sqlite.ModelRowsUpdated, error)
	PutChannelModelRows(ctx context.Context, project string, channel modelrows.Channel,
		rows modelrows.ChannelRows, by string) error
	PutProjectModelRows(ctx context.Context, project string, scope modelrows.Scope, by string) error
}

// endpointModelLister is the gateway list a new endpoint row entry must be
// on. Implemented by *modelcatalog.Builder, whose Models is nil-receiver safe.
type endpointModelLister interface {
	Models(ctx context.Context) ([]modelcatalog.Model, error)
}

// ModelRowsConfig is the configuration the model-rows routes report.
type ModelRowsConfig struct {
	EndpointType           string   // llm_endpoint.type; "" without an endpoint
	EndpointDefaultModel   string   // backends.agent.default_model; "" without an agent backend
	ClaudeCodeBackends     []string // claude_code.backends
	ClaudeCodeDefaultModel string   // claude_code.default_model
	ClaudeCodeEffort       string   // claude_code.effort
}

// channels returns the channels the agent backend can run on, endpoint first.
func (c ModelRowsConfig) channels() []modelrows.Channel {
	out := []modelrows.Channel{}

	if c.EndpointType != "" {
		out = append(out, modelrows.ChannelEndpoint)
	}

	if slices.Contains(c.ClaudeCodeBackends, config.BackendNameAgent) {
		out = append(out, modelrows.ChannelClaudeCode)
	}

	return out
}

type modelRowsEndpointDefaults struct {
	Model string `json:"model"`
}

type modelRowsClaudeCodeDefaults struct {
	Model  string `json:"model"`
	Effort string `json:"effort"`
}

// modelRowsDefaults holds each channel's configured default model settings.
type modelRowsDefaults struct {
	Endpoint   modelRowsEndpointDefaults   `json:"endpoint"`
	ClaudeCode modelRowsClaudeCodeDefaults `json:"claude_code"`
}

func (c ModelRowsConfig) defaults() modelRowsDefaults {
	return modelRowsDefaults{
		Endpoint:   modelRowsEndpointDefaults{Model: c.EndpointDefaultModel},
		ClaudeCode: modelRowsClaudeCodeDefaults{Model: c.ClaudeCodeDefaultModel, Effort: c.ClaudeCodeEffort},
	}
}

// modelRowsResponse is the GET /api/admin/model-rows body, also returned by
// the PUT.
type modelRowsResponse struct {
	Rows      modelrows.Scope     `json:"rows"`
	Defaults  modelRowsDefaults   `json:"defaults"`
	Channels  []modelrows.Channel `json:"channels"`
	UpdatedAt string              `json:"updated_at,omitempty"`
	UpdatedBy string              `json:"updated_by,omitempty"`
}

// projectModelRowsResponse is the GET /api/projects/{project}/model-rows
// body, also returned by the PUT. Updated* describe the project's rows only.
type projectModelRowsResponse struct {
	Project   modelrows.Scope     `json:"project"`
	Global    modelrows.Scope     `json:"global"`
	Defaults  modelRowsDefaults   `json:"defaults"`
	Channels  []modelrows.Channel `json:"channels"`
	UpdatedAt string              `json:"updated_at,omitempty"`
	UpdatedBy string              `json:"updated_by,omitempty"`
}

// modelRowsHandlers serves the global model rows under /api/admin/model-rows
// and a project's under /api/projects/{project}/model-rows.
type modelRowsHandlers struct {
	store     modelRowsStore
	svc       *service.CardService
	validator modelRowValidator
	cfg       ModelRowsConfig
	// authEnabled mirrors "multi mode": the global routes and the project put
	// then require an admin.
	authEnabled bool

	// putMu makes a put's read of the stored rows and its write one unit, so
	// "already stored" is judged against the rows the write replaces. Global
	// and project puts share it: a project put judges against the global rows
	// too.
	putMu sync.Mutex
}

func (h *modelRowsHandlers) gate(w http.ResponseWriter, r *http.Request) bool {
	if !h.authEnabled {
		return true
	}

	return requireAdmin(w, r) != nil
}

// getGlobal handles GET /api/admin/model-rows.
func (h *modelRowsHandlers) getGlobal(w http.ResponseWriter, r *http.Request) {
	if !h.gate(w, r) {
		return
	}

	h.writeGlobal(w, r)
}

func (h *modelRowsHandlers) writeGlobal(w http.ResponseWriter, r *http.Request) {
	scope, updated, err := h.store.ModelRows(r.Context(), "")
	if err != nil {
		ctxlog.Logger(r.Context()).Error("read global model rows failed", "error", err)
		writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to read model rows", "")

		return
	}

	writeJSON(w, http.StatusOK, modelRowsResponse{
		Rows:      byChannel(scope),
		Defaults:  h.cfg.defaults(),
		Channels:  h.cfg.channels(),
		UpdatedAt: formatUpdatedAt(updated),
		UpdatedBy: updated.By,
	})
}

// formatUpdatedAt returns updated.At in RFC 3339 UTC, "" for a scope with no
// rows.
func formatUpdatedAt(updated sqlite.ModelRowsUpdated) string {
	if updated.At.IsZero() {
		return ""
	}

	return updated.At.UTC().Format(time.RFC3339)
}

// putGlobal handles PUT /api/admin/model-rows/{channel}: the body replaces
// the channel's global rows.
func (h *modelRowsHandlers) putGlobal(w http.ResponseWriter, r *http.Request) {
	if !h.gate(w, r) {
		return
	}

	channel, err := modelrows.ParseChannel(r.PathValue("channel"))
	if err != nil {
		writeError(w, http.StatusNotFound, ErrCodeChannelNotFound, "unknown channel", r.PathValue("channel"))

		return
	}

	var body map[string]modelrows.Row
	if !decodeJSON(w, r, &body) {
		return
	}

	rows, err := parseRoleRows(body)
	if err != nil {
		writeModelRowsError(w, r, "", err)

		return
	}

	ctx := r.Context()

	h.putMu.Lock()
	defer h.putMu.Unlock()

	stored, _, err := h.store.ModelRows(ctx, "")
	if err != nil {
		ctxlog.Logger(ctx).Error("read global model rows failed", "error", err)
		writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to read model rows", "")

		return
	}

	clean, err := h.validator.check(ctx, channel, rows, stored[channel])
	if err != nil {
		writeModelRowsError(w, r, "", err)

		return
	}

	if err := h.store.PutChannelModelRows(ctx, "", channel, clean, modelRowsUpdatedBy(r)); err != nil {
		ctxlog.Logger(ctx).Error("save global model rows failed", "channel", string(channel), "error", err)
		writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to save model rows", "")

		return
	}

	h.writeGlobal(w, r)
}

// getProject handles GET /api/projects/{project}/model-rows.
func (h *modelRowsHandlers) getProject(w http.ResponseWriter, r *http.Request) {
	project, ok := h.project(w, r)
	if !ok {
		return
	}

	h.writeProject(w, r, project)
}

// project returns the path's project, or writes the service error (404
// PROJECT_NOT_FOUND for an unknown one) and returns false.
func (h *modelRowsHandlers) project(w http.ResponseWriter, r *http.Request) (string, bool) {
	name := r.PathValue("project")

	if _, err := h.svc.GetProject(r.Context(), name); err != nil {
		handleServiceError(w, r, err)

		return "", false
	}

	return name, true
}

func (h *modelRowsHandlers) writeProject(w http.ResponseWriter, r *http.Request, project string) {
	ctx := r.Context()

	scope, updated, err := h.store.ModelRows(ctx, project)
	if err != nil {
		ctxlog.Logger(ctx).Error("read project model rows failed", "project", project, "error", err)
		writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to read model rows", "")

		return
	}

	global, _, err := h.store.ModelRows(ctx, "")
	if err != nil {
		ctxlog.Logger(ctx).Error("read global model rows failed", "error", err)
		writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to read model rows", "")

		return
	}

	writeJSON(w, http.StatusOK, projectModelRowsResponse{
		Project:   byChannel(scope),
		Global:    byChannel(global),
		Defaults:  h.cfg.defaults(),
		Channels:  h.cfg.channels(),
		UpdatedAt: formatUpdatedAt(updated),
		UpdatedBy: updated.By,
	})
}

// putProject handles PUT /api/projects/{project}/model-rows: the body, keyed
// by channel, replaces all of the project's rows. A role with no row there
// resolves to the global row.
func (h *modelRowsHandlers) putProject(w http.ResponseWriter, r *http.Request) {
	if !h.gate(w, r) {
		return
	}

	project, ok := h.project(w, r)
	if !ok {
		return
	}

	var body map[string]map[string]modelrows.Row
	if !decodeJSON(w, r, &body) {
		return
	}

	for _, key := range slices.Sorted(maps.Keys(body)) {
		if _, err := modelrows.ParseChannel(key); err != nil {
			writeError(w, http.StatusUnprocessableEntity, ErrCodeValidationError, "invalid model row",
				key+": unknown channel; use endpoint or claude_code")

			return
		}
	}

	sent := modelrows.Scope{}

	for _, channel := range modelrows.Channels() {
		rows, err := parseRoleRows(body[string(channel)])
		if err != nil {
			writeModelRowsError(w, r, channel, err)

			return
		}

		sent[channel] = rows
	}

	ctx := r.Context()

	h.putMu.Lock()
	defer h.putMu.Unlock()

	stored, _, err := h.store.ModelRows(ctx, project)
	if err != nil {
		ctxlog.Logger(ctx).Error("read project model rows failed", "project", project, "error", err)
		writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to read model rows", "")

		return
	}

	global, _, err := h.store.ModelRows(ctx, "")
	if err != nil {
		ctxlog.Logger(ctx).Error("read global model rows failed", "error", err)
		writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to read model rows", "")

		return
	}

	clean := modelrows.Scope{}

	for _, channel := range modelrows.Channels() {
		// An override can start as a copy of the global row, which may hold a
		// blacklisted or unserved model, even while the project's row is stored.
		rows, err := h.validator.check(ctx, channel, sent[channel], stored[channel], global[channel])
		if err != nil {
			writeModelRowsError(w, r, channel, err)

			return
		}

		if len(rows) > 0 {
			clean[channel] = rows
		}
	}

	if err := h.store.PutProjectModelRows(ctx, project, clean, modelRowsUpdatedBy(r)); err != nil {
		ctxlog.Logger(ctx).Error("save project model rows failed", "project", project, "error", err)
		writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to save model rows", "")

		return
	}

	h.writeProject(w, r, project)
}

func modelRowsUpdatedBy(r *http.Request) string {
	if by := extractAgentID(r); by != "" {
		return by
	}

	return "human:web"
}

// byChannel returns scope with a key for every channel, an empty map where
// scope has none.
func byChannel(scope modelrows.Scope) modelrows.Scope {
	out := modelrows.Scope{}

	for _, c := range modelrows.Channels() {
		rows := scope[c]
		if rows == nil {
			rows = modelrows.ChannelRows{}
		}

		out[c] = rows
	}

	return out
}

// parseRoleRows keys one channel's request body by role. A role with no
// models is left out, which removes its row.
func parseRoleRows(body map[string]modelrows.Row) (modelrows.ChannelRows, error) {
	rows := modelrows.ChannelRows{}

	for _, key := range slices.Sorted(maps.Keys(body)) {
		role, err := modelrows.ParseRole(key)
		if err != nil {
			return nil, &modelrows.RowError{
				Role: modelrows.Role(key), Reason: "unknown role; use orchestrator, coder or reviewer",
			}
		}

		if row := body[key]; len(row.Models) > 0 {
			rows[role] = row
		}
	}

	return rows, nil
}

// writeModelRowsError writes a *modelrows.RowError as 422 and anything else
// as 500. A non-empty channel prefixes the details: a project put sends both
// channels in one body.
func writeModelRowsError(w http.ResponseWriter, r *http.Request, channel modelrows.Channel, err error) {
	if rowErr, ok := errors.AsType[*modelrows.RowError](err); ok {
		details := rowErr.Error()
		if channel != "" {
			details = string(channel) + ": " + details
		}

		writeError(w, http.StatusUnprocessableEntity, ErrCodeValidationError, "invalid model row", details)

		return
	}

	ctxlog.Logger(r.Context()).Error("check model rows failed", "error", err)
	writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to check model rows", "")
}

// modelRowValidator rejects what the model-rows picker rejects.
type modelRowValidator struct {
	lister    endpointModelLister    // nil: the list cannot be loaded
	blacklist blacklistEntriesReader // nil: nothing is blacklisted
}

// check returns rows as they will be stored, or the first *modelrows.RowError,
// or the blacklist read error. stored holds the channel's rows already stored
// (a project put passes the project's and the global ones). On the endpoint
// channel an entry no stored row for its role holds must be on the gateway's
// list and not blacklisted. Stored entries always pass, so a reorder or a
// removal saves while the list is down or after a blacklisting, and no entry
// is filtered.
func (v modelRowValidator) check(ctx context.Context, channel modelrows.Channel,
	rows modelrows.ChannelRows, stored ...modelrows.ChannelRows,
) (modelrows.ChannelRows, error) {
	out := modelrows.ChannelRows{}

	var gate *endpointEntryGate

	for _, role := range modelrows.Roles() {
		row, ok := rows[role]
		if !ok || len(row.Models) == 0 {
			continue
		}

		clean, err := modelrows.Normalize(channel, role, row)
		if err != nil {
			return nil, fmt.Errorf("check model rows: %w", err)
		}

		if channel == modelrows.ChannelEndpoint {
			// Normalize keeps one output entry per input entry, in order.
			for i, model := range clean.Models {
				if slices.ContainsFunc(stored, func(s modelrows.ChannelRows) bool {
					return slices.Contains(s[role].Models, model)
				}) {
					continue
				}

				if gate == nil {
					if gate, err = v.loadEndpointGate(ctx); err != nil {
						return nil, err
					}
				}

				if reason := gate.refusal(model); reason != "" {
					return nil, &modelrows.RowError{Role: role, Entry: row.Models[i], Reason: reason}
				}
			}
		}

		out[role] = clean
	}

	return out, nil
}

// endpointEntryGate is what a new endpoint entry is checked against.
type endpointEntryGate struct {
	served      map[string]bool   // nil when the list could not be loaded
	blacklisted map[string]string // slug to reason
}

func (v modelRowValidator) loadEndpointGate(ctx context.Context) (*endpointEntryGate, error) {
	gate := &endpointEntryGate{blacklisted: map[string]string{}}

	if v.blacklist != nil {
		entries, err := v.blacklist.BlacklistEntries(ctx)
		if err != nil {
			return nil, fmt.Errorf("read model blacklist: %w", err)
		}

		for _, e := range entries {
			gate.blacklisted[e.Slug] = e.Reason
		}
	}

	if v.lister == nil {
		return gate, nil
	}

	models, err := v.lister.Models(ctx)
	if err != nil {
		ctxlog.Logger(ctx).Warn("endpoint model list unavailable; refusing new model row entries", "error", err)

		return gate, nil
	}

	gate.served = make(map[string]bool, len(models))
	for _, m := range models {
		gate.served[m.ID] = true
	}

	return gate, nil
}

// refusal says why model cannot be added, or "" when it can.
func (g *endpointEntryGate) refusal(model string) string {
	if reason, ok := g.blacklisted[model]; ok {
		if reason == "" {
			return "blacklisted"
		}

		return "blacklisted: " + reason
	}

	if g.served == nil {
		return "the gateway's model list could not be loaded, so no model can be added"
	}

	if !g.served[model] {
		return "not a tool-capable model on the gateway's list"
	}

	return ""
}
