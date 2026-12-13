# REST API Reference

Every route the server registers, grouped by family. Related docs:
[MCP integration](mcp.md) for the tool catalogue, [remote
execution](remote-execution.md) for the webhook protocol,
[authentication](authentication.md) for the multi-user setup, [data
model](data-model.md) for card and project field semantics.

```text
GET    /api/projects
POST   /api/projects                                     # create project (admin-only in multi mode)
GET    /api/projects/{project}
PUT    /api/projects/{project}                            # update project config (admin-only in multi mode)
DELETE /api/projects/{project}                            # delete project (requires 0 cards; admin-only in multi mode)

GET    /api/projects/{project}/cards            ?state=&type=&label=&agent=&parent=&priority=&external_id=&vetted=&limit=&cursor=
POST   /api/projects/{project}/cards
GET    /api/projects/{project}/cards/{id}
PATCH  /api/projects/{project}/cards/{id}
DELETE /api/projects/{project}/cards/{id}

POST   /api/projects/{project}/cards/{id}/claim          # identity from the session (multi mode) or X-Agent-ID
POST   /api/projects/{project}/cards/{id}/release        # same identity rule
POST   /api/projects/{project}/cards/{id}/force-release  # human-only; clears another agent's claim
# heartbeat, log, context, usage, and report-push have no REST endpoint - the
# MCP tools (`heartbeat`, `add_log`, `get_task_context`, `report_usage`,
# `report_push`) are the only interface; agents never call REST directly.

GET    /api/projects/{project}/branches               # list branches from project's GitHub repo
GET    /api/projects/{project}/usage                  # aggregated token usage
GET    /api/projects/{project}/dashboard              # project dashboard metrics
GET    /api/projects/{project}/activity   ?limit=     # flattened activity-log feed (newest first; cap 500)
POST   /api/projects/{project}/recalculate-costs      # recalculate token costs (admin-only in multi mode)
GET    /api/projects/{project}/model-rows             # the project's model rows beside the global ones (any session in multi mode)
PUT    /api/projects/{project}/model-rows             # replace the project's model rows on both channels (admin-only in multi mode)

POST   /api/projects/{project}/cards/{id}/run         # trigger remote execution (human-only)
POST   /api/projects/{project}/cards/{id}/stop        # stop running task (human-only)
POST   /api/projects/{project}/cards/{id}/message     # send chat message to running container (human-only)
POST   /api/projects/{project}/cards/{id}/promote     # promote interactive session to autonomous (human-only)
POST   /api/projects/{project}/stop-all               # stop all running tasks (human-only)
POST   /api/agent/status                               # task-backend worker-status callback (HMAC-signed; task-backend required)
GET    /api/agent/task-skills-source                   # task-skills {git_remote_url, ref} pointer (HMAC-signed; task-backend required)
GET    /api/chat/task-skills-source                    # same shape for the chat backend (HMAC-signed; chat-backend required)
GET    /api/agent/git-credentials  ?project=&card_id=  # mid-run project git-token refresh (HMAC-signed; task-backend required)
GET    /api/backend/health                             # proxied backend /health (capacity meter; 2s cached; fixed path)
GET    /api/about                                      # build and recent changes of CM and each configured backend (any session in multi mode; backend probes 2s cached, 3s bound)
GET    /api/backends/{backend}/images                  # proxied backend /images (worker-image picker; agent|chat; 30s cached; admin-gated in multi mode)
GET    /api/worker/logs  ?project=&card_id=            # SSE log stream (card-scoped or project-scoped; fixed path; task-backend required)
GET    /api/v1/cards/{project}/{id}/autonomous         # backend autonomous-flag read (HMAC-signed; task-backend required)
# /api/agent/* - task-backend callback path; /api/chat/* - chat-backend callback path (paths are fixed)

GET    /api/worker/git-credentials  ?host=&path=       # per-repo git credentials for chat workers and the architect (bearer-authed, not HMAC; chat manager plus an enabled, keyed chat or architect backend required)

GET    /api/chats                                      ?project=&status=&kind=&created_by=&limit=
POST   /api/chats                                      # create a new chat session (cold)
GET    /api/chats/models                               ?kind=chat|architect  # model picker source (openrouter|endpoint|claude_code)
GET    /api/chats/{id}
PATCH  /api/chats/{id}                                 # rename a session
DELETE /api/chats/{id}                                 # delete session and transcript
POST   /api/chats/{id}/open                            # start (or reattach to) the chat container
POST   /api/chats/{id}/end                             # stop the container; flip to cold
POST   /api/chats/{id}/clear                           # clear worker context + mark transcript
POST   /api/chats/{id}/messages                        # send a user message into the active container
POST   /api/chats/{id}/cap                             # change a blueprint session's cost cap
POST   /api/chats/{id}/mode                            # switch a blueprint session's mode
GET    /api/chats/{id}/messages                        ?since_seq=|tail=1|before_seq=&limit=  # transcript pages
GET    /api/chats/{id}/stream                          ?since_seq=           # SSE stream of new entries
GET    /api/chats/{id}/blueprint                       # blueprint view, read from the architect (architect sessions only)
GET    /api/chats/{id}/blueprint/artifacts/{stage}/{version}  # one artifact version (?slice=SL<n> for a slice's), read from the architect

POST   /api/sync                                       ?repo=                # trigger git sync
GET    /api/sync                                       # sync status per boards repo

GET    /api/playbooks                                  # list playbook summaries, `pinned` set for the viewer's pins (optional subsystem; see below)
POST   /api/playbooks                                  # create playbook (title, description?, entries?)
GET    /api/playbooks/{id}                             # resolved detail
PATCH  /api/playbooks/{id}                             # update title/description; humans: runnable, base_branch
DELETE /api/playbooks/{id}                             # delete playbook
POST   /api/playbooks/{id}/entries                     # append entry (card reference or manual step)
PATCH  /api/playbooks/{id}/entries/{entryId}            # update entry (done/note/text/position)
DELETE /api/playbooks/{id}/entries/{entryId}            # remove entry
POST   /api/playbooks/{id}/followups                   # add follow-up (text, cards?, position?)
PATCH  /api/playbooks/{id}/followups/{followupId}       # update follow-up (done/text/cards/position)
DELETE /api/playbooks/{id}/followups/{followupId}       # remove follow-up
PUT    /api/playbooks/{id}/pin                         # pin for the viewer (204; 404 unknown playbook)
DELETE /api/playbooks/{id}/pin                         # unpin for the viewer (204)
POST   /api/playbooks/{id}/run                         # run or resume a runnable playbook (human-only; MCP equivalent: `run_playbook`)
POST   /api/playbooks/{id}/stop                        # stop the run and kill every live worker of its cards on this instance (human-only)

GET    /api/task-skills                                # list available task skill names
GET    /api/app/config                                 # server-side app config (slim pre-login payload in multi mode)
GET    /api/models                                     # model catalog for the card model-pin pickers (source: openrouter|endpoint|none); ?channel=endpoint|claude_code for one channel's list
GET    /api/jira/status                                # Jira connection status ({"configured":false} when jira.site_url is unset)
GET    /api/jira/epics/{key}/preview                   # epic tree with import markers and defaults
POST   /api/jira/epics/{key}/import                    # start a background import of selected issues (human-only); 202 {import_id}
GET    /api/jira/imports/{id}                          # a background import's state

POST   /api/images                                     # multipart image upload (content-hashed id; 10 MB cap)
GET    /api/images/{id}                                # serve stored image blob (immutable cache headers)

POST   /api/auth/login                                  # session-cookie login (multi mode only)
POST   /api/auth/logout                                 # clear session (multi mode only)
GET    /api/auth/session                                # who am I (multi mode only; 401 if not logged in)
GET    /api/auth/token/{token}                          # inspect a bootstrap/invite/reset token (multi mode only)
POST   /api/auth/token/{token}                          # redeem token: set password + auto-login (multi mode only)
POST   /api/auth/password                                # change own password (multi mode only)
GET    /api/users                                        # user roster for pickers (any session, multi mode only)

GET    /api/admin/users                                 # list accounts (admin-only, multi mode only)
POST   /api/admin/users                                 # create account + invite link (admin-only, multi mode only)
PATCH  /api/admin/users/{username}                       # update display_name/is_admin/disabled (admin-only, multi mode only)
POST   /api/admin/users/{username}/invite                 # regenerate invite/reset link (admin-only, multi mode only)
GET    /api/admin/credentials                            # list GitHub credential pool metadata (admin-only, multi mode only)
POST   /api/admin/credentials                            # add a pool credential (admin-only, multi mode only)
PUT    /api/admin/credentials/{name}                      # rotate secret / update metadata / disable (admin-only, multi mode only)
DELETE /api/admin/credentials/{name}                      # remove a pool credential (admin-only, multi mode only)

GET    /api/admin/chats                                  # list all chat sessions, metadata only (both auth modes; admin-gated only in multi; chat manager required)
POST   /api/admin/chats/{id}/end                          # force-end any session (both auth modes; admin-gated only in multi; chat manager required)
DELETE /api/admin/chats/{id}                              # delete any session (both auth modes; admin-gated only in multi; chat manager required)

GET    /api/admin/model-blacklist                           # blacklisted models with reasons (both auth modes; admin-gated only in multi)
POST   /api/admin/model-blacklist                           # blacklist one model by hand (both auth modes; admin-gated only in multi)
DELETE /api/admin/model-blacklist/{slug...}                 # delist one model (both auth modes; admin-gated only in multi)
GET    /api/admin/model-rows                                # global model rows per channel, the channel defaults, the agent's channels (both auth modes; admin-gated only in multi)
PUT    /api/admin/model-rows/{channel}                      # replace one channel's global model rows (both auth modes; admin-gated only in multi)

GET    /api/admin/selector/ladders                          # per-role tier ladders, stored or built-in (both auth modes; admin-gated only in multi)
PUT    /api/admin/selector/ladders                          # replace both ladders (both auth modes; admin-gated only in multi)
GET    /api/admin/selector/candidates                       # selector inputs: candidates, favorites, blacklist, floor (both auth modes; admin-gated only in multi)
POST   /api/admin/selector/preview                          # picks and panel seats under a ladder, not stored (both auth modes; admin-gated only in multi)

GET    /api/llm-channel                                     # LLM channel mode, work in flight per mode, newest subscription usage readings (any session in multi mode)
PUT    /api/admin/llm-channel                               # switch the LLM channel mode (both auth modes; admin-gated only in multi)
GET    /api/sentinel                                        # Sentinel status and settings (any session in multi mode)
PUT    /api/admin/sentinel                                  # replace Sentinel settings (both auth modes; admin-gated only in multi)
GET    /api/projects/{project}/cards/{id}/sentinel          # the card's last run facts as Sentinel sees them

GET    /api/attention                                       # what waits for a person, newest first (any session in multi mode; blueprints scoped to the caller)

GET    /api/events                                     ?project=             # SSE stream of board events
GET    /healthz                                        # liveness probe (shallow)
GET    /readyz                                         # readiness probe (dependency-checked)

POST   /mcp                                            # MCP Streamable HTTP (Bearer auth when mcp_api_key is set)
GET    /mcp                                            # MCP Streamable HTTP SSE channel
DELETE /mcp                                            # MCP Streamable HTTP session close
```

**Admin/debug server:** when `admin_port` is configured (non-zero), a separate
HTTP server binds to `admin_bind_addr` (default `127.0.0.1`) and serves:

- `GET /metrics` - Prometheus text exposition format.
- `GET /debug/pprof/*` - Go runtime profiling (heap, goroutine, profile, etc.).

Neither endpoint is exposed on the main listener. The admin listener has no
built-in authentication - keep it loopback-only, or gate it with a firewall,
NetworkPolicy, or service-mesh rule.

**Body size:** every request body is capped at 5 MB (413 `CONTENT_TOO_LARGE`);
`POST /api/images` raises its own cap to 11 MB.

**Agent identification:** the `X-Agent-ID` header supplies agent identity. It
is required on `/claim` and `/release` (400 without it) and on any mutation of
a claimed card, where the value must match `assigned_agent` (403
`AGENT_MISMATCH`). It also gates human-only fields and human-only endpoints
(`/run`, `/stop`, `/message`, `/promote`, `/force-release`, `/stop-all`): those
require a value beginning with `human:`. Read endpoints, project CRUD, sync,
branches, app config, task-skills, healthz, and readyz do not require the
header. Request bodies never carry an `agent_id` field; one is silently
ignored if present.

In `auth.mode: multi`, a logged-in session's identity (`human:<username>`)
takes precedence over `X-Agent-ID` on any request that carries a valid session
cookie; the header is consulted only when there is no session (MCP, HMAC
backend callbacks, or `auth.mode: none`). This upgrades the claim/release
ownership check from a courtesy into real enforcement - see §
Authentication (multi mode).

`PATCH /api/projects/{project}/cards/{id}` derives its commit-author identity,
activity-log entry, and SSE event `agent` from this same resolved identity, so
a UI-driven patch commits as `[agent:human:alice] CARD-001: ...` rather than
the generic `[contextmatrix]` marker - see domain rule 5 in
[data-model.md](data-model.md).

**Identity is a tag, not auth (`auth.mode: none`).** In `none` mode
ContextMatrix is single-tenant with no auth layer below `X-Agent-ID`; spoofing
it accomplishes nothing because there is no permission gradient to escalate
into. The `human:` prefix gates workflow contracts (only humans promote), not
security boundaries - true in both modes, since MCP has no session concept.
The web UI generates a per-browser identity (`human:web-<8 hex chars>`) and
never prompts the operator for a username. Routes that act on behalf of the
web UI fall back to `human:web` or `human:api` when no header is present. In
`multi` mode these fallbacks are unreachable on session-gated routes: the
session guard has already rejected any request with no session. See § Trust
model in `AGENTS.md` and in [architecture.md](architecture.md).

**CSRF protection:** every state-changing request on the main listener must
carry `X-Requested-With: contextmatrix`. The web UI sets this header on every
non-GET fetch in `web/src/api/client.ts`. Cross-origin browsers cannot set
custom headers on a "simple request" without a CORS preflight, and the server
serves no permissive CORS for state-changing routes, so a missing header is
rejected with 403 `BAD_REQUEST` before any handler runs. Exempt:

- `GET` / `HEAD` / `OPTIONS` on any route (read-only).
- `/api/agent/*`, `/api/chat/*` - backend callback paths, authenticated via
  per-backend HMAC; not browser paths.
- `/mcp` - Bearer-authed MCP endpoint.
- `/healthz`, `/readyz` - probe endpoints.

Everything else, including `/api/auth/*`, `/api/admin/*`, and `/api/chats/*`,
is guarded. A new state-changing route opts in by not being on this list.

**Request correlation:** every response carries an `X-Request-ID` header. A
client-supplied `X-Request-ID` matching `[A-Za-z0-9._-]{1,128}` is echoed;
otherwise the server generates a UUID. The same id is the `request_id`
attribute on every structured log line the request produces.

**Error response format:**

```json
{
  "error": "invalid state transition",
  "code": "INVALID_TRANSITION",
  "details": "cannot transition from 'todo' to 'done'; valid targets: [in_progress]"
}
```

`details` is omitted when empty. Downstream error strings that look like
go-git transport errors, ssh/exec failures, or absolute filesystem paths are
replaced with stable labels (`"git remote unreachable"`, `"git operation
failed"`, `"filesystem error"`) before they reach a client; JSON decoder
errors become `"invalid JSON at offset N"`, `"invalid type for field ..."`,
or `"request body is empty"`. The raw error is always logged server-side with
the request's `request_id`.

**Response codes:**

| Status | When                                                                                                                                                                                                                                                                                             |
| ------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| 200    | GET, PUT, PATCH; `POST /claim`, `/release`, `/force-release`, `/stop-all`, `/api/agent/status`, `/api/chats/{id}/open`, `/api/chats/{id}/end`; `POST /api/admin/model-blacklist` (body echoes the slug and whether a row was created); `DELETE /api/admin/model-blacklist/{slug}` (body reports what was deleted); playbook entry DELETE (returns the playbook) |
| 201    | `POST /api/projects`, `POST .../cards`, `POST /api/playbooks`, `POST /api/playbooks/{id}/entries`, `POST /api/chats`, `POST /api/admin/users`, `POST /api/admin/credentials`, `POST /api/images`                                                                                                 |
| 202    | Async work kicked off: `POST .../run`, `/stop`, `/message`, `/promote`, `POST /api/chats/{id}/messages`, `/api/chats/{id}/clear`                                                                                                                                                                 |
| 204    | DELETE of a card, project, playbook, chat, admin chat, or credential; `POST /api/auth/logout`, `POST /api/auth/password`; `GET /api/worker/logs` when no session manager is wired                                                                                                                |
| 207    | `POST .../stop-all` when some cards stopped and others failed to update                                                                                                                                                                                                                          |
| 400    | Malformed input: bad JSON, missing or bad path/query param, unknown filter value, missing CSRF header (`BAD_REQUEST`); unknown task-skill name (`VALIDATION_ERROR`)                                                                                                                              |
| 401    | No or expired session in multi mode (`UNAUTHORIZED`); bad bearer on `/mcp` or `GET /api/worker/git-credentials` in either mode                                                                                                                                                                   |
| 403    | `AGENT_MISMATCH`, `HUMAN_ONLY_FIELD`, `CARD_NOT_VETTED`, `PROTECTED_BRANCH`, `INVALID_SIGNATURE`, `FORBIDDEN` (non-admin on an admin route), or the CSRF guard (`BAD_REQUEST`)                                                                                                                   |
| 404    | Unknown project, card, parent, playbook, entry, chat, image, user, one-time token, credential, backend name, model slug, or model-row channel                                                                                                                                                    |
| 409    | Conflicts: invalid transition, claim state, dependencies, duplicates, running worker, terminal card, last active admin, bound credential, cold chat session                                                                                                                                      |
| 410    | One-time token already redeemed or expired (`TOKEN_INVALID`)                                                                                                                                                                                                                                     |
| 413    | Request body, chat message, or image over its cap (`CONTENT_TOO_LARGE`)                                                                                                                                                                                                                          |
| 415    | Unsupported or animated image (`IMAGE_UNSUPPORTED`, `IMAGE_ANIMATED`)                                                                                                                                                                                                                            |
| 422    | Mutation body semantically invalid: unknown type/state/priority/phase, bad model pin or model row, field too long, invalid verify or project config, short password, invalid username (`VALIDATION_ERROR`)                                                                                       |
| 429    | `TOO_MANY_CHATS`, `TOO_MANY_SUBSCRIBERS`, `RATE_LIMITED` (with `Retry-After`)                                                                                                                                                                                                                    |
| 500    | `INTERNAL_ERROR`, `SYNC_ERROR`                                                                                                                                                                                                                                                                   |
| 502    | Backend webhook or probe failed (`BACKEND_UNAVAILABLE`); git-token mint failed on a credentials endpoint (`INTERNAL_ERROR`)                                                                                                                                                                      |
| 503    | `BACKEND_DISABLED`, `SYNC_DISABLED`, `LOGIN_BUSY` (with `Retry-After: 1`), `REMOTE_UNREACHABLE` (shared boards), `/readyz` check failed                                                                                                                                                          |

**Error code / HTTP status mapping:**

| Code                          | HTTP    | Meaning                                                                                                                                                                                    |
|-------------------------------|---------|--------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| `BAD_REQUEST`                 | 400/403 | Malformed input or unknown filter value (400); missing CSRF header (403)                                                                                                                   |
| `VALIDATION_ERROR`            | 422     | Mutation body semantically invalid. Also 400 for an unknown task-skill name, 409 for "last active admin" and "credential bound to projects", 404 for an unknown credential name            |
| `UNAUTHORIZED`                | 401     | No or expired session (multi mode); bad bearer on `GET /api/worker/git-credentials`                                                                                                        |
| `FORBIDDEN`                   | 403     | Authenticated but not admin, on an admin-gated route (multi mode)                                                                                                                          |
| `RATE_LIMITED`                | 429     | Too many failed logins for one account+IP; `Retry-After` header set                                                                                                                        |
| `LOGIN_BUSY`                  | 503     | argon2id concurrency gate saturated; `Retry-After: 1` header set                                                                                                                           |
| `TOKEN_INVALID`               | 404/410 | One-time token unknown (404), or already redeemed/expired (410)                                                                                                                            |
| `USER_NOT_FOUND`              | 404     | Unknown username on an admin user-management route                                                                                                                                         |
| `PROJECT_NOT_FOUND`           | 404     | Project slug does not exist                                                                                                                                                                |
| `PROJECT_EXISTS`              | 409     | Project slug already exists                                                                                                                                                                |
| `PROJECT_HAS_CARDS`           | 409     | `DELETE /api/projects/{project}` on a project that still has cards                                                                                                                         |
| `CARD_NOT_FOUND`              | 404     | Card ID does not exist in the project                                                                                                                                                      |
| `CARD_EXISTS`                 | 409     | Card ID collision on create                                                                                                                                                                |
| `PARENT_NOT_FOUND`            | 404     | Referenced parent card does not exist                                                                                                                                                      |
| `INVALID_TRANSITION`          | 409     | State transition not allowed by the project config; also a claim or promote on a terminal card                                                                                             |
| `DEPENDENCIES_NOT_MET`        | 409     | `depends_on` references an unknown, cross-project, or self card, or forms a cycle; a transition or `PATCH` into `in_progress`, or a run, while a dependency is not `done`                  |
| `ALREADY_CLAIMED`             | 409     | Card is claimed by another agent (on a shared board the details name the holding instance)                                                                                                 |
| `NOT_CLAIMED`                 | 409     | Release or force-release on a card with no claim                                                                                                                                           |
| `AGENT_MISMATCH`              | 403     | Caller does not own the claim on the card                                                                                                                                                  |
| `CARD_NOT_VETTED`             | 403     | Non-human claim, or `POST .../run` by any caller, on an external card with `vetted: false`                                                                                                 |
| `HUMAN_ONLY_FIELD`            | 403     | Non-human caller on a human-only field or endpoint                                                                                                                                         |
| `PROTECTED_BRANCH`            | 403     | MCP `report_push` targeted `main` / `master`                                                                                                                                               |
| `REVIEW_ATTEMPTS_CAPPED`      | 409     | Review attempts limit reached                                                                                                                                                              |
| `CHAT_NOT_FOUND`              | 404     | Chat session ID does not exist (or belongs to another user in multi mode)                                                                                                                  |
| `HANDOFF_TAKEN`               | 409     | A blueprint was already started from this hand-off                                                                                                                                         |
| `HANDOFF_REPLACED`            | 409     | A newer hand-off in the chat replaced the one named                                                                                                                                        |
| `CHAT_KIND_UNAVAILABLE`       | 409     | No backend is configured for the chat session's kind (for example no architect backend for a blueprint)                                                                                    |
| `BLUEPRINT_NOT_FOUND`         | 404     | Chat session is not a blueprint, or the architect answered 404 for the blueprint, artifact or route                                                                                        |
| `INVALID_CHAT_INPUT`          | 400     | Chat session input rejected (for example a negative `cost_cap_usd`); the reason is in `details`                                                                                            |
| `INVALID_MODEL`               | 400     | Chat `model` not in the active model source (on Claude Code: not an alias or ID)                                                                                                           |
| `TOO_MANY_CHATS`              | 429     | `chat.max_concurrent` reached, or 32 subscribers already on one chat stream                                                                                                                |
| `TOO_MANY_SUBSCRIBERS`        | 429     | 128 concurrent `GET /api/events` subscribers already connected                                                                                                                             |
| `WORKER_CONFLICT`             | 409     | Card already queued or running: a run trigger, or a delete of an unfinished card while the worker is live                                                                                  |
| `WORKER_NOT_RUNNING`          | 409     | Card is not running; also a cold chat session                                                                                                                                              |
| `BACKEND_DISABLED`            | 503     | No task backend (or no such backend) configured                                                                                                                                            |
| `BACKEND_UNAVAILABLE`         | 502     | Backend webhook or probe failed                                                                                                                                                            |
| `BACKEND_NOT_FOUND`           | 404     | `{backend}` is not `agent` or `chat`                                                                                                                                                       |
| `INVALID_SIGNATURE`           | 403     | HMAC signature or `X-Webhook-Timestamp` missing, wrong, replayed, or outside the 5-minute skew window                                                                                      |
| `CONTENT_TOO_LARGE`           | 413     | Message, request body, or image exceeds the size cap                                                                                                                                       |
| `NO_GITHUB_REPO`              | 404     | Project `repo` is not a GitHub URL                                                                                                                                                         |
| `SYNC_DISABLED`               | 503     | Sync trigger with no remote configured                                                                                                                                                     |
| `SYNC_ERROR`                  | 500     | Sync cycle raised an error                                                                                                                                                                 |
| `REMOTE_UNREACHABLE`          | 503     | Shared boards: a push-verified write could not reach the remote; the board is unchanged, retry                                                                                             |
| `PLAYBOOK_NOT_FOUND`          | 404     | Unknown playbook id                                                                                                                                                                        |
| `PLAYBOOK_ENTRY_NOT_FOUND`    | 404     | Unknown entry id                                                                                                                                                                           |
| `PLAYBOOK_FOLLOWUP_NOT_FOUND` | 404     | Unknown follow-up id                                                                                                                                                                       |
| `PLAYBOOK_ENTRY_EXISTS`       | 409     | Duplicate `{project, card}` entry                                                                                                                                                          |
| `PLAYBOOK_RUN_ACTIVE`         | 409     | `runnable: false` or `base_branch` while a run is `running` or `waiting`; a card's own run trigger while its owning playbook run is active; deleting the playbook while its run is active  |
| `PLAYBOOK_RUN_INACTIVE`       | 409     | `POST .../stop` when the playbook has no active run                                                                                                                                        |
| `PLAYBOOK_MOVE_DURING_RUN`    | 409     | `PATCH .../entries/{entryId}` with a `position` that moves the entry while a run is `running` or `waiting`                                                                                 |
| `PLAYBOOK_UNCHECK_DURING_RUN` | 409     | `PATCH .../entries/{entryId}` with `done: false` on a done manual entry while a run is `running` or `waiting`                                                                              |
| `CARD_REOPEN_DURING_RUN`      | 409     | A card would leave `done` or `not_planned` while a playbook holding it has a `running` or `waiting` run; `details` name the playbook                                                       |
| `PLAYBOOK_LOCKED`             | 409     | `PATCH` on a card changes one of the five fields a runnable playbook forces                                                                                                                |
| `PLAYBOOK_NOT_RUNNABLE`       | 409     | An operation that requires `runnable: true` is called on a playbook that is not runnable                                                                                                   |
| `PLAYBOOK_CARD_OWNED`         | 422     | `runnable: true` and a card entry already belongs to another runnable playbook                                                                                                             |
| `PLAYBOOK_PROJECT_NO_REPO`    | 422     | `runnable: true` and a card entry's project has no GitHub repository URL                                                                                                                   |
| `PLAYBOOK_CARD_NOT_VETTED`    | 422     | `runnable: true` and a non-terminal card entry is imported content not yet vetted                                                                                                          |
| `PLAYBOOK_CARD_FORCE_FAILED`  | 422     | `runnable: true` and one or more card entries would not take the forced settings; `details` names them as `project/card`. Cards forced before them keep their settings; the flag stays off |
| `IMAGE_NOT_FOUND`             | 404     | Unknown or malformed image id                                                                                                                                                              |
| `IMAGE_UNSUPPORTED`           | 415     | Image format not png/jpeg/gif/webp (animated WebP lands here too)                                                                                                                          |
| `IMAGE_ANIMATED`              | 415     | Multi-frame GIF                                                                                                                                                                            |
| `IMAGE_MISSING_FILE`          | 400     | Multipart form missing the `file` field                                                                                                                                                    |
| `IMAGE_INVALID_PAYLOAD`       | 400     | Malformed multipart body                                                                                                                                                                   |
| `MODEL_NOT_BLACKLISTED`       | 404     | `DELETE /api/admin/model-blacklist/{slug}` for a slug not on the list                                                                                                                      |
| `CHANNEL_NOT_FOUND`           | 404     | `PUT /api/admin/model-rows/{channel}` for a channel other than `endpoint` or `claude_code`                                                                                                 |
| `CATALOG_UNAVAILABLE`         | 503     | `GET /api/admin/selector/candidates` or `POST /api/admin/selector/preview` before the candidate catalog has refreshed once, or when none is configured                                     |
| `JIRA_NOT_CONFIGURED`         | 404     | A Jira epic or import route when Jira is not configured or playbooks are disabled                                                                                                          |
| `JIRA_ISSUE_NOT_FOUND`        | 404     | The Jira issue does not exist or the credentials cannot see it                                                                                                                             |
| `JIRA_IMPORT_NOT_FOUND`       | 404     | `GET /api/jira/imports/{id}` for an unknown import, one finished over an hour ago, or one another instance ran                                                                             |
| `JIRA_NOT_EPIC`               | 422     | The Jira issue is not epic-level                                                                                                                                                           |
| `JIRA_PLAYBOOK_RUNNING`       | 409     | `POST /api/jira/epics/{key}/import` while the epic's playbook has a `running` or `waiting` run                                                                                             |
| `JIRA_AUTH_FAILED`            | 502     | Jira rejected the credentials; `details` names a login CAPTCHA when Jira reports one                                                                                                       |
| `JIRA_REQUEST_REJECTED`       | 502     | Jira refused the request with another 4xx; `details` carries its message                                                                                                                   |
| `JIRA_UNAVAILABLE`            | 502     | Jira failed, was unreachable, or timed out                                                                                                                                                 |
| `JIRA_RATE_LIMITED`           | 503     | Jira's 429 outlasted the wait; nothing was written                                                                                                                                         |
| `JIRA_IMPORT_UNAVAILABLE`     | 503     | `POST /api/jira/epics/{key}/import` while the server shuts down; nothing was written                                                                                                       |
| `INTERNAL_ERROR`              | 500/502 | Unhandled server error (500); credential mint failure (502)                                                                                                                                |

**Error codes relevant to vetting:**

| Code               | HTTP | When                                                                                                                                                      |
| ------------------ | ---- | --------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `CARD_NOT_VETTED`  | 403  | A non-human agent calls `POST /claim`, or any caller calls `POST /run`, on a card with `source != null && vetted == false`.                               |
| `HUMAN_ONLY_FIELD` | 403  | A caller without the `human:` prefix sets a human-only field on card create or PATCH (list under § Card Endpoints), or calls a human-only endpoint.       |

## Authentication (multi mode)

`/api/auth/*`, `/api/users`, and the user, credential, and chat routes under
`/api/admin/*` are registered only when `auth.mode: multi` (the config
default - see the `auth` block in `config.yaml.example`). In `auth.mode:
none` the router skips these routes and the `sessionGuard` middleware
entirely, so a request against them gets a plain `404 page not found` (no
JSON body), not `401`. See § Trust model in [architecture.md](architecture.md)
for the security-review framing; this section documents the wire contract.
Setup and operations are in [authentication.md](authentication.md).

**Exception:** the chat-administration routes (`GET /api/admin/chats`,
`POST /api/admin/chats/{id}/end`, `DELETE /api/admin/chats/{id}`), the
model-blacklist routes (`GET`/`POST /api/admin/model-blacklist`,
`DELETE /api/admin/model-blacklist/{slug...}`), the model-rows routes
(`GET /api/admin/model-rows`, `PUT /api/admin/model-rows/{channel}`) and the
selector routes (`GET`/`PUT /api/admin/selector/ladders`,
`GET /api/admin/selector/candidates`, `POST /api/admin/selector/preview`) are
registered in **both** auth modes -
chat administration and model-selection tracking and steering do not
depend on the auth system.
The chat routes are documented above; the rest at the end of this section.

**Session gate.** `sessionGuard` runs on every request in multi mode and
rejects any request with no valid session - reads as well as writes. A
rejected cookie is cleared in the 401 response. Exempt paths (reachable
without a session):

| Path                                       | Why                                                      |
| ------------------------------------------ | -------------------------------------------------------- |
| `/healthz`, `/readyz`                      | Probes                                                   |
| `/mcp`                                     | Bearer-authed                                            |
| `/api/auth/*`                              | Login flow (`/session` and `/password` self-enforce 401) |
| `/api/app/config`                          | Serves a slim pre-login payload                          |
| `/api/agent/*`, `/api/chat/*`, `/api/v1/*` | HMAC-signed backend callbacks                            |
| `/api/worker/*`                            | Bearer-authed worker channel (§ Worker Endpoints)        |

The browser-facing `/api/worker/logs` and `/api/backend/health` are carved
out of those prefixes and do require a session.

**Admin gate.** `requireAdmin` layers on top of the session gate. It guards
every `/api/admin/*` route below plus five other call sites: `POST
/api/projects`, `PUT /api/projects/{project}`, `DELETE
/api/projects/{project}`, `POST /api/projects/{project}/recalculate-costs`,
and `GET /api/backends/{backend}/images`. Ordinary card work - claim, release,
update, transition, activity - needs only a valid session, any role.

**The 401 / 403 contract:**

| Status | Code           | Meaning                                                                                                        |
| ------ | -------------- | -------------------------------------------------------------------------------------------------------------- |
| 401    | `UNAUTHORIZED` | No session cookie, or the session is invalid/expired/for a disabled user. The SPA redirects to the login page. |
| 403    | `FORBIDDEN`    | A valid session exists but the user is not an admin, on an admin-gated route.                                  |

Neither code is returned in `auth.mode: none`.

**Session cookie:** `cm_session` - `HttpOnly`, `SameSite=Lax` always,
`Secure` when the request arrived over TLS (directly or via
`X-Forwarded-Proto: https`). The value is a random 256-bit token; only its
SHA-256 hash is persisted, so a stolen `auth.db` yields no usable session. A
session idle for more than 5 minutes gets a sliding renewal to `now +
auth.session_idle_ttl` (default `720h`) on its next validated request, and the
response re-sets the cookie with the refreshed `Max-Age`.

**CSRF still applies.** `/api/auth/*` and `/api/admin/*` are not on the
CSRF-exempt list: every non-GET call, including `POST /api/auth/login`, needs
`X-Requested-With: contextmatrix` or is rejected with 403 `BAD_REQUEST` before
credentials are checked.

The HMAC-signed backend channels (`/api/agent/*`, `/api/chat/*`, `/api/v1/*`)
and the bearer-authed `GET /api/worker/git-credentials` exist in both auth
modes and are unrelated to sessions - see § Worker & Backend Endpoints and
§ Worker Endpoints.

### POST /api/auth/login

```json
{ "username": "alice", "password": "correct-horse-battery" }
```

On success, sets the `cm_session` cookie and returns **200** with the session
identity:

```json
{ "username": "alice", "display_name": "Alice Nakamura", "is_admin": true }
```

Failures are uniform: an unknown username, a disabled account, a wrong
password, and an account whose invite was never redeemed all return **401
`UNAUTHORIZED`** ("invalid credentials"). A username longer than 32
characters is rejected the same way before the limiter is consulted.

Repeated failures for the same (normalized username, client IP) pair trip an
in-memory rate limiter: the first two failures are free, the third blocks for
1 second, doubling per further failure up to a 5-minute cap. A blocked
attempt returns **429 `RATE_LIMITED`** with a `Retry-After` header (whole
seconds, rounded up).

Each login runs a memory-hard argon2id derivation, so the login path is
capped to four concurrent derivations (peak 256Mi). A request that arrives
while all four slots are held is rejected immediately with **503
`LOGIN_BUSY`** and `Retry-After: 1` - never queued, and never counted against
the account+IP limiter.

The client IP is the TCP peer address; `X-Forwarded-For` is not consulted,
since honoring it without a trusted-proxy allowlist would let any client
spoof its limiter key. Behind a reverse proxy all logins share the proxy's IP
in limiter keys - the per-account half still applies.

```bash
curl -i -X POST http://localhost:8080/api/auth/login \
  -H 'Content-Type: application/json' \
  -H 'X-Requested-With: contextmatrix' \
  -d '{"username":"alice","password":"correct-horse-battery"}'
```

### POST /api/auth/logout

No request body - deletes the session behind the `cm_session` cookie (if any)
and clears the cookie. Idempotent: always **204 No Content**.

### GET /api/auth/session

"Who am I." Router-exempt from the session gate (so the login page can probe
it without a redirect loop), but the handler enforces auth itself: **401
`UNAUTHORIZED`** with no valid session, otherwise **200** with the same shape
as the login response.

### GET /api/auth/token/{token}

Inspects a one-time token (bootstrap / invite / password-reset link) without
consuming it, so the redemption page can render the right form.

```json
{ "purpose": "invite", "username": "bob" }
```

`purpose` is `bootstrap`, `invite`, or `reset`. `username` is always present
and is `""` for a bootstrap token (the account does not exist yet).

**Errors:**

| Status | Code            | When                                           |
| ------ | --------------- | ---------------------------------------------- |
| 404    | `TOKEN_INVALID` | Unknown token                                  |
| 410    | `TOKEN_INVALID` | Token already redeemed or past its 48-hour TTL |

### POST /api/auth/token/{token}

Redeems the token: sets a password and logs the user in.

```json
{ "username": "bob", "display_name": "Bob Okafor", "password": "correct-horse-battery" }
```

`username` / `display_name` apply only to a `bootstrap` token, where they
create the first admin account (`is_admin: true` unconditionally). For
`invite` / `reset` tokens only `password` is read; redeeming a `reset` token
also kills every other live session for the account.

On success: sets the `cm_session` cookie, returns **200** with the session
identity (same shape as login). Password and username validation run before
the token is consumed, so a 422 does not burn the link; the bootstrap-closed
check runs after consumption, so that 409 does.

**Errors:**

| Status | Code               | When                                                                                             |
| ------ | ------------------ | ------------------------------------------------------------------------------------------------ |
| 400    | `BAD_REQUEST`      | Malformed JSON body                                                                              |
| 404    | `TOKEN_INVALID`    | Unknown token                                                                                    |
| 409    | `VALIDATION_ERROR` | Bootstrap token redeemed after a user already exists                                             |
| 410    | `TOKEN_INVALID`    | Token already redeemed or expired                                                                |
| 422    | `VALIDATION_ERROR` | `password` under 10 characters                                                                   |
| 422    | `VALIDATION_ERROR` | (bootstrap only) username invalid - "1-32 chars: a-z 0-9 . _ -, no leading/trailing punctuation" |
| 422    | `VALIDATION_ERROR` | (bootstrap only) username already taken                                                          |

### POST /api/auth/password

Self-service password change for the logged-in caller. Router-exempt like
`/session`; the handler enforces auth itself.

```json
{ "current_password": "correct-horse-battery", "new_password": "another-correct-horse" }
```

Checks `new_password` length first, then verifies `current_password`, sets
the new one, and deletes every other session for the account - the calling
session survives. Returns **204 No Content**.

**Errors:**

| Status | Code               | When                                       |
| ------ | ------------------ | ------------------------------------------ |
| 401    | `UNAUTHORIZED`     | No session, or `current_password` is wrong |
| 422    | `VALIDATION_ERROR` | `new_password` under 10 characters         |

### GET /api/users

The user roster backing the card `assignee` pickers. Any valid session may
call it - not admin-gated. Only registered in `auth.mode: multi`.

```json
[
  { "username": "alice", "display_name": "Alice Nakamura" },
  { "username": "bob", "display_name": "Bob Okafor" }
]
```

Sorted by `username`; disabled accounts are excluded; `[]` when empty. No
`is_admin`, `disabled`, `has_password`, or `last_login_at` - this exists to
populate a picker, not to manage accounts.

**Admin endpoints.** Every route below additionally requires an admin session
(**403 `FORBIDDEN`** otherwise).

### GET /api/admin/users

Lists every account, ordered by username.

```json
[
  {
    "username": "alice",
    "display_name": "Alice Nakamura",
    "is_admin": true,
    "disabled": false,
    "has_password": true,
    "last_login_at": "2026-07-01T09:12:00Z"
  }
]
```

`has_password` is `false` for a user who has not yet redeemed their invite
link. `last_login_at` is omitted until the first successful login.

### POST /api/admin/users

Creates an account with no password and mints an invite link.

```json
{ "username": "bob", "display_name": "Bob Okafor", "is_admin": false }
```

Response **201**:

```json
{
  "user": { "username": "bob", "display_name": "Bob Okafor", "is_admin": false, "disabled": false, "has_password": false },
  "invite": { "token": "raw-one-time-token", "purpose": "invite", "expires_at": "2026-07-05T12:00:00Z" }
}
```

The server does not know its own public address, so it returns the raw token;
the admin UI builds the `/auth/token/<token>` frontend route from it. The
token is valid for 48 hours - use `POST /api/admin/users/{username}/invite`
to mint a replacement.

**Errors:** `422 VALIDATION_ERROR` - username already taken, or invalid
("1-32 chars: a-z 0-9 . _ -, no leading/trailing punctuation").

### PATCH /api/admin/users/{username}

Partial update - only keys present in the body are applied, in the order
`display_name`, `is_admin`, `disabled`:

```json
{ "display_name": "Bob O.", "is_admin": true, "disabled": false }
```

Demoting or disabling the last active admin is refused before any field is
applied. Disabling a user deletes their sessions immediately; re-enabling does
not restore them. Returns **200** with the updated account (same shape as the
list).

**Errors:**

| Status | Code               | When                           |
| ------ | ------------------ | ------------------------------ |
| 404    | `USER_NOT_FOUND`   | Unknown username               |
| 409    | `VALIDATION_ERROR` | Would leave zero active admins |

### POST /api/admin/users/{username}/invite

Mints a fresh one-time link, invalidating any earlier unused link of the same
purpose. Purpose is `invite` if the account has never had a password, `reset`
otherwise.

```json
{ "token": "raw-one-time-token", "purpose": "reset", "expires_at": "2026-07-05T12:00:00Z" }
```

**Errors:** `404 USER_NOT_FOUND`.

### GET /api/admin/credentials

Lists the GitHub credential pool - metadata only; secrets never leave the
server.

```json
[
  {
    "name": "org-app",
    "kind": "app",
    "host": "",
    "api_base_url": "",
    "app_id": 123456,
    "installation_id": 78901234,
    "created_by": "human:alice",
    "disabled": false,
    "created_at": "2026-06-01T00:00:00Z",
    "updated_at": "2026-06-01T00:00:00Z",
    "last_used_at": "2026-07-02T14:00:00Z"
  }
]
```

`kind` is `app` or `pat`. `last_used_at` is omitted until the credential is
first resolved for a token. A project binds to one pool entry via its
`.board.yaml` `github_credential` field - see [data-model.md](data-model.md).

### POST /api/admin/credentials

Validates the credential's shape, checks it live against GitHub (an `app`
entry mints an installation token; a `pat` entry probes `/rate_limit`),
encrypts the secret, and stores it.

```json
{
  "name": "org-app",
  "kind": "app",
  "host": "",
  "api_base_url": "",
  "app_id": 123456,
  "installation_id": 78901234,
  "secret": "-----BEGIN RSA PRIVATE KEY-----\n...\n-----END RSA PRIVATE KEY-----"
}
```

For `kind: "pat"`, `secret` is the token string and `app_id` /
`installation_id` are ignored. `name` must be 1-64 chars, a-z 0-9 . _ -, with
no leading/trailing punctuation. `created_by` is derived from the session.
Response **201** with the same shape as the list.

**Errors:**

| Status | Code               | When                                                                                               |
| ------ | ------------------ | -------------------------------------------------------------------------------------------------- |
| 422    | `VALIDATION_ERROR` | Bad shape (name, empty secret, `app` entry missing `app_id`/`installation_id`, key does not parse) |
| 422    | `VALIDATION_ERROR` | Credential rejected by the live GitHub check, or `name` already taken                              |
| 500    | `INTERNAL_ERROR`   | Auth master key not configured                                                                     |

### PUT /api/admin/credentials/{name}

Rotate the secret, update metadata, and/or toggle `disabled` - any subset in
one call, applied in that order (metadata, then secret, then disabled). Every
field is optional:

```json
{ "secret": "ghp_...", "host": "", "api_base_url": "", "app_id": 1, "installation_id": 2, "disabled": false }
```

A metadata change re-validates against GitHub using the stored secret merged
with the new metadata; a secret rotation re-validates the new secret against
the stored metadata. Returns **200** with the updated credential.

**Errors:**

| Status | Code               | When                                                        |
| ------ | ------------------ | ----------------------------------------------------------- |
| 404    | `VALIDATION_ERROR` | Unknown credential `name`                                   |
| 422    | `VALIDATION_ERROR` | Empty `secret` on rotate, or GitHub rejected the credential |
| 500    | `INTERNAL_ERROR`   | Auth master key not configured                              |

### DELETE /api/admin/credentials/{name}

Refuses to delete a credential that any project's `.board.yaml`
`github_credential` still references:

```json
{ "error": "credential is bound to projects", "code": "VALIDATION_ERROR", "details": "rebind first: alpha, beta" }
```

**409** in that case. Otherwise **204 No Content**, or **404
`VALIDATION_ERROR`** for an unknown `name`.

### GET /api/admin/chats

Lists every chat session on the instance - no owner scoping. Metadata and
cost totals only; transcript content is never included. Query parameters
`project`, `status`, `kind`, and `limit` behave as on `GET /api/chats` (default
500, max 5000, bad values 400); `created_by` is ignored. Registered in both auth
modes (admin-gated only in `multi`) and only when a
chat manager is wired.

**Response:** `200 OK` - array of session objects (same shape as
`GET /api/chats`).

### POST /api/admin/chats/{id}/end

Force-ends any session regardless of owner - the remedy when a stuck active
session holds a slot of the global concurrency cap. Same semantics as `POST
/api/chats/{id}/end`; returns the updated session.

**Errors:** `404 CHAT_NOT_FOUND`, `403 FORBIDDEN`.

### DELETE /api/admin/chats/{id}

Deletes any session regardless of owner. Cost tombstones survive, so
dashboard aggregates stay accurate.

**Response:** `204 No Content`, `404 CHAT_NOT_FOUND`.

There is deliberately no admin route that returns transcript content (no
messages, stream, or open).

### GET /api/admin/model-blacklist

Registered in **both** auth modes: open in `auth.mode: none` (same trust
posture as project management), admin-gated in `multi` (**403
`FORBIDDEN`** otherwise).

Returns every model the agent backend has reported incapable via the MCP
`report_incapable_model` tool or an operator has blacklisted by hand. A
blacklisted model cannot be added to an `endpoint` model row (see
`PUT /api/admin/model-rows/{channel}`); one already in a row stays there.
Only a card pin overrides the blacklist: pins accept blacklisted models.
Timestamps are unix seconds; `sample_card` is omitted when the report carried
none:

```json
{
  "models": [
    {
      "slug": "moonshotai/kimi-k3",
      "reason": "tool calls failed to parse on 3 consecutive turns",
      "sample_card": "CM-101",
      "reported_by": "agent:worker-1",
      "first_seen": 1756400000,
      "last_seen": 1756500000
    }
  ]
}
```

### POST /api/admin/model-blacklist

Blacklists one model by hand. Writes the same row an agent report does,
but never overwrites one: a slug that is already listed is left exactly as
it is (an agent's reason and sample card survive) and the response says
`created: false`. `reason` is optional and defaults to
`blacklisted by operator`; `reported_by` is the admin's username in multi
mode and `operator` in none mode. The slug is not checked against the
candidate catalog, but it must be addressable by the delist route: no
whitespace, `?`, `#` or `%`, no leading, trailing or doubled `/`, and no
`.` or `..` segment. Returns **200 OK**:

```json
{ "slug": "moonshotai/kimi-k3", "created": true }
```

Request body:

```json
{ "slug": "moonshotai/kimi-k3", "reason": "loops on tool calls" }
```

**Errors:** `400 BAD_REQUEST` (malformed JSON), `422 VALIDATION_ERROR`
(blank or malformed slug).

### DELETE /api/admin/model-blacklist/{slug...}

Removes one model from the blacklist. The path parameter is a rest wildcard
because model slugs contain a slash - request
`DELETE /api/admin/model-blacklist/moonshotai/kimi-k3` literally, no
URL-encoding. Returns **200 OK** with the deleted slug:

```json
{ "deleted": "moonshotai/kimi-k3" }
```

**Errors:** `404 MODEL_NOT_BLACKLISTED`.

### GET /api/admin/model-rows

Same registration and gating as the model-blacklist routes. Returns the
global model rows: per channel and role, the ordered models the operator
chose. `rows` always carries both channel keys, `{}` for a channel with no
rows, and a role key only for a role that has a row. `effort` appears only on
a `claude_code` row that sets one. Every card trigger and model run kind
carries its channel's rows, a project's row winning over the global one per
role (see [remote execution](remote-execution.md#post-agent_urltrigger)).

`defaults` holds each channel's default model settings from the config:
`endpoint.model` is `backends.agent.default_model` (empty without an agent
backend or when unset), and `claude_code` carries `claude_code.default_model`
and `claude_code.effort`. Empty values are sent as `""`.

`channels` lists the channels the agent backend can run on, from the config,
in this order: `endpoint` when `llm_endpoint.type` is set, `claude_code` when
`claude_code.backends` lists `agent`. It does not depend on
`GET /api/llm-channel`.

`updated_at` (RFC 3339) and `updated_by` describe the latest global row
written; both are omitted while there are no global rows.

```json
{
  "rows": {
    "endpoint": { "coder": { "models": ["z-ai/glm-5.2", "moonshotai/kimi-k3"] } },
    "claude_code": { "orchestrator": { "models": ["opus"], "effort": "high" } }
  },
  "defaults": {
    "endpoint": { "model": "deepseek/deepseek-v4-flash" },
    "claude_code": { "model": "claude-sonnet-5-5", "effort": "" }
  },
  "channels": ["endpoint", "claude_code"],
  "updated_at": "2026-12-12T12:00:00Z",
  "updated_by": "human:alice"
}
```

**Errors:** `500 INTERNAL_ERROR` (the rows could not be read).

### PUT /api/admin/model-rows/{channel}

Replaces the global rows of one channel, `endpoint` or `claude_code`, in one
transaction. A channel that is not in `channels` is still accepted. The body
names a row per role: `orchestrator`, `coder`, `reviewer`. A role that is
missing, or whose `models` list is empty, has no row afterwards. Returns
**200 OK** with the `GET` body. `updated_by` is the session's
`human:<username>` in multi mode, else the `X-Agent-ID` header, else
`human:web`.

```json
{
  "orchestrator": { "models": ["opus"], "effort": "high" },
  "coder": { "models": ["sonnet", "claude-opus-5.5"] }
}
```

A row is stored as checked, entries trimmed. Nothing is stored when any row
is rejected:

- At least one model and at most 20, none listed twice, each entry at most
  256 bytes as stored. `effort` is allowed on `claude_code` only, as one of
  `low`, `medium`, `high`, `xhigh`, `max`; empty leaves the row without its
  own effort.
- A `claude_code` entry is an alias (`opus`, `sonnet`, `haiku`, `fable`) or a
  Claude Code model ID, stored in the form Claude Code runs:
  `claude-opus-5.5` and `anthropic/claude-opus-5.5` are stored as
  `claude-opus-5-5`. The `claude_code` orchestrator row holds one model.
- On `endpoint`, an entry that is not already in the stored global row for
  the same role must be a tool-capable model on the gateway's list
  (`GET /api/models?channel=endpoint`) and must not be blacklisted. While
  that list cannot be loaded, such an entry is refused. Entries already in
  the stored row always pass, so a reorder or a removal saves while the list
  is down, and a model blacklisted after it was added stays where it is.
  The blacklist does not apply to `claude_code`.

**Errors:** `404 CHANNEL_NOT_FOUND` (a channel other than `endpoint` or
`claude_code`), `400 BAD_REQUEST` (malformed JSON), `422 VALIDATION_ERROR`
(an unknown role key or a rejected row; `details` names the role and, when
one entry is at fault, the entry as sent), `500 INTERNAL_ERROR` (the rows or
the blacklist could not be read, or the write failed).

### GET /api/projects/{project}/model-rows

Readable like `GET /api/projects/{project}`: open in none mode, any session
in multi mode. Returns the project's model rows beside the global ones.
`project` and `global` have the shape of `rows` in `GET /api/admin/model-rows`:
both channel keys always, a role key only for a role that has a row. A role
with no project row resolves to the global row. `defaults` and `channels` are as
in `GET /api/admin/model-rows`. `updated_at` (RFC 3339) and `updated_by`
describe the latest row the project holds; both are omitted while the project
has no rows.

```json
{
  "project": {
    "endpoint": { "coder": { "models": ["moonshotai/kimi-k3", "z-ai/glm-5.2"] } },
    "claude_code": {}
  },
  "global": {
    "endpoint": { "coder": { "models": ["z-ai/glm-5.2", "moonshotai/kimi-k3"] } },
    "claude_code": { "orchestrator": { "models": ["opus"], "effort": "high" } }
  },
  "defaults": {
    "endpoint": { "model": "deepseek/deepseek-v4-flash" },
    "claude_code": { "model": "claude-sonnet-5-5", "effort": "" }
  },
  "channels": ["endpoint", "claude_code"],
  "updated_at": "2026-12-12T13:00:00Z",
  "updated_by": "human:alice"
}
```

**Errors:** `404 PROJECT_NOT_FOUND`, `500 INTERNAL_ERROR` (the rows could not
be read).

### PUT /api/projects/{project}/model-rows

Open in none mode, admin-only in multi mode, like `PUT /api/projects/{project}`.
Replaces all of the project's rows, on both channels, in one transaction. The
body is keyed by channel; each channel holds a row per role, as in the body
of `PUT /api/admin/model-rows/{channel}`. Both channels are accepted whatever
`channels` lists. A missing channel, a missing role or an empty `models` list
leaves no project row for it, so the role resolves to the global row; `{}`
removes every project row. Returns **200 OK** with the `GET` body.
`updated_by` is set as on the global put.

```json
{
  "endpoint": { "coder": { "models": ["moonshotai/kimi-k3", "z-ai/glm-5.2"] } },
  "claude_code": { "reviewer": { "models": ["sonnet"], "effort": "medium" } }
}
```

Each row is checked as on `PUT /api/admin/model-rows/{channel}`, and nothing
is stored when any row is rejected. On `endpoint`, an entry counts as already
stored when it is in the project's stored row for the same role or, while the
project has no row for that role, in the global row. An override that starts
as a copy of the global row therefore saves even when that row holds a
blacklisted model or one the gateway no longer serves. Once the project has
its own row for a role, an entry only the global row holds is new to it.

**Errors:** `404 PROJECT_NOT_FOUND`, `400 BAD_REQUEST` (malformed JSON),
`422 VALIDATION_ERROR` (an unknown channel key, an unknown role key or a
rejected row; `details` starts with the channel key, then names the role and,
when one entry is at fault, the entry as sent), `500 INTERNAL_ERROR` (the rows
or the blacklist could not be read, or the write failed).

### GET /api/admin/selector/ladders

Same registration and gating as the model-blacklist pair. Returns the per-role
quality ladders the agent's selector applies, the price headroom, the built-in
ladder and headroom for reference, and whether the stored values are the
built-in ones. `ladders` always carries both roles with all four tiers;
`updated_at` (RFC 3339) is present once the ladders or the headroom have been
saved, and is the later of the two writes. Does not depend on the catalog.

```json
{
  "ladders": {
    "coder":    { "simple": 0.65, "moderate": 0.80, "complex": 0.90, "critical": 0.95 },
    "reviewer": { "simple": 0.65, "moderate": 0.76, "complex": 0.82, "critical": 0.93 }
  },
  "defaults": { "simple": 0.50, "moderate": 0.76, "complex": 0.82, "critical": 0.90 },
  "headroom": 2.0,
  "headroom_default": 1.5,
  "is_default": false,
  "updated_at": "2026-09-10T12:00:00Z"
}
```

### PUT /api/admin/selector/ladders

Replaces both ladders. Each role's map merges over the built-in ladder, so a
partial map sets only the named tiers; both roles must be present and
non-empty. A ladder must be non-decreasing from `simple` to `critical` with
every bar in `[0, 1]`. Card triggers do not carry the ladders.

`headroom` is optional: the best-value band multiplier, a number of at least
1. Absent or `0` leaves the stored headroom as it is. Both halves are
validated before either is written. Card triggers do not carry the
headroom.

```json
{
  "ladders": {
    "coder":    { "critical": 0.95 },
    "reviewer": { "complex": 0.85 }
  },
  "headroom": 2.0
}
```

Returns **200 OK** with the same body as `GET`.

**Errors:** `422 VALIDATION_ERROR` (missing role, unknown role or tier,
non-decreasing violation, bar out of range, headroom below 1; `details` names the reason),
`400 BAD_REQUEST` (malformed JSON).

### GET /api/admin/selector/candidates

The inputs the preview feeds the selector: the cached candidate catalog
(sorted by slug), the backend-level favorites, the blacklist, the catalog
quality floor, and when the catalog snapshot was built. Project favorites are
not included. Card triggers carry neither the candidates nor the favorites.

`catalog` names the catalog of the channel a card run would start on now:
`claude_code` while the LLM channel is `claude_code` and the agent is in
`claude_code.backends`, else `endpoint`. For `claude_code` the candidates are
the Claude Code catalog (catalog IDs, empty `creator`), the favorites and the
blacklist are mapped to Claude Code aliases or IDs (a slug that maps to
neither is dropped, and so is a favorite rule left empty), the stats count
Claude Code IDs as served, and `reasoning_effort` is empty.

`price_source` says where the candidate's price came from (`gateway`, `aa`,
`none`); `scored_from` is the AA slug an automatic join scored
the priors from, empty for a `model_priors` entry and for a served candidate on
the OpenRouter leg;
`prior_source` is `aa` when the priors are AA scores and `model_priors` when
an operator entry supplies them; `reasoning_effort` echoes
`llm_endpoint.reasoning_effort`, empty when unset.
An AA-scored candidate carries the same `coder_prior` and `reviewer_prior`
(see [quality priors](model-selection.md#quality-priors)).

Four fields describe the AA snapshot behind the priors:
`intelligence_index_version` is AA's page-level `intelligence_index_version`,
empty when AA sends none; `aa_scored_models` counts the AA rows with an
intelligence index; `served_scored_models` counts the gateway models with tool
use that joined to a scored AA row, counted before the allowlist and the
floor, with `model_priors` entries not counted; `best_aa_score` is the best AA
score, the normalizer behind prior 1.00. The counts and the score are `0` when
the catalog holds no AA data.

```json
{
  "catalog": "endpoint",
  "candidates": [
    {
      "slug": "z-ai/glm-5.3",
      "creator": "z-ai",
      "coder_prior": 0.841,
      "reviewer_prior": 0.841,
      "prompt_price_per_tok": 2.9e-6,
      "completion_price_per_tok": 2.9e-6,
      "context_window": 200000,
      "price_source": "gateway",
      "scored_from": "glm-5-3",
      "prior_source": "aa"
    }
  ],
  "favorites": [{ "tier": "critical", "role": "reviewer", "models": ["anthropic/claude-opus-5"] }],
  "blacklist": ["moonshotai/kimi-k2.7-code"],
  "quality_floor": 0.50,
  "catalog_refreshed_at": "2026-09-10T06:00:00Z",
  "reasoning_effort": "",
  "intelligence_index_version": "5",
  "aa_scored_models": 94,
  "served_scored_models": 27,
  "best_aa_score": 59.4
}
```

**Errors:** `503 CATALOG_UNAVAILABLE` until the first successful catalog
refresh, or when no candidate catalog is configured (no `aa_api_key`).

### POST /api/admin/selector/preview

What the shared selector would pick under the given ladders, against the
current catalog, favorites and blacklist, chosen and mapped as for `GET
/api/admin/selector/candidates`; `catalog` names which. Validated like `PUT`,
never stored.
`headroom` is optional: absent or `0` uses the stored headroom (the built-in
1.5 when none is stored); a value below 1 is `422 VALIDATION_ERROR`. For
every tier: the coder pick, the reviewer pick, and the three-seat review
panel, each with the pool report the selector produced. The single picks are
vendor-blind with no exclusions; a run's reviewer picks additionally exclude
the models that coded.

```json
{ "ladders": { "coder": { "complex": 0.90 }, "reviewer": { "complex": 0.82 } }, "headroom": 1.5 }
```

```json
{
  "catalog": "endpoint",
  "tiers": {
    "complex": {
      "coder": {
        "pick": {
          "model": "z-ai/glm-5.3", "context_window": 200000, "role": "coder",
          "requested_tier": "complex", "met_tier": "complex", "requested_bar": 0.90,
          "prior": 0.917, "has_prior": true, "source": "auto", "duplicate": false,
          "ok": true, "price_per_tok": 5.8e-6, "price_source": "gateway"
        },
        "report": {
          "rung": "complex", "bar": 0.90,
          "pool": [{ "model": "z-ai/glm-5.3", "prior": 0.917, "price_per_tok": 5.8e-6, "outcome": "selected" }],
          "filtered_out": [{ "reason": "prior-below-bar", "models": ["google/gemini-3.8-flash"] }]
        }
      },
      "reviewer": { "pick": {}, "report": {} },
      "panel": [
        { "pick": {}, "report": {}, "walked": false },
        { "pick": {}, "report": {}, "walked": true },
        { "pick": {}, "report": {}, "walked": true }
      ]
    },
    "critical": {}, "moderate": {}, "simple": {}
  }
}
```

`met_tier` below `requested_tier` means the walk descended; `ok: false`
means no rung holds a candidate for that role (the run would fall to the
agent's default model, which this endpoint does not know). A seat with
`walked: true` anchored its price band above the first seat's because every
cheaper model at the rung was already seated or belonged to a seated vendor;
`duplicate: true` marks a seat repeating an earlier one. `source` is one of
`auto`, `favorite`, `pinned`, `capable-default`; pool `outcome` is
`selected`, `in-band` or `out-of-band`.

**Errors:** `422 VALIDATION_ERROR`, `503 CATALOG_UNAVAILABLE`.

## LLM Channel Endpoints

The global LLM channel: `endpoint` sends new work through `llm_endpoint`,
`claude_code` runs it on the Claude Code subscription. See
[Claude Code subscription mode](remote-execution.md#claude-code-subscription-mode).

### GET /api/llm-channel

The mode, what is configured, the work in flight per mode and the newest
subscription usage readings. Any session in `multi` mode; open in `none` mode.

```json
{
  "mode": "claude_code",
  "switchable": true,
  "endpoint": { "type": "openrouter", "label": "OpenRouter" },
  "claude_code": true,
  "in_flight": {
    "endpoint":    { "cards": 1, "chats": 0, "blueprints": 1 },
    "claude_code": { "cards": 2, "chats": 1, "blueprints": 0 }
  },
  "exceptions": [{ "backend": "architect", "runs_on": "endpoint" }],
  "usage": [
    { "window": "five_hour", "utilization": 0.41, "status": "allowed", "resets_at": "2026-11-11T18:00:00Z", "seen_at": "2026-11-11T14:02:10Z", "stale": false },
    { "window": "seven_day", "utilization": 0.62, "status": "allowed_warning", "resets_at": "2026-11-13T14:00:00Z", "seen_at": "2026-11-11T14:02:10Z", "stale": false }
  ],
  "updated_at": "2026-11-11T09:30:00Z",
  "updated_by": "human:alice"
}
```

- `mode` is `endpoint` or `claude_code`. `switchable` is `true` when both
  `llm_endpoint` and `claude_code.oauth_token` are configured.
- `endpoint` is the configured `llm_endpoint` type with a display label
  (`OpenRouter` for `openrouter`, else `Endpoint`); `null` when `llm_endpoint`
  is unset.
- `claude_code` says whether a Claude Code token is configured. The token
  itself is never returned.
- `in_flight` always has both modes. It counts card runs whose worker is
  `queued` or `running` by the mode they were triggered in, and `active` or
  `warm-idle` chats and blueprints by their `llm_channel`. A recorded card
  run whose worker has ended, or whose card or project no longer exists, is
  closed by this read.
- `exceptions` lists each enabled backend that is not in
  `claude_code.backends`. Its `runs_on` is `endpoint`: it stays on the
  endpoint while the mode is `claude_code`; or `none` when `llm_endpoint` is
  unset: it gets no endpoint and fails closed. Empty without a token.
- `usage` is the newest reading of each subscription window, ordered by
  window: a reading with a later `resets_at` replaces the stored one; within
  the same period a `rejected` reading always wins its status, otherwise a
  higher utilization does and an equal one never clears a stored `rejected`;
  the stored utilization only rises. `status` is the vendor's
  (`allowed`, `allowed_warning`, `rejected`) and may be empty; `stale` is
  `true` once `resets_at` has passed, since the reading predates the reset.
- `updated_at` and `updated_by` describe the last switch; both are omitted
  until the first one.

### PUT /api/admin/llm-channel

Switches the mode for new work; running work keeps the mode it started in.
Admin-only in `multi` mode, open in `none` mode.

```json
{ "mode": "claude_code" }
```

Saves the mode in ops.db, publishes `llm_channel.changed` and returns
**200 OK** with the `GET` body. `updated_by` is the caller's identity, or
`human:web` without one. Switching to the current mode is accepted and
rewrites `updated_at` and `updated_by`.

**Errors:** `400 BAD_REQUEST` (malformed JSON), `403 FORBIDDEN` (non-admin in
`multi` mode), `409 BAD_REQUEST` (the mode's side is not configured),
`422 VALIDATION_ERROR` (a mode other than `endpoint` or `claude_code`).

### GET /api/sentinel

Sentinel's status and stored settings.

```json
{
  "status": {
    "enabled": true,
    "state": "watching",
    "mode": "endpoint",
    "healing": 0,
    "analysing": 0,
    "healed_today": 0,
    "spent_today_usd": 0,
    "daily_cap_usd": 20,
    "headroom": 0.85
  },
  "settings": {
    "enabled": true,
    "healing": true,
    "friction": true,
    "daily_cap_usd": 20,
    "investigate_ceiling_usd": 2,
    "headroom": 0.85,
    "analyse_every_run": false,
    "analyse_ceiling_usd": 1,
    "ecosystem": false
  },
  "updated_at": "2026-11-13T10:00:00Z",
  "updated_by": "human:alice"
}
```

`status.state` is `off`, `watching`, `working`, `paused` or `not_running`;
`reason` explains `paused` and `not_running`, and `windows` lists the
subscription usage windows in `claude_code` mode. `spent_today_usd` is the
endpoint spend ledger since 00:00 UTC; `unpriced_today` is `true` when a row of
it left out usage that had no price, so the daily cap was not applied to that
usage, and is omitted otherwise. Without an execution backend there is no
controller: the status is `off` while Sentinel is off and
`not_running` (`no execution backend`) once it is on. Before any save,
`settings` are the defaults and `updated_at` and `updated_by` are omitted.

### PUT /api/admin/sentinel

Replaces all settings with the request body (the `settings` object above,
`ecosystem` included; it defaults to `false`).
Admin-only in `multi` mode, open in `none` mode. Saves them in ops.db, wakes
the controller, publishes `sentinel.changed` and returns **200 OK** with the
`GET` body. A save that turns `enabled` or `healing` on also marks every run
Sentinel has not looked at yet as decided, so only runs launched after it are
considered. `updated_by` is the caller's identity, or `human:web` without one.

**Errors:** `400 BAD_REQUEST` (malformed JSON), `403 FORBIDDEN` (non-admin in
`multi` mode), `422 VALIDATION_ERROR` (a non-finite number, `daily_cap_usd`
outside 0-10000, `investigate_ceiling_usd` not above 0 or over 100, or
`headroom` not above 0 or over 1, or `analyse_ceiling_usd` not above 0 or over
100).

### GET /api/projects/{project}/cards/{id}/sentinel

The last run this instance launched for the card (`run` is null when there is
none), the card's heals, analyses and the friction findings stored for it, and
the project's standing guidance PR and failed guidance revision. Records
older than the card's `created` time belong to an earlier card with the same
ID and are left out. A missing card or project answers **404**.

```json
{
  "run": {
    "origin": "rest",
    "autonomous": true,
    "attempts": 1,
    "max_attempts": 2,
    "started_at": "2026-11-13T10:00:00Z",
    "stop_cause": "usage_limit",
    "stopped_at": "2026-11-13T11:00:00Z",
    "human_stop": false
  },
  "heals": [
    {
      "id": 7,
      "kind": "heal",
      "cause": "gave_up",
      "stage": "healed",
      "reason": "",
      "diagnosis": "The criteria were vague.",
      "source_card": "",
      "change": {
        "section_before": "",
        "section_after": "...",
        "verify_before": { "command": "make test" },
        "verify_after": { "command": "make test" },
        "retired": ["PROJ-002"],
        "fresh": false
      },
      "dropped": [],
      "spend_usd": 0.42,
      "created_at": "2026-11-13T10:00:00Z",
      "updated_at": "2026-11-13T10:05:00Z"
    }
  ],
  "findings": [
    {
      "id": 5,
      "state": "carded",
      "reason": "",
      "output": "PROJ-040",
      "kind": "code",
      "title": "...",
      "text": "...",
      "evidence": "...",
      "created_at": "2026-11-13T10:05:00Z"
    }
  ],
  "analyses": [
    {
      "id": 11,
      "run_id": "run-1",
      "stage": "analysed",
      "reason": "",
      "spend_usd": 0.31,
      "created_at": "2026-11-13T10:06:00Z"
    }
  ],
  "standing_pr": {
    "url": "https://github.com/acme/app/pull/12",
    "state": "open",
    "file": "AGENTS.md",
    "pushed_at": "2026-11-13T10:30:00Z"
  },
  "guidance_revision": {
    "stage": "revision_failed",
    "reason": "not sent: read the standing pr: API rate limit exceeded",
    "updated_at": "2026-11-13T11:00:00Z"
  }
}
```

`origin` is `rest`, `mcp`, `playbook` or `sentinel`. `attempts` counts heal
reruns since the last UI or REST Run, or the card's first launch here;
`max_attempts` is the per-card cap. `stop_cause` and `stopped_at` are omitted
until the run's terminal status arrives (and `stop_cause` when the cause is
unknown).

`heals` is newest first and is `[]` when there are none. `kind` is `heal`, or
`forward` for a fix applied from another card's heal (`source_card` names it;
omitted otherwise). `diagnosis` is empty until the investigation answers.
`change` is omitted until the heal changes the card; `section_before` and
`section_after` are the card's `## Sentinel` section, `verify_before` and
`verify_after` are omitted when the card had no verify config, `retired` lists
the retired subtask IDs and `fresh` says the rerun starts fresh. `dropped`
lists why the fix's proposed `## Sentinel` section failed the section checks
and was not written: the section checks' violations, such as
`introduces <entry>` (see [Sentinel](sentinel.md#dropping-a-section)). It is
`[]` when nothing was dropped. `spend_usd` is the heal's recorded spend;
`unpriced` is `true` when one of its charges (a run kind's or its rerun's) left
out usage that had no price, and is omitted otherwise.

`findings` is newest heal first and is `[]` when there are none. Sentinel
stores them only while the friction analysis switch is on; switching it off
stores no new ones and keeps those already stored, which are still returned. `kind` is `guidance`,
`code`, `ecosystem`, `card_advice`, `project_verify` or `hard_card`.
`project_verify` findings, the project's CM execution setup (verify command,
worker image) for admins, are returned to admins in `multi` mode and to every
caller in `none` mode; guidance that names CM is re-routed to this kind.
`state` is where the finding sits on its way to an output; besides the
routing states it can be `drafted` (an ecosystem finding turned into a GitHub
new-issue link) or `blocked`. `reason` says why a finding is `dropped`, a
`duplicate`, `rejected` or `blocked`, or kept `queued` (an ecosystem finding
`held`) at the daily card limit, and `output` names what it became: a friction
card's ID, the standing PR's URL, or, for a `drafted` finding, the prefilled
new-issue link. The link is sent to admins in `multi` mode and to every caller
in `none` mode, and only while the Ecosystem issues switch is on; otherwise
`output` is `""` and the finding is still listed. `output_project` is the
project a card output lives in; it is omitted when the finding records none,
which means the finding's own project.

`analyses` is the card's run analyses, newest first, `[]` when there are none;
`stage` is `analyse`, `analysed`, `analyse_failed` or `analyse_skipped`,
`spend_usd` is the analysis's recorded spend and `unpriced` is `true` when it
left out usage that had no price (omitted otherwise). `standing_pr` is the
project's standing guidance PR as Sentinel last read it, or null when it has
none.
`guidance_revision` is the project's newest guidance revision when it ended
without going out (`stage` `revision_failed`, `revision_stale` or
`revision_refused`), with `reason` saying why, such as a write token GitHub
refused to mint; it is null when there is none, when the newest revision is
still open or when it ended `revised`, and it is set whether or not the
project has a standing PR.

## Attention Endpoints

### GET /api/attention

Everything waiting on a person: blueprints waiting on their owner, waiting
playbook runs, worker-parked cards and Sentinel parks. Always an array, `[]`
when nothing waits.

```json
[
  {
    "kind": "card",
    "id": "ALPHA-012",
    "project": "alpha",
    "title": "Add the export button",
    "reason": "needs a decision on the file format",
    "since": "2026-11-14T10:00:00Z",
    "playbook": { "id": "rollout", "title": "Rollout" }
  },
  {
    "kind": "blueprint",
    "id": "01JCQ4Z8V3M5N7P9R2T4W6Y8A0",
    "title": "Billing redesign",
    "reason": "The architect waits for your sign-off",
    "since": "2026-11-14T09:30:00Z",
    "mine": true
  }
]
```

| Field      | Meaning                                                                                                                                                  |
| ---------- | -------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `kind`     | `blueprint`, `playbook`, `card` (the worker parked it) or `sentinel` (Sentinel parked it)                                                                |
| `id`       | The session ID, playbook ID or card ID                                                                                                                   |
| `project`  | The card's project; omitted on blueprint and playbook items                                                                                              |
| `title`    | The session, playbook or card title                                                                                                                      |
| `reason`   | What the architect's open prompt asks for, the run's reason, the latest `parked` log entry's message (empty without one), or Sentinel's board mark label |
| `since`    | When the wait began: the prompt opening, the run's last update, the `parked` entry (the card's last update without one), or Sentinel's park              |
| `mine`     | The caller's own blueprint, or a run the caller started; omitted otherwise. Card items are shared and never `mine`                                       |
| `playbook` | On a card item: the waiting run stuck on that card; omitted otherwise                                                                                    |

Items are newest `since` first. A card yields at most one item: a Sentinel
park replaces the worker park, and a card Sentinel is still healing, or one in
`done` or `not_planned`, yields none. A waiting run whose current entry is a
card item folds into that item as `playbook`; on a card Sentinel is healing it
yields nothing; otherwise it is its own `playbook` item.

In `multi` mode the list is scoped like `GET /api/chats`: blueprint items are
only the session user's own, while card and playbook items are shared. In
`none` mode every waiting blueprint is listed and `mine` follows
`X-Agent-ID`.

**Errors:** `401 UNAUTHORIZED` (no session in `multi` mode), `500
INTERNAL_ERROR` (a source could not be read; the list is never served
partial).

## Health Endpoints

### GET /healthz

Shallow liveness probe. Always `200 OK` with body `{"status":"ok"}`
(`Content-Type: application/json`) while the process is running. No
dependency checks. Use it as a `livenessProbe`; do not gate traffic on it.

```bash
curl http://localhost:8080/healthz
# → {"status":"ok"}
```

### GET /readyz

Dependency-checked readiness probe. Every check runs, with a 500 ms timeout:

| Check         | What it tests                                                                                             |
| ------------- | --------------------------------------------------------------------------------------------------------- |
| `store`       | `ListProjects` succeeds (boards directory is readable)                                                    |
| `git`         | `CurrentBranch` resolves on the first boards repo; every further repo adds a `git:<repo>` check           |
| `session_log` | Always `ok: true`. A nil session-log manager means no task backend is configured, which is still healthy. |

Returns **200** when all checks pass, **503** when any fails.

```json
{
  "status": "ok",
  "checks": [
    { "name": "store", "ok": true },
    { "name": "git", "ok": true },
    { "name": "session_log", "ok": true }
  ]
}
```

On failure `status` is `"degraded"` and the failing check carries an `error`
string:

```json
{ "name": "store", "ok": false, "error": "open /data/boards: permission denied" }
```

```yaml
# Kubernetes probe example
readinessProbe:
  httpGet:
    path: /readyz
    port: 8080
  initialDelaySeconds: 5
  periodSeconds: 10
livenessProbe:
  httpGet:
    path: /healthz
    port: 8080
  initialDelaySeconds: 5
  periodSeconds: 30
```

## Card Endpoints

Field semantics (states, types, human-only rules, `verify`, mob fields) live
in [data-model.md](data-model.md); this section covers the wire shapes. The
human side of running a card is in [running-cards.md](running-cards.md).

### Card object

Every card-returning REST endpoint uses this shape. Fields marked `?` are
omitted when zero or empty; the rest are always present.

| Field                                                           | Type                    | Notes                                                                                                                                                               |
| --------------------------------------------------------------- | ----------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `id`, `title`, `project`, `type`, `state`, `priority`           | string                  |                                                                                                                                                                     |
| `body`                                                          | string                  | Markdown; always present (may be `""`)                                                                                                                              |
| `assigned_agent?`, `last_heartbeat?`                            | string, RFC 3339        | Current claim                                                                                                                                                       |
| `claimed_via?`, `claimed_at?`, `claim_epoch?`                   | string, RFC 3339, int   | Shared boards only: granting instance, time, and the fence bumped on every claim, release, stall, force-release, and terminal transition                            |
| `parent?`, `subtasks?`, `depends_on?`                           | string, string[]        |                                                                                                                                                                     |
| `dependencies_met?`                                             | bool                    | Computed on read                                                                                                                                                    |
| `blocked_by?`                                                   | string[]                | Computed on read: the `depends_on` ids not yet `done`; absent when all are met                                                                                      |
| `context?`, `labels?`                                           | string[]                |                                                                                                                                                                     |
| `skills?`                                                       | string[]                | `null`/absent = project default; `[]` = mount no skills                                                                                                             |
| `source?`                                                       | object                  | `{system, external_id, external_url}` for imported cards                                                                                                            |
| `custom?`                                                       | object                  | Free-form                                                                                                                                                           |
| `assignee?`                                                     | string                  | Multi mode username                                                                                                                                                 |
| `autonomous`, `vetted`                                          | bool                    | Always present                                                                                                                                                      |
| `model_orchestrator?`, `model_coder?`, `model_reviewer?`        | string                  | Model pins                                                                                                                                                          |
| `max_capability?`                                               | bool                    |                                                                                                                                                                     |
| `mob_participants?`, `mob_phases?`, `mob_guests?`               | int, string[], string[] |                                                                                                                                                                     |
| `verify?`                                                       | object                  | Card-level verify override                                                                                                                                          |
| `create_pr?`, `await_ci?`, `await_copilot_review?`, `merge_pr?` | bool                    |                                                                                                                                                                     |
| `branch_name?`, `base_branch?`, `pr_url?`                       | string                  |                                                                                                                                                                     |
| `review_attempts?`                                              | int                     |                                                                                                                                                                     |
| `worker_status?`                                                | string                  | `queued`, `running`, `completed`, `failed`, `killed`, `parked`                                                                                                      |
| `phase?`                                                        | string                  |                                                                                                                                                                     |
| `token_usage?`                                                  | object                  | `{model?, prompt_tokens, completion_tokens, cache_read_tokens?, cache_creation_tokens?, estimated_cost_usd}`                                                        |
| `usage_breakdown?`                                              | object[]                | Per `(agent, model, role, cost_basis)` buckets: `{agent, model, role?, steps?, prompt_tokens, completion_tokens, cache_read_tokens?, cache_creation_tokens?, cost_usd, cost_source, counts_source?, cost_basis?}`; `cost_source` is `actual`, `estimated` or `none`, `cost_basis` is `subscription` or `unpriced` (see [usage breakdown](data-model.md#usage-breakdown)) |
| `subtask_cost_usd?`, `subtask_cost_has_estimates?`              | float, bool             | Computed on `GET .../cards/{id}` only                                                                                                                               |
| `subtask_cost_has_unpriced?`                                    | bool                    | Computed on `GET .../cards/{id}` only: a direct subtask holds `unpriced` usage, which `subtask_cost_usd` leaves out                                                 |
| `subtask_usage?`                                                | object[]                | Computed on `GET .../cards/{id}` only: `{card_id, buckets}` per direct subtask with usage, in id order                                                              |
| `park_resets_at?`                                               | RFC 3339                | Computed on read while `worker_status` is `parked`: when the subscription usage limit that parked the run resets                                                    |
| `in_playbooks?`                                                 | string[]                | Computed on read                                                                                                                                                    |
| `created`, `updated`                                            | RFC 3339                |                                                                                                                                                                     |
| `activity_log?`                                                 | object[]                | `{agent, ts, action, message, skill?}`                                                                                                                              |

### GET /api/projects/{project}/cards/{id}

Returns a single card. `subtask_cost_usd` is present here when the card's
direct subtasks cost something, and `subtask_usage` when any of them has
usage, priced or not. Both are computed on read and absent from list
responses.

### Card list query parameters

| Parameter     | Values           | Description                                                                                                                   |
| ------------- | ---------------- | ----------------------------------------------------------------------------------------------------------------------------- |
| `state`       | state name       | Filter by card state; a value outside the project config is 400                                                               |
| `type`        | type name        | Filter by card type (`subtask` is always accepted); unknown values are 400                                                    |
| `label`       | label string     | Filter cards that have this label                                                                                             |
| `agent`       | agent ID         | Filter by `assigned_agent`                                                                                                    |
| `parent`      | card ID          | Filter by parent card (upper-cased server-side)                                                                               |
| `priority`    | priority name    | Filter by priority; unknown values are 400                                                                                    |
| `external_id` | external ID      | Filter by `source.external_id` (idempotent import check)                                                                      |
| `vetted`      | `true` / `false` | Filter by `vetted`; any value other than `true` means `false`. `?vetted=false` lists unvetted external cards awaiting review. |
| `limit`       | 1-2000           | Maximum items in the response page. Default `500`. Out-of-range or non-integer values are 400.                                |
| `cursor`      | opaque string    | Page continuation token from the previous response's `next_cursor`.                                                           |

### Card list response envelope

`GET /api/projects/{project}/cards` returns a JSON object (not a bare array):

```json
{
  "items": [{ "id": "PROJ-001", "...": "..." }],
  "next_cursor": "UFJPSi0wMDE",
  "total": 1234
}
```

- `items` - page of cards, ordered by ID ascending. Always present (may be
  `[]`).
- `next_cursor` - opaque base64url token; pass back in `?cursor=` to fetch the
  next page. Omitted on the last page.
- `total` - total un-filtered card count for the project. Emitted **only on the
  first page** (when the request has no `cursor`).

Cursors encode the last card ID of the page and are stable across filter
changes. Invalid cursors return 400 `BAD_REQUEST`. The server sorts before
slicing, so walking `next_cursor` to exhaustion visits every matching card
exactly once.

```bash
# First page - 1 item, includes total.
curl "http://localhost:8080/api/projects/alpha/cards?limit=1"
# → {"items":[{"id":"ALPHA-001", ...}],"next_cursor":"QUxQSEEtMDAx","total":3}

# Follow-up pages use cursor.
curl "http://localhost:8080/api/projects/alpha/cards?limit=1&cursor=QUxQSEEtMDAx"
# → {"items":[{"id":"ALPHA-002", ...}],"next_cursor":"QUxQSEEtMDAy"}

# Last page - next_cursor omitted.
curl "http://localhost:8080/api/projects/alpha/cards?limit=1&cursor=QUxQSEEtMDAy"
# → {"items":[{"id":"ALPHA-003", ...}]}
```

### POST /api/projects/{project}/cards

Creates a card in the project's first state. Only `title` is required.

```json
{
  "title": "Add rate limiting to the login endpoint",
  "type": "task",
  "priority": "high",
  "labels": ["security"],
  "parent": "",
  "body": "## Context\n...",
  "assignee": "alice",
  "source": { "system": "github", "external_id": "42", "external_url": "https://github.com/org/repo/issues/42" },
  "autonomous": false,
  "create_pr": true,
  "await_ci": false,
  "await_copilot_review": false,
  "merge_pr": false,
  "base_branch": "main",
  "vetted": true,
  "skills": ["go-development"],
  "model_orchestrator": "",
  "model_coder": "",
  "model_reviewer": "",
  "max_capability": false,
  "mob_participants": 0,
  "mob_phases": [],
  "mob_guests": [],
  "verify": { "command": "make test", "timeout_seconds": 600 }
}
```

`autonomous`, `create_pr`, `await_ci`, `await_copilot_review`, `max_capability`
and `mob_participants` are nullable: omitted falls back to the project's
`card_defaults` (built-ins when unset: everything off, `create_pr` on) for
top-level cards and to off for subtasks; any present value, `false` and `0`
included, is explicit. `merge_pr` is nullable too, but has no `card_defaults`
entry: omitted always means off. `mob_phases` is read only alongside an
explicit `mob_participants`. `skills` omitted means the project default; `[]`
mounts no skills. `depends_on` is not accepted on create - set it with PATCH;
`subtasks`, `context`, and `custom` are not writable over REST. A `source`
with `system: jira` is refused: Jira writeback moves the issue that source
names, so only the Jira import sets one.

**Human-only fields** (403 `HUMAN_ONLY_FIELD` when a non-`human:` caller sets
any of them, on create and PATCH alike): `autonomous`, `create_pr`,
`await_ci`, `await_copilot_review`, `merge_pr`, `vetted`, `assignee`,
`base_branch`, `model_orchestrator`, `model_coder`, `model_reviewer`,
`max_capability`, `mob_participants`, `mob_phases`, `mob_guests`, `verify`.
The check runs before the card is loaded. Presence counts as setting for every
PATCH field and for the nullable create fields - an agent sending
`"autonomous": false` is rejected, omitting it is not.

**Response:** 201 with the full card.

**Errors:**

| Status | Code                                    | When                                                                                                                                                           |
| ------ | --------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 400    | `BAD_REQUEST`                           | Bad JSON, empty `title`, a `jira` source, invalid mob fields                                                                                                   |
| 400    | `VALIDATION_ERROR`                      | A `skills` name not in `task_skills.dir` (or outside the project's `default_skills`)                                                                           |
| 403    | `HUMAN_ONLY_FIELD`                      | See above                                                                                                                                                      |
| 404    | `PROJECT_NOT_FOUND`, `PARENT_NOT_FOUND` |                                                                                                                                                                |
| 409    | `CARD_EXISTS`                           | ID collision                                                                                                                                                   |
| 422    | `VALIDATION_ERROR`                      | Unknown type/priority, bad `external_url`, model pin not in catalog, field too long, invalid `verify`, bad `assignee` (unknown, disabled, or set in none mode) |
| 503    | `REMOTE_UNREACHABLE`                    | Shared boards: push could not be verified                                                                                                                      |

### PATCH /api/projects/{project}/cards/{id}

Partial update - only keys present in the body are applied.

```json
{ "state": "in_progress", "labels": ["urgent"], "depends_on": ["PROJ-001"], "skills_clear": true }
```

| Field                                                                                                 | Semantics                                                                                                                  |
| ----------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------- |
| `title`, `type`, `state`, `priority`, `body`, `assignee`, `base_branch`, `phase`                      | string; `state` runs transition validation                                                                                 |
| `labels`, `mob_phases`, `mob_guests`                                                                  | `[]` clears; omitted leaves unchanged                                                                                      |
| `depends_on`                                                                                          | Replaces the list; `[]` clears; cycles, self, cross-project, or unknown IDs the change adds are 409 `DEPENDENCIES_NOT_MET` |
| `skills`                                                                                              | Explicit list or `[]`                                                                                                      |
| `skills_clear`                                                                                        | `true` resets `skills` to absent (project default) - JSON cannot distinguish an omitted key from `null`                    |
| `autonomous`, `create_pr`, `await_ci`, `await_copilot_review`, `merge_pr`, `vetted`, `max_capability` | bool                                                                                                                       |
| `model_orchestrator`, `model_coder`, `model_reviewer`, `mob_participants`                             | Pins and counts; mob fields are validated against the resulting card                                                       |
| `verify`                                                                                              | Replaces the whole object; a zero-value object clears it                                                                   |

A `state` change goes through transition validation, and a card leaving
`done` or `not_planned` is refused while a playbook holding it has a `running`
or `waiting` run. The commit author, activity entry, and SSE event carry the
resolved caller identity.

**Response:** 200 with the full card.

**Errors:** the create set plus 404 `CARD_NOT_FOUND`, 403 `AGENT_MISMATCH`
(the card is claimed and the caller is not the owner, or sends no
`X-Agent-ID`), 409 `INVALID_TRANSITION`, 409 `DEPENDENCIES_NOT_MET`, 409
`CARD_REOPEN_DURING_RUN` (`details` name the playbook; stop its run first),
and 409 `PLAYBOOK_LOCKED`.

### DELETE /api/projects/{project}/cards/{id}

Deletes the card file (git history keeps it). **204 No Content**.

**Errors:** 404 `CARD_NOT_FOUND`; 403 `AGENT_MISMATCH` on a claimed card the
caller does not own; 422 `VALIDATION_ERROR` when the card still has subtasks
("cannot delete card with N subtask(s)") or a card that is not `done` or
`not_planned` lists it in `depends_on` (the message names those cards); 409
`WORKER_CONFLICT` while a card that is not `done` or `not_planned` has its
worker `queued` or `running`. Stop the worker first. When the reconcile sweep
is enabled (a non-zero `reconcile_interval`), it marks a worker the backend no
longer has `failed` once the card has gone 10 minutes without a change;
`POST /api/projects/{project}/stop-all` clears it sooner, and force-release
marks a claimed card's worker `failed`.

### POST /api/projects/{project}/cards/{id}/claim

Claims the card for the caller (`X-Agent-ID`, or the session identity in
multi mode) and stamps `last_heartbeat`. The state is not changed - the MCP
`claim_card` tool is what auto-transitions to `in_progress`. Empty body
allowed; any body is ignored. **200** with the full card.

**Errors:**

| Status | Code                 | When                                                                           |
| ------ | -------------------- | ------------------------------------------------------------------------------ |
| 400    | `BAD_REQUEST`        | No `X-Agent-ID` and no session                                                 |
| 403    | `CARD_NOT_VETTED`    | Non-human caller on an external card with `vetted: false`                      |
| 409    | `ALREADY_CLAIMED`    | Held by another agent; on a shared board the details name the holding instance |
| 409    | `INVALID_TRANSITION` | Card is `done` or `not_planned` and the caller does not already hold the claim |
| 422    | `VALIDATION_ERROR`   | Agent ID longer than 256 characters                                            |
| 503    | `REMOTE_UNREACHABLE` | Shared boards: the claim could not be pushed                                   |

### POST /api/projects/{project}/cards/{id}/release

Releases the caller's claim and flushes any deferred commits. **200** with the
full card.

**Errors:** 400 `BAD_REQUEST` (no identity); 409 `NOT_CLAIMED`; 403
`AGENT_MISMATCH` (not the owner, or the lease was fenced by a peer instance).

### POST /api/projects/{project}/cards/{id}/force-release

Human-only. Clears another agent's claim (crashed-worker recovery): a
`queued`/`running` worker status becomes `failed` and a `force_released`
activity entry is appended. A missing `X-Agent-ID` defaults to `human:api`.
**200** with the full card.

**Errors:** 403 `HUMAN_ONLY_FIELD`; 409 `NOT_CLAIMED`; 503
`REMOTE_UNREACHABLE` on shared boards.

## App Endpoints

### GET /api/task-skills

Returns the task skills available in the configured `task_skills.dir`. Each
entry has a `name` (the skill directory name) and a `description` (from the
skill's `SKILL.md` frontmatter), sorted by name.

```json
{
  "skills": [
    { "name": "documentation", "description": "Use when writing or updating documentation files." },
    { "name": "go-development", "description": "Use when implementing or modifying Go source files." }
  ]
}
```

Returns `{"skills": []}` if `task_skills.dir` is not configured or empty; 500
`INTERNAL_ERROR` if the directory cannot be read. Feeds the project-default
and per-card skill selectors in the UI.

### GET /api/app/config

Server-side settings the SPA needs before it renders. Exempt from the session
guard in multi mode, but an unauthenticated caller there gets only the slim
payload.

**Full payload** (`none` mode always; `multi` mode with a session):

```json
{
  "theme": "everforest",
  "version": "v0.42.0",
  "auth_mode": "multi",
  "task_backend": "agent",
  "favorites": { "complex": ["anthropic/claude-opus-4.8"] },
  "mob_max_participants": 5,
  "mob_default_participants": 3,
  "mob_guest_names": ["laptop"],
  "knowledge_providers": ["intent"],
  "mob_execute_checkpoints": true,
  "chat_enabled": true,
  "architect_enabled": false,
  "jira_enabled": true,
  "instance_id": "laptop-3f9a2c",
  "shared_boards": true,
  "boards_repos": [{ "name": "team", "shared": true }, { "name": "private", "shared": false }]
}
```

| Field                                              | Presence        | Meaning                                                                                            |
| -------------------------------------------------- | --------------- | -------------------------------------------------------------------------------------------------- |
| `theme`                                            | always          | `everforest` (default), `catppuccin`, `github`, `ayu`, or `copper`; the SPA sets `data-palette` on `<html>` to match |
| `version`                                          | always          | Build version; `""` when built without the version ldflag                                          |
| `auth_mode`                                        | always          | `multi` or `none`                                                                                  |
| `task_backend`                                     | full only       | `"agent"` when a task backend is configured, else `""`                                             |
| `favorites`                                        | full, omitempty | Operator-configured preferred model slugs per tier (pin presets)                                   |
| `mob_max_participants`, `mob_default_participants` | full, omitempty | Mirror `mob.max_participants` / `default_participants`                                             |
| `mob_guest_names`                                  | full, omitempty | Names from the `mob.guests` registry - never URLs or tokens                                        |
| `knowledge_providers`                              | full, omitempty | Names from `knowledge.providers` - never URLs or tokens                                            |
| `mob_execute_checkpoints`                          | full, omitempty | `true` when `mob.execute_checkpoints_enabled` is on; absent (not `false`) when off                 |
| `chat_enabled`                                     | full, always    | A chat backend entry is enabled with `url` and `api_key` set                                       |
| `architect_enabled`                                | full, always    | An architect backend entry is enabled with `url` and `api_key` set; gates the blueprint option in the New Chat dialog |
| `jira_enabled`                                     | full, always    | `jira.site_url` is set; never probes Jira (`GET /api/jira/status` does). Shows **Import from Jira** in the Playbooks tab toolbar |
| `instance_id`, `shared_boards`                     | full, omitempty | `instance.id` and whether any boards repo is shared; both drop out on a private board              |
| `boards_repos`                                     | full, omitempty | Every configured boards repository in config order, `{name, shared}`                               |

**Slim payload** (unauthenticated caller in `multi` mode) is a separate
struct with exactly `theme`, `version`, and `auth_mode`:

```json
{ "theme": "everforest", "version": "v0.42.0", "auth_mode": "multi" }
```

```bash
curl http://localhost:8080/api/app/config
# → {"theme":"everforest","version":"v0.42.0","auth_mode":"none","task_backend":"agent","mob_max_participants":5,"mob_default_participants":3,"mob_execute_checkpoints":true,"chat_enabled":false,"architect_enabled":false,"jira_enabled":false,"boards_repos":[{"name":"boards","shared":false}]}
```

### GET /api/about

Build and recent changes of ContextMatrix and each configured backend. Feeds
the About ContextMatrix popup and its dot. Always registered; needs a session
in `multi` mode, no admin gate.

```json
{
  "components": [
    {
      "name": "contextmatrix",
      "status": "running",
      "build": {
        "version": "v0.42.0",
        "commit": "3f9a2c1d5e7b9a0c2d4e6f8a1b3c5d7e9f0a2b4c",
        "build_time": "2026-10-21T08:00:00Z",
        "changes": [
          { "number": 516, "kind": "fix", "title": "show the cards readiness left not ready on the sign-off", "merged_at": "2026-10-20T19:10:00Z" }
        ]
      }
    },
    {
      "name": "agent",
      "status": "connected",
      "build": { "commit": "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", "build_time": "2026-10-20T12:00:00Z", "changes": [] },
      "worker_image_revision": "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
    },
    { "name": "chat", "status": "connected" },
    { "name": "architect", "status": "unreachable" }
  ]
}
```

| Field                   | Meaning                                                                                                                         |
| ----------------------- | ------------------------------------------------------------------------------------------------------------------------------- |
| `name`                  | `contextmatrix`, `agent`, `chat`, or `architect`, in that fixed order                                                           |
| `status`                | `running` (ContextMatrix itself), `connected`, or `unreachable`                                                                 |
| `build.version`         | The exact git tag; absent when the build is not on a tag                                                                        |
| `build.commit`          | Full sha; absent when unstamped                                                                                                 |
| `build.build_time`      | RFC 3339 UTC; absent when unstamped                                                                                             |
| `build.changes`         | Merged changes, newest first, at most 20; `[]` when no history was recorded (a bare `go build` sends `"build":{"changes":[]}`). |
| `build`                 | Absent when the backend is unreachable or older than protocol v0.36.0                                                           |
| `worker_image_revision` | Agent and chat only: the default worker image's `org.opencontainers.image.revision`; absent when unknown                        |

A title prefixed with exactly `feat`, `fix`, `perf` or `revert` (lowercase,
optional scope, optional `!`) loses the prefix and scope. `feat` and `fix` keep
that kind; `perf` and `revert` show as kind `change`. Titles typed `ci`,
`docs`, `chore`, `build`, `test`, `refactor` or `style` are left out, as are
Dependabot merges. Any other title, including one with an unknown or
capitalized `word:` prefix, is shown as written with kind `change`.

A disabled backend, or one without `url` and `api_key`, is absent. Backend
URLs and probe errors are never returned.

```bash
curl -H 'X-Requested-With: contextmatrix' http://localhost:8080/api/about
```

### GET /api/models

Model catalog for the card model-pin pickers, independent of the chat mode.
`source` is `openrouter` (the vendor-screened OpenRouter list), `endpoint`
(the LLM endpoint's served list), or `none` (no catalog builder configured;
`models` is empty).

```json
{ "source": "openrouter", "models": [ { "id": "anthropic/claude-sonnet-4.5", "max_tokens": 200000 } ] }
```

Models on the blacklist (see `GET /api/admin/model-blacklist`) carry
`"blacklisted": true`; the key is absent from every other entry. The join is
best-effort: a failed blacklist read logs a warning and serves the list
unflagged. The flag is informational - pinning a blacklisted model stays
allowed by design ([model-selection.md](model-selection.md)).

Card model pins (`model_orchestrator` / `model_coder` / `model_reviewer` on
card create and PATCH) are validated against this same served set:
a pin outside it returns 422 `VALIDATION_ERROR` ("model pin not in
catalog"). Only changed values are checked, and an empty or unfetched catalog
disables validation entirely (fail-open).

**`?channel=endpoint|claude_code`** returns one LLM channel's model list
instead, with prices and a signal for a list that could not be loaded. An
empty value serves the default list above; any other value is 400
`BAD_REQUEST`.

```json
{
  "source": "endpoint",
  "channel": "endpoint",
  "available": true,
  "models": [
    {
      "id": "vendor/model-a",
      "max_tokens": 200000,
      "prompt_price_per_tok": 0.000003,
      "completion_price_per_tok": 0.000015,
      "priced": true,
      "blacklisted": true,
      "blacklist_reason": "no tool calls"
    }
  ]
}
```

| Field                                              | Meaning                                                                                                                                      |
| -------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------- |
| `source`                                           | `openrouter` or `endpoint` (as above) on the `endpoint` channel, `none` when no catalog builder is configured; `claude_code` on that channel |
| `available`                                        | `false` when the endpoint list cannot be loaded: no catalog builder, or no gateway fetch has succeeded yet. Always `true` on `claude_code`   |
| `error`                                            | Why the list is unavailable; present only when `available` is `false`                                                                        |
| `models`                                           | Always an array, `[]` when unavailable                                                                                                       |
| `max_tokens`                                       | Context window in tokens; 0 when the gateway publishes none                                                                                  |
| `prompt_price_per_tok`, `completion_price_per_tok` | USD per token; 0 on `claude_code`                                                                                                            |
| `priced`                                           | `false` when nothing prices the model (a price of 0 is priced); always `false` on `claude_code`                                              |
| `blacklisted`, `blacklist_reason`                  | Endpoint channel only, present only on a blacklisted model; best-effort like the flag above                                                  |
| `kind`                                             | `claude_code` only: `alias` for `opus`, `sonnet`, `haiku` and `fable`, `exact` for any other ID                                              |

- `endpoint`: every tool-capable model the gateway lists, sorted by ID, with
  no vendor screen (unlike the list above). After a gateway fetch has
  succeeded once, a failed refresh serves the last list it loaded.
- `claude_code`: the four aliases in that order, then
  `claude_code.default_model` when it is set and not an alias. A model the
  endpoint gateway also lists takes its context window; every other entry
  takes 1,000,000.

## Project Endpoints

Project field semantics are in [data-model.md](data-model.md); boards and
repos in [boards.md](boards.md) and [shared-boards.md](shared-boards.md).

### POST /api/projects

Admin-only in `auth.mode: multi` (403 `FORBIDDEN`). Creates a project.

```json
{
  "name": "my-project",
  "display_name": "My Project",
  "prefix": "MYPRO",
  "boards_repo": "team",
  "repo": "https://github.com/org/my-project.git",
  "states": ["todo", "in_progress", "review", "done", "stalled", "not_planned"],
  "types": ["task", "bug"],
  "priorities": ["low", "medium", "high"],
  "transitions": {
    "todo": ["in_progress", "not_planned"],
    "in_progress": ["review", "todo"],
    "review": ["done", "in_progress"],
    "done": ["todo"],
    "stalled": ["todo"],
    "not_planned": ["todo"]
  }
}
```

| Field          | Required?   | Description                                                                                                                             |
| -------------- | ----------- | --------------------------------------------------------------------------------------------------------------------------------------- |
| `name`         | conditional | Slug - directory name, URL segment, API identifier. Must match `^[a-zA-Z0-9][a-zA-Z0-9_-]*$`. Derived from `display_name` when omitted. |
| `display_name` | conditional | Human-readable name; any printable characters. Stored in `.board.yaml`.                                                                 |
| `prefix`       | required    | Card ID prefix (`MYPRO` → `MYPRO-001`).                                                                                                 |
| `boards_repo`  | optional    | The boards repository to create the project in, by config name. Defaults to the first configured repo.                                  |
| `repo`         | optional    | Code repository URL.                                                                                                                    |

At least one of `name` or `display_name` is required. When `name` is
omitted, the server lowercases `display_name` and collapses runs of
non-alphanumerics to hyphens (`"My Project"` → `"my-project"`).

**Response:** 201 with the full `ProjectConfig`.

**Errors:**

| Status | Code                 | When                                                                                                      |
| ------ | -------------------- | --------------------------------------------------------------------------------------------------------- |
| 400    | `BAD_REQUEST`        | Neither `name` nor `display_name`; missing `prefix`; unknown `boards_repo`; the reserved name `playbooks` |
| 409    | `PROJECT_EXISTS`     | Derived or explicit slug already exists                                                                   |
| 422    | `VALIDATION_ERROR`   | Slug fails the pattern, or the states/transitions config is invalid                                       |
| 503    | `REMOTE_UNREACHABLE` | Shared boards: push could not be verified                                                                 |

### GET /api/projects / GET /api/projects/{project}

List all projects, or one by slug.

```json
{
  "name": "my-project",
  "display_name": "My Project",
  "prefix": "MYPRO",
  "next_id": 1,
  "boards_repo": "team",
  "repo": "https://github.com/org/my-project.git",
  "github_credential": "org-app",
  "states": ["..."],
  "types": ["..."],
  "priorities": ["..."],
  "transitions": { "...": [] },
  "remote_execution": { "worker_image": "...", "chat_worker_image": "..." },
  "github": { "...": "..." },
  "default_skills": ["go-development"],
  "verify": { "command": "make test", "timeout_seconds": 600 },
  "poc": true,
  "templates": { "...": "..." }
}
```

`name`, `prefix`, `next_id`, `states`, `types`, `priorities`, and
`transitions` are always present; everything else is omitted when unset
(`display_name` on older projects - fall back to `name`; `repos` is the
multi-repo form of `repo`).

### PUT /api/projects/{project}

Admin-only in `auth.mode: multi`. Updates the project configuration. `name`,
`display_name`, and `prefix` are immutable - recreate the project to change
them.

```json
{
  "repo": "https://github.com/org/my-project.git",
  "states": ["todo", "in_progress", "review", "done", "stalled", "not_planned"],
  "types": ["task", "bug"],
  "priorities": ["low", "medium", "high"],
  "transitions": { "todo": ["in_progress"], "...": [] },
  "github": { "...": "..." },
  "default_skills": ["go-development", "documentation"],
  "github_credential": "org-app",
  "verify": { "command": "make test", "timeout_seconds": 600, "env": ["JAVA_HOME"] },
  "card_defaults": { "autonomous": true, "mob_participants": 3, "mob_phases": ["review"], "await_ci": true },
  "poc": true,
  "knowledge_provider": "intent",
  "knowledge_scope": "payments",
  "remote_execution": {
    "worker_image": "my-org/go-worker:latest",
    "chat_worker_image": "my-org/go-chat-worker:latest"
  }
}
```

| Field               | Semantics                                                                                                                                                                                                                                                             |
| ------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `github`            | GitHub import configuration ([github-issue-import.md](github-issue-import.md)). 422 `VALIDATION_ERROR` when `card_type` or `default_priority` is not one of the project's types or priorities.                                                                        |
| `github_credential` | Binds the project's GitHub operations to a credential-pool entry (`GET /api/admin/credentials`). 422 `VALIDATION_ERROR` for an unknown name, or any non-empty value in `none` mode.                                                                                   |
| `default_skills`    | Omitted or `null` clears (the backend mounts the full task-skills set); `[]` mounts none; a list constrains cards without their own `skills`. Unknown names: 400 `VALIDATION_ERROR`.                                                                                  |
| `verify`            | Replace-whole-struct: omitted preserves, a present object replaces, a zero-value object clears. Invalid: 422 `VALIDATION_ERROR`. The card-level `verify` overrides it field by field.                                                                                 |
| `card_defaults`     | Replace-whole-struct like `verify`: omitted preserves, a present object replaces, a block equal to the built-ins clears. `mob_participants` / `mob_phases` outside the server's mob bounds: 422 `VALIDATION_ERROR`. `create_pr` absent inside the block means `true`. |
| `poc`               | Proof-of-concept flag: omitted preserves, `true` or `false` sets it. Not settable through MCP.                                                                                                                                                                        |
| `knowledge_provider` | Omitted preserves, `""` clears, a name sets. 422 `VALIDATION_ERROR` for a name `knowledge.providers` does not configure. Not settable through MCP. |
| `knowledge_scope`   | Omitted preserves, `""` clears, a value sets; the value is trimmed. Required when a provider is set; at most 200 characters; 422 `VALIDATION_ERROR` otherwise. Not settable through MCP. |
| `remote_execution`  | Per-field merge: each of `worker_image` and `chat_worker_image` is independently omittable (preserves) or set; `""` clears back to the backend's default image. Charset and 512-byte cap: 422.                                                                        |

Returns 200 with the updated `ProjectConfig`.

### DELETE /api/projects/{project}

Admin-only in `auth.mode: multi`. Deletes a project that has no cards.
**204 No Content**.

**Errors:** 404 `PROJECT_NOT_FOUND`; 409 `PROJECT_HAS_CARDS` (details:
`project "x" has N cards`); 503 `REMOTE_UNREACHABLE` on shared boards.

### GET /api/projects/{project}/branches

Returns a JSON array of branch names from the project's GitHub repository, for
the base-branch dropdown.

```json
["main", "develop", "release/v2", "feat/some-branch"]
```

| Status | Code               | When                                                        |
| ------ | ------------------ | ----------------------------------------------------------- |
| 404    | `NO_GITHUB_REPO`   | Project `repo` is not a GitHub URL                          |
| 422    | `VALIDATION_ERROR` | The project's bound credential cannot be resolved           |
| 500    | `INTERNAL_ERROR`   | GitHub fetch failed (auth, network, upstream); error logged |

### GET /api/projects/{project}/usage

Aggregated token usage across all cards in a project. Every field is always
present except `subscription_cost_usd`; `card_count` counts cards with a
`token_usage` record.

```json
{
  "prompt_tokens": 45000,
  "completion_tokens": 12000,
  "cache_read_tokens": 380000,
  "cache_creation_tokens": 12000,
  "estimated_cost_usd": 0.315,
  "subscription_cost_usd": 0.12,
  "card_count": 8
}
```

`subscription_cost_usd` is the part of `estimated_cost_usd` from
subscription-basis buckets: the API-equivalent cost of flat-rate subscription
usage (Claude Code's figure, or an older CM estimate), not billed. It
is omitted when zero. `estimated_cost_usd` leaves out `unpriced` usage, whose
tokens are still counted.

### GET /api/projects/{project}/dashboard

```json
{
  "state_counts": { "todo": 3, "in_progress": 2, "done": 5 },
  "state_counts_parents": { "todo": 2, "in_progress": 1, "done": 3 },
  "active_agents": [
    { "agent_id": "claude-7a3f", "card_id": "ALPHA-003", "card_title": "...", "since": "...", "last_heartbeat": "..." }
  ],
  "total_cost_usd": 0.315,
  "total_cost_has_estimates": true,
  "total_cost_has_unpriced": true,
  "total_cost_usd_last_30d": 0.284,
  "total_cost_has_estimates_last_30d": true,
  "total_cost_has_unpriced_last_30d": true,
  "total_cost_usd_prior_30d": 0.241,
  "cost_series_30d": [0.003, 0.012, 0.008, "... 30 daily buckets, oldest first"],
  "cards_completed_today": 2,
  "cards_completed_today_parents": 1,
  "cards_completed_last_7d": 9,
  "cards_completed_last_7d_parents": 4,
  "cards_completed_prior_7d": 6,
  "cards_completed_prior_7d_parents": 3,
  "metric_series": {
    "active_agents":     [0, 1, 1, 2, 2, 1, 3, 2],
    "in_flight":         [1, 2, 2, 3, 3, 2, 4, 3],
    "stalled":           [0, 0, 1, 1, 0, 0, 0, 0],
    "shipped":           [1, 0, 2, 1, 1, 2, 1, 2],
    "in_flight_parents": [1, 1, 1, 2, 2, 1, 2, 2],
    "stalled_parents":   [0, 0, 0, 1, 0, 0, 0, 0],
    "shipped_parents":   [0, 0, 1, 1, 0, 1, 1, 1]
  },
  "model_costs_30d": [
    { "model": "claude-sonnet-4-5", "prompt_tokens": 25000, "completion_tokens": 6000, "estimated_cost_usd": 0.18, "card_count": 4, "has_estimates": true },
    { "model": "vendor/new-model", "prompt_tokens": 8000, "completion_tokens": 1500, "estimated_cost_usd": 0, "card_count": 1, "has_unpriced": true }
  ],
  "card_costs_30d": [
    { "card_id": "ALPHA-003", "card_title": "...", "assigned_agent": "claude-7a3f", "prompt_tokens": 5000, "completion_tokens": 1200, "estimated_cost_usd": 0.033, "has_estimates": true, "has_unpriced": true }
  ],
  "chat_cost_usd_last_30d": 0.142,
  "chat_cost_usd_prior_30d": 0.098,
  "chat_cost_series_30d": [0.001, 0.004, 0.009, "... 30 daily buckets, oldest first"],
  "chat_cost_has_unpriced_last_30d": true
}
```

- `*_parents` variants count only top-level cards (no `parent`), so the UI
  can show run-level numbers next to card-level ones.
- `total_cost_has_estimates*` and each row's `has_estimates` are `true` when
  any contributing bucket has `cost_source: estimated`; omitted when false.
- `total_cost_has_unpriced*` and each row's `has_unpriced` are `true` when a
  contributing card holds an `unpriced` bucket with tokens: metered usage with
  no price, which the cost totals leave out. A card row counts the subtasks
  folded into it; a model row counts only that model's own buckets and keeps
  listing the usage, its tokens counted and its cost 0. An `unpriced` bucket
  with no tokens is ignored. Omitted when false.
- `total_subscription_cost_usd`, `chat_subscription_cost_usd`, each
  `card_costs_30d` row's `subscription_cost_usd` and each `model_costs_30d`
  row's `subscription` say how much of a total is API-equivalent cost of
  flat-rate subscription usage rather than billed spend; the totals still
  include it. All are omitted when zero or false. A model row is flagged when
  any of its cost is subscription usage. The chat part is capped per session at
  that session's own cost.
- `assigned_agent` on a `card_costs_30d` row is omitted when no agent owns
  the card. Rows fold each subtask's tokens and cost into the parent, so a
  parent row appears even when only its subtasks have spend; subtasks whose
  parent no longer exists keep their own row.
- `model_costs_30d` aggregates per model; cards with an empty `model` string
  bucket under `"unknown"`. A card with a `usage_breakdown` contributes to
  every model row it used; one without lands under `token_usage.model`.
- Both rollups cover cards whose `updated` falls inside the last 30 days, the
  same boundary as `total_cost_usd_last_30d`, so `card_costs_30d` sums to
  that figure. `total_cost_usd_prior_30d` covers days 30-60 ago.
  `cost_series_30d` buckets by `updated` day, oldest first.
- `cards_completed_last_7d` / `cards_completed_prior_7d` count cards whose
  `updated` falls inside the trailing and preceding 7-day windows.
- `metric_series` is an 8-sample daily window (oldest first, today last).
  `shipped` is bucketed by `updated` on `done` cards; the others are
  reconstructed from each card's `state_changed` activity entries.
  `active_agents` counts cards whose reconstructed end-of-day state is
  `in_progress`/`review` **and** which currently have an assigned agent
  (approximate - claim history is not tracked). Cards that pre-date
  state-change logging fall back to their current `state`.
- `chat_cost_*` fields are **server-wide** aggregates riding on the
  per-project payload. They sum each session's cost (a chat's
  `estimated_cost_usd`, a blueprint's `spent_usd`, 0 until recorded;
  archived rows keep the figure stored at delete time), bucketed by
  `last_active` on UTC midnight; today occupies `chat_cost_series_30d[29]`.
  The summary is cached for 30 seconds, so the fan-out requests the All
  Projects view makes return identical values.
  `chat_cost_series_30d` is omitted when empty; treat missing as `0`.
  `chat_cost_has_unpriced_last_30d` is `true` when a session counted in
  `chat_cost_usd_last_30d` has `has_unpriced` set: metered usage with no
  gateway cost and no price, which the figure leaves out. Omitted when false.

Prometheus counters related to chat cost (admin `/metrics` listener):

| Counter                                        | Labels  | Meaning                                                                                   |
| ---------------------------------------------- | ------- | ----------------------------------------------------------------------------------------- |
| `contextmatrix_chat_usage_unknown_model_total` | `model` | A metered chat usage frame had no gateway cost and no price for its model; tokens accumulate, cost stays `$0`, and a frame with tokens sets the session's `has_unpriced`. A subscription frame never counts |
| `contextmatrix_chat_cost_summary_errors_total` | -       | The chat-cost summary failed inside the dashboard; chat-cost fields render as zero        |
| `contextmatrix_chat_subscription_cost_usd_total` | `project`, `model` | Chat and blueprint subscription usage at Claude Code's own API-equivalent figure; not billed spend, never added to `contextmatrix_chat_cost_usd_total` |

### GET /api/projects/{project}/activity

Chronological flat feed of activity-log entries across every card in the
project, newest first. Backfills entries older than the page load (SSE
delivers everything from page load forward).

- `limit` (optional, default 50): non-integer or `<= 0` is 400; values above
  500 clamp to 500.

```json
{
  "items": [
    { "agent": "claude-7a3f", "action": "claimed", "message": "...", "card_id": "ALPHA-003", "ts": "2026-05-17T12:34:56Z" }
  ]
}
```

`message` is omitted when empty. The feed is rolling (no cursor): clients
refresh by re-fetching.

### POST /api/projects/{project}/recalculate-costs

Admin-only in `auth.mode: multi`. Re-prices every card in the project from
the current catalog prices (see
[endpoint pricing](model-selection.md#endpoint-pricing)).

```json
{ "default_model": "claude-sonnet-4-6" }
```

`default_model` is required (400 without it) and prices usage with no model
recorded on its bucket or its card. Cards with a `usage_breakdown`:

- A metered bucket with `cost_source: estimated` is re-priced; one whose
  model has no price any more keeps its stored cost.
- A `cost_basis: unpriced` bucket whose model now has a price is priced and
  moves into the metered bucket of the same agent, model and role (its own
  model, empty included); with no such bucket it becomes one, with
  `cost_source: estimated`. The sticky rules of `report_usage` apply: an
  `actual` target stays `actual`, and collector counts on either side make it
  `collector`. It stays unpriced while its model has no price, and one with
  no tokens is dropped.
- `cost_source: actual` costs are never re-priced (an `actual` bucket can
  still take in moved unpriced usage at its estimate); `cost_basis:
  subscription` buckets are never modified.

On every card it changes, `estimated_cost_usd` becomes the bucket sum. Legacy
cards without a breakdown: fill-missing-only - cards with tokens but $0 cost
get a cost; existing costs are kept. On a shared board run it from one
instance: two instances moving the same unpriced usage within one sync cycle
count it twice (see [shared boards](shared-boards.md#merge-rules)).

```json
{ "cards_updated": 12, "total_cost_recalculated": 0.847 }
```

Token counts are always caller-reported. The MCP `report_usage` tool's
optional `source` field (`"self"`, the default, or `"collector"`) is recorded
as the bucket's `counts_source` and, like `cost_source`, is sticky; the two
are independent. Its `on_behalf_of` field overrides the bucket's `agent` key
while `agent_id` still has to hold the claim, so an orchestrator can attribute
a sub-agent's consumption to that sub-agent.

## Sync Endpoints

### POST /api/sync

Trigger a sync. With `?repo=<name>` only that boards repository syncs;
without it every repo that has a remote syncs. Returns the same list as `GET
/api/sync`. 503 `SYNC_DISABLED` when no repo (or the named repo) has a
remote; 400 `BAD_REQUEST` for an unknown repo name; 500 `SYNC_ERROR` when a
cycle failed.

### GET /api/sync

One status per configured boards repository, in config order (`[]` when no
syncer is wired).

```json
[
  {
    "repo": "team",
    "last_sync_time": "2026-04-05T12:00:00Z",
    "syncing": false,
    "enabled": true,
    "shared": true,
    "remote_reachable": true,
    "unpushed_commits": 0,
    "claims_at_risk": false
  },
  { "repo": "private", "last_sync_time": null, "syncing": false, "enabled": false, "shared": false, "unpushed_commits": 0, "claims_at_risk": false }
]
```

| Field                | Type                | Description                                                                                                                        |
| -------------------- | ------------------- | ---------------------------------------------------------------------------------------------------------------------------------- |
| `repo`               | string              | The boards repository this status describes (`boards` on a single-repo instance)                                                   |
| `last_sync_time`     | RFC 3339 / `null`   | Last completed sync attempt; `null` if none                                                                                        |
| `last_sync_error`    | string, omitempty   | Error from the most recent failed sync                                                                                             |
| `syncing`            | bool                | `true` while a sync is in flight                                                                                                   |
| `enabled`            | bool                | The repo has a remote to sync with                                                                                                 |
| `shared`             | bool                | `boards[].shared` for this repo                                                                                                    |
| `remote_reachable`   | bool, omitempty     | Shared repos: whether the last network call reached the remote. Absent until the first call                                        |
| `last_remote_error`  | string, omitempty   | Shared repos: the last network failure, sanitized                                                                                  |
| `unpushed_commits`   | int                 | Commits on the local branch the remote does not have yet                                                                           |
| `resolutions`        | array, omitempty    | Shared repos: the last 100 resolver actions (`at`, `trigger`, plus the resolution fields: rule, path, card, what was overridden)   |
| `claims_at_risk`     | bool                | Shared repos: `true` once pushes have failed longer than `lease_interval`; peers stall this instance's cards after `lease_timeout` |
| `push_failing_since` | RFC 3339, omitempty | When the current push failure streak began                                                                                         |
| `hidden_projects`    | string[], omitempty | Projects this repo holds under a name an earlier repo owns; on disk and syncing but not served                                     |

## SSE Events

### GET /api/events

Server-Sent Events stream of every board mutation. `?project=<slug>` limits
the stream to that project; events with an empty `project` (sync, playbook,
Jira import, LLM channel, attention) pass every filter.

- The handler sends `: connected\n\n` on subscribe, then `: keepalive\n\n`
  every 30 seconds. `X-Accel-Buffering: no` is set to bypass nginx proxy
  buffering, and the connection's write deadline is cleared so the stream
  survives the server-wide `WriteTimeout`.
- Events are unnamed (`data: {json}\n\n`), so `EventSource.onmessage`
  receives all of them.
- 429 `TOO_MANY_SUBSCRIBERS` once 128 subscribers are connected. Each
  subscriber has a 64-event buffer; a slow consumer silently loses events
  (counted in the `contextmatrix_eventbus_dropped_total` metric) and should
  refetch on `sync.completed`.

```json
{
  "type": "card.state_changed",
  "project": "alpha",
  "card_id": "ALPHA-003",
  "agent": "human:alice",
  "timestamp": "2026-05-17T12:34:56Z",
  "data": { "old_state": "todo", "new_state": "in_progress" }
}
```

`agent` and `data` are omitted when empty. `agent` is `"system"` for
server-initiated changes (auto-transitions, stalls, sync diffs). Events that
originate from a shared-board pull carry `data.source: "sync"`.

| Type                  | `data`                                                                                                                                                                              | Emitted when                                                                           |
| --------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------- |
| `card.created`        | `{source_system, title}` for imported cards, else none; sync diff: `{new_state}`                                                                                                    | Card created locally, or appeared via a shared-board pull                              |
| `card.updated`        | `{old_state, new_state}`, or `{action: "pushed", branch, pr_url}`, `{action: "review_attempts_incremented", review_attempts}`, `{autonomous: true}`, `{worker_status: "completed"}` | Non-state edit, `report_push`, `increment_review_attempts`, promote, worker completion |
| `card.state_changed`  | `{old_state, new_state}`                                                                                                                                                            | Transition via PATCH/MCP, parent auto-transition, or a sync diff                       |
| `card.deleted`        | none; sync diff: `{old_state}`                                                                                                                                                      | Card deleted                                                                           |
| `card.claimed`        | none                                                                                                                                                                                | Claim granted; `agent` is the claimant                                                 |
| `card.released`       | none; force-release: `{previous_agent, forced: true}`                                                                                                                               | Release or force-release                                                               |
| `card.stalled`        | `{previous_agent}`; foreign stall adds `claimed_via`                                                                                                                                | Heartbeat timeout, or a peer instance stalled this instance's claim                    |
| `card.log_added`      | `{action, message}`                                                                                                                                                                 | `add_log`                                                                              |
| `card.usage_reported` | `{prompt_tokens, completion_tokens, cache_read_tokens, cache_creation_tokens, model}`                                                                                               | `report_usage`                                                                         |
| `claim.lost`          | `{previous_agent, claimed_via, claim_epoch, source: "sync"}`                                                                                                                        | A shared-board pull moved a claim this instance held to another instance               |
| `worker.triggered`    | `{worker_status: "queued"}`                                                                                                                                                         | A run is queued: `POST .../run`, `run_card`, or a playbook run                         |
| `worker.started`      | `{worker_status: "running"}`                                                                                                                                                        | Backend reported `running`                                                             |
| `worker.failed`       | `{worker_status: "failed"}`                                                                                                                                                         | Backend reported `failed`                                                              |
| `worker.killed`       | `{worker_status: "killed"}`                                                                                                                                                         | `POST .../stop`                                                                        |
| `worker.parked`       | `{worker_status: "parked", reason, resets_at?}`                                                                                                                                     | `report_parked`                                                                        |
| `project.created`     | none (`project` set, no `card_id`)                                                                                                                                                  |                                                                                        |
| `project.updated`     | none                                                                                                                                                                                |                                                                                        |
| `project.deleted`     | none                                                                                                                                                                                |                                                                                        |
| `playbook.created`    | `{id}` (`project` empty)                                                                                                                                                            |                                                                                        |
| `playbook.updated`    | `{id, run_status?, run_entry?}`; the run keys ride along once a run exists                                                                                                          | Any playbook or entry mutation                                                         |
| `playbook.deleted`    | `{id, run_status?, run_entry?}`                                                                                                                                                     |                                                                                        |
| `sync.started`        | `{trigger, repo}` (`project` empty)                                                                                                                                                 | `trigger` is `startup`, `manual`, or `periodic`                                        |
| `sync.completed`      | `{trigger, repo, changes_pulled, duration_ms}`                                                                                                                                      | Cycle finished; refetch when `changes_pulled` is true                                  |
| `sync.conflict`       | `{trigger, repo, error}` or `{trigger, repo, resolved}`                                                                                                                             | Merge conflict hit, or `resolved` resolver actions applied                             |
| `sync.error`          | `{trigger, repo, error}`                                                                                                                                                            | Cycle failed                                                                           |
| `jira_import.progress` | `{import_id, key, status, project, card_id, reason}`                                                                                                                                | One selected issue of a Jira import finished; the event's own `project` is empty       |
| `jira_import.done`    | `{import_id, status, playbook_id, results, error}`                                                                                                                                  | A Jira import finished or stopped; the event's own `project` is empty                  |
| `llm_channel.changed` | `{mode}` (`project` empty)                                                                                                                                                          | The LLM channel mode was switched, or a worker reported subscription usage (a subscription `report_usage`, a chat usage frame, a usage-limit frame, `report_parked` naming a window and a reset time, or a recorded run-kind status carrying windows), whether or not it replaced the stored reading |
| `sentinel.changed`    | none (`project` empty; the card's `project` and `card_id`; or `project` alone)                                                                                                      | Sentinel's status changed (`project` empty), a Sentinel row of the card changed (a heal of any kind, a finding, a run kind's result), or with `card_id` empty a guidance revision or the standing PR changed |
| `attention.changed`   | none (`project` empty)                                                                                                                                                              | The waiting list changed; refetch `GET /api/attention`. It names nothing, since the list can hold another user's blueprint |

A shared-board pull publishes per-card `card.created` / `card.updated` /
`card.state_changed` / `card.deleted` diffs (with `source: "sync"`) only when
the pull changed a bounded number of cards; larger pulls rely on the
`sync.completed` refetch.

## Playbook Endpoints

Cross-project ordered lists - global and shared, no per-project scoping, no
ownership gate. See [playbooks.md](playbooks.md) and
[data-model.md](data-model.md) § Playbooks for the file format and domain
rules. The subsystem is optional: it is disabled for the whole instance when
any boards repo has a project occupying its reserved `playbooks/` directory
(a `playbooks/.board.yaml` exists). When disabled, none of these routes are
registered (a plain 404, not `PLAYBOOK_NOT_FOUND`).

### GET /api/playbooks

List-view summary of every playbook, sorted by id.

```json
[
  {
    "id": "alpha-rollout",
    "title": "Alpha feature rollout",
    "boards_repo": "team",
    "complete": 1,
    "total": 3,
    "segments": ["complete", "active", "pending"],
    "projects": 2,
    "project_names": ["alpha", "beta"],
    "gates": [2],
    "next": { "type": "card", "project": "alpha", "card": "ALPHA-002", "title": "Wire the flag" },
    "updated_at": "2026-08-20T10:30:00Z"
  }
]
```

`segments` is one status per entry in playbook order (`complete` | `active`
| `missing` | `pending`; `active` means the card is `in_progress`);
`projects` counts the distinct projects referenced by card entries and
`project_names` lists them, sorted (an empty array when there are none).
`source` is the external origin (`system`, `external_id`, `external_url`) of an
imported playbook and is omitted otherwise.
`gates` lists the indexes of manual entries (omitted when there are none).
`next` is the first incomplete entry - `title` is the card title (empty when
the card is missing), or the step text for a manual entry - and is omitted
once every entry is complete. `next.unvetted` is true when that card is
imported and not yet vetted by a human.
`boards_repo` is omitted on a single-repo instance.

### POST /api/playbooks

Creates a playbook. All-or-nothing: an invalid or duplicate entry rejects the
whole call and nothing is written.

```json
{
  "title": "Alpha feature rollout",
  "description": "optional free text",
  "boards_repo": "team",
  "entries": [
    { "type": "card", "project": "project-alpha", "card": "ALPHA-101", "note": "merge this one first" },
    { "type": "manual", "text": "Rebuild worker image and redeploy" }
  ]
}
```

The id is derived from `title` and never changes. `entries` is optional.
`boards_repo` (optional) picks the boards repository; the id is unique across
every repo. Response **201** with the full detail.

**Errors:**

| Status | Code                    | When                                                                  |
| ------ | ----------------------- | --------------------------------------------------------------------- |
| 400    | `BAD_REQUEST`           | `title` is empty, or unknown `boards_repo`                            |
| 409    | `PLAYBOOK_ENTRY_EXISTS` | Duplicate `{project, card}` entry                                     |
| 422    | `VALIDATION_ERROR`      | Invalid entry (unknown type, missing project/card/text, unknown card) |
| 503    | `REMOTE_UNREACHABLE`    | Shared boards: push could not be verified                             |

### GET /api/playbooks/{id}

Resolved detail: metadata plus every entry joined against the card store.

```json
{
  "id": "alpha-rollout",
  "title": "Alpha feature rollout",
  "description": "optional free text",
  "boards_repo": "team",
  "created_by": "human:alice",
  "created_at": "2026-08-20T09:00:00Z",
  "updated_at": "2026-08-20T10:30:00Z",
  "complete": 1,
  "total": 3,
  "entries": [
    {
      "id": "e1",
      "type": "card",
      "project": "project-alpha",
      "card": "ALPHA-101",
      "note": "merge this one first",
      "card_title": "Implement user auth",
      "card_state": "in_progress",
      "card_assigned_agent": "claude-7a3f",
      "complete": false
    },
    {
      "id": "e2",
      "type": "manual",
      "text": "Rebuild worker image and redeploy",
      "done": true,
      "done_by": "human:alice",
      "done_at": "2026-08-20T10:30:00Z",
      "complete": true
    }
  ],
  "followups": []
}
```

A card entry is `complete` when the card is in a terminal state; a broken
reference renders with `missing: true` and counts in `total` but never in
`complete`. `card_unvetted` is true on a card entry whose card is imported
and not yet vetted by a human. All entry fields except `id`, `type`, and
`complete` are omitted when empty.

`source` (`{system, external_id, external_url}`) is present on a playbook
imported from a Jira epic.

`followups` is always present (`[]` when there are none). Each follow-up is
`{id, text, cards, done, done_by?, done_at?}` with `cards` always an array of
`{project, card}` labels. Follow-ups never count in `complete` or `total`.

**Errors:** 404 `PLAYBOOK_NOT_FOUND`.

### PATCH /api/playbooks/{id}

Updates `title` and/or `description`; omitted fields are unchanged.

```json
{ "title": "Alpha feature rollout (revised)" }
```

Response **200** with the full detail. **Errors:** 404
`PLAYBOOK_NOT_FOUND`, 422 `VALIDATION_ERROR` (empty title).

`PATCH /api/playbooks/{id}` also accepts `runnable` (bool) and `base_branch`
(string) from human callers; agents get `403 HUMAN_ONLY_FIELD`. Setting
`runnable: true` forces `autonomous`, `create_pr`, `await_ci`, `merge_pr` and
`base_branch: playbook/<id>` on every non-terminal card entry; it fails with
`422 PLAYBOOK_PROJECT_NO_REPO`, `422 PLAYBOOK_CARD_OWNED`,
`422 PLAYBOOK_CARD_NOT_VETTED` (non-terminal imported cards not yet vetted,
named in `details`), or `422 PLAYBOOK_CARD_FORCE_FAILED` (the cards that would
not take the settings, named in `details`; cards forced before them keep their
settings)
and leaves the flag off. `runnable: false` and `base_branch` return
`409 PLAYBOOK_RUN_ACTIVE` while a run is running or waiting.

Detail responses carry `runnable`, `base_branch`, `branch` (`playbook/<id>`),
`run` and `repos` (`[{project, compare_url}]`); the last three only on a
runnable playbook. `compare_url` compares the playbook branch against
`base_branch`, or against the repository's default branch (looked up through
the GitHub API and cached) when none is set; it names only the playbook
branch while that lookup fails. Summaries carry `runnable` and `run_status`.

Card responses carry `playbook_lock` (`{id, title, run_status}`) when a
runnable playbook owns the card. `PATCH` on such a card returns
`409 PLAYBOOK_LOCKED` when it changes one of the five locked fields, and
`POST .../run` returns `409 PLAYBOOK_RUN_ACTIVE` while the run is active.

### DELETE /api/playbooks/{id}

Deletes the playbook file (git history preserves it). Cards are unaffected.
**204 No Content**. **Errors:** 404 `PLAYBOOK_NOT_FOUND`, 409 `PLAYBOOK_RUN_ACTIVE`
(the run is `running` or `waiting`; stop it first).

### POST /api/playbooks/{id}/entries

Appends one entry.

```json
{ "type": "card", "project": "project-beta", "card": "BETA-042", "note": "optional" }
```

```json
{ "type": "manual", "text": "Run the live runbook" }
```

Response **201** with the full detail.

| Status | Code                    | When                                                      |
| ------ | ----------------------- | --------------------------------------------------------- |
| 404    | `PLAYBOOK_NOT_FOUND`    | Unknown playbook id                                       |
| 409    | `PLAYBOOK_ENTRY_EXISTS` | Duplicate `{project, card}` entry                         |
| 422    | `VALIDATION_ERROR`      | Invalid entry (unknown type, missing field, unknown card) |

### PATCH /api/playbooks/{id}/entries/{entryId}

Patches one entry's `done`, `note`, `text`, or `position`. `done` and `text`
apply only to manual entries; `note` to both. Checking `done` stamps
`done_by`/`done_at` from the caller identity and server clock; unchecking
clears both. `position` is the entry's final index after the move: values
beyond the end clamp, negative is rejected. While a run is `running` or
`waiting`, any `position` that moves the entry is refused; stop the run to
reorder. A `position` equal to the current index is not a move. Likewise
`done: false` on a done manual entry is refused while the run is active;
stop the run to uncheck.

```json
{ "done": true }
```

Response **200** with the full detail.

| Status | Code                          | When                                                                |
| ------ | ----------------------------- | ------------------------------------------------------------------- |
| 404    | `PLAYBOOK_NOT_FOUND`          | Unknown playbook id                                                 |
| 404    | `PLAYBOOK_ENTRY_NOT_FOUND`    | Unknown entry id                                                    |
| 409    | `PLAYBOOK_MOVE_DURING_RUN`    | `position` moves the entry while a run is `running` or `waiting`    |
| 409    | `PLAYBOOK_UNCHECK_DURING_RUN` | `done: false` on a done entry while a run is `running` or `waiting` |
| 422    | `VALIDATION_ERROR`            | `done`/`text` on a card entry, empty `text`, negative `position`    |

### DELETE /api/playbooks/{id}/entries/{entryId}

Removes one entry; its id is never reused. Response **200** with the full
detail (the playbook still exists). **Errors:** 404 `PLAYBOOK_NOT_FOUND`,
404 `PLAYBOOK_ENTRY_NOT_FOUND`, 409 `PLAYBOOK_RUN_ACTIVE` (the entry is the
run's current card, or a non-terminal card with a queued or running worker;
stop the run first).

### POST /api/playbooks/{id}/followups

Adds one follow-up: a check a person makes after the run. Follow-ups are not
human-gated, never run as steps, and are accepted during a run; they never
change run state. `cards` is an optional list of `{project, card}` labels (the
cards need not be entries); `position` inserts at that index (omitted appends,
beyond the end clamps).

```json
{ "text": "Check the dashboard", "cards": [{ "project": "project-alpha", "card": "ALPHA-101" }] }
```

Response **201** with the full detail.

| Status | Code                 | When                                                                  |
| ------ | -------------------- | --------------------------------------------------------------------- |
| 404    | `PLAYBOOK_NOT_FOUND` | Unknown playbook id                                                   |
| 422    | `VALIDATION_ERROR`   | Empty `text`, a card ref missing `project` or `card`, negative `position` |

### PATCH /api/playbooks/{id}/followups/{followupId}

Patches one follow-up's `done`, `text`, `cards`, or `position`. Checking
`done` stamps `done_by`/`done_at` from the caller identity and server clock;
unchecking clears both. `cards` replaces the list when present (`[]` clears
it). `position` is the final index after the move. Allowed during a run.
Response **200** with the full detail.

| Status | Code                          | When                                                         |
| ------ | ----------------------------- | ------------------------------------------------------------ |
| 404    | `PLAYBOOK_NOT_FOUND`          | Unknown playbook id                                          |
| 404    | `PLAYBOOK_FOLLOWUP_NOT_FOUND` | Unknown follow-up id                                         |
| 422    | `VALIDATION_ERROR`            | Empty `text`, an incomplete card ref, negative `position`    |

### DELETE /api/playbooks/{id}/followups/{followupId}

Removes one follow-up; its id is never reused. Response **200** with the full
detail. **Errors:** 404 `PLAYBOOK_NOT_FOUND`, 404 `PLAYBOOK_FOLLOWUP_NOT_FOUND`.

**Attribution** (`created_by`, `done_by`): the same resolved identity as
cards - session in multi mode, else `X-Agent-ID`, falling back to
`human:web`.

### POST /api/playbooks/{id}/run

Run starts a run, or resumes a `stopped` one. Human-only; the MCP equivalent
is `run_playbook`, which also makes the playbook runnable first. A `running` or
`waiting` run is refused with `409 PLAYBOOK_RUN_ACTIVE`; resume a `waiting`
run with Stop, then Run. Writes the run block with `status: running` and
`reason` cleared. `entry` is cleared unless a card entry still has a live
worker (after a Stop whose kill failed, or a hand run made while stopped); then
the run stays on that entry, preferring the stopped run's own, and waits for
that worker before starting anything else. `started_at` is kept across a
resume, and the walker starts. A Run that arrives while a Stop of the same
playbook is still in progress waits for it to finish first. `202` with the playbook detail.
Errors: `403 HUMAN_ONLY_FIELD`, `404 PLAYBOOK_NOT_FOUND`,
`409 PLAYBOOK_NOT_RUNNABLE`, `409 PLAYBOOK_RUN_ACTIVE`, `503 BACKEND_DISABLED`.

### POST /api/playbooks/{id}/stop

Marks the run `stopped` (with `ended_at`), then kills, on this instance, the
current card's worker and every worker queued or running on the run's other
cards when the stop was written, skipping `done` and `not_planned` cards. A
launch already in flight finishes first, and Stop then kills the worker it
queued. A hand run on another card after the stop is left alone. A failed kill
answers `502` (run stopped, kill failed); stop that card's worker from the card,
or with `POST /api/projects/{project}/stop-all`.
`202` with the detail. Errors: `403 HUMAN_ONLY_FIELD`, `404 PLAYBOOK_NOT_FOUND`,
`409 PLAYBOOK_RUN_INACTIVE`, `502 BACKEND_UNAVAILABLE` (run stopped, a kill
failed; the other workers were still killed).

## Worker & Backend Endpoints

The web UI's run controls plus the HMAC-signed callbacks the task and chat
backends make to CM. See [remote-execution.md](remote-execution.md) for the
webhook protocol, HMAC signing, and backend configuration, and
[running-cards.md](running-cards.md) for the operator workflow.

**HMAC-signed callbacks** (`/api/agent/*`, `/api/chat/*`, `/api/v1/*`)
require both `X-Signature-256` (`sha256=` + HMAC-SHA256 of the body, signed
with that backend's `api_key`; GETs sign an empty body) and
`X-Webhook-Timestamp`. A missing header, a bad signature, a timestamp more
than 5 minutes off, or a replayed signature is 403 `INVALID_SIGNATURE`. The
`/api/agent/*`, `/api/backend/health`, `/api/worker/logs`, and `/api/v1/*`
routes exist only when a task backend is configured; `/api/chat/*` only when
a chat backend is enabled with an `api_key`.

### POST /api/projects/{project}/cards/{id}/run

Trigger remote execution for a card. Human-only. Requires the card to be in
`todo`, every `depends_on` card in `done` (otherwise `409 DEPENDENCIES_NOT_MET`
with details `blocked by <ID>, ...`), and a task backend configured. The
`autonomous` flag is not required.

Optional JSON body:

```json
{ "interactive": true }
```

When `interactive` is `true`, the container starts in Human-in-the-Loop
(HITL) mode: the worker begins plan drafting immediately and pauses at its
built-in gates (plan approval, review decision) for input
delivered through `/message`. CM forces `interactive` off for autonomous
cards. Mob settings come from the stored card, not the body.

The run never modifies the card's automation flags: the stored `create_pr`
value decides whether the worker opens a pull request. The worker pushes its
own `cm/<lowercase-card-id>` branch (`cm/<lowercase-card-id>-<KEY>` for a
Jira-imported card, key uppercase); `report_push` afterward sets the stored
`branch_name` to the worker-reported value. The trigger payload carries a
git token (`git_token`, `git_token_expires_at`), the `llm_endpoint` and the
model `selection` (see [remote execution](remote-execution.md#post-agent_urltrigger)). For a GitHub
App credential the token covers the project's repository only; a PAT is passed
through unchanged.

Returns **202 Accepted** with the updated card (`worker_status: "queued"`) as
soon as the backend webhook is accepted; the container is provisioned
asynchronously.

| Status | Code                  | When                                                                                                       |
| ------ | --------------------- | ---------------------------------------------------------------------------------------------------------- |
| 403    | `HUMAN_ONLY_FIELD`    | Caller is not `human:`                                                                                     |
| 403    | `CARD_NOT_VETTED`     | The card has a `source` and is not vetted                                                                  |
| 409    | `INVALID_TRANSITION`  | Card is not in `todo`                                                                                      |
| 409    | `WORKER_CONFLICT`     | Card is already `queued` or `running`                                                                      |
| 409    | `PLAYBOOK_RUN_ACTIVE` | The card's playbook run is `running` or `waiting`, including a Run that wins a race                       |
| 409    | `VALIDATION_ERROR`    | The project's `github_credential` binding is broken, or a git token cannot be minted for the project repo (the App is not installed on it, or `repo` is not an owner/repo remote); worker status reverts, activity entry `run-rejected` |
| 422    | `VALIDATION_ERROR`    | The model selection is too large for the agent to hand its container (`details` gives the size and the limit); the card is not queued and nothing is sent |
| 502    | `BACKEND_UNAVAILABLE` | Webhook failed                                                                                             |
| 503    | `BACKEND_DISABLED`    | No task backend configured                                                                                 |

### POST /api/projects/{project}/cards/{id}/message

Send a chat message to a container running in interactive mode. Human-only.
The running check runs before the body is read.

```json
{ "content": "Please focus on the authentication module first." }
```

Returns **202** with `{ "ok": true, "message_id": "<uuid>" }`.

| Status | Code                  | When                             |
| ------ | --------------------- | -------------------------------- |
| 409    | `WORKER_NOT_RUNNING`  | `worker_status` is not `running` |
| 413    | `CONTENT_TOO_LARGE`   | `content` exceeds 8 KiB          |
| 422    | `VALIDATION_ERROR`    | `content` is empty               |
| 502    | `BACKEND_UNAVAILABLE` | Webhook failed                   |
| 503    | `BACKEND_DISABLED`    | No task backend configured       |

### POST /api/projects/{project}/cards/{id}/promote

Promote an interactive session to autonomous. Human-only. Requires
`worker_status: "running"`. Two steps, in order:

1. Flip the card's `autonomous` flag, append a `promoted` activity entry,
   commit, and publish `card.updated` with `{autonomous: true}`. Idempotent:
   an already-autonomous card returns the current card without any webhook.
2. Send the `/promote` webhook to the task backend, which confirms the flag
   via `GET /api/v1/cards/{project}/{id}/autonomous` before telling the worker
   to re-read the card at its next gate.

Returns **202 Accepted** with the updated card.

| Status | Code                  | When                                                                                               |
| ------ | --------------------- | -------------------------------------------------------------------------------------------------- |
| 403    | `HUMAN_ONLY_FIELD`    | Caller is not `human:`                                                                             |
| 409    | `WORKER_NOT_RUNNING`  | `worker_status` is not `running`                                                                   |
| 409    | `INVALID_TRANSITION`  | Card is `done` or `not_planned`; nothing is sent                                                   |
| 502    | `BACKEND_UNAVAILABLE` | Webhook failed - CM rolls back the flag flip and records a `promote-webhook-failed` activity entry |

```bash
curl -X POST http://localhost:8080/api/projects/my-project/cards/PROJ-042/promote \
  -H 'X-Requested-With: contextmatrix' -H 'X-Agent-ID: human:alice'
```

### POST /api/projects/{project}/cards/{id}/stop

Stop a running execution. Human-only. Sends a kill webhook and returns
**202 Accepted** with the updated card (`worker_status: "killed"`).

**Errors:** 403 `AGENT_MISMATCH` when a peer instance holds the claim; 409
`WORKER_NOT_RUNNING` unless the status is `queued` or `running`; 502
`BACKEND_UNAVAILABLE`; 503 `BACKEND_DISABLED`.

### POST /api/projects/{project}/stop-all

Stop every queued or running execution in a project. Human-only. Cards
claimed by another instance are skipped.

```json
{ "affected_cards": ["PROJ-001", "PROJ-003"], "failed_to_update": ["PROJ-007"] }
```

**200** when every stop landed, **207 Multi-Status** when `affected_cards`
and `failed_to_update` are both non-empty. `failed_to_update` is omitted when
empty.

### GET /api/backend/health

Browser-facing fixed path (session required in multi mode). Proxies `GET
/health` on the task backend for the board's capacity meter; `max_concurrent`
is the backend-global cap.

```json
{ "ok": true, "running_containers": 2, "max_concurrent": 4 }
```

- The route is registered only when a task backend is configured; without one
  the path answers 404 (the web UI does not call it then).
- 502 `BACKEND_UNAVAILABLE` when the probe fails (timeout, transport error,
  non-2xx). Upstream details are logged, not returned; callers should hide
  the meter.

Results (including failures) are cached for 2 seconds and concurrent callers
are coalesced through singleflight; the probe uses a 3 s timeout.

### GET /api/backends/{backend}/images

Proxies `GET /images` on the named backend (`agent` or `chat`) for the
project-settings image pickers. Session-gated and admin-gated in multi mode;
open in none mode.

```json
{
  "ok": true,
  "images": [
    {
      "tags": ["ghcr.io/example-org/contextmatrix-agent-worker:2026-07-01"],
      "digests": ["ghcr.io/example-org/contextmatrix-agent-worker@sha256:abc123..."],
      "created": 1751328000,
      "size": 1073741824
    }
  ]
}
```

`digests`, `created`, and `size` are omitted when empty.

- 404 `BACKEND_NOT_FOUND` when `{backend}` is not `agent` or `chat`.
- 503 `BACKEND_DISABLED` when that backend is not configured.
- 502 `BACKEND_UNAVAILABLE` when the probe fails (5 s timeout).

Results are cached per backend for 30 seconds behind a singleflight.

### GET /api/worker/logs

SSE log stream. Browser-facing fixed path: a session is required in multi
mode; HMAC signing toward the backend happens server-side.

| Parameter | Required | Description                                            |
| --------- | -------- | ------------------------------------------------------ |
| `project` | yes      | 400 when missing, 404 `PROJECT_NOT_FOUND` when unknown |
| `card_id` | no       | Enables card-scoped mode                               |

- **Card-scoped** (`?project=P&card_id=X`): replays every buffered event of
  the card's session (including HITL questions), then tails live events. The
  session exists from when the card enters `running` until `failed`,
  `killed`, or `completed`.
- **Project-scoped** (`?project=P`): same replay-then-tail guarantee over the
  project's buffered events. Used by the Worker Console panel.

Both return **204** when no session manager is wired. The response is
`text/event-stream` with `X-Accel-Buffering: no`; `: keepalive\n\n` is
written every 30 seconds.

Each normal event carries a JSON payload:

```json
{
  "ts": "2026-04-08T12:34:56.789Z",
  "card_id": "PROJ-042",
  "type": "text",
  "content": "[round 1] seat-1 (correctness): the parser change misses...",
  "seq": 42,
  "agent": "seat-1",
  "model": "z-ai/glm-5.2"
}
```

`type` is passed through from the backend's log entry: `text`, `thinking`,
`tool_call`, `stderr`, `system`, `user`, `usage` (empty `content`), or
`status`. `agent` and `model` appear only on mob-session discussion frames
(`seat-1`..`seat-N`, `guest-<name>`, `moderator`, `human`; see
[remote-execution.md](remote-execution.md#mob-sessions)).

Marker frames:

| Frame type | Payload                                | Meaning                                                    |
| ---------- | -------------------------------------- | ---------------------------------------------------------- |
| `terminal` | `{"type":"terminal","seq":N}`          | Session ended; no further events                           |
| `dropped`  | `{"type":"dropped","seq":N,"count":N}` | Server ring-buffer overflowed; `count` events were evicted |

The web client tracks `seq`, renders a gap marker when `seq > lastSeq + 1`
or on `dropped`, and stops reconnecting after `terminal`.

### POST /api/agent/status

Task-backend callback reporting a worker-status transition.

```json
{ "card_id": "PROJ-042", "project": "my-project", "worker_status": "running", "message": "container started", "run_id": "r1" }
```

`run_id` is the backend's id for the run, present on every status of an
admitted run. `stop_cause` is present on terminal statuses only; an absent or
unknown value means unknown. CM records the cause only for the run whose
`running` status carried the same `run_id`.

`worker_status` must be `running`, `failed`, or `completed`; the server-only
`queued` and `killed` are 422 `VALIDATION_ERROR`. `message`, when present,
is appended to the card's activity log. Returns **200** with the updated
card; 400 `BAD_REQUEST` on malformed JSON.

A status with `kind` set is a Sentinel run kind's terminal status. CM routes
it on `kind` before it touches the card: it never updates the card, its
activity log or its run row. It returns **200** with `{}`, also for a repeat
of a recorded `run_id`, which changes nothing; 500 when Sentinel cannot
record it, so the backend's retry delivers it again.

```json
{
  "card_id": "PROJ-042", "project": "my-project", "worker_status": "completed",
  "run_id": "PROJ-042-k3j9x2qa", "stop_cause": "done", "kind": "investigate",
  "result": { "investigate": { "diagnosis": "...", "cause": "card",
    "fix": { "verify": { "command": "go test ./...", "timeout_seconds": 900 } },
    "findings": [{ "kind": "card_advice", "text": "...", "evidence": "..." }] } },
  "usage": [{ "model": "vendor/model-a", "input_tokens": 41210, "output_tokens": 2210,
    "cache_read_tokens": 0, "cache_creation_tokens": 0, "cost_usd": 0.1534 }]
}
```

| Field           | Rule                                                                                                         |
| --------------- | ------------------------------------------------------------------------------------------------------------ |
| `kind`          | `check`, `investigate`, `analyse` or `guidance_pr`                                                           |
| `card_id`       | Empty exactly for `guidance_pr`, which names no card; every other kind names its card                        |
| `worker_status` | `completed` or `failed`; a run kind sends no `running` status                                                |
| `result`        | Only on `completed` with `stop_cause` `done`; holds exactly the member `kind` names |
| `usage`         | At most 16 rows, one per model: `model` plus the token counts, `cost_usd`, `cost_basis` and `subscription` of a usage frame; none on `guidance_pr`, which runs no model |

A status that breaks any rule or limit is 422 `VALIDATION_ERROR`, and nothing
in it is recorded:

| Item                                              | Limit                                                                                         |
| ------------------------------------------------- | --------------------------------------------------------------------------------------------- |
| Request body                                      | 1 MiB                                                                                         |
| `investigate.diagnosis`                           | 32 KiB                                                                                        |
| `investigate.cause`                               | `card`, `model`, `environment` or `ecosystem`                                                 |
| `investigate.fix.section`                         | 16 KiB                                                                                        |
| `investigate.fix.retire_subtasks`, `forward_to`   | 50 IDs each                                                                                   |
| `investigate.findings`, `analyse.findings`        | 50 each                                                                                       |
| A finding's `kind`                                | `guidance`, `code`, `card_advice`, `project_verify`, `hard_card` or `ecosystem`               |
| A finding's `title`, `text`, `evidence`           | 200 bytes, 16 KiB, 4 KiB                                                                      |
| `guidance_pr.outcome`                             | `pushed`, `unchanged`, `stale` or `refused`                                                   |
| `guidance_pr.pr_url`, `head_sha`, `file`          | On `pushed` and `unchanged`: an `https://` URL of at most 2 KiB, a 40 or 64 digit lower-case hex SHA, and a clean repo-relative path of at most 512 bytes (no leading `/`, no empty, `.` or `..` segment); none on `stale` |
| `guidance_pr.absent_from_repo`                    | On `refused`: 1 to 64 entries of at most 512 bytes                                            |
| `check.candidates`                                | 32 entries of at most 512 bytes                                                               |
| `check.absent_from_repo`                          | 64 entries of at most 512 bytes                                                               |
| `check.trial`, when set                           | `finished`, `timeout`, `toolchain`, `infrastructure` or `rejected`                            |
| A `usage` row                                     | Token counts and `cost_usd` non-negative, and the rows' costs a finite total; each `subscription` window named, with a non-negative `utilization` |

What Sentinel does with an accepted status is in
[Sentinel](sentinel.md#run-kind-results).

### GET /api/v1/cards/{project}/{id}/autonomous

Task-backend read used by `/promote`'s fail-closed check. Returns exactly
`{"autonomous": <bool>}`; no other card field is exposed on this path.

### GET /api/agent/task-skills-source

Returns the task-skills repo pointer the backend clones for itself. `GET
/api/chat/task-skills-source` returns the same shape for the chat backend.

```json
{
  "git_remote_url": "https://github.com/org/task-skills.git",
  "ref": "9fceb02d0ae598e95dc970b74767f19372d61af8",
  "token": "ghs_...",
  "token_expires_at": "2026-07-05T13:00:00Z"
}
```

`git_remote_url` and `ref` come from `task_skills.dir`: when the directory is
a git checkout, `git_remote_url` is its `origin` URL and `ref` is the resolved
HEAD commit SHA. When it is not a checkout, `git_remote_url` falls back to the
configured `task_skills.git_remote_url` and `ref` is `""`. Both are `""` when
neither is available.

`token` is a clone credential minted from the instance `github.*` credential
(the task-skills repo is instance-scoped, never bound to a project pool
entry). It is best-effort: when minting fails the response carries only the
pointer and the backend falls back to its own credential. `token_expires_at`
is absent for PAT-backed credentials (no server-managed TTL; absent means
"do not schedule a refresh").

### GET /api/agent/git-credentials

Re-mints the git token mid-run - App installation tokens live
about an hour while card runs can go far longer.

Query parameters `project` and `card_id` are both required (400). The card
must exist and have `worker_status: running`, so the endpoint is not a free
token faucet. The token is minted from the project's `github_credential`
binding (or the instance credential when unbound); a broken binding fails
closed and never substitutes the instance credential. The token covers the
project's repository only (the repository named by the project's `repo`); a PAT
is returned unchanged, and an App credential whose project `repo` is not an
`owner/repo` remote gets a 502.

```json
{ "token": "ghs_...", "expires_at": "2026-07-05T13:00:00Z" }
```

`expires_at` is absent for PAT-backed credentials.

| Status | Code               | When                                       |
| ------ | ------------------ | ------------------------------------------ |
| 409    | `VALIDATION_ERROR` | Card not running, or the binding is broken |
| 502    | `INTERNAL_ERROR`   | A provider resolved but minting failed     |

## Worker Endpoints

### GET /api/worker/git-credentials

Serves per-repo git credentials to chat workers and to the architect on
demand. Authentication is a **bearer token**, not HMAC request signing and
not the session cookie:

```
Authorization: Bearer <session_id>.<base64url HMAC-SHA256 mac>
```

The token is minted once per session at session start (`git_credentials_token`
in the start payload) from the backend's `api_key` and the session id: the
chat entry's key for chat sessions, the architect entry's key for blueprint
sessions. It is deterministic and never persisted: verification re-derives it
from the session id embedded in the token and compares in constant time
against every configured key. A token is bound to the kind of the key that
minted it, so an architect-minted token for a chat session id (or the
reverse) is refused exactly like a malformed token. When both entries share
one `api_key`, a token verifies for either kind. The model is identical in
both auth modes.

| Param  | Meaning                                                                     |
| ------ | --------------------------------------------------------------------------- |
| `host` | Bare host of the repo the worker is about to operate on (e.g. `github.com`) |
| `path` | `owner/repo`, with or without a trailing `.git`                             |

Resolution: `(host, path)` is matched case-insensitively (host ports, trailing
dots, and `.git` suffixes normalized) against every project's `repo` or
`repos`; only an exact `owner/repo` match selects a project. A matched
project resolves through its `github_credential` binding (fail-closed on a
broken binding; an unbound project uses the instance credential). No match
resolves to the instance-wide `github.*` credential. Either way the minted
token covers only the requested repository (the bare repo name; a PAT is
returned unchanged), never the whole installation. A request is refused with
403 when both parameters are omitted, when `path` is not exactly
`owner/repo`, or when the repo name is that of a repository CM pushes to
itself (a boards repo or the task-skills repo). The deny check compares the
bare name only, because GitHub scopes an installation token by name inside
the installation's account: a same-named repo under another owner or host is
refused too. Exactly one parameter present is 400.

```json
{ "username": "x-access-token", "token": "ghs_...", "expires_at": "2026-07-05T13:00:00Z" }
```

`username` is always the literal `x-access-token`. `expires_at` is omitted
for PAT-backed credentials.

| Status | Code                 | When                                                                                                                       |
| ------ | -------------------- | -------------------------------------------------------------------------------------------------------------------------- |
| 400    | `BAD_REQUEST`        | Exactly one of `host`/`path` is missing                                                                                    |
| 401    | `UNAUTHORIZED`       | Bearer absent, malformed, fails the HMAC comparison against every configured key, or was minted for the other session kind |
| 403    | `FORBIDDEN`          | Both `host`/`path` omitted, `path` is not `owner/repo`, or the repo name is a boards or task-skills repo                  |
| 404    | `CHAT_NOT_FOUND`     | The session id embedded in the bearer does not exist                                                                       |
| 409    | `WORKER_NOT_RUNNING` | The session exists but is cold (chat container gone, or blueprint ended)                                                   |
| 409    | `VALIDATION_ERROR`   | Matched project's binding is broken, or no provider is configured at all                                                   |
| 500    | `INTERNAL_ERROR`     | Session-liveness lookup failed for another reason                                                                          |
| 502    | `INTERNAL_ERROR`     | A provider resolved but the scoped mint failed                                                                             |

Neither the bearer nor any minted token is ever logged or echoed in
`details`. The route is registered when the chat manager is wired and at
least one of the chat and architect entries is enabled with an `api_key`;
GET-only, so the CSRF guard does not apply.

## Chat Endpoints

Project-agnostic chat sessions that run the same worker image as card runs
in long-lived containers. Routes are registered only when the chat manager
and SSE hub are wired. Identity follows the `X-Agent-ID` convention; the
server defaults to `human:web` when the header is absent.

**Ownership (multi mode):** every session is owned by the identity that
created it (`created_by`, `human:<username>`). The list is force-scoped to
the caller (`?created_by=` is ignored), and every per-ID endpoint returns the
same `404 CHAT_NOT_FOUND` for foreign and nonexistent IDs. In `none` mode
the surface is unscoped and `?created_by=` is a plain filter. Admin
management lives under `/api/admin/chats`.

### Session object

| Field                                                                              | Presence  | Meaning                                                                                    |
| ---------------------------------------------------------------------------------- | --------- | ------------------------------------------------------------------------------------------ |
| `id`, `title`, `status`, `created_at`, `last_active`, `created_by`                 | always    | `id` is a 26-character base32 ULID; `status` is `cold`, `active`, `warm-idle`, or `ending` |
| `kind`                                                                             | always    | `chat` or `architect`; rows written before kinds existed read as `chat`                    |
| `project`, `container_id`, `workspace`, `model`                                    | omitempty | `workspace` is a string list; `model` is set at creation and reused on every `/open`       |
| `mode`, `cost_cap_usd`                                                             | omitempty | Architect sessions only; both are set at creation, then `mode` changes through `/mode` and `cost_cap_usd` through `/cap`. `workspace` holds the target projects |
| `plain_language`                                                                   | omitempty | Architect sessions only; set at creation and never changed. Every start sends it |
| `unattended`                                                                       | omitempty | Architect sessions only; set at creation and never changed. Every start sends it |
| `origin_chat`, `origin_seq`                                                        | omitempty | Architect sessions started from a hand-off only: the chat and its `handoff` row; set at creation and never changed |
| `context_tokens`                                                                   | omitempty | Last `input + cache_read + cache_create` reported by the model; a closing subscription frame (see [`GET /logs`](remote-execution.md#get-backend_urllogs)) or a usage frame with no tokens leaves it |
| `context_tokens_updated_at`                                                        | always    | Zero time (`0001-01-01T00:00:00Z`) until the first usage entry that sets `context_tokens`  |
| `rehydration_active`, `rehydration_started_at`                                     | omitempty | `true` between a cold reopen and the agent's `chat_rehydration_complete` call              |
| `prompt_tokens`, `completion_tokens`, `cache_read_tokens`, `cache_creation_tokens` | omitempty | Cumulative totals across usage frames                                                      |
| `estimated_cost_usd`                                                               | omitempty | Running cost: per metered usage frame the gateway's `cost_usd` when reported, else the `report_usage` cache-tier formula. A subscription frame adds its `cost_usd`, Claude Code's own figure, and is never priced; see [Claude Code cost](remote-execution.md#cost) |
| `subscription_cost_usd`                                                            | omitempty | The part of `estimated_cost_usd` that is API-equivalent cost of Claude Code subscription usage, not billed spend |
| `has_unpriced`                                                                     | omitempty | `true` once a metered usage frame with tokens had no gateway cost and no price: the session's cost (`estimated_cost_usd`, `spent_usd` for a blueprint) leaves that usage out. Never cleared |
| `pinned`                                                                           | omitempty | `true` once pinned; set through `PATCH /api/chats/{id}`                                    |
| `spent_usd`                                                                        | omitempty | Architect sessions only: the architect's `cost.spent_usd` as CM last read it; absent until the first read. CM reads it on each blueprint view read, after each architect run, and once at startup for a blueprint without one or with a stored wait |
| `assistant_working`, `assistant_working_since`                                     | omitempty | In-memory presence derived from `status` log frames                                        |
| `llm_channel`                                                                      | always    | `endpoint` or `claude_code`: the LLM channel mode the session starts in, set at creation and at every cold open (an `/open` or a send to a cold session). The session keeps it until it goes cold; a cold open adopts the current mode |

### POST /api/chats

Creates a session row in `cold`; no container starts.

```json
{ "title": "Investigate auth-flow regression", "project": "contextmatrix", "model": "claude-opus-4-8" }
```

All three fields are optional, but the body must be valid JSON (`{}` at
minimum). An empty `title` is filled from the first user message; `project`
may be empty for cross-project chats; `model` defaults to
`backends.chat.default_model` (`claude_code.default_model` while new chats
start in `claude_code` mode) and is forwarded to the container on every cold
open. A `claude_code` open maps it to a Claude Code alias or ID; an endpoint
open maps it only when the session last ran on `claude_code`, so a bare Claude
Code alias or ID then becomes the backend default.

Model validation follows the mode the session's kind starts in. In
`claude_code` mode `model` must be a Claude Code alias (`opus`, `sonnet`,
`haiku`, `fable`, stored as is) or map to a well-formed Claude Code ID (stored
as that ID), checked by form alone: a model outside the Claude Code catalog is
accepted. Otherwise it
follows the active source (see `GET /api/chats/models`): in `endpoint` mode
`model` must be in the endpoint's served list, in `openrouter` mode in CM's
vendor-screened catalog. An unknown model is 400 `INVALID_MODEL`, and an
unfetched or failed list fails open. When both an
OpenAI-compatible endpoint and an OpenRouter chat backend are configured,
endpoint mode wins. With neither, the value is accepted unvalidated.

A blueprint session on the architect backend takes its own fields:

```json
{ "kind": "architect", "projects": ["alpha", "beta"], "mode": "auto", "cost_cap_usd": 3, "plain_language": true, "unattended": true }
```

`kind` defaults to `chat`. An architect session needs at least one existing
project in `projects`, a valid `mode` (`default`, `auto`, `auto+emit` or
`yolo`; `default` when omitted), a non-negative `cost_cap_usd` and no
`project`. `plain_language` (default `false`) runs the blueprint in plain
language: the person is asked only what they want and how it should look and
work, and sees each technical decision as what it means for them. It is fixed
at creation and ignored on a chat session. `unattended` (default `false`)
has the architect plan so the playbook run never stops for a person except at
a real gate, and put the checks a person makes after the run in the playbook's
follow-ups. It is fixed at creation, no endpoint changes it, and it is ignored
on a chat session. `model` is not defaulted at create for architect sessions:
the cold open uses `backends.architect.default_model` (`claude_code.default_model`
when the architect starts in `claude_code` mode). A `model` equal to
`backends.architect.default_model` is accepted without catalog validation,
exactly like an omitted one; any other model is validated as for chat
sessions, by the mode the architect starts in.
Violations are 400 `INVALID_CHAT_INPUT` with the reason in `details`; a create
with no architect backend configured is 409 `CHAT_KIND_UNAVAILABLE`.

`origin_chat` and `origin_seq` start a blueprint from a hand-off: `origin_chat`
must be the caller's own plain chat and `origin_seq` the seq of its newest
`handoff` row. At most one blueprint exists per hand-off: 409 `HANDOFF_TAKEN`
when one does (deleting it frees the hand-off), 409 `HANDOFF_REPLACED` when a
newer hand-off exists. A foreign or missing origin chat is 404
`CHAT_NOT_FOUND`; any other origin error is 400 `INVALID_CHAT_INPUT`. The
session response carries `origin_chat` and `origin_seq`.

**Response:** 201 with the session.

### GET /api/chats/models

Tells the New Chat dialog which model picker to render. `?kind=architect`
answers for the mode new blueprints start in, which can differ from the chat
kind's while only one of them runs on `claude_code`; the blueprint picker, a
blueprint pane's context window and the cost cap's price check ask for it. Without `kind` (or with `kind=chat`) the answer is for new chats; any
other value is a 400.

```json
{
  "source": "openrouter",
  "models": [ { "id": "anthropic/claude-sonnet-4.5", "label": "anthropic/claude-sonnet-4.5", "max_tokens": 200000 } ],
  "default": "anthropic/claude-sonnet-4",
  "architect_default": "anthropic/claude-opus-4"
}
```

- `"openrouter"`: `models` is the vendor-screened OpenRouter catalog (`id` =
  `label` = slug, `max_tokens` = context window) from the server-side cache;
  empty only when the catalog has not been fetched.
- `"endpoint"`: `llm_endpoint.type: openai`. `models` is the endpoint's
  served list, cached for 5 minutes with last-good fallback; when the
  upstream fetch fails the response carries `fetch_error` with an empty
  list. Also returned as
  `{"source":"endpoint","models":[],"default":"","architect_default":""}` when
  no chat backend is configured and the kind asked for does not start in
  `claude_code` mode (`architect_default` is still the architect entry's
  default when that backend is configured).
- `"claude_code"`: new sessions of the kind asked for start in `claude_code`
  mode (the LLM channel is `claude_code` and the kind's backend is in
  `claude_code.backends`). `models` is the
  Claude Code catalog plus `claude_code.default_model` when the catalog lacks
  it, or `claude_code.default_model` alone while there is no catalog (no
  `backends.agent.aa_api_key`, or before the first refresh). `default` is
  `claude_code.default_model`, as is `architect_default` when the architect
  runs in `claude_code` mode too.

`architect_default` is always present: `backends.architect.default_model` when
the architect backend is configured (`claude_code.default_model` under the
`claude_code` source when the architect runs in that mode too), else `""`.
The New blueprint dialog seeds its model pick from it.

Blacklisted models carry `"blacklisted": true` (absent otherwise, best-effort
join, informational only - see `GET /api/models`). Under the `openrouter`
and `endpoint` sources, models CM has no gateway price for carry
`"unpriced": true` (absent otherwise): a blueprint on one opens and runs, but
its cost cap cannot stop a run while it works; the next run does not start
once the spend the endpoint reports uses the cap up. Under `claude_code` no model carries
`unpriced`: Claude Code applies a blueprint's cap per run.

### GET /api/chats

List sessions, newest first by `last_active`. Always an array, `[]` when
empty.

| Param        | Default | Max  | Effect                                                             |
| ------------ | ------- | ---- | ------------------------------------------------------------------ |
| `project`    | -       | -    | Filter by project name                                             |
| `status`     | -       | -    | `cold` / `active` / `warm-idle` / `ending`; unknown values are 400 |
| `kind`       | -       | -    | `chat` or `architect`; an unknown kind matches nothing             |
| `created_by` | -       | -    | Filter by agent ID (`none` mode only)                              |
| `limit`      | `500`   | 5000 | Above the max clamps; non-numeric or `< 1` is 400                  |

### GET /api/chats/{id}

Returns the session. `404 CHAT_NOT_FOUND` if unknown.

### PATCH /api/chats/{id}

Renames and/or pins a session. Both fields are optional; with neither, nothing
is written and the session comes back unchanged. Renaming writes only the
title and pinning only the pin, so `last_active`, `status` and `container_id`
stay as they were. Body is
decoded before the ownership check, so bad JSON is 400 even for an unknown id.

```json
{ "title": "Renamed: auth-flow regression", "pinned": true }
```

**Response:** 200 with the updated session.

### DELETE /api/chats/{id}

Removes the session and its transcript. An `active` or `warm-idle` container
is ended first; live streams are closed. **204 No Content**.

### POST /api/chats/{id}/open

Starts the chat container for a `cold` session. Idempotent for `active`;
reattaches for `warm-idle`. **200** with the refreshed session (`status:
active`, `container_id` set). 429 `TOO_MANY_CHATS` when `chat.max_concurrent`
(active plus warm-idle plus in-flight opens; `0` = unlimited) is reached.
An `architect` (blueprint) session starts on the architect backend instead,
is never counted against `chat.max_concurrent`, and so never gets 429.

### POST /api/chats/{id}/end

Closes the container's stdin and force-stops it. **200** with the refreshed
session (`status: cold`, `container_id` cleared). Already-cold is a no-op.
An `architect` session is ended on the architect backend.

### POST /api/chats/{id}/clear

Clears the worker's working memory without ending the session. The server
sends `/clear` to the worker, marks every prior transcript row
`rehydration_phase = true` (excluded from future cold-open resume payloads),
and appends a divider row (`role: system`, `content: "Context cleared"`,
`kind: "divider"`) that is both broadcast and persisted. The body is ignored.
An `architect` session is refused with 400 `INVALID_CHAT_INPUT` before
anything is sent.

| Status | Code                  | Meaning                                                                     |
| ------ | --------------------- | --------------------------------------------------------------------------- |
| 202    | -                     | Cleared; body `{"ok": true}`                                                |
| 404    | `CHAT_NOT_FOUND`      | Unknown session id                                                          |
| 409    | `WORKER_NOT_RUNNING`  | Session is not `active` or `warm-idle`                                      |
| 502    | `BACKEND_UNAVAILABLE` | `/clear` send failed (`details: clear_failed`); transcript untouched, retry |
| 500    | `INTERNAL_ERROR`      | Worker cleared but the transcript mark/divider failed                       |

### POST /api/chats/{id}/messages

Sends a user message. The content checks run before the ownership check. The
message goes to the session's backend first (the architect backend for an
`architect` session); only on success is the row appended
with a server-assigned `seq` and broadcast as a `user` event. A `cold`
session is opened automatically (so 429 `TOO_MANY_CHATS` is possible);
`warm-idle` is promoted to `active`.

```json
{ "content": "Show me the diff between v1 and v2 of the auth middleware." }
```

On an `architect` session the body may also carry a question round's answers
in `round`; `content` is then the readable summary, and CM forwards both to the
architect unchanged and stores the row with `kind` `"round_reply"`. The panel
keeps that row out of the transcript when its round is loaded and shows it as
a plain message otherwise:

```json
{
  "content": "Sent 3 of 4 answers; the rest later.\nQ1 Deploy tooling: Helm\nQ2 Logging: Loki only\nTurn into a question: One cluster per environment.",
  "round": {
    "prompt_id": "round:1",
    "answers": [{ "number": 1, "option": 2 }, { "number": 2, "text": "Loki only" }],
    "decisions": [{ "id": "A1", "accept": false }],
    "final": false
  }
}
```

A message typed in an open round's chat box carries that round's prompt id in
`round_chat` instead. CM forwards it to the architect as a plain message
without `round` and stores the row with `kind` `"round_chat"`, so the panel
shows it in the waiting round's thread rather than the transcript (as an
ordinary message when no round waits any more):

```json
{ "content": "Why not Helm?", "round_chat": "round:1" }
```

A reply to the mockup waiting for the person carries `mockup`: `prompt_id`
from the view's open prompt, `revision`, `action` (`use`, `skip` or `chat`) and
`settings`, mapping suggestion ids to values (never on `skip`). `content` is the
typed message on `chat` and a readable summary otherwise. CM forwards the reply
unchanged and stores an ordinary user row:

```json
{
  "content": "Use this design (rev 2)",
  "mockup": {
    "prompt_id": "mockup:1",
    "revision": 2,
    "action": "use",
    "settings": { "layout": "cards", "group": "on" }
  }
}
```

`"handoff_need": true` posts the need handed over to a blueprint started from
a hand-off (an `architect` session with `origin_chat`) as `content`. CM stores
the row with `kind` `"handoff_need"` and sends it at most once per blueprint: a
repeat, such as a retry or a second tab, sends nothing and returns 202 with an
empty `message_id`. `handoff_need` is exclusive with `round`, `round_chat` and
`mockup`:

```json
{ "content": "## Need\nPer-card time budgets ...", "handoff_need": true }
```

**Response:** 202 with `{ "ok": true, "message_id": "<26-char id>" }`, or an
empty `message_id` when the blueprint already holds its handed-over need.
400 `BAD_REQUEST` for empty or whitespace `content`, a `handoff_need` beside
`round`, `round_chat` or `mockup`, a `round_chat` beside a
`round` or not of the form `round:<n>` (n from 1, no leading zero), or a
`round` without `prompt_id`, with an answer `number` below 1, a negative
`option`, an `option` of 0 without `text`, a `text` above 32 KiB or a decision
without `id`; a `mockup` beside `round` or `round_chat`, without `prompt_id`,
with a `revision` below 1, an unknown `action`, `settings` on `skip`, more than
12 settings, or a setting id (`^[a-z][a-z0-9_]{0,31}$`) or value
(`^[a-z0-9_-]{1,32}$`) outside those forms; 400 `INVALID_CHAT_INPUT` for a
`round`, `round_chat` or `mockup` on a chat session, or a `handoff_need` on a
session that is not a blueprint started from a hand-off. The empty-content and
shape checks run before the ownership check, the size check after it: 413
`CONTENT_TOO_LARGE` above 8192 bytes on a chat session and above 65536 bytes on
an architect session. Rows are stored whole.

### POST /api/chats/{id}/cap

Changes a blueprint (`architect`) session's cost cap. CM sends the architect
the session command `cap <usd>` (or `cap off`) through the same path as a
message, so a `cold` session is opened first. Only when the send succeeds does CM record the new `cost_cap_usd`
on the session row; a failed send leaves the row unchanged. The row is CM's own
record of the cap: the architect takes the cap from its start request only when
the blueprint is created.

```json
{ "cost_cap_usd": 4.5 }
```

`cost_cap_usd` is required; `0` removes the cap, and the ceiling is 1,000,000.
The amount is rounded to cents, and the command carries it without trailing zeros (`cap 4`, `cap 4.5`,
`cap 4.25`). The row is stored with `kind` `"command"`, which the panel never
renders, and never titles an untitled session.

CM does not compare the cap with the spend. The architect refuses a cap at or
below its spend with a system line, and the change then does not take effect
there. Raising the cap continues a stage that stopped on the blueprint's cap; a
stop on the architect's own per-run limit still needs `continue`.

Response 200 is the updated session object.

| Status | Code                    | When                                                  |
| ------ | ----------------------- | ----------------------------------------------------- |
| 400    | `BAD_REQUEST`           | `cost_cap_usd` absent                                 |
| 400    | `INVALID_CHAT_INPUT`    | Negative, above 1,000,000, positive but rounds to `0.00`, or not an `architect` session |
| 404    | `CHAT_NOT_FOUND`        | Unknown or foreign session id                         |
| 409    | `CHAT_KIND_UNAVAILABLE` | No backend configured for the kind                    |
| 500    | `INTERNAL_ERROR`        | The architect was unreachable or refused the send; the row is unchanged |

### POST /api/chats/{id}/mode

Switches a blueprint (`architect`) session's mode. CM sends the architect the
session command `mode <m>` through the same path as a message, so a `cold`
session is opened first. Only when the send succeeds does CM record the new
`mode` on the session row; a failed send leaves the row unchanged. Every later
start carries the row's mode, so a reopen never reverts a switch.

```json
{ "mode": "auto" }
```

`mode` is required and is one of `default`, `auto`, `auto+emit` or `yolo`. The
row is stored with `kind` `"command"`, which the panel never renders, and never
titles an untitled session.

CM does not compare the mode with the current one or check the blueprint's
state. The architect refuses a switch once emission has started or the pipeline
ended, with a transcript line, and the row then still records the refused mode.

Response 200 is the updated session object.

| Status | Code                    | When                                                  |
| ------ | ----------------------- | ----------------------------------------------------- |
| 400    | `BAD_REQUEST`           | `mode` absent                                         |
| 400    | `INVALID_CHAT_INPUT`    | Not one of the four modes, or not an `architect` session |
| 404    | `CHAT_NOT_FOUND`        | Unknown or foreign session id                         |
| 409    | `CHAT_KIND_UNAVAILABLE` | No backend configured for the kind                    |
| 500    | `INTERNAL_ERROR`        | The architect was unreachable or refused the send; the row is unchanged |

### GET /api/chats/{id}/messages

Transcript pages over the persisted rows, always in ascending `seq` order.
Three keyset modes, mutually exclusive by presence (more than one is 400):

| Param        | Default | Max  | Effect                                                |
| ------------ | ------- | ---- | ----------------------------------------------------- |
| `since_seq`  | `0`     | -    | Forward: rows with `seq > N`                          |
| `tail=1`     | -       | -    | Newest `limit` rows - the lazy-history bootstrap page |
| `before_seq` | -       | -    | Backward: newest `limit` rows with `seq < N`          |
| `limit`      | `200`   | 1000 | Above the max clamps; `<= 0` or non-numeric is 400    |

`tail=1` exists because JavaScript cannot represent `before_seq=2^63-1`.
Seqs run `1..N` with no holes, so history remains below the loaded window
exactly while the oldest loaded seq is `> 1`.

```json
{
  "messages": [
    { "id": 1, "session_id": "01J...", "seq": 1, "role": "user", "content": "hi", "created_at": "2026-05-14T12:00:00Z" },
    { "id": 2, "session_id": "01J...", "seq": 2, "role": "assistant_text", "content": "hello", "created_at": "2026-05-14T12:00:01Z" }
  ]
}
```

`role` is `user`, `assistant_text`, `assistant_thinking`, `tool_call`,
`tool_result`, `stderr`, or `system`. `kind` (`"divider"` for the Clear Context
row, `"prompt"` for an architect question or gate, `"marker"` for an architect
stage divider, sheet reference or reviewer verdict on one version,
`"round_chat"` for a user message about an open question round, `"round_reply"`
for a user message that answers a round, `"command"` for a session command such
as `cap 4`, which the panel never renders) and `rehydration_phase` appear only
when set. `content` is the raw text, except on a `prompt` row, where it is the
JSON envelope `{"text": "<message>", "prompt": {"id": "...", "kind": "question",
"text": "...", "free_text": true, "actions": [{"label": "...", "reply": "...",
"feedback": true, "recommended": true, "ask": "..."}]}}` (`kind`, `text`,
`recommended` and `ask` are optional), and on a `marker` row, where it is
`{"text": "<fallback line>", "marker": {"kind": "artifact", "stage":
"solution_design", "persona": "System designer", "version": 2, "note": "..."}}`
(`kind` is `stage`, `artifact` or `review`; `slice`, `persona`, `version` and
`note` are optional). A prompt whose actions alone, or a marker whose kind,
stage and persona alone, overflow the 32 KiB row cap is stored as a plain
message with no `kind`. Empty transcripts return `{"messages": []}`; unknown
session is 404.

The browser fetches the newest page with `tail=1`, subscribes to
`/stream?since_seq=<last>` so the seam is gapless, and pages older history
with `before_seq=<oldest loaded>`, deduplicating on `seq`.

### GET /api/chats/{id}/stream

SSE stream of new transcript entries for one session. `?since_seq=N` replays
entries with `seq > N` from the server-side 128-entry ring buffer, followed
by the cached blueprint frames for an architect session, before tailing (an
unparseable value is treated as `0`). The ring is emptied when the session
goes cold; for `N > 0`, stored rows after `N` that the ring does not hold
(at most 128) are replayed first. The handler flushes `:
connected\n\n` on subscribe and `: keepalive\n\n` every 15 seconds. 404
`CHAT_NOT_FOUND` for an unknown session; 429 `TOO_MANY_CHATS` once 32
subscribers are attached to one session. Slow subscribers silently drop
events.

Three event kinds share the wire:

- **Transcript event** - unnamed, so `EventSource.onmessage` fires:

  ```json
  { "seq": 7, "role": "assistant_text", "content": "...", "kind": "divider", "rehydration_phase": true }
  ```

  `kind` and `rehydration_phase` are omitted when unset.

- **Blueprint frame** - architect sessions only. Unnamed, on the transcript
  wire, with `kind: "blueprint"`, `seq: 0` and `content` set to one frame of
  the architect's live stream (`protocol.LiveFrame` JSON: `snapshot`,
  `artifact_stored` or `draft`), unchanged:

  ```json
  { "seq": 0, "role": "", "content": "{\"type\":\"draft\",\"draft\":{...}}", "kind": "blueprint" }
  ```

  Frames are never persisted and never enter the ring buffer. A new
  subscriber first receives the latest snapshot frame and the draft frames
  since it (up to 256 KiB of drafts; past that, the snapshot alone), then
  live frames. A slow subscriber may miss frames and resumes at the next
  snapshot. Route on `kind` before deduplicating on `seq`.

- **`session_updated`** - `event: session_updated`, never replayed from the
  ring buffer. The payload is a partial session to merge into the local view:

  | Field                                                                                                    | Description                                                   |
  | -------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------- |
  | `context_tokens`, `context_tokens_updated_at`                                                            | Updated context-window count; both absent when the event does not move it, as on a closing subscription frame or a usage frame with no tokens |
  | `model`                                                                                                  | Set on a usage event with tokens, never on a closing subscription frame |
  | `rehydration_active`                                                                                     | `false` once `chat_rehydration_complete` is called            |
  | `status`                                                                                                 | Present only when the lifecycle state changed; never `ending` |
  | `prompt_tokens`, `completion_tokens`, `cache_read_tokens`, `cache_creation_tokens`, `estimated_cost_usd`, `subscription_cost_usd` | New cumulative totals; omitted when zero |
  | `has_unpriced`                                                                                           | The session's `has_unpriced` after the usage frame; omitted when false |
  | `assistant_working`, `assistant_working_since`                                                           | Presence derived from `status` log frames                     |
  | `usage_limit`                                                                                            | `{window?, resets_at?}`: a Claude Code subscription usage limit stopped the turn; `resets_at` is absent when the vendor reported none |

  Status transitions that emit `status`: `cold → active` on `/open` or the
  first message; `warm-idle → active` when a browser subscriber attaches or
  `/open` is called; `active → warm-idle` 30 s after the last subscriber
  leaves; `active/warm-idle → cold` on `/end` or the idle reaper
  (`chat.idle_ttl`; blueprints are exempt from the reaper). Clients should
  refetch `GET /api/chats` on a `status` change.

### GET /api/chats/{id}/blueprint

The blueprint view of an `architect` session: stage pipeline, current run,
open prompt, cost and artifact index. CM reads it from the architect's signed
`GET /blueprints/{id}` (the blueprint id is the session id) and relays the
body unchanged as `application/json`; the architect owns the shape
(`protocol.BlueprintView`). The session's status does not matter, so an ended
blueprint stays readable while the architect holds it. Once the whole body is
relayed, CM records its `cost.spent_usd` on the session (`spent_usd`); a view
without one leaves the session as it was.

### GET /api/chats/{id}/blueprint/artifacts/{stage}/{version}

One artifact version (`protocol.BlueprintArtifact`: body, data, check
problems), read from the architect's
`GET /blueprints/{id}/artifacts/{stage}/{version}` the same way. `stage` is a
stage id of letters, digits, `_` and `-`, at most 64 characters (for example
`solution_design`, `signoff` or `emission`); `version` is a positive integer.
An optional `slice` query parameter names the piece of a blueprint cut into
slices whose version to read: `SL` and a number from 1 to 999 without a
leading zero (`?slice=SL2`). CM forwards it in the signed request, and
forwards none when it is absent, which reads the whole-blueprint artifact.

These two routes answer:

| Status | Code                    | Meaning                                                                                                                                       |
| ------ | ----------------------- | --------------------------------------------------------------------------------------------------------------------------------------------- |
| 200    | -                       | The architect's body                                                                                                                          |
| 400    | `BAD_REQUEST`           | Malformed `stage`, `version` or `slice`, more than one `slice`, or an undecodable query on an artifact read; nothing is sent to the architect |
| 404    | `CHAT_NOT_FOUND`        | Unknown session, or another user's session in `multi` mode                                                                                    |
| 404    | `BLUEPRINT_NOT_FOUND`   | Not an `architect` session, or the architect answered 404 (an architect without these routes, an unknown blueprint or artifact)               |
| 409    | `CHAT_KIND_UNAVAILABLE` | No architect backend is configured                                                                                                            |
| 502    | `BACKEND_UNAVAILABLE`   | The architect is unreachable, did not answer a view or artifact read within 30 seconds, or answered with another error                        |

## Image Endpoints

Backs the paste / drag-drop upload flow in the card editor and the inline
image attachments on the MCP `get_card` / `get_task_context` tools. IDs are
the first 16 hex chars of `sha256(processed_bytes)`, so identical uploads
dedup and URLs are stable. An upload that names a project in a shared boards
repo is stored as `<project>/images/<id>.<ext>` in that repo, committed and
pushed like a card; every other upload (no `project`, an unknown project, a
private repo) goes to SQLite (`images.db`, configurable via `images.db_path`
/ `CONTEXTMATRIX_IMAGES_DB_PATH`). Reads consult the repos first and the
database second.

### POST /api/images

Multipart form upload: `file` (required) and `project` (optional; the web
client always sends it). The route's body cap is 11 MB (10 MB image plus
multipart headroom) instead of the global 5 MB.

Processing:

- Accepts `image/png`, `image/jpeg`, `image/gif` (single-frame), `image/webp`.
- Multi-frame GIF: 415 `IMAGE_ANIMATED` (detected by a pre-decode header
  walk). Animated WebP: 415 `IMAGE_UNSUPPORTED`, because the `x/image/webp`
  decoder is still-only. Anything else: 415 `IMAGE_UNSUPPORTED`.
- Over 10 MB: 413 `CONTENT_TOO_LARGE`.
- Resizes to fit within 1024x768 (CatmullRom), re-encodes in the same format
  (PNG, or JPEG q85); GIF and WebP become PNG. The re-encode strips EXIF.

```bash
curl -X POST http://localhost:8080/api/images \
  -H 'X-Requested-With: contextmatrix' \
  -H 'X-Agent-ID: human:alice' \
  -F 'file=@screenshot.png' \
  -F 'project=alpha'
```

Response 201:

```json
{ "id": "aabbccddeeff0011", "url": "/api/images/aabbccddeeff0011" }
```

Error codes: `CONTENT_TOO_LARGE` (413), `IMAGE_UNSUPPORTED` /
`IMAGE_ANIMATED` (415), `IMAGE_MISSING_FILE` / `IMAGE_INVALID_PAYLOAD` (400).

### GET /api/images/{id}

Serves the stored blob with its `Content-Type`, `Content-Length`, and
`Cache-Control: public, max-age=31536000, immutable`. 404 `IMAGE_NOT_FOUND`
for an unknown or malformed id.

## MCP Endpoints

The MCP server is mounted at `/mcp` for `POST`, `GET`, and `DELETE` per the
Streamable HTTP transport, on the same middleware chain as every REST route.
The tool catalogue, connection instructions, and workflow entry points are in
[mcp.md](mcp.md); this section covers only the wire-level rules.

- **Auth:** when `mcp_api_key` is set, every request needs `Authorization:
  Bearer <key>`; any failure is 401 with `WWW-Authenticate: Bearer
  realm="contextmatrix"` and the constant body `{"error":"unauthorized"}`.
  With no key the endpoint is unauthenticated. `/mcp` is exempt from the
  CSRF guard and the session guard.
- **`X-CM-Chat-Session`:** chat containers forward their session id in this
  header; it must match `^[A-Z2-7]{26}$` or the request is 400. The value
  gates session-scoped tools (`chat_rehydration_complete`) and selects the
  chat `hand_off_to_architect` posts into; that tool is refused without it.
  Absent for card-mode workers and humans.
- **Identity:** every tool takes an `agent_id` argument; there is no session
  concept.

### Card payload shapes: full vs summary

Only `get_card` and `get_task_context` (primary card and parent) return the
full card. Every other card-bearing tool returns a **card summary** - the
same JSON as the [Card object](#card-object) minus `body`, `activity_log`,
`usage_breakdown`, and `subtask_usage`, the unbounded fields. Mutation results are
re-read by the calling agent on every subsequent model call, so echoing
those fields would multiply context cost for no information gain.

| Shape                                              | Tools                                                                                                                                                                                                                                                                         |
| -------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Full card                                          | `get_card`; `get_task_context` (primary card and parent)                                                                                                                                                                                                                      |
| Card summary                                       | `create_card`, `update_card`, `transition_card`, `claim_card`, `release_card`, `add_log`, `complete_task`, `report_usage`, `report_push`, `report_parked`, `promote_to_autonomous`, `increment_review_attempts`, `list_cards`, `get_ready_tasks`, `run_card`, `get_task_context` siblings |
| Minimal ack (`card_id`, `state`, `last_heartbeat`) | `heartbeat`                                                                                                                                                                                                                                                                   |

`token_usage` (the cumulative total) is in summaries, so budget sync never
needs the per-bucket breakdown. Siblings are summaries because they exist
for overlap awareness (title, state, labels, `depends_on`); subtask detail
flows through per-card `get_card` fetches. A structural consequence:
unvetted external card bodies cannot leak through any mutation or list
result, and those results carry a placeholder title for non-human callers and no
`context` or source `external_url`.
Body redaction for non-human callers applies to the surfaces that carry
bodies: `get_card`, `get_task_context`, and the skill-injection path
(redaction runs before section filtering).

#### `update_card` autonomous flag

`update_card` accepts an optional `autonomous` boolean. Any MCP-connected
agent can set it - the intended path for a harness planning multiple tasks
to mark which are suitable for autonomous execution. Omitting the field
leaves the stored value unchanged; setting it only writes the flag and never
triggers a running worker (use `promote_to_autonomous`). The REST surfaces
keep `autonomous` human-only. See [data-model.md](data-model.md) §
`autonomous`.

#### `update_card` depends_on

`update_card` accepts an optional `depends_on` array that replaces the full
list; omitted leaves it unchanged, `[]` clears. `PATCH
/api/projects/{project}/cards/{id}` has identical semantics. Both reject an
unknown ID, a cross-project ID, a self-reference, or a cycle with
`DEPENDENCIES_NOT_MET`.

#### `update_card` section upsert

`update_card` accepts an `upsert_section_heading` + `upsert_section_content`
pair (both or neither) to replace or append a single `## <heading>` section
without resending the body. Mutually exclusive with `body` in the same call.
Replace-or-append is keyed on an exact, flush-left heading match. A repeat
call with the same content leaves the body unchanged but still advances
`updated` and records a commit. The resulting body is capped at 512 KB.
MCP-only; no REST equivalent. Full semantics: [data-model.md](data-model.md)
§ Section upsert.

#### Skill-injection body filtering

`get_skill`, `start_review`, and `start_workflow` inject card context into
the skill content they return. The late-run surfaces filter the injected
body to the sections the skill consumes; the pre-heading intro is always
kept, and a bracketed note names any omitted sections with a pointer to
`get_card`:

| Skill surface                                                                                                   | Injected body                                                          |
| --------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------- |
| `review-task` (`start_review`, `get_skill`)                                                                     | intro + `## Plan` + `## Review Findings` (all rounds) + `## Decisions` |
| `document-task` (`get_skill`)                                                                                   | intro + `## Plan` + `## Decisions`                                     |
| `execute-task` parent card                                                                                      | intro + `## Plan`                                                      |
| `create-plan`, `plan-draft`, `brainstorming`, `systematic-debugging`, `run-autonomous`, `execute-task` own card | full body                                                              |

Heading matching is case-insensitive and tolerates a round suffix
(`## Review Findings (Round 2)` matches). When none of a filter's sections
exist in a body, the full body passes through unchanged - the failure
direction is over-injection, never omission.

#### `get_card` payload opt-ins

Two independent opt-ins, composable with each other and with
`include_images`:

- `include_activity_log: false` drops `activity_log` (default `true`).
- `sections: ["Plan", ...]` returns only the named `## <heading>` sections;
  the pseudo-entry `"intro"` includes the pre-heading text. Matching uses the
  same rule as the skill-injection filter, but the fallback is reversed: a
  request that matches nothing returns `body: ""`, not the full body. The
  image scan runs against the filtered body.

### `get_card` / `get_task_context` - inline image attachments

Both tools scan the primary card body for `![](/api/images/<16-hex>)`
references (relative or absolute against this server) and attach the bytes
as MCP `ImageContent` blocks alongside the JSON `TextContent` block.

- Capped at 10 images and about 20 MiB of raw bytes per call, in body order;
  later references are kept in the body but not inlined, and truncation is
  logged with the tool name and card id.
- Unknown IDs are silently skipped.
- `include_images: false` opts out.
- `get_task_context` scans the primary card only; siblings stay text-only.

### `chat_rehydration_complete`

Marks the active chat session's rehydration phase complete and emits the
final summary message. Called by a chat-mode worker after ingesting the
rehydration prompt.

- `session_id` (string, required)
- `summary` (string, required) - surfaced to the UI as an assistant message

The caller's `X-CM-Chat-Session` header must equal `session_id`, otherwise
the call is rejected. A caller with no header (card-mode or out-of-band) is
allowed, but `session_id` must still resolve to an active chat session.

## Jira

### GET /api/jira/status

Whether Jira is configured and whether its credentials work right now. It always
answers 200. Needs a session in multi mode.

```json
{
  "configured": true,
  "authenticated": true,
  "account": "Ada Lovelace",
  "auth_mode": "basic",
  "writeback_enabled": false,
  "writeback_paused": false,
  "site_url": "https://acme.atlassian.net"
}
```

When `jira.site_url` is unset the body is `{"configured": false}`.

| Field               | Type   | Description                                                                    |
| ------------------- | ------ | ------------------------------------------------------------------------------ |
| `configured`        | bool   | `jira.site_url` is set                                                         |
| `authenticated`     | bool   | The credentials passed a `GET /rest/api/3/myself` probe                        |
| `account`           | string | Display name the credentials act as; absent when unauthenticated               |
| `auth_mode`         | string | `basic` or `bearer`                                                            |
| `writeback_enabled` | bool   | `jira.writeback.enabled`                                                       |
| `writeback_paused`  | bool   | Writeback is paused because Jira rejected the credentials; false when writeback is off |
| `site_url`          | string | `jira.site_url`                                                                |
| `auth_error`        | string | Only when unauthenticated: `unauthorized`, `captcha_required` or `unreachable` (any other failure; the server log has the cause) |

The epic and import routes need a session in multi mode. When Jira is not
configured or playbooks are disabled they answer `404 JIRA_NOT_CONFIGURED`.
`{key}` is an issue key, upper-cased when given in lowercase; the web parses
pasted URLs into keys. The Jira calls a preview or an import makes before
answering are bounded at 20 seconds, so a 429 that would outlast that answers
`503 JIRA_RATE_LIMITED`.

### GET /api/jira/epics/{key}/preview

```json
{
  "epic": {
    "key": "PROJ-1",
    "summary": "Checkout revamp",
    "url": "https://acme.atlassian.net/browse/PROJ-1",
    "description": "markdown"
  },
  "children": [
    {
      "key": "PROJ-2",
      "id": "10102",
      "summary": "Cart API",
      "url": "https://acme.atlassian.net/browse/PROJ-2",
      "issue_type": "Story",
      "status": "To Do",
      "status_category": "new",
      "jira_project": "PROJ",
      "components": ["Backend"],
      "default_project": "api",
      "imported": { "project": "api", "card": "API-012", "in_playbook": true }
    }
  ],
  "playbook": {
    "id": "proj-1-checkout-revamp",
    "title": "PROJ-1 Checkout revamp",
    "boards_repo": "team",
    "run_active": true
  }
}
```

`imported` is present when a card was already imported for the issue (matched on
`custom.jira_issue_id`, then `source.external_id`); `in_playbook` says whether
that card is in the epic's playbook. `default_project` comes from
`jira.project_map`; sub-tasks inherit their parent's. `playbook` is the playbook
an import would extend, absent until the first import creates it.
`run_active` is present and `true` while that playbook has a `running` or
`waiting` run; an import then answers `409 JIRA_PLAYBOOK_RUNNING`.
`active_import` is present while an import of the epic runs on this instance:
`{"id": "ji-...", "keys": ["PROJ-2"]}`, its id and the issue keys it covers, so a
reopened dialog follows it through `GET /api/jira/imports/{id}` instead of
starting another. With several queued, it is the oldest.

### POST /api/jira/epics/{key}/import

Human-only. The server validates the body and re-reads the epic's issues from
Jira, then answers **202** `{"import_id": "ji-..."}` and imports in the
background, bounded at 10 minutes from when it holds the epic. The body carries
only keys, target projects and options. Imports of the same epic run one at a
time. Every error below is returned before anything is written.

```json
{
  "selections": [{ "key": "PROJ-2", "project": "api" }],
  "vetted": false,
  "include_epic_context": true,
  "playbook": {
    "title": "PROJ-1 Checkout revamp",
    "description": "Checkout revamp",
    "boards_repo": "team"
  }
}
```

`playbook` is used only when no playbook for the epic exists yet.

Progress arrives over `GET /api/events` as two global event types:

| Event                  | `data`                                                              |
| ---------------------- | ------------------------------------------------------------------- |
| `jira_import.progress` | `{import_id, key, status, project, card_id, reason}`, one per issue |
| `jira_import.done`     | `{import_id, status, playbook_id, results, error}`                  |

A result's `status` is `created`, `skipped` (already imported) or `failed` with
a `reason`. Re-running is safe: a server shutdown stops an import between two
issues, and the next run skips what exists.

| Status | Code                      | When                                                                     |
| ------ | ------------------------- | ------------------------------------------------------------------------ |
| 400    | `BAD_REQUEST`             | Malformed key or body, no selections, or more than 200                   |
| 403    | `HUMAN_ONLY_FIELD`        | Import called with an agent identity                                     |
| 404    | `JIRA_NOT_CONFIGURED`     | No `jira` block, or playbooks disabled                                   |
| 404    | `JIRA_ISSUE_NOT_FOUND`    | Issue not found or no permission                                         |
| 409    | `JIRA_PLAYBOOK_RUNNING`   | The epic's playbook has a `running` or `waiting` run; stop it or wait    |
| 422    | `JIRA_NOT_EPIC`           | The issue is not epic-level                                              |
| 502    | `JIRA_AUTH_FAILED`        | Jira rejected the token (`details` names a login CAPTCHA)                |
| 502    | `JIRA_REQUEST_REJECTED`   | Jira refused the request with another 4xx; `details` has its message     |
| 502    | `JIRA_UNAVAILABLE`        | Jira failed or timed out                                                 |
| 503    | `JIRA_RATE_LIMITED`       | Jira's 429 outlasted the wait; nothing was written                       |
| 503    | `JIRA_IMPORT_UNAVAILABLE` | The server is shutting down and takes no new imports                     |

The same codes apply to the preview, except `403`, `409` and
`503 JIRA_IMPORT_UNAVAILABLE`.

### GET /api/jira/imports/{id}

The import's current state, for a dialog that reconnects, or that reopens and
finds the import through the preview's `active_import`. The registry is in
memory on the instance that ran the import and keeps a finished import for an
hour; after that, or after a restart, it answers `404 JIRA_IMPORT_NOT_FOUND`.

```json
{
  "id": "ji-3f9a1c2b7d4e5f60",
  "epic": "PROJ-1",
  "status": "done",
  "playbook_id": "proj-1-checkout-revamp",
  "total": 2,
  "results": [
    {
      "key": "PROJ-2",
      "status": "created",
      "project": "api",
      "card": "API-012"
    }
  ],
  "started_at": "2026-10-12T09:00:00Z",
  "finished_at": "2026-10-12T09:00:04Z"
}
```

`status` is `running`, `done` or `failed`. `failed` means the playbook could not
be resolved or the import was stopped (shutdown, the 10-minute bound) before its
last selection, with a safe `error` phrase and the results so far; selections
not reached have no result. A stop during the last selection ends `done`, with
that row `failed`.
