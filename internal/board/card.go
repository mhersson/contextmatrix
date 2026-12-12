// Package board contains domain types for the ContextMatrix board system.
package board

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Card represents a task card with YAML frontmatter and markdown body.
type Card struct {
	ID            string     `yaml:"id"              json:"id"`
	Title         string     `yaml:"title"           json:"title"`
	Project       string     `yaml:"project"         json:"project"`
	Type          string     `yaml:"type"            json:"type"`
	State         string     `yaml:"state"           json:"state"`
	Priority      string     `yaml:"priority"        json:"priority"`
	AssignedAgent string     `yaml:"assigned_agent,omitempty"  json:"assigned_agent,omitempty"`
	LastHeartbeat *time.Time `yaml:"last_heartbeat,omitempty" json:"last_heartbeat,omitempty"`
	// ClaimedVia is the instance that granted the current claim. Empty on a
	// private board and on a claim written before shared boards existed.
	ClaimedVia string     `yaml:"claimed_via,omitempty"    json:"claimed_via,omitempty"`
	ClaimedAt  *time.Time `yaml:"claimed_at,omitempty"     json:"claimed_at,omitempty"`
	// ClaimEpoch fences the claim tuple across instances. It is bumped on
	// every claim, release, stall, force-release and terminal transition, and
	// the side with the higher value supplies the whole tuple in a merge.
	ClaimEpoch      int            `yaml:"claim_epoch,omitempty"    json:"claim_epoch,omitempty"`
	Parent          string         `yaml:"parent,omitempty"         json:"parent,omitempty"`
	Subtasks        []string       `yaml:"subtasks,omitempty"       json:"subtasks,omitempty"`
	DependsOn       []string       `yaml:"depends_on,omitempty"     json:"depends_on,omitempty"`
	DependenciesMet *bool          `yaml:"-"                        json:"dependencies_met,omitempty"`
	BlockedBy       []string       `yaml:"-"                        json:"blocked_by,omitempty"`
	Context         []string       `yaml:"context,omitempty"        json:"context,omitempty"`
	Labels          []string       `yaml:"labels,omitempty"         json:"labels,omitempty"`
	Skills          *[]string      `yaml:"skills,omitempty"         json:"skills,omitempty"`
	Source          *Source        `yaml:"source,omitempty"         json:"source,omitempty"`
	Custom          map[string]any `yaml:"custom,omitempty"          json:"custom,omitempty"`
	// Assignee is an informational responsibility label: bare username of the
	// responsible human, fully independent of AssignedAgent (execution claim).
	// Human-only via the API.
	Assignee   string `yaml:"assignee,omitempty"       json:"assignee,omitempty"`
	Autonomous bool   `yaml:"autonomous,omitempty"           json:"autonomous"`
	// Model pins (agent backend): explicit per-card OpenRouter slugs overriding
	// the complexity selector. Human-set only - never writable via the MCP
	// agent surface. Empty = selector/default applies.
	ModelOrchestrator string `yaml:"model_orchestrator,omitempty" json:"model_orchestrator,omitempty"`
	ModelCoder        string `yaml:"model_coder,omitempty"        json:"model_coder,omitempty"`
	ModelReviewer     string `yaml:"model_reviewer,omitempty"     json:"model_reviewer,omitempty"`
	// MaxCapability, when true, tells the agent backend to ignore cost and
	// select the most capable model in the card's tier. Human-set only, like
	// the model pins.
	MaxCapability bool `yaml:"max_capability,omitempty" json:"max_capability,omitempty"`
	// Mob session discussion fields (agent backend). MobParticipants >= 2
	// convenes N internal discussion seats in the phases listed in MobPhases
	// (subset of plan/review/execute; empty = backend default). MobGuests
	// names operator-registered external participants from the server's
	// mob.guests registry. Human-set only, like the model pins - never
	// writable via the MCP agent surface.
	MobParticipants int      `yaml:"mob_participants,omitempty" json:"mob_participants,omitempty"`
	MobPhases       []string `yaml:"mob_phases,omitempty"       json:"mob_phases,omitempty"`
	MobGuests       []string `yaml:"mob_guests,omitempty"       json:"mob_guests,omitempty"`
	// Verify overrides the project's verify gate for this card, merged
	// field-by-field over it at trigger time (see ResolveVerify). Human-set
	// only, like the model pins - never writable via the MCP agent surface.
	Verify   *VerifyConfig `yaml:"verify,omitempty"             json:"verify,omitempty"`
	Vetted   bool          `yaml:"vetted,omitempty"             json:"vetted"`
	CreatePR bool          `yaml:"create_pr,omitempty"          json:"create_pr,omitempty"`
	// AwaitCI, when true, keeps the card in review after the PR is opened
	// until the PR's checks pass; the agent's pr_gates phase watches CI,
	// fixes failures (bounded rounds), and only then transitions to done.
	// Human-set only. Meaningful only when a PR exists (create_pr).
	AwaitCI bool `yaml:"await_ci,omitempty"           json:"await_ci,omitempty"`
	// AwaitCopilotReview, when true, has the pr_gates phase request a GitHub
	// Copilot code review on the PR, wait for it, and address valid findings
	// before the CI gate / done. Human-set only. Meaningful only when a PR
	// exists (create_pr).
	AwaitCopilotReview bool `yaml:"await_copilot_review,omitempty" json:"await_copilot_review,omitempty"`
	// MergePR, when true, has the pr_gates phase merge the PR into its base
	// branch (merge commit) once the CI gate passes - a repo with no checks
	// included. Human-set only. Meaningful only with await_ci on a card that
	// opens a PR; a refused merge parks the card instead of completing it.
	MergePR        bool   `yaml:"merge_pr,omitempty"           json:"merge_pr,omitempty"`
	BranchName     string `yaml:"branch_name,omitempty"        json:"branch_name,omitempty"`
	BaseBranch     string `yaml:"base_branch,omitempty"        json:"base_branch,omitempty"`
	PRUrl          string `yaml:"pr_url,omitempty"             json:"pr_url,omitempty"`
	ReviewAttempts int    `yaml:"review_attempts,omitempty"    json:"review_attempts,omitempty"`
	WorkerStatus   string `yaml:"worker_status,omitempty"      json:"worker_status,omitempty"`
	// Phase is the autonomous orchestrator's position within the run
	// (plan|execute|judge|document|review|integrate|pr_gates|done). Orthogonal to State: State is the
	// board lifecycle, Phase is agent progress inside it. Empty for cards not
	// driven by the agent backend.
	Phase          string        `yaml:"phase,omitempty"            json:"phase,omitempty"`
	TokenUsage     *TokenUsage   `yaml:"token_usage,omitempty"      json:"token_usage,omitempty"`
	UsageBreakdown []UsageBucket `yaml:"usage_breakdown,omitempty"  json:"usage_breakdown,omitempty"`
	// SubtaskCostUSD is the summed estimated cost of this card's direct
	// subtasks. Computed on read (GetCard enrichment), never persisted.
	SubtaskCostUSD float64 `yaml:"-" json:"subtask_cost_usd,omitempty"`
	// SubtaskCostHasEstimates reports whether any direct subtask's cost
	// includes rate-table-estimated buckets. Computed on read alongside
	// SubtaskCostUSD, never persisted.
	SubtaskCostHasEstimates bool `yaml:"-" json:"subtask_cost_has_estimates,omitempty"`
	// SubtaskCostHasUnpriced reports whether any direct subtask holds metered
	// usage with no price, which SubtaskCostUSD leaves out. Computed on read
	// alongside SubtaskCostUSD, never persisted.
	SubtaskCostHasUnpriced bool `yaml:"-" json:"subtask_cost_has_unpriced,omitempty"`
	// SubtaskUsage lists each direct subtask's usage buckets. Computed on
	// read alongside SubtaskCostUSD, never persisted.
	SubtaskUsage []SubtaskUsage `yaml:"-" json:"subtask_usage,omitempty"`
	// ParkResetsAt is when the usage limit that parked the run resets, read from
	// this instance's ops.db while parked; never written to card YAML.
	ParkResetsAt *time.Time `yaml:"-" json:"park_resets_at,omitempty"`
	// InPlaybooks lists the IDs of playbooks holding a card entry for this
	// card. Computed on read, never persisted.
	InPlaybooks []string `yaml:"-" json:"in_playbooks,omitempty"`
	// PlaybookLock names the runnable playbook that owns this card's
	// autonomous, create_pr, await_ci, merge_pr and base_branch settings.
	// RunStatus is that playbook's run status while a run is active, else
	// empty. Computed on read, never persisted.
	PlaybookLock *CardPlaybookLock `yaml:"-" json:"playbook_lock,omitempty"`
	// Sentinel marks a card Sentinel touched, from its latest heal. Computed on
	// read, never persisted.
	Sentinel    *SentinelMark   `yaml:"-" json:"sentinel,omitempty"`
	Created     time.Time       `yaml:"created"                    json:"created"`
	Updated     time.Time       `yaml:"updated"                    json:"updated"`
	ActivityLog []ActivityEntry `yaml:"activity_log,omitempty"     json:"activity_log,omitempty"`
	Body        string          `yaml:"-"                          json:"body"`
}

// ActivityEntry represents a log entry from an agent working on a card.
type ActivityEntry struct {
	Agent     string    `yaml:"agent"           json:"agent"`
	Timestamp time.Time `yaml:"ts"              json:"ts"`
	Action    string    `yaml:"action"          json:"action"`
	Message   string    `yaml:"message"         json:"message"`
	Skill     string    `yaml:"skill,omitempty" json:"skill,omitempty"` // set for skill_engaged actions
}

// Source tracks the external origin of imported cards.
type Source struct {
	System      string `yaml:"system"       json:"system"`
	ExternalID  string `yaml:"external_id"  json:"external_id"`
	ExternalURL string `yaml:"external_url" json:"external_url"`
}

// Clone returns a copy that shares nothing with s. Nil-safe.
func (s *Source) Clone() *Source {
	if s == nil {
		return nil
	}

	c := *s

	return &c
}

// SameSource reports whether a and b name the same external item: equal
// system and external ID, on the same host. The host keeps one key from two
// sites apart; a missing ID or a URL that does not parse never matches.
func SameSource(a, b *Source) bool {
	if a == nil || b == nil || a.System != b.System || a.ExternalID == "" || a.ExternalID != b.ExternalID {
		return false
	}

	ua, err := url.Parse(a.ExternalURL)
	if err != nil {
		return false
	}

	ub, err := url.Parse(b.ExternalURL)
	if err != nil {
		return false
	}

	return strings.EqualFold(ua.Hostname(), ub.Hostname())
}

// TokenUsage tracks cumulative token consumption and estimated cost for a card.
type TokenUsage struct {
	Model               string  `yaml:"model,omitempty"                json:"model,omitempty"`
	PromptTokens        int64   `yaml:"prompt_tokens"                  json:"prompt_tokens"`
	CompletionTokens    int64   `yaml:"completion_tokens"              json:"completion_tokens"`
	CacheReadTokens     int64   `yaml:"cache_read_tokens,omitempty"    json:"cache_read_tokens,omitempty"`
	CacheCreationTokens int64   `yaml:"cache_creation_tokens,omitempty" json:"cache_creation_tokens,omitempty"`
	EstimatedCostUSD    float64 `yaml:"estimated_cost_usd"             json:"estimated_cost_usd"`
}

// Cost basis and cost source values a usage bucket stores. The metered basis
// is empty and the subscription basis is protocol.CostBasisSubscription.
const (
	// CostBasisUnpriced marks metered usage that had neither a gateway cost
	// nor a published price. CM stores it; report_usage never accepts it.
	CostBasisUnpriced = "unpriced"

	CostSourceActual    = "actual"
	CostSourceEstimated = "estimated"
	CostSourceNone      = "none"
)

// UsageBucket is one merged (agent, model) row of token/cost attribution.
// CostSource records whether CostUSD came from the provider or Claude Code
// (actual), from a published price (estimated), or from neither (none);
// recalculation must never overwrite actual.
type UsageBucket struct {
	Agent string `yaml:"agent" json:"agent"`
	Model string `yaml:"model" json:"model"`
	// Role is the orchestrator role the spend served (plan|execute|judge|
	// document|review|gates), taken from the report's phase or the card's
	// phase at report time. Empty on buckets written before roles existed.
	Role string `yaml:"role,omitempty" json:"role,omitempty"`
	// Steps lists the model-call kinds beyond the primary phase call that
	// fed this bucket (mob_seat, mob_moderator, gate, ...), sorted.
	Steps               []string `yaml:"steps,omitempty"                 json:"steps,omitempty"`
	PromptTokens        int64    `yaml:"prompt_tokens"                   json:"prompt_tokens"`
	CompletionTokens    int64    `yaml:"completion_tokens"               json:"completion_tokens"`
	CacheReadTokens     int64    `yaml:"cache_read_tokens,omitempty"     json:"cache_read_tokens,omitempty"`
	CacheCreationTokens int64    `yaml:"cache_creation_tokens,omitempty" json:"cache_creation_tokens,omitempty"`
	CostUSD             float64  `yaml:"cost_usd"                        json:"cost_usd"`
	CostSource          string   `yaml:"cost_source"                     json:"cost_source"`
	// CountsSource records whether the token counts came from a trusted
	// collector reading real usage frames ("collector") or from the agent's own
	// estimate (empty = self-reported). Sticky once "collector".
	CountsSource string `yaml:"counts_source,omitempty" json:"counts_source,omitempty"`
	// CostBasis separates flat-rate subscription usage ("subscription") and
	// metered usage with no price ("unpriced") from priced metered usage
	// (empty). It is part of the bucket identity.
	CostBasis string `yaml:"cost_basis,omitempty" json:"cost_basis,omitempty"`
}

// SubtaskUsage is one direct subtask's usage breakdown, attached to the
// parent on read so the card panel can list subtask spend without fetching
// each subtask.
type SubtaskUsage struct {
	CardID  string        `json:"card_id"`
	Buckets []UsageBucket `json:"buckets"`
}

// SentinelMark is the board icon state of a card Sentinel touched. Action is
// healing, healed, edited, parked, created or analysing. Working is true
// while Sentinel is acting on the card: the board animates the icon.
type SentinelMark struct {
	Action  string `json:"action"`
	Label   string `json:"label"`
	Working bool   `json:"working,omitempty"`
}

// CardPlaybookLock is the derived pointer from a card to the runnable
// playbook that forces its execution settings.
type CardPlaybookLock struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	RunStatus string `json:"run_status,omitempty"`
}

// Active reports whether the owning playbook's run is running or waiting,
// which disables the card's own run button. Nil-safe.
func (l *CardPlaybookLock) Active() bool {
	return l != nil && (l.RunStatus == RunStatusRunning || l.RunStatus == RunStatusWaiting)
}

// ParkReset is the stored reset time of a parked card's usage limit and when
// this instance recorded it.
type ParkReset struct {
	ResetsAt, RecordedAt time.Time
}

// CreatedAfter reports whether the card was created after t. A record made
// before its card was created belongs to an earlier card with the same ID.
func (c *Card) CreatedAfter(t time.Time) bool { return c.Created.After(t) }

// HasPlaybookSettings reports whether the card already carries the settings
// a runnable playbook forces: autonomous, create_pr, await_ci and merge_pr
// on, and base_branch equal to branch.
func (c *Card) HasPlaybookSettings(branch string) bool {
	return c.Autonomous && c.CreatePR && c.AwaitCI && c.MergePR && c.BaseBranch == branch
}

// ApplyPlaybookSettings sets the five settings a runnable playbook forces.
func (c *Card) ApplyPlaybookSettings(branch string) {
	c.Autonomous = true
	c.CreatePR = true
	c.AwaitCI = true
	c.MergePR = true
	c.BaseBranch = branch
}

// NeedsVetting reports whether the card is imported content no human has
// vetted yet. Agents may not claim it, and nothing may launch it.
func (c *Card) NeedsVetting() bool {
	return c.Source != nil && !c.Vetted
}

// DependenciesBlocked reports whether the read-time enrichment found an unmet
// dependency; nil (not computed, or no dependencies) is not blocked.
func (c *Card) DependenciesBlocked() bool {
	return c.DependenciesMet != nil && !*c.DependenciesMet
}

var (
	// ErrMissingFrontmatter is returned when a card file lacks YAML frontmatter.
	ErrMissingFrontmatter = errors.New("missing YAML frontmatter")
	// ErrMalformedFrontmatter is returned when frontmatter cannot be parsed.
	ErrMalformedFrontmatter = errors.New("malformed YAML frontmatter")
)

// maxCardSize is the upper bound for card file input to prevent alias-bomb
// expansion and runaway allocations during YAML parsing (2 MiB).
const maxCardSize = 2 * 1024 * 1024

const (
	// MaxActivityLogEntries caps a card's activity log, claim and release
	// entries aside. Older entries are dropped but preserved in git history.
	MaxActivityLogEntries = 50
	// StateChangedAction is the activity action written on every transition.
	StateChangedAction = "state_changed"
	// ClaimedAction and ReleasedAction bracket one claim. They are kept
	// outside the cap so a card's worked time stays derivable from its log.
	ClaimedAction  = "claimed"
	ReleasedAction = "released"
	// MergeAction is the activity action written by the sync resolver when a
	// three-way merge overrode, re-minted or dropped something.
	MergeAction = "merge"
)

// TrimActivityLog enforces MaxActivityLogEntries on the entries other than
// claims and releases, dropping non-transition entries oldest-first and only
// then the oldest transitions. Claim and release entries are always kept.
func TrimActivityLog(log []ActivityEntry) []ActivityEntry {
	capped := 0

	for _, e := range log {
		if !isClaimEntry(e) {
			capped++
		}
	}

	if capped <= MaxActivityLogEntries {
		return log
	}

	excess := capped - MaxActivityLogEntries
	out := make([]ActivityEntry, 0, len(log))

	for _, e := range log {
		if excess > 0 && e.Action != StateChangedAction && !isClaimEntry(e) {
			excess--

			continue
		}

		out = append(out, e)
	}

	// Still over the cap: only transitions are left to drop, oldest first.
	out = slices.DeleteFunc(out, func(e ActivityEntry) bool {
		if excess > 0 && !isClaimEntry(e) {
			excess--

			return true
		}

		return false
	})

	return out
}

func isClaimEntry(e ActivityEntry) bool {
	return e.Action == ClaimedAction || e.Action == ReleasedAction
}

// ValidPhase reports whether p is a recognized orchestrator phase. Empty
// clears the field and is always valid. Keep "judge": older worker images
// still write it on every run, and rejecting it fails the run after execute.
func ValidPhase(p string) bool {
	switch p {
	case "", "plan", "execute", "judge", "document", "review", "integrate", "pr_gates", "done":
		return true
	}

	return false
}

// frontmatterDelimiter is the YAML frontmatter boundary marker used for
// the opening delimiter (must appear at the very start of the file).
var frontmatterDelimiter = []byte("---")

// frontmatterClose is the closing delimiter that must be preceded by a
// newline so that literal "---" inside quoted YAML values or the body does
// not split the document unexpectedly.
var frontmatterClose = []byte("\n---")

// ParseCard parses a card file containing YAML frontmatter and markdown body.
// The file format is:
//
//	---
//	yaml frontmatter
//	---
//	markdown body
func ParseCard(data []byte) (*Card, error) {
	// Reject inputs that exceed the size limit before any allocation.
	if len(data) > maxCardSize {
		return nil, fmt.Errorf("%w: file exceeds maximum size of %d bytes", ErrMalformedFrontmatter, maxCardSize)
	}

	// Normalize line endings: convert \r\n to \n
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))

	// The file must start with "---\n" (the opening delimiter).
	if !bytes.HasPrefix(data, append(frontmatterDelimiter, '\n')) {
		return nil, ErrMissingFrontmatter
	}

	// Skip past the opening "---\n".
	rest := data[4:]

	// Find the closing "\n---" delimiter so that "---" embedded inside
	// quoted YAML values or the body section does not split the document.
	before, after, ok := bytes.Cut(rest, frontmatterClose)
	if !ok {
		return nil, ErrMissingFrontmatter
	}

	yamlContent := bytes.TrimSpace(before)
	if len(yamlContent) == 0 {
		return nil, ErrMissingFrontmatter
	}

	var card Card
	if err := yaml.Unmarshal(yamlContent, &card); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMalformedFrontmatter, err)
	}

	// Everything after "\n---" is the body; consume the delimiter itself
	// plus any single trailing newline that follows it.
	body := after
	if len(body) > 0 && body[0] == '\n' {
		body = body[1:]
	}

	card.Body = string(body)

	return &card, nil
}

// SerializeCard converts a Card to its file representation with YAML frontmatter.
func SerializeCard(card *Card) ([]byte, error) {
	var buf bytes.Buffer

	// Write opening delimiter
	buf.WriteString("---\n")

	// Marshal YAML frontmatter
	yamlData, err := yaml.Marshal(card)
	if err != nil {
		return nil, fmt.Errorf("marshal card: %w", err)
	}

	buf.Write(yamlData)

	// Write closing delimiter
	buf.WriteString("---\n")

	buf.WriteString(card.Body)

	// Ensure trailing newline
	result := buf.Bytes()
	if len(result) > 0 && result[len(result)-1] != '\n' {
		result = append(result, '\n')
	}

	return result, nil
}
