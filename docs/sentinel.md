# Sentinel

Sentinel is the healing controller inside ContextMatrix. It exists to run,
without a human, the loop a person runs today when an autonomous card gets
stuck: find out why, fix the card and rerun it, and only for card runs this
instance launched. It lives in `internal/sentinel` as a level-triggered
controller, built like the playbook runner. A pass advances the heals in
progress, opens heals for stopped runs and derives Sentinel's status (see
[One pass](#one-pass)). A heal that reaches `apply` writes its fix and reruns
the card (see [Applying a fix](#applying-a-fix)); one at `usage_wait` reruns
the card once the usage limit resets (see
[Usage-limit reruns](#usage-limit-reruns)). A heal whose rerun ends settles
and charges what the rerun cost (see [Settling a rerun](#settling-a-rerun)),
and a healed one forwards its fix to the unstarted cards of its playbook run
that share the cause (see [Fix forward](#fix-forward)). The status callback
hands the controller run kinds' results, which it records and charges.

While `friction` is on, Sentinel routes the friction findings its runs report
to outputs - friction cards, card notes and one standing guidance PR per
project, written by the agent's `guidance_pr` run kind (see
[Routing findings](#routing-findings) and [Standing PR](#standing-pr)). With
`analyse_every_run` on as well (it is off by default), it also analyses every
finished run for findings (see [Analyses](#analyses)).

While `enabled` and `ecosystem` are on, it also routes the ecosystem findings
held so far, to a friction card in ContextMatrix's own project or to a drafted
issue (see [Ecosystem issues](#ecosystem-issues)). The switch is independent of
`friction`.

## Settings

The switches, caps and threshold live in one row of the `sentinel_settings`
table in ops.db. With no row, the defaults apply. Every pass rereads the row,
so a change needs no restart. `PutSentinelSettings` validates before it writes
and records the time and the writer; invalid settings store nothing. A save
that turns `enabled` or `healing` on marks every undecided run decided in the
same transaction, so switching on starts fresh: a run launched before then,
stuck or still going, is left for a human to Run. A save that turns analyses
on (`enabled`, `friction` and `analyse_every_run` all on) likewise marks every
run `analysis_queued`, so only runs launched afterwards are analysed. Turning
`ecosystem` on starts nothing fresh: findings held while it was off are routed.

| Setting                   | Default | Valid range          | Read by                                                        |
| ------------------------- | ------- | -------------------- | -------------------------------------------------------------- |
| `enabled`                 | off     |                      | The controller: off reports `off` and reads nothing else       |
| `healing`                 | on      |                      | The pass: off opens no heal, dispatches nothing, reruns nothing and forwards no fix; open heals still close, park and settle |
| `friction`                | on      |                      | The run-kind intake: off stores no new findings; those already stored stay shown |
| `daily_cap_usd`           | 20.00   | 0 to 10000           | The budget gate on the endpoint channel                        |
| `investigate_ceiling_usd` | 2.00    | above 0, at most 100 | The investigate run's `max_cost_usd`                           |
| `headroom`                | 0.85    | above 0, at most 1   | The budget gate on Claude Code, as a utilization fraction      |
| `analyse_every_run`       | off     |                      | The analysis queue; analyses run only while `enabled`, `friction` and this are all on |
| `analyse_ceiling_usd`     | 1.00    | above 0, at most 100 | The endpoint channel's analysis `max_cost_usd`                 |
| `ecosystem`               | off     |                      | Ecosystem routing: off leaves ecosystem findings `held` and keeps the issue link off the card view; it routes while `enabled` and this are on, whatever `friction` is |

Numbers must be finite.

The analysis gate also reads `daily_cap_usd`, at half, and `headroom`, and on
Claude Code an analysis's `max_cost_usd` is `investigate_ceiling_usd` (see
[Analyses](#analyses)).

## The controller

- `main.go` builds the controller only when an agent backend is configured,
  starts it after the router, and joins it in shutdown phase 4 with the
  playbook walkers.
- One goroutine runs a pass at start, then one per wake-up: the 30-second
  tick, a bus event of type `worker.*`, `card.stalled`, `card.updated`,
  `card.state_changed`, `llm_channel.changed` or `playbook.updated`, or
  `Controller.Nudge`. Nudges that arrive during a pass coalesce into one.
- Level-triggered: a pass decides from durable state, never from the event
  that woke it. Wake-ups only shorten the wait, so a dropped event or a
  restart is covered by the next pass.
- A pass that panics is logged with its stack and recovered; a pass whose read
  fails is logged. Either leaves the last landed pass's status, and the next
  wake-up tries again. A pass keeps the settings it read before anything else
  can fail, so a switch turned on reads as on even while passes fail.
- When the status a pass derives differs from the last one published, the
  controller publishes `sentinel.changed` with an empty project and no data.

### Budget gate

The gate uses the agent's effective LLM channel mode: the current mode, or
`endpoint` when the agent does not support `claude_code`.

- **Endpoint:** open while today's Sentinel spend on the endpoint channel
  (its ledger rows since 00:00 UTC, settled heal reruns included) plus what
  work in flight may still charge is below `daily_cap_usd`, else
  `daily cap reached`. Work in flight is each endpoint run kind in flight, at
  its ceiling, and each heal rerun still going on the endpoint, at its cost so
  far (the card's cost with its subtasks', less the cost base taken at the
  relaunch). The pass decides the gate for each heal in turn and counts a run
  kind's ceiling as soon as it sends one. A dispatch is admitted while the
  counted spend is below the cap, so the last one admitted can take the total
  up to one ceiling over it. A rerun reserves nothing at launch and counts only
  what it has cost so far, so it is bounded by the card's own budget, and one
  started under the cap can finish over it. Usage with no price adds nothing,
  so the cap is not applied to it; the ledger row says so (see [Spend](#spend)).
- **Claude Code:** cost does not count. Open while every stored subscription
  window whose reset time is still ahead has a status other than `rejected`
  and a utilization below `headroom`, else
  `waiting for subscription headroom`. A window whose reset time has passed
  counts as reset.

Analyses have their own gate, `analysisGate` (`gate.go`): on the endpoint
channel it is open while the counted spend is below half of `daily_cap_usd`,
and on Claude Code it is this gate's headroom rule (see
[Analyses](#analyses)).

## The run row

`card_run_modes` in ops.db holds one row per card: the last run this instance
launched for it. Every launch (a UI or REST Run, MCP `run_card`, a playbook
step, Sentinel's rerun) replaces the row and records:

| Column          | Value                                                                                                     |
| --------------- | --------------------------------------------------------------------------------------------------------- |
| `mode`          | The LLM channel mode the run started in                                                                   |
| `started_at`    | The launch time, in nanoseconds                                                                           |
| `edit_snapshot` | sha256 hashes of the title, verify, autonomous flag, body intro and each H2 section (`board.TakeEditSnapshot`) |
| `autonomous`    | The card's `autonomous` flag at launch                                                                    |
| `origin`        | `rest`, `mcp`, `playbook`, or `sentinel` for Sentinel's rerun of a card outside a playbook run (inside one, the playbook step's `playbook`) |
| `attempts`      | Heal reruns, at most `MaxHealAttempts` (2): Sentinel counts one before each rerun from `apply`; a `rest` launch, or a launch over a row that started before the card was created, resets it to 0, every other launch keeps it |
| `usage_reruns`  | Usage-limit reruns, at most `MaxUsageReruns` (3): Sentinel counts one before each rerun from `usage_wait`; reset and kept like `attempts` |

A launch also clears `run_id`, `stop_cause`, `stopped_at`, `human_stop`,
`decided`, `analysis_queued` and `ended_at`, which fill in as the run goes:

- `run_id` comes from the first `running` status callback that carries one,
  while none is stored and the run has not stopped.
- `stop_cause` and `stopped_at` come from the first `completed` or `failed`
  status for the stored `run_id`; a cause over 64 bytes is stored as unknown
  (empty). The callback records them before it updates the card.
- `human_stop` is set by Stop and Stop All before the card reads `killed`.
- `ended_at` is set once CM sees the card's worker end.
- `decided` is set once Sentinel has looked at the run: when it opens a heal
  for it, or decides to leave it, and for every undecided run when a settings
  save turns `enabled` or `healing` on. While `healing` is on, each pass considers
  the autonomous runs not yet decided.
- `analysis_queued` is set once the run is past the analysis queue (see
  [Analyses](#analyses)).

`edit_snapshot` is refreshed after each write by the run's non-human claim
holder and after Sentinel writes a fix, so only human, unclaimed and other
system writes read as edits against it.

## Heal records

Four ops.db tables hold what Sentinel does. The pass opens heals, and the
run-kind intake records results, findings and spend on them.

- `sentinel_heals`: Sentinel's work rows, of four kinds (below): one per heal,
  for one stopped run (at most one per run start, so opening it twice returns
  the first), one per fix forwarded to another card, one per analysis of a
  settled run and one per guidance revision of a project. Opening a heal marks
  its run decided in the same transaction. A heal row holds the stage, the run
  kind in flight and its answer, the investigation and check results, the
  subtasks and siblings sent, the reasons vetting dropped the fix's section
  (see [Dropping a section](#dropping-a-section)), and the change made to the
  card; a forward row also holds the card the fix came from. `healed`,
  `rerun_failed`, `parked` and `closed` end a heal; `forward_passed` and
  `forward_failed` end a forward row.
- `sentinel_findings`: the friction findings an investigation or analysis
  reported, each with its routing state, reason, output and the project the
  output lives in (see [Routing findings](#routing-findings)).
- `sentinel_spend`: the spend ledger, one row per charge with the LLM channel
  mode it ran on, for a run kind's status its run ID, and `unpriced` when the
  charge left out usage that had no price.
- `sentinel_standing_prs`: one row per project for its standing guidance PR (see
  [Standing PR](#standing-pr)).

A run kind's terminal status is recorded on the card's row with that kind in
flight and not yet answered or failed, whatever the row's stage, and a
`guidance_pr` status on the project's revision row the same way. It charges
one ledger row: its usage, or the dispatch's ceiling when a model kind reported
none. Sentinel keeps at most one run of each kind in flight per card (see
[The heal flow](#the-heal-flow)) and one revision per project, so the status
has one dispatch to answer. A status whose run ID is already on the ledger is
a repeat, so it records and charges nothing; so does one with no such row.
Recording never moves the stage.

Every write to a heal row bumps its version, and a save carries the version it
read: one made from a stale read is refused (`ErrHealChanged`), so a pass never
overwrites an answer recorded since it read the heal. Each heal the controller
opens or saves, and each analysis row and finding outcome it writes, publishes
`sentinel.changed` with the card's project and ID; a revision row and the
standing PR record publish it with the project and no card ID. The attention
list follows every stage move.

`sentinel_heals` holds Sentinel's work rows of every kind, so every heal reader
filters by kind. A row is a `heal`, a `forward`, an `analysis` or a `revision`;
the last two never read as a heal, which keeps them out of the board mark, the
tab's heal list and `healed_today`. A binary from before analyses and
revisions does not filter by kind, so after a rollback its tab lists analysis
rows among the heals, and an analysis newer than a parked heal takes the
card's mark and its waiting-list hold away.

| Reader                | Kinds it returns  |
| --------------------- | ----------------- |
| `OpenHeals`           | `heal`            |
| `CardHeals`           | `heal`, `forward` |
| `LatestHeals`         | `heal`, `forward` |
| `HealedSince`         | `heal`            |
| `RunHeal`             | `heal`            |
| `InFlightRows`        | every kind        |
| `CardAnalyses`        | `analysis`        |
| `OpenAnalyses`        | `analysis`        |
| `OpenRevisions`       | `revision`        |
| `LastRefusedRevision` | `revision`        |
| `LastFailedRevision`  | `revision`        |
| `LastRevisedRevision` | `revision`        |
| `LastRevision`        | `revision`        |

An analysis row ends at `analysed` once its result arrives, at
`analyse_failed` when its run failed, never reported or was refused, and at
`analyse_skipped` when it is never sent (see [Analyses](#analyses)).

A revision row has no card: it is the project's, at most one at `revise` per
project. It holds the findings it packed (`sent_findings`) and the `allowed`
entries it was sent with, and ends at `revised`, `revision_stale`,
`revision_refused` or `revision_failed` (see [Standing PR](#standing-pr)).

## Reused card IDs

A card's ID is reused when its project is deleted and recreated or its
boards repo is edited, and ops.db still holds the earlier card's rows under
the same project and ID. A Sentinel record made before the card's
`created` time belongs to that earlier card and is ignored
(`board.Card.CreatedAfter`); no row is deleted. A card without a `created`
time ignores nothing.

- A launch over a run row that started before the card was created resets
  `attempts` and `usage_reruns`, whatever its origin.
- An undecided run that started before the card was created opens no heal and
  is marked decided.
- An open heal created before the card closes as for a deleted card, writing
  nothing to the card.
- A forward row on trial created before the card is neither judged by the
  card's runs nor feeds the run's cause.
- The analysis queue marks a run older than its card queued with no row; an
  open analysis row older than its card is read as for a deleted card.
- A guidance finding older than its source card has no source text for the
  revision.
- The board mark and the `analysing` mark skip a record older than its card,
  and so do the waiting-list holds. The `created` mark goes by the
  `sentinel-friction` label, not by time: a finding is stamped before its card
  exists, so its time cannot tell an earlier card. `SentinelMarks` takes the
  cards the service is enriching; `CardHolds` lists the project's cards once a
  latest heal exists.
- The card's Sentinel view (`GET /api/projects/{project}/cards/{id}/sentinel`)
  leaves out the run row, heals, analyses and findings older than the card.
- A card's park reset time (`park_resets_at`) is shown only when recorded
  after the card was created.

## Analyses

While `enabled`, `friction` and `analyse_every_run` are all on, each pass
(`analyses.go`) queues one analysis row per run that has a run ID and is not yet
`analysis_queued`. It reads the run's card and decides by `queueStep`
(`analysis.go`):

- The card is gone or was created after the run, or a human stopped the run:
  the run is marked queued and no row is stored.
- The run has not settled (`settledRun`): it waits for a later pass.
- Otherwise an `analysis` row is stored at stage `analyse`, carrying the run's
  start, its run ID and its stop cause, and the run is marked queued in the
  same transaction.

The row is keyed by run ID (one analysis row per project, card and run ID), so
a human relaunch, which replaces the card's run row, cannot lose a pending
analysis: the row stays, and the new run starts unqueued.

The switch starts fresh: turning it on marks every waiting run queued, so only
runs launched afterwards are analysed. A run that settles while it is off
stays unqueued until it is replaced by the next launch or the switch turns on.

Every pass while `enabled` is on, analyses switched on or off, then steps each
analysis row still at `analyse`, newest first, after the heals have taken their
worker slots and budget (`advanceAnalyses`, `analyses.go`). It reads the row's
card, the heal of the analysed run (`RunHeal`, by the run's start) and the
card's run row, and `nextAnalysis` (`analysis.go`) decides. The first matching
rule wins:

1. The `analyse` run is in flight: wait while its container is listed or for
   the settle grace (10 minutes) after it was sent; then end `analyse_failed`,
   marking the dispatch failed and charging its ceiling.
2. It was answered: with a result, end `analysed`; without one, end
   `analyse_failed` with the failure the intake recorded.
3. The card is deleted or was created after the row: end `analyse_skipped`.
4. The row was queued more than 7 days ago (`analysisMaxAge`): end
   `analyse_skipped`.
5. The analysed run's heal holds an investigation, which reported the run's
   friction: end `analyse_skipped`. While `healing` is on and that heal is
   still at `investigate`, wait.
6. While `healing` is on, the run has no heal and is still the card's run row,
   launched autonomous and undecided: wait, since a heal may still open for
   it. The pass considers only autonomous runs, so a run launched without
   `autonomous` never waits here.
7. Analyses are off, the analysis gate is shut, no worker slot is free, another
   analysis row of the card has an `analyse` in flight, or the agent holds the
   kind (below): wait.
8. Otherwise dispatch `analyse` (see [Run kinds](#run-kinds)). A card whose
   file alone is over 1 MiB ends `analyse_skipped` before anything is sent.

Only rule 7 waits on analyses being on, so while they are off a run in flight
or answered still finishes and rules 3 to 5 still end rows.

The analysis gate (`analysisGate`) and the analysis's `max_cost_usd`
(`analyseCeiling`, both in `gate.go`) follow the agent's effective channel:

- **Endpoint:** open while the budget gate's counted spend (today's ledger,
  work in flight and what the pass has sent) is below half of
  `daily_cap_usd`, so analyses leave the other half to heals. Each analysis is
  capped at `analyse_ceiling_usd`.
- **Claude Code:** the budget gate's headroom rule, unchanged; cost does not
  count. Each analysis is capped at `investigate_ceiling_usd`, healing's own
  per-run bound, since the agent needs a `max_cost_usd` for every model kind.

A dispatched analysis takes a worker slot and, on the endpoint, counts its
ceiling against the cap for the rest of the pass, as a heal's run kind does.
At most one `analyse` is in flight per card, so its status has one row to
answer.

An agent that does not know the kind answers `analyse` with 400
`invalid_field` `invalid kind` (`backend.ErrRunKindUnknown`). Then no `analyse`
is built or sent for 15 minutes (`noRunKindsHold`); the row stays open with no
dispatch, and nothing ends, parks or is charged, while other kinds dispatch as
usual. A refused `analyse` (any other 4xx) ends the row `analyse_failed`. An
analysis never writes its card, so none of its ends writes an activity entry.

## Run-kind results

A run kind reports once, on its terminal status, through the status callback
(`POST /api/agent/status` with `kind` set). The callback routes on `kind`
before it touches the card, so the card and its run row never see the status.

- `ValidateRunKindStatus` (`limits.go`) checks every value and size limit
  (listed in the [API reference](api-reference.md#post-apiagentstatus)). A breach is 422 and nothing is recorded.
- `Controller.RunKindStatus` (`intake.go`) records a valid status on the
  card's heal as above: the kind's result, or without one the status message,
  else its stop cause, else its worker status, as the dispatch's failure.
- Once a status is recorded, and only then, it records the usage rows'
  subscription windows (see Spend), stores the investigation's findings while
  `friction` is on, publishes `sentinel.changed` with the card's project and
  ID, and nudges the controller.
- Four kinds report: `check`, `investigate`, `analyse` (a model kind with
  findings) and `guidance_pr` (no model, no card). Every status but a
  `guidance_pr` one names its card; a `guidance_pr` status names none, its row
  being the project's. The result holds exactly the member the kind names.
- An `analyse` or `guidance_pr` result is stored as JSON on the row
  (`sentinel_heals.result`) and read back as `Heal.Analysis` or `Heal.Revision`
  by the row's dispatch kind; other rows leave both nil.
- Investigation and analysis findings share one limit check. Each is stored
  with a routing state (`state.InitialFindingState`): `guidance` and `code` are
  `queued`, `ecosystem` is `held`, every other kind is a `note`. Findings stored
  before routing existed keep an empty state and are only shown.
- A store failure is returned, so the callback answers 500 and the backend's
  retry delivers the status again. A failure after recording is logged
  instead: the retry would be a repeat.
- Recording never applies a result or moves the stage; the next pass acts on
  it (see [The heal flow](#the-heal-flow)).

## Spend

Each recorded run-kind status charges the heal's ledger one row on the LLM
channel mode its dispatch ran on, once per run ID (`spend.go`):

- A Claude Code row (`cost_basis: subscription`) is charged Claude Code's own
  figure, which the agent sends in `cost_usd`, and is never priced from a
  rate; a row without a figure charges nothing. It is never unpriced: it
  charges the `claude_code` ledger, which the daily cap does not read.
- An endpoint row (any other `cost_basis`) is charged its gateway cost
  (`cost_usd`) when the gateway reported one, else the estimate from the
  gateway's published price in CM's model catalog (`CardService.PriceTokens`),
  the same rule card runs and chats use. A published price of 0 is a price, so
  a free model charges $0. A row with tokens and neither a cost nor a price
  charges nothing and marks the status's ledger row `unpriced`: the charge,
  the heal's `spend_usd` and the daily cap leave that usage out.
- An `investigate` or `analyse` status with no usage is charged the
  dispatch's ceiling, so the daily cap never under-counts a run that died
  before it reported; that row is not unpriced. `check` and `guidance_pr` run
  no model.
- A Claude Code row's `subscription` windows are recorded as `report_usage`
  records them, so the budget gate reads current windows.
- Nothing reaches the card's own token usage or cost.

A heal's rerun is an ordinary card run, so its cost is on the card. When the
rerun settles, the heal's ledger is charged one row for it (see
[Settling a rerun](#settling-a-rerun)), so on the endpoint channel heal reruns
count toward `daily_cap_usd`; while it is still going, the budget gate counts
its cost so far. The card's cost leaves out its usage with no price, so that
row is `unpriced` when the rerun added some: when the card's unpriced tokens
(the four token counts of its own and its direct subtasks' `unpriced` buckets
that carry no cost) now exceed the count taken at the relaunch. A ceiling
charged for a run kind that never reported is never `unpriced`.

A heal or analysis reads `unpriced` when any of its ledger rows is, and the
status's `unpriced_today` when a row of the endpoint ledger since 00:00 UTC is
(see [Status](#status)).

## Status

`Controller.Status` summarizes the last pass that landed as of the moment it
is asked, under the settings a pass last read, so a controller whose passes
stopped landing, or have not landed since it started, reads as not running.
`NotRunningStatus` is the status of a server with no controller. The first
matching state wins:

| State         | Reason                                                     | When                                                                  |
| ------------- | ---------------------------------------------------------- | --------------------------------------------------------------------- |
| `off`         |                                                            | `enabled` is off                                                      |
| `not_running` | `no execution backend`                                     | Sentinel is on and no agent backend is configured, so no controller exists |
| `not_running` | `controller stopped`                                       | No pass has landed for more than three ticks (counted from the start when none has) |
| `watching`    |                                                            | Sentinel was switched on after the last pass that landed, within those three ticks |
| `paused`      | `the agent has no run kinds`                               | The agent answered a run kind with 404 in the last 15 minutes         |
| `paused`      | `daily cap reached` or `waiting for subscription headroom` | The budget gate is closed                                             |
| `working`     |                                                            | At least one heal is in progress, or an analysis is in flight         |
| `watching`    |                                                            | Otherwise                                                             |

The status also carries `enabled`, `mode` (the agent's effective mode, empty
while Sentinel is off or has no controller), `daily_cap_usd`, `headroom`, and
on Claude Code the `windows` that have not reset. `healing` counts the heals
still open after the pass, `analysing` the analyses in flight after it,
`healed_today` the cards whose heal reached `healed`
since 00:00 UTC, `spent_today_usd` the endpoint ledger since 00:00 UTC, and
`unpriced_today` whether a row of that ledger left out usage that had no price,
so the daily cap was not applied to it; a pass reads the spend before it acts,
so a charge it makes shows on the next.
The gate also counts work in flight, so the status can read
`daily cap reached` while `spent_today_usd` is still below the cap.

## Run kinds

A run kind is a sandboxed agent run Sentinel dispatches for one card (for
`guidance_pr`, one project) through
the agent's `POST /run-kind` ([remote execution](remote-execution.md#post-agent_urlrun-kind)).
It gets no MCP key, so it cannot write the board, and it reports only on its
terminal status (see Run-kind results). The pass dispatches one when the heal
flow or the analysis flow (see [Analyses](#analyses)) says so, and
`guidance_pr` when a project's revision does (see [Standing PR](#standing-pr)).

Every run kind's payload starts from the same base, filled by
`backendHandlers.runKindBase` (`internal/api/backend_runkind.go`; for
`guidance_pr`, `guidanceBase`), which the router hands the controller:

- the project's repository and worker image, and the card's base branch;
- a git token for the repository with contents read only
  (`GenerateRepoReadToken`), minted from the project's credential binding and
  failing closed as a launch does. A PAT cannot be narrowed, so a PAT install
  sends the PAT. The token carries no expiry: the run clones once;
- `guidance_pr` alone gets a write token instead (`GenerateRepoPRToken`):
  contents and pull requests write on that one repository for an App install,
  the PAT unchanged for a PAT install. No model runs in that kind. A mint the
  installation refuses leaves the revision unsent;
- for `investigate` and `analyse`, the model, selection context and LLM
  endpoint a card launched now would get (`chooseModel`, shared with
  `launch`), and the mode that endpoint belongs to. The selection carries all
  three model rows of that channel, the run kind using the orchestrator row,
  and lists the card's pins among its models like a card trigger (see
  [remote execution](remote-execution.md#post-agent_urltrigger)). A selection
  too large to send leaves the run kind unsent, as a credential failure does.
  `check` runs no model and gets none of them.

| Kind          | Sends                                                                                                                                                                                                                       |
| ------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `investigate` | `max_cost_usd` = `investigate_ceiling_usd`; the stopped run's ID and stop cause (none for `stalled` and `unknown`); the card file; its verify resolved card over project as the fix checks resolve it (`resolved`: a card verify with no content inherits the project's); its subtasks' card files; its unstarted siblings' card files; `stronger_coder`, always sent: `true` when the heal's cause is `verify_parked` or `review_parked`, the card has no `model_coder` pin (a pin of only whitespace counts as none) and the selection's coder row has more than one entry, else `false` (`strongerCoder`). It is a hint: CM sees neither the agent's position in that row nor whether a pin applies on the channel, so `true` means a stronger coder may be left, and which coder a rerun gets is the agent's decision |
| `check`       | A trial of the verify the fix leaves, resolved as the card will store it (none when the fix keeps verify); the card's resolved verify command in force today; the fix's `## Sentinel` text                                    |
| `analyse`     | `max_cost_usd` = `analyse_ceiling_usd` on the endpoint, `investigate_ceiling_usd` on Claude Code; the settled run's ID and stop cause (none for `stalled` and `unknown`); the card file; its verify resolved as for `investigate`; its subtasks' card files |
| `guidance_pr` | No card ID, no base branch (the remote default), no model and `max_cost_usd` 0; the project's repository and worker image and the write token, filled by `guidanceBase` (`internal/api/backend_runkind.go`); the section, `expect_head`, `allowed`, title and body of the project's revision (see [Standing PR](#standing-pr)) |

Siblings are the cards of the playbook run holding the card, when that run is
active on this instance: card entries in the same project that are incomplete,
in `todo`, vetted (an imported card no human vetted is never sent), with no
worker status, other than the card itself, in entry order.

The agent refuses a body over 1 MiB, so the investigate payload is filled in
order: the card, then subtasks, then siblings, while the encoded payload stays
at or under 1 MiB. The first file that does not fit ends both lists. The heal
records the subtask and sibling IDs sent, since a fix may retire only a
subtask the investigation saw. A card whose file alone does not fit is not
dispatched and the heal parks. The `analyse` payload is filled the same way
with the card, then its subtasks; a card whose file alone does not fit ends the
analysis `analyse_skipped`.

`dispatch` (`dispatch.go`) records the dispatch on the row (kind, mode,
ceiling, time) before it sends, so a run the agent starts is always on
record. The backend client sends a run kind once and never retries it, so the
agent is never asked for the same dispatch twice. A save refused because the
row changed since it was read sends nothing. Only a definite answer that
started nothing clears the dispatch:

| Agent answer                       | Effect                                                                                                    |
| ---------------------------------- | --------------------------------------------------------------------------------------------------------- |
| 404, the agent has no run kinds    | The dispatch is cleared, and nothing is dispatched for 15 minutes; the status reads paused meanwhile      |
| 400 `invalid_field` `invalid kind`, the agent does not know the kind | The dispatch is cleared, and that kind is not dispatched for 15 minutes; the row stays open, and nothing parks or is charged |
| 429 or 503, busy                   | The dispatch is cleared; a later pass retries                                                             |
| Another 4xx, refused               | The dispatch is cleared and the heal parks; an analysis ends `analyse_failed`, a revision `revision_failed` |
| A transport error or other failure | The agent may have admitted the run, so the dispatch stays on record and the error is logged: it is answered when the run reports, or the settle grace parks the heal (an analysis ends `analyse_failed`) with its ceiling charged; a revision ends `revision_failed`, with no ceiling to charge. Clearing it could lose the run's spend and send a second run |

A run kind takes one of the agent's `max_concurrent` worker slots and must
leave one free for card runs: `roomFor` (`gate.go`) allows a dispatch only
while `running_containers + 1 < max_concurrent`.

## The cause table

`causeTable` in `internal/sentinel/causes.go` maps each cause to a response.
A new cause is one row in `causes.go` plus its test row. A key the table lacks
(a newer agent's stop cause) reads as `unknown`. The pass opens each heal by
its cause's row (see [One pass](#one-pass)).

| Cause                                                                                                   | Response           | Park reason                                         |
| ------------------------------------------------------------------------------------------------------- | ------------------ | --------------------------------------------------- |
| `toolchain_missing`, `verify_parked`, `empty_subtask`, `max_turns`, `context_limit`, `review_parked`    | `investigate_fix`  |                                                     |
| `review_cap`                                                                                            | `park`             | `review rounds used up`                             |
| `usage_limit`                                                                                           | `usage_rerun`      |                                                     |
| `forward_fix_failed`                                                                                    | `park`             | `a fix Sentinel forwarded to this card did not hold` |
| `budget_exceeded`                                                                                       | `park`             | `budget exceeded`                                   |
| `no_model`                                                                                              | `park`             | `no model available`                                |
| `split_overflow`                                                                                        | `park`             | `the split overflowed`                              |
| `gates_parked`, `error`, `shutdown`, `timeout`, `infrastructure`, `killed`, `ended`, `stalled`, `unknown` | `investigate_park` |                                                     |
| `done`, `human_stop`                                                                                    | `ignore`           |                                                     |

`stalled`, `unknown`, `human_stop`, `review_cap` and `forward_fix_failed` are
CM's own keys; the rest are the stop causes the backend reports. The rows for
`toolchain_missing` and `verify_parked` also set `VerifyStopped`: verify
stopped the run, so only their fixes may change the verify command (see
[The fix checks](#the-fix-checks)).

### Triggers

`causeKey` (`internal/sentinel/trigger.go`) names a run's cause once it has
settled:

- A stalled card is `stalled`.
- A card whose worker is queued or running is not settled.
- Otherwise the run is settled when its terminal status arrived (`stopped_at`),
  or, without it, once the card has gone unwritten for the settle grace (10
  minutes, `backend.StaleWorkerGrace`) or the grace has passed since CM saw the
  worker end (`ended_at`). So a run whose terminal status never matched its
  run ID settles too, as `unknown`. The agent parks a card before its
  container exits, so a parked card waits for the callback's stop cause.
- A human Stop is `human_stop`. `review_parked` on a card with 7 or more
  review attempts (`board.MaxReviewAttempts`) is `review_cap`. Any stop but
  `done` or `usage_limit` on a card whose forwarded fix is still on trial and was forwarded
  before the run started is `forward_fix_failed`. An empty cause is `unknown`;
  otherwise the cause is the stop cause.

`eligible` says whether Sentinel may act on a settled run: the run was launched
autonomous, and the card is not finished, does not need vetting, is not
claimed, and is not claimed by another instance.

## The fix checks

A fix is vetted by plain functions in `internal/sentinel`, each taking a
`fixContext` and returning its violations (none means it passes). The section
checks, `checkSection` and `checkText`, judge only the fix's `## Sentinel`
section and sit in their own list, `sectionChecks`, which heals and forwards
both run. `vetFix` runs `healChecks`, then `sectionChecks`, and tags each
violation with whether a section check found it; `vetForward` runs
`forwardChecks`, then `sectionChecks`, and concatenates the violations. A new
check is one function in one of `checks.go`'s lists. The pass runs
`checkEdits` on every open heal and, at stage `apply`, `vetFix` and then
`trimFix` (see [Dropping a section](#dropping-a-section)); fix forward runs
`vetForward` on each card it forwards to (see [Fix forward](#fix-forward)).

| Check          | Refuses                                                                                                  | Lists                |
| -------------- | -------------------------------------------------------------------------------------------------------- | -------------------- |
| `checkShape`   | A fix that sets no field, or retires an ID the investigation was not sent                                | heal, forward        |
| `checkSection` | Any section on a card whose body ends inside a code fence by the parser's own fence tracking (`the card ends inside a code fence`, `board.EndsInFence`), and a section whose write would change the card's sections (`section would change the card's sections`): the body the writer sends (`writtenBody`: the section's headings demoted, then upserted into the card's body), with one more section appended after it under a heading derived from the section's sha256 (`probe-` and 16 hex characters, so the section cannot forge it), must read by `board.BodySections` as the card's own headings, then `Sentinel` when the card had none, then the appended one, in that order. On a body that ends outside a fence, the demoted text is read in the fence state it was demoted in and holds no heading, so the section cannot create, hide or swallow a section; a fence it leaves open hides the appended one and is refused. H2 lines are not refused, they are demoted on write | section              |
| `checkRetire`  | Retiring a subtask that is not this card's, is not in `todo`, is claimed, or has a queued or running worker, or retiring any subtask once a subtask of the card has started (`cannot re-split: subtasks have started`) | heal              |
| `checkEdits`   | Any change since launch: `title edited`, `verify edited`, `autonomous changed`, `intro edited`, `section "X" edited`, `added` or `removed`; no launch snapshot is also refused | heal |
| `checkVerify`  | A verify change that adds an env name (`adds env NAME`), drops the command (`removes the verify command`), changes the command for a cause verify did not stop (`changes the verify command, which did not stop the run`) or to one the check run kind did not list as a candidate (`command not declared by the repo`), was never trial-run (`verify not trial-run`), whose trial did not finish (`trial run: <trial>`), or that the card service would refuse, such as a command over one line or a timeout over 7200 seconds (`verify <rule>`, from `service.ValidateVerifyConfig`) | heal, forward |
| `checkText`    | A fix with a `## Sentinel` section when the check run kind did not run (`text not checked`), or when it reports text absent from the repo that is also absent from the card's human-written title and body (`introduces <entry>`) | section |

The verify rule compares the card's resolved verify (card over project) with the
fix's resolved verify (a fix verify with no content, such as an empty env list, is stored as none, so the card inherits the project's). Commands are compared line by line (blank lines ignored, a newline is significant), each line by whitespace-separated
fields, so an unchanged command needs no candidate. The command may change only
when the heal's cause is `toolchain_missing` or `verify_parked`, the causes where
verify stopped the run, and then only to a candidate; a forward is judged by the
cause of the heal its fix came from. For any cause the timeout may change and
env names may be removed, never added. The text
check reads the title, the intro and every section but the card's own
`## Sentinel` section and the sections agents write (`agentHeadings` in
`check_text.go`: `## Plan`, `## Review Findings` and the other headings the
agent's orchestrator and CM's workflow skills write, a `(Round N)` suffix
aside), so text Sentinel or an agent wrote earlier never whitelists new text.
A section a human wrote under one of those headings is not read either.

### Dropping a section

`trimFix` (`trim.go`) decides, from the tagged violations, what vetting at
stage `apply` makes of a heal's fix:

- No violations: the fix applies as it is.
- Every violation comes from a section check, the fix's verify changes the
  card's in force, and it retires no subtask: the section is dropped. The fix
  applies without it, so only the verify change is written, and the heal
  records the section checks' violations as the reasons (`dropped`). Nothing
  is refused. `verifyChanges` (`check_verify.go`) compares the verify as
  `checkVerify` resolves it: the command by the verify rule's line and field
  comparison, the timeout, and the set of env names.
- Anything else refuses the fix with every violation, and the heal parks
  (rule 9 of [the heal flow](#the-heal-flow)): any violation from another
  check, a fix that retires subtasks, and a fix with a section and no verify
  change, which would have nothing left to apply.

The pass puts the trimmed fix on the heal in place of the investigation's, so
the write at `apply`, a later pass's checks and fix forward all read that one
fix. The heal's next save, guarded on its version like every other, stores
the fix and the reasons. `dropped` is vetting's outcome: the verify change is
written only when the heal goes on to apply, and a heal that parks or closes
in the same pass keeps the reasons with nothing written. The section did not change, so the rerun resumes
(see [Applying a fix](#applying-a-fix)). A forward is never trimmed:
`vetForward` refuses a section its target fails.

## The heal flow

`nextStep` (`internal/sentinel/heal.go`) decides one open heal's next step
from what a pass read: the heal, the card, the card's run row, the `healing`
switch, the budget gate, whether a worker slot is free, whether the in-flight
run kind's container is listed, the run kinds the card's other heals still have
in flight, the edit check's violations and, at stage `apply`, the fix checks'
violations when `trimFix` refused the fix. It reads no clock and does no I/O. The
pass calls it for every open heal.

A step is to wait, dispatch a run kind, advance to a stage, apply the fix,
rerun after a usage limit, park or close with a reason, or settle a rerun. The
first matching rule wins:

1. **Stage `rerun`** (the card still exists): until a run starts at or after
   the relaunch, wait, and park once 10 minutes have passed
   (`relaunchGrace`). A run that started since with an origin a rerun never
   has (a UI or REST Run, or `run_card`; a rerun's is `sentinel` or
   `playbook`) closes the heal, since a human or another run took over: it
   is neither settled nor charged. While the worker is queued or running,
   wait. A card in `done` settles `healed`. Otherwise, once the run settles
   (`causeKey`), a `done` stop settles `healed` and any other stop
   `rerun_failed`, except a human's Stop (`human_stop`), which settles `closed`
   as a takeover: the rerun did not fail, but its cost is charged. The rerun
   holds the card's claim and worker, so no later
   rule applies to it. This holds for a rerun from `apply` and from
   `usage_wait` alike.
2. The card is deleted or was created after the heal, `done` or `not_planned`:
   close.
3. A worker is queued or running, the card is claimed, or the run row is a
   newer run than the one the heal follows: close, since a human or another
   run took over.
4. The edit check found changes since launch: park, naming them.
5. A run kind is in flight (sent, neither answered nor failed): wait while its
   container is listed or for the settle grace (10 minutes) after it was
   sent; then park, with the dispatch's ceiling marked to be charged.
6. `healing` is off: wait.
7. **Stage `investigate`:** dispatch `investigate` while the budget gate is
   open, a worker slot is free and no other heal of the card has an
   `investigate` in flight, else wait. An answer without a result
   parks with the failure the intake recorded. A cause whose response is
   `investigate_park` parks with the diagnosis. Otherwise a `card` diagnosis
   with a fix advances to `check` when the fix has a section or verify, else
   to `apply`; `model` advances to `apply` holding no fix (`healFix` ignores
   any fix a diagnosis other than `card` carries), so the card reruns
   unchanged and the agent picks the rerun's coder. The investigation's
   `stronger_coder` is only a hint for that diagnosis: `true` for a
   `verify_parked` or `review_parked` stop on a card with no `model_coder` pin
   and a coder row of more than one entry, `false` otherwise (see
   [Run kinds](#run-kinds)); `environment` and
   `ecosystem` park with the diagnosis; anything else parks.
8. **Stage `check`:** dispatch `check` while a worker slot is free and no
   other heal of the card has a `check` in flight; it runs no model, so the
   budget gate does not hold it. An answer without a result
   parks with its failure; a result advances to `apply`.
9. **Stage `apply`:** park when the fix checks refuse the fix (a fix only the
   section checks refuse applies without its section, see
   [Dropping a section](#dropping-a-section)) or the card has used its 2 heal
   attempts; wait while the budget gate is shut; else apply.
10. **Stage `usage_wait`:** park when the card has used its 3 usage-limit
    reruns; wait until the usage limit resets (`park_resets_at`) and while the
    budget gate is shut; else rerun.

Rules 7 to 10 match only their own stage; past rule 6, a heal at any other
stage waits.

## One pass

`Controller.pass` (`internal/sentinel/pass.go`) runs on every wake-up:

1. It reads the settings. While `enabled` is off the status reads `off` and
   nothing else is read.
2. It reads the agent's effective mode, the subscription windows and today's
   spend, decides the budget gate, and reads the open heals, the open analyses
   and every row of any kind with a run kind in flight, whatever its stage. It
   lists the agent's containers once, and only while a run kind is in flight,
   and reads the agent's health once, and only while `healing` is on and a
   heal may dispatch, or analyses are on, the analysis gate is open and an
   analysis is not yet sent. A failed listing counts every run kind as listed,
   so none parks on it; a failed health read leaves no worker slot free.
   Step 7 may read the health later in the pass, for a revision.
3. It fails the run kind of each finished row, of any kind, that can no longer
   report (its container not listed and the settle grace passed since it was
   sent) and charges its ceiling, so an open row of the card may send that
   kind again.
4. For every open heal it reads the card and the run row fresh, runs
   `checkEdits` against the launch snapshot and, at stage `apply`, `vetFix` on
   a `card` diagnosis's fix, so a retire-only fix that skipped the check run
   kind is still vetted, then `trimFix`, which drops a section only the
   section checks refuse. Every heal is read before any acts, so the budget
   gate counts every rerun's cost so far. Then, heal by heal, `nextStep`
   decides and the pass dispatches, advances the stage, parks or closes. A run
   kind it sends takes a worker slot and counts its ceiling against the daily
   cap for the rest of the pass. At `apply` it writes the fix and reruns the card, at
   `usage_wait` it reruns the card to resume, and at `rerun` it settles the
   heal once the rerun ends, forwarding a healed heal's fix.
5. While `healing` is on, it considers every undecided run whose card has no
   open heal (`consider.go`). A run that has not settled waits, unless its card
   is finished: such a run is marked decided at once. One that is not eligible, or
   whose cause is ignored, is marked decided. Otherwise a heal opens at
   `investigate` (either investigate response) or `usage_wait`, or parked at
   once: for a `park` row with its reason, for `investigate_fix` once the card
   has used its 2 heal attempts, and for an investigation of a run with no run
   ID, which left no log. Then it judges the fixes forwarded to the run's card
   (see [The circuit breaker](#the-circuit-breaker)).
6. While analyses are on, it queues an analysis row for every settled run;
   then, on or off, it steps every open analysis (see [Analyses](#analyses)).
7. While `friction` is on, it routes the queued findings (see
   [Routing findings](#routing-findings)), then reads each project's standing
   PR (see [Standing PR](#standing-pr)). While `enabled` and `ecosystem` are
   on, `friction` on or off, it routes the held ecosystem findings (see
   [Ecosystem issues](#ecosystem-issues)). Then, `friction` on or off, it steps
   each project's guidance revision: one in flight or answered finishes, and a
   new one goes out only while `friction` is on.
8. It records the status.

A heal whose read or step fails is logged and decided again on the next pass.
A pass that advanced a heal, opened one, or found one written since it read it
(a run kind's status arrived) or its card written since it read the card (the
guarded fix write was refused) nudges once, so the next step is decided at
once. A pass acts only on the heals still open, so a run kind's result that
arrives after its heal parked or closed is recorded and charged, never applied.

A run kind that never reported parks its heal; the same save marks the
dispatch failed, and the dispatch's ceiling is then charged. A finished row's
run kind that never reported, such as a parked or closed heal's, is marked
failed and charged its ceiling the same way, keeping the row's stage. A late
report matches no dispatch, so the ceiling is the only charge, except when an
open row of the card has sent the same kind again since the expiry. The
agent's 202 carries no run ID, so such a late report can answer that new
dispatch instead.

### Activity entries

A heal writes its activity entries on its card, as `system:sentinel` with
action `sentinel`, cut to the card service's 2000-byte limit:

- once it has rerun the card from `apply`, `Sentinel <what it changed>;
  rerunning fresh, attempt N of 2` (`rerunning to resume` for a resumed
  rerun), naming an updated `## Sentinel` section, a changed verify, the
  retired subtasks, that its proposed `## Sentinel` text was not written and
  why (the section checks' violations), or that it changed nothing on the
  card;
- once it has rerun the card from `usage_wait`, `Sentinel rerunning to resume
  after a usage limit, usage-limit rerun N of 3`;
- when it parks, `Sentinel left this for a human: <reason>`. A refused rerun
  parks before its rerun entry is written, so it writes only this one. A rerun
  that was launched but never starts (rule 1 of
  [the heal flow](#the-heal-flow)) has written its rerun entry, so its park
  adds a second;
- when a healed heal forwards its fix, on each card it forwarded to,
  `Sentinel applied a fix from <SOURCE>`, the healed card's ID.

Closing or settling a heal writes none on its card. The activity log carries
only those lines; the full reason and the rest of the heal's detail stay on its
`sentinel_heals` row.

### Outputs

What a heal leaves behind, and where:

- The card: the guarded fix write (verify, the `## Sentinel` section, retired
  subtasks) and the activity entries above. The section is the note a human
  reads on the card.
- `sentinel_heals`: every heal's stage, diagnosis, reasons (with why a fix's
  section was dropped) and spend, with whether the spend left out usage that
  had no price.
- `sentinel_findings`: the friction findings of an investigation or analysis,
  stored only while `friction` is on. `project_verify` findings, the project's
  CM execution setup (verify command, worker image) and re-routed guidance, are
  shown to admins only in `multi` mode.
- Friction cards: new cards for `code` findings (see
  [Routing findings](#routing-findings)).
- Issue drafts: a `drafted` ecosystem finding's output is a new-issue link for
  `mhersson/contextmatrix`. CM never posts the issue. With an upstream project
  on the board, an ecosystem finding becomes a friction card there instead (see
  [Ecosystem issues](#ecosystem-issues)).
- The board mark (`marks.go`) and the card's Sentinel tab, both read from the
  latest heal, and the waiting list's Sentinel parks (`CardHolds`). A parked
  mark or hold lasts until the card's next launch. A card made from a finding
  with no heal mark of its own reads `created`.
- An analysis in flight (an open analysis row whose dispatch is sent and not
  answered; one still waiting for budget or a slot is not) marks its card
  `analysing`. The mark is `working`, as is a `healing` mark at `investigate`,
  `check`, `apply` or `rerun`; a heal waiting for the usage limit is static.
  Precedence per card: a working heal wins; a parked mark and a usage-wait
  `healing` mark stay; otherwise `analysing` wins over `healed`, `edited` and
  `created`. Holds and the waiting list ignore analyses.

### Routing findings

Each stored finding starts in a state by its kind: `guidance` and `code` are
`queued`, `ecosystem` is `held`, every other kind is a `note`, and rows stored
before findings had states keep an empty state. While `friction` is on, each
pass routes the `queued` findings oldest first (`routeFindings`,
`outputs.go`; the decisions are the pure `routeGuidance` and `routeCode` in
`route.go`). A finding is written only when its state or reason changes, so a
finding held by the daily limit is not rewritten every pass. A project that
cannot be read leaves its findings queued.

- A finding that holds one of CM's secret values (8 bytes or more) in its
  title, text or evidence is `dropped` with the reason `holds a secret`.
- A `guidance` finding with no text is `dropped` with the reason
  `has no text`, since no section can carry it.
- Guidance is project knowledge only. A `guidance` finding whose title or text
  names CM (`Sentinel`, `ContextMatrix`, `worker image`, `agent run` or
  `the worker`, matched as whole words or phrases, ignoring case, so
  `sentinels` and `coworker` do not match) is re-routed instead of proposed:
  its kind becomes `project_verify` and its state `note`, with the reason
  `re-routed: mentions CM`, so it is shown to admins only in `multi` mode and
  never reaches the PR. It is checked after the secret and no-text rules and
  before the duplicate rule, and is never a duplicate of, or a duplicate
  source for, another finding.
- A `guidance` finding is a `duplicate` of an earlier guidance finding of the
  project that is `pending`, `proposed`, `merged` or `rejected` when their texts
  are similar, else it becomes `pending`, waiting for the guidance PR. Similar
  means word 3-shingles with a Jaccard of 0.5 or more, or one text containing
  the other. A finding routed earlier in the same pass counts as earlier.
- A `code` finding is a `duplicate` of a friction card (label
  `sentinel-friction`) of the project in any state but `done` when the titles
  are equal after normalisation or title and text are similar to the card's.
  A card moved to `not_planned` therefore counts as rejected. Otherwise, while
  fewer than 5 findings of the project became cards since 00:00 UTC, it becomes
  `carded` and a card is created, and its ID is the finding's output and its
  project the finding's output project. The limit counts the cards created in
  the project, whichever project's finding they came from. At the limit the
  finding stays `queued` with the reason `today's friction-card limit reached`
  and is decided again the next day.
- The friction card is created through the card service as `system:sentinel`,
  labelled `sentinel-friction`, never autonomous, in `todo`. Its title is the
  finding's title, else the first line of its text cut to 200 runes. Its type
  is `task` when the project lists it, else the project's first type, and its
  priority is `medium` likewise. Its body is the text, then a `## Evidence`
  section. Its first activity entry is `Sentinel created this card from the
  friction a run of <CARD> showed`. The text is not checked: the card is a
  proposal for a human, not an edit to a running card.

### Ecosystem issues

An `ecosystem` finding says the bug lies in ContextMatrix or its ecosystem, not
in the project. It starts `held`. Once `enabled` and `ecosystem` are both on
(`Settings.EcosystemIssues`; `friction` may be off, in which case no new
findings are stored and only those already held route), each pass routes the
held findings oldest first (`routeHeldFindings`, `ecosystem.go`). Turning the
switch on starts nothing fresh: it routes what is held. A finding is written
only when its state or reason changes, and one whose write fails is decided
again on the next pass.

- **The upstream project** of a finding is the first project by name in the
  finding's boards repo with a repository on `github.com` at
  `mhersson/contextmatrix`, ignoring case (`upstreamProject`; the boards repo
  is the composite store's `RepoOf`). A finding whose project lives in another
  boards repo, or is gone, has none, so one boards repo's text never lands in
  another. With one, the finding goes through the friction-card unit above
  against that project: a `code` finding's rules and limits apply, with the
  secret rule's `dropped`. The card is created in the upstream project,
  whichever project the finding came from, and counts against that project's
  5 cards a day. The finding is `carded` with the upstream project as its
  output project and has no link. At the limit it stays `held` with the reason
  `today's friction-card limit reached`. An upstream project that cannot be
  read leaves its findings held.
- **Without an upstream project**, the finding becomes a draft (`routeEcosystem`,
  `route.go`; the draft is `issueDraft`, `issue.go`). The checks run in order:
  - A finding holding a secret is `blocked` with the reason `holds a secret`.
    The secrets are CM's secret values plus the password of every URL the
    blocklist reads (the user when the password is empty), so a draft quoting
    a credentialed remote is blocked.
  - A finding similar (as for guidance) to an earlier `drafted` ecosystem
    finding of any project is a `duplicate` with the reason
    `like finding <ID>`; every issue goes to one repository. A `blocked`
    finding is no duplicate source.
  - Otherwise the draft is built and the content check runs, and the finding
    is `drafted` with the link as its output, or `blocked` with the reason
    `still names <words>`. The reason names the generic words, never the term.
- **The draft** is a link to `github.com/mhersson/contextmatrix/issues/new`
  with a title and a body. The title is the finding's title, else the first
  line of its text, cut to 200 runes. The body is `ContextMatrix <version>`
  (no line when the version is empty), the text, and `## Evidence` with the
  evidence when there is any. Card IDs of every project's prefix become `a card`
  and each `human:<name>` identity becomes `a user`, in both auth modes. Then
  every blocklist term is replaced, whole-word and ignoring case (letters and
  digits are word characters, so `-`, `_`, `.` and `/` bound a hit), with a
  generic word: `a project` for a project's name and display name, `a card` for
  its prefix, `a repository` for a repository's URL, owner and name, and `a host` for a
  hostname or a URL that is no repository. A name inside a longer word is left alone.
- **The blocklist** (`issueTerms`, `blocklist.go`) is built from the board
  and the config as they are when the finding is routed: each project's name,
  display name and prefix; each repository's URL, owner, name and host; the
  GitHub import owner and repo; the registry host of the project's worker
  image and chat worker image; every URL and host the config holds
  (`Config.LocationValues`); and the config's own git remotes
  (`Config.RepoURLs`). The public ecosystem is exempt: owner `mhersson`, host
  `github.com`, and the repositories `contextmatrix`, `contextmatrix-agent`,
  `contextmatrix-architect`, `contextmatrix-backendkit`, `contextmatrix-chat`,
  `contextmatrix-harness`, `contextmatrix-protocol`, `contextmatrix-setup` and
  `contextmatrix-vendorkit`. A project's name and display name drop the runes
  that are no letter or digit from their ends, so `Acme Inc.` also matches
  `Acme Inc's`; terms from URLs and hosts keep theirs. Credentials in
  a URL are never terms; they count as secrets (8 bytes or more, like every
  secret) and block.
- **The recheck** reads the final title and the trimmed body exactly as the
  link carries them, and blocks on any term that remains. It skips terms made
  only of words the draft writes itself (the generic phrases, the `Evidence`
  heading and the trim line), so a project named `card`, `a` or `evidence`
  still drafts.
- **The link limit** is 4500 bytes for the whole URL, because a signed-out
  GitHub redirects to its login page with the link inside it. A longer body
  is cut at whitespace, so the last kept word is whole, and ends with the
  line `_Trimmed to fit GitHub's new-issue link._`.
- **A draft is built once**, when its finding is routed, and is not rebuilt
  when the board changes later. `drafted` and `blocked` are final.
- **An investigation's `ecosystem` diagnosis** gets no draft of its own: only
  its `ecosystem` findings do.

### Standing PR

Sentinel keeps one standing guidance PR per project. CM stores only what
GitHub cannot tell it, in `sentinel_standing_prs` (one row per project, a later
revision replaces it): the PR URL, the head SHA of Sentinel's last push, the
file and when it pushed. Everything else is read from GitHub, through the
controller's `GitHub` (none wired reads nothing).

`readStandingPRs` (`standing_prs.go`) runs after routing while `friction` is on,
and reads a project's PR at most every 15 minutes, and whenever a caller forces
it. A read error is logged and keeps the old state, but counts as a read, so
an outage is retried at most every 15 minutes. The row also
keeps the last state read and when, for display and gating. `prState` names it:

- `open`: open, with the head Sentinel pushed.
- `changed_outside`: open, with any other head; a human changed the PR, so
  nothing is dispatched to it until it merges or closes.
- `merged` and `closed` (closed without merging): final; later passes skip
  the record.

Two CM instances with Sentinel on one shared board push to the same branch but
keep their own records, so neither overwrites the other's push: one whose
record names the PR reads the other's push as `changed_outside` and waits
until a human merges or closes it, and one with no record has each revision
come back `stale`. A guidance run killed after its push but before its status
arrived leaves its push unrecorded the same way, so the PR reads
`changed_outside`, or, when that push opened it, each later revision comes
back `stale`, until a human merges or closes it.

When the PR merges, `settleFindings` reads the file at the merge commit and
settles the project's `proposed` findings with the pure `mergedFates`, on each
finding's text as published (card IDs redacted with every project's prefix).
Each line is normalised (whitespace collapsed, trimmed). Lines with no letter or
digit and code fences do not count. A finding is `merged` when at least one of
its counted lines appears in the file's normalised text, so a fixed typo or a
list marker does not turn it down as long as one of its lines is kept. A
finding none of whose counted lines is left is `rejected`, and
every finding is when the merge deleted the file. A closed PR rejects every
proposed finding. A `rejected` finding still counts in dedup (see
[Routing findings](#routing-findings)), so it is never raised again.

Every pass while `enabled`, `friction` on or off, then steps every project's
guidance (`advanceRevisions`, `revisions.go`; the decisions are the pure
`nextRevision` and `attributeAbsent` in `revision.go`, and `packSection` and
`prBody` in `guidance_pack.go`). A project has at most one open revision row,
and a revision never writes a card. With no guidance base wired, or while
`friction` is off, no revision is sent. The first matching rule wins:

1. The project's revision is in flight: wait while its container is listed or
   for the settle grace (10 minutes) after it was sent; then end
   `revision_failed`, marking the dispatch failed so a late report matches
   nothing.
2. It was answered: end it by its outcome (below), or `revision_failed` with
   the failure the intake recorded.
3. `friction` is off, or the project has no `pending` guidance: nothing.
4. The PR is `changed_outside`: wait until it merges or closes.
5. Sentinel pushed to the project less than an hour ago (`pushEvery`, from the
   record's push time), or the project's newest `revision_failed` or
   `revision_stale` row ended less than an hour ago: wait. So a revision that
   fails the same way is tried at most once an hour. A refused revision pushed
   nothing and sets no push time, so its retry goes out at once (one whose
   refusal changed nothing ends failed instead, below). There is no
   daily cap: each push carries every pending finding that fits.
6. No worker slot is free: wait.
7. Otherwise send `guidance_pr` (see [Run kinds](#run-kinds)): `expect_head`
   is the record's head SHA while the PR is `open`, else empty, so after a
   merge or close the branch starts fresh from the base. `allowed` joins, in
   this order, the list of the newest `revised` row while the PR is `open`
   (the section carries the open PR's findings again) and that of the newest
   `revision_refused` row created since the last push, up to the agent's 64
   entries (`maxAllowed`).

Before it sends, the pass drops the pending findings too long for any section
(below) and packs the section from what it has already read. A pack that
holds no pending finding sends nothing and reads nothing, so a full PR costs
only the 15-minute reads. Otherwise the pass reads the PR from GitHub however
recent the last read (a merged or closed record is final and not read again),
settles the proposed findings of a PR that merged or closed, decides again on
what it shows and packs again. A failed read ends the project's revision row
`revision_failed` with `not sent: read the standing pr: <why>`, so rule 5
holds the next try for an hour. While the agent holds the kind, nothing is
read or sent.

The section is the open PR's `proposed` findings, then the `pending` ones
oldest first, each finding's text whole and trimmed, joined by a blank line, up
to 16 KiB. A finding that does not fit is skipped and the next one tried; the
rest wait for the next push. A pending finding whose text alone is over 16 KiB
as published is `dropped` with `too long for the guidance section`. A section
that holds no pending finding would propose nothing new, so nothing is sent:
pending guidance that does not fit beside a full PR waits until it merges or
closes. Card IDs are redacted to `a card` with every project's prefix in the
section and the body, and card-run branches (`cm/<card ID in lower case>`,
with any suffix) to `a card branch`, as settling compares them; project and
repo names stay.
The agent appends the section's lines as plain text at the end of the
project's instruction file, with no heading or markers, so nothing in the
file names CM.
The title is `Sentinel guidance for <project>`, with a name that would push it
past the agent's 256-byte limit cut at a rune boundary and ended in `...`. The
body is one intro line, then per finding an item with its text's first line
and, indented below it, `Evidence: ` with its evidence's first line, each cut
to 300 runes. Items stop before the body would pass the agent's 60 KiB limit
(`maxBodyBytes`), and a last line counts the findings of the section left out.

The pass opens the project's revision row with the findings it packed, or
reuses the open row that was never sent (the agent was busy, had no run kinds,
or did not know the kind), re-packed. A payload that cannot be filled, such as
a write token GitHub refuses to mint, ends the row `revision_failed` with
`not sent: <why>` as its reason, so rule 5 holds the next try for an hour; the
findings stay `pending`, and nothing falls back to another token. A dispatch
record that cannot be saved sends nothing and leaves the row open, so the next
pass tries again. The card view carries the project's newest revision row as
`guidance_revision` while it is one that ended without going out (failed,
stale or refused), so its reason can be shown (see the
[API reference](api-reference.md#get-apiprojectsprojectcardsidsentinel)). The
outcomes:

- `pushed` ends `revised`: the record takes the result's URL, head SHA and
  file, the state `open` and the push time now, and every sent finding becomes
  `proposed` with the revision's ID and the PR URL as its output.
- `unchanged` does the same but keeps the push time.
- `stale` ends `revision_stale` and stores nothing but a cleared read time and
  state, so the next pass reads GitHub, a PR recorded merged or closed and
  since reopened included; the next revision then waits out rule 5's hour.
- `refused` ends `revision_refused`. Each `absent_from_repo` entry is matched,
  ignoring case, to the sent findings whose published text holds it, each
  sent finding counting whatever its state now, so a retried end decides the
  same. An entry in such a finding's source card's human-written text (the
  title and body `checkText` reads) joins the row's `allowed` as reported
  while it holds fewer than 64 entries; each holder whose source lacks it, and
  every holder of an entry that no longer fits, is `dropped` with
  `introduces <entry>`, and the rest of the section stays. An entry no finding
  holds drops every sent finding with `refused: <entry> not traced to a
  finding`. Only `pending` and `proposed` findings are written. The row's
  `allowed` keeps the entries it was sent with, so a retry never loses one an
  earlier refusal allowed. A refusal that neither allows an entry nor drops a
  finding would be refused again the same way, so it ends `revision_failed`
  instead, with the refusal as its reason, and rule 5 holds the next try for
  an hour.

The pass that ends a revision nudges, so a refused revision's retry with the
remaining findings is decided at once.

## Applying a fix

At stage `apply` the pass decides how the card will rerun, writes the heal's
fix (`apply.go`), then reruns the card (`relaunch.go`). A heal with no route
parks before the fix is written, so the card gets only the park's activity
entry.

`applyFix` writes the fix as `system:sentinel` in one `PatchCard` guarded on
the card's `updated` and its body as the pass read it (`ExpectUpdated` and
`ExpectBody`, checked by the card service under its write lock). A board-repo
reload can change the body without changing `updated`, so the body guard is
what keeps a human edit in between from being reverted. The write holds the
body with the `## Sentinel` section upserted (`writtenBody`) when the fix
changes the section, the verify fields when the fix has them, and a cleared `phase` for a
fresh rerun. `writtenBody` first demotes every line the card-body parser reads
as a section boundary (`## ` at column 0 outside a code fence) to an H3 line
(`board.DemoteHeadings`). `checkSection` judged that same body, built by the
same function, from the card the write is guarded on (see
[The fix checks](#the-fix-checks)), so no section text that passes it can
start, hide or swallow a section, crafted or not. Whether the section changes
is judged on the section as `writtenBody` writes it. A fix whose section
vetting dropped (see [Dropping a section](#dropping-a-section)) writes only
its verify. A human edit in between, whether it moved `updated` or only the
body, refuses the write (`ErrCardChanged`); the heal stays at `apply` and the
next pass decides again, parking it when the edit check finds the edit. Any other refusal parks the
heal with `cannot write the fix: <class>` (see [Refusals](#refusals)), so a
write the card service rejects is never retried. Each subtask the fix retires
then moves to `not_planned`, one guarded write per subtask on a fresh read, so
a claim that lands first wins; a refused retire parks the heal with
`cannot retire <ID>: <class>` (see [Refusals](#refusals)). Last, the run row's
`edit_snapshot` is replaced with the written card's, so the edit check reads
Sentinel's write as no edit. A heal holding no fix (a `model` diagnosis)
writes nothing. The heal records the change: the section and verify before
and after, the retired subtasks, and fresh or resume.

A rerun is fresh, its saved phase cleared so the agent plans again from the
base branch, when the fix changed the section or retired subtasks and none of
the card's subtasks, as the fix checks read them, has started (left `todo` for
anything but `not_planned`). A fix whose section vetting dropped changes only
verify, so its rerun resumes on any card. A fix that retires subtasks once any subtask has
started is refused by `checkRetire` and parks for a human, since a re-split
needs the planner and a resume would skip it. A section-only or verify fix on
such a card resumes: the saved phase stays,
so the agent adopts the work branch with its started work and keeps its
recorded escalation and sizing, and the section reaches it as card text. A
forward decides the same way from its target's subtasks. A section that
matches the card's own, whitespace at either end aside, is no change and is
not written again.

`relaunchRoute` picks how the card reruns, from the run row's origin and the
playbook the card's active `playbook_lock` names. On either route the card
first moves to `todo` when it is elsewhere, as `system:sentinel` and guarded
on the card's `updated` as the pass read it or Sentinel's fix wrote it
(`CardService.TransitionToAs`), so a write in between refuses the move:

| Origin           | Route                                                                                                                                         |
| ---------------- | --------------------------------------------------------------------------------------------------------------------------------------------- |
| `playbook`       | Through the playbook run's Stop then Play, as `system:sentinel`, while that run is active on this instance and its current entry is the card's; else it parks. Stop kills every worker of the run's cards queued or running on this instance; with the run on the card, that is normally the card's own at most |
| any other origin | Alone: the card launches as a hand run with origin `sentinel`; while an active playbook run holds the card it parks                          |

The playbook route needs the move too: a resumed run's walker relaunches its
card only from `todo` or after a failed, killed, parked or stalled run, and a
run whose `completed` status arrived without a park leaves the card with no
worker status.

Before anything launches, `relaunch` counts the rerun on the run row and saves
the heal at `rerun` with `relaunched_at`, the card's cost with its subtasks' as
the cost base and their unpriced tokens as the unpriced base, so the rerun's
run row starts at or after `relaunched_at`. A move to `todo`, Stop or Play that
fails parks the heal with `rerun refused: cannot <step>: <class>`, and a
refused launch with `rerun refused: <launch error>`; the attempt stays counted.
Only a rerun that launched writes the rerun's activity entry. The launch is
`backendHandlers.sentinelRelaunch` (`internal/api/backend_runkind.go`), which
the router hands the controller: a hand run's checks and `launch`, with a raw
service error reduced to its sanitized class.

### Refusals

A park reason is committed with the card, so a refused write's raw error,
which can carry paths and remote URLs, is only logged (`refused.go`). The
reason names the step and one class, decided from the error:

| Class                           | Errors                                                                                                   |
| ------------------------------- | -------------------------------------------------------------------------------------------------------- |
| `the project does not allow it` | A refused transition, no transition path, or a state the project lacks                                   |
| `it changed meanwhile`          | A guarded write that lost, a claim, a deleted card, or a playbook run stopped, started or made unrunnable since the pass read it |
| `the card service refused it`   | A verify, a field length or a section patch the card service rejects                                     |
| `refused`                       | Anything else                                                                                            |

## Usage-limit reruns

A run a Claude Code usage limit stopped opens its heal at `usage_wait`. Once
the limit resets (`park_resets_at`; a card without one does not wait) and
while the [budget gate](#budget-gate) is open, so on Claude Code while every
subscription window is below `headroom`, the pass reruns the card through the
same route and steps as a fix's rerun (`usageRerun` in `relaunch.go`), with
two differences: nothing is written to the card, so the agent resumes at its
saved phase, and the rerun counts `usage_reruns` instead of a heal attempt.
A card that has used its 3 usage-limit reruns parks instead.

## Settling a rerun

Once a heal's rerun ends (stage `rerun`, rule 1 of
[the heal flow](#the-heal-flow); a run a human or `run_card` started since
closes the heal instead), `settle` (`settle.go`) saves the heal at
`healed` or `rerun_failed`, or `closed` for a rerun a human stopped, then
charges the ledger one row for the rerun:
the card's cost with its subtasks' now, less the cost base taken at the
relaunch, never below zero (`rerunCharge`), on the mode the rerun's run row
records, and `unpriced` when the card's unpriced tokens exceed the unpriced
base (`unpricedTokens`; see [Spend](#spend)). A healed heal then forwards its
fix while `healing` is on (see [Fix forward](#fix-forward)).
The stage is saved first, so a save refused because the heal changed since the
pass read it charges and forwards nothing, and the next pass settles, charges
and forwards once.

A rerun's run row is a new run, which stays undecided while its heal is open.
Once the heal settles, the same pass considers that run like any other while
`healing` is on (see [One pass](#one-pass)): a failed rerun opens the card's
next heal, parked at once when the card has used its 2 heal attempts.

## Fix forward

A fix that held on its card goes to the cards that share its cause, which the
investigation names in `forward_to` among the siblings it was sent. When a
heal settles `healed` while `healing` is on, `forward` (`forward.go`) acts
only on a `card` diagnosis with a fix and only inside the card's active
playbook run on this instance; fixing forward outside a playbook run is not done. `forwardTargets`
keeps the named cards that were sent as siblings and are still unstarted
entries of that run, by the rule the siblings were chosen by (`siblings` in
`playbook.go`): card entries in the card's project that are incomplete, in
`todo`, vetted and with no worker status. The playbook runner launches the
next entry as soon as the healed card is `done`, while Sentinel settles the
rerun only once its worker has ended, so that card has usually started and
gets no forwarded fix; it gets its own heal if it fails for the same cause.

Each target is read fresh with its project's `todo` cards. `forwardFix` drops
the subtasks the fix retires, which belong to the healed card, and
`vetForward` runs the forward checks (see [The fix checks](#the-fix-checks))
against the target's own card and its project's verify, with the healed heal's
check result: the check ran on the playbook's base branch, which every card of
the run shares. A target the checks refuse is skipped, and so is one written or
claimed since it was read. Otherwise `writeFix` writes the fix as
`system:sentinel` in one `PatchCard` guarded on the target's `updated` and body, as at
`apply` (see [Applying a fix](#applying-a-fix)), with no snapshot to refresh:
the target's own launch takes one. Each target then gets a forward row (kind
`forward`, stage `forwarded`, the source card and the change) and one activity
entry. The row's creation time is taken before the write, so every run that
can carry the fix started after it.

### The circuit breaker

A forward row is on trial (stage `forwarded`) until a run of its card that
started after it settles with a verdict. The pass considers that run like any
other (see [One pass](#one-pass)): unless the card stalled, a human stopped
the run, the review cap applies, or the run stopped `done` or `usage_limit`,
`causeKey` names the cause `forward_fix_failed` (see [Triggers](#triggers)),
whose row parks an eligible run's card for a human, and the playbook runner
holds the run on the failed card as it does on any. Then `forwardOutcome`
judges the card's rows on trial: `forward_passed` when the run stopped `done` or the card
is `done`, `forward_failed` when the cause is `forward_fix_failed`. Any other
cause (a usage limit, a human stop, a stall, the review cap) leaves them on
trial for the card's next run. The rows are judged after the run is decided,
so a run that a failed write left undecided still finds its fix on trial on
the next pass.

## Where things live

| File                                        | Holds |
| ------------------------------------------- | ----- |
| `internal/sentinel/state/settings.go`       | `Settings`, the defaults, validation and `Analyses`, whether analyses run |
| `internal/sentinel/state/state.go`          | The durable-state types: the run row (`Run`, `LaunchFacts`), launch origins, the caps, the work rows (`Heal` with its kinds and stages, `TerminalStages`, `Dispatch`, `Change`), the findings (`Finding`, the finding states, `InitialFindingState`), `RunKindReport`, and the standing PR record (`StandingPR` and its states) |
| `internal/sentinel/controller.go`           | The loop: `Start`, `Shutdown`, `Nudge`, `Status`, the panic-safe pass and the wake-up filter; the `Store`, `Channel`, `Backend`, `Cards`, `Playbooks`, `PlaybookRunner` and `GitHub` it uses, `Config` with its `Secrets`, `Locations`, `RepoURLs`, `RepoOf` and `Version` inputs, `GuidanceBase`, and the setters the router wires them with (`SetRunKindBase`, `SetGitHub`, `SetGuidanceBase`, `SetRelauncher`) |
| `internal/sentinel/pass.go`                 | One pass: read the gate's inputs, the open heals and analyses and every row with a run kind in flight; `readHealth`, the one health read a pass makes (also for a revision), and `mayDispatchAny`; `sent`, the slot and spend accounting every flow shares; expire the silent run kinds of finished rows of every kind; build each heal's view and act on its step; consider undecided runs; then the analyses, routing, the standing PRs and the revisions; record the status |
| `internal/sentinel/trigger.go`              | The pure triggers: `causeKey` (settled and cause), `settledRun`, `eligible`, and `openStage` (the stage a new heal opens at) |
| `internal/sentinel/causes.go`               | The cause table: one row per cause, `responseFor` |
| `internal/sentinel/consider.go`             | Considering undecided runs: open a heal for a settled, eligible run, parked at once or at its stage, or mark the run decided; then judge its card's forwarded fixes |
| `internal/sentinel/heal.go`                 | The pure heal flow: `nextStep` over a `healView`, one rule per stage and exit; `healFix` |
| `internal/sentinel/checks.go`               | `fixContext`, the check lists (`healChecks`, `forwardChecks`, `sectionChecks`), `vetFix` with its tagged violations, and `vetForward` |
| `internal/sentinel/check_shape.go`          | `checkShape` |
| `internal/sentinel/check_section.go`        | `checkSection`, which judges the section's write through the card's parser, and its `probeHeading` |
| `internal/sentinel/check_retire.go`         | `checkRetire` |
| `internal/sentinel/check_edits.go`          | `checkEdits` |
| `internal/sentinel/check_verify.go`         | `checkVerify`, `verifyChanges` and their resolved-verify helpers |
| `internal/sentinel/check_text.go`           | `checkText`, `humanText` (the human-written text it reads) and `agentHeadings` |
| `internal/sentinel/trim.go`                 | The pure `trimFix`, which drops a section only the section checks refuse, and `withFix`, which puts the trimmed fix on the heal |
| `internal/sentinel/apply.go`                | Applying a fix: the route first, then `applyFix` (the guarded write `writeFix`, retiring subtasks, the snapshot refresh), `freshRerun`, and `writtenBody`, the one builder of the body a section write sends |
| `internal/sentinel/relaunch.go`             | Rerunning a card: `planRelaunch` (through `activePlaybook`) and the pure `relaunchRoute`, `usageRerun`, `relaunch` (counting the rerun, rerun stage, then the move to `todo` and launch or Stop then Play, then the activity entry), `cardCost` and `unpricedTokens` (the cost and unpriced bases) and the activity texts |
| `internal/sentinel/settle.go`               | Settling a rerun: `settle` (the stage, then the charge, then a healed heal's fix forward) and the pure `rerunCharge` |
| `internal/sentinel/forward.go`              | Fix forward: `forward`, the pure `forwardTargets`, `forwardFix` and `forwardOutcome`, `forwardTo` (vet, guarded write, forward row, activity entry), and the circuit breaker's `onTrial` and `judge` |
| `internal/sentinel/playbook.go`             | The playbook run holding a card: `activePlaybook`, the project's `todoCards`, and the pure `siblings` |
| `internal/sentinel/refused.go`              | Refused writes: `refusal`, the class a park reason names, and `refused`, which logs the raw error |
| `internal/sentinel/dispatch.go`             | Reading a run kind's inputs; `dispatchInvestigate`, `dispatchCheck` and `dispatchAnalyse`; `dispatch` (record, then send, then act on the agent's answer); `endRefused`, which ends a refused row by its kind; the no-run-kinds hold and the unknown-kind hold (`holdKind`, `kindHeld`) |
| `internal/sentinel/payload.go`              | The pure run-kind payloads: `investigatePayload` and `analysePayload` under the 1 MiB cap, `checkPayload` and `guidancePayload`; `runKindStopCause`; `strongerCoder`, the investigation's `stronger_coder` |
| `internal/sentinel/intake.go`               | `RunKindStatus`: record a run kind's terminal status, its windows and findings |
| `internal/sentinel/limits.go`               | `ValidateRunKindStatus`: the run-kind status values and size limits |
| `internal/sentinel/spend.go`                | `Pricer`, `priceUsage` (what a run kind's usage costs, and whether any of it had no price) and `usageWindows` |
| `internal/sentinel/gate.go`                 | The pure budget gate and analysis gate (`analysisGate`) with an analysis's ceiling (`analyseCeiling`), what work in flight counts against the cap (`inFlightReserve`, `rerunAccrued`), the daily cap's day (`dayStart`) and the worker-slot check (`roomFor`) |
| `internal/sentinel/status.go`               | `Status`, the states and the pure summary |
| `internal/sentinel/marks.go`                | `SentinelMarks`: each card's board mark from its latest heal, or `created` for a card made from a finding; `markFor`, and `CardHolds`: whether a card is being healed or parked for a human |
| `internal/sentinel/outcome.go`              | The ends of a heal: `park` (with its activity entry, `activityText`), `parkUnreported` and, for a finished row, `failUnreported` (each with the ceiling charge), and `closeHeal`; and the writes that announce each change a Sentinel view reads: `saveStage`, `saveHeal`, `openHeal`, `queueAnalysis`, `openRevision`, `setFindingOutcome` and `putStandingPR` |
| `internal/sentinel/analysis.go`             | The pure `queueStep`, what the analysis queue does with one unqueued run, and the pure `nextAnalysis` over an `analysisView`, one rule per exit |
| `internal/sentinel/analyses.go`             | `queueAnalyses`: read each unqueued run's card, then mark it queued or store its analysis row; `advanceAnalyses`: read each open analysis's view and act on its step |
| `internal/sentinel/route.go`                | The pure routing: `routeGuidance`, `routeCode`, `routeEcosystem`, `upstreamProject` and `frictionCardInput` |
| `internal/sentinel/outputs.go`              | `routeFindings`: read the queued findings and each project's friction cards, guidance and today's count, apply the decisions and write the outcomes; `readRouting`, `createFrictionCard`, `writeOutcome` and `secrets`, which the ecosystem path shares |
| `internal/sentinel/ecosystem.go`            | `routeHeldFindings`: read the held findings and the board, then card each in the upstream project of its boards repo or draft it, and write the outcomes |
| `internal/sentinel/blocklist.go`            | The blocklist: `issueTerms` over `termSources`, `urlSecrets`, and the whole-word `redactTerms` and `namesTerm` |
| `internal/sentinel/location.go`             | `parseLocation`, which splits a URL, an scp-style remote or a bare host into the parts the blocklist uses, `public` (the public host alone or an ecosystem repository on it) and `imageHost` |
| `internal/sentinel/words.go`                | The whole-word, case-insensitive matching that `redactTerms`, `namesTerm` and `redactUsers` share: `replaceWord`, `hasWholeWord`, `wholeWordAt`, `foldAt` and `isWordRune` |
| `internal/sentinel/issue.go`                | The pure draft: `issueDraft`, `issueBody`, `newIssueURL` and `fitIssue`, which trims the body to the link limit |
| `internal/sentinel/dedup.go`                | The pure `similar`: word 3-shingle Jaccard or containment between two texts |
| `internal/sentinel/safety.go`               | `holdsSecret` and `redactCardIDs`: what keeps a secret, a card ID or a card-run branch out of published text; `redactUsers`, which keeps `human:<name>` identities out of an issue draft; `published` and `publishedText`, a finding as Sentinel publishes it, which packing and settling share |
| `internal/sentinel/standing_pr.go`          | The pure `prState` and `mergedFates` |
| `internal/sentinel/standing_prs.go`         | `readStandingPRs` and `readStandingPR`: read a due PR from GitHub, settle a merged or closed PR's proposed findings (`settleFindings`), save the state; `projectPrefixes` |
| `internal/sentinel/guidance_pack.go`        | The pure builders of the guidance PR: `packSection`, `tooLong`, `prTitle`, `prBody` (with its count line, `unlisted`) and `withIDs` |
| `internal/sentinel/revision.go`             | The pure revision decisions: `nextRevision` over a `revisionView`, and tracing a refusal (`attributeAbsent`, `withAllowed`) |
| `internal/sentinel/revisions.go`            | `advanceRevisions`: read each project's view and act on its step; `dispatchRevision` (dropping findings too long for a section, packing from the pass's view, the forced PR read, packing again, the row, the send, or ending the row failed when the read fails (`failUnread`) or its payload cannot be filled (`failUnsent`)) and `endRevision`, which does what each outcome asks and ends a refusal that changed nothing failed |
| `internal/opstore/sqlite/sentinel.go`       | The settings row and the subscription windows the controller reads |
| `internal/opstore/sqlite/card_runs.go`      | The run row, with the decided and analysis-queued marks |
| `internal/opstore/sqlite/sentinel_heals.go` | The work rows of every kind and their kind-filtered readers (heals, forwards, analyses, and revisions: `OpenRevision`, `OpenRevisions`, `LastRefusedRevision`, `LastFailedRevision`, `LastRevisedRevision`, `LastRevision`), findings (`PendingFindings`, `HeldFindings`, `DraftedFindings`, `CardFinding`, `Findings` by ID whatever the state) and the spend ledger |
| `internal/opstore/sqlite/sentinel_prs.go`   | The `sentinel_standing_prs` store methods |
| `internal/api/backend_runkind.go`           | `runKindBase`: a run kind's common payload fields and its contents-read token; `guidanceBase`: a `guidance_pr` run's payload fields and its write token; `sentinelRelaunch`: Sentinel's launch of a rerun |
| `internal/api/sentinel.go`                  | The `/api/sentinel` settings and status endpoints and the per-card view: the run, heals, analyses, findings, the project's standing PR and its newest revision when that ended without going out |
| `internal/api/sentinel_github.go`           | `sentinelGitHub`: reads a project's standing PR state and merged file from GitHub with the project's own credentials |
| `internal/config/secrets.go`                | `Config.SecretValues`: every secret the config holds, for the secret check |
| `internal/config/locations.go`              | `Config.LocationValues` (every URL and host the config holds) and `Config.RepoURLs` (its own git remotes), the blocklist's config inputs |

`internal/sentinel/state` holds only types, constants and their trivial
methods. It is a leaf, so the ops.db store imports it and nothing of the
controller. Tests sit next to each file.
