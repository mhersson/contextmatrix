# Web UI

The React frontend embedded in the ContextMatrix binary: the kanban board, the
dashboards, the global chat surface and the admin pages. This page is a feature
reference for people using the UI; execution semantics live in
[running cards](running-cards.md).

## Routes

| Route                                       | View                                                     |
| ------------------------------------------- | -------------------------------------------------------- |
| `/`, `/all`                                 | All-projects dashboard                                   |
| `/projects/:project`                        | Board. `?card=ID` opens that card's detail panel (`&tab=sentinel`: Sentinel tab) |
| `/projects/:project/settings`               | Project settings                                         |
| `/chat`, `/chat/:id`                        | Global chat surface. `/chat?new=1` opens the New Chat dialog on Chat, `?new=blueprint` on Blueprint |
| `/playbooks`                                | Redirects to `/sessions?tab=playbooks`                   |
| `/playbooks/:id`                            | Playbook detail (see [playbooks](playbooks.md))          |
| `/sessions`                                 | Sessions page. `?tab=chats`, `?tab=blueprints` or `?tab=playbooks` picks the tab; `?tab=playbooks&new=1` opens the create row |
| `/admin/users`, `/admin/credentials`        | Admin pages, `multi` auth mode only                      |
| `/admin/chats`                              | Chat administration (admin; open in `none` mode)         |
| `/admin/model-selection`                    | Model selection (admin; open in `none` mode)             |
| `/admin/sentinel`                           | Sentinel settings (admin; open in `none` mode)           |

Every view updates live from one Server-Sent Events stream per tab
(`GET /api/events`); no view polls for card changes.

## Board view

- **Columns** are the project's `states` in `.board.yaml` order. Drag a card
  between columns to transition it; a drop the board's `transitions` forbid is
  ignored. Mouse drags start after 5 px, touch drags after a 250 ms hold.
- **Card detail panel** opens on click. Tabs: Chat (only while a session is
  live), Automation, Info, Danger. `Escape` closes, `Ctrl`/`Cmd`+`S` saves.
- **Create card panel** (`n`) closes on `Escape`; once a title, body, label,
  parent, assignee, model pin, skill or mob guest is entered it asks before
  discarding.
- **Card bodies and chat messages** render as GitHub-flavoured markdown through
  an allowlist sanitizer. Allowlisted HTML renders (images over http, https
  or a relative path, `<details>`/`<summary>`, `<br>`, `<kbd>`,
  `<sub>`/`<sup>`, `<s>`/`<ins>`, definition lists, tables); scripts, styles,
  event handlers, forms and frames never become live. The one exception on a
  card (the card panel and the blueprint's Cards sheet) is a fenced code block
  whose language is `mockup`: it shows as a Show mockup button that runs the
  HTML in the sealed frame the blueprint's mockups use, sealed off from CM and
  from ordinary network access (see
  [architecture](architecture.md#model-written-mockups) for what remains). A
  mockup that declares a viewport wider than its frame
  (`<meta name="viewport" content="width=N">`, N in CSS px, clamped to 320 to
  2560) is drawn at that width and scaled down to fit the frame, never up. One
  that declares none, or a width the frame already holds (390 in a frame 740 px
  wide), shows at the frame's width, unscaled. Chat and the editor's preview
  show its source. Other tags and comments show as
  literal text, except CM's own line-start `<!-- cm:meta ... -->` machine
  markers (and the legacy `<!-- cm:tier=... -->`), which the agent strips before
  a model reads the body. Attribute values the allowlist drops are not shown.
  Bodies arrive from agents and from GitHub and Jira imports.
- **Models used** (Info tab) answers what a card cost and where it went: the
  total including subtasks; a cost bar and legend split by role (review,
  execute, plan, judge, document, gates = pr_gates + integrate, plus a hatched
  subtasks share; judge is a legacy role on usage older versions recorded),
  shown when there is more than one share; this card's buckets grouped under
  role headers with the step words (seat, moderator, gate, ...) and, over two
  or more rows, the role subtotal;
  then one block per subtask with usage, with its card id (click to open) and
  model rows. Colour means role and nothing else. `*` marks amounts that
  include costs estimated from a known price; `≈` marks Claude
  subscription usage, Claude Code's API-equivalent figure, with the tooltip
  "API-equivalent cost, not billed: the Claude subscription covers this
  usage". A subscription row Claude Code reported no figure for reads `$0`
  with `≈`. A total that holds subscription usage reads "$X total · $Y of it
  API-equivalent, not billed", or "≈ $Y API-equivalent" when all of it is.
  Metered usage with neither a provider cost nor a known price shows
  "no price" in place of an amount: it adds nothing to any amount, and a
  legend share, subtotal or total with only such usage reads "no price". The
  bar draws only shares that cost something. When any of the card's or its
  subtasks' usage had no price, a note under the total says it is left out
  of the total and of any cost cap. A parent whose only usage is in its
  subtasks shows the section whatever that usage cost.
  Roles come from the phase the agent reports on `report_usage`; buckets
  written before roles existed, or reported with no phase (chat-driven cards),
  show as `other`. That spend cannot be re-attributed, so there is no
  migration.
- **Card timers**: while an agent holds a card in a state where work happens
  (not todo, blocked, stalled, done or not planned), its expanded and
  collapsed tiles show a clock icon and the time in the current state. The
  Info tab's Timing section, after Status (above Models used on a finished
  card), shows the state and how long, or when a finished card got there,
  then every recorded claim with the total. Both are derived in the browser
  from the activity log's `claimed`, `released` and `state_changed` entries
  and tick without requests.
- **Collapsing**: columns collapse to a strip, cards to a header row. Both sets
  are stored per project in `localStorage` under
  `contextmatrix-collapsed-columns-<project>` and
  `contextmatrix-collapsed-cards-<project>`. The board header chrome collapses
  too and starts collapsed on viewports under 800 px tall.
- **Filter bar**: free-text search over id, title, labels, assignee, agent and
  branch name, plus chips Mine, Assigned to me (`multi` mode), Critical, High,
  Bugs, Autonomous and worker:running. A parent stays visible when one of its
  subtasks matches. `Escape` clears search and chips.

## Column sorting

Each column header has a sort menu. The choice is stored per project under
`contextmatrix-column-sort-<project>`; every column keeps its own.

| Mode          | Order                                                              |
| ------------- | ------------------------------------------------------------------ |
| Recent        | Most recently updated first (default)                              |
| ID up / down  | Card id ascending or descending                                    |
| Priority      | Last entry of the board's `priorities` list first, then created   |
| Type          | bug, feature, task, subtask, then board types in `types` order     |
| Manual        | Hand-made order, stored under `contextmatrix-manual-order-<project>` |

Drag-to-reorder rules:

- Dropping a card on another card in the same column moves it there and
  switches that column to Manual. Dropping on the column body or header in the
  same column does nothing.
- Dropping into another column is a state transition. It never flips the target
  column to Manual; a target already on Manual records the drop position.
- Cards missing from a Manual order (new arrivals, cards returning from a
  terminal state) sort to the bottom, most recently updated first. Choosing
  Manual with nothing stored captures the current visual order.
- The order is per browser. Nothing is shared or synced.

## Dashboard

- **Per project**: the board header carries a metrics ribbon (Active agents,
  In flight, Stalled, Shipped today, Shipped 7d with sparklines) and a rail of
  the agents currently working, fed by `GET /api/projects/{project}/dashboard`.
  The rail's Capacity section shows running worker containers against the
  backend cap from `GET /api/backend/health`, and reads "backend unreachable"
  whenever the last poll failed; the section is hidden when no task backend is
  configured.
- **All projects** (`/all`): KPI tiles (Open tasks, In progress, Done today,
  Cost 30d, Chat cost 30d), agents on duty, cost by model for the last 30 days
  (a card counts under every model it used, so one card can appear in several
  rows), a projects table, an activity feed and a top-cards panel. With more
  than one boards repository the projects table and the sidebar group projects
  by repository. The totals keep
  API-equivalent subscription cost in: a cost tile's tooltip names that part
  ("$X incl. ≈ $Y API-equivalent"), and a cost tile, a model row or a
  top-cards or projects row with a subscription part carries `≈`. Without a
  subscription part, the Cost tile, a model row and a top-cards row mark
  amounts that include costs estimated from a known price with `*`. Every `≈`
  carries the tooltip "API-equivalent cost, not billed: the Claude
  subscription covers this usage". Metered usage with neither a provider cost
  nor a known price is left out of every amount: a cost tile, model row,
  top-cards row or projects row that leaves such usage out carries `+` after
  any other mark, and its tooltip says so. A model, top-cards or projects row
  at $0 that leaves such usage out reads "no price" instead of an amount; a
  model row in that state still draws the minimum bar.

## Execution console

Shown only when a task backend is configured. The Console button in the board
header (keyboard `c`) opens a pane below the board that streams live container
logs from `GET /api/worker/logs?project=...` over SSE. A drag divider resizes
the split, a dropdown filters by card, and a Stop All button appears while
workers are active.

## Running cards from the UI

The card panel header shows one primary action: Stop while the worker is
queued or running, otherwise a curated transition (Mark done, Unblock, Resume,
Re-open) when the board allows it, otherwise Run Auto or Run HITL. Which run
button appears follows the Autonomous mode switch in the Automation tab, which
also holds the model and mob settings. The three model pin fields offer the
model list of the channel card runs use, and follow a channel switch: every
tool-capable model the gateway lists (free text while that list cannot be
loaded), or the four Claude Code aliases and `claude_code.default_model`, plus
any typed `claude-*` ID, saved in its canonical form (`claude-sonnet-5.5` as
`claude-sonnet-5-5`); see [`GET /api/models`](api-reference.md#get-apimodels)
for the check a pin must pass. An empty pin leaves the role to its model row;
a blacklisted model stays pickable, since a pin beats the blacklist. What a
run does is documented in [running cards](running-cards.md). A card in a
runnable playbook has its five playbook-owned settings locked on the
Automation tab with a link to the playbook; while the run is active it also
shows a yellow queued-in-playbook signal and a disabled run button.

The Chat tab is the run's live transcript: interactive for a HITL run, read-only
for an autonomous run and for a card another instance claimed on a shared
board. Promote-to-autonomous lives in that tab.

## LLM channel

When `claude_code.oauth_token` is set, a chip in the status row under the
build line in the sidebar names the active LLM channel: Claude Code, or the
endpoint (OpenRouter for an `openrouter` endpoint, Endpoint otherwise), with a
dot in the mode's colour. Without the token there is no chip. The collapsed
sidebar shows the dot alone instead. See
[Claude Code subscription mode](remote-execution.md#claude-code-subscription-mode)
for what the channel does.

- The chip carries no usage figure. On Claude Code its dot, name and border turn
  yellow once the most-used subscription window with a current reading reaches
  80 percent, and red once the vendor rejects it; the figure ("62% wk",
  "40% 5h" or "limit") is in the chip's accessible name and the popover. A
  window whose reset time has passed has no current reading. A dashed border
  means the viewer cannot switch.
- A line under the status row says only what needs saying, in this order: "Limit
  reached · resets Thu 14:00" while a window is rejected on Claude Code, how
  much live work is still on the other mode ("2 still on OpenRouter"), and on
  Claude Code each backend not in `claude_code.backends`: "Blueprints stay on
  OpenRouter", or with no endpoint configured "Blueprints unavailable". The
  line's tooltip adds each backend's reason.
- Clicking the chip opens a popover. Escape, a click outside it or moving
  focus out of it closes it.
  - Viewers who may switch, an admin in `multi` mode or anyone in `none`
    mode, get a switch between the endpoint and Claude Code when both are
    configured. Others see the active mode, with a lock (tooltip "Set by an
    admin") when only an admin could switch it. A failed switch shows its
    error.
  - "N still on X" breaks the other mode's live work down into card runs
    (worker queued or running), chats and blueprints (active or warm-idle).
  - One meter per subscription window: "Weekly limit" or "5-hour limit" on
    Claude Code ("Claude Code weekly" or "Claude Code 5-hour" on the
    endpoint), the percentage, the reset time in local time and how long ago
    the reading was seen. The bar fills aqua, orange from 80 percent and red
    when rejected, on a light track with an outline, so each state shows in
    every palette. A window past its reset reads "reset Thu 14:00 · no
    reading since" over an empty bar. Readings are the newest a worker
    reported, never live.
  - While a window is rejected on Claude Code: "Runs park until the reset;
    nothing falls back to" the endpoint.
  - On Claude Code, each backend not in `claude_code.backends`, with the
    reason: "Blueprints stay on OpenRouter: the architect is not set to run
    Claude Code", or with no endpoint configured "Blueprints unavailable: no
    endpoint is configured and the architect is not set to run Claude Code".
- A switch governs new work only (see
  [sticky runs](remote-execution.md#sticky-runs)).
- The chip loads with the page and on every event-stream reconnect. While
  the token is set it also refreshes on LLM channel and worker events and
  every minute.

## Waiting for you

A "Waiting for you" section sits at the top of the sidebar, above Work, and
exists only while something waits. The mobile drawer shows the same content.

- **What counts:** blueprints waiting on their owner, waiting playbook runs,
  cards a worker parked and cards Sentinel parked (see
  [GET /api/attention](api-reference.md#get-apiattention) for the exact rules).
- **For whom:** in `multi` mode the list is the session user's own blueprints
  plus shared card and playbook waits; in `none` mode every waiting blueprint
  shows. Rows for waits the viewer does not own say "shared" before the age.
- **Folding:** a waiting playbook run stuck on a parked card folds into that
  card's row, which names the playbook after the reason. A card yields one row.
- **Rows:** newest first, each with a kind icon, the title (cards lead with
  their ID), the reason and the age. A click opens the item: a blueprint in
  Chat, a playbook on its detail page, a card in its project with the card
  panel open, a Sentinel park on the card's Sentinel tab. In the drawer it also
  closes the drawer.
- **Signals elsewhere:** while an item waits, its sidebar row (a blueprint or
  playbook), its row in the [Sessions](#sessions) tables and the tab holding it
  carry a yellow `!` badge, and a project row carries the count of its waiting
  shared items. Each disappears when the item leaves the list.
- **Tab title:** "(N) ContextMatrix" while N items wait, "ContextMatrix"
  otherwise, in every view.
- **Collapsed sidebar:** a bell with the count sits above the LLM channel dot
  and the Sentinel shield, only while something waits; clicking it expands the
  sidebar.
- **Freshness:** the list loads with the page, refetches when the server
  reports a change and on every event-stream reconnect, and is never polled. A
  failed refetch keeps the last list.

## Sentinel

While Sentinel is enabled, a chip in the status row, beside the LLM channel
chip, names it: a solid shield with a check and its state word. The word is
"watching", "healing N" while N cards are being healed, "analysing M" while M
run analyses are in flight ("healing N · analysing M" when both are), "paused"
while paused or "not running". The chip's tooltip and the popover carry the full
state, including the pause reason. The shield and word are purple while watching
or healing, yellow while paused and red while not running. Nothing shows while
Sentinel is off. Every Sentinel surface uses the same solid shield. The
collapsed sidebar shows the shield alone in the same colour, with the state as
its label.

- Clicking the chip opens a popover; Escape, a click outside it or moving
  focus out of it closes it.
- The popover shows the state, then on the endpoint channel today's spend
  against the daily cap ("$1.20 of $20.00 today", with "cost cap not applied:
  no price" under it when some of today's usage had no price, which the spend
  and the cap leave out), or on Claude Code one line per window that has not
  reset ("five_hour 62% of 85%", the window's use against the headroom
  threshold), then the count of cards healed today.
- Viewers who may change settings, an admin in `multi` mode or anyone in
  `none` mode, also get a "Sentinel settings" link to `/admin/sentinel`.
- The chip loads with the page and on every event-stream reconnect, and
  refreshes on Sentinel events and every minute.
- While Sentinel is enabled, a card's rail gains a Sentinel tab between Info
  and Danger, and the collapsed rail widens from 340 to 420 px to fit the five
  tabs and the width controls. A card whose last run this instance did not
  launch opens with a note that Sentinel acts only on runs this instance
  launched. A summary of four boxes follows: the status (the shield and a pill:
  healing while a heal is open, analysing while a run analysis is, needs a
  human while a parked heal or a failed rerun stands, until the card is
  launched again, healed when the latest heal healed, watching, or not ours for
  a card this instance never launched), the heal attempts used against the cap,
  Sentinel's total spend on the card (heals and analyses) and the count of
  friction findings. A Sentinel spend, in the summary or on a row, that leaves
  out usage with no price (no provider cost and no known price) carries `+`,
  or reads "no price" in place of $0. Below it, sub-tabs Heals, Findings,
  Analyses and PR, each but PR with its count, show one compact table at a
  time. The tab opens on Heals, or on Findings when the card has no heals; the
  choice is not kept.
  The tables fit the 420 px rail: a cell too long for its column ends in an
  ellipsis with the full text in a tooltip, and an expanded row shows its cells
  in full.
  - Heals: the facts first (where the last run was launched from - UI or REST,
    MCP, playbook or Sentinel - whether the card was autonomous at launch, the
    heal attempts against the cap, and the last stop: its cause, or "cause
    unknown" when it came with none, and its time, or that a human stopped it),
    then one row per heal or forward, newest first: the cause (for a forward,
    the card it came from), the stage and the age, plus the spend on the
    600 px rail; a heal whose runs had usage with no price carries "cost cap
    not applied: no price" under its cause, in a quiet tone, open or closed.
    A row expands to the diagnosis, a line diff of the card's
    `## Sentinel` section and of the verify change (additions on a green tint,
    removals on a red one, text in the foreground colour, long lines wrapped),
    the subtasks it retired, whether the rerun that followed its investigation
    started fresh or resumed (once that rerun has launched), "Section dropped"
    with the reasons when the fix's proposed section failed the section checks
    and was not written, the heal's reason (a park reason in the wait yellow)
    and, on the 420 px rail, the spend. The newest row starts expanded.
  - Findings: one row per friction finding (guidance, code, ecosystem): its
    kind, title (with none, its text's first line, else its kind) and state.
    A row expands to the text, the evidence and an outcome line: waiting to be
    routed (or the reason it is queued), waiting for the next guidance PR, "In
    the standing PR" (a link to the PR, opened in a new tab), merged, rejected
    in review, the duplicate's reason, "Dropped:" with the reason, "Friction
    card ID" (a link to that card, in the project the card lives in), "Blocked:"
    with the reason, or the held reason ("Held until Ecosystem issues is on"
    with none). A drafted ecosystem finding with its link shows an Issue draft
    (the title and body as plain text), a "Report to ContextMatrix" button that
    opens the prefilled GitHub new-issue page in a new tab, and the hint that
    the page opens signed in as the viewer to read before submitting; the link
    is sent only to admins in `multi` mode, and only while Ecosystem issues is
    on, so without it the row says "Drafted as an issue for ContextMatrix".
    Notes follow: card
    advice, project setup (labelled "Project setup (admins)", sent only to
    admins in `multi` mode; a re-routed guidance finding shows its reason) and
    hard card, each with its title, text and evidence.
  - Analyses: each run analysis, newest first: its age, result (analysed,
    failed, skipped, or analysing while open), reason and cost. An analysis
    whose run had usage with no price carries "cost cap not applied: no price"
    under its reason.
  - PR: the project's standing guidance PR (a link to it, its state - open,
    changed outside Sentinel, merged or closed, shown only once CM has read the
    PR from GitHub - its file and its last push), then, when the project's
    newest guidance revision ended without going out, that revision's stage,
    reason and age.

  Pills are green for healed, merged and analysed, the wait yellow for parked,
  needs a human and a PR changed outside Sentinel, red for a failed or refused
  stage, and aqua for a proposed finding, an open PR and work in flight; the
  rest are neutral. A sub-tab with nothing to show says so. All of this text
  is shown as plain text. The tab refetches a second after a burst of Sentinel
  events for the card or for its project as a whole, and at once on events for
  the card.
- A purple shield joins the board card's signal icons when the card carries a
  Sentinel mark (healing, healed, edited, parked, created or analysing); its
  label is the mark's label. The server sends no mark while Sentinel is off. A
  card is marked healing while a heal is in flight or a rerun is pending, healed
  once its rerun passed, edited when a fix from another card was applied to it,
  and parked when a rerun failed or Sentinel left it for a human, until the card
  is launched again. A card Sentinel created from a run's friction is marked
  created, and a card whose last run an analysis is reading is marked analysing.
  The shield breathes (a slow pulse) on the board tile while Sentinel is working
  on the card, and is static for every other mark and under reduced motion. The
  board refreshes its cards a second after a Sentinel event of its project.

The settings page at `/admin/sentinel` (admin only in `multi` mode) has five
switches (Sentinel, Healing, Friction analysis, Analyse every run, Ecosystem
issues), the daily
spend cap in USD (endpoint channel), the investigation ceiling in USD per
investigation, the analysis ceiling in USD (endpoint channel) and the
subscription headroom threshold. Their hints say that on the endpoint channel
the cap and the ceilings bind only on priced usage: usage with no provider
cost and no known price adds nothing to the spend they count. The threshold
is shown as a percent (85) and saved as a fraction (0.85). Healing and
Friction analysis are disabled while Sentinel is off, Ecosystem issues while
Sentinel is off (it turns ecosystem findings into prefilled GitHub issues or
upstream cards), and Analyse every run while either Sentinel or Friction
analysis is off. Turning Sentinel or Healing on starts fresh: runs launched
before then are left for a human. Save shows the server's validation message
inline and refreshes the sidebar chip; the footer names who last saved and when,
once someone has.

## Global chat

`/chat` hosts board-aware chat sessions that outlive any card.

- The sidebar is ordered by the work flow: a **Work** group (Chats,
  Blueprints, Playbooks, under a quiet "chat → blueprint → playbook" hint),
  then **Boards** (the Dashboard, then the projects). Every Work row leads with
  a dot and ends with its last activity (`now`, `12m`, `2h`, `1d`), the exact
  time in a tooltip. A chat or blueprint dot is green while active, yellow
  while warm-idle and muted otherwise; a playbook dot is green while running,
  yellow while waiting, orange when stopped and muted when not started or
  completed, with the state in its tooltip. Each Work section
  shows its pinned rows, then its live ones, then the most recently active of
  the rest, up to three rows in all; pinned and live rows always show, even
  past three. A live chat is active or warm-idle. A live blueprint is active
  or mid-turn; a warm-idle blueprint counts among the rest, since blueprints
  are never ended for idleness. A section that holds any row ends with
  **All chats →**, **All blueprints →** or **All playbooks →** and the total,
  each linking to its tab of the [Sessions](#sessions) page. **+ new** on
  Chats and Blueprints opens the New chat dialog on the section's kind; on
  Playbooks it opens the Playbooks tab with the
  [create row](#playbooks-tab) open. Without an architect backend the Blueprints
  section shows only while blueprint sessions exist, and then without
  **+ new**. The Playbooks section lists the viewer's pinned playbooks, then
  running and waiting ones, then the newest; a pinned row shows a filled pin (see
  [Playbooks](playbooks.md) for pins). Each section
  collapses on its own, remembered per browser under
  `sidebar.chat_section_collapsed`, `sidebar.blueprint_section_collapsed` and
  `sidebar.playbook_section_collapsed`.
  Clicking a row opens the session (`/chat/:id`) and closes the mobile drawer.
- A sidebar row's pin button shows on hover or keyboard focus, and always on
  touch screens; a pinned row shows a filled orange pin. Pins are stored with
  the session, so they follow you to another browser, and pinning leaves the
  session's last activity unchanged.
- Up to 4 chat panes in a 2x2 layout. Opening a fifth chat replaces the pane
  focused least recently and shows a toast, "Closed X to make room for Y", with
  Undo for 6 seconds.
- A blueprint never shares the grid. However it is opened, including a drop on
  a pane or a pick in an empty pane, it fills the whole chat area with no split
  button, and opening another blueprint replaces it. The chat panes stay saved
  behind it unchanged, with no toast. Closing it brings them back, as does
  deleting its session. Opening a chat, or dropping one on the blueprint's pane,
  also brings them back with that chat added by the rule above. A blueprint off
  screen keeps running and stays in the sidebar. Saved chats hold no stream
  while hidden, so like any chat off screen they go warm-idle and end after the
  idle timeout; an ended one needs Reopen. Phones show one pane at a time either
  way.
- Drag a chat from the sidebar onto a pane to place or swap it; a pane can also
  split to open an empty slot.
- Panes, focus, divider sizes and the blueprint showing persist under the
  `chat_layout` key; the focused chat id, or the blueprint showing, under
  `last_chat_id`. `/chat/:id` opens that session. A saved layout with blueprints
  in its panes keeps its chats and shows the most recently focused blueprint;
  the others leave the panes and stay in the sidebar.
- When a Claude subscription usage limit stops a chat or blueprint, a red
  banner under the pane header reads "Claude usage limit reached · resets Thu
  14:00" in local time, or "reset time not reported" when the vendor gave
  none. It clears once the assistant answers a message sent after it, so
  trailing output from the stopped turn leaves it up. It is not stored, so a
  reload drops it.
- The message box takes up to 64 KiB on a blueprint and 8 KiB on a chat (and on
  the card Chat tab), counted in bytes. From 90 percent of the limit it shows
  the size against the limit; over it Send is disabled. Nothing is cut. Unsent
  text stays with its session when the pane leaves the screen, until it is sent
  or the page reloads.
- When the operator asks the chat agent to hand the need over, the agent posts a
  hand-off block in the chat: its title, the projects to change, the need's
  size, **Review and start blueprint...** and **Show need**. Nothing is created
  until Create in the dialog. A newer hand-off marks older ones "Replaced by a
  newer hand-off" without the button. Once a blueprint is started from one, the
  block reads "Blueprint started: <title>" and links to it; deleting that
  blueprint brings the button back on the newest hand-off. Messages in the chat
  afterwards never reach the blueprint.
- The New chat dialog shows two tiles, **Chat** and **Blueprint**, when an
  architect backend is configured (`architect_enabled` in app config); without
  one it creates chats only. Both kinds take an optional title. A chat picks one
  project from a list (or Across projects, with no checkout) and a model (every
  tool-capable model the gateway lists, or the four Claude Code aliases and
  `claude_code.default_model` while new chats start on Claude Code). A
  blueprint picks one or more target projects, one of four described modes
  (default, auto, auto + emit, yolo), a Plain language switch, an Unattended switch, a model
  (from the list for the mode new blueprints start in, which can differ from
  the chat list's, defaulting to `backends.architect.default_model`, or to
  `claude_code.default_model` while new blueprints start on Claude Code, and
  kept separate from the chat pick) and
  a cost cap preset ($1, $2, $5, $10 or no cap), in that order, and runs on the
  architect backend instead of a chat worker. Plain language asks the person
  only what they want and how it should look and work; the architect makes the
  technical decisions and shows each as what it means for them. The switch opens
  at the choice the person last created a blueprint with in this browser, kept
  per user when CM has accounts and per browser otherwise. Unattended asks the
  architect to plan the blueprint so its playbook run never stops for a person
  except at a real gate, and to put the checks a person makes after the run in
  the playbook's follow-ups. It opens on for yolo and off for the other modes,
  follows the mode until the person flips it, is not remembered between dialogs,
  and cannot be changed once the blueprint exists. A note under the cost cap
  presets says what the cap does. While new blueprints start on Claude Code,
  Claude Code applies it per run: each run gets at most what is left of the
  cap, and the spend moves when a run ends. On an endpoint model CM has no
  price for, the note reads "cost cap not applied: no price": the cap stops no
  run while it works, and the architect starts no further run once the spend
  the endpoint reports uses the cap up. A cap never disables Create. The
  footer says why Create is disabled; Ctrl+Enter anywhere, or Enter in the
  title, creates. The button names the outcome (Create chat, Create
  blueprint, or Create and run for yolo). A
  blueprint whose architect does not start keeps the dialog open with the error,
  and with unchanged settings, Create then retries the same session. Opened from
  a chat's hand-off, the dialog is a New blueprint dialog without the tiles: a
  banner names the chat, the title is the hand-off's, an editable Need field
  shows its size against 64 KiB (Create is disabled while it is empty or over),
  and the hand-off's projects are ticked. Create waits for the project list;
  once it loads, a project no longer in CM is left out and named in a note. The
  mode, Plain language, Unattended, model and cost cap start as usual. Create makes the
  blueprint, opens its pane and posts the need as its first message. A failed
  post, or an architect that does not start, keeps the dialog open, and Create
  retries on the same blueprint even when a setting changed since. A second
  blueprint from the same hand-off, or one from a hand-off a newer one replaced,
  is refused with a message. A blueprint started from a hand-off shows the need
  as its first message, with "handed over from the chat <title>" under it
  linking back to the chat ("handed over from a chat" without a link when the
  chat is gone). The pane header shows a blueprint's mode and cost cap,
  and the architect's spend from the blueprint view (the figure the scale bar
  shows) where a chat's header shows its cost (per metered turn the gateway's
  reported cost, else CM's estimate from token counts; on the subscription,
  Claude Code's own figure). A cost that includes Claude
  subscription usage reads "≈ $Y" when all of it does and
  "$X (≈ $Y subscription)" when mixed, with the same tooltip; a blueprint on
  Claude Code reads its whole spend as "≈ $Y", since the architect's figure
  carries no basis. A session that had usage with no provider cost and no
  known price shows its cost even at $0: "no price" in place of $0, else the
  amount followed by `+`, whose tooltip says the cost leaves that usage
  out. The Sessions page and the admin Chats page follow the same
  rule. A long cost label yields with an ellipsis before the pane title does,
  and its tooltip holds the whole label. Once the view loads, the header's
  mode is the view's too, so a switch
  the architect refused never shows there. A blueprint created in plain language shows a Plain
  language badge beside the pill; once the view loads the badge follows the
  view, so an architect that does not run plain language shows none. An Unattended
  blueprint shows an Unattended badge the same way, a label and not a control.
  The admin
  Chats page lists every session's kind, mode and cap as the session row holds
  them. It also shows each session's cost; a blueprint's is the architect's
  recorded spend. A cost of $0 shows "-", or "no price" for a session whose
  usage had no price. The architect's questions and gates show reply buttons
  under the message. On a plain-language blueprint a prompt reads in plain
  words with plain buttons (such as Continue anyway and Stop) that send the
  architect's usual replies, and its technical text is folded under a
  Technical detail line.
  A question's options are stacked full-width buttons showing the whole option
  text. The question bubble is tinted, with a 5px left bar and accent-bordered
  options in pink in the dark themes and a dusty rose to maroon in the light
  ones, and the suggested option carries a "recommended" chip. A prompt marked
  as a gate carries a barrier icon beside its text and keeps compact buttons in
  a row. The offer of a mockup shows instead in its own framed card with a
  mockup icon, Show mockup as the main button (no chip) and Skip mockup beside
  it. A click sends that reply as your message, a feedback action such as Reject
  asks for text first, in a box labelled with the architect's question when it
  sends one (an approval over critical findings asks why), and typing the reply
  works too. The reply and its feedback text together take up to 64 KiB, with
  the size and Send as in the message box. A prompt closes when a reply answers
  it, when the architect's decision line answers it (it decided the prompt
  itself, as at a waiting sign-off after a switch to Auto + emit or Yolo), or
  when a later prompt replaces it. It then shows a one-line summary instead of
  buttons, and a closed non-gate prompt keeps its options above the summary as a
  smaller list with the answering option marked. A closed question's list and
  summary render in the normal text colour on the tint; gates and neutral
  prompts keep the muted grey. The buttons are disabled while the session is not
  live or its stream is disconnected, and prompts show with the Text filter off.
- A question round from the architect docks at the bottom of the pane in place
  of the message box while it waits for you; the transcript keeps scrolling
  above it. It has one tab per question, ticked once it has an answer (stored by
  the architect or picked here) and dotted while open, an Assumptions tab when
  the stage states assumptions, and a Submit tab. A question tab shows the
  question, why it matters and numbered options; the suggested one carries a
  Recommended chip, and clicking an option selects it. An option's "pros · cons
  · N sources" link shows them (links and code paths; with the architect's
  research off, its code paths and "model knowledge" instead of links) and
  "hide" folds them; each option opens on its own. The last option on every
  question is "Type your own answer", which takes up to 32 KiB in bytes: from 90
  percent it shows its size against the limit, and while an answer is over it
  its row on the Submit tab shows that size and the tab's buttons are disabled;
  nothing is cut. The Assumptions tab accepts each assumption or turns it into a
  question; on a plain-language blueprint each entry is what a decision means
  for you, with the technical decision behind it folded under Technical detail;
  "Accept all" above the list accepts every one, including those turned into a
  question, and each can still be flipped after. The Submit tab reviews every
  answer: "Submit all N" sends them as final, and "Send N now, answer the rest
  later" stores the ones picked so far on the architect, so they show on any
  device and survive leaving, and the round stays open. A sent reply shows no
  transcript bubble: the docked block and, once closed, the round's summary are
  its record; a reply whose round is not loaded shows as a plain message. Under
  a dotted line on every tab, "Chat about these questions" holds the thread
  about the round and is the pane's only text box while the round is open,
  taking up to 64 KiB as the message box does; the thread scrolls on its own, so
  the box and the foot stay in view. What you type there reaches the architect
  as a plain message, so session commands still work, and shows in the round's
  thread, not as a transcript bubble: right away as your line, until the
  architect republishes the round with its own thread. A message stored when no
  round waits any more shows as an ordinary bubble. Left and right arrows switch
  tabs, 1-9 pick an option on a question tab and Enter moves to the next tab.
  Picks, assumption decisions and typed answers not yet sent are kept in this
  browser per round, so closing the pane, reloading or navigating away restores
  them; they count in "K of N answered" and the tab ticks, and a restored block
  opens on its first unanswered tab (picking never moves you on); one is dropped
  when the architect has since stored that question or decision, or revised the
  option it picked, and a round's drafts are cleared when it closes or a newer
  round replaces it. The architect republishes a round whenever it changes, and
  only the newest version shows. A closed round (every question answered and the
  stage resumed, or the pipeline went past it), and a round a newer one
  replaced, collapses into a card in the style of a sheet reference, titled
  after the asking stage's questions (or assumptions, for a round of only
  assumptions), with how many of each, the persona and what became of the round:
  answered or all accepted by you or the responder, how many were answered,
  accepted, turned into questions or not decided, or no longer open for a
  replaced round. Clicking the card, or Enter or Space on it, opens it in place:
  each question with its number, title and text and the stored answer beneath
  it, any question left unanswered marked "not answered", then each assumption
  with its decision (accepted, turned into a question or not decided). At the
  bottom of the open card a collapsed "Chat about these questions (N)" opens the
  round's thread of N messages, when it has one. A round the auto responder
  answered arrives closed and shows as the same card, marked answered by the
  responder, and the message box stays. On a plain-language blueprint a round
  the responder is still answering shows as that card too, so its technical
  questions stay folded. While the session is not live or its stream reconnects
  the round stays docked with its answers disabled; its chat box sends whenever
  the message box would.
- A blueprint pane adds a scale bar, a sheet and marker rows to the chat pane:
  - The scale bar under the pane header draws one segment per pipeline step:
    done steps filled green, the current step hatched (aqua while a run works,
    the question accent while the blueprint waits for you), pending steps
    outlined, a failed step outlined red and folded slicing as a narrow segment;
    gates carry a notch. When the pipeline ended before the sign-off (such as
    a stage that left nothing to build on, or cards that still failed their
    contract checks), the step that stopped it is outlined red and opens the
    version that stopped it, every step it never reached is dashed and opens
    nothing, and the stopping step's newest version reads Stopped on the sheet
    unless a gate decided it. A blueprint cut
    into two or more slices draws each slice's steps together, bracketed under
    the bar with the slice's id; the slice in progress also shows its title, in
    the colour of its current segment. Beside the bar the current stage, with
    its slice when there are several (Solution design · SL2), says who is doing
    what; on an ended blueprint it names the stopping step and, in red, why the
    pipeline stopped, in plain words on a plain-language blueprint with the
    technical reason folded under it. Hover a segment for its persona, status
    and cost; click a finished one to open its artifact. The right end shows the
    architect's spend against the blueprint cap; the meter turns orange at 80%
    and red at the cap. The session's LLM channel labels that spend, each
    step's cost, the popover's spend and the board sheet's run cost:
    ", API-equivalent" on Claude Code, and ", includes API-equivalent cost,
    not billed" on the endpoint once the blueprint ran on the subscription
    before. On the endpoint, once a run had no price the spend and the board
    sheet's run cost add ", some runs unpriced"; a session on Claude Code
    never does, since Claude Code applies the cap to every run. Click the
    spend (it is a button, also with no cap set) for a popover with the
    labelled spend, the cap, +$2 / +$5 / +$10 raises (added to the cap, or to
    the spend with no cap), an amount field and a "No cap" choice. An amount
    at or below the spend is refused, and "No cap" saves only when a cap is
    set. Under the choices a quiet note says what a cap does on this session:
    on Claude Code that Claude Code applies it per run, and on an endpoint
    model CM has no price for "cost cap not applied: no price"; the cap saves
    on both. Raising the cap continues a blueprint that stopped on its cap.
    The change goes to the architect as a `cap` command that the transcript
    does not show; the architect's confirmation line is the visible record,
    and the cell follows the cap the architect republishes; the pane header's
    cap follows after a successful save. Left of the spend sits the
    blueprint's mode over a small "Mode" caption, in orange for yolo. Until
    the sign-off is approved or the
    pipeline ends it is a button too, for a popover listing the new-blueprint
    dialog's four modes with their descriptions, the current one marked; Switch
    sends the pick, and picking Yolo turns it into an orange Switch and run, as
    the dialog's button reads Create and run. Switching away from Default notes
    what happens to what waits for you: a question round goes to the responder
    now and answers you have not sent are dropped, and a waiting stage gate is
    approved now if its review passed, unless a gate reply keeps that stage with
    you. At a waiting sign-off, Auto + emit and Yolo note that the sign-off is
    decided automatically unless a critical finding, a card not ready or a
    preflight warning holds it, but only when switching from Default or Auto.
    The switch goes to the architect as a `mode` command the transcript does
    not show, and the architect's line is the visible record; the cell follows
    the mode the architect republishes. Once the sign-off is approved or the
    pipeline ends the caption reads "Mode locked" and the cell no longer
    opens.
  - The sheet renders each artifact (need, slices, shared decisions, design,
    grounding, acceptance, cards, readiness, sign-off, board) as a document.
    Long lists are tables with the row count beside each heading: the need's
    outcomes, each with its id and the quality it states, and the outcomes the
    shared decisions or the design add; the need's assumptions and the
    design's (when it states any) with their basis, the slices with what each
    delivers, its projects and the slices it comes after, and their
    assumptions with a status; each slice's acceptance criteria with their
    project and the outcomes each proves, the manual checks with their slice
    (and their outcomes when any check names one), and each slice's edge cases
    with the criteria or checks that settle each or why it does not apply; the
    cards sheet's manual checks outside the playbook order with the checks
    they cover, plus, when the payload lists `followups` (the manual ids that
    become playbook follow-ups instead of run steps), a second table titled
    "After the run (follow-ups)" holding those; on the readiness sheet the problems found across the blueprint
    (between decisions, contracts, cards and assumptions), each with its id,
    severity, finding and the ids it names, critical first, above the cards; and
    on the sign-off the same table at the top, then, when readiness ran out of
    rounds with cards still not ready (the sign-off then waits for you in
    every mode), a red list of each open finding with its card's id and title,
    a note with your reason when you approved over open findings (a critical
    finding or cards readiness left not ready), the run order, the assumptions
    (your answer, status, basis and source chips, and the stage that stated
    each) and the manual checks after the run (titled "After the run
    (follow-ups)" and holding only the follow-ups when the payload lists
    `followups`, so a run stop stays in the run order). On an Unattended
    blueprint the sign-off carries a note under the run order: that the run
    will not stop for a person, or each step it still stops at with the reason
    and any finding that the stop is needless. The sign-off and the board show
    the steps to take before the cards run in a yellow box, and notices (what
    will happen without a step from you, such as the verify command an agent
    picks itself) in a blue box. The board's cards carry their type colour and
    type and priority chips, as on the Cards sheet. On a plain-language
    blueprint the sign-off opens with a plain summary: what will be built,
    what you can do with it, and the consequences you accepted, each marked
    when its decision changed since you accepted it. Its assumptions show each
    consequence under the technical decision and who accepted it, beside the
    status, which accepting never
    changes; a responder answer that a re-asked question replaced stays, struck
    through and marked with the answer that replaced it. A version stored before
    the architect recorded outcomes, edge cases or findings across the blueprint
    shows none of those tables or columns. Below 520px of sheet width each table
    row stacks into a block; the sign-off's assumptions, with more columns,
    stack below 720px. A basis chips what it rests on: answers (Q1, round2.A1)
    blue, sources (S1) green, and stated assumptions (A3) and outcomes (O1)
    grey. Tabs follow the current stage until you pick one; a pick holds until
    the current stage, or the slice it runs for, changes. Stages without an
    artifact are dimmed and stages the pack does not run are hidden. The shared
    decisions sheet shows the decisions every slice builds on as the design
    sheet shows a slice's, with their contracts and assumptions. The design
    sheet heads its decisions with the projects they cover; a design that holds
    several slices, as designs made before per-slice design do, heads each
    slice's decisions with its id as well. A blueprint cut into two or more
    slices runs design, grounding, acceptance and cards once per slice: those
    four tabs sit between separators, and while one is open a row of slice tabs
    (each slice's id and title) opens under it, joined to the open tab by a
    shared shade. The chosen slice sits on the paper colour, a slice waiting for
    you shows in the question accent, and slices without that sheet yet are
    dimmed. Switching stage tabs keeps the chosen slice, and the sheet names the
    slice under its title. A blueprint with one slice shows none of this and no
    Shared tab. The title block names the sheet, its revision (a picker when
    there are several), who drew it, who checked it and its status. Checked by
    gives the reviewer and score, in red and ending "failed" when the shown
    version's own review failed (a score under the pass mark or a critical
    finding not fixed). Click it for the findings ledger: the round, the pass
    mark, the verdict and whether it went back for a revision, then each
    finding's id, a severity badge (critical, major or minor) and the reviewer's
    status (open, fixed in rev N or still open in rev N); a critical finding not
    yet fixed sits on a red wash. Beside it the builder's note shows as a claim,
    "rev N says: ...", or else the revision the finding was sent to; only the
    reviewer's status says a finding is fixed. An older architect's review shows
    no round or verdict and never reads failed; its findings show as a numbered
    list without id, severity or status. Stamps mark approved, rejected,
    superseded and folded versions. On the newest version a dashed cloud marks
    what changed, and Compare strikes removed words and highlights added ones.
    At a gate a bar above the title block, opening with the same barrier icon,
    repeats the gate's buttons. When the version at the gate has its own review,
    the bar also names each critical finding not yet fixed, with its id, status
    and text, and, when it has findings, a Findings (N) toggle opens the whole
    ledger there. While a
    question round waits, the asking stage's sheet shows the version it owes
    with the status Waiting on N questions (or the assumptions still undecided).
    While a run works the sheet shows its turns, tool calls and tokens, and
    fills in as the model writes when the model streams its draft.
  - When the need has a screen, the Mockup tab shows the designer's live
    mockup, one revision per version (the version picker): the designer's
    notes, the mockup running in the [sealed
    frame](architecture.md#model-written-mockups) and its suggestions, each a
    switch or a choice of two to four values with a line on why. Flipping one
    redraws the mockup at once with no model run; flips are kept per revision
    while the page is open, and each revision opens with the settings the
    architect carried over. A mockup that declares a viewport wider than the
    frame (`<meta name="viewport" content="width=N">`, N in CSS px, clamped to
    320 to 2560) is drawn at that width and scaled down to fit the frame, never
    up. One that declares none, or a width the frame already holds (390 in a
    frame 740 px wide), shows at the frame's width, unscaled. A button in the
    frame's top right corner opens the mockup over the whole window, on a dark
    layer with nothing else: a fresh render of the same source with the current
    settings, while the frame, the suggestions and Use this design stay in the
    sheet. A declared width is drawn at that width and centered, scaled down
    when the window is narrower and never up; a mockup that declares none fills
    the window. A margin always remains. A click outside the mockup or the X in
    the window's top right corner closes it. A card's mockup block has no full
    size view. While the
    designer or the responder works, the sheet stays on the newest revision
    and shows it as in progress. Once a design is
    chosen or the mockups are skipped, every revision's controls are fixed and
    the chosen revision shows the chosen settings. The scale bar and the sheet
    say when the mockup waits for you.
    While it waits, its newest revision offers Use this design, which sends
    your settings as your answers, and Skip mockups; both pause while the
    session is not live, and a revision that lands meanwhile takes them over.
    A message typed in the transcript meanwhile is a change request or a
    question about the mockup and carries the settings you are looking at, so
    the next revision starts from them; the designer answers in the
    transcript. A switch to an auto mode while the mockup waits hands it to
    the responder at once, starting from the settings last sent with a
    message. In the auto modes the responder chooses, and the transcript
    shows its requests as it makes them. A need without a screen shows no
    Mockup tab.
  - From 760px pane width the sheet sits beside the transcript at 46% with a
    draggable divider (320px minimum each side). Narrower panes show an edge
    strip that opens the sheet over the transcript; on a phone a Sheet
    button in the pane header does. A new artifact version opens a closed
    sheet, except over the transcript while a question or a question round
    waits, when the strip or the button shows a dot. Under 560px the
    current-stage label moves into the bar's tooltip. Sheet width and open
    state are not stored.
  - The transcript shows a divider at each stage start and a sheet reference
    for each stored artifact; clicking a reference opens that version. While
    a blueprint has two or more slices, dividers, references, review cards
    and question round headers name the slice (Design · SL2).
  - Each reviewer verdict shows as a closed review card: the reviewer, the stage
    and version, its verdict with a (?) that explains the pass mark: sent back
    (orange) when the version went back for a revision, which a pass with an
    open major finding does too, passed (green) when it passed and went to the
    gate, and failed (red) when the stage's last round fell short and went to
    the gate anyway, the findings counted by status, and, when known, the round
    out of the stage's limit. Opened, it shows the reviewer's summary, then the
    findings under Still open, New this round and Fixed (folded until clicked),
    critical first, each with its severity and status. Long text clamps behind
    read more, and a finding's details link shows the reviewer's note and the
    builder's claim. A verdict whose review the view does not hold yet shows as
    its plain line.
  - The pane loads the architect's view, then follows it live on the
    session's chat stream, with no connection of its own. It loads the view
    again after the stream reconnects and whenever a stage divider, sheet
    reference, review or prompt reaches the transcript, so a lost live update
    heals.
  - When the view cannot be loaded and the stream has brought none, the sheet
    says the architect cannot be reached, with a Retry, and the scale bar
    hides; the transcript keeps working. An architect without the blueprint
    endpoints leaves the pane a plain transcript.

## Sessions

`/sessions` lists the chat and blueprint sessions `GET /api/chats` returns to
you and the playbooks `GET /api/playbooks` returns, in the main area like the
dashboard.

- Three tabs, **Chats**, **Blueprints** and **Playbooks**, each with its total.
  The tab is kept in the URL as `?tab=chats`, `?tab=blueprints` or
  `?tab=playbooks`; a missing or unknown value opens Chats.
- Search matches titles, ignoring case. On Chats and Blueprints the filters
  are Project (a chat's project, or any project in a blueprint's workspace),
  Status (live is active or warm-idle, not live is everything else; Blueprints
  adds waiting, since a chat never waits) and Pinned only; on Playbooks they
  are Project (any project a card entry is on), Status and Pinned only. The
  filters combine. A tab without rows and filters that hide every row each
  show an empty state, the latter with Clear filters.
- A tab holding a waiting item carries the yellow `!` badge. A waiting
  blueprint or playbook row carries it too, with the wait's reason in yellow
  after the title.
- Rows sort newest activity first. On Chats and Blueprints the columns are a
  tick box, the pin, the title with a status dot (green while active and
  yellow while warm-idle, as in the sidebar), the project or projects, the
  mode as stored (Blueprints only), the cost and the last activity. The cost
  follows the one-cost rule: a chat's is, per metered turn, the gateway's
  reported cost, else CM's estimate from token counts, and on the
  subscription Claude Code's own figure; a blueprint's is the architect's
  recorded spend and "-" until one is recorded, never CM's estimate. A Claude
  subscription share and usage with no price are labelled as in the pane
  header.
  A long title or project list is cut to one line with an ellipsis, its full
  text in a tooltip, so the right-hand columns stay in view; on narrow screens
  the table scrolls sideways.
- Clicking a row, or its title from the keyboard, opens it: a session on
  `/chat`, as the sidebar does, a playbook on `/playbooks/:id`. The tick box
  and the pin do not open it; the pin pins or unpins the row (playbook pins
  are personal, see [Playbooks](playbooks.md)).
- Ticking rows shows a bar with the count and **Pin**, **Unpin** and
  **Delete…**; the header tick box ticks every row shown. The bar acts only on
  ticked rows that are shown: a row that stops showing, through a tab switch, a
  filter or a refresh, loses its tick. **Delete…** asks first, naming the
  count, then deletes each row (a session with its transcript) and refreshes
  the list once. Deletes that fail, such as a playbook whose run is active,
  are reported in one message with their count, and their rows stay ticked.
- Until the list first loads the page shows a loading line; a failed load
  shows the error instead of an empty state.

### Playbooks tab

- Status is any, running, waiting, stopped, not started or completed.
  Completed means every entry is complete, whatever the run says, so a
  playbook finished by hand stays completed; running, waiting and stopped
  follow the run; not started is everything else. Finished playbooks are rows
  like the rest, found through Status.
- The columns are a tick box, the pin, the title, the projects, the run, the
  progress and the last update. The title carries the playbook icon, a Jira
  chip with the epic key on an imported playbook and a `missing card` pill
  while an entry points at a card that is gone; until the playbook is
  complete, a muted second line names the next entry. The run is the run's
  status pill, plus `agent active` while a card entry is `in_progress`, and
  "-" when neither applies. The progress is the route track (manual steps
  drawn as gates) and done / total.
- **New playbook** in the toolbar opens a create row at the top of the
  table: the title, an optional description, and the boards repo on a
  multi-repo instance. Enter or **Create playbook** creates the playbook and
  opens it; Escape or **Cancel** closes the row and drops the draft. With
  Jira configured, **Import from Jira** sits beside it and opens the same
  row, which then imports an epic (see [Playbooks](#playbooks)). Jira's
  status is checked only once the row opens.

## Image attachments

Paste, drag-and-drop or pick PNG, JPEG, WebP or GIF files into the card body
editor. The client refuses files over 10 MiB and more than 3 uploads at once.

- `POST /api/images` re-encodes and shrinks the image to fit 1024x768, and
  names it by the first 16 hex characters of the SHA-256 of the result, so
  identical uploads share one id. The editor inserts `![](url)` markdown.
- A project in a shared boards repository stores its images as
  `<project>/images/<id>.<ext>` files in that repository, one commit per
  upload, so every instance serves them. Everything else lives in `images.db`
  (default `$XDG_STATE_HOME/contextmatrix/images.db`).
- `get_card` and `get_task_context` attach the referenced images inline as
  base64, capped at 10 images and about 20 MiB per response.

## Appearance

The sidebar footer menu (the user chip in `multi` mode, a Settings chip in
`none` mode, which also holds the admin pages that exist without accounts)
sets Light or Dark and the palette: Everforest, Catppuccin, GitHub, Ayu or
Copper.

| Setting     | Server default                     | Browser override (`localStorage`)   |
| ----------- | ---------------------------------- | ----------------------------------- |
| Light/Dark  | Light                              | `theme`                             |
| Palette     | `theme` key in `config.yaml`, default `everforest` | `palette`, wins once set |

## About ContextMatrix

**About ContextMatrix** opens a dialog showing what runs here and what changed.
Every signed-in user has it: in `multi` mode it sits in the user menu directly
above Change password, in `none` mode it is the last item of the Settings menu.

The **Running** table has one row per component with five equal columns:
Component, Version, Image, Built and Status (Built is left out at phone width).
The rows are ContextMatrix and each configured, enabled backend (agent, chat,
architect). Status is `running` for ContextMatrix, `connected` for a backend
that answered and `unreachable` for one that did not. A backend older than
protocol v0.36.0 does not report a build and shows `version unknown`; a build
without stamped version or commit shows `unknown build`. In the agent and chat
rows, Image holds the short revision their default worker image was built from,
with a `differs` marker when that is a different commit than the backend's own;
it is empty for ContextMatrix, the architect, and a backend that does not report
the revision.

The **Changes** tabs, one per component, list up to 20 merged PRs from the
build's last 100 merges, newest first. Dependabot merges and PRs titled with
the `ci`, `docs`, `chore`, `build`, `test`, `refactor` or `style` types are left
out. Each row shows, in aligned columns, the kind (`feat`, `fix` or `change`),
the title, the PR number (left out at phone width) and the merge date. A tab
for an unreachable component says it is not reachable right now; a component
without build info says its version is unknown and the build does not report
its changes; a build with an empty list says no change history was recorded.

Changes newer than what a browser last saw carry a **NEW** marker. A green dot
on the user avatar or the Settings gear, on the About item and on the
component's tab shows that some are unseen. The last seen change per component
is kept per browser in `localStorage` under `contextmatrix-about-seen` and
compared by merge order, not PR number. Opening the dialog marks everything it
shows as seen, and a fresh browser sees every change as new once. The collapsed
desktop sidebar renders neither menu, so no dot shows while it is collapsed.

The browser asks `GET /api/about` (see [api-reference](api-reference.md#get-apiabout))
on page load, every 15 minutes while the tab is visible, and whenever the dialog
opens. The server caches backend answers for 2 seconds and bounds each probe at
3 seconds.

## Projects

- **New Project** in the sidebar opens a wizard: boards repository (when
  several are configured), display name, project name (slug derived from the
  display name), card prefix (derived, uppercase) and code repo URL. It creates
  the board with the default states, types, priorities and transitions from
  [boards](boards.md).
- **Project Settings** (`s`) edits everything in `.board.yaml`, and the
  project's model rows, grouped into six tabs under a header that carries the
  project's name, prefix and card count. **Source** holds the code repo URL,
  GitHub issue import, the knowledge provider and scope (a dropdown of the
  configured provider names; a name the server no longer configures stays
  selectable with a warning; see [knowledge providers](knowledge.md)) and, in
  `multi` mode, the GitHub credential binding. **Workflow** holds states,
  types and priorities (`stalled` and `not_planned` cannot be removed) and the
  transition matrix: rows are where a card is, columns where it may go.
  **Automation** holds card defaults (what a new card's Automation rail starts
  with) and default skills. **Models** holds the project's model rows (below).
  **Execution** holds the proof-of-concept switch, the remote-execution worker
  images and the verify gate. The switch has its explanation printed beside
  it: cards get one generic code review instead of three specialists, tests
  cover the main behaviour, there is no dedicated security review and
  maintainability findings do not block, while real bugs and vulnerabilities
  still do. It applies to runs started after the save. **Danger** deletes the
  project. A tab with unsaved edits shows a dot until Save changes or Discard.
  In `multi` mode the wizard is admin-only and the settings page is read-only
  for non-admins.
- **Models tab.** Per LLM channel the agent backend can run on, which models
  run this project's cards, role by role
  (`GET /api/projects/{project}/model-rows`). With two channels a switch picks
  the one shown: it opens on the active LLM channel, a channel with unsaved
  project edits carries a dot, and a note names the active channel. One
  channel shows no switch. On the endpoint channel, entries are flagged as on
  the [Model selection](#model-selection) page while the gateway's model list
  is loaded; the blacklist reasons come from that list, so while it cannot be
  loaded nothing is flagged.
  - **Inherited role.** A role without a project row shows the global row it
    uses, read-only (no grip, remove or add), in a dashed frame with an
    `inherited from global` chip. On Claude Code the global row's effort has
    its own line. With no global row the panel names what runs instead: the
    channel default, or the agent's own default model. **Override for this
    project** copies the global row, models and effort, into a project row as
    an unsaved edit, and focus moves to the button that takes it back. With no
    global row the project row starts empty and its picker opens, with focus
    in its search field; on the endpoint channel, while the gateway's model
    list is not loaded, no picker opens and focus goes to **Remove project
    row**.
  - **Project row.** A role with a project row carries a `project row` chip
    and shows the row in the Model selection page's row editor: reorder by the
    grip, remove, add from the picker, at most 20 models, and on Claude Code
    the effort select and the one-model orchestrator slot. A blacklisted model
    cannot be added. A line names what the row replaces: the global row, else
    the channel default, else the agent's own default model. **Use the global
    row** (**Remove project row** when there is no global row) drops the
    project row from the draft, and focus moves to **Override for this
    project**. Taking the project row away (**Use the global row**, **Remove
    project row**, or Discard of an unsaved override) or switching the channel
    abandons a keyboard move still lifted in it: the next Space, Enter, Tab or
    Escape is used up, and until then the arrow keys stay captured. An emptied
    project row says what saving it does: a row needs a model, so it is
    removed, and the role falls back as a role without one does, to the global
    row, else the channel default, else the agent's own default model.
  - **Saving.** Models edits join Save changes and Discard: the save sends
    `PUT /api/projects/{project}/model-rows` first, carrying both channels'
    rows, and only then the project's other changes; a refused rows save shows
    the server's details and saves nothing else. Edits made while the save
    runs stay unsaved when it answers, unless they end at the rows it sent.
  - The rows live in this instance's `ops.db`, not in `.board.yaml`: on a
    shared board each instance keeps its own (see
    [shared boards](shared-boards.md#model-rows)). When the rows cannot be
    loaded the tab says so, and the other tabs work as before. Read-only
    viewers can switch the channel but not edit.
- A proof-of-concept project shows a small POC label next to its name in the
  sidebar; its tooltip gives the short form of the same explanation.

## Playbooks

When Jira is configured, the [create row](#playbooks-tab)'s title also takes
a Jira epic key or URL, and **Import from Jira** sits next to **Create
playbook** (Enter still creates). It is enabled only for a key or a URL on the
configured site, and disabled only while Jira rejects the token or a login
CAPTCHA blocks it.
The import dialog shows the epic's children and their sub-tasks with checkboxes
(open, never-imported issues preselected; issues already in the playbook
disabled), a project picker per
issue plus one for all, an order-only warning on a sub-task placed in another
project than its parent, a warning when a target project's card prefix equals a
Jira project key in the import (PR links may attach to the wrong issue; it never
blocks), **Mark imported cards vetted** (off), **Include epic description in
each card** (on, with the epic text collapsed beneath it) and the playbook
title, read-only when the epic already has a playbook. When that playbook has an
active run, the dialog says so and Import stays disabled: stop the run or wait
for it to finish, then open the import again. The import runs in the
background: the dialog lists each issue's result as it lands (from the event
stream, caught up from the server on reconnect and every 5 s), then enables
**Open playbook**. An import that stops early, or that a server restart forgot,
lists the issues it never reached as `not run`. Closing the dialog does not
stop the import; opening the dialog for the epic again, on the same server, shows
that import's progress instead of offering Import, once the epic preview loads.
A playbook imported from Jira shows a Jira chip in its header that links to the
epic, and its cards carry a Jira source icon on the board. See
[Jira import](jira-import.md).

`/playbooks/:id` carries a **Run** card in its side panel. **Make runnable**
opens a confirm that lists what will change on the cards; the base-branch
dropdown offers the branches present in every repository the playbook spans
and names the branch the playbook branch is cut from ("Default branch" means
the repository default). A runnable playbook shows its branch, a status line
(`Running <card>, n of m`, `Waiting for you: <reason>`,
`Stopped: <reason>`, `Completed`), **Run** while idle and **Stop** while
active. A completed run whose entries are all complete keeps **Run** and
Make runnable disabled; entries added after completion re-enable both.
A completed run lists one "Open PR" compare link per repository.
Entry rows read `queued` while a run is active and show the waiting reason
on the run's entry (while a run is held on an unvetted card, on the first
incomplete entry). Removing the run's current entry, dragging any entry, or
unchecking a done manual entry is refused until the run is stopped; a
refused drag snaps the order back and a refused uncheck stays checked. The
toasts carry the server's reason. The [Playbooks tab](#playbooks-tab) shows
the run pill. See [playbooks](playbooks.md#running-a-playbook).

The detail page's **How to verify what was built** section lists the
playbook's follow-ups.
Its place depends on whether the work is over: it sits below the cards while a run is active or the
playbook is not finished (a stopped run counts as not finished), and moves
above them, right under the title and description, once the run completed, or for a playbook with no run once every
entry is complete. With at least one check it is drawn as a pinned yellow
panel. While a run is active the panel's border is dashed, the section is
faded and its checkboxes are disabled; editing the text (Enter saves, line breaks become
spaces), adding a check with **Add a check**, dragging to reorder and removing
a check stay available, as the server never refuses follow-up writes. Ticks
are only the person's record and never change the run. Cards attached to a
follow-up show as their number (`RECIPEBO-002` reads `002`, with the full
reference as the tooltip); they are not editable in the UI.
See [playbooks](playbooks.md#follow-ups).

## Model selection

`/admin/model-selection` shows the global model rows: per LLM channel and
role, the ordered models the operator chose (`GET /api/admin/model-rows`).
Saved rows reach the next run on their channel;
[model selection](model-selection.md) describes how a run's models are
picked, and how a project row or a card pin wins over a global row.

- **Channel tabs.** One tab per channel the agent backend can run on, as the
  rows response's `channels` lists them; when it lists none, or the rows
  cannot be loaded, the channels the LLM channel view says are configured.
  With none at all the page says no LLM channel is configured for the agent
  backend. An install with one channel shows one tab. The endpoint tab carries
  the channel's label: "OpenRouter" on an `openrouter` endpoint, "Endpoint"
  otherwise. The page opens on the active LLM channel, whose tab carries an
  `active` mark. A lone tab is always the active one: listed by the rows, it is
  the channel the agent runs on, even while the LLM channel's mode names a
  channel only chats and blueprints use; taken from the LLM channel view, it is
  the only channel configured. The arrow keys, `Home` and `End` move between
  tabs. A note under the tabs says card runs use the channel now, or, on the
  other tab when the channel can be switched, names the channel to switch to.
  With two tabs, neither carries the mark or a note until the LLM channel view
  answers.
- **Saving.** Each channel keeps its own draft across tab switches, and a tab
  with unsaved edits carries a yellow dot. The status pill says whether the
  channel has unsaved changes, saved rows or none, and what the next run uses:
  the saved rows, also while edits are unsaved, and with none the channel
  default, or the agent's default model when no channel default is set. On the
  other tab it says nothing about the next run: saved rows there are used once
  that channel is active. Until the LLM channel view answers, a two-tab install
  has no other tab, so both tabs say what the next run uses. **Discard** drops
  the selected channel's draft; its Save button (**Save OpenRouter rows**, for
  example) sends one `PUT /api/admin/model-rows/{channel}` for that channel and
  leaves the other channel's draft alone. Edits made while the save runs stay
  unsaved when it answers, unless they end at the rows it sent. A rejected save
  keeps the draft and shows the server's details beside the button until the
  channel is saved, discarded or edited back to its saved rows. After Discard,
  and after Save unless focus was moved elsewhere while it ran, focus moves to
  the channel's tab.
- **Role panels.** Orchestrator, coder and reviewer, each with a sentence on
  how its order is read, what the role is used for, and its models with their
  positions. On the endpoint tab each model shows its context window and
  price per 1M tokens from the gateway's model list
  (`GET /api/models?channel=endpoint`): "no price" when the gateway publishes
  none, `-` when the list does not hold the model. On the Claude Code tab each
  model is marked `alias` or `exact version`. A role without models names the
  channel default (`backends.agent.default_model` or
  `claude_code.default_model`), or says none is set.
- **Claude Code tab.** Each role with a model has an **Effort** select in its
  head: `low`, `medium`, `high`, `xhigh`, `max`, or the unset option, which
  leaves the row to the channel-wide `claude_code.effort` and names that
  value ("Channel default (medium)"), or Claude Code's own when it is unset.
  A change is an unsaved edit, and Save sends `effort` only for the rows
  where it is set. A role without models has no select, since there is no
  row to keep an effort on; emptying a row drops its effort, so the row filled
  again starts unset. The orchestrator row holds one model: Claude Code
  reports no incapable models, so a second one would never run. It has no
  grip and no position, and instead of **+ Add model** it has **+ Choose
  model** while empty and **Change model** while set. Both open the picker;
  under **Change model** the slot's model is listed as `current` and cannot
  be picked. A pick replaces the model and keeps the row's effort, so the row
  never holds two.
  The endpoint orchestrator row stays an ordered list.
- **Adding a model.** **+ Add model** under a role opens a searchable picker
  (one at a time on the page). Typing filters it and the arrow keys move the
  highlight; Enter adds the highlighted model and a click the clicked one, at
  the end of the row as an unsaved edit. Escape, a click outside or moving
  focus away closes it. On the endpoint tab it lists the tool-capable models
  on the gateway's list, by ID, with context window and price. On the Claude
  Code tab it lists the four aliases (`opus`, `sonnet`, `haiku`, `fable`);
  text starting with `claude-` or `anthropic/claude-` also offers that exact
  version in the form it is stored: `anthropic/` and anything from a `:`
  dropped and dots turned into hyphens, so `claude-sonnet-5.5` is added as
  `claude-sonnet-5-5`. An incomplete ID, or one not made of lowercase letters,
  digits and hyphens, gets a message and nothing to add; a well-formed ID is
  not checked against Claude Code. Models already in the row, and on the
  endpoint tab models on the blacklist (with its reason), are listed but
  cannot be added: the highlight still reaches them, and Enter says why. The
  endpoint tab's Add buttons wait for the gateway's model list and the
  blacklist to load. A row holds at most 20 models: at 20 its Add button is
  disabled and says why, and focus moves to the new entry's remove button.
- **Reordering.** Each entry of a row has a grip; the Claude Code
  orchestrator slot, which holds one model, has none. Drag the grip with the
  pointer (a 5 px move starts the drag; on a touch screen, press and hold),
  or focus it and press Space or Enter to lift the entry, the arrow keys to
  move it, Space or Enter to drop it and Escape to put it back. Each step is
  read in a live region. A drop is an unsaved edit and the positions
  renumber. Moving focus away does not drop a lifted entry: it stays lifted,
  and the arrow keys still move it, until the next Space, Enter, Tab or
  Escape wherever focus is (in the picker's search field Escape only closes
  the picker). That key ends the move instead of doing its usual job (Tab
  drops the entry where it now is, without moving focus), and focus goes
  back to the grip. Switching channel tabs abandons a lifted move: the row
  keeps its order, but until the next Space, Enter, Tab or Escape, which is
  used up, the arrow keys stay captured and neither move a text cursor nor
  scroll the page.
- **Removing.** The X at the end of an entry, the Claude Code orchestrator
  slot's included, removes it as an unsaved edit and the positions
  renumber. Focus moves to the remove button now at that position (the last
  one when the last entry went), or, once the row is empty, to the role's Add
  button (**+ Choose model** in the Claude Code orchestrator slot), or to the
  role's title when no Add button can take focus.
- **Flags.** On the endpoint tab two kinds of entry are flagged, both
  "Skipped at run time.": an entry on the blacklist, tinted red with the
  `blacklisted` chip and the blacklist reason, and an entry missing from the
  gateway's model list, tinted yellow with a `not served` chip and `-` for
  context and price. An entry carries one flag, the blacklist one when both
  apply. While the model list cannot be loaded nothing is flagged as not
  served; the blacklist flag still shows, since it comes from the blacklist
  panel's data. The Claude Code tab flags nothing.
- **Model list notice.** While the gateway's model list cannot be loaded, the
  endpoint tab says so, every context and price reads `-`, and its Add
  buttons and **+ Blacklist a model** are disabled.
- **Blacklist.** The blacklist applies to the endpoint channel only, so its
  panel sits under the endpoint tab only. It lists the models the agent
  reported incapable and those blacklisted by hand, with reason, sample
  card, reporter and when each was first and last seen. **+ Blacklist a
  model** opens the picker over the gateway's model list, where a model
  already on the blacklist is listed as `blacklisted` and cannot be picked.
  A pick writes at once, outside the channel drafts
  (`POST /api/admin/model-blacklist`, reason "blacklisted by operator"):
  the table, the row flags and the role pickers update, and a refused write
  shows its error above the panel. Like the Add buttons, it waits for the
  gateway's model list and the blacklist to load. **Delist** asks for
  confirmation, then removes the entry
  (`DELETE /api/admin/model-blacklist/{slug}`), so the model can be added to
  rows again, and focus moves to **+ Blacklist a model** (to the panel title
  while that button is disabled). Either change refreshes the endpoint model
  list.

## Keyboard shortcuts

Shortcuts are ignored while typing in a field and when a modifier is held.

| Key              | Action                                                           |
| ---------------- | ---------------------------------------------------------------- |
| `n`              | New card                                                         |
| `b`              | Back to the board                                                |
| `s`              | Project settings                                                 |
| `c`              | Toggle the execution console                                     |
| `1` to `9`       | Switch to the nth project in the sidebar (repo group, then name) |
| `Escape`         | Close the open panel; with none open, clear filters and search   |
| `Ctrl`/`Cmd`+`S` | Save the open card panel                                         |

## Sync status

On a shared boards repository the board footer shows a `git sync` label with
the time of the last sync; hovering lists sync errors, unpushed commits and
the merge resolutions the syncer made, and clicking triggers a sync. The
sidebar shows a sync dot per repository and the all-projects dashboard a sync
line per repository. Details in [shared boards](shared-boards.md).

## See also

- [Boards](boards.md) - creating a board and the workflow contract
- [Playbooks](playbooks.md)
- [Running cards](running-cards.md)
- [Configuration](configuration.md) - `theme`, `boards`, `images`
- [API reference](api-reference.md) - the endpoints the UI calls
