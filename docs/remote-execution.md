# Remote Execution

Remote execution lets a human start a worker from the ContextMatrix web UI.
Two backends carry that work over the same signed-webhook protocol
(`contextmatrix-protocol`, pinned in `go.mod`):

| Backend               | Role         | What it runs                                                                                                  |
| --------------------- | ------------ | ------------------------------------------------------------------------------------------------------------- |
| `contextmatrix-agent` | task backend | One disposable container per card run. The in-container harness claims the card over MCP and works the repo. |
| `contextmatrix-chat`  | chat backend | One long-lived container per chat session, answering over MCP.                                                |

ContextMatrix is the coordination layer: it stores cards, mints credentials,
and drives the backends over webhooks. It never clones, builds, or touches
project code repositories; the worker container does, with the repo URL and
credentials CM hands it.

This document is the CM-side contract: the webhook surface, the security
model, the worker lifecycle, and the CM configuration that wires a backend
in. Backend runtime knobs (image, resource limits, ports, drain timeouts)
live in each backend's own repository and `serve.yaml.example`. For the
user-facing view (Run buttons, status badges, guardrails) see
[running cards](running-cards.md); for the REST routes the UI calls see the
[API reference](api-reference.md#worker--backend-endpoints).

## Architecture Overview

```mermaid
flowchart LR
    ui["Web UI<br/>Run / Stop / Chat / Promote"]
    cm["contextmatrix<br/>REST + MCP + SSE"]
    agent["contextmatrix-agent<br/>task backend"]
    chat["contextmatrix-chat<br/>chat backend"]

    ui -->|REST| cm
    cm -->|"HMAC webhooks<br/>/trigger /kill /stop-all<br/>/message /promote /end-session"| agent
    cm -->|"signed GET<br/>/containers /images /health /logs"| agent
    cm -->|"HMAC webhooks<br/>/chat/start /chat/end /message"| chat
    cm -->|"signed GET<br/>/images /health /logs"| chat
    agent -->|"HMAC callbacks<br/>/api/agent/status<br/>/api/agent/git-credentials<br/>/api/agent/task-skills-source<br/>/api/v1/cards/.../autonomous"| cm
    chat -->|"HMAC callback<br/>/api/chat/task-skills-source<br/>bearer /api/worker/git-credentials"| cm
    agent -->|"MCP (Bearer)<br/>claim, complete_task,<br/>report_usage, add_log"| cm
    chat -->|"MCP (Bearer)"| cm
    cm -->|"SSE<br/>/api/worker/logs, /api/events"| ui
```

**Message paths**

| Path                     | Flow                                                                                                                                                                                         |
| ------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Run Auto / Run HITL      | `POST .../run` sends `/trigger` to the task backend.                                                                                                                                          |
| Stop / Stop All          | `POST .../stop` and `POST .../stop-all` send `/kill` and `/stop-all`.                                                                                                                       |
| Live logs                | CM subscribes to the backend's `GET /logs` SSE stream, buffers it, and re-serves the browser as `GET /api/worker/logs`. The web UI opens that stream only while the log console is open.    |
| Chat input               | The UI POSTs to CM; CM mints a `message_id` and forwards `{card_id, project, message_id, content}` (card HITL) or `{session_id, message_id, content}` (chat) to the backend's `/message`.    |
| Promote to autonomous    | CM flips the card's `autonomous` flag first, then sends `/promote`. The backend re-reads the flag through `GET /api/v1/cards/{project}/{id}/autonomous` before acting (fail closed).          |
| Progress and usage       | Never through the webhook seams. The in-container worker reports over MCP (`complete_task`, `report_usage`, `add_log`, `report_parked`).                                                     |

**CM-side seams.** `api.TaskBackend` (`internal/api/backend.go`) is what the
operator endpoints drive: trigger, kill, stop-all, message, promote, health,
list-images. `internal/backend.Client` is its sole implementation and also
carries `EndSession` and `ListContainers`, which only the end-session
subscriber and the reconcile sweep use. The chat lifecycle (`/chat/start`,
`/chat/end`, `/message`, plus the `/logs` bridge) is driven by
`internal/chat.backendClient`.

**Long MCP calls.** `await_subtasks` deliberately holds its POST open while an
orchestrator waits on subtasks. CM clears the response write deadline for that
tool (the server's 60s `WriteTimeout` is absolute) and caps the block at
`await_max` (default 8m). Every hop between a worker and CM (proxy, ingress,
tunnel) must tolerate a response that idles that long, or `await_max` must be
lowered below the shortest such timeout.

## Webhook Protocol

### Authentication: HMAC-SHA256 Signing

Every request in both directions is signed with the per-backend shared secret
(`backends.<name>.api_key` on the CM side). The secret never travels over the
wire. The canonical implementation is `hmac.go` in `contextmatrix-protocol`.

**Signed content**

```
<METHOD>\n<URI>\n<TIMESTAMP>.<BODY>
```

| Part        | Value                                                                                                                                                        |
| ----------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `METHOD`    | Uppercase HTTP method.                                                                                                                                       |
| `URI`       | Request-target form: path plus `?<raw-query>` when present, exactly what `r.URL.RequestURI()` returns on the receiver. A proxy that rewrites either breaks auth. |
| `TIMESTAMP` | Unix seconds, decimal string.                                                                                                                                |
| `BODY`      | JSON payload bytes; empty for GET.                                                                                                                           |

**Headers:** `X-Signature-256: sha256=<hex>` and `X-Webhook-Timestamp: <ts>`.
Request headers are not part of the signed content.

**Why method and URI are bound.** `/kill` and `/end-session` carry an
identical body, so a body-only signature could be replayed across endpoints.
Binding the query keeps two same-second requests to one path (`GET
/logs?project=A` vs `?project=B`) from colliding in the replay cache.
Every signed GET CM sends (`/containers`, `/images`, `/health`, `/logs`,
`/blueprints/{id}`) also carries a random `nonce` query parameter, so two reads
of one path in the same second sign differently; the backends ignore it.

**Verification.** The receiver recomputes the HMAC and compares in constant
time. Timestamps outside the asymmetric skew window are rejected: up to 5
minutes in the past (`DefaultMaxClockSkew`), 30 seconds in the future
(`DefaultMaxFutureSkew`). A replay cache rejects a `(timestamp, signature)`
pair it has already seen. On the CM side each callback path closes over its
own key and its own `SignatureCache` (`internal/backend/signature_cache.go`:
1024 entries, lazily pruned at twice the skew window), so the agent and chat
backends verify independently.

### CM → task backend webhooks

All POSTs carry `Content-Type: application/json` and go to
`backends.agent.url`. The task backend exposes:

| Method + path       | Purpose                                                                                                                                |
| ------------------- | -------------------------------------------------------------------------------------------------------------------------------------- |
| `POST /trigger`     | Start a card run.                                                                                                                      |
| `POST /run-kind`    | Start a Sentinel run kind: `check`, `investigate` or `analyse` for one card, `guidance_pr` for one project.                            |
| `POST /kill`        | Stop the container for one card, or with `kind` set, that card's run kind. Idempotent.                                                 |
| `POST /stop-all`    | Stop every container for a project; the agent also ends run kinds.                                                                     |
| `POST /message`     | Deliver a human message to a running HITL card.                                                                                        |
| `POST /promote`     | Switch a running HITL card to autonomous mode.                                                                                         |
| `POST /end-session` | Close a HITL container's stdin so the worker sees EOF.                                                                                 |
| `GET /containers`   | List the worker containers the backend manages.                                                                                        |
| `GET /images`       | List node-local worker images (filtered by the backend).                                                                               |
| `GET /logs`         | Subscribe to the live log SSE stream.                                                                                                  |
| `GET /health`       | Capacity snapshot (running containers, concurrency cap) and, from protocol v0.36.0, the build and the default worker image's revision. |
| `GET /readyz`       | Readiness probe; flips during drain.                                                                                                   |

#### POST {agent_url}/trigger

Sent when a human clicks Run Auto or Run HITL on a `todo` card, calls the
`run_card` MCP tool, or runs a playbook (web UI or `run_playbook`). CM builds the payload in `internal/api/backend_launch.go`
(`launch`, shared with the playbook runner):

```json
{
  "card_id": "ALPHA-042",
  "project": "alpha",
  "repo_url": "https://github.com/example-org/alpha-service.git",
  "mcp_api_key": "optional-bearer-token",
  "base_branch": "develop",
  "worker_image": "ghcr.io/example-org/cm-worker:2026-07-01",
  "interactive": false,
  "model": "deepseek/deepseek-v4-flash",
  "mob": {
    "participants": 3,
    "phases": ["plan", "review"],
    "rounds": 2,
    "budget_factor": 0.75,
    "execute_checkpoints": true,
    "checkpoint_min_tier": "simple",
    "checkpoint_rounds": 3,
    "guests": [{ "name": "laptop", "url": "http://192.168.1.50:8484", "token": "bearer-secret" }]
  },
  "task_skills": ["go-development", "documentation"],
  "selection": {
    "rows": { "coder": { "models": ["z-ai/glm-5.2", "moonshotai/kimi-k3"] } },
    "models": [
      { "slug": "deepseek/deepseek-v4-flash", "context_window": 1000000, "prompt_price_per_tok": 1.4e-7, "completion_price_per_tok": 2.8e-7 },
      { "slug": "moonshotai/kimi-k3", "context_window": 262144 },
      { "slug": "z-ai/glm-5.2", "context_window": 202752, "prompt_price_per_tok": 6e-7, "completion_price_per_tok": 2.2e-6 }
    ],
    "blacklist": ["vendor/incapable-model"]
  },
  "verify": { "command": "make test", "timeout_seconds": 600, "env": ["JAVA_HOME"] },
  "poc": true,
  "git_token": "ghs_...",
  "git_token_expires_at": "2026-07-05T13:00:00Z",
  "llm_endpoint": { "type": "openrouter", "base_url": "", "api_key": "sk-..." }
}
```

| Field                  | How CM fills it                                                                                                                                                                                                                                                                                                            |
| ---------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `mcp_api_key`          | CM's `mcp_api_key`; omitted when MCP auth is off.                                                                                                                                                                                                                                                                          |
| `base_branch`          | The card's `base_branch`; omitted when unset. The agent clones and opens PRs against it instead of the repository default.                                                                                                                                                                                                 |
| `create_base_branch`   | Playbook runs only. The worker creates `base_branch` on the remote when it is missing.                                                                                                                                                                                                                                     |
| `base_branch_from`     | Source of that branch: the playbook's `base_branch`, empty for the repo default.                                                                                                                                                                                                                                           |
| `worker_image`         | The project's `remote_execution.worker_image`; omitted when unset, and the backend uses its own `base_image`. This is the language-toolchain seam for card runs. See [Worker image split](#worker-image-split).                                                                                                             |
| `interactive`          | `true` for Run HITL. Forced `false` for autonomous cards server-side, whatever the client sent.                                                                                                                                                                                                                             |
| `model`                | The channel default. On `endpoint`, `backends.agent.default_model` as configured, empty when unset (the agent then resolves its own default). On `claude_code`, `claude_code.default_model` as configured, an alias or a Claude Code model ID. A role with no row and no card pin runs it; card pins are applied agent-side. |
| `mob`                  | Present only when `mob_participants >= 2`. See [Mob sessions](#mob-sessions) for the assembly rules.                                                                                                                                                                                                                       |
| `task_skills`          | `card.skills > project.default_skills > nil`. See [Task skills](#task-skills).                                                                                                                                                                                                                                             |
| `selection`            | `protocol.SelectionContext`, always present, for the run's channel only: `claude_code` when `llm_endpoint.type` is `claude_code`, else `endpoint`. `rows`: per role (`orchestrator`, `coder`, `reviewer`) the project's [model row](api-reference.md#get-apiprojectsprojectmodel-rows) on that channel, else the global row, else the role is left out; `{}` when no role has a row. Rows go as stored, with blacklisted or unserved entries in place; `effort` appears on a `claude_code` row that sets one. A stored row CM cannot read leaves its role out, as if it had no row, and so does a scope CM cannot read; each is logged at error level and the run proceeds. `models`: one entry per distinct model among the rows' entries, `model` and the card's three pins, sorted by slug, never the gateway's whole list. On `endpoint` they come from the gateway's tool-capable list with its context window and, where the gateway publishes one, its per-token price; a model the list does not hold is left out, a served blacklisted one is listed, and `models` is empty when the list cannot be loaded. On `claude_code` each alias, and each model with a Claude Code form, is listed under its alias or Claude Code ID (a pin `anthropic/claude-opus-5.5` as `claude-opus-5-5`), with the catalog's context window, else 1,000,000 tokens, and no price; any other model is left out. `blacklist`: on `endpoint` only, every `model_blacklist` slug as stored; a failed read sends none and is logged. The agent hands the block to its container as one environment string, `CMX_SELECTION=` and the JSON, which Linux caps at 131,072 bytes with its terminating NUL; CM refuses a run whose block would not fit: the run endpoint answers `422 VALIDATION_ERROR` (the size and the limit in `details`) before the card is queued, and a Sentinel run kind is not sent. |
| `verify`               | The card's `verify` merged over the project's field by field; omitted when nothing resolves, and the agent falls back to its own detection. The agent runs `command` via `bash -c` with `pipefail`, bounded by `timeout_seconds`, passing the named `env` variables through by name.                                       |
| `poc`                  | The project's `poc` flag, read at every launch; present only when `true`. See [POC projects](running-cards.md#poc-projects).                                                                                                                                                                                               |
| `git_token`            | Minted from the project's `github_credential` binding, or the instance `github.*` credential when unbound. A broken binding, or a token that cannot be minted for the project repo (the App is not installed on it, or `repo` is not an owner/repo remote), rejects the run with `409` before any webhook is sent, reverts `worker_status` to `failed`, and appends a `run-rejected` activity entry. The agent fails closed without a token.               |
| `git_token_expires_at` | RFC3339; absent for PAT-backed credentials, which need no refresh. App tokens live about an hour; see [GitHub token refresh](#github-token-refresh).                                                                                                                                                                       |
| `llm_endpoint`         | The LLM channel's endpoint for the agent. On `endpoint`, CM's `llm_endpoint` block (`type`, `base_url`, `api_key`), sent whenever `type` is set, even with an empty key, and omitted only when the whole block is unset; the agent then rejects the run (fail closed, no local fallback). In `claude_code` mode, `{"type": "claude_code", "oauth_token": "...", "effort": "..."}`, with `effort` omitted when `claude_code.effort` is empty. See [Claude Code subscription mode](#claude-code-subscription-mode). |

Standalone and parent cards carry a predicted `branch_name` at create; no
git ref is created merely by generating the field. The worker derives the
branch it actually pushes from the card id (`cm/<lowercase-card-id>`, or
`cm/<lowercase-card-id>-<KEY>` for a Jira-imported card, key uppercase); the
first `report_push` sets the stored `branch_name` to the worker-reported
value. The card's `create_pr` (default `true` at create) decides whether a
pull request is opened, whatever the launch mode.

**Correlation id.** Every trigger attempt carries an `X-Correlation-ID`
header: a fresh random 32-character hex id minted per attempt in
`internal/backend/client.go`, never shared between two triggers of one card
nor between retries of one trigger. The agent keys per-run state
(log-redaction sessions, container labels) by it, and a timed-out attempt may
already have started a run whose retry the agent admits as a second launch.
CM logs each id with the project and card, and the agent logs the id it
admits, so a board-side trigger matches the exact run it produced. The other
webhooks do not send the header.

#### Task skills

CM resolves `card.skills > project.default_skills > nil` into `task_skills`:

| Value           | Meaning                                    |
| --------------- | ------------------------------------------ |
| omitted (`nil`) | The backend mounts its full skill set.     |
| `[]`            | Explicit none: mount nothing.              |
| `[...]`         | Exactly this subset.                       |

The skill files never travel over the webhook. The backend fetches a
`{git_remote_url, ref, token?, token_expires_at?}` pointer from `GET
/api/agent/task-skills-source` (chat: `GET /api/chat/task-skills-source`) and
clones the repo itself, so CM stays the single source of truth. CM derives the
pointer from `task_skills.dir` (origin remote plus HEAD SHA when the dir is a
checkout) or the configured `task_skills.git_remote_url` fallback (no ref).
The token is an instance-scoped git credential minted best-effort: a mint
failure omits it. Each backend process clones once and caches the clone, so
restart the backend to pick up skill changes; the subset is mounted read-only
at `/run/cm-skills` in the worker container.

At startup, when `task_skills.dir` already holds a `.git` directory and
`task_skills.git_remote_url` is set, CM runs a fast-forward pull with a
60-second timeout before opening any listener. Success logs `task-skills
startup pull: ok`; failure logs `task-skills startup pull failed` as a
warning and does not block startup.

#### POST {agent_url}/kill

Sent by Stop, and by the end-session subscriber and reconcile sweep when a
card reaches a terminal state.

```json
{ "card_id": "ALPHA-042", "project": "alpha" }
```

Idempotent: the backend answers `200` whether it stopped a container or found
nothing to do, so CM's cleanup paths never distinguish "not found" from
"killed".

#### POST {agent_url}/run-kind

Dispatches a run kind: a sandboxed run for one card (`guidance_pr`: one
project, no card ID) that carries no MCP key and never writes the card. The
body is `protocol.RunKindPayload`. `202` means the agent accepted it and
launches asynchronously. CM's client maps `404` to
`ErrRunKindsUnavailable` (the agent has no run kinds), a `400` with code
`invalid_field` and message `invalid kind` to `ErrRunKindUnknown` (the agent
does not know that kind), `429` and `503` to `ErrRunKindBusy`, and any other
`4xx` to `ErrRunKindRejected` wrapping the agent's detail. Unlike the other
webhooks, a run kind is sent once and never retried: after a timeout or a lost
answer the agent may have admitted it, and a second send would start a second
run. Any other `5xx` or transport failure is returned as a plain error, never
as a rejection. The agent keys a run kind on (project, card ID, kind), so it
coexists with the card's own run. Run kinds share the agent's `max_concurrent`
and count in `/health` `running_containers`.

#### GET {agent_url}/containers

Signed GET, empty body. Returns the worker containers the backend manages.
The reconcile sweep consumes it as the answer to "what is the backend running
right now", independent of CM's card-level `worker_status`.

```json
{
  "ok": true,
  "containers": [
    {
      "container_id": "778fe6561d75abc...",
      "card_id": "ALPHA-042",
      "project": "alpha",
      "state": "running",
      "started_at": "2026-07-01T10:30:00Z",
      "tracked": true
    }
  ]
}
```

The agent builds the list from its in-memory tracker, so `tracked` is always
`true` and `state` is always `running`; both fields stay on the wire for
compatibility. `started_at` (RFC3339) feeds the sweep's age cap; a missing or
malformed value is non-fatal and only disables that check. Chat containers
carry `session_id` instead of `card_id`; the sweep skips entries without a
`card_id`. A run-kind container carries `kind` (absent for a card run); the
lost-worker check ignores it, so it never hides a card whose worker is gone.

#### GET {agent_url}/images

Signed GET, empty body. Returns the worker images on the backend's node and
is the source for CM's `GET /api/backends/agent/images` proxy (see
[Backend worker images](#backend-worker-images-get-apibackendsbackendimages)).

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

`tags` carries only the repo tags that matched the backend's
`image_list_filters`; an image with no matching tag is omitted. `digests` is
informational and empty for locally built images. A Docker daemon failure
returns `502 upstream_failure` (see
[Backend response format](#backend-response-format)).

#### POST {agent_url}/stop-all

```json
{ "project": "alpha" }
```

Stops every container for the project. The response is a `StopAllResponse`
(`{ok, total, stopped, failed, results[]}`); any per-card failure flips `ok`
to `false` and the status to `207`.

#### POST {agent_url}/message

Sent when a human submits a message while a container runs in HITL mode. CM
mints the `message_id`.

```json
{
  "card_id": "ALPHA-042",
  "project": "alpha",
  "message_id": "5a7f3c1e-9d2b-4e1a-bd8c-6f9e2a3c4d5f",
  "content": "Please focus on the authentication module first."
}
```

The chat manager sends the chat form of the same payload on every user turn:

```json
{
  "session_id": "01K8ZQH7R3VYJE9XPK4MBWN5T2",
  "message_id": "5a7f3c1e-9d2b-4e1a-bd8c-6f9e2a3c4d5f",
  "content": "Show me the diff between v1 and v2."
}
```

Exactly one of `(card_id + project)` or `session_id` is set; the backend
dispatches on which is present. CM caps `content` at 8192 bytes for a card or chat
session before sending. The backend writes the content to the container's
stdin and echoes it as a `user` log frame so the browser console shows it.

#### POST {agent_url}/promote

Sent when a human clicks Switch to Autonomous on a running HITL card.

```json
{ "card_id": "ALPHA-042", "project": "alpha" }
```

CM has already flipped the card's `autonomous` flag before this webhook goes
out. The backend confirms it with a signed `GET
/api/v1/cards/{project}/{id}/autonomous` and fails closed on any error or on
`autonomous != true` (`502 upstream_failure`, stdin untouched). On success it
publishes a `system` log frame, writes a canned "continue autonomously"
message to stdin, and closes stdin so the worker finishes in-flight work and
exits instead of idling to its container timeout. If the webhook fails, CM
rolls the flag back (see [CM operator endpoints](#cm-operator-endpoints)).

#### POST {agent_url}/end-session

```json
{ "card_id": "ALPHA-042", "project": "alpha" }
```

Closes the container's stdin so an interactive worker sees EOF. CM sends it
from the end-session subscriber and the reconcile sweep, always followed by
an unconditional `/kill`; see [Terminal-state cleanup](#terminal-state-cleanup).
Backend answers `404` (nothing tracked), `409` (no stdin: autonomous
container) and `410` (stdin already closed) are expected and not logged as
warnings.

### Worker image split

`remote_execution.worker_image` and `remote_execution.chat_worker_image` are
a clean cut, not a shared field:

| Field               | Feeds                     | Empty means                                   |
| ------------------- | ------------------------- | --------------------------------------------- |
| `worker_image`      | `/trigger` only           | The task backend's own `base_image`.          |
| `chat_worker_image` | `/chat/start` only        | The chat backend's own `base_image`.          |

There is no fallback from one field to the other: the two image families bake
different entrypoints. Both share the same hygiene validation on `PUT
/api/projects/{project}` (`^[a-zA-Z0-9][a-zA-Z0-9._:/@-]*$`, at most 512
bytes) and the same pointer-merge semantics: an omitted field keeps the
stored value, an explicit empty string clears it. See the
[data model](data-model.md#remote_execution-optional-remoteexecutionconfig).

### CM → chat backend webhooks

The chat backend exposes `POST /chat/start`, `POST /chat/end`, `POST
/message`, and the signed GETs `/logs`, `/images`, `/health`, `/readyz`,
all under the same HMAC scheme with the chat entry's `api_key`. Chat
containers are long-lived (no per-task cleanup) and dispatch on the session
id. `GET /images` behaves as it does on the task backend, filtered by the
chat backend's own `image_list_filters`.

#### POST {chat_url}/chat/start

```json
{
  "session_id": "01K8ZQH7R3VYJE9XPK4MBWN5T2",
  "project": "contextmatrix",
  "repo_url": "https://github.com/mhersson/contextmatrix.git",
  "worker_image": "ghcr.io/example-org/contextmatrix-chat-worker:2026-07-01",
  "mcp_api_key": "<forwarded as CM_MCP_API_KEY>",
  "model": "anthropic/claude-sonnet-4",
  "resume": { "turns": [], "clipped": false, "original_seq": 0 },
  "llm_endpoint": { "type": "openrouter", "base_url": "", "api_key": "sk-..." },
  "git_credentials_token": "01K8ZQH7....<base64url mac>"
}
```

| Field                   | How CM fills it                                                                                                                                                                                                                                                                      |
| ----------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `project`, `repo_url`   | Optional; omitted for a cross-project chat.                                                                                                                                                                                                                                          |
| `worker_image`          | The project's `remote_execution.chat_worker_image`, never `worker_image`. Empty means the chat backend's `base_image`.                                                                                                                                                               |
| `mcp_api_key`           | Forwarded as `CM_MCP_API_KEY`; may be empty when CM's MCP listener has no auth.                                                                                                                                                                                                       |
| `model`                 | Always set: the session row's model, else `backends.chat.default_model` (`claude_code.default_model` in `claude_code` mode). A `claude_code` start maps it to a Claude Code alias or ID by form alone; an endpoint start of a session that last ran on `claude_code` swaps a bare Claude Code alias or ID for the default. The chat backend has no server-side default. |
| `resume`                | The rehydration payload built from the persisted transcript on every cold open (nil when there is none). The backend writes it to `/run/cm-chat/resume.jsonl` and sets `CM_CHAT_RESUME=1` so the worker restores context before the first user turn.                                  |
| `llm_endpoint`          | The session's LLM channel endpoint: on the endpoint, the same block as `/trigger`; in `claude_code` mode, `{"type": "claude_code", "oauth_token": "...", "effort": "..."}` (`effort` omitted when empty). A cold open takes the current mode. The chat backend rejects a start without it. |
| `git_credentials_token` | A deterministic per-session bearer, `<session_id>.<base64url HMAC-SHA256(chat api_key, session_id)>`. CM never persists it; it re-derives and compares. The worker presents it to `GET /api/worker/git-credentials` for per-repo credentials on demand. The chat backend rejects a start without it. |

The success body is `{"ok": true, "container_id": "..."}`; CM records the
container id on the session.

The credential story differs from `/trigger` on purpose: a chat session is
long-lived and can be cross-project, so there is no single repo to mint a
token for up front. See the
[API reference](api-reference.md#get-apiworkergit-credentials) for the
worker endpoint.

#### POST {chat_url}/chat/end

```json
{ "session_id": "01K8ZQH7R3VYJE9XPK4MBWN5T2" }
```

Closes the container's stdin and stops it, answering `202`. The call is
idempotent: a session the backend does not track answers `200`.

#### POST {chat_url}/message

```json
{ "session_id": "01K8ZQH7R3VYJE9XPK4MBWN5T2", "content": "...", "message_id": "01K8ZQJ2..." }
```

Delivers a message to the session's worker. CM persists a user message only
after the backend accepts it. Recovery: when a user message is answered with
404 and the protocol's `not_found` code (the chat backend restarted or the
worker exited), CM ends the session cold, opens it again with a resume built
from the persisted transcript, which therefore never carries the message,
waits until the clock passes the second the first send was signed in (a live
backend's replay cache already recorded that pair), and sends the message once
more with the same message id. A failed reopen or a second failed send is
returned to the caller.

### CM → architect backend

The architect backend (contextmatrix-architect) speaks the chat-backend
protocol. CM drives it with the same `POST /chat/start`, `POST /chat/end` and
`POST /message`, and reads its signed `GET /logs?session_id=` stream into the
transcript, all signed with the architect entry's `api_key`. CM sends no
health or readiness probe to it. A session is a blueprint bound to its
session id, not a container; CM records whatever `container_id` the start
response returns. A blueprint message's `content` may be up to 65536 bytes.
Differences from a chat start:

| Field                                           | Architect start                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              |
| ----------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `project`, `repo_url`, `worker_image`, `resume` | Never set. The target projects travel in the `architect` block; the transcript is not replayed on a reopen.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  |
| `model`                                         | The session row's model, else `backends.architect.default_model` (`claude_code.default_model` in `claude_code` mode), mapped as for chat. |
| `llm_endpoint`, `mcp_api_key`                   | As for chat: the session's LLM channel endpoint and CM's `mcp_api_key`. A start re-sent to an architect that lost an active or warm-idle blueprint keeps the mode the blueprint started in while that mode is still usable; otherwise it takes the architect's current mode, and the session row records that mode and model. |
| `git_credentials_token`                         | Minted over the architect entry's `api_key`, in the same `<session_id>.<mac>` form as for chat. `GET /api/worker/git-credentials` verifies it and refuses it once the session ends.                                                                                                                                                                                                                                                                                                                                                                                                          |
| `architect`                                     | `{"projects": ["alpha", "beta"], "mode": "default", "cost_cap_usd": 3, "context_window": 200000, "price": {"prompt_usd_per_mtok": 3, "completion_usd_per_mtok": 15, "cache_read_usd_per_mtok": 0.3, "cache_write_usd_per_mtok": 3.75}}`. `mode` is `default`, `auto`, `auto+emit` or `yolo`. `mode` and `cost_cap_usd` are the session row's, so every start carries the values last changed through `/api/chats/{id}/mode` and `/api/chats/{id}/cap`; the architect takes them only when it creates the blueprint and otherwise keeps its own. `plain_language`, `true` for a blueprint created in plain language and omitted otherwise, is the row's too and is taken the same way. `unattended`, `true` for a blueprint created Unattended and omitted otherwise, is also the row's and is taken the same way. `price` is the model's per-token rate from the gateway's published price in CM's catalog, in USD per million tokens with the cache defaults applied; a resolved price of 0 is sent as 0, not omitted. It is omitted when CM has no price for the model, and the architect then runs the blueprint without one: its cost cap cannot stop a run while it works, and the next run does not start once the spend the endpoint reports uses the cap up. A `claude_code` start never carries `price`: Claude Code applies the blueprint's cap to each run. `context_window` is the model's context length in tokens from CM's model catalog; a Claude Code alias, or a well-formed Claude Code ID the catalog does not list, takes the default Claude Code window. It is omitted when neither gives a length, and the architect then sizes compaction by its own default. `research`, `{"provider": "brave", "api_key": "..."}`, is present only when `backends.architect.research` is `search`; the architect then gives its interviewing stages web search and fetch. |

`/chat/end` ends the session on the architect; reopening it sends a new
`/chat/start` for the same session id. Architect sessions do not count toward
`chat.max_concurrent`.

A send to an architect session holds that session's transcript writes from
the `/message` call until the user's row is persisted and published, so a frame
the architect publishes inside `/message` (a decided gate, the reply to a note)
lands after the message that caused it, in `seq` and on the browser stream.
Recovery releases the hold for its start and wait, so only frames the reopened
architect delivers during them land first; a later frame, for example one that
arrives after CM's log stream reconnects, can follow the message. Chat sessions do not take it.

A question round's answers go to `/message` with `round` beside the readable
summary in `content`: `{"prompt_id": "round:1", "answers": [{"number": 1,
"option": 2}, {"number": 2, "text": "Loki only"}], "decisions": [{"id": "A1",
"accept": false}], "final": true}`. `option` is the chosen option's 1-based
position, or absent with `text` holding the person's own answer. CM stores the reply's
row with kind `round_reply`; the panel leaves it out of the transcript when a
round frame precedes it in the loaded log, and shows it as a plain message
otherwise. Every reply
carries all the answers and decisions the panel holds at that moment, stored
or new, and `final` marks Submit all. Text typed in the round's chat box is
a plain message without `round`; CM stores its row with kind `round_chat` so
the panel shows it in the waiting round's thread instead of the transcript (as
an ordinary message when no round waits any more).

A reply to a waiting mockup carries `mockup` on `/message`; CM forwards it
unchanged and stores its row as an ordinary user message.

A blueprint's cost cap changes through a session command sent to `/message` as
plain content: `cap <usd>` (for example `cap 4`, `cap 4.5`) or `cap off`. CM
stores its row with kind `command`, which the panel never renders. The
architect refuses a cap at or below its spend, and a raised cap continues a
stage that stopped on the blueprint's cap.

A blueprint's mode switches the same way: `mode <m>`, `m` one of `default`,
`auto`, `auto+emit` or `yolo`, stored with kind `command`. The architect
refuses a switch once emission has started or the pipeline ended.

Recovery: when a `/message` is answered with 404 and the protocol's `not_found`
code (the architect restarted and no longer holds the session), CM re-sends
`/chat/start` with the same payload as a cold open, never a resume, then waits
until the clock passes the second the first send was signed in (the architect's
replay cache already recorded that whole-second timestamp and signature pair)
and sends the message once more with the same message id. The session row is not
written, and a second failure is returned to the caller. After that re-sent
start, an architect consumer waiting out its backoff reconnects at once, without
a start of its own. The architect must answer an unknown session with 404
`not_found` and treat a start for a session it already holds as a no-op. CM also
re-sends `/chat/start` with the same payload when the architect's `/logs` stream
ends or drops, and before the first stream of a consumer CM attaches after its
own restart; frames the architect publishes in between are kept and replayed. The consumer stops once its
session row is gone, cold or no longer an architect session. Chat sessions
recover by a cold reopen instead (see `POST {chat_url}/message`).

CM also reads blueprints for the web UI's blueprint pane, through
`GET /api/chats/{id}/blueprint` and
`GET /api/chats/{id}/blueprint/artifacts/{stage}/{version}` (see
[api-reference.md](api-reference.md#get-apichatsidblueprint)): signed GETs of
the architect's `/blueprints/{id}` and
`/blueprints/{id}/artifacts/{stage}/{version}`. Every request carries a random
`nonce` query parameter, so two reads of one path in the same second sign
differently and both pass the architect's replay cache; the architect ignores
the parameter. An artifact read may carry a `slice` (`SL<n>`), which CM
validates and forwards in the signed request. CM relays a 200 body unchanged,
answers an upstream 404 with `BLUEPRINT_NOT_FOUND`, and any other failure, or a
view or artifact read not answered within 30 seconds, with 502.
These reads are the only blueprint routes the browser calls; live frames
reach it through the chat stream.

While at least one browser holds an architect session's chat stream, CM also
keeps one signed `/blueprints/{id}/live` stream open for that session, however
many browsers subscribe, and publishes each frame on the session's chat stream
as an ephemeral `blueprint` event (see
[api-reference.md](api-reference.md#get-apichatsidstream)). It reconnects with
backoff (0.5 s, doubling to 30 s, starting over after a stream that stayed up
30 seconds) while subscribers remain. A 404 stops it until another
browser subscribes or the session is opened again. CM drops and reopens a stream that
sends nothing for 45 seconds (the architect heartbeats every 15), and closes
the stream 5 seconds after the last subscriber leaves. The architect starts
every connection with a snapshot frame.

### Task/chat backend → CM: log stream

#### GET {backend_url}/logs

Streams `protocol.LogEntry` frames as Server-Sent Events. CM subscribes; the
browser never calls it directly. Signed GET, empty body.

| Query param  | Effect                                              |
| ------------ | --------------------------------------------------- |
| `project`    | Filter to one project. Omit to receive everything.  |
| `session_id` | Filter to one chat session (the chat log bridge).   |
| `nonce`      | Random per request; the backend ignores it.         |

The session-log manager and the chat log bridge add `nonce` to every connect:
pumps of one project share the URI, and a reconnect for one session repeats it,
so two connects signed in one second would otherwise carry the same
`(timestamp, signature)` pair, which the replay cache refuses.

```json
{
  "ts": "2026-07-01T12:34:56.789Z",
  "card_id": "ALPHA-042",
  "project": "alpha",
  "type": "text",
  "content": "[round 1] seat-1 (correctness): the parser change misses...",
  "agent": "seat-1",
  "model": "z-ai/glm-5.2"
}
```

Chat frames set `session_id` instead of `card_id`. `type` is one of:

| type        | Meaning                                                                                                                                           |
| ----------- | ------------------------------------------------------------------------------------------------------------------------------------------------- |
| `text`      | Assistant text block.                                                                                                                             |
| `thinking`  | Assistant thinking block.                                                                                                                         |
| `tool_call` | A tool call summary.                                                                                                                              |
| `stderr`    | A raw stderr line from the container.                                                                                                             |
| `system`    | Container lifecycle event (started, completed, failed, canceled, promoted). A frame carrying `usage_limit` (`{window?, resets_at?}`, `resets_at` absent when the vendor reported none) says a subscription usage limit stopped the turn; CM relays it to the chat or blueprint pane as `session_updated`. |
| `user`      | A human message echoed by the backend's `/message` handler.                                                                                       |
| `usage`     | Per-turn token accounting; `content` is empty. `usage` carries `input_tokens`, `output_tokens`, `cache_read_tokens`, `cache_creation_tokens`, and `cost_usd` (gateway-reported turn cost; absent or 0 means none, and CM prices the turn from its catalog). A subscription frame carries `cost_basis: "subscription"` and `subscription`, the last-seen windows (`window`, `utilization`, `status`, `resets_at`). Its per-call frames carry no `cost_usd`; at the end of each `claude` process, or of each chat turn, one closing frame per model carries that model's `cost_usd`, Claude Code's API-equivalent figure, and the tokens Claude Code did not stream, usually none. CM books a subscription frame's `cost_usd` as is and never prices one (see [Cost](#cost)). A subscription frame with a `cost_usd` (a closing frame) and any frame whose four token counts are all zero leave the session's context gauge and model as they were; their tokens and cost still count. CM reads `usage` on chat and blueprint frames only: a card's cost travels on `report_usage`. |
| `status`    | Chat-mode run state, `content` is `working` or `idle`. Ephemeral: the chat manager turns it into presence state and never persists it.            |

`user_question` exists on the wire only for persisted entries that still
carry it; backends do not emit it.

`model` is the slug that produced the frame: set on `usage` frames and on
`text` frames (assistant responses and mob discussion utterances), absent
elsewhere. `agent` labels the speaker on mob discussion frames (`seat-1` ..
`seat-N`, `guest-<name>`, `moderator`, `human`) and is absent on every other
frame. CM threads both fields through its session-log buffer into the browser
stream, where the chat panel renders `agent` as a speaker chip and `model` as
a second pill beside it.

`prompt` marks a `text` frame as a question or gate with reply buttons, for
example `{"id": "gate:sign-off:v2", "kind": "gate", "text": "Sign off v2?",
"actions": [{"label": "Approve", "reply": "approve", "recommended": true},
{"label": "Reject", "reply": "reject", "feedback": true}]}`; a question adds
`"free_text": true`. `kind` is a display hint, `question` or `gate`; consumers
style by it and treat any other value as neutral. `text` is the prompt without
its option list or reply instructions, for a consumer that renders the actions
as the answers; when it is empty the consumer renders `content`. `recommended`
marks the suggested action, whose label carries no "(recommended)" suffix. `ask`
on a feedback action labels the text box it opens (the sign-off's approval over
critical findings asks why); empty means the consumer's own label. All four are
optional. Only the architect sets `prompt`, and `content` stays the full
readable message. CM stores such a frame on an architect session as a `kind:
"prompt"` row whose content is a `{"text", "prompt"}` JSON envelope, cutting
`content` first and `prompt.text` only if it alone overflows the 32 KiB row cap;
a prompt whose actions alone overflow it is stored as the plain message. On any
other session, and in task session logs, the field is ignored.

`marker` turns an architect frame into a transcript marker, for example
`{"kind": "artifact", "stage": "solution_design", "persona": "System
designer", "version": 2, "note": "Revised for the 3 findings"}`. `kind` is
`stage` for a stage divider (sent on a `system` frame), `artifact` for a sheet
reference, or `review` for a reviewer's verdict on the version `stage`,
`slice` and `version` name, with the reviewer in `persona` (both sent on a
`text` frame); `slice`, `persona`, `version` and `note` are optional, and
`content` stays a plain fallback line. Only the architect sets `marker`. CM
stores such a frame on an architect session as a `kind: "marker"` row with the
frame's role, whose content is a `{"text", "marker"}` JSON envelope, cutting
`content` first and `marker.note` only if the marker alone overflows the 32
KiB row cap (a marker whose kind, stage and persona alone overflow it is
stored as the plain message); a frame that carries both `marker` and `prompt`
is stored as a marker. On any other session, and in task session logs, the
field is ignored.

A prompt of kind `round` is a question round: instead of actions it carries
`round`, with the asking `persona` and `stage`, the `questions` (each with
`number`, a tab `title`, `text`, `why`, `options` with `title`, `summary`,
`pros`, `cons` and `sources` of `tag`, `title` and `url`, and the 1-based
`recommended` option), optional `assumptions` (`id`, `text`), the `answers`
and assumption `decisions` stored so far, the `chat` thread about the round,
and the flags `research_off`, `responder` and `closed`. Its id is
`round:<n>`. The architect republishes the same id whenever the round
changes; consumers show only the newest frame per id. CM stores a round row
up to 256 KiB: it cuts `content` and `prompt.text` first, then drops the
oldest chat messages, and stores a round whose questions alone overflow as
the plain message.

The backend masks the secret values registered by its active sessions (exact
literal strings such as the run's tokens, not patterns) before publishing and
sends keepalive comments to hold the connection open through proxy idle timeouts.

### Task backend → CM: callbacks

Callbacks are HMAC-signed with the backend's own `api_key` and mount at fixed
paths: `/api/agent` for the task backend, `/api/chat` for the chat backend
(`config.AgentCallbackPath` and `config.ChatCallbackPath`; the backend repos
hardcode them). Both prefixes are exempt from the CSRF guard because no
browser POSTs there. A missing or invalid signature returns `403
INVALID_SIGNATURE`. The routes are registered only when the matching backend
is configured.

#### POST /api/agent/status

The backend reports a worker-status transition.

```json
{
  "card_id": "ALPHA-042",
  "project": "alpha",
  "worker_status": "running",
  "message": "container started",
  "run_id": "r1"
}
```

- `run_id` is the backend's id for the run, set on every status of a run it
  admitted (absent from older backends). `stop_cause` is set on terminal
  statuses only and names why the run ended (for example `verify_parked`,
  `usage_limit`, `killed`); absent or unknown means unknown. CM records both on
  the card's run row before it updates the card, and attaches a cause only to
  the run whose `running` status named that `run_id`, so a late terminal status
  of a replaced run cannot overwrite the current run's cause.
- The backend may set `running`, `failed`, or `completed`
  (`board.ValidateWorkerCallbackStatus`); anything else is `422`.
- A status with `kind` set is a Sentinel run kind's terminal status. CM routes
  it to Sentinel before it touches the card, so it never updates the card or
  its run row; its fields and limits are in
  [api-reference.md](api-reference.md#post-apiagentstatus).
- A `failed` or `killed` status arriving after the card reached `done` or
  `not_planned` is rewritten to `completed` with the activity message
  `container cleaned up after run completed`, so a cleanup kill never flips a
  successful run to failed.
- A `completed` callback on a card whose `worker_status` is `parked` keeps it
  `parked`: the run ended, but the card waits on a human.
- Task completion is not reported here; the worker uses the MCP
  `complete_task` tool.
- On a shared board, a callback for a card claimed via another instance is
  acknowledged and ignored. A callback for a claim the remote has not
  confirmed within `lease_timeout` is refused with `403 AGENT_MISMATCH`.

#### GET /api/v1/cards/{project}/{id}/autonomous

Signed GET. Returns `{"autonomous": bool}` and nothing else, so the backend
can fail-closed confirm the flag during `/promote`. An unknown card is `404`.

#### GET /api/agent/git-credentials

Signed GET with `project` and `card_id` query parameters. Re-mints the
project-scoped git token so a long run can refresh past the GitHub App
installation-token TTL. The card must exist and be `running` (`409`
otherwise). A broken project binding fails closed with `409`; a mint failure
is `502`. The token is scoped to the project's repo. PAT-backed credentials
carry no `expires_at`.

#### GET /api/agent/task-skills-source

Signed GET. Serves the skills pointer described under
[Task skills](#task-skills). `GET /api/chat/task-skills-source` is the chat
backend's identical variant, verified with the chat key.

### CM operator endpoints

The CM-side handlers the web UI calls. They wrap the outbound webhooks,
enforce card-state checks, and update CM bookkeeping. All five reject a
non-`human:*` `X-Agent-ID` with `403 HUMAN_ONLY_FIELD`; an absent header
counts as human.

| Endpoint                                          | Behavior                                                                                                                                                                                                                       |
| ------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `POST /api/projects/{project}/cards/{id}/run`     | Body `{"interactive": bool}` (empty body OK). Requires state `todo` and `worker_status` not in `{queued, running}`. Sets `queued`, sends `/trigger`, returns `202`. A failed webhook reverts to `failed`.                        |
| `POST /api/projects/{project}/cards/{id}/stop`    | Requires `worker_status` in `{queued, running}`. Refuses a card claimed via another instance (`403 AGENT_MISMATCH`). Sends `/kill`, then sets `killed`. Returns `202`.                                                          |
| `POST /api/projects/{project}/cards/{id}/message` | Body `{"content": "..."}`, at most 8192 bytes. Requires `worker_status == running`. Mints `message_id`, forwards, returns `202 {"ok": true, "message_id": "..."}`.                                                               |
| `POST /api/projects/{project}/cards/{id}/promote` | Requires `running`. Already-autonomous cards short-circuit with `202` and no webhook (prevents verify recursion). Otherwise flips `autonomous`, sends `/promote`, and rolls the flip back with a `promote-webhook-failed` entry if the webhook fails. |
| `POST /api/projects/{project}/stop-all`           | Sends `/stop-all`, then sets `killed` on every project card in `{queued, running}` that this instance owns. Returns `200 {"affected_cards": [...]}`, or `207` with `failed_to_update` when some CM-side writes failed after the webhook succeeded. |

**Error codes** (`code` / status):

| Code                  | Status    | Meaning                                                                       |
| --------------------- | --------- | ----------------------------------------------------------------------------- |
| `BACKEND_DISABLED`    | 503       | No task backend is configured.                                                |
| `WORKER_CONFLICT`     | 409       | Card is already `queued` or `running`.                                        |
| `WORKER_NOT_RUNNING`  | 409       | Card is not being executed (stop, message, promote).                          |
| `BACKEND_UNAVAILABLE` | 502       | The outbound webhook failed.                                                  |
| `INVALID_TRANSITION`  | 409       | Run refused because the card is not in `todo`.                                |
| `HUMAN_ONLY_FIELD`    | 403       | `X-Agent-ID` was a non-human agent.                                           |
| `AGENT_MISMATCH`      | 403       | The card's worker belongs to another instance (shared boards).                |
| `CONTENT_TOO_LARGE`   | 413       | Message body exceeds 8192 bytes.                                              |
| `VALIDATION_ERROR`    | 422 / 409 | Empty message `content` or a model selection too large to send (422), or an unresolvable project credential (409). |
| `BAD_REQUEST`         | 400       | Malformed JSON body.                                                          |

### Backend response format

A 2xx webhook returns `protocol.SuccessResponse` (`{ok: true, message?,
message_id?}`); a non-2xx returns `protocol.ErrorResponse` (`{ok: false,
code, message}`). `code` is the stable enum in the protocol module's
`codes.go`; branch on it, never on `message`.

| Code               | Status | Meaning                                                                           |
| ------------------ | ------ | --------------------------------------------------------------------------------- |
| `invalid_json`     | 400    | Body could not be decoded as JSON.                                                |
| `invalid_field`    | 400    | A required field is missing or invalid; the message names the field.              |
| `unauthorized`     | 401    | HMAC signature missing, invalid, or timestamp out of window.                      |
| `not_found`        | 404    | No container tracked for `(project, card_id)` or `session_id`.                    |
| `conflict`         | 409    | State conflict: card already tracked, or wrong container mode for the operation.  |
| `limit_reached`    | 429    | The backend's `max_concurrent` is reached.                                        |
| `too_large`        | 413    | A field exceeds its size cap (the `/message` content cap).                        |
| `upstream_failure` | 502    | An upstream dependency failed (CM's autonomous check, the Docker daemon).         |
| `draining`         | 503    | Graceful shutdown started; mutating endpoints refuse new work.                    |
| `internal`         | 500    | Server-side bug; the message is fixed and never echoes the error.                 |

### Retry policy

`internal/backend.Client` retries POST webhooks:

| Rule                | Value                                                                 |
| ------------------- | --------------------------------------------------------------------- |
| Attempts            | 3 in total.                                                           |
| Backoff             | 1s, 2s, 4s (a 1s base, doubling) with plus or minus 25% jitter.       |
| Retried             | Network errors and HTTP 5xx.                                          |
| Not retried         | HTTP 4xx, and a 2xx body with `ok: false`.                            |
| Per-request timeout | 10 seconds.                                                           |
| Signed GETs         | Never retried; the reconcile sweep's next tick retries anyway.        |

Every retry of one trigger mints its own `X-Correlation-ID`, so a launch the
agent admits is always uniquely identified even when a timed-out earlier
attempt also started a run.

## Worker lifecycle

A `/trigger` starts one disposable container that runs the card end to end
and completes it with `complete_task`; the container exits and the backend
removes it. A `/kill` destroys the container immediately, and uncommitted
work is lost.

A run can also park instead of completing: the worker calls the MCP
`report_parked` tool right before its container exits (review or PR gates
left for a human, or a Claude Code subscription usage limit). CM sets
`worker_status: parked` with the reason in the activity log, and the
`completed` callback that follows preserves the park while still clearing the
claim. The next trigger's `queued` replaces it.

CM is the single authority on whether a container should be running. Two
mechanisms enforce that from different truths, so a bug in either cannot
silently hide a live container.

### Terminal-state cleanup

An interactive worker does not necessarily exit when its stdin closes, so a
card that reaches `done` or `not_planned` and is released must be stopped by
CM explicitly.

1. **Event subscriber (fast path).** `internal/backend/endsession.go` watches
   the event bus for `card.released` and `card.state_changed`. When the card
   is in `{done, not_planned}` with `assigned_agent == ""`, it sends
   `/end-session` followed by an unconditional idempotent `/kill`. A
   short-lived guard collapses the two events one completion publishes into
   one cleanup round. `worker_status` is deliberately not consulted: the
   backend's completion callback flips it before Docker cleanup succeeds, so
   gating on it would turn a drifted status into a permanent leak. The
   subscriber also fires on `claim.lost`, when a shared-board pull shows that
   another instance now holds the card: the local container is ended and
   killed even though the card is not terminal.
2. **Reconcile sweep (backstop).** `internal/backend/reconcile.go` runs once
   at startup, then every `backends.agent.reconcile_interval` (default 60s).
   Each tick calls `GET /containers` and kills every card container whose
   card is missing, is in `done` / `not_planned`, or is older than
   `DefaultContainerMaxAge` (150 minutes). These kills reason only from the
   backend's list and the card store, never from `worker_status`. A run kind
   of a missing or terminal card dies the same way, by a kind-scoped
   `/kill` with no `/end-session` first, except an `analyse` run, which reads
   a settled run: in the sweep it survives its card finishing, and only a
   missing card or the age cap ends it there. The same
   tick then marks a lost worker `failed`, with an activity entry: a card
   whose `worker_status` is `queued` or `running`, that two consecutive
   successful listings show no container for, and that has not changed for
   10 minutes. The margin covers a slow start, since the agent pulls the
   worker image before its container is listed. The second listing covers a
   worker that just exited, which the agent drops from its list before the
   exit callback reaches CM. A failed listing skips the whole tick and does
   not count as a listing, and a card claimed through another instance is
   left to that instance. This sweep is the agent backend's only reconcile
   mechanism. `"0s"` disables it and is not recommended: bus events drop on
   subscriber overflow and are never delivered during a CM restart, so
   without the sweep one dropped event leaks a container until the backend's
   own container timeout.

### Mob sessions

Mob sessions are task-backend only: CM sends `mob` only to the agent, only
when the card's `mob_participants >= 2`. CM assembles the spec at trigger
time (`attachMob` in `internal/api/backend_run.go`):

| Field                                                            | Source                                                                                                                 |
| ---------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------- |
| `participants`                                                   | The card value clamped to the current `mob.max_participants`.                                                          |
| `rounds`, `budget_factor`                                        | `mob.default_rounds`, `mob.budget_factor`.                                                                             |
| `execute_checkpoints`, `checkpoint_min_tier`, `checkpoint_rounds` | The server flags.                                                                                                     |
| `phases`                                                         | The card's `mob_phases`; `execute` is dropped with a warning when `mob.execute_checkpoints_enabled` is off.             |
| `guests`                                                         | The card's `mob_guests` resolved through the `mob.guests` registry into `{name, url, token}`; unknown names are dropped. |

Every degradation appends a `mob-warning` activity entry instead of failing
the trigger. When the card selected phases and every one was filtered out,
`mob` is omitted and the run proceeds solo rather than falling into the
agent's review-only default. Guest tokens are bearer secrets; the backend
stages them into the per-run secrets file, never plain container env, and
registers them with its log redactor.

Inside the agent:

- The run still gets exactly one worker container. The orchestrator hosts
  every internal seat behind a loopback a2a-go JSON-RPC server (127.0.0.1,
  port never published, bearer-protected) and is the only A2A client, dialing
  loopback seats and registered guest URLs over the same wire.
- Plan and review phases convene a discussion: a blind round 0, then critique
  rounds up to `rounds`. The decision model synthesizes the group's answer
  into the phase's normal output format. Discussions degrade, never fail:
  quorum below 2 responding seats, engine errors, or, on an endpoint, an
  exhausted mob budget (`budget_factor x max card cost`) fall back to the
  solo path. A Claude Code run has no mob budget.
- Wire conventions shared by internal seats and guest shims: message bodies
  are markdown transcript deltas formatted `[round N] author (lens): text`;
  control metadata rides A2A `Message.metadata` under key `cm_mob` as
  `{"control": "round" | "close", "round": <n>}`, with missing or unknown
  metadata treated as `"round"`. Transcript lines reach the board as
  `discussion` JSONL events the backend's log bridge maps to `text` log
  frames with `agent` set; seat sub-run internals are debug kinds the bridge
  does not map.
- Execute checkpoints: with `execute` in the phases and the server flag on,
  the worker convenes a non-blind discussion after each committed subtask at
  or above `checkpoint_min_tier`. The seats argue over the subtask's diff
  (40 KB cap, diffstat fallback) for `checkpoint_rounds` rounds, and the
  moderator returns `proceed` or `revise` with at most 3 fixes. A revise runs
  one fix pass on the same coder before the push; the revised diff is not
  re-checkpointed. Checkpoints are best-effort. The card gets one activity
  entry per checkpoint outcome, plus `revise skipped - budget exhausted` when
  a revise then hits the card budget ceiling on an endpoint. There,
  checkpoint discussions draw from the shared mob budget, so operators
  enabling `execute` on multi-subtask cards should consider raising
  `mob.budget_factor`; the fix pass itself spends from the card budget like
  any other coder run. A Claude Code run has neither budget.

### GitHub token refresh

The task backend receives a short-lived `git_token` in `/trigger`. A GitHub
App installation token lives about an hour and a run can outlast it, so the
backend re-mints mid-run from `GET /api/agent/git-credentials` (card-scoped,
fail-closed) and scoped to the project's repo. PAT-backed credentials carry no
expiry and need no refresh.

The chat backend uses no upfront token: a per-session bearer fetches per-repo
credentials on demand from `GET /api/worker/git-credentials`, each token
scoped to the requested repo. See the
[chat-start payload](#post-chat_urlchatstart) and the
[API reference](api-reference.md#get-apiworkergit-credentials).

## Usage reporting

Workers report token usage with the MCP `report_usage` tool. The contract for
any worker implementation, including custom worker images:

- Read the `usage` block off every model response and accumulate per card.
  Never estimate counts the gateway already measured.
- Report disjoint buckets: `prompt_tokens` must exclude cache traffic. On the
  OpenAI wire shape `prompt_tokens_details.cached_tokens` is a subset of
  `prompt_tokens`; subtract it and report it as `cache_read_tokens`. The
  Anthropic shapes (`cache_read_input_tokens`, `cache_creation_input_tokens`)
  are already disjoint.
- Pass `source: "collector"` when every count came from the gateway's usage
  block; omit it (or pass `self`) when any count is estimated. The board
  keeps the flag per bucket as `counts_source` and the UI labels the
  difference.
- Pass `actual_cost_usd` whenever the gateway reports a per-call cost.
  Without it CM prices the counts from the served catalog.
- On a Claude Code subscription run pass `cost_basis: "subscription"`,
  Claude Code's own figure in `actual_cost_usd` when Claude Code reported
  one, and the last-seen windows in `subscription_usage` (see
  [Claude Code cost](#cost)).
- Pass `model` as the gateway's vendor-prefixed slug, or the bare Claude Code
  ID (`claude-sonnet-5-5`) on a subscription run. Metered usage of a slug
  the served catalog cannot price is stored unpriced (`cost_basis: unpriced`, left
  out of the card's cost total), logs a warning, and increments
  `contextmatrix_report_usage_unknown_model_total`.

The full collector protocol, including transcript deduplication and
cross-reporter double counting, is in the
[agent workflow](agent-workflow.md#reporting-measured-usage-collector-protocol).

## Claude Code subscription mode

The LLM channel decides how workers reach their model: through `llm_endpoint`
(mode `endpoint`), or by running the `claude` binary on a Claude subscription
token (mode `claude_code`). One global mode governs new work on every
backend. It is switched at runtime from the sidebar's status row (see
[web UI](web-ui.md#llm-channel)) or `PUT /api/admin/llm-channel` (see the
[API reference](api-reference.md#llm-channel-endpoints)), with no restart.

### Operator obligation

The token's owner must be the only person who drives work on it. CM does not
enforce this: while the mode is `claude_code`, every user who can start a
card run, chat or blueprint spends the token, in `auth.mode: multi` too. Set
the token only where everyone who can start work is its owner.

### Setup

1. Mint the token with `claude setup-token`, run as the subscription's owner.
   It is valid for one year.
2. Set `claude_code.oauth_token` (`CONTEXTMATRIX_CLAUDE_CODE_OAUTH_TOKEN`).
3. List the backend kinds that run Claude Code in `claude_code.backends`
   (`agent`, `chat`, `architect`; `CONTEXTMATRIX_CLAUDE_CODE_BACKENDS`,
   comma-separated). List a backend only once its running release supports
   Claude Code: CM cannot check, and in `claude_code` mode it sends the token
   to every listed backend. A backend left out keeps the endpoint while the
   mode is `claude_code`, or fails closed when no endpoint is configured, and
   the UI names it as an exception.
4. Optionally set `claude_code.default_model`: a Claude Code alias (`opus`,
   `sonnet`, `haiku`, `fable`) or a canonical Claude Code model ID such as
   `claude-sonnet-5-5` (the default). Either passes by form alone; a model
   Claude Code does not serve fails its runs.
5. Optionally set `claude_code.effort` (`CONTEXTMATRIX_CLAUDE_CODE_EFFORT`):
   Claude Code's `--effort` level, one of `low`, `medium`, `high`, `xhigh` or
   `max`. CM sends it as `llm_endpoint.effort` on every `claude_code` start;
   empty (the default) sends none, so Claude Code uses its own default. A
   backend's own `reasoning_effort` applies only on the endpoint side.

Startup fails on a `backends` entry outside the three kinds, a kind listed
twice, `backends` without a token, a `default_model` that is neither an alias
nor a canonical Claude Code model ID (for example `anthropic/claude-opus-5.5`,
`claude-opus-5.5`, `Opus` or `claude-opus-4-7[1m]`), or an `effort` outside the
five levels.
The block is read once at startup.

| Configured                         | Mode                                                                                                  |
| ---------------------------------- | ----------------------------------------------------------------------------------------------------- |
| `llm_endpoint` only                | Always `endpoint`; the UI shows no LLM chip.                                                             |
| `claude_code.oauth_token` only     | Always `claude_code`; the chip shows status with no switch. A backend not in `claude_code.backends` gets no `llm_endpoint` and fails closed. |
| both                               | Switchable. With no saved mode it starts on `endpoint`; after that the last saved mode wins.         |

The mode is saved in ops.db (`llm_channel`). A saved mode whose side is no
longer configured falls back at startup to the side that is, with a warning
in the log; the saved value is kept.

### What a start carries

A `claude_code` start of a backend in `claude_code.backends` carries the
token in `llm_endpoint`, with no `base_url` or `api_key`. A `/trigger` or
model run kind sends `claude_code.default_model` as `model` and the
`claude_code` rows in `selection`, with `selection.models` keyed by Claude
Code alias or ID and no blacklist; any other start maps its model to a Claude
Code alias or ID by form alone. The
[`/trigger`](#post-agent_urltrigger) and
[`/chat/start`](#post-chat_urlchatstart) field tables give each field;
[model selection](model-selection.md#claude-code-models) describes the
Claude Code model list.

### Sticky runs

- A card run keeps the mode it was triggered in for its whole life; the
  backend holds it from the trigger. A rerun takes the current mode. CM
  records each run's mode in ops.db (`card_run_modes`) to count work in
  flight; the same row holds the run's launch facts (see
  [Sentinel](sentinel.md#the-run-row)).
- A chat or blueprint keeps the mode it started in until it goes cold (its
  `llm_channel` field). A cold open, through `/open` or a send to a cold
  session, adopts the current mode.

### Claude Code version

Each backend's executor module names the Claude Code version it was tested
against. Container images install exactly that version. A host install, such
as an architect run as a host service, uses whatever `claude` the user
installed; no ContextMatrix tool installs, pins or changes it. At start each
backend logs the version it found and warns on a mismatch and runs anyway. A
missing or unrunnable `claude` fails each `claude_code` start on that backend.

### Token exposure

The token travels only in `llm_endpoint.oauth_token` on trigger and
chat-start payloads. CM never returns it in any API response, event or log;
`GET /api/llm-channel` says only whether one is configured. The `claude`
process needs it in its environment, so it is readable inside worker
containers, and a prompt-injected agent could exfiltrate it. No backend
proxy stands in for it the way one does for the endpoint key (see
[architecture](architecture.md#worker-credentials)).

### What a card run gives up

Inside a phase, Claude Code runs the model loop in place of the agent's own
harness. A card run on Claude Code therefore gives up these behaviours of
contextmatrix-agent; CM implements and enforces none of them:

- wrap-up and batch nudges and the forced-finish grace turn
- the 0.85 context hard stop
- incapable-model detection
- redacting tool output before the model sees it
- keeping the credential out of the worker (the token must be in the worker
  env)
- vendor diversity

### Usage limits

A subscription usage limit parks work and never falls back to the endpoint.

- A card run parks through `report_parked` with the limit's `resets_at` and
  `window` when known; see [parked cards](running-cards.md#parked-cards). Rerunning it is
  a human action.
- A chat or blueprint turn ends with a `usage_limit` frame (see
  [`GET /logs`](#get-backend_urllogs)), and the pane shows a banner with the
  reset time (see [web UI](web-ui.md#global-chat)). A `usage_limit` frame
  naming a window and a reset time, and `report_parked` with both, record that
  window as `rejected` at full utilization.
- Workers report each window's last-seen state: `subscription_usage` on
  `report_usage`, `subscription` on chat usage frames. CM keeps the newest
  reading per window in ops.db (`subscription_usage`): a later `resets_at`
  replaces it; within one period a `rejected` reading always wins its status,
  otherwise a higher utilization wins and an equal one never clears a stored
  `rejected`, and the stored utilization only rises. A card
  run's last reading therefore cannot overwrite a fresher chat one or hide a
  live limit. CM drops a window without a reset time and serves the readings
  on `GET /api/llm-channel`.

### Cost

- Subscription usage carries `cost_basis: "subscription"` and no billed
  cost, on `report_usage` (see [MCP](mcp.md#usage-and-models)) and on chat
  and blueprint usage frames (see [`GET /logs`](#get-backend_urllogs)).
- On a card, `report_usage` carries Claude Code's own figure in
  `actual_cost_usd` when Claude Code reported one. CM stores it as an
  API-equivalent cost, not billed (`cost_source: actual` on the card
  bucket), and never prices a card's subscription report: a report without
  a figure adds its tokens at `$0`, and `recalculate_costs` leaves
  subscription buckets as stored.
- On a chat or blueprint session, CM adds each subscription frame's
  `cost_usd` to the session's subscription cost and never prices a
  subscription frame. The per-call frames add tokens at `$0`, and the
  closing frames of a turn (of a `claude` process on a blueprint) add up to
  Claude Code's figure for it. A turn Claude Code reported no figure for adds
  its tokens at `$0`. A blueprint started on Claude Code carries no `price`
  (see [CM → architect backend](#cm--architect-backend)): Claude Code applies
  the blueprint's cap to each run.
- A Sentinel run kind's Claude Code usage row carries Claude Code's figure in
  `cost_usd`, which CM charges as is and never prices (see
  [Sentinel](sentinel.md#spend)).
- Card usage lands in buckets of its own (see
  [data model](data-model.md#usage-breakdown)) and a chat keeps its
  subscription part in `subscription_cost_usd`. The UI labels both
  API-equivalent and not billed (see [web UI](web-ui.md#board-view)), and the
  dashboard reports the subscription part beside each total (see the
  [API reference](api-reference.md#get-apiprojectsprojectdashboard)).
- Prometheus counts the card figure on
  `contextmatrix_llm_subscription_cost_usd_total` (`project`, `model`,
  `phase`, `run_mode`) and the chat and blueprint figure on
  `contextmatrix_chat_subscription_cost_usd_total` (`project`, `model`),
  never on `contextmatrix_llm_cost_usd_total` or
  `contextmatrix_chat_cost_usd_total`.

## Security Model

- **Per-backend HMAC keys.** Each backend has its own secret
  (`backends.<name>.api_key`, at least 32 characters). CM signs outbound
  webhooks and signed GETs; the backend signs its callbacks. The agent and
  chat callback paths verify with independent keys and replay caches, so one
  backend's key never authenticates against the other's endpoints.
- **Per-run MCP bearer.** When `mcp_api_key` is set, CM forwards it in the
  trigger and chat-start payloads; every MCP request from the worker carries
  `Authorization: Bearer <key>`.
- **CM-provisioned git credentials.** CM mints every git token: a card-scoped
  token per run, refreshed on demand, or a per-session bearer for chat. A
  broken project binding fails the run closed; CM never substitutes the
  instance credential.
- **CM-provisioned LLM endpoint.** The inference endpoint and key are
  administered once in `llm_endpoint` and forwarded per run, so the model key
  rotates in one place. The Claude Code token is administered the same way in
  `claude_code.oauth_token`, and reaches the worker as is (see
  [token exposure](#token-exposure)).
- **Human-only controls.** Only humans (no `X-Agent-ID`, or a `human:*`
  prefix) can trigger, stop, message, or promote a run, or set the
  run-control card fields (`autonomous`, `create_pr`, PR gates,
  `base_branch`, model pins, `max_capability`, mob fields,
  `verify`, `assignee`). A worker cannot escalate itself to autonomous mode;
  promotion is verified server-side.

### Global kill switch

Disable or remove the `agent` entry under `backends` to stop all card
execution: `GET /api/app/config` reports no task backend, the UI hides its
run controls, and the operator endpoints answer `503 BACKEND_DISABLED`.
Backends are read once at startup, so this needs a restart.

## Interactive Mode

Run HITL sends `interactive: true`. CM forces it off for autonomous cards
server-side, so a stray trigger cannot push an autonomous card down the HITL
path. In HITL mode the worker pauses at its built-in gates and waits on human
input delivered through the card's chat console.

```mermaid
sequenceDiagram
    participant UI as Web UI
    participant CM as contextmatrix
    participant BE as task backend
    participant C as container

    UI->>CM: POST .../cards/{id}/message
    CM->>BE: POST /message {card_id, project, message_id, content}
    BE->>C: stdin (user_message frame)
    BE-->>CM: LogEntry{type: "user"} on /logs
    CM-->>UI: /api/worker/logs

    UI->>CM: POST .../cards/{id}/promote
    CM->>CM: autonomous = true (commit + event)
    CM->>BE: POST /promote {card_id, project}
    BE->>CM: GET /api/v1/cards/{project}/{id}/autonomous
    CM-->>BE: {"autonomous": true}
    BE-->>CM: LogEntry{type: "system"} on /logs
    BE->>C: stdin (canned autonomous-mode message), then close stdin
```

The backend publishes the promote `system` frame before the stdin write, so
the browser shows the mode switch in order even if the write stalls. If CM's
outbound `/promote` fails, CM rolls `autonomous` back so the card's declared
mode matches the worker's actual mode.

## Log Streaming Architecture

```mermaid
flowchart LR
    w["worker stdout / stderr"] --> b["backend log bridge<br/>parse, redact, publish"]
    b -->|"GET /logs (SSE, HMAC)"| m["CM session-log manager<br/>ring buffer + fan-out"]
    m -->|"GET /api/worker/logs (SSE)"| ui["browser"]
    b -->|"GET /logs?session_id=..."| c["CM chat manager<br/>persist to ops.db, chat SSE hub"]
```

- **Backend log bridge.** Demultiplexes each container's output into
  `protocol.LogEntry` frames, masks registered secret values, and publishes them on `GET
  /logs`, filterable by `project` (card mode) or `session_id` (chat mode).
- **CM session-log manager** (`internal/backend/sessionlog`). Opens one
  long-lived signed upstream connection per card or per project (at most 64
  concurrent), buffers frames in a bounded ring (2000 events or 1 MiB,
  whichever first), and fans them out to browser subscribers snapshot-first,
  then live, so a reconnecting tab replays history including any pending HITL
  question. A dropped upstream reconnects with exponential backoff (250ms up
  to 4s, five attempts) before the session is marked errored. Sessions idle
  for 2 hours are swept and revived on the next connect.
- **Browser SSE** (`GET /api/worker/logs`, `internal/api/worker_logs.go`).
  Requires a valid `project` query parameter and selects the card-scoped path
  when `card_id` is present, the project-scoped path otherwise. It clears the
  write deadline, sends a keepalive comment every 30 seconds, and emits
  marker frames when a session ends (`{"type":"terminal"}`) or the buffer
  overflowed (`{"type":"dropped","count":n}`).
- **Chat variant.** The chat manager consumes the same `/logs` stream keyed
  by `session_id`, persists each transcript frame to `ops.db`, and
  republishes it on the per-session chat SSE hub. `usage` frames update the
  session's context-token counter and cost; `status` frames drive the
  working indicator and are never persisted. An architect `idle` status frame
  also makes CM re-read the blueprint view and record its spend, and startup
  reads it once for every blueprint without one (a failed read leaves it
  unrecorded until the next view read). Both consumers reconnect with
  backoff after a stream error (250 ms to 30 s, reset after a stream that
  lived a minute). A chat consumer stops when the stream closes cleanly; an
  architect consumer reconnects after that too, re-sending the start first
  unless the send path's re-sent start already restored the session, which also
  ends the backoff at once.

### Backend capacity: GET /api/backend/health

The web UI's capacity meter reads `GET /api/backend/health`, which proxies
the task backend's `GET /health` and returns `{ok, running_containers,
max_concurrent}`. `internal/api/backend_health.go` caches each probe (success
or failure) for 2 seconds, bounds it at 3 seconds, and coalesces concurrent
callers through singleflight on a detached context, so many open tabs and a
backend outage never storm the backend. The route is registered only
when a task backend is configured (404 otherwise) and returns `502
BACKEND_UNAVAILABLE` when the probe fails; callers fail soft and hide the
meter.

### Build and changes: GET /api/about

`GET /api/about` probes the `/health` of each configured, enabled backend
(agent, chat, architect) in parallel, with the same 2 second cache and 3
second bound as the capacity meter but a separate cache. A backend whose
response carries no `build` is treated as an older build and reported without
one; a failed probe reports `unreachable`.

### Backend worker images: GET /api/backends/{backend}/images

The project-settings image pickers read `GET /api/backends/{backend}/images`
(`backend` is `agent` or `chat`), which proxies that backend's `GET /images`.
`internal/api/backend_images.go` caches each backend's result for 30 seconds
behind singleflight, with a 5-second probe timeout on a detached context.

The route is registered unconditionally and admin-gated in multi mode (the
same gate as the project-settings `PUT` the picker feeds). It returns `404
BACKEND_NOT_FOUND` for an unknown `{backend}`, `503 BACKEND_DISABLED` when
that backend is not configured, and `502 BACKEND_UNAVAILABLE` when the probe
fails; the picker degrades to "Backend default" plus any saved value. See the
[API reference](api-reference.md#get-apibackendsbackendimages).

## Card worker status

`worker_status` tracks the container lifecycle independently of the card's
workflow state:

| worker_status | Set by                    | Meaning                                                                  |
| ------------- | ------------------------- | ------------------------------------------------------------------------ |
| (empty)       | CM                        | No worker attached; also the stored value after a `completed` callback.  |
| `queued`      | CM at trigger             | Trigger sent, container not yet started.                                 |
| `running`     | backend callback          | Container is running.                                                    |
| `failed`      | backend callback, CM      | Container crashed, CM's trigger failed, or the sweep found it lost.      |
| `killed`      | CM on stop / stop-all     | A human stopped the run.                                                 |
| `completed`   | backend callback          | Container finished; CM clears the stored value to empty on receipt.      |
| `parked`      | MCP `report_parked`       | The run left review or PR gates for a human, or hit a subscription usage limit; the reason is in the log. |

Reaching `failed`, `killed`, or `completed` clears `assigned_agent` and the
heartbeat, and flushes pending deferred commits so the boards repo reflects
the final state immediately. Transitions to `done` / `not_planned` do not
touch `worker_status`. CM publishes `worker.triggered`, `worker.started`,
`worker.failed`, `worker.killed`, and `worker.parked` on its event bus as the
status changes; a `completed` callback publishes `card.updated`. These drive
the UI's SSE updates. The enum lives in
[the data model](data-model.md#worker_status-enum).

## Configuration Reference

### ContextMatrix (`config.yaml`)

`backends` is a typed map with a closed set of three entry names, `agent`,
`chat` and `architect`. Roles and callback paths are fixed. Backends are read once at
startup; any change needs a restart. Decoding is strict: an unknown backend
name, a leftover `runner` entry, or an unknown per-entry key fails startup.
`config.yaml.example` carries the fully commented block; the keys are:

| Key                                    | Entry                  | Default     | Notes                                                                                                                                    |
| -------------------------------------- | ---------------------- | ----------- | ---------------------------------------------------------------------------------------------------------------------------------------- |
| `backends.<name>.url`                  | agent, chat, architect | required    | Base URL; protocol paths are appended.                                                                                                   |
| `backends.<name>.api_key`              | agent, chat, architect | required    | Shared HMAC secret, at least 32 characters (`MinBackendAPIKeyLength`).                                                                   |
| `backends.<name>.enabled`              | agent, chat, architect | `true`      | `false` keeps the block as an inert placeholder and skips its validation.                                                                |
| `backends.<name>.default_model`        | agent, chat, architect | unset       | Optional on `agent` (empty `model` in the trigger); required on an enabled `chat` or `architect` entry.                                  |
| `backends.agent.reconcile_interval`    | agent                  | `60s`       | Backstop sweep tick; `"0s"` disables. Rejected on the `chat` and `architect` entries.                                                    |
| `backends.agent.aa_api_key`            | agent                  | unset       | Enables the AA-rated candidate catalog. Card triggers do not depend on it. See [model selection](model-selection.md).                    |
| `backends.agent.model_allowlist`       | agent                  | built-in    | Trusted vendor prefixes; screens only the unused candidate set and an unused vendor screen. See [model selection](model-selection.md#configuration-reference). |
| `backends.agent.catalog_quality_floor` | agent                  | `0` (0.50)  | Must be in `[0, 1)`; `0` means the Builder's 0.50 default.                                                                               |
| `backends.agent.favorites`             | agent                  | none        | Per-tier preferred models, optionally per role. Card triggers do not carry them.                                                         |
| `backends.agent.model_priors`          | agent                  | none        | Verbatim priors for endpoint slugs AA does not rate (`openai` leg).                                                                      |
| `mcp_api_key`                          | global                 | unset       | Forwarded to workers so they can reach CM's MCP endpoint.                                                                                |
| `llm_endpoint.{type,base_url,api_key}` | global                 | unset       | Forwarded on every trigger and chat start on the endpoint side of the LLM channel whenever `type` is set.                                |
| `llm_endpoint.reasoning_effort`        | global                 | unset       | CM-side only: the effort the gateway pins for its OpenAI models, used to pick the AA row on the `openai` leg. Not forwarded.             |
| `claude_code.oauth_token`              | global                 | unset       | Claude Code subscription token from `claude setup-token`; sent only in `claude_code` mode. See [Claude Code subscription mode](#claude-code-subscription-mode). |
| `claude_code.backends`                 | global                 | `[]`        | Backend kinds (`agent`, `chat`, `architect`) that run Claude Code in `claude_code` mode; needs the token.                                |
| `claude_code.default_model`            | global                 | `claude-sonnet-5-5` | An alias (`opus`, `sonnet`, `haiku`, `fable`) or a canonical Claude Code ID; the model of a `claude_code` start whose own model maps to neither. |
| `claude_code.effort`                   | global                 | unset       | Claude Code's `--effort` level (`low`, `medium`, `high`, `xhigh`, `max`), sent as `llm_endpoint.effort` on every `claude_code` start; unset sends none. |
| `mob.*`                                | global                 | see example | Participant and round caps, budget factor, checkpoint flags, guest registry.                                                             |
| `chat.idle_ttl`                        | global                 | `1h`        | How long a chat container survives after the browser disconnects. Blueprint sessions are exempt: the idle reaper never ends a blueprint. |
| `chat.max_concurrent`                  | global                 | `0`         | Cap on active plus warm-idle chat containers; `0` means unlimited.                                                                       |
| `chat.resume_budget_tokens`            | global                 | `40000`     | Rough token budget for the rehydration payload.                                                                                          |
| `chat.rehydration_timeout`             | global                 | `10m`       | Forces the rehydration phase off if the worker never signals completion.                                                                 |
| `op_store.db_path`                     | global                 | state dir   | `ops.db` (tables: see configuration.md).                                                                                             |

**Environment overrides** map to each entry as `CONTEXTMATRIX_BACKEND_<NAME>_*`
(`<NAME>` is `AGENT`, `CHAT` or `ARCHITECT`); env values win over the file, and a backend
can be configured through env alone. Unknown suffixes fail startup.

| Suffix                   | Entries                |
| ------------------------ | ---------------------- |
| `_URL`                   | agent, chat, architect |
| `_API_KEY`               | agent, chat, architect |
| `_ENABLED`               | agent, chat, architect |
| `_DEFAULT_MODEL`         | agent, chat, architect |
| `_RECONCILE_INTERVAL`    | agent                  |
| `_AA_API_KEY`            | agent                  |
| `_MODEL_ALLOWLIST`       | agent                  |
| `_CATALOG_QUALITY_FLOOR` | agent                  |

The related globals have their own names: `CONTEXTMATRIX_MCP_API_KEY`,
`CONTEXTMATRIX_LLM_ENDPOINT_{TYPE,BASE_URL,API_KEY}`,
`CONTEXTMATRIX_CLAUDE_CODE_{OAUTH_TOKEN,BACKENDS,DEFAULT_MODEL,EFFORT}`,
`CONTEXTMATRIX_OP_STORE_DB_PATH`, `CONTEXTMATRIX_CHAT_IDLE_TTL`,
`CONTEXTMATRIX_CHAT_MAX_CONCURRENT`, and `CONTEXTMATRIX_MOB_*` (the guest
registry is file-only because tokens are secrets).

### Backend configuration

The task, chat and architect backends carry their own configuration: listener ports,
container image and resource limits, secrets directory, replay-cache sizing,
idle watchdog, orphan sweep, and drain behavior. Those knobs live in each
backend's `serve.yaml.example` in its own repository. The only values that
must agree across CM and a backend are the shared `api_key` and the URL CM
uses to reach it.

### Agent backend metrics

The task backend exposes its own Prometheus surface, namespaced `cm_agent_*`,
on its admin listener; see its repository for the series. CM's own `/metrics`
(namespaced `contextmatrix_*`) is served on CM's loopback admin listener and
includes `contextmatrix_backend_webhook_total{result}` for outbound webhook
and signed-GET outcomes. Scrape both to cover the full path.

### Per-project (`.board.yaml`)

```yaml
remote_execution:
  worker_image: "my-org/go-worker:latest"
  chat_worker_image: "my-org/go-chat-worker:latest"
```

## Kill Switch Semantics

| Action                  | Scope                | Behavior                                              |
| ----------------------- | -------------------- | ----------------------------------------------------- |
| Stop (card)             | Single card          | Kills the container, sets `worker_status: killed`.   |
| Stop All                | All cards in project | Sends `/stop-all`; marks this instance's cards `killed`. |
| No task backend enabled | Global               | Disables all card execution (restart required).       |

## Graceful Shutdown

Each backend drains on `SIGTERM`: `/readyz` flips to `503 draining` so load
balancers stop routing new webhooks, in-flight requests finish, the mutating
endpoints (`/trigger`, `/message`, `/promote`, `/end-session`) answer `503
draining`, while `/kill`, `/stop-all`, `/containers`, `/images`, `/health`,
and `/readyz` stay reachable so operators can still read state and stop
work. The drain window and force-cleanup behavior are backend-internal.

## See Also

- [Running cards](running-cards.md) - the user-facing view: Run Auto and Run
  HITL, guardrails, mob, PR gates, verify, status badges.
- [Model selection](model-selection.md) - the model rows, the model list and
  the blacklist behind the `selection` payload.
- [API reference](api-reference.md#worker--backend-endpoints) - the REST
  surface the web UI calls, plus the chat endpoints.
- [Architecture](architecture.md) - component responsibilities and the full
  trust model.
- [Agent workflow](agent-workflow.md) - how the in-container worker engages
  task skills, reports usage, and grounds on the repo.
- [Configuration](configuration.md) and [authentication](authentication.md).
- The `contextmatrix-agent` and `contextmatrix-chat` repositories: backend
  internals and their `serve.yaml.example`.
