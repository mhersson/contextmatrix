# Configuration

How ContextMatrix finds its config file, which fields it needs to start, how
`CONTEXTMATRIX_*` environment variables override them, and where the server
keeps its state on disk. `config.yaml.example` in the repo root is the
fully-commented reference for every field; this page covers the rules around it.

## Install the config directory

The config directory is `$XDG_CONFIG_HOME/contextmatrix` when
`XDG_CONFIG_HOME` is set, otherwise `~/.config/contextmatrix`. Copy
`config.yaml.example` there as `config.yaml` and `workflow-skills/` next to it,
or let [contextmatrix-setup](https://github.com/mhersson/contextmatrix-setup)
manage the whole stack. Workflow skills default to `<config-dir>/workflow-skills/`
(`workflow_skills_dir` overrides).

## `contextmatrix config`

| Command                              | Effect                                                                                                                        |
| ------------------------------------ | ----------------------------------------------------------------------------------------------------------------------------- |
| `contextmatrix config defaults`      | Print the complete default configuration as YAML: every key the loader accepts. Backends are present and disabled; host-dependent paths are empty. Reads nothing. |
| `contextmatrix config validate FILE` | Load `FILE` exactly as the server would (env overrides included). Exit 0 when the server would start, else print the first error and exit 1. A missing `FILE` is an error here, unlike `-config`, which falls back to defaults plus env overrides. |

`contextmatrix-setup` uses both: `defaults` is its schema, so it adds keys you
are missing and removes keys that no longer exist. Renaming a key upstream
therefore drops the user's old value at the next update; prefer adding the new
key and reading the old one for a release when a rename is unavoidable.

Two keys are exceptions to that merge rule. `backends.agent.enabled`,
`backends.chat.enabled` and `backends.architect.enabled` print as `false` so the backend key sets are visible,
but an omitted `enabled` means the backend is enabled, so a merge must never
add `enabled: false` on the schema's word alone. And `boards` prints only the
single mapping form, while the loader also accepts a list of named repos, so a
user file holding a list must have each entry merged against the mapping form
rather than the whole list replaced by it.

## Config file discovery

| Order | Source                                        | Rule                                                                                   |
| ----- | --------------------------------------------- | -------------------------------------------------------------------------------------- |
| 1     | `-config PATH`                                | Used when given. A missing file at PATH is not an error: the server runs on defaults plus env overrides |
| 2     | `$XDG_CONFIG_HOME/contextmatrix/config.yaml`  | Checked only when `XDG_CONFIG_HOME` is set                                             |
| 3     | `~/.config/contextmatrix/config.yaml`         | Checked when `XDG_CONFIG_HOME` is unset                                                |

With no flag and no file in the XDG location the server logs
`no config file found; use -config to specify a path` and exits 1.

YAML decoding is strict: an unknown key fails startup with a `parse config`
error naming the field. Three retired keys still decode so existing configs
load: `cors_origin`, `mob.max_rounds` and the `best_of_n` block (and the
`CONTEXTMATRIX_CORS_ORIGIN`, `CONTEXTMATRIX_MOB_MAX_ROUNDS` and
`CONTEXTMATRIX_BEST_OF_N_MAX_CANDIDATES`, `_DEFAULT_CANDIDATES` and
`_OUTCOME_FLOOR` env vars). They have no effect and log a startup warning;
delete them. `mob.default_rounds` and `mob.checkpoint_rounds` accept 1..5
directly.

Containers use rule 1 with a path that does not exist and configure
everything through environment variables. Defaults resolved relative to the
config file (`<config-dir>`) land beside that path, so point it into a writable
volume (see
[Deployment example](deployment-example.md)).

## Minimal config

```yaml
port: 8080
mcp_api_key: "" # Bearer token for /mcp; set it for anything beyond localhost

boards:
  dir: ~/contextmatrix-boards # created and git-initialised on first start

github: # required: auth_mode must be "app" or "pat"
  auth_mode: pat
  pat:
    token: github_pat_... # or CONTEXTMATRIX_GITHUB_PAT_TOKEN
```

The `github` block is required at startup: `auth_mode` must be `app` or `pat`,
and the config is rejected without it. `app` needs `app_id`,
`installation_id` and `private_key_path`; `pat` needs a non-empty `token`.
ContextMatrix is the GitHub token authority for its consumers - the git
tokens it hands to workers for card runs and chats, branch listing, issue
import and the boards remote - so a server without a provider could not run
cards. Making the block optional would mean a nil provider at every consumer.
For a first start, set `auth_mode: pat` with a token. The token is minted only
when one of those consumers needs it. See
[GitHub auth setup](github-auth-setup.md).

`auth.mode` defaults to `multi` (login required). Set `auth.mode: none` for
a zero-login laptop install. See [Authentication](authentication.md).

## Environment overrides

Every scalar field has a `CONTEXTMATRIX_*` override; env wins over the file,
which wins over built-in defaults. The name is the YAML path upper-cased
with `.` replaced by `_`:

| YAML path                               | Env var                                             |
| --------------------------------------- | --------------------------------------------------- |
| `port`                                  | `CONTEXTMATRIX_PORT`                                |
| `boards.git_auto_push`                  | `CONTEXTMATRIX_BOARDS_GIT_AUTO_PUSH`                |
| `auth.session_idle_ttl`                 | `CONTEXTMATRIX_AUTH_SESSION_IDLE_TTL`               |
| `github.issue_importing.sync_interval`  | `CONTEXTMATRIX_GITHUB_ISSUE_IMPORTING_SYNC_INTERVAL` |
| `jira.site_url`                         | `CONTEXTMATRIX_JIRA_SITE_URL`                       |
| `jira.api_base_url`                     | `CONTEXTMATRIX_JIRA_API_BASE_URL`                   |
| `jira.auth_mode`                        | `CONTEXTMATRIX_JIRA_AUTH_MODE`                      |
| `jira.email`                            | `CONTEXTMATRIX_JIRA_EMAIL`                          |
| `jira.token`                            | `CONTEXTMATRIX_JIRA_TOKEN`                          |
| `jira.writeback.enabled`                | `CONTEXTMATRIX_JIRA_WRITEBACK_ENABLED`              |
| `claude_code.oauth_token`               | `CONTEXTMATRIX_CLAUDE_CODE_OAUTH_TOKEN`             |
| `claude_code.backends`                  | `CONTEXTMATRIX_CLAUDE_CODE_BACKENDS`                |
| `claude_code.default_model`             | `CONTEXTMATRIX_CLAUDE_CODE_DEFAULT_MODEL`           |
| `claude_code.effort`                    | `CONTEXTMATRIX_CLAUDE_CODE_EFFORT`                  |
| `instance.id`                           | `CONTEXTMATRIX_INSTANCE_ID`                         |
| `knowledge.log_path`                    | `CONTEXTMATRIX_KNOWLEDGE_LOG_PATH`                  |

Exceptions to the rule:

| YAML path                        | Env var                                    | Note                                      |
| -------------------------------- | ------------------------------------------ | ----------------------------------------- |
| `backends.<name>.<field>`        | `CONTEXTMATRIX_BACKEND_<NAME>_<FIELD>`     | Singular `BACKEND`; NAME is `AGENT`, `CHAT` or `ARCHITECT` |
| `github.app.app_id`              | `CONTEXTMATRIX_GITHUB_APP_ID`              | No `APP_` segment                         |
| `github.app.installation_id`     | `CONTEXTMATRIX_GITHUB_INSTALLATION_ID`     | No `APP_` segment                         |
| `github.app.private_key_path`    | `CONTEXTMATRIX_GITHUB_PRIVATE_KEY_PATH`    | No `APP_` segment                         |
| `backends.agent.model_allowlist` | `CONTEXTMATRIX_BACKEND_AGENT_MODEL_ALLOWLIST` | Comma-separated list                   |

`CONTEXTMATRIX_CLAUDE_CODE_BACKENDS` takes a comma-separated list.

`claude_code.default_model` takes a Claude Code alias (`opus`, `sonnet`,
`haiku`, `fable`) or a canonical Claude Code model ID such as
`claude-sonnet-5-5`. Older ContextMatrix binaries accept only a canonical ID
and refuse to start with an alias there, so keep a canonical ID in a config an
older binary also reads.

Booleans accept `true`, `false`, `1`, `0`. A malformed boolean, integer, or
chat duration is logged and ignored, keeping the file value; other malformed
values fail validation at startup.

No env override exists for `stalled_check_interval`, `token_costs`,
`chat.resume_budget_tokens`, `chat.rehydration_timeout`, `mob.guests`,
`knowledge.providers`,
`backends.agent.favorites`, `model_priors`, `jira.project_map`,
`jira.writeback.status_targets`, or the list form of `boards`. `CONTEXTMATRIX_BOARDS_*` applies to the single-repo form only;
setting one while `boards` is a list is a startup error.

## Command line

| Command                                                       | Purpose                                                          |
| ------------------------------------------------------------- | ---------------------------------------------------------------- |
| `contextmatrix`                                               | Run the server; config discovered as above                       |
| `contextmatrix -config PATH`                                  | Run with an explicit config file                                 |
| `contextmatrix auth reset-admin [--config PATH] <username>`   | Print a one-time password-reset link for a locked-out admin      |
| `contextmatrix auth rotate-master-key [--config PATH]`        | Re-encrypt the credential pool under a fresh master key          |

The `auth` subcommands run on the host against `auth.db`, require
`auth.mode: multi`, and take flags before the username. Details in
[Authentication](authentication.md#operator-escape-hatches). There is no
version flag; the build version is served in `GET /api/app/config`.

## Directories and stores

`<state>` below is `$XDG_STATE_HOME/contextmatrix`, or
`~/.local/state/contextmatrix` when `XDG_STATE_HOME` is unset. Tilde
expansion applies to every path field.

| Path                    | Config key / env                                                | Default                          | Holds                                                                      |
| ----------------------- | --------------------------------------------------------------- | -------------------------------- | -------------------------------------------------------------------------- |
| Boards repository       | `boards.dir` / `CONTEXTMATRIX_BOARDS_DIR`                       | required                         | Cards and `.board.yaml` files. Created and `git init`ed when missing; cloned when `git_clone_on_empty` and `git_remote_url` are set |
| Workflow skills         | `workflow_skills_dir` / `CONTEXTMATRIX_WORKFLOW_SKILLS_DIR`     | `<config-dir>/workflow-skills`   | Lifecycle skills the MCP server hands to agents as prompts                 |
| Task skills             | `task_skills.dir` / `CONTEXTMATRIX_TASK_SKILLS_DIR`             | `<config-dir>/task-skills`       | Operator skills repo mounted into worker containers; git-initialised when missing |
| Auth store              | `auth.db_path` / `CONTEXTMATRIX_AUTH_DB_PATH`                   | `<state>/auth.db`                | Users, sessions, one-time tokens, credential pool (`multi` mode only)      |
| Master key              | `auth.master_key_file` / `CONTEXTMATRIX_AUTH_MASTER_KEY_FILE`   | `<state>/master.key`             | Hex 32-byte key encrypting pool secrets; auto-generated 0600 with a warning |
| Image store             | `images.db_path` / `CONTEXTMATRIX_IMAGES_DB_PATH`               | `<state>/images.db`              | Pasted images for private boards repos and project-less uploads            |
| Operational store       | `op_store.db_path` / `CONTEXTMATRIX_OP_STORE_DB_PATH`           | `<state>/ops.db`                 | Tables: `chat_sessions`, `chat_messages`, `chat_cost_archive`, `model_blacklist`, `selector_ladder`, `selector_headroom`, `jira_writeback` (Jira writeback outbox), `llm_channel` (the LLM channel mode), `card_run_modes` (each card's last run: its mode and [launch facts](sentinel.md#the-run-row)), `subscription_usage` (newest subscription window readings), `card_park_resets` (usage-limit reset times of parked cards), `sentinel_settings` (Sentinel's switches, caps and threshold), `sentinel_heals`, `sentinel_findings`, `sentinel_spend` and `sentinel_standing_prs` (Sentinel's [heal records](sentinel.md#heal-records)), `playbook_pins` (per-user playbook pins) and `model_rows` (the global and per-project model rows, per channel and role). A database an older binary wrote may also hold `model_outcomes`, which nothing reads and nothing drops. Schema v6; an older binary refuses a newer database |
| Instance id             | `instance.id` / `CONTEXTMATRIX_INSTANCE_ID`                     | `<state>/instance_id`            | Generated `<hostname>-<6 hex>`; identifies this server on a shared boards repo |
| Knowledge audit log     | `knowledge.log_path` / `CONTEXTMATRIX_KNOWLEDGE_LOG_PATH`       | `<state>/knowledge.log`          | One JSON line per knowledge-provider call; written only when `knowledge.providers` is set; 0600, rotated at 10 MiB keeping 3 |

`<config-dir>` means the directory holding the loaded config file, so
`-config /etc/contextmatrix/config.yaml` puts the skill defaults under
`/etc/contextmatrix/`. Workflow skills and task skills are two different
systems; see [Agent workflow](agent-workflow.md).

The selector tier ladders have no config key on either side: they are edited
on the Model selection admin page, stored in the operational store, and sent
to the agent with every run. See
[model selection](model-selection.md#tiers-are-quality-floors-not-buckets).

The `knowledge` block and the audit log's line format are described in
[Knowledge providers](knowledge.md).

## Token cost rates

`token_costs` maps a model slug to USD-per-token rates (`prompt`,
`completion`, optional `cache_read` and `cache_write`) used for card cost
reporting. When `llm_endpoint.type` is `openai`, rates are filled from the
endpoint catalog and hand-listed entries act as overrides. A model the
gateway serves without usable pricing is priced from the Artificial Analysis
list price when the selection catalog is configured and AA scores the
model's family, and from `token_costs` only when that is missing too; the
selector prices its candidates in the same order (see [model
selection](model-selection.md#endpoint-pricing)). The list price supersedes
a `token_costs` row matched by the vendor-stripped name or a gateway alias;
to keep a hand-maintained rate for such a model, key the entry on the exact
name usage reports carry for it: the served slug on OpenRouter, the name the
gateway echoes in completions on an `openai` endpoint (the card's models-used
list shows it). That row wins over the catalog for billing on every cost
path. Missing cache
rates derive as prompt x 0.10 (read) and prompt x 1.25 (write); a 0 means
unset, so a free cache rate cannot be expressed. Config file only.

## Troubleshooting

- **`no config file found; use -config to specify a path`** - copy
  `config.yaml.example` into the config directory, or pass `-config`.
- **`github.auth_mode is required`** or
  **`github.app.app_id is required when github.auth_mode is "app"`** - the
  installed template ships an `app` block with zero ids. Fill it in, or switch
  to `auth_mode: pat` with a token.
- **`boards.dir is required`** - set it in the file or via
  `CONTEXTMATRIX_BOARDS_DIR`.
- **Boards directory is not a git repository** - not an error: the server
  initialises one. A `shared: true` entry whose clone has no `origin` refuses
  to start; clone it with `git_clone_on_empty` or add the remote by hand.
- **MCP connection refused or 401** - check the server is running and the
  port matches. When `mcp_api_key` is set, every request needs
  `Authorization: Bearer <key>`; all failures return the same
  `{"error":"unauthorized"}`. See [MCP](mcp.md).
- **`pattern all:dist: no matching files found`** - the Go embed needs
  `web/dist`. Run `make test` (stubs it) or `make build` (builds it).
- **`make build`, `make test-frontend` or `make lint-frontend` fail with a
  missing `vite` or `eslint`** - run `make install-frontend` to populate
  `web/node_modules`.

## See also

- [Authentication](authentication.md) - `auth.mode`, bootstrap, credential pool
- [GitHub auth setup](github-auth-setup.md) - the `github` block end to end
- [GitHub issue import](github-issue-import.md) - `github.issue_importing.*`
- [Jira import](jira-import.md) - `jira.*`
- [Knowledge providers](knowledge.md) - `knowledge.*` and the audit log
- [Shared boards](shared-boards.md) - the `boards` list form and `shared: true`
- [Remote execution](remote-execution.md) - the `backends` block, and the
  `claude_code` block in
  [Claude Code subscription mode](remote-execution.md#claude-code-subscription-mode)
- [Deployment example](deployment-example.md) - env-only container config
- [Architecture](architecture.md#file-layout) - on-disk layout of a boards repo
