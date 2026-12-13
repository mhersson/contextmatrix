// Package modelrows holds model rows: per channel and role, the ordered models
// an operator chose, at global or project scope, with the rule a row must
// satisfy and the per-role resolution of project over global.
package modelrows

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mhersson/contextmatrix-protocol/selection"

	"github.com/mhersson/contextmatrix/internal/config"
)

// Channel is the LLM channel a row applies to. The values are the LLM
// channel mode strings.
type Channel string

const (
	ChannelEndpoint   Channel = "endpoint"
	ChannelClaudeCode Channel = "claude_code"
)

// ErrUnknownChannel is returned for a channel other than ChannelEndpoint and
// ChannelClaudeCode.
var ErrUnknownChannel = errors.New("unknown model row channel")

// Channels returns every channel: endpoint, then claude_code.
func Channels() []Channel { return []Channel{ChannelEndpoint, ChannelClaudeCode} }

// ParseChannel returns s as a Channel, or ErrUnknownChannel.
func ParseChannel(s string) (Channel, error) {
	if c := Channel(s); slices.Contains(Channels(), c) {
		return c, nil
	}

	return "", fmt.Errorf("%w: %q", ErrUnknownChannel, s)
}

// Role is the seat a row fills.
type Role string

const (
	RoleOrchestrator Role = "orchestrator"
	RoleCoder        Role = "coder"
	RoleReviewer     Role = "reviewer"
)

// ErrUnknownRole is returned for a role other than the three Roles.
var ErrUnknownRole = errors.New("unknown model row role")

// Roles returns every role: orchestrator, coder, reviewer.
func Roles() []Role { return []Role{RoleOrchestrator, RoleCoder, RoleReviewer} }

// ParseRole returns s as a Role, or ErrUnknownRole.
func ParseRole(s string) (Role, error) {
	if r := Role(s); slices.Contains(Roles(), r) {
		return r, nil
	}

	return "", fmt.Errorf("%w: %q", ErrUnknownRole, s)
}

// Row is the ordered models for one role on one channel at one scope. A row
// with no models is no row. Effort is set on the claude_code channel only;
// empty leaves the row without its own effort.
type Row struct {
	Models []string `json:"models"`
	Effort string   `json:"effort,omitempty"`
}

// ChannelRows maps each role that has a row to it.
type ChannelRows map[Role]Row

// Scope holds one scope's rows (global or one project) per channel.
type Scope map[Channel]ChannelRows

// The caps keep every row set a run carries inside the one container
// environment string the agent hands the selection to.
const (
	// MaxRowEntries is the most models one row holds.
	MaxRowEntries = 20
	// MaxEntryBytes is the longest model entry, in bytes, as stored.
	MaxEntryBytes = 256
)

// RowError is a row Normalize rejects. Entry is the offending model entry as
// the caller typed it, empty when the fault lies with the row as a whole.
type RowError struct {
	Role   Role
	Entry  string
	Reason string
}

func (e *RowError) Error() string {
	if e.Entry == "" {
		return fmt.Sprintf("%s row: %s", e.Role, e.Reason)
	}

	return fmt.Sprintf("%s row: %q: %s", e.Role, e.Entry, e.Reason)
}

// Normalize returns row as it is stored, or a *RowError. Entries and effort
// are trimmed; a claude_code entry becomes its selection.ClaudeCodeModelID
// output, so a typed ID is stored in the form Claude Code runs; an endpoint
// entry is otherwise kept as typed. The input is never modified.
func Normalize(channel Channel, role Role, row Row) (Row, error) {
	if _, err := ParseChannel(string(channel)); err != nil {
		return Row{}, err
	}

	if _, err := ParseRole(string(role)); err != nil {
		return Row{}, err
	}

	if len(row.Models) == 0 {
		return Row{}, &RowError{Role: role, Reason: "no models"}
	}

	if len(row.Models) > MaxRowEntries {
		return Row{}, &RowError{Role: role, Reason: fmt.Sprintf("holds %d models; a row holds at most %d",
			len(row.Models), MaxRowEntries)}
	}

	out := Row{Models: make([]string, 0, len(row.Models)), Effort: strings.TrimSpace(row.Effort)}

	for _, typed := range row.Models {
		model := strings.TrimSpace(typed)
		if model == "" {
			return Row{}, &RowError{Role: role, Entry: typed, Reason: "empty model entry"}
		}

		if channel == ChannelClaudeCode {
			id, ok := selection.ClaudeCodeModelID(model)
			if !ok {
				return Row{}, &RowError{Role: role, Entry: typed, Reason: "not a Claude Code alias or model ID"}
			}

			model = id
		}

		if len(model) > MaxEntryBytes {
			return Row{}, &RowError{Role: role, Entry: typed, Reason: fmt.Sprintf("is %d bytes; an entry is at most %d",
				len(model), MaxEntryBytes)}
		}

		if slices.Contains(out.Models, model) {
			return Row{}, &RowError{Role: role, Entry: typed, Reason: "listed more than once"}
		}

		out.Models = append(out.Models, model)
	}

	if channel == ChannelEndpoint && out.Effort != "" {
		return Row{}, &RowError{Role: role, Reason: "effort applies to the claude_code channel only"}
	}

	if channel == ChannelClaudeCode {
		if out.Effort != "" && !slices.Contains(config.ClaudeCodeEfforts, out.Effort) {
			return Row{}, &RowError{Role: role, Reason: fmt.Sprintf("effort %q is not one of %s",
				out.Effort, strings.Join(config.ClaudeCodeEfforts, ", "))}
		}

		// Claude Code reports no incapable models, so a later entry could never run.
		if role == RoleOrchestrator && len(out.Models) > 1 {
			return Row{}, &RowError{Role: role, Reason: "the claude_code orchestrator row holds one model"}
		}
	}

	return out, nil
}

// Resolve returns, per role, project's row for channel when it has one, else
// global's, else nothing. The result is never nil and shares no slice with
// the inputs.
func Resolve(project, global Scope, channel Channel) ChannelRows {
	out := ChannelRows{}

	for _, role := range Roles() {
		row, ok := project[channel][role]
		if !ok || len(row.Models) == 0 {
			row, ok = global[channel][role]
		}

		if ok && len(row.Models) > 0 {
			out[role] = Row{Models: slices.Clone(row.Models), Effort: row.Effort}
		}
	}

	return out
}
