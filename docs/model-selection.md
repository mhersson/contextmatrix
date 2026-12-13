# Model Selection

How the models that run a card are chosen: the model rows an operator sets per
role, how a role's model resolves, the model lists ContextMatrix builds, what a
run's trigger carries, and how the agent backend walks the rows. Read it to
configure selection, to predict a pick, and to answer "why did it run that
model".

ContextMatrix holds the operator's choices and ships them with every run: the
rows, the context windows and prices of the models they name, and the
blacklist. The agent backend (the `contextmatrix-agent` repository) makes
every pick. Nothing in this repository picks a model for a card run.

Chat and blueprint sessions take one model each and no rows: a new session's
model is checked against the endpoint list, or by form alone as a Claude Code
alias or ID when it starts on Claude Code (see
[`GET /api/chats/models`](api-reference.md#get-apichatsmodels)).

## Steering selection

| I want to...                                  | Knob                                                                             | Where                                                                                     |
| --------------------------------------------- | -------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------- |
| Run a role's models in my order on every card | A global [model row](#model-rows)                                                | The Model selection page, `PUT /api/admin/model-rows/{channel}`                           |
| Use other models in one project               | A project model row                                                              | Project settings, Models tab; `PUT /api/projects/{project}/model-rows`                    |
| Force one model for one card                  | A card pin: `model_orchestrator`, `model_coder`, `model_reviewer`                | Card panel, `PATCH` card                                                                  |
| Set what runs when a role has no row          | The channel default: `backends.agent.default_model`, `claude_code.default_model` | `config.yaml`                                                                             |
| Set Claude Code's effort for one role         | `effort` on that role's `claude_code` row                                        | The Model selection page, the project Models tab, the model-rows routes                   |
| Skip a model in every endpoint row walk       | The [blacklist](#the-blacklist)                                                  | The Model selection page's blacklist panel, `POST /api/admin/model-blacklist`             |
| Let a blacklisted model run again             | Delist it                                                                        | The Model selection page's blacklist panel, `DELETE /api/admin/model-blacklist/{slug...}` |

The web UI's Model selection page, which edits the global rows and the
blacklist, is described in [web UI](web-ui.md#model-selection), and the
project settings Models tab, which edits a project's rows, in
[web UI](web-ui.md#projects).

## Who computes what

```mermaid
flowchart TB
    gateway["gateway /models<br/>OpenRouter or llm_endpoint<br/>context window · prices · tools"]

    subgraph cm["ContextMatrix"]
        builder["modelcatalog.Builder<br/>model list · prices (6h cache)"]
        opsdb[("ops.db<br/>model_rows · model_blacklist")]
        trigger["trigger and run kind<br/>model · selection: rows, models, blacklist"]
    end

    subgraph agent["agent backend"]
        registry["registry<br/>rows · usable entries · seats"]
        picks["one pick per seat<br/>orchestrator · coder · reviewer"]
    end

    gateway --> builder
    builder -->|windows and prices| trigger
    opsdb -->|rows and blacklist| trigger
    trigger --> registry
    registry --> picks
    picks -->|"MCP: report_incapable_model"| opsdb
```

| ContextMatrix                                                          | The agent backend                                               |
| ---------------------------------------------------------------------- | --------------------------------------------------------------- |
| Stores the rows; per role sends the project's row, else the global one | Applies the card pins                                           |
| Builds the model list: windows, prices, tool capability                | Walks each role's row, skipping unusable entries                |
| Sends the channel default as `model`                                   | Keeps each subtask's coder position and the card's fix position |
| Sends the blacklist and records incapable reports                      | Fills multi-seat picks from the reviewer row                    |
| Checks pins and row entries when they are saved                        | Falls back to the channel default, then to its own default      |

The agent fetches no model list and knows no model beyond its serve-config
default and one compiled-in default: everything else arrives in the trigger.
A pick is explainable from the trigger, the card's pins and `cm:meta`
positions, and the agent's serve config.

## Model rows

A row is the ordered list of models one role runs on one channel, at one
scope:

| Part    | Values                                                                                           |
| ------- | ------------------------------------------------------------------------------------------------ |
| Scope   | global, or one project                                                                           |
| Channel | `endpoint` (the gateway `llm_endpoint` names) or `claude_code` (Claude Code on a subscription)   |
| Role    | `orchestrator`, `coder`, `reviewer`                                                              |
| Models  | 1 to 20 entries, in the operator's order                                                         |
| Effort  | `claude_code` only: `low`, `medium`, `high`, `xhigh` or `max`; unset leaves `claude_code.effort` |

What the order means:

- **orchestrator**: the first usable entry runs every orchestrator seat. A
  later entry runs only while an earlier one is unusable, for example after it
  was found incapable in this run. On `claude_code` the row holds exactly one
  model: Claude Code reports no incapable models, so a later entry could never
  run.
- **coder**: entries are tried in order, and a failure moves the coder down
  the row (see [The coder row and its positions](#the-coder-row-and-its-positions)).
- **reviewer**: entries fill seats in order, repeating when there are more
  seats than entries.

### Saving rows

[`PUT /api/admin/model-rows/{channel}`](api-reference.md#put-apiadminmodel-rowschannel)
replaces one channel's global rows, and
[`PUT /api/projects/{project}/model-rows`](api-reference.md#put-apiprojectsprojectmodel-rows)
replaces all of one project's rows, on both channels. In `multi` mode both
puts and the global read are admin-only; a project's rows read like the
project. A save stores everything or nothing:

- A row holds at most 20 entries, none twice, each at most 256 bytes as
  stored. The caps keep every row set inside the environment string the agent
  hands its container (see [What the trigger carries](#what-the-trigger-carries)).
- A `claude_code` entry is an alias or a Claude Code ID, stored in the form
  Claude Code runs (see [Claude Code models](#claude-code-models)):
  `claude-opus-5.5` is stored as `claude-opus-5-5`. An endpoint entry is
  stored as typed.
- On `endpoint`, a new entry must be a tool-capable model on the gateway's
  list and must not be blacklisted; while the list cannot be loaded, no entry
  can be added. An entry the stored row already holds always passes, so a
  reorder or a removal saves while the list is down, and a model blacklisted
  after it was added stays where it is. On a project's row, an entry the
  global row for the same role holds also passes, so an override that starts
  as a copy of the global row saves even when that row holds a blacklisted or
  unserved model.

### Storage and cleanup

Rows live in `ops.db`, table `model_rows`, one record per scope, channel and
role. They belong to the instance: a shared boards repository never carries
them (see [shared boards](shared-boards.md#model-rows)). Deleting a project on
this instance drops its rows, and a sweep at startup and after each completed
board sync drops the rows of any project that is gone, so a project re-created
under an old name starts with none. A directory whose `.board.yaml` does not
parse keeps its rows, and a sweep that finds no project at all deletes
nothing.

## Resolution

For one pick on the run's channel, the first match wins:

1. The card's pin for the role, when it applies to the channel.
2. The project's row for the role.
3. The global row for the role.
4. The channel default: `backends.agent.default_model` on `endpoint`,
   `claude_code.default_model` on `claude_code`.
5. The agent's serve-config `default_model`, then its compiled-in
   `deepseek/deepseek-v4-flash`.

Steps 2 and 3 choose a row, not a model: the agent walks it (see
[How the agent walks rows](#how-the-agent-walks-rows)), and a row with no
usable entry left falls to step 4. With no rows set, every role runs the
channel default.

The run's channel is `claude_code` while the [LLM channel](web-ui.md#llm-channel)
is `claude_code` and `agent` is in `claude_code.backends`, else `endpoint`.
Each channel has its own rows, and only the run's channel's rows travel.

CM resolves steps 2 to 4: per role it sends the project's row, else the
global one, and it sends the channel default as `model`. The agent never sees
the scope. The agent applies step 1, reading the pins through
`get_task_context`, and step 5, which decides only when `model` is empty:
on `endpoint` an unset `backends.agent.default_model` sends an empty `model`,
while `claude_code.default_model` defaults to `claude-sonnet-5-5`.

## Model lists

CM builds one model list per channel. The pickers, the pin check, the row
check and every run's `selection.models` read them.

### The endpoint list

The endpoint list is every tool-capable model the gateway serves, unscreened:

| `llm_endpoint.type`    | Source                                                                 | Tool-capable when                     |
| ---------------------- | ---------------------------------------------------------------------- | ------------------------------------- |
| `openai`               | `GET {base_url}/models`, with `llm_endpoint.api_key` as a Bearer token | `capabilities.features` lists `tools` |
| `openrouter`, or unset | OpenRouter's public `https://openrouter.ai/api/v1/models`              | `supported_parameters` lists `tools`  |

Each entry carries the model's ID, its context window and its per-token
prices (see [Prices](#prices)). A model without tool support is left out: the
agent drives every phase through tool calls.

CM builds the list (`modelcatalog.Builder`) when `llm_endpoint.type` is
`openai`, or when an agent backend, a chat backend with an `api_key`, or an
architect backend is configured. Without one there is no list: the endpoint
pickers are empty, pins are checked only for length, new chats are not
checked, no endpoint row entry can be added, and no usage has a price.

The list is cached in memory for 6 hours and refreshed lazily: the first read
after it expires fetches it again, synchronously. A failed refresh keeps
serving the last list that loaded and waits 60 seconds before the next
attempt. Until a fetch has succeeded the list cannot be loaded:
`GET /api/models?channel=endpoint` answers `available: false` with the error,
and a run carries an empty `selection.models`. The TTL and the cooldown are not
configurable; a restart forces a fresh fetch.

### Prices

Prices come from the gateway's list, never from a table in CM. OpenRouter's
list uses the per-token dialect below. An `openai` gateway may use either;
the key sets do not overlap, so whichever the gateway filled is read:

| Dialect     | Keys                                                                       | Unit                       |
| ----------- | -------------------------------------------------------------------------- | -------------------------- |
| per token   | `prompt`, `completion`, `input_cache_read`, `input_cache_write`            | USD per token, strings     |
| per million | `input_per_1m`, `output_per_1m`, `cache_read_per_1m`, `cache_write_per_1m` | USD per 1M tokens, numbers |

The per-token dialect wins when it prices anything; otherwise the per-million
numbers are scaled down. A model is priced when both its prompt and its
completion price are published. A published 0 is a price of $0 (a `:free`
model); a missing, negative or unparseable value is no price (OpenRouter
publishes -1 for a router it prices dynamically). A missing cache rate is
derived from the prompt rate (see the cost formula in
[data model](data-model.md#go-type-definitions)).
Long-context step pricing (`tiers`) is not read, so a run that crosses a tier
boundary is under-costed.

A usage report names the model the way the gateway echoed it in the
completion. On an `openai` gateway a name that is not a served ID resolves
through the vendor-stripped ID or a gateway alias (`claude-opus-5` for
`anthropic/claude-opus-5`), else through the name with its date token or
Bedrock form removed (`gpt-5.4-2026-03-05` for `gpt-5.4`), never through an
effort word (`sonar` is not `sonar-reasoning`); a name two served models could
claim stays unpriced. OpenRouter echoes the served slug, so that list is
looked up by exact ID.

### Claude Code models

The `claude_code` list is fixed, not fetched: the aliases `opus`, `sonnet`,
`haiku` and `fable`, then `claude_code.default_model` when it is not one of
them. Rows take any well-formed Claude Code ID and store its canonical form;
a pin passes as an alias or a canonical ID. One shared check,
`selection.ClaudeCodeModelID` in `contextmatrix-protocol`, decides what is a
Claude Code model, in CM and in the agent:

- The four aliases are themselves.
- Otherwise a leading `anthropic/` is dropped, the rest must start with
  `claude-`, a `:variant` suffix is cut and dots become hyphens; the result
  must match `^claude-[a-z0-9]+(-[a-z0-9]+)*$`. `claude-opus-5.5`,
  `anthropic/claude-opus-5.5` and `anthropic/claude-opus-5.5:thinking` all
  become `claude-opus-5-5`.
- Nothing else passes, including `Opus`, `anthropic/opus`, `claude-` and
  `claude-opus-4-7[1m]`.

CM checks the form only: there is no live Claude Code list and no Anthropic
API call, so an alias or ID that Claude Code does not serve fails its runs.
An entry's context window is the gateway list's window for the same model,
found as a usage report's name is (above), else 1,000,000 tokens. No Claude
Code entry has a price: a Claude Code run reports Claude Code's own figure
(see [Costs](#costs)).

### Where the lists are read

| Reader                                                                                         | `endpoint`                                                                              | `claude_code`                                        |
| ---------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------- | ---------------------------------------------------- |
| [`GET /api/models`](api-reference.md#get-apimodels), the card pin pickers                      | The list with prices and blacklist reasons; `available: false` when it cannot be loaded | The aliases and the default, each `alias` or `exact` |
| [`GET /api/chats/models`](api-reference.md#get-apichatsmodels), the chat and blueprint pickers | The list with blacklist flags; `fetch_error` when it cannot be loaded                   | The aliases and the default                          |
| A new chat or blueprint                                                                        | Its model must be on the list; an empty or unloadable list passes any model             | Form only                                            |
| A card pin, on create and `PATCH`                                                              | On the list passes; an empty or unloadable list passes any pin within the cap           | An alias or a canonical ID passes                    |
| A model row, on save                                                                           | A new entry must be on the list and not blacklisted                                     | Form only, stored canonical                          |
| A run's `selection.models`                                                                     | The run's subset, with windows and prices                                               | The run's subset, keyed by Claude Code ID            |

A card pin passes when it is at most 256 bytes, like a row entry, and either
column accepts it, whatever channel card runs use. It is stored as typed:
`anthropic/claude-sonnet-5.5` is an endpoint slug, valid when the endpoint
list carries it. Pins are checked only when they change, and the columns only
on an install with an agent backend.
`GET /api/models` without `?channel` lists the channel card runs use.

## What the trigger carries

`chooseModel` (`internal/api/backend_selection.go`) builds the model part of
every card trigger and of Sentinel's `investigate` and `analyse` run kinds,
for the run's channel only:

| Field                 | Content                                                                                                                                                                                        |
| --------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `model`               | The channel default as configured: `backends.agent.default_model` on `endpoint` (empty when unset), `claude_code.default_model` on `claude_code`                                               |
| `selection.rows`      | Per role, the project's row on the channel, else the global row, else the role is left out. Always sent, `{}` when no role has a row. `effort` appears on a `claude_code` row that sets one    |
| `selection.models`    | One entry (`slug`, `context_window`, `prompt_price_per_tok`, `completion_price_per_tok`) per distinct model among the rows' entries, `model` and the card's three pins, sorted by slug (below) |
| `selection.blacklist` | `endpoint` only: every slug in `model_blacklist`, as stored                                                                                                                                    |

`selection.models` per channel:

- `endpoint`: entries come from the gateway's tool-capable list. A model the
  list lacks is left out, a served blacklisted model is listed, and a price
  appears only where the gateway publishes a non-zero one.
- `claude_code`: each model with a Claude Code form is listed under its Claude
  Code ID (`anthropic/claude-opus-5.5` as `claude-opus-5-5`), with its window
  and no price.

The field shapes are in [remote execution](remote-execution.md#post-agent_urltrigger).
Card pins never travel in the trigger: the agent reads them through
`get_task_context`.

- **Rows go as stored.** A blacklisted or unserved entry stays in place, so a
  saved coder position keeps pointing into the row the operator sees; the
  agent skips such entries.
- **`models` is a subset.** It names only the models the run can pick, never
  the gateway's whole list, because the agent hands the selection to its
  container as one environment string (below). On `endpoint`, `models` is
  empty when the list could not be loaded, and also when it loaded but serves
  none of the models the run can pick. The agent cannot tell the two apart:
  in both cases it treats every row entry as served.
- **Reads are best-effort.** A failed blacklist read sends no blacklist and
  logs a warning. A stored row CM cannot read (bad JSON, or no models) leaves
  its role out of `rows`; an unreadable project row does not fall back to the
  global row, because the operator overrode it. When the project's rows
  cannot be read at all, CM sends no rows; when only the global rows cannot be
  read, the roles without a project row are left out. Each is logged at error
  level, and a role left out runs its pin, else the channel default.
- **Size.** The environment string is `CMX_SELECTION=` and the JSON, which
  Linux caps at 131,072 bytes with its terminating NUL. CM refuses a run whose
  selection would not fit: the run endpoint answers `422 VALIDATION_ERROR`
  ("model selection is too large to send", with the size and the limit in
  `details`) before the card is queued, and a Sentinel run kind is not sent.
  With rows capped at 20 entries of 256 bytes and pins at 256 bytes, only
  the blacklist, or a longer pin the card already holds, can reach the limit.

An `investigate` run kind also carries `stronger_coder`: `true` when the
stop cause is `verify_parked` or `review_parked` (the failures that move the
coder down its row), the card has no `model_coder` pin, and the coder row
sent has more than one entry; else `false`. CM sees neither the agent's
position nor whether a pin applies on the channel, so `true` means a stronger
coder may be left (see [Sentinel run kinds](sentinel.md#run-kinds)).

## How the agent walks rows

Everything in this section is agent side, in the `contextmatrix-agent`
repository: `internal/registry` (the walk), `internal/orchestrator` (the card
run's seats), `internal/runkind` (the run kinds) and `internal/worker` (the
default chain). Its `docs/model-selection.md` gives the walk seat by seat.
CM ships the inputs only.

### Usable entries

A walk takes the first usable entry at or after its start position. An entry
is unusable when it:

- was found incapable earlier in this run,
- is blacklisted (`endpoint` only),
- is missing from a non-empty `selection.models` (`endpoint` only: not
  served, or not tool-capable),
- has a known context window smaller than the agent's estimate of the work.
  A window of 0 is unknown and fits; the orchestrator seats, the run kinds
  and the verify proposer skip this check.

With no usable entry left, the seat falls to the channel default. The coder
and reviewer seats run it only when it was not found incapable in this run
and is not blacklisted. Otherwise a subtask coder parks the card as blocked
and a fix round or a review panel parks it in review, each with the stop cause
`no_model`; a mob discussion takes its solo path, and the verify proposer
skips its step. The orchestrator seats and the run kinds run the channel
default whatever its state. The channel default is never skipped as unserved
or for its window.

### Seats

| Row            | Seats                                                                                                                                                                                                      |
| -------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `orchestrator` | Brainstorm, diagnose, the planner and the plan gate, the review gate, review synthesis, the mob moderator, documentation, the PR body, Copilot triage; Sentinel's `investigate` and `analyse`              |
| `coder`        | Each subtask's coder, its pre-commit verify fix and the mob checkpoint's revise pass; the card's fix rounds: the review fix, the authoritative pass's fix, the CI and Copilot gate fixes, the cleanup pass |
| `reviewer`     | Every review panel, the authoritative pass's included (three seats, one on a POC card without mob review); the mob discussion seats, one per lens; the verify proposer, one seat                           |

An orchestrator seat resolved after an incapable report walks on to the next
usable entry. The run kinds walk the orchestrator row with no pin and no
exclusion.

A multi-seat pick takes the reviewer row's usable entries in row order and
repeats them in order when there are fewer entries than seats. A review
panel's card-log line marks each repeated seat `(repeat)`, and a mob
discussion whose seats share a model logs one line saying so. A review panel,
a mob review and a mob checkpoint prefer models that wrote no code in this run
(every subtask coder and fix coder that ran): such a model is seated only
when no other entry is usable, and the card log says so. So the row
`[A (wrote the code), B, C]` fills three seats as `B, C, B`. The
authoritative pass gets no stronger models than any other round.

### The coder row and its positions

The coder walks from a saved position, which the agent keeps in the
`cm:meta` marker on the first line of a card body:

- each subtask's position is its `coder` key, as in
  `<!-- cm:meta bar=moderate budget=0 coder=1 seed=moderate -->`;
- the card's fix rounds share one position, the `fix` key on the parent
  card's marker.

A missing key is the first entry, and a position past the end of a shortened
row reads as the last entry. Each subtask starts on the first entry and moves
on its own; a re-plan starts every new subtask, and the fix position, on the
first entry again.

A position moves once per failure, to one past the entry that ran, and never
back:

- a subtask's position, when its pre-commit verify still fails after a fix
  pass, or when its coder spent the whole turn cap and the verify then failed;
- the card's fix position, when a fix round leaves the verify red, regresses
  it, produces no change, or spends its turn cap with a failing verify.

Nothing moves for an incapable model (it is excluded instead), a turn cap
without a failing verify (the turn budget rises instead), a HITL fix round, a
gate fix that pushed while CI stayed red, an empty subtask, a run on the
channel default, a row of fewer than two entries, or a `model_coder` pin that
applies. On the last entry or a one-entry row a retry runs the same model
again, bounded by the review loop's attempts cap, `review_attempts` and each
gate's round cap. A card whose `model_coder` pin applies parks after one
failed fix round in the run instead, with the stop cause `no_model`; the
cleanup pass is exempt.

CM never parses the marker, and boardmerge treats it as body text. The web
hides a marker while every value matches `[a-z0-9_]+`, which a position
always does. Every coder and fix-coder pick writes a card-log line naming
the model and where it came from: `coder row entry 2 of 3`, `pinned` or
`channel default`. A subtask's move is also named in the card log and in the
`sizing_escalation` transcript event; a move of the fix position shows in the
next fix round's line.

### Pins

Whether a pin applies depends on the run's channel:

- `claude_code`: the pin passes the shared Claude Code check and runs under
  the resulting ID. Any other pin is cleared at run start with one card note.
- `endpoint`: the pin is in `selection.models`. While `models` is empty, a
  pin applies unless it is a Claude Code form without a `/` (an alias or a
  bare `claude-*` ID), which a gateway is never sent.

A pin that applies beats the in-run incapable exclusion and the blacklist. A
pin that does not apply is skipped with one card note per pin per run, and
its seat walks its row. `model_orchestrator` covers the orchestrator seats,
`model_coder` the coder seats and `model_reviewer` the review panels; the mob
discussion seats, the verify proposer and the run kinds read no pin.

### Effort

On `claude_code` every run of a role uses that role's row `effort`, else
`claude_code.effort`, whichever model runs: a row entry, the role's pin or the
channel default. The `endpoint` channel has no per-row effort.

### Incapable models

On `endpoint` the harness marks a model incapable after three consecutive
turns whose tool calls all fail to parse. The agent then excludes the model
for the rest of the run, reports it through `report_incapable_model`, which
blacklists it, and reruns the same unit on the next usable entry. A run allows
three re-selections; the fourth incapable model parks the card. A pin is never
swapped, so an incapable pinned model uses up the re-selections and parks.
Claude Code reports no incapable models.

### Picks on the transcript

Every pick in a card run emits a `model_selected` event on the run transcript
with `phase`,
`subtask` (empty for card-level phases), `model` and `source`: `row` for a row
entry, `pinned` for a pin that applies, `capable-default` for the channel
default. The coder, fix, review panel, mob and verify proposer seats also log
one `selector: pick` line. No ContextMatrix code reads either.

## Tiers

Tiers pick no model. The planner rates the card and each subtask
`simple`, `moderate`, `complex` or `critical`, and the agent keeps the rating
in the `cm:meta` marker as two axes. `bar` gates mob checkpoints (a
subtask's checkpoint runs when its bar reaches `checkpoint_min_tier`, see
[mob sessions](remote-execution.md#mob-sessions)) and sizes the turn budget of
fix runs. `budget` scales a coder run's turn cap to 1, 1.5 or 2 times the
configured base. A quality failure raises the bar one rung and a spent turn
cap raises the budget; `seed` keeps the planner's word.

## The blacklist

The blacklist is the instance's list of endpoint models to skip, in `ops.db`
(`model_blacklist`). Agent reports and operators feed it. It applies to the
`endpoint` channel only and is never mapped onto Claude Code IDs.

`report_incapable_model` records a slug with a reason, an optional sample
card and the reporting agent ID, and increments
`contextmatrix_model_blacklists_total{model}`. Re-reporting a listed slug
updates its reason, sample card, reporter and `last_seen` and keeps
`first_seen`; a delisted slug that fails again is listed again. Every later
`endpoint` run carries the list in `selection.blacklist`: the agent skips
those models in every row walk and refuses a blacklisted channel default for
the coder and reviewer seats. A pin beats the blacklist.

An operator blacklists a model by hand with **+ Blacklist a model** on the
[Model selection page](web-ui.md#model-selection), which picks from the
gateway's model list and writes at once, or with
`POST /api/admin/model-blacklist` (`{"slug", "reason"?}`). A manual add
writes the same record an agent report does but never overwrites one, so a
listed slug keeps its reason and sample card (the response says
`created: false`). The reason defaults to "blacklisted by operator", the
reason every page add gets; the reporter is the admin's username in `multi`
mode and "operator" in `none` mode. The route does not check the slug against
the list, so a model the gateway does not serve yet is skipped the day it
appears. Manual adds do not increment the counter, which counts agent reports
only. No MCP tool delists: an operator delists with **Delist** in the
Model selection page's blacklist panel, which asks for confirmation, or with
`DELETE /api/admin/model-blacklist/{slug...}`. The blacklist routes are
admin-gated in `multi` mode and open in `none` mode.

A blacklisted model stays in any row that holds it and is skipped at run
time, while a new endpoint row entry cannot be one. The pickers flag
blacklisted models (`GET /api/models` with `blacklisted` and
`blacklist_reason`, `GET /api/chats/models` with `blacklisted`), and a card
pin may still name one.

## Costs

CM keeps no price table. Metered usage with a gateway-reported cost keeps
that cost; without one, CM prices the tokens from the gateway's published
price (see [Prices](#prices)); with neither, the usage is stored unpriced,
reads "no price" and stays out of the card's cost total. A Claude Code run
reports Claude Code's own figure, shown as API-equivalent and not billed; CM
never prices it. The agent caps a Sentinel run kind with the prices in
`selection.models` when the gateway reports no cost. The full rules are in
[cost tracking](running-cards.md#cost-tracking) and
[Claude Code cost](remote-execution.md#cost).

## Observability

- **REST.** `GET /api/admin/model-rows` and
  `GET /api/projects/{project}/model-rows` return the rows with the channel
  defaults; `GET /api/models?channel=...` returns a channel's list and whether
  it loaded; `GET /api/admin/model-blacklist` returns every blacklisted model
  with its reason, sample card, reporter and timestamps (see the
  [API reference](api-reference.md#get-apiadminmodel-rows)).
- **CM logs.** At startup `model catalog builder initialized` names the list
  source in `mode`: `openrouter-catalog-only`, `endpoint-pricing-only`, or,
  with an Artificial Analysis key, `aa+candidates (openrouter)` or
  `aa+candidates (openai)`. Each failed refresh logs
  `model catalog refresh failed; using last-good and backing off`. A run logs
  `failed to load the model list; the run carries no models`,
  `unreadable model row; the role runs the channel default` and
  `failed to read model blacklist; proceeding without it` when they apply.
  The sweep logs each project whose rows it drops.
- **Metrics.** `contextmatrix_model_blacklists_total{model}` counts agent
  reports. `contextmatrix_report_usage_unknown_model_total{model}` and
  `contextmatrix_chat_usage_unknown_model_total{model}` count usage with no
  gateway cost and no price, the tripwire for a gateway that changes its
  pricing. There are no list metrics; list health shows in the logs.
- **Agent side.** `model_selected` and `sizing_escalation` on the run
  transcript, the `selector: pick` log line, and card-log lines for every
  coder and fix-coder pick (naming its coder row entry), pin note, subtask
  position move, repeated seat, broken reviewer preference, re-selection and
  `no_model` park.

## Configuration reference

`config.yaml.example` documents every key with its env override.

| Key                                                               | Default               | Effect                                                                                                                                                                                                  |
| ----------------------------------------------------------------- | --------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `llm_endpoint.type`                                               | unset                 | `openai` lists the models of `llm_endpoint.base_url` with `llm_endpoint.api_key`; `openrouter` or unset lists OpenRouter's (see [The endpoint list](#the-endpoint-list)); any other value stops startup |
| `backends.agent.default_model`                                    | unset                 | The `endpoint` channel default, sent as `model`; unset sends an empty `model` and the agent uses its own default                                                                                        |
| `claude_code.backends`                                            | `[]`                  | With `agent` listed, card runs use the `claude_code` channel while the LLM channel is `claude_code` (see [Resolution](#resolution)); `claude_code.oauth_token` is then required                         |
| `claude_code.default_model`                                       | `claude-sonnet-5-5`   | The `claude_code` channel default, sent as `model`: an alias or a canonical Claude Code ID, checked by form at startup; listed in the Claude Code pickers                                               |
| `claude_code.effort`                                              | unset                 | Claude Code's `--effort` for every start; a `claude_code` row's `effort` overrides it for that role                                                                                                     |
| `backends.chat.default_model`, `backends.architect.default_model` | required when enabled | The model a new chat or blueprint on `endpoint` starts on when it names none; rows do not apply to sessions                                                                                             |

These keys are still accepted but steer no run: no trigger carries them, and
the model lists and the pin and row checks ignore them. What still reads
each:

| Key                                    | What still reads it                                                                                                                                                     |
| -------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `backends.agent.aa_api_key`            | With an agent backend, every list refresh also fetches the Artificial Analysis catalog (below)                                                                          |
| `backends.agent.model_allowlist`       | Only the unused candidate set and an unused vendor screen                                                                                                               |
| `backends.agent.model_priors`          | On the `openai` leg with an Artificial Analysis key, only the unused candidate set                                                                                      |
| `backends.agent.catalog_quality_floor` | Validated at startup (in `[0, 1)`), logged on the startup line, applied to the unused candidate set                                                                     |
| `backends.agent.favorites`             | Each tier's bare list reaches `GET /api/app/config` as `favorites`, which the web UI does not read; runs never carry them                                               |
| `favorites` in a project `.board.yaml` | Parsed, and merged on a shared board; nothing else reads it                                                                                                             |
| `llm_endpoint.reasoning_effort`        | Validated at startup, an error unless `llm_endpoint.type` is `openai`; there, with an Artificial Analysis key, it picks the rows the unused candidate set is rated from |

With `backends.agent.aa_api_key` set and an agent backend:

- Each refresh builds a rated candidate set that nothing reads.
- An Artificial Analysis failure fails the refresh: the gateway list still
  loads, and the refresh repeats every 60 seconds while it keeps failing.
- With `claude_code.oauth_token` also set, a Claude Code ID that Artificial
  Analysis lists can take its window from the OpenRouter list.
- On the `openai` leg each refresh logs one line per tool-capable served
  model it rated or could not rate.

## Failure modes

| Symptom                                                        | Cause                                                                                                                                                                                                                                                                                             | What happens                                                                                                                                                                                                                                                                                                                                        |
| -------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Every role runs the channel default                            | No row is set for the run's channel, or a stored row cannot be read (logged at error level)                                                                                                                                                                                                       | A role without a row runs its pin, else the channel default. An unreadable row also makes every model-rows route that reads its scope answer `500` until the record in `ops.db` is repaired                                                                                                                                                         |
| A run is refused: `422` "model selection is too large to send" | The selection would not fit the agent's 131,072-byte environment string                                                                                                                                                                                                                           | Shorten the blacklist or the card's pins; `details` gives the size and the limit. A Sentinel run kind is not sent                                                                                                                                                                                                                                   |
| The endpoint list is unavailable                               | No list source is configured, or no gateway fetch has succeeded since startup                                                                                                                                                                                                                     | `GET /api/models` answers `available: false`; no endpoint row entry can be added, while reorders and removals save; runs carry an empty `models`, so the agent treats every row entry as served; pins are checked only for length and new chats are not checked; usage without a gateway cost has no price. With a list source configured, the refresh retries every 60 seconds |
| An unserved row entry runs                                     | The gateway's list loaded but serves none of the models the run can pick (its rows' entries, `model`, its pins), so `models` is empty, as when the list cannot be loaded                                                                                                                          | The agent treats every row entry as served. Put a served model in the row, or set `backends.agent.default_model` to one, so `models` is not empty                                                                                                                                                                                                   |
| A row entry never runs                                         | It is blacklisted, the gateway does not serve it with tool support, it was found incapable in the run, or its window is too small for the work                                                                                                                                                    | The agent skips it and walks on; the row keeps it in place                                                                                                                                                                                                                                                                                          |
| A card parks with `no_model`                                   | No entry of the role's row is usable and the channel default is barred (found incapable in the run, or blacklisted); or the card's `model_coder` pin applies and a fix round failed                                                                                                               | The card log says which seat refused. Add a usable model to the row or delist one; for the pin, change or clear it                                                                                                                                                                                                                                  |
| A retry runs the same coder                                    | A one-entry row, the position already on the last entry, the channel default, or a `model_coder` pin                                                                                                                                                                                              | Add entries to the coder row. A pinned coder parks after one failed fix round                                                                                                                                                                                                                                                                       |
| A pinned model is ignored                                      | The pin does not apply on the run's channel: on `endpoint` a non-empty `models` lacks it, or `models` is empty and it is a Claude Code form without a `/`; on `claude_code` it has no Claude Code form. Or the seat reads no pin: the mob discussion seats, the verify proposer and the run kinds | A pin that does not apply gets one card note per pin per run; a seat that reads no pin gets none. The seat walks its row. CM accepted the pin because it accepts an endpoint slug or a Claude Code form whatever the channel                                                                                                                        |
| Usage reads "no price"                                         | The gateway reported no cost and publishes no price for the model                                                                                                                                                                                                                                 | The usage stays out of the cost total; `recalculate_costs` prices it once the gateway publishes a price                                                                                                                                                                                                                                             |
| A Claude Code run fails on its model                           | Claude Code does not serve that alias or ID; CM checks the form only                                                                                                                                                                                                                              | Fix the row, the pin or `claude_code.default_model`                                                                                                                                                                                                                                                                                                 |
| A newly served model is missing                                | The list is cached for 6 hours                                                                                                                                                                                                                                                                    | Wait for the next refresh, or restart CM                                                                                                                                                                                                                                                                                                            |

## See Also

- [API reference](api-reference.md#get-apiadminmodel-rows) - the model-rows,
  model-list and blacklist endpoints.
- [Web UI](web-ui.md#model-selection) - the Model selection page, which edits
  the global rows and the blacklist.
- [Remote execution](remote-execution.md#post-agent_urltrigger) - the
  trigger around the `selection` block, and
  [Claude Code subscription mode](remote-execution.md#claude-code-subscription-mode).
- [Running cards](running-cards.md) - pins, mob and cost on a card.
- [Agent workflow](agent-workflow.md#model-allocation) - which phase runs
  which role.
- [Sentinel](sentinel.md#run-kinds) - the run kinds and `stronger_coder`.
- [Shared boards](shared-boards.md#model-rows) - rows stay on their instance.
- [Configuration](configuration.md) and `config.yaml.example` - every key
  above with its env name.
- The `contextmatrix-agent` repository: `docs/model-selection.md` (the walk
  seat by seat) and `docs/orchestrator.md` (the position rules); the
  `contextmatrix-protocol` repository's `selection` package holds the shared
  Claude Code check.
