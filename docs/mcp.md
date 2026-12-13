# MCP integration

ContextMatrix serves a Model Context Protocol (MCP) server that agents use for
every board interaction. This page is the reference for connecting a client
and for what the server exposes: tools, slash commands, phase skills, and the
payload rules. Orchestration detail lives in
[agent workflow](agent-workflow.md); response shapes live in the
[API reference](api-reference.md).

## Endpoint and authentication

| Item      | Value                                                        |
| --------- | ------------------------------------------------------------ |
| Endpoint  | `POST /mcp` (Streamable HTTP transport)                      |
| Auth      | `Authorization: Bearer <mcp_api_key>` when `mcp_api_key` is set |
| Identity  | `agent_id` argument on each tool; humans use a `human:` prefix |

Claude Code config (`~/.claude.json` for user scope, `.mcp.json` in the
project root for project scope):

```json
{
  "mcpServers": {
    "contextmatrix": {
      "type": "http",
      "url": "http://localhost:8080/mcp",
      "headers": { "Authorization": "Bearer your-mcp-api-key" }
    }
  }
}
```

Omit the `headers` block when `mcp_api_key` is empty. A wrong or missing
bearer returns 401 with a `WWW-Authenticate: Bearer` challenge. Worker
containers receive the key in their trigger payload and send it on every call;
see [remote execution](remote-execution.md) § Security Model.

## Rules

- Agents interact with the board **only through MCP tools**. Never `curl`, the
  REST API, or direct file edits. If no tool covers an operation, the agent
  reports it blocked.
- Identity is the `agent_id` argument. `human:<name>` (a non-empty name) is a
  human caller; everything else is an agent.
- Unvetted external cards (imported issues with `vetted: false`) are
  skipped by `get_ready_tasks`. Non-human callers get a placeholder title
  and body, and no activity log, `context` or source `external_url`, from
  `get_card` and `get_task_context`. Siblings, `list_cards` and every
  mutation response are summaries: a placeholder title, and `context` and
  source `external_url` dropped;
  `branch_name`, which is derived from the title, is blanked wherever the
  title is replaced on a card or summary. Internal cards (no `source`) are
  never redacted.
  `get_subtask_summary` and `await_subtasks` return no titles. A caller is
  human only when `agent_id` is `human:<name>`; an empty or bare `human:`
  id is non-human. `get_ready_tasks` and `check_agent_health` take no
  `agent_id`, so they always treat the caller as non-human.
- One agent per card: mutations on a claimed card require the claim holder's
  `agent_id`.

## Workflow entry point

`start_workflow` (or the `/contextmatrix:start-workflow` slash command) reads
the card's `autonomous` flag and returns the matching workflow skill:
`run-autonomous` for autonomous cards, `create-plan` for human-in-the-loop
(HITL) cards. The content is wrapped in an inline-execution envelope, so the
calling session drives the workflow itself. Run it in a fresh session seeded
with only the card ID; survey output from `list_cards` or `get_ready_tasks`
carried into an execution session is re-billed on every later call.

The orchestrator then chains the phases:

1. **Plan** with `create-plan`; a `plan-draft` sub-agent writes the plan and
   subtasks to the card.
2. **Execute** subtasks in parallel `execute-task` sub-agents: `claim_card`,
   work, `complete_task`; the parent waits with `await_subtasks`.
3. **Document** with `document-task`; the parent stays `in_progress`.
4. **Review** via `start_review`, which moves the parent to `review` and
   returns `review-task` in one call; findings go to the card body.
5. **Finalize**: push the branch, `report_push`, run PR gates, transition to
   `done`, `release_card`, `report_usage`.

Every phase and gate is specified in [agent workflow](agent-workflow.md).

## Tools

The server registers up to 47 tools. The eleven playbook tools are absent while a
project named `playbooks` disables the playbook subsystem, `run_card`
registers only when a task backend is configured, and `run_playbook` registers
only when a task backend is configured and the playbook subsystem is enabled.
The three knowledge tools register only when `knowledge.providers` is set.
The "Caller" column uses these values:

| Value      | Meaning                                                          |
| ---------- | ---------------------------------------------------------------- |
| any        | No caller gate.                                                  |
| human      | `agent_id` must start with `human:`.                             |
| claim      | Caller must hold the card's active claim.                        |
| owner      | Checked against the claim only when the card is claimed.         |
| session    | A caller sending `X-CM-Chat-Session` must pass that same session ID; without the header the check is skipped. |
| chat       | Chat containers only; acts on the calling chat named by `X-CM-Chat-Session`, refused without it. |

### Cards

| Tool                  | Description                                                      | Caller |
| --------------------- | ---------------------------------------------------------------- | ------ |
| `list_cards`          | List card summaries filtered by state, type, label, agent, parent | any    |
| `get_card`            | One full card; optional sections filter, activity log, images    | any    |
| `get_task_context`    | Card + parent (full), siblings (summaries), project config       | any    |
| `get_ready_tasks`     | Unclaimed `todo` cards whose `depends_on` are all `done`         | any    |
| `get_subtask_summary` | Subtask counts by state for a parent                             | any    |
| `check_agent_health`  | Heartbeat age and status per subtask agent                       | any    |
| `await_subtasks`      | Block until subtasks finish or one stalls; refreshes the heartbeat | any  |
| `create_card`         | Create a card; subtask when `parent` is set; lints self-containment | any |
| `update_card`         | Patch mutable fields, upsert one H2 section, set `autonomous`    | owner  |
| `transition_card`     | Change state, validated against the project's transitions       | owner  |

### Claim lifecycle

| Tool                        | Description                                                 | Caller |
| --------------------------- | ----------------------------------------------------------- | ------ |
| `claim_card`                | Take the claim, then move `todo` to `in_progress`; a refused move (transitions, unmet `depends_on`) leaves the claim and sets `auto_transition_failed` | any |
| `heartbeat`                 | Refresh liveness; any mutation refreshes it too             | claim  |
| `add_log`                   | Append an activity entry (capped at 50 per card; `claimed`, `released`, `state_changed` and `merge` are reserved for the server) | claim  |
| `release_card`              | Drop the claim                                              | claim  |
| `complete_task`             | Log, transition (subtask to `done`, parent to `review`), release | claim |
| `report_push`               | Record branch and PR URL; hard error on `main` / `master`   | claim  |
| `report_parked`             | Set `worker_status: parked`; optional `resets_at`, `window`  | claim  |
| `increment_review_attempts` | Bump `review_attempts`; the server caps it at 7             | claim  |
| `promote_to_autonomous`     | Flip `autonomous` to true; idempotent; 409 on terminal cards | human |
| `run_card`                  | Start an autonomous (Run Auto) agent-backend run; a non-autonomous `todo` card is set autonomous first; refused, card unchanged, while a worker is in flight, for an unvetted import or with unmet dependencies | human |
| `run_playbook`              | Make a playbook runnable if it is not, then run it; same guards as the playbook page | human |

`report_parked` takes an optional `resets_at` (RFC 3339) when a Claude Code
subscription usage limit parked the run; the card shows it as
`park_resets_at` until it is queued again. An empty value or the zero time
(`0001-01-01T00:00:00Z`) counts as absent; any other value that is not RFC
3339 fails the call. With `window` (e.g. `five_hour`) as well, the call
also records that window as `rejected` at full utilization, valid until
`resets_at`; a `window` without `resets_at` is accepted and records nothing.

### Workflow skills

| Tool             | Description                                                       | Caller |
| ---------------- | ----------------------------------------------------------------- | ------ |
| `start_workflow` | Workflow skill routed by `autonomous`; always inline              | any    |
| `start_review`   | Transition the parent to `review` and return `review-task` inline | claim  |
| `get_skill`      | Any phase skill with card context; `inline` when the model matches | any   |

### Usage and models

| Tool                     | Description                                                     | Caller |
| ------------------------ | --------------------------------------------------------------- | ------ |
| `report_usage`           | Add tokens, cache tokens, cost, phase, step and duration to a card; cost basis and subscription windows on Claude Code | owner |
| `recalculate_costs`      | Re-price metered estimates and price unpriced usage whose model now has a price; actual costs never re-priced, subscription buckets never modified | any    |
| `report_incapable_model` | Blacklist a model that could not drive the tool loop            | any    |

A Claude Code subscription run calls `report_usage` with
`cost_basis: "subscription"`, Claude Code's own figure in `actual_cost_usd`
when Claude Code reported one, and its last-seen windows in
`subscription_usage`, each `{window, utilization, status?, resets_at}` with a
non-empty `window`, a non-negative `utilization` and an RFC 3339 `resets_at`.
CM stores the figure as an API-equivalent cost, not billed, and never prices
a subscription report from a rate table. `subscription_usage` is refused without
that basis, and any other `cost_basis` value, `unpriced` included, is
refused. A window whose `resets_at` is the zero time is dropped before CM
stores the readings. The other rules are in
[agent workflow](agent-workflow.md#token-cost-configuration).

### Projects

| Tool             | Description                                                                                                                        | Caller |
| ---------------- | ---------------------------------------------------------------------------------------------------------------------------------- | ------ |
| `list_projects`  | All projects with their configs                                                                                                    | any    |
| `create_project` | Create a board; `boards_repo` picks the repo when several exist                                                                    | any    |
| `update_project` | Change states, types, priorities, transitions, repo; default_skills, remote_execution, verify, card_defaults, poc, knowledge_provider and knowledge_scope are preserved | any    |
| `delete_project` | Delete a project with zero cards                                                                                                   | any    |

### Playbooks

Registered unless a project named `playbooks` disables the subsystem.
Mutations require `agent_id` for attribution but have no permission gate.

Every tool also takes `agent_id` for redaction. Entry `card_title` and the
list summary's `next.title` are replaced with a placeholder when the card is
imported and unvetted and `agent_id` is empty or is not a `human:<name>` id;
`card_unvetted` and `next.unvetted` flag those entries. Human callers and
vetted cards see the real title.

| Tool                    | Description                                          | Caller |
| ----------------------- | ---------------------------------------------------- | ------ |
| `list_playbooks`        | Slim list view with per-entry status                 | any    |
| `get_playbook`          | Full detail with entries resolved against cards      | any    |
| `create_playbook`       | Create with entries and optional `followups`; all-or-nothing; `boards_repo` | any    |
| `update_playbook`       | Title and description; `runnable`, `base_branch` and run state are not accepted and are preserved | any    |
| `delete_playbook`       | Delete; refused while a run is active; cards untouched | any    |
| `add_playbook_entry`    | Append a card reference or manual gate step; human-only on a runnable playbook for card entries | any    |
| `update_playbook_entry` | Done state, note, text, or position                  | any    |
| `remove_playbook_entry` | Remove one entry; its id is never reused             | any    |
| `add_playbook_followup` | Append (or insert at `position`) an after-run check for a person, with optional related `cards` | any    |
| `update_playbook_followup` | `done`, `text`, `cards` (replaces; `[]` clears), or `position`; allowed during a run | any    |
| `remove_playbook_followup` | Remove one follow-up; its id is never reused      | any    |

Making a playbook runnable and running it are available to a `human:` caller
through `run_playbook`; stopping a run and setting the base branch stay web UI
controls. Card summaries (`get_card`, `list_cards`,
task context) carry `playbook_lock` mirrored from the card, naming the
runnable playbook that owns its execution settings.
Card summaries also carry `sentinel`, the board mark of a card Sentinel touched
([data model](data-model.md)); it is computed on read and absent otherwise.

### Knowledge

Registered only when `knowledge.providers` is set. Each takes `project` or
`card_id` and answers from the project's knowledge provider; a missing or
failing provider is an empty `items` with a `reason`, never a tool error.
Arguments, result shape and the provider contract are in
[knowledge providers](knowledge.md).

| Tool                    | Description                                                        | Caller |
| ----------------------- | ------------------------------------------------------------------ | ------ |
| `get_knowledge_context` | Ranked knowledge relevant to a `task` text                         | any    |
| `query_knowledge`       | Search by `query`, optionally narrowed to item `kinds`             | any    |
| `get_knowledge_item`    | Items by `ids`; `related` adds the items they link; `missing` lists unknown ids | any    |

### Chat

| Tool                        | Description                                          | Caller  |
| --------------------------- | ---------------------------------------------------- | ------- |
| `chat_rehydration_complete` | End a resumed chat's rehydration phase with a summary | session |
| `hand_off_to_architect`     | Post a hand-off of this chat's need to the architect for the operator to review | chat |

`hand_off_to_architect` takes `title` (at most 256 bytes), `need` (markdown, at
most 65536 bytes) and `projects` (at least one existing project), and returns
`ok` and the `seq` of the hand-off row. It has no session argument: it posts
into the chat named by `X-CM-Chat-Session`. It is registered only when an
architect backend is configured, and refused without that header and from a
blueprint session. Nothing is created until the operator presses Create on the
hand-off block.

## Slash commands

Workflow skills served as MCP prompts. Claude Code exposes them as
`/contextmatrix:<name>`.

| Command          | Argument      | Required | Description                                   |
| ---------------- | ------------- | -------- | --------------------------------------------- |
| `create-task`    | `description` | no       | Guided card creation with a human interview   |
| `init-project`   | `name`        | no       | Create a project board for the current repo   |
| `start-workflow` | `card_id`     | yes      | Drive a card through its lifecycle, routed by `autonomous` |

## Phase skills

The remaining skill files in `workflow-skills/` are not slash commands. The
orchestrator loads them with `get_skill` (or `start_review` for the
review-entry transition): `brainstorming`, `create-plan`, `document-task`,
`execute-task`, `plan-draft`, `review-task`, `run-autonomous`,
`systematic-debugging`. `get_skill` returns `inline: true` only for
`create-plan`, `brainstorming` and `review-task` when `caller_model` matches
the skill's model; otherwise the orchestrator spawns a sub-agent with the
returned `model`. `start_workflow` and `start_review` are always inline.
Point `workflow_skills_dir` at a copy to customize any skill.

## Payload rules

- **Full vs summary.** `get_card` and `get_task_context` (primary card and
  parent) return the full card; the parent in `get_task_context` drops
  `subtask_usage`. Every other card-returning tool returns a summary without
  `body`, `activity_log`, `usage_breakdown` or `subtask_usage`. `get_card`
  takes `include_activity_log=false` and `sections=[...]` to trim further.
- **Images.** Server-hosted images referenced in the body are attached as
  inline base64 image blocks: at most 10 per call and about 20 MiB in total,
  in body order, later references dropped when over budget. Pass
  `include_images=false` to skip. `get_task_context` attaches images for the
  primary card only. Image scanning runs on the filtered body when `sections`
  is set.
- **Warnings.** `create_card` and `update_card` return `warnings` when the
  body references the author's environment; fix them before proceeding.
- **Remote errors.** On a shared board, push-verified tools (`create_card`,
  `claim_card`, project creation) prefix a failed push with
  `remote unreachable:`; the workflow skills retry on it.

Shapes are in the [API reference](api-reference.md): § Card object and
§ Card list response envelope.

## See also

- [Agent workflow](agent-workflow.md) - phases, gates, sub-agent contracts
- [Running cards](running-cards.md) - the human side of a run
- [Data model](data-model.md) - card fields and human-only rules
- [Remote execution](remote-execution.md) - how containers reach this endpoint
- [Shared boards](shared-boards.md) - claims across instances
- [Knowledge providers](knowledge.md) - the knowledge tools and the provider contract
