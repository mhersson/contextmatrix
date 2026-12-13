# Data Model & Domain Rules

Cards are markdown files with YAML frontmatter under
`<project>/tasks/<ID>.md` in the boards repo; `.board.yaml` holds the project
config. This document is the canonical reference for card parsing, the state
machine, validation and the Go types. Component wiring and the trust model
live in [architecture](architecture.md); the HTTP surface in the
[API reference](api-reference.md).

## Key domain rules

1. **Card IDs** are `PREFIX-NNN`, zero-padded to three digits and growing
   past three when needed (`ALPHA-001`, `ALPHA-1000`). The server allocates
   them from `next_id` in `.board.yaml` only after the create passes
   validation and the duplicate guards, so a refused or deduplicated create
   leaves `next_id` unchanged. Immutable.

2. **State transitions are enforced.** Transitions come from `.board.yaml`
   `transitions`; an invalid one returns 409 Conflict. `stalled` and
   `not_planned` are required built-in states (config validation rejects a
   project without them in `states` and `transitions`).
   - `stalled` is system-managed: any state may go to `stalled` on heartbeat
     timeout without listing it, but leaving `stalled` follows
     `transitions.stalled`. Entering `stalled` clears the claim.
   - `not_planned` follows normal rules: only states that list it can reach
     it, and nothing automatic ever moves a card there. It is terminal:
     entering it clears the claim, flushes deferred commits and removes the
     card from active-agent and open-task counts.
   - Terminal states (`done`, `not_planned`) are absorbing for the path
     walker (`FindShortestPath`, used by `TransitionTo` and therefore by
     `complete_task`): a card leaves `not_planned` only by a single explicit
     transition, and no path routes through a terminal state. Without this,
     completing a cancelled card would walk `not_planned` -> `todo` -> `done`.
     `not_planned` -> `todo` stays the way a human resumes a card.
   - A card that is an entry of a playbook with a `running` or `waiting` run
     cannot leave `done` or `not_planned` by any path (transition, `PATCH`,
     MCP): 409 `CARD_REOPEN_DURING_RUN`, naming the playbook. The
     runner acts on the first incomplete entry, so a reopened card ahead of
     the run's live card would be launched beside it. Stop the run first.
   - `depends_on` gates `in_progress`: a transition or `PATCH` into
     `in_progress` fails with `ErrDependenciesNotMet` (409) while any
     dependency is not `done`; `not_planned` does not satisfy a dependency.
     Every launch is gated on the same rule: UI/REST Run answers
     `409 DEPENDENCIES_NOT_MET` with details `blocked by <ID>, ...`; MCP
     `run_card` returns a tool error naming the blockers; a playbook step
     waits with the reason `dependencies not met: blocked by <ID>`.
     `get_ready_tasks` and the `dependencies_met` read-time field use the
     same rule; `blocked_by` lists the ids that fail it. The claim itself is not gated: `claim_card` takes the claim
     first and then runs the `todo` -> `in_progress` transition, so on a
     blocked card the claim stands, the card stays in `todo`, and the
     response carries `auto_transition_failed: true` with the reason. The
     REST claim endpoint never auto-transitions.

3. **One agent per card.** `POST .../cards/{id}/claim` returns 409 if the
   card is claimed. Only the assigned agent may mutate a claimed card:
   `X-Agent-ID` must match `assigned_agent` or the API returns 403. Unclaimed
   cards can be mutated by anyone. A terminal card cannot be claimed
   (`ErrCardTerminal`, 409) except by the agent already holding the claim: an
   agent keeps its claim through `done` until `ReleaseCard` flushes its
   deferred commits, so a re-claim there is a heartbeat refresh.

   On a shared board (`boards.shared: true`) ownership is the pair
   `(assigned_agent, claimed_via)`: the same agent ID claiming through
   another instance is refused with 409 while that instance's lease is live,
   and takes the card over with a higher `claim_epoch` once it has expired.
   `PATCH`, `DELETE`, `add_log` and `complete_task` check the pair. A
   claim with no `claimed_via` predates shared boards and is honoured by any
   instance. See [shared boards](shared-boards.md).

4. **Human identity.** Humans use agent IDs prefixed `human:` (`human:alice`).
   The claim system treats them like any agent. The web UI keeps its agent ID
   in localStorage and sends it as `X-Agent-ID`.

5. **Every mutation auto-commits**, with optional deferral. Commit messages
   are `[contextmatrix] CARD-ID: description` for system commits and
   `[agent:AGENT-ID] CARD-ID: description` for attributed ones. With
   `boards.git_deferred_commit: true` a claimed card's mutations are batched
   into one commit flushed on release, force-release, stall, a terminal
   worker status (`completed`, `failed`, `killed`), a `report_usage` on an
   unclaimed card, or entry into `review` or `not_planned`. Card creation and
   deletion, and any update, state change, log entry or parent
   auto-transition on a card that was unclaimed when the mutation started
   (REST or MCP alike), always commit immediately. At startup a non-shared
   auto-commit repo commits any leftover dirty paths as
   `[contextmatrix] recover uncommitted changes`.

6. **Activity log is append-only, capped at 50 entries.** Agents append via
   the `add_log` MCP tool; entries past 50 drop from the file (oldest first)
   but stay in git history. The server writes `claimed` when a claim starts
   (not when the holder re-claims) and `released` under the holder's name
   when it ends: release, force release, takeover, stall, `not_planned`, a
   terminal worker status and the merge resolver's `not_planned` repair.
   These two are kept outside the cap, so the board can derive card
   timing from them. On a shared repo the merge resolver in
   `internal/boardmerge` also writes entries with `agent: system`, action
   `merge` and message `<rule>: <detail> (instance <id>)` for an overridden
   field, a re-minted card, a dangling reference an invariant repair dropped,
   and an invalid merge that fell back to the remote version. The rules
   `claim.epoch_wins`, `claim.terminal_over_stall`, `claim.double_claim` and
   `claim.active_over_release` record which side's claim tuple survived.

7. **Heartbeat timeout.** When `last_heartbeat` is older than
   `heartbeat_timeout` (default `30m`), `CardService.StartTimeoutChecker`
   (`internal/service/service_locks.go`) sets the card to `stalled`, clears
   the claim, commits and publishes `CardStalled`. `lock.Manager.FindStalled`
   only enumerates candidates and never mutates. The same sweep reaps
   abandoned work: an `in_progress` card with no claim and no active subtask
   (a parent whose run died, or a standalone card worked without a claim),
   untouched within the timeout, is stalled as well; a parent is never itself
   claimed and would otherwise never time out.

   `last_heartbeat` is refreshed by the `heartbeat` MCP tool and by any
   owner-attributed mutation (`update_card`, `add_log`, `transition_card`,
   `report_usage`, `start_review`, `complete_task`) as part of that write.
   Only the owning agent's activity counts: a mutation by anyone else, or one
   with no attribution, never bumps it. REST `PATCH` passes `X-Agent-ID`
   through, so it bumps when the header names the owner.

   On a shared board a heartbeat is recorded in memory and the file's
   `last_heartbeat` (the lease) is rewritten only when older than
   `boards.lease_interval` (default `5m`); `lock.Manager.LastBeat` returns the
   newer of the two and every read path, the stall checker and the dashboard
   use it. The live beat counts only while the card carries this instance's
   claim. The stall checker acts on claims this instance granted and on
   claims with no `claimed_via`. A claim another instance granted is stalled
   only after its pushed lease has stayed unchanged for `boards.lease_timeout`
   (default `1h`) on the local clock, following a recent pull, through a
   push-verified sync cycle; the stall bumps `claim_epoch`. A claim the
   remote has not confirmed for `lease_timeout` is fenced: release,
   transition, state patch and worker-status writes return 403
   `AGENT_MISMATCH` until a sync cycle succeeds; heartbeats pass, and the
   stall checker skips the card. The fence lives in memory, so after a
   restart every own claim is fenced until the startup cycle succeeds.

8. **External source tracking.** Imported cards (Jira, GitHub Issues) record
   origin in `source`. `source.external_id` is indexed and queryable via
   `GET .../cards?external_id=PROJ-1234`, which makes imports idempotent.
   `source` is immutable after creation. `source.external_url` must use
   `http` or `https`; any other scheme is rejected at write time with 422
   (`ErrInvalidExternalURL`).

9. **Human vetting gate for imported cards.** Cards with a `source` carry
   `vetted`, `false` on creation. A non-human agent cannot claim an unvetted
   card (`ClaimCard` returns 403 `CARD_NOT_VETTED`); a human toggles
   `vetted: true` in the web UI first. An unvetted card also cannot be run
   (the run endpoint returns 403 for any caller), make-runnable refuses while
   one is a non-terminal playbook entry, and a playbook run waits on it until
   it is vetted.
   - Internal cards (no `source`) are never gated or redacted; new ones are
     written with `vetted: true`.
   - `vetted` is human-only: agents get 403 `HUMAN_ONLY_FIELD` via REST, and
     the MCP `update_card` tool does not expose it.
   - `get_ready_tasks` excludes unvetted external cards. For non-human MCP
     callers, `get_card` and `get_task_context` redact an unvetted card's
     title, body and `branch_name` and drop its activity log, `context` and
     source `external_url`; `list_cards` and the mutation responses
     redact its title and `branch_name` and drop its `context` and source
     `external_url`; the playbook tools redact its
     title. "Unvetted" means imported (has a `source`) and not yet vetted. A caller is human only with a `human:<name>`
     `agent_id`; tools with no `agent_id` treat the caller as non-human.
   - The web UI shows an "unvetted" badge and a warning banner.

10. **Parent auto-transitions.** When a subtask actually transitions to
    `in_progress` (via `PatchCard` or the state machine) and
    its parent is in `todo`, the parent moves to `in_progress`. A claim alone
    does not trigger this: `Manager.Claim` never changes `state`. When all
    subtasks are `done` the parent stays `in_progress`; the orchestrator runs
    documentation, then moves the parent to `review`. `complete_task`
    reports when all siblings are done so the caller knows documentation can
    proceed.

11. **Subtask type is automatic and immutable.** `parent` is set only at
    create; no API changes it afterwards. `type` follows from it:

    | Scenario                                     | Behaviour                                                    |
    | -------------------------------------------- | ------------------------------------------------------------ |
    | Created with a non-empty `parent`            | `type` forced to `subtask`                                   |
    | Created with no `parent` and `type: subtask` | rejected with 422 `VALIDATION_ERROR`; no card ID is consumed |
    | `PatchCard` sets `type: subtask`             | rejected with 422                                            |
    | `PatchCard` changes the `type` of a subtask  | rejected with 422                                            |

    `subtask` is built in and never listed in `.board.yaml` `types`.

12. **Duplicate subtask guard.** `CreateCard` with a `parent` looks for an
    existing subtask under that parent whose title matches (case-insensitive,
    trimmed) in a non-terminal state. On a match the existing card is
    returned; the handler still answers 201 with the card, so callers need no
    special case. This keeps an agent that re-enters subtask creation after a
    crash or context reset from orphaning duplicates.
    - The check runs under `writeMu`; no TOCTOU race.
    - `next_id` is left unchanged.
    - A matching subtask that is `done` or `not_planned` does not block:
      re-doing finished work is intentional.

13. **Duplicate source guard.** `CreateCard` with a `source` that has a
    `system` and an `external_id` looks for a card in the same project with
    the same source: equal `system` and `external_id`, and the same
    `external_url` host, compared case-insensitively (two sources without a
    URL match). On a match the existing card is returned in any state, and
    the handler answers 201 with it, as for the duplicate subtask guard. On
    a shared boards repo the check runs after the sync cycle has merged the
    peer's latest push, so a card a peer has pushed is found. Two creates
    whose cycles overlap, both fetching before either pushes, can still each
    write a card.
    - The same key from another host, a source without an `external_id`, or
      an `external_url` that does not parse never matches.
    - A card whose `custom.jira_issue_id` is set and differs from the
      create's is another Jira issue under the same key and does not match.
    - No `card.created` event is published for the returned card, and
      `next_id` is left unchanged.

14. **Card deletion requires no subtasks and no open dependents.**
    `DELETE .../cards/{id}` removes the file (`os.Remove`) and enqueues a
    `CommitKindFile` commit; go-git records the deletion when the missing path
    is staged. It returns 422 `VALIDATION_ERROR` if the card has subtasks or a
    card outside `done` and `not_planned` lists it in `depends_on`, since that
    dependent could never satisfy its gate again. A terminal dependent keeps the
    dangling id. It returns 403 if the card is claimed by another agent, and
    409 `WORKER_CONFLICT` while its `worker_status` is `queued` or `running`
    and it is not `done` or `not_planned`. The web UI enables Delete only for
    `todo` or `not_planned` cards with no `assigned_agent`, behind a
    `ConfirmModal`.

## Card file format

```yaml
---
id: ALPHA-001
title: Implement user auth
project: project-alpha
type: task
state: in_progress
priority: high
assigned_agent: claude-7a3f
last_heartbeat: 2026-03-30T14:30:00Z
claimed_via: laptop-3f9a2c   # granting instance (shared boards only)
claimed_at: 2026-03-30T14:00:00Z
claim_epoch: 4               # bumped on claim, release, stall, terminal move
parent: ""
subtasks: [ALPHA-003, ALPHA-004] # not written by any API; children carry `parent`
depends_on: []
context:
  - src/auth/
  - docs/auth-spec.md
labels: [backend, security]
source:
  system: jira
  external_id: PROJ-1234
  external_url: https://company.atlassian.net/browse/PROJ-1234
vetted: true
custom:
  some_key: some_value
assignee: alice
autonomous: true
create_pr: true
branch_name: alpha-001/implement-user-auth
base_branch: develop
pr_url: https://github.com/org/repo/pull/42
review_attempts: 0
worker_status: ""
token_usage:
  model: claude-sonnet-4-6
  prompt_tokens: 12340
  completion_tokens: 5670
  cache_read_tokens: 80000     # omitted when zero
  cache_creation_tokens: 4000  # omitted when zero
  estimated_cost_usd: 0.122
created: 2026-03-30T10:00:00Z
updated: 2026-03-30T14:30:00Z
activity_log:
  - agent: claude-7a3f
    ts: 2026-03-30T14:30:00Z
    action: status_update
    message: "JWT middleware done"
---
## Plan
...
## Progress
...
## Notes
...
```

A subtask looks the same except `type` is `subtask` and `parent` is set
(rule 11); it carries no `branch_name`:

```yaml
---
id: ALPHA-003
title: Implement token refresh
project: project-alpha
type: subtask
state: todo
priority: high
parent: ALPHA-001
depends_on: []
labels: [backend]
created: 2026-03-30T11:00:00Z
updated: 2026-03-30T11:00:00Z
---
```

The frontmatter is delimited by `---` lines; the body is free markdown.
Parsing splits on `---`: the first element is empty, the second YAML, the
third the body.

### `skills` (optional, `*[]string`)

Task-skill names mounted into the worker container's `/run/cm-skills`.
Three states:

| Value                   | Meaning                                                                          |
| ----------------------- | -------------------------------------------------------------------------------- |
| absent (`nil`)          | inherit the project's `default_skills`, else the full set from `task_skills.dir` |
| `skills: []`            | no specialist skills for this card                                               |
| `skills: [name1, name2]` | only these are mounted                                                          |

A subtask created with `parent` set and no `skills` copies the parent's value
once at creation; later parent edits do not propagate. Settable via
`update_card`, REST `PATCH` (`skills_clear: true` resets to `nil`, since JSON
cannot express "absent" on a patch), hand-editing, or the per-card selector in
the card panel; project defaults via Project Settings. See
[agent workflow](agent-workflow.md) for the task-skill channel.

## Go type definitions

These match `internal/board/card.go` field for field.

```go
// internal/board/card.go

type Card struct {
    ID                      string            `yaml:"id"                              json:"id"`
    Title                   string            `yaml:"title"                           json:"title"`
    Project                 string            `yaml:"project"                         json:"project"`
    Type                    string            `yaml:"type"                            json:"type"`
    State                   string            `yaml:"state"                           json:"state"`
    Priority                string            `yaml:"priority"                        json:"priority"`
    AssignedAgent           string            `yaml:"assigned_agent,omitempty"        json:"assigned_agent,omitempty"`
    LastHeartbeat           *time.Time        `yaml:"last_heartbeat,omitempty"        json:"last_heartbeat,omitempty"`
    ClaimedVia              string            `yaml:"claimed_via,omitempty"           json:"claimed_via,omitempty"`
    ClaimedAt               *time.Time        `yaml:"claimed_at,omitempty"            json:"claimed_at,omitempty"`
    ClaimEpoch              int               `yaml:"claim_epoch,omitempty"           json:"claim_epoch,omitempty"`
    Parent                  string            `yaml:"parent,omitempty"                json:"parent,omitempty"`
    Subtasks                []string          `yaml:"subtasks,omitempty"              json:"subtasks,omitempty"`
    DependsOn               []string          `yaml:"depends_on,omitempty"            json:"depends_on,omitempty"`
    DependenciesMet         *bool             `yaml:"-"                               json:"dependencies_met,omitempty"`
    BlockedBy               []string          `yaml:"-"                               json:"blocked_by,omitempty"`
    Context                 []string          `yaml:"context,omitempty"               json:"context,omitempty"`
    Labels                  []string          `yaml:"labels,omitempty"                json:"labels,omitempty"`
    Skills                  *[]string         `yaml:"skills,omitempty"                json:"skills,omitempty"`
    Source                  *Source           `yaml:"source,omitempty"                json:"source,omitempty"`
    Custom                  map[string]any    `yaml:"custom,omitempty"                json:"custom,omitempty"`
    Assignee                string            `yaml:"assignee,omitempty"              json:"assignee,omitempty"`
    Autonomous              bool              `yaml:"autonomous,omitempty"            json:"autonomous"`
    ModelOrchestrator       string            `yaml:"model_orchestrator,omitempty"    json:"model_orchestrator,omitempty"`
    ModelCoder              string            `yaml:"model_coder,omitempty"           json:"model_coder,omitempty"`
    ModelReviewer           string            `yaml:"model_reviewer,omitempty"        json:"model_reviewer,omitempty"`
    MaxCapability           bool              `yaml:"max_capability,omitempty"        json:"max_capability,omitempty"`
    MobParticipants         int               `yaml:"mob_participants,omitempty"      json:"mob_participants,omitempty"`
    MobPhases               []string          `yaml:"mob_phases,omitempty"            json:"mob_phases,omitempty"`
    MobGuests               []string          `yaml:"mob_guests,omitempty"            json:"mob_guests,omitempty"`
    Verify                  *VerifyConfig     `yaml:"verify,omitempty"                json:"verify,omitempty"`
    Vetted                  bool              `yaml:"vetted,omitempty"                json:"vetted"`
    CreatePR                bool              `yaml:"create_pr,omitempty"             json:"create_pr,omitempty"`
    AwaitCI                 bool              `yaml:"await_ci,omitempty"              json:"await_ci,omitempty"`
    AwaitCopilotReview      bool              `yaml:"await_copilot_review,omitempty"  json:"await_copilot_review,omitempty"`
    MergePR                 bool              `yaml:"merge_pr,omitempty"              json:"merge_pr,omitempty"`
    BranchName              string            `yaml:"branch_name,omitempty"           json:"branch_name,omitempty"`
    BaseBranch              string            `yaml:"base_branch,omitempty"           json:"base_branch,omitempty"`
    PRUrl                   string            `yaml:"pr_url,omitempty"                json:"pr_url,omitempty"`
    ReviewAttempts          int               `yaml:"review_attempts,omitempty"       json:"review_attempts,omitempty"`
    WorkerStatus            string            `yaml:"worker_status,omitempty"         json:"worker_status,omitempty"`
    Phase                   string            `yaml:"phase,omitempty"                 json:"phase,omitempty"`
    TokenUsage              *TokenUsage       `yaml:"token_usage,omitempty"           json:"token_usage,omitempty"`
    UsageBreakdown          []UsageBucket     `yaml:"usage_breakdown,omitempty"       json:"usage_breakdown,omitempty"`
    SubtaskCostUSD          float64           `yaml:"-"                               json:"subtask_cost_usd,omitempty"`
    SubtaskCostHasEstimates bool              `yaml:"-"                               json:"subtask_cost_has_estimates,omitempty"`
    SubtaskCostHasUnpriced  bool              `yaml:"-"                               json:"subtask_cost_has_unpriced,omitempty"`
    SubtaskUsage            []SubtaskUsage    `yaml:"-"                               json:"subtask_usage,omitempty"`
    ParkResetsAt            *time.Time        `yaml:"-"                               json:"park_resets_at,omitempty"`
    InPlaybooks             []string          `yaml:"-"                             json:"in_playbooks,omitempty"`
    PlaybookLock            *CardPlaybookLock `yaml:"-"                             json:"playbook_lock,omitempty"`
    Sentinel                *SentinelMark     `yaml:"-"                               json:"sentinel,omitempty"`
    Created                 time.Time         `yaml:"created"                       json:"created"`
    Updated                 time.Time         `yaml:"updated"                         json:"updated"`
    ActivityLog             []ActivityEntry   `yaml:"activity_log,omitempty"          json:"activity_log,omitempty"`
    Body                    string            `yaml:"-"                               json:"body"`
}

type ActivityEntry struct {
    Agent     string    `yaml:"agent"           json:"agent"`
    Timestamp time.Time `yaml:"ts"              json:"ts"`
    Action    string    `yaml:"action"          json:"action"`
    Message   string    `yaml:"message"         json:"message"`
    Skill     string    `yaml:"skill,omitempty" json:"skill,omitempty"` // set on skill_engaged actions
}

type Source struct {
    System      string `yaml:"system"       json:"system"`
    ExternalID  string `yaml:"external_id"  json:"external_id"`
    ExternalURL string `yaml:"external_url" json:"external_url"`
}

type TokenUsage struct {
    Model               string  `yaml:"model,omitempty"                 json:"model,omitempty"`
    PromptTokens        int64   `yaml:"prompt_tokens"                   json:"prompt_tokens"`
    CompletionTokens    int64   `yaml:"completion_tokens"               json:"completion_tokens"`
    CacheReadTokens     int64   `yaml:"cache_read_tokens,omitempty"     json:"cache_read_tokens,omitempty"`
    CacheCreationTokens int64   `yaml:"cache_creation_tokens,omitempty" json:"cache_creation_tokens,omitempty"`
    EstimatedCostUSD    float64 `yaml:"estimated_cost_usd"              json:"estimated_cost_usd"`
}

type UsageBucket struct {
    Agent               string   `yaml:"agent"                           json:"agent"`
    Model               string   `yaml:"model"                           json:"model"`
    Role                string   `yaml:"role,omitempty"                  json:"role,omitempty"`
    Steps               []string `yaml:"steps,omitempty"                 json:"steps,omitempty"`
    PromptTokens        int64    `yaml:"prompt_tokens"                   json:"prompt_tokens"`
    CompletionTokens    int64    `yaml:"completion_tokens"               json:"completion_tokens"`
    CacheReadTokens     int64    `yaml:"cache_read_tokens,omitempty"     json:"cache_read_tokens,omitempty"`
    CacheCreationTokens int64    `yaml:"cache_creation_tokens,omitempty" json:"cache_creation_tokens,omitempty"`
    CostUSD             float64  `yaml:"cost_usd"                        json:"cost_usd"`
    CostSource          string   `yaml:"cost_source"                     json:"cost_source"`
    CountsSource        string   `yaml:"counts_source,omitempty"         json:"counts_source,omitempty"`
    CostBasis           string   `yaml:"cost_basis,omitempty"            json:"cost_basis,omitempty"`
}

type SubtaskUsage struct {
    CardID  string        `json:"card_id"`
    Buckets []UsageBucket `json:"buckets"`
}
```

`Autonomous` and `Vetted` deliberately lack JSON `omitempty` so clients can
tell "explicitly false" from "not returned". `CreatePR` keeps `omitempty`: it
defaults at create time, so an absent key in an old file reads as false.

`CacheReadTokens` and `CacheCreationTokens` are absent when zero;
`RecalculateCosts` treats missing values as 0.

**Cost formula** (per `report_usage` call and in `RecalculateCosts`):

```text
estimated_cost_usd +=
    prompt_tokens         * rate.Prompt
  + cache_read_tokens     * (rate.CacheRead  || rate.Prompt * 0.10)
  + cache_creation_tokens * (rate.CacheWrite || rate.Prompt * 1.25)
  + completion_tokens     * rate.Completion
```

`rate.CacheRead` and `rate.CacheWrite` are explicit per-token rates; zero
falls back to the prompt-derived multiplier. The catalog supplies cache rates
when the gateway publishes `input_cache_read` / `input_cache_write` pricing
(OpenRouter does; plain OpenAI-protocol gateways usually do not). The single
1.25x fallback collapses the 5-minute and 1-hour cache-write tiers; agents
pass the gateway's cache-write count as is.

### Usage breakdown

`UsageBreakdown` holds one `UsageBucket` per `(agent, model, role, cost_basis)` tuple,
merging every `report_usage` call for that tuple. It attributes cost after release
(when `assigned_agent` is cleared) and across several agents or models on
one card. Empty-agent buckets roll up to the dashboard's `unassigned` label.

- `cost_source` is `actual` when the cost was reported (`actual_cost_usd` on
  `report_usage`: the gateway's cost, or Claude Code's figure on a
  subscription report), `estimated` when priced from a known price (a
  published price of 0 prices at `$0`), and `none` when nothing priced it.
  Actual is authoritative: `RecalculateCosts` re-prices only metered
  `estimated` buckets, and a bucket that ever received an actual cost stays
  `actual`.
- `cost_basis` is `subscription` for usage served by a flat-rate Claude Code
  subscription, `unpriced` for metered usage with neither a gateway cost nor
  a known price, and empty for priced metered usage. CM sets `unpriced`
  itself; `report_usage` refuses it as input.
- `report_usage` never prices a subscription report from a rate table. Its
  bucket holds Claude Code's own figure (`cost_source: actual`), API-equivalent, not billed (see
  [Claude Code cost](remote-execution.md#cost)). A report without a figure
  adds its tokens at `$0` and opens its bucket with `cost_source: none`; an
  existing bucket keeps its source. `RecalculateCosts` leaves subscription
  buckets as stored, whatever their `cost_source`. Subscription cost counts on
  `contextmatrix_llm_subscription_cost_usd_total`, never on
  `contextmatrix_llm_cost_usd_total`.
- An `unpriced` bucket holds its tokens at `$0` with `cost_source: none`, so
  the card's cost total leaves that usage out; the
  [dashboard](api-reference.md#get-apiprojectsprojectdashboard)'s unpriced
  flags and a parent's `subtask_cost_has_unpriced` say so. It
  adds nothing to `contextmatrix_llm_cost_usd_total`, and each report with
  tokens that names a model counts on
  `contextmatrix_report_usage_unknown_model_total`. Priced and unpriced usage
  of one model are two buckets. Once the model has a price,
  `RecalculateCosts` prices the bucket and moves it into the metered bucket of
  the same agent, model and role (the sticky source rules apply), or turns it
  into one with `cost_source: estimated`; it drops an `unpriced` bucket with
  no tokens, which a shared-board merge can leave behind.
- A report with four zero token counts and no positive cost opens no bucket;
  it still adds to a matching bucket that exists.
- Token counts are caller-reported in every mode; CM never measures tokens.
  `counts_source` is `collector` when the counts came from a backend reading
  the gateway's measured usage (`source: "collector"`, which
  contextmatrix-agent sends), empty when
  self-reported (`source: "self"` or omitted). Sticky once `collector`.
- The bucket's `agent` key is `on_behalf_of` when passed, else `agent_id`.
  This lets the claim holder (whose `agent_id` must pass the ownership check)
  attribute a sub-agent's tokens under the sub-agent's name. `on_behalf_of`
  never affects authorization. The agent key has no card-panel surface (the
  Models used rail groups by role); it feeds the API and dashboard rollups.
- `role` is the orchestrator role the spend served: the `phase` on
  `report_usage`, falling back to the card's current phase, with `pr_gates`
  and `integrate` collapsed into `gates`. Only `plan`, `execute`, `judge`,
  `document`, `review` and `gates` name a role (`judge` is a legacy role:
  usage that older versions recorded still carries it); an empty role means
  the spend is unattributed - written before roles existed, seeded from legacy
  cumulative usage, or reported under `done`, an unknown phase, or no phase on
  a card without one. A roled report never merges into that bucket; it
  opens a new one beside it. `steps` lists the step words (`mob_seat`,
  `mob_moderator`, `gate`, ...) that fed the bucket beyond the primary phase
  call, sorted; `main` and unknown words are not recorded. On a shared board,
  a pre-role server merges buckets on `(agent, model)` and drops `role` and
  `steps` when it writes, and a server older than `cost_basis` drops that
  field, turning subscription and unpriced buckets into metered ones, so
  upgrade every instance that writes the board together.
- The cumulative `TokenUsage` stays equal to the bucket sum: each report
  increments both. Cards with no buckets fall back to `assigned_agent` for
  their rollup.
- `subtask_usage` (computed on `GET .../cards/{id}` and MCP `get_card`, never
  persisted, and cleared from the parent in `get_task_context`) lists each
  direct subtask's buckets as `{card_id, buckets}` in
  ID order, alongside `subtask_cost_usd`. A subtask that only has cumulative
  `token_usage` contributes one synthesized bucket marked `estimated`.

```go
// internal/board/project.go

type Repo struct {
    Name    string `yaml:"name"              json:"name"`
    URL     string `yaml:"url"               json:"url"`
    Primary bool   `yaml:"primary,omitempty" json:"primary,omitempty"`
}

type RemoteExecutionConfig struct {
    WorkerImage     string `yaml:"worker_image,omitempty"      json:"worker_image,omitempty"`
    ChatWorkerImage string `yaml:"chat_worker_image,omitempty" json:"chat_worker_image,omitempty"`
}

type GitHubImportConfig struct {
    ImportIssues    bool     `yaml:"import_issues"              json:"import_issues"`
    Owner           string   `yaml:"owner,omitempty"            json:"owner,omitempty"`
    Repo            string   `yaml:"repo,omitempty"             json:"repo,omitempty"`
    CardType        string   `yaml:"card_type,omitempty"        json:"card_type,omitempty"`
    DefaultPriority string   `yaml:"default_priority,omitempty" json:"default_priority,omitempty"`
    Labels          []string `yaml:"labels,omitempty"           json:"labels,omitempty"`
}

type ProjectConfig struct {
    Name             string                   `yaml:"name"                        json:"name"`
    DisplayName      string                   `yaml:"display_name,omitempty"      json:"display_name,omitempty"`
    Prefix           string                   `yaml:"prefix"                      json:"prefix"`
    NextID           int                      `yaml:"next_id"                     json:"next_id"`
    BoardsRepo       string                   `yaml:"-"                           json:"boards_repo,omitempty"`   // stamped on read by the composite store
    Repo             string                   `yaml:"repo,omitempty"              json:"repo,omitempty"`          // singular form; Repos takes precedence
    Repos            []Repo                   `yaml:"repos,omitempty"             json:"repos,omitempty"`         // multi-repo form; at most one Primary
    GitHubCredential string                   `yaml:"github_credential,omitempty" json:"github_credential,omitempty"`
    States           []string                 `yaml:"states"                      json:"states"`
    Types            []string                 `yaml:"types"                       json:"types"`
    Priorities       []string                 `yaml:"priorities"                  json:"priorities"`
    Transitions      map[string][]string      `yaml:"transitions"                 json:"transitions"`
    RemoteExecution  *RemoteExecutionConfig   `yaml:"remote_execution,omitempty"  json:"remote_execution,omitempty"`
    GitHub           *GitHubImportConfig      `yaml:"github,omitempty"            json:"github,omitempty"`
    DefaultSkills    *[]string                `yaml:"default_skills,omitempty"    json:"default_skills,omitempty"`
    Verify           *VerifyConfig            `yaml:"verify,omitempty"            json:"verify,omitempty"`
    CardDefaults     *CardDefaults            `yaml:"card_defaults,omitempty"     json:"card_defaults,omitempty"`
    POC              bool                     `yaml:"poc,omitempty"               json:"poc,omitempty"`
    KnowledgeProvider string                  `yaml:"knowledge_provider,omitempty" json:"knowledge_provider,omitempty"`
    KnowledgeScope    string                  `yaml:"knowledge_scope,omitempty"    json:"knowledge_scope,omitempty"`
    Favorites        map[string]TierFavorites `yaml:"favorites,omitempty"         json:"-"`
    Templates        map[string]string        `yaml:"-"                           json:"templates,omitempty"`     // loaded from templates/ at runtime
}

// internal/board/verify.go

type VerifyConfig struct {
    Command        string   `yaml:"command,omitempty"         json:"command,omitempty"`
    TimeoutSeconds int      `yaml:"timeout_seconds,omitempty" json:"timeout_seconds,omitempty"`
    Env            []string `yaml:"env,omitempty"             json:"env,omitempty"`
}

// internal/board/card_defaults.go

type CardDefaults struct {
    Autonomous         bool     `yaml:"autonomous,omitempty"           json:"autonomous"`
    MaxCapability      bool     `yaml:"max_capability,omitempty"       json:"max_capability"`
    MobParticipants    int      `yaml:"mob_participants,omitempty"     json:"mob_participants"`
    MobPhases          []string `yaml:"mob_phases,omitempty"           json:"mob_phases,omitempty"`
    CreatePR           *bool    `yaml:"create_pr,omitempty"            json:"create_pr,omitempty"` // nil = built-in true
    AwaitCI            bool     `yaml:"await_ci,omitempty"             json:"await_ci"`
    AwaitCopilotReview bool     `yaml:"await_copilot_review,omitempty" json:"await_copilot_review"`
}
```

`ProjectConfig.EffectiveRepos()` normalises `repo` and `repos` into one
`[]Repo`: with `repos` set, empty names derive from the URL and the first
entry becomes `Primary` when none is marked; otherwise the singular `repo`
becomes `[]Repo{{URL: repo, Primary: true}}`. Validation rejects duplicate
names, empty URLs and more than one `Primary`.

`Favorites` holds per-project overrides for the agent backend's model
selector, keyed by complexity tier. Each `TierFavorites` is a bare list of
model slugs (every role) or a `{coder: [...], reviewer: [...]}` map; the
`favorites:` example under `backends.agent` in `config.yaml.example` shows
the same shape. `mergeFavorites` (`internal/api/backend_run.go`) combines the
global `backends.agent.favorites` with the project's at trigger time, project
entries winning per tier. `json:"-"`: no REST path writes it; hand-edit
`.board.yaml`. See [model selection](model-selection.md#the-decision-order).

**Immutable fields**: `id`, `project`, `created`, `source`.

**Server-managed fields**: `id`, `created`, `updated`, `assigned_agent`,
`last_heartbeat`, `claimed_via`, `claimed_at`, `claim_epoch`, `activity_log`,
`worker_status`, `review_attempts`, `token_usage`,
`usage_breakdown`, `dependencies_met`, `blocked_by`, `subtask_cost_usd`,
`subtask_cost_has_estimates`, `subtask_cost_has_unpriced`, `subtask_usage`,
`in_playbooks`, `playbook_lock`, `sentinel`.

`branch_name` is predicted by CM at create as `<lowercase-id>/<title-slug>`
(a Jira import keeps its key uppercase: `<lowercase-id>/<KEY>-<slug of the rest of the title>`)
on standalone and parent cards. No git ref is created by this generation. The
worker later supplies the actual branch through `report_push`, which
overwrites the field with the worker-reported value. Subtasks work on their
parent's branch and carry no `branch_name`; `report_push` on a subtask never
adds one (see [`create_pr` semantics](#create_pr-semantics)).

`dependencies_met`, `blocked_by`, `subtask_cost_usd`,
`subtask_cost_has_estimates`, `subtask_cost_has_unpriced`, `in_playbooks`,
`playbook_lock` and `sentinel` are computed on read and never written to
frontmatter. `blocked_by` is the subset of `depends_on` that is not `done`, in
`depends_on` order; absent when every dependency is met.

`sentinel` is `{action, label, working}`: the mark of a card Sentinel touched,
from the card's latest heal. `action` is `healing` (investigating, checking or
applying a fix, waiting for a usage limit, or rerunning), `healed`, `edited` (a
fix forwarded from another card's heal), `parked` (a failed rerun, or left for a
human), `created` (a card made from a finding) or `analysing` (an analysis of
the card's last run is in flight); `label` is the tooltip text. `working` is
present and true while Sentinel is acting on the card: a heal investigating,
checking, applying or rerunning, or an analysis in flight. A closed heal and a
failed forward leave no mark, and nothing is marked while Sentinel is off. List
and get reads carry it; a failure reading it leaves the cards unmarked.

`subtask_cost_usd` sums the `estimated_cost_usd` of direct subtasks
(single-card GET only; omitted when zero) and `subtask_cost_has_estimates`
reports whether any of those costs include rate-table-estimated buckets.
`subtask_cost_has_unpriced` reports whether any direct subtask holds an
`unpriced` bucket with tokens: usage with no price, which `subtask_cost_usd`
leaves out. Both flags are omitted when false.
`in_playbooks` lists the playbooks holding a card entry for the card (GET and
list); omitted when empty and best-effort, so a playbook-store failure leaves
it empty rather than failing the read.
`park_resets_at` - read from this instance's ops.db, never written to
frontmatter or merged across a shared board; the RFC 3339 time the
subscription usage limit that parked the run resets, set only while
`worker_status` is `parked` (GET and list) and cleared when the card is queued
again or parks without one; a row recorded before the card was created
belongs to an earlier card with the same ID and is not shown.
`playbook_lock` - computed on read, never persisted; `{id, title,
run_status}` of the runnable playbook that owns the card's `autonomous`,
`create_pr`, `await_ci`, `merge_pr`, `base_branch`; `run_status` set only
while that run is `running` or `waiting`.

**Agent-managed field** `phase`: the orchestrator's position within a run, one
of `plan`, `execute`, `judge`, `document`, `review`, `integrate`, `pr_gates`,
`done`; orthogonal to `state`. `judge` is a legacy name: older worker images
still write it, and no current agent runs anything in it. `pr_gates` waits on
the PR's CI and Copilot review when `await_ci` / `await_copilot_review` are
set. Enum validated; the empty string clears it. Settable via `update_card`
and REST `PATCH`. Any move out of `done` clears it and `pr_url`, so a reopened
card's next run starts fresh and never gates the finished run's PR (the
activity log keeps that PR's link); every other state change keeps both, which
is how the agent resumes a relaunched failed, parked or stalled card.

**Section upsert**: the MCP `update_card` tool accepts
`upsert_section_heading` plus `upsert_section_content` (both or neither).
They replace-or-append one `## <heading>` block without resending the body: a
flush-left, case-sensitive `## <heading>` line is replaced in place, else the
section is appended. Resubmitting identical content leaves the body unchanged
but still advances `updated` and commits. Mutually exclusive with `body`
(`ErrInvalidSectionPatch`); the heading is one non-empty line with no leading
`#`; the result is checked against the 512 KB `maxBodyLen`. MCP-only,
mirrored by `service.PatchCardInput.UpsertSection`.

**Human-only fields** (REST callers whose `X-Agent-ID` starts with `human:`;
others get 403 `HUMAN_ONLY_FIELD`): `vetted`, `assignee`, `autonomous`,
`create_pr`, `await_ci`, `await_copilot_review`, `merge_pr`, `base_branch`,
the model pins (`model_orchestrator`, `model_coder`, `model_reviewer`),
`max_capability`, the mob fields, and `verify`. Where each is exposed:

| Field                              | POST | PATCH | MCP `update_card` |
| ---------------------------------- | ---- | ----- | ----------------- |
| `vetted`                           | yes  | yes   | no                |
| `assignee`                         | yes  | yes   | no                |
| `autonomous`                       | yes  | yes   | yes (any agent)   |
| `create_pr`                        | yes  | yes   | no                |
| `await_ci`, `await_copilot_review` | yes  | yes   | no                |
| `merge_pr`                         | yes  | yes   | no                |
| `base_branch`                      | yes  | yes   | no                |
| model pins                         | yes  | yes   | no                |
| `max_capability`                   | yes  | yes   | no                |
| mob fields                         | yes  | yes   | no                |
| `verify`                           | yes  | yes   | no                |

`PATCH` leaves `nil` fields unchanged. `autonomous`, `create_pr`, `await_ci`,
`await_copilot_review`, `merge_pr`, `max_capability` and `mob_participants`
are nullable on POST: absent falls back to the project's
[`card_defaults`](#card_defaults-optional-carddefaults) (see
[`create_pr`](#create_pr-semantics) for the full resolution order), and an
explicit value from an agent, including `false` or `0`, is rejected.
`merge_pr` has no `card_defaults` entry, so absent on POST always means off,
not a project default.

### `max_capability` (optional, bool)

Tells the agent backend to ignore cost when auto-selecting models: the most
capable candidate in the card's tier wins and favorites are bypassed. Copied
into the trigger payload (`TriggerPayload.MaxCapability`) in
`internal/api/backend_launch.go`; the selection behaviour lives in the agent
repository. In the UI the "Maximum capability" checkbox appears only while
automatic model selection is on, and re-enabling automatic selection clears
pins but not this flag. See
[model selection](model-selection.md#the-decision-order).

### `autonomous` (optional, bool)

When `true` the card runs the autonomous lifecycle: `start_workflow` routes
to `run-autonomous`, human approval gates are bypassed, and the backend
forces `interactive` off. Two write paths:

- **MCP `update_card`** exposes `autonomous` (`*bool`) to any MCP-connected
  agent, so an agent harness can mark cards suitable for autonomous runs
  before any of them execute. `nil` leaves the value unchanged.
- **REST** keeps it human-only.

`promote_to_autonomous` (MCP, `agent_id` must start with `human:`) and
`POST .../cards/{id}/promote` flip an already running HITL card: idempotent,
409 on a terminal card, and the agent backend's `/promote` webhook calls this
endpoint first, fail-closed. Setting the flag via `update_card` only writes
it. See [agent workflow](agent-workflow.md) and
[running cards](running-cards.md).

### Mob fields (optional)

| Field              | Values                                 | Default |
| ------------------ | -------------------------------------- | ------- |
| `mob_participants` | 0 (off) or 2..`mob.max_participants`   | 0       |
| `mob_phases`       | duplicate-free subset of `plan`, `review`, `execute` | `[]` |
| `mob_guests`       | names from the `mob.guests` registry; requires `mob_participants >= 2` | `[]` |

With `mob_participants >= 2` an agent-backend run convenes that many internal
discussion seats in each listed phase; guests add operator-registered external
participants. Sticky: there is no per-trigger override. `execute` is accepted
at write time even while `mob.execute_checkpoints_enabled` is off; that gate
applies at trigger. PATCH validates the resulting card, so adding a guest is
checked against the stored participant count. Values are re-clamped against
the current config at trigger, and the trigger clamp is authoritative. See
[remote execution](remote-execution.md#mob-sessions).

### `verify` (optional, `*VerifyConfig`)

An operator-declared verify gate, set on the project (`ProjectConfig.Verify`)
and optionally overridden per card. At trigger time CM resolves field by
field, card over project: `command` when non-empty, `timeout_seconds` when
`> 0`, `env` when non-nil.

`command` is one shell line run via `bash -c`; `timeout_seconds` bounds the
run (`0` = agent default) and applies to detected commands too; `env` lists
container environment variable names (never values) passed to the verify
subprocess and the model's bash tool. Values appear unredacted in transcripts
sent to the LLM provider, so never name a variable whose value embeds a
credential.

Both write paths validate (422 `VALIDATION_ERROR`) and normalise a zero-value
config to nil. Limits (`internal/service/verify.go`): `command` at most 1024
bytes, single line, no NUL; `timeout_seconds` in `0..7200`; `env` at most 16
names matching `[A-Z_][A-Z0-9_]*`, rejecting the prefixes `CM_`, `CMX_`,
`LLM_`, `GITHUB_` and the suffixes `_TOKEN`, `_KEY`, `_SECRET`, `_PASSWORD`.

### `assignee` (optional, string)

A bare username (`alice`, not `human:alice`) naming the responsible human.
Informational only: independent of `assigned_agent`, never read by claim,
release, stall or terminal transitions, never a permission boundary. Absent
from the MCP `create_card` / `update_card` tools (agents see it read-only on
`get_card`). Normalised (`TrimSpace` + lowercase) at the API boundary, capped
at 64 characters.

Validation forks on `auth.mode`:

- **`multi`:** a changed value must match a known, non-disabled username
  (case-insensitive) or be empty, else 422 `VALIDATION_ERROR`. An unchanged
  value always passes, so a user later removed from the roster, or a value
  hand-edited into the file, round-trips on unrelated edits.
- **`none`:** any change is rejected with 422 ("assignee requires multi-user
  mode"); an unchanged value round-trips.

Changing it (including clearing) appends an `assigned` activity entry
("Assigned to <user>" or "Unassigned (was <user>)") attributed to the acting
identity (empty normalises to `system`). `PATCH` on a card claimed by another
agent is 403 `AGENT_MISMATCH` regardless of fields.

The self-containment lint on MCP `create_card` / `update_card` appends a
`self_containment_warning` activity entry when the title or body matches a
local-path or foreign-repo signal; best-effort. See
[agent workflow](agent-workflow.md).

## Reserved labels

| Label    | Effect                                                                                                                                                                                                                                     |
| -------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `simple` | Autonomous fast path. With this label and no subtasks, `run-autonomous` skips planning, subtask creation, review and documentation, works directly and moves to `done`. Claims, heartbeats, tests and release still apply. Local `run-autonomous` skill only: the agent backend does not take this path (the label skips its debug gate only when the title also starts with a mechanical verb). Classified in `classifyComplexity()` (`internal/mcp/prompts.go`). |

## Card body templates

Templates live at `<project>/templates/<type>.md`; the filename without
`.md` must equal the card type. Plain markdown, no frontmatter. `LoadTemplates`
reads every `.md` file at startup and on project reload into
`ProjectConfig.Templates`, returned to agents via `get_task_context` and to
the UI as part of the project config.

In the create-card panel a template loads into the body when the type
changes and the body is not dirty; a dirty body asks for confirmation before
a template replaces it, and is left alone when the new type has no template.
Accepting a template clears the dirty flag.

## Mockup blocks

A card body may carry a mockup: a fenced code block whose info string is
`mockup`, holding a complete HTML document. The blueprint architect writes one
under a `## Mockup` section on every card of a slice whose cards build or
change a screen of the approved mockup, that slice's other cards included.

The self-containment lint skips a mockup block's content, so sample paths a
mockup shows raise no warning. The grammar is shared with the architect's
contract check and the agent's card classifier:

- The opening line is three or more backticks at column 0, then `mockup`, then
  optional spaces or tabs.
- The closing line is only backticks, at least as many as the opening, plus
  optional spaces or tabs.
- An unclosed block runs to the end of the body.
- Tilde fences, indented fences and other info strings are not mockup blocks.

Only the card panel and the blueprint's Cards sheet show every fenced block
whose language is `mockup` (any CommonMark fence) as a Show mockup button that
runs it in a sealed frame; chat and the editor's preview show its source.

## Playbooks

A playbook is a cross-project ordered list of steps: card references, manual
gate steps, or both. Playbooks are global team artifacts stored one file per
playbook at `<boards.dir>/playbooks/<id>.yaml`, at the top level of the boards
repo. Order is array order. A playbook is coordination state until a human
makes it runnable (web UI or `run_playbook`); then its cards carry forced execution settings and a run
can be started (see [playbooks](playbooks.md#running-a-playbook)).

Each boards repo has its own `playbooks/` directory. IDs are unique across
repos (a create checks every repo before choosing a suffix), `boards_repo` on
create picks the repo, and every summary and detail carries `boards_repo`.

```yaml
id: alpha-rollout            # server-generated slug, immutable
title: Alpha feature rollout
description: optional free text shown on the detail page
created_by: human:alice      # informational attribution
created_at: 2026-08-20T09:00:00Z
updated_at: 2026-08-20T10:30:00Z
next_entry_id: 4             # persisted counter; entry IDs are never reused
next_followup_id: 3          # persisted counter; absent until a follow-up is added
source:                      # optional; set by the Jira import, immutable
  system: jira
  external_id: PROJ-1
  external_url: https://acme.atlassian.net/browse/PROJ-1
runnable: true               # human-set; forces and locks five card settings
base_branch: main            # optional; source of playbook/<id> on first run
run:                         # present once a run has started; see playbooks.md
  status: waiting
  entry: e3
  reason: awaiting check-off
entries:
  - id: e1
    type: card
    project: project-alpha
    card: ALPHA-101
    note: "merge this one first"
  - id: e2
    type: manual
    text: "Rebuild worker image and redeploy"
    done: true
    done_by: human:alice
    done_at: 2026-08-20T10:30:00Z
  - id: e3
    type: card
    project: project-beta
    card: BETA-042
followups:                   # optional; checks a person makes after the run
  - id: f1
    text: "Check the dashboard"
    done: true
    done_by: human:alice
    done_at: 2026-08-21T08:00:00Z
  - id: f2
    text: "Confirm the beta rollout"
    cards:
      - project: project-beta
        card: BETA-042
```

### Rules

- **ID**: kebab-case slug derived from `title` at creation
  (`^[a-z0-9][a-z0-9-]*$`). Immutable: a title edit never renames the file.
  Collisions get a numeric suffix (`alpha-rollout-2`, ...) under the service
  write lock, so creation never surfaces a collision.
- **`source`** is the external origin of an imported playbook (a Jira epic), set
  at create by the importer only and never changed. A three-way merge keeps it
  from whichever side still has it. REST `POST /api/playbooks` and MCP
  `create_playbook` cannot set it; `update_playbook` preserves it.
- **Entry IDs** are `e<N>` from the persisted `next_entry_id`; stable under
  reorder, never reused after deletion.
- **Card entries** (`type: card`) require `project` and `card` naming an
  existing card at add time. Duplicate `{project, card}` pairs in one
  playbook are 409 `PLAYBOOK_ENTRY_EXISTS`. Status is never stored; it is
  resolved live at read time. A deleted card or project leaves the entry as a
  broken reference (`missing: true`) that counts as incomplete.
- **Manual entries** (`type: manual`) require `text`, plus `done` / `done_by`
  / `done_at`. Checking `done` stamps `done_by` and `done_at` from the caller
  and the server clock; unchecking clears both; a re-check restamps.
  Unchecking is refused while the playbook's run is `running` or `waiting`
  (409 `PLAYBOOK_UNCHECK_DURING_RUN`).
- **Follow-ups** are checks a person makes after the run. IDs are `f<N>` from
  the persisted `next_followup_id` (a playbook without it starts at `f1`),
  never reused. `text` is required and not blank; every `cards` ref needs both
  `project` and `card` and is a label only (no existence check). The runner,
  run status and progress never read them, so writes are accepted during an
  active run. Create is all-or-nothing, and the detail always returns
  `followups` and each `cards` as lists, never null.
- **`note`** is optional on both types and is a human-only channel: writable
  from the UI and MCP, excluded from agent-facing context.
- **Progress is derived**: a card entry is complete when its card is
  terminal (`done` or `not_planned`), a manual entry when `done`. Broken
  references count in the total, never in complete.
- **Empty `entries` is valid.**
- **Parsing is lenient**: unknown YAML fields are ignored, and a file that
  fails to parse or validate is skipped with a warning at load or reload. The
  store loads only non-dotfile `*.yaml` files.
- **Reserved name**: `playbooks` is a reserved top-level directory;
  `CreateProject` rejects it (case-insensitive). A project literally named
  `playbooks` in any repo disables the subsystem at startup (see
  [architecture](architecture.md#file-layout)).

### Go type definitions

```go
// internal/board/playbook.go

type Playbook struct {
    ID          string          `yaml:"id"                    json:"id"`
    Title       string          `yaml:"title"                 json:"title"`
    Description string          `yaml:"description,omitempty" json:"description,omitempty"`
    CreatedBy   string          `yaml:"created_by,omitempty"  json:"created_by,omitempty"`
    Created     time.Time       `yaml:"created_at"            json:"created_at"`
    Updated     time.Time       `yaml:"updated_at"            json:"updated_at"`
    NextEntryID int             `yaml:"next_entry_id"         json:"next_entry_id"`
    Entries     []PlaybookEntry `yaml:"entries"               json:"entries"`
    NextFollowupID int                `yaml:"next_followup_id,omitempty" json:"-"`
    Followups      []PlaybookFollowup `yaml:"followups,omitempty"        json:"followups"`
    Runnable    bool            `yaml:"runnable,omitempty"    json:"runnable"`
    BaseBranch  string          `yaml:"base_branch,omitempty" json:"base_branch,omitempty"`
    Run         *PlaybookRun    `yaml:"run,omitempty"         json:"run,omitempty"`
    Source      *Source         `yaml:"source,omitempty"      json:"source,omitempty"`
}

type PlaybookEntry struct {
    ID      string     `yaml:"id"                json:"id"`
    Type    string     `yaml:"type"              json:"type"`
    Project string     `yaml:"project,omitempty" json:"project,omitempty"`
    Card    string     `yaml:"card,omitempty"    json:"card,omitempty"`
    Text    string     `yaml:"text,omitempty"    json:"text,omitempty"`
    Done    bool       `yaml:"done,omitempty"    json:"done,omitempty"`
    DoneBy  string     `yaml:"done_by,omitempty" json:"done_by,omitempty"`
    DoneAt  *time.Time `yaml:"done_at,omitempty" json:"done_at,omitempty"`
    Note    string     `yaml:"note,omitempty"    json:"note,omitempty"`
}

type PlaybookFollowup struct {
    ID     string            `yaml:"id"                json:"id"`
    Text   string            `yaml:"text"              json:"text"`
    Cards  []PlaybookCardRef `yaml:"cards,omitempty"   json:"cards"`
    Done   bool              `yaml:"done,omitempty"    json:"done"`
    DoneBy string            `yaml:"done_by,omitempty" json:"done_by,omitempty"`
    DoneAt *time.Time        `yaml:"done_at,omitempty" json:"done_at,omitempty"`
}

type PlaybookCardRef struct {
    Project string `yaml:"project" json:"project"`
    Card    string `yaml:"card"    json:"card"`
}

type PlaybookRun struct {
    Status    string     `yaml:"status"               json:"status"`
    Instance  string     `yaml:"instance,omitempty"   json:"instance,omitempty"`
    StartedBy string     `yaml:"started_by,omitempty" json:"started_by,omitempty"`
    StartedAt time.Time  `yaml:"started_at"           json:"started_at"`
    UpdatedAt time.Time  `yaml:"updated_at"           json:"updated_at"`
    Entry     string     `yaml:"entry,omitempty"      json:"entry,omitempty"`
    Reason    string     `yaml:"reason,omitempty"     json:"reason,omitempty"`
    EndedAt   *time.Time `yaml:"ended_at,omitempty"   json:"ended_at,omitempty"`
}
```

`Type` is `card` or `manual`. The service layer exposes a resolved view
(`PlaybookDetail` / `PlaybookEntryDetail` in `internal/service/playbooks.go`)
that joins card entries against the live card store; see the
[API reference](api-reference.md) for the JSON shape.

`Runnable` is human-set (web UI or the `run_playbook` MCP tool) and forces five card settings (see
[playbooks](playbooks.md#make-runnable)). `BaseBranch` is the branch
`playbook/<id>` is cut from on the first run; empty means the repository
default. `Run` is present once a run has started; `Status` is `running`,
`waiting`, `stopped` or `completed`, `Instance` is the owning instance (empty on
a private board), `Entry` is the current entry (empty once completed, and while the run
is held on an unvetted card), and `Reason` explains a `waiting` or `stopped`
status.

## Project board config format

```yaml
# boards/project-alpha/.board.yaml
name: project-alpha
display_name: "Project Alpha" # optional, shown in the UI
prefix: ALPHA
next_id: 1
repo: https://github.com/org/project-alpha.git
states: [todo, in_progress, blocked, review, done, stalled, not_planned]
types: [task, bug, feature] # "subtask" is built in; do not add it
priorities: [low, medium, high, critical]
transitions:
  todo: [in_progress, not_planned]
  in_progress: [blocked, review, todo]
  blocked: [in_progress, todo]
  review: [done, in_progress]
  done: [todo]
  stalled: [todo, in_progress]
  not_planned: [todo]
# default_skills: [go-development, documentation]  # optional
```

`stalled` and `not_planned` must be present in `states` and `transitions`.
Any other state may be absent from `transitions`, which makes it terminal
(omit `done` for a truly final state; `done: [todo]` allows reopening). The
server injects `-> stalled` for every state. See [boards](boards.md) for
creating a board and templates.

**State names are part of the contract.** Besides the validator's
`stalled` / `not_planned` requirement, `todo`, `in_progress`, `review` and
`done` are hardcoded in MCP tools and service behaviour (`claim_card`
auto-transitions `todo -> in_progress`; `complete_task` moves subtasks to
`done` and parents to `review`; parent auto-transitions key off `todo` and
`in_progress`; dashboard metrics filter on `done`, `stalled`, `not_planned`).
Add states freely; do not rename the built-in six. See
[boards](boards.md#built-in-states) for each state's role.

Top-level `.board.yaml` fields (full reference in
[boards](boards.md#boardyaml-reference)):

| Field               | Meaning                                                                          |
| ------------------- | -------------------------------------------------------------------------------- |
| `name`              | Project slug; directory name and API key.                                        |
| `display_name`      | Optional UI label.                                                               |
| `prefix`            | Card ID prefix (`ALPHA` -> `ALPHA-001`).                                         |
| `next_id`           | Server-managed ID counter.                                                       |
| `repo`              | Code repository URL (single-repo form).                                          |
| `repos`             | Reserved list of `{name, url, primary}`. Read only for worker-credential matching, the chat repo fallback when `repo` is empty and the card self-containment lint; runs, branch listing, the runnable check and compare links use `repo`. |
| `github_credential` | Credential-pool entry name (multi mode); see below.                              |
| `states`            | Workflow states; must include `stalled` and `not_planned`.                       |
| `types`             | Card types; `subtask` is built in.                                               |
| `priorities`        | Priority values.                                                                 |
| `transitions`       | State -> allowed target states; `stalled` is injected for every state.           |
| `remote_execution`  | `worker_image` / `chat_worker_image` overrides; see below.                       |
| `github`            | Issue import config; see below.                                                  |
| `default_skills`    | Project task-skill fallback; see below.                                          |
| `verify`            | Project verify gate; see the card-level `verify` field.                          |
| `card_defaults`     | Create-time defaults for the card automation fields; see below.                  |
| `poc`               | Proof-of-concept flag; see below.                                                |
| `knowledge_provider` | Name of a `knowledge.providers` entry; see below.                               |
| `knowledge_scope`   | The product's name at that provider; see below.                                  |
| `favorites`         | Per-tier model preferences, hand-edited only; see the `Favorites` note.          |

### `default_skills` (optional, `*[]string`)

Project-wide fallback when a card has no `skills`; same three-state
semantics. A card's explicit `skills` (including `[]`) overrides it.

### `github_credential` (optional, `string`)

Name of an instance credential-pool entry used for the project's GitHub
operations: issue import, branch listing and the git token minted for a run's
worker. Boards-repo git always uses the instance credential. A reference
only; the token lives in the pool and is resolved server-side through
`TokenProviderFor`.
Empty means the instance-wide `github.*` credential, the only option in
`auth.mode: none` and the default for unbound projects in `multi`. Admin-only
to set. In `multi` an unknown name is 422 `VALIDATION_ERROR`; in `none` a
non-empty binding is rejected with 422 rather than silently falling back.

### `remote_execution` (optional, `*RemoteExecutionConfig`)

Whether cards may run remotely is instance-global (a configured task
backend), never per-project. `worker_image` feeds the task backend's card
runs only and `chat_worker_image` the chat backend only; neither falls back
to the other, since the two images bake different entrypoints. Empty means
that backend's own `base_image`. Both are validated against
`^[a-zA-Z0-9][a-zA-Z0-9._:/@-]*$` with a 512-byte cap after trimming (422
`VALIDATION_ERROR` naming the field). On `PUT /api/projects/{project}` each
is merged by pointer: omitted preserves, empty string clears. See
[remote execution](remote-execution.md#worker-image-split).

### `github` (optional, `*GitHubImportConfig`)

Enables the per-project issue import loop when `import_issues` is true;
`owner` / `repo` name the source, `card_type`, `default_priority` and
`labels` shape the created cards. See
[GitHub issue import](github-issue-import.md).

### `card_defaults` (optional, `*CardDefaults`)

What a new top-level card starts with for the human-set automation fields:
`autonomous`, `max_capability`, `mob_participants` + `mob_phases`,
`create_pr`, `await_ci`, `await_copilot_review`. Absent means the built-ins
(everything off, `create_pr` on). Inside a present block every field is
explicit except `create_pr`, whose absence still means `true` - only an
explicit `false` is persisted, so a hand-written block cannot switch pull
requests off by omission. `mob_guests` and `merge_pr` are never project
defaults.

Applied by the service at card create for every field the caller left unset:
the web form pre-fills from it and sends explicit values; MCP `create_card`
and the GitHub issue importer never set these fields and therefore inherit
them. Subtasks (cards with a `parent`) never inherit - they start with
everything off. An explicit value on create, including `false` or `0`,
always wins; seats and phases resolve as one unit (an explicit
`mob_participants` carries the caller's `mob_phases`, possibly none).

`PUT /api/projects/{project}` replaces the whole block (omitted preserves) and
normalizes built-in values away; `mob_participants` / `mob_phases` are checked
against the server's mob bounds (422 `VALIDATION_ERROR`). Edited in Project
Settings under "Card defaults".

### `poc` (optional, `bool`)

Marks a proof-of-concept project. Absent means `false`, the full production
workflow. Set only by a human, through `PUT /api/projects/{project}` (Project
Settings, Execution tab); MCP `update_project` preserves it. On a shared
boards repo the three-way merge keeps a change made on one side only, so a
remote `next_id` bump neither drops a local switch-on nor brings back a flag
switched off locally.

### `knowledge_provider` / `knowledge_scope` (optional, `string`)

`knowledge_provider` names an entry of the server's `knowledge.providers`;
`knowledge_scope` is a name only that provider understands. Absent means the
project has no product knowledge. Set only by a human; the service validates on
save: a provider needs a non-empty scope of at most 200 characters (both are
trimmed, and an empty string clears). MCP `update_project` preserves both. On a
shared boards repo the three-way merge keeps a change made on one side only.
The fields are set through `PUT /api/projects/{project}` (the Project Settings
Source tab sends it), which rejects a provider name the server does not
configure. A project that names a provider the server does not configure (a
hand edit, or a provider removed from the config) is not a load error: its
knowledge tools answer with empty `items` and a `reason`, and CM logs a warning
on each call when the project also has a scope (with no providers configured
at all, the tools are not registered). What the tools return and what a
provider implements are in [knowledge providers](knowledge.md).

### `verify` (optional) and `favorites` (optional)

Described under the card-level [`verify`](#verify-optional-verifyconfig)
field and the `Favorites` note above.

### `boards_repo` (API responses only)

Never in the file: the boards repository the project lives in, stamped on
read by the composite store (the first configured repo on a single-repo
instance).

## Server-side field-length limits

Enforced in the service layer; violations are 422 `VALIDATION_ERROR` with
`field` set. Constants live in `internal/service/service.go`.

| Field                     | Limit      | Constant                                                   |
| ------------------------- | ---------- | ---------------------------------------------------------- |
| `title`                   | 500 chars  | `maxTitleLen`                                              |
| `body`                    | 512 KB     | `maxBodyLen`; applies to the result of a section upsert too |
| individual label          | 100 chars  | `maxLabelLen`                                              |
| `labels` length           | 50 entries | `maxLabels`                                                |
| `depends_on` length       | 50 entries | `maxDependsOn`                                             |
| `agent_id` / `X-Agent-ID` | 256 chars  | `maxAgentIDLen`                                            |
| `assignee`                | 64 chars   | `maxAssigneeLen`                                           |
| `activity_log[].message`  | 2000 chars | `maxLogMessage`                                            |
| `activity_log[].action`   | 200 chars  | `maxLogAction`                                             |

Activity entries past the per-card cap of 50 (`MaxActivityLogEntries`) are
dropped oldest-first on append, not rejected.

## `worker_status` enum

`Card.WorkerStatus` tracks the worker independently of the workflow state.
Valid values (`validWorkerStatuses` in `internal/board/validation.go`):

| Value        | Set by                  | Meaning                                                                   |
| ------------ | ----------------------- | ------------------------------------------------------------------------- |
| `""`         | service layer / human   | No worker attached. Default on new cards; a `completed` callback clears the stored value back to it, and a state change into `todo` or `in_progress` clears a leftover `failed` or `killed` so a rerun does not carry the previous run's failure. |
| `queued`     | run trigger             | A run was requested; the container has not started.                       |
| `running`    | backend status callback | The worker is executing.                                                  |
| `failed`     | backend status callback | The worker exited with an error, the trigger webhook failed, or the reconcile sweep found no container for it. |
| `killed`     | stop / stop-all         | The worker was stopped by a server-initiated stop.                        |
| `completed`  | backend status callback | The worker finished.                                                      |
| `parked`     | MCP `report_parked`     | The run parked the card for a human (review or PR gates, or a subscription usage limit); reason in the activity log. |

The backend reports through `POST /api/agent/status`, whose accepted subset
(`validWorkerCallbackStatuses`) is `running`, `failed`, `completed`; it
cannot set `queued`, `killed` or `parked`. An invalid value is 422
`VALIDATION_ERROR`. `parked` is set by the claiming agent right before its
container exits; the `completed` callback that follows preserves it while
clearing the claim, and the next trigger's `queued` replaces it.
A `running` or `failed` report never replaces `killed` (a `failed` on a
terminal card still normalizes to `completed`). A new launch (`queued`)
replaces it, and a `completed` report or a state change into `todo` or
`in_progress` clears it.

## `depends_on` cycle detection

`PatchCard` rejects a change that would introduce a cycle.
After applying the requested `depends_on`, `detectDependencyCycle` walks the
graph from the card and reports any back-edge as a `ValidationError` wrapping
`ErrDependenciesNotMet` with `field: "depends_on"` and a message of the form
`circular dependency detected: ALPHA-001 and ALPHA-007 depend on each other`.
The check runs under `writeMu`.

`depends_on` is settable on `PATCH`, `create_card` and `update_card`. On
`PATCH` and `update_card`, omitting it leaves the list
unchanged and `[]` clears it, the same nil/empty convention as `labels`.
The cycle check runs against the resulting card, so an existing cycle is
caught even when a patch touches other fields. The existence check covers only
the ids the change adds: an id already on the card passes even after its card
is deleted, so the dependent stays editable.

## `create_pr` semantics

Standalone and parent cards get a predicted feature branch: `branch_name` is
generated at create as `<lowercase-id>/<title-slug>` (a Jira import keeps its
key uppercase: `<lowercase-id>/<KEY>-<slug of the rest of the title>`). The
executor never receives it: the worker derives its own branch from the card id
and pushes `cm/<lowercase-card-id>`, or `cm/<lowercase-card-id>-<KEY>` for a
Jira-imported card, key uppercase (e.g. `cm/api-012-PROJ-123`). The first
`report_push` records the reported branch onto the card, so the stored value
reflects the branch that actually exists; before that first push it is a
prediction. Subtasks work on their parent's
branch and get no `branch_name`; `report_push` on a subtask never adds one.
`create_pr` decides only whether the run opens a pull request after pushing.
When absent
on create it falls back to the project's `card_defaults`, whose built-in is
`true` for standalone and parent cards; subtasks always get `false` (the PR
decision belongs to the parent). An explicit
`create_pr: false` pushes without a PR. Run and promote triggers never modify
the stored value, and `report_push` rejects `main` / `master` before writing
anything.

## PR gates (`await_ci`, `await_copilot_review`, `merge_pr`)

`await_ci` and `await_copilot_review` are human-only booleans, defaulted at
create from the project's `card_defaults` (off unless the project says
otherwise), that matter only when the run opens a PR. They gate the agent's
`review -> done` transition inside the `pr_gates` phase: `await_ci` keeps the
card in `review` until the PR's checks pass, and `await_copilot_review` has
the agent request a Copilot review and address valid findings first. The
flags have no server-side coupling to `create_pr`. Round limits, parking and
unavailability handling are agent behaviour, described in
[running cards](running-cards.md).

`merge_pr` is a human-only boolean with no project default. With `await_ci`
on a card that opened a PR, the agent merges the PR into its base branch
with a merge commit once the CI gate passes (a repo with no checks passes
the gate after the grace window and is merged too), then completes the
card. A refused merge (branch protection, required reviews, conflicts)
parks the card in `review` with the refusal text on the card. The flag has
no server-side coupling to `create_pr` or `await_ci`.

## `chat_sessions` SQLite schema

Chat state lives in the operational store `ops.db`, separate from the boards
repo and `images.db`; the same file holds the other tables (tables: see
`configuration.md`). `ensureSchema` in `internal/opstore/sqlite/schema.go` runs
`CREATE TABLE IF NOT EXISTS` for every table; there is no migration ledger. A
column added to an existing table is grown by `addColumnIfMissing`, without a
schema version bump when it has a default that older binaries never name, so a
rolled-back binary still opens the database; an `ops.db` newer than the binary
is refused. `chat_messages` carries `kind TEXT
NOT NULL DEFAULT ''` (`divider` for the clear-context row, `prompt` for an
architect question or gate whose content is a `{text, prompt}` JSON envelope,
`marker` for an architect stage divider, sheet reference or reviewer verdict
whose content is a `{text, marker}` JSON envelope, `round_chat` for a user
message about an open question round whose content is plain text, `round_reply`
for a user message that answers a round whose content is its readable summary,
`command` for a session command such as `cap 4` that the panel never renders,
`handoff` for a system row in a chat whose content is a `{title, need, projects}`
JSON object stored whole, `handoff_need` for the user row that carries a
handed-over need into a blueprint as plain text, at most one per blueprint)
and a unique index on `(session_id, seq)`.

**`chat_sessions`:**

| Column                      | Type    | Default | Meaning                                                        |
| --------------------------- | ------- | ------- | -------------------------------------------------------------- |
| `id`                        | TEXT PK | -       | ULID-shaped session identifier.                                |
| `title`                     | TEXT    | -       | Session name (auto-filled from the first user message).        |
| `project`                   | TEXT    | -       | Associated project; empty for cross-project sessions.          |
| `status`                    | TEXT    | -       | `cold`, `active`, `warm-idle` or `ending`; indexed.            |
| `created_at`                | INTEGER | -       | Unix epoch of creation.                                        |
| `last_active`               | INTEGER | -       | Unix epoch of last activity; indexed for range queries.        |
| `created_by`                | TEXT    | -       | Agent ID of the creator (owner in multi mode).                 |
| `container_id`              | TEXT    | NULL    | Worker container ID; cleared when the session goes cold.       |
| `workspace`                 | TEXT    | NULL    | JSON-encoded workspace directory list.                         |
| `model`                     | TEXT    | `''`    | Orchestrator model ID.                                         |
| `context_tokens`            | INTEGER | `0`     | Last context-window token count; a closing subscription frame or a usage frame with no tokens leaves it. |
| `context_tokens_updated_at` | INTEGER | NULL    | Unix epoch of the last context-token update.                   |
| `rehydration_active`        | INTEGER | `0`     | Boolean flag for the rehydration phase.                        |
| `rehydration_started_at`    | INTEGER | NULL    | Unix epoch when rehydration started.                           |
| `prompt_tokens`             | INTEGER | `0`     | Cumulative input tokens.                                       |
| `completion_tokens`         | INTEGER | `0`     | Cumulative output tokens.                                      |
| `cache_read_tokens`         | INTEGER | `0`     | Cumulative cache-read tokens.                                  |
| `cache_creation_tokens`     | INTEGER | `0`     | Cumulative cache-creation tokens.                              |
| `estimated_cost_usd`        | REAL    | `0`     | Running USD total, accumulated via `IncrementSessionCost`; includes `subscription_cost_usd`. |
| `subscription_cost_usd`     | REAL    | `0`     | The part of `estimated_cost_usd` that is API-equivalent cost of Claude Code subscription usage (see [Claude Code cost](remote-execution.md#cost)); not billed spend. |
| `kind`                      | TEXT    | `chat`  | `chat` or `architect` (blueprint); selects the backend.        |
| `mode`                      | TEXT    | `''`    | Architect session mode; empty for chat sessions.               |
| `cost_cap_usd`              | REAL    | `0`     | Architect session cost cap in USD; `0` for chat sessions.      |
| `plain_language`            | INTEGER | `0`     | `1` for an architect session created in plain language; never changed after creation. |
| `unattended`                | INTEGER | `0`     | `1` for an architect session created Unattended; never changed after creation. |
| `origin_chat`               | TEXT    | `''`    | The chat a blueprint was started from; empty otherwise. Never changed after creation. |
| `origin_seq`                | INTEGER | `0`     | The `handoff` row in `origin_chat` the blueprint was started from; `0` otherwise. |
| `pinned`                    | INTEGER | `0`     | `1` keeps the session in its sidebar section. |
| `spent_usd`                 | REAL    | `NULL`  | The architect's recorded spend for a blueprint; `NULL` until CM first reads the blueprint view. |
| `llm_channel`               | TEXT    | `endpoint` | The LLM channel mode the session starts in, `endpoint` or `claude_code`: the current mode at creation and at every cold open, kept until the session goes cold. |
| `waiting_kind`              | TEXT    | `''`    | A blueprint's open prompt kind while the architect waits on the operator (`other` without one); empty otherwise. |
| `waiting_since`             | INTEGER | NULL    | Unix epoch when that wait began; NULL while `waiting_kind` is empty. |
| `has_unpriced`              | INTEGER | `0`     | `1` once a metered usage frame with tokens had no gateway cost and no price: the session's cost (`estimated_cost_usd`, `spent_usd` for a blueprint) leaves that usage out. Never cleared. |

A partial unique index on `(origin_chat, origin_seq) WHERE origin_chat != ''`
allows one blueprint per hand-off; deleting the blueprint frees the hand-off.

**`chat_cost_archive`:** `DeleteSession` copies the cost columns here before
removing the session row; transcript and title are not kept. `AggregateCost`
unions both tables so deleted sessions still count in the 30-day dashboard
rollup. Each session counts once at one cost: a chat's `estimated_cost_usd`, a
blueprint's `spent_usd` (0 until recorded). Rows are retained indefinitely; there is no purge.

| Column                  | Type    | Default | Meaning                                    |
| ----------------------- | ------- | ------- | ------------------------------------------ |
| `id`                    | TEXT PK | -       | The deleted session's ID.                  |
| `project`               | TEXT    | -       | Project at deletion time.                  |
| `model`                 | TEXT    | `''`    | Model ID at deletion time.                 |
| `last_active`           | INTEGER | -       | Unix epoch of last activity; indexed.      |
| `prompt_tokens`         | INTEGER | `0`     | Cumulative input tokens.                   |
| `completion_tokens`     | INTEGER | `0`     | Cumulative output tokens.                  |
| `cache_read_tokens`     | INTEGER | `0`     | Cumulative cache-read tokens.              |
| `cache_creation_tokens` | INTEGER | `0`     | Cumulative cache-creation tokens.          |
| `estimated_cost_usd`    | REAL    | `0`     | The session's cost at delete time (a blueprint's `spent_usd`, else the estimate); rows archived earlier keep the estimate. |
| `subscription_cost_usd` | REAL    | `0`     | The part of `estimated_cost_usd` that is API-equivalent subscription cost, capped at the session's cost at delete time. |
| `has_unpriced`          | INTEGER | `0`     | The session's `has_unpriced` at delete time. |
| `deleted_at`            | INTEGER | -       | Unix epoch of deletion.                    |

`estimated_cost_usd` is a SQLite `REAL` (IEEE 754 double); rounding drift
accumulates over long sessions and dashboards round to two decimals. Exact
sub-cent billing would need integer cents.
