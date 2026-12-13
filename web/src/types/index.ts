import type { Palette } from '../lib/palettes';

export interface Source {
  system: string;
  external_id: string;
  external_url: string;
}

export interface ActivityEntry {
  agent: string;
  ts: string;
  action: string;
  message: string;
}

export interface Card {
  id: string;
  title: string;
  project: string;
  type: string;
  state: string;
  priority: string;
  assigned_agent?: string;
  assignee?: string;
  last_heartbeat?: string;
  /** Instance that granted the claim (shared boards). Absent on private boards and legacy claims. */
  claimed_via?: string;
  claimed_at?: string;
  claim_epoch?: number;
  parent?: string;
  subtasks?: string[];
  depends_on?: string[];
  dependencies_met?: boolean;
  /** depends_on ids that are not done; server-computed, absent when met. */
  blocked_by?: string[];
  context?: string[];
  labels?: string[];
  source?: Source;
  vetted?: boolean;
  custom?: Record<string, unknown>;
  autonomous?: boolean;
  model_orchestrator?: string;
  model_coder?: string;
  model_reviewer?: string;
  sentinel?: SentinelMark;
  /** Mob discussion seats: 0/absent = off, 2..mob_max_participants = on. */
  mob_participants?: number;
  /** When true, ignore cost and pick the most capable model in the card's tier. */
  max_capability?: boolean;
  /** Phases that convene a discussion (subset of plan/review/execute). */
  mob_phases?: string[];
  /** Guest names from the server's mob.guests registry. */
  mob_guests?: string[];
  phase?: string;
  create_pr?: boolean;
  await_ci?: boolean;
  await_copilot_review?: boolean;
  merge_pr?: boolean;
  branch_name?: string;
  base_branch?: string;
  pr_url?: string;
  review_attempts?: number;
  worker_status?: 'queued' | 'running' | 'failed' | 'killed' | 'parked';
  /** RFC 3339 reset time of the usage limit that parked the run; present only while parked. */
  park_resets_at?: string;
  created: string;
  updated: string;
  activity_log?: ActivityEntry[];
  token_usage?: TokenUsage;
  usage_breakdown?: UsageBucket[];
  /** Summed estimated cost of direct subtasks. Computed on read; absent when zero. */
  subtask_cost_usd?: number;
  /** True when any direct subtask holds an estimated bucket, older subscription buckets included. */
  subtask_cost_has_estimates?: boolean;
  /** True when any direct subtask holds usage with no price, which subtask_cost_usd leaves out. */
  subtask_cost_has_unpriced?: boolean;
  /** Each direct subtask's usage buckets, in card-id order. Computed on read; absent when no subtask has usage. */
  subtask_usage?: SubtaskUsage[];
  /** IDs of playbooks holding a card entry for this card. Computed on read. */
  in_playbooks?: string[];
  /** Computed on read: the runnable playbook that owns this card's settings. */
  playbook_lock?: CardPlaybookLock;
  body: string;
  // skills uses three-state semantics (matching the backend):
  //   undefined / null - use project default (or full set if project default is null)
  //   []               - mount no skills for this card
  //   [name, ...]      - constrain to listed skills
  skills?: string[] | null;
}

export interface TaskSkillSummary {
  name: string;
  description: string;
}

export interface TokenUsage {
  prompt_tokens: number;
  completion_tokens: number;
  cache_read_tokens?: number;
  cache_creation_tokens?: number;
  estimated_cost_usd: number;
}

export interface UsageBucket {
  agent: string;
  model: string;
  /** Orchestrator role the spend served (plan|execute|judge|document|review|gates). Absent before roles existed. */
  role?: string;
  /** Step words beyond the primary phase call that fed this bucket (mob_seat, gate, ...), sorted. */
  steps?: string[];
  prompt_tokens: number;
  completion_tokens: number;
  cache_read_tokens?: number;
  cache_creation_tokens?: number;
  cost_usd: number;
  /** `none` when nothing priced the usage: an unpriced bucket, or a subscription report without Claude Code's figure. */
  cost_source: 'actual' | 'estimated' | 'none';
  counts_source?: 'collector' | 'self';
  /**
   * "subscription" for flat-rate Claude subscription usage, API-equivalent and not billed; "unpriced" for metered
   * usage with neither a provider cost nor a known price, held at $0 outside the card's total; absent for
   * priced metered usage.
   */
  cost_basis?: 'subscription' | 'unpriced';
}

export interface SubtaskUsage {
  card_id: string;
  buckets: UsageBucket[];
}

export interface GitHubImportConfig {
  import_issues: boolean;
  owner?: string;
  repo?: string;
  card_type?: string;
  default_priority?: string;
  labels?: string[];
}

/**
 * Project-level create-time defaults for a card's automation fields
 * (`.board.yaml` `card_defaults`). Every field is optional on the wire;
 * `create_pr` absent means the built-in `true`. Absent block = built-ins.
 */
export interface CardDefaults {
  autonomous?: boolean;
  max_capability?: boolean;
  mob_participants?: number;
  mob_phases?: string[];
  create_pr?: boolean;
  await_ci?: boolean;
  await_copilot_review?: boolean;
}

export interface ProjectConfig {
  name: string;
  display_name?: string;
  prefix: string;
  next_id: number;
  repo?: string;
  /** Boards repo the server stamps this project with on every read (the entry's configured name, boards for the map form); optional only for compatibility with older servers. */
  boards_repo?: string;
  states: string[];
  types: string[];
  priorities: string[];
  transitions: Record<string, string[]>;
  remote_execution?: {
    worker_image?: string;
    chat_worker_image?: string;
  };
  /**
   * Operator-declared verify gate every card inherits unless it overrides.
   * command is a shell string the agent runs; timeout_seconds bounds it
   * (0 = agent default); env passes through container env var names only.
   */
  verify?: {
    command?: string;
    timeout_seconds?: number;
    env?: string[];
  };
  card_defaults?: CardDefaults;
  github?: GitHubImportConfig;
  templates?: Record<string, string>;
  // default_skills uses three-state semantics:
  //   undefined / null - mount the full task-skills set for cards that don't override
  //   []               - mount no skills (cards override per-card if needed)
  //   [name, ...]      - constrain cards to listed skills
  default_skills?: string[] | null;
  /**
   * Reference-only instance credential-pool entry name (multi-user mode).
   * Empty/absent means the instance `github.*` config default applies.
   */
  github_credential?: string;
  knowledge_provider?: string;
  knowledge_scope?: string;
  /** Proof-of-concept project: agent runs get one generic reviewer and main-behaviour tests. Absent = false. */
  poc?: boolean;
}

export type SortMode = 'recent' | 'id-asc' | 'id-desc' | 'priority' | 'type' | 'manual';

export interface CardFilter {
  state?: string;
  type?: string;
  priority?: string;
  agent?: string;
  label?: string;
  parent?: string;
  external_id?: string;
  vetted?: boolean;
  autonomous?: boolean;
  worker_status?: string;
  assignee?: string;
}

export interface APIError {
  error: string;
  code: string;
  details?: string;
}

export type EventType =
  | 'card.created'
  | 'card.updated'
  | 'card.deleted'
  | 'card.state_changed'
  | 'card.claimed'
  | 'card.released'
  | 'card.stalled'
  | 'card.log_added'
  | 'card.usage_reported'
  | 'claim.lost'
  | 'project.created'
  | 'project.updated'
  | 'project.deleted'
  | 'sync.started'
  | 'sync.completed'
  | 'sync.conflict'
  | 'sync.error'
  | 'worker.triggered'
  | 'worker.started'
  | 'worker.failed'
  | 'worker.killed'
  | 'worker.parked'
  | 'playbook.created'
  | 'playbook.updated'
  | 'playbook.deleted'
  | 'jira_import.progress'
  | 'jira_import.done'
  | 'llm_channel.changed'
  | 'sentinel.changed';

export interface SyncResolution {
  path: string;
  card_id?: string;
  rule: string;
  detail?: string;
  old_id?: string;
  new_id?: string;
  at: string;
  trigger: string;
}

export interface SyncStatus {
  last_sync_time: string | null;
  last_sync_error?: string;
  syncing: boolean;
  enabled: boolean;
  /** Boards repo this status describes; every server with multi-repo support sets it. */
  repo?: string;
  shared?: boolean;
  remote_reachable?: boolean;
  last_remote_error?: string;
  unpushed_commits?: number;
  resolutions?: SyncResolution[];
  /** Shared boards only: pushes have failed for longer than the lease interval. */
  claims_at_risk?: boolean;
  push_failing_since?: string;
  /** Projects this repo holds under a name an earlier repo owns; on disk, syncing, not served. */
  hidden_projects?: string[];
}

/** One configured boards repository, in config order. */
export interface BoardsRepoInfo {
  name: string;
  shared: boolean;
}

/**
 * Resolve a project's boards_repo for grouping: unknown or absent names fall
 * back to the first configured repo so the project stays visible.
 */
export function boardsRepoName(
  boardsRepo: string | undefined,
  boardsRepos: BoardsRepoInfo[],
): string | undefined {
  if (boardsRepos.length === 0) return boardsRepo;
  if (boardsRepo !== undefined && boardsRepos.some((r) => r.name === boardsRepo)) {
    return boardsRepo;
  }
  return boardsRepos[0].name;
}

export interface BoardEvent {
  type: EventType;
  project: string;
  card_id: string;
  agent?: string;
  timestamp: string;
  data?: Record<string, unknown>;
}

export interface CreateCardInput {
  title: string;
  type: string;
  priority?: string;
  labels?: string[];
  parent?: string;
  body?: string;
  source?: Source;
  autonomous?: boolean;
  model_orchestrator?: string;
  model_coder?: string;
  model_reviewer?: string;
  max_capability?: boolean;
  mob_participants?: number;
  mob_phases?: string[];
  mob_guests?: string[];
  create_pr?: boolean;
  await_ci?: boolean;
  await_copilot_review?: boolean;
  merge_pr?: boolean;
  base_branch?: string;
  skills?: string[] | null;
  assignee?: string;
}

export interface PatchCardInput {
  title?: string;
  type?: string;
  state?: string;
  priority?: string;
  labels?: string[];
  body?: string;
  autonomous?: boolean;
  model_orchestrator?: string;
  model_coder?: string;
  model_reviewer?: string;
  max_capability?: boolean;
  mob_participants?: number;
  mob_phases?: string[];
  mob_guests?: string[];
  create_pr?: boolean;
  await_ci?: boolean;
  await_copilot_review?: boolean;
  merge_pr?: boolean;
  base_branch?: string;
  vetted?: boolean;
  // skills: explicit list (or empty) goes here; pure JSON cannot
  // distinguish absent from null, so use skills_clear to express
  // "set back to nil so the project default applies".
  skills?: string[] | null;
  skills_clear?: boolean;
  assignee?: string;
  depends_on?: string[];
}

export interface ActiveAgent {
  agent_id: string;
  card_id: string;
  card_title: string;
  since: string;
  last_heartbeat: string;
}

export interface ModelCost {
  model: string;
  prompt_tokens: number;
  completion_tokens: number;
  estimated_cost_usd: number;
  card_count: number;
  /** True when any card folded into this row carries a cost estimated from a known price. */
  has_estimates?: boolean;
  /** True when the row includes usage with no price: its tokens count, its cost is 0. */
  has_unpriced?: boolean;
  /** True when the row includes subscription usage (API-equivalent cost, not billed); a row can mix both bases. */
  subscription?: boolean;
}

export interface CardCost {
  card_id: string;
  card_title: string;
  assigned_agent?: string;
  prompt_tokens: number;
  completion_tokens: number;
  estimated_cost_usd: number;
  /** True when this card, or any subtask folded into it, carries a cost estimated from a known price. */
  has_estimates?: boolean;
  /** True when this card, or any subtask folded into it, has usage with no price, which estimated_cost_usd leaves out. */
  has_unpriced?: boolean;
  /** The part of estimated_cost_usd that is API-equivalent subscription cost, not billed. */
  subscription_cost_usd?: number;
}

export interface MetricSeries {
  active_agents: number[];
  in_flight: number[];
  stalled: number[];
  shipped: number[];
  in_flight_parents: number[];
  stalled_parents: number[];
  shipped_parents: number[];
}

export interface DashboardData {
  state_counts: Record<string, number>;
  state_counts_parents: Record<string, number>;
  active_agents: ActiveAgent[];
  total_cost_usd: number;
  /** The part of total_cost_usd that is API-equivalent subscription cost, not billed. */
  total_subscription_cost_usd?: number;
  /** True when any card contributing to total_cost_usd carries a cost estimated from a known price. */
  total_cost_has_estimates?: boolean;
  /** True when any card contributing to total_cost_usd has usage with no price, which the total leaves out. */
  total_cost_has_unpriced?: boolean;
  total_cost_usd_last_30d?: number;
  /** True when any card contributing to total_cost_usd_last_30d carries a cost estimated from a known price. */
  total_cost_has_estimates_last_30d?: boolean;
  /** total_cost_has_unpriced over the cards in total_cost_usd_last_30d. */
  total_cost_has_unpriced_last_30d?: boolean;
  total_cost_usd_prior_30d?: number;
  cost_series_30d?: number[];
  cards_completed_today: number;
  cards_completed_today_parents: number;
  cards_completed_last_7d: number;
  cards_completed_last_7d_parents: number;
  cards_completed_prior_7d: number;
  cards_completed_prior_7d_parents: number;
  metric_series: MetricSeries;
  /** Cost rollups restricted to cards updated in the last-30d window. */
  model_costs_30d?: ModelCost[];
  card_costs_30d?: CardCost[];
  // Server-wide chat cost aggregates (not per-project; cached 30s server-side).
  chat_cost_usd_last_30d?: number;
  chat_cost_usd_prior_30d?: number;
  chat_cost_series_30d?: number[];
  /** The part of chat_cost_usd_last_30d that is API-equivalent subscription cost, not billed. */
  chat_subscription_cost_usd?: number;
  /** True when a session in chat_cost_usd_last_30d had usage with no price, which the figure leaves out. */
  chat_cost_has_unpriced_last_30d?: boolean;
}

export interface ActivityFeedEntry {
  agent: string;
  action: string;
  message?: string;
  card_id: string;
  ts: string;
}

export interface ActivityFeedResponse {
  items: ActivityFeedEntry[];
}

export type AboutComponentName = 'contextmatrix' | 'agent' | 'chat' | 'architect';
export type AboutStatus = 'running' | 'connected' | 'unreachable';

export interface BuildChange {
  number: number;
  kind: string;
  title: string;
  merged_at: string;
}

export interface BuildInfo {
  version?: string;
  commit?: string;
  build_time?: string;
  changes: BuildChange[] | null;
}

export interface AboutComponent {
  name: AboutComponentName;
  status: AboutStatus;
  build?: BuildInfo;
  worker_image_revision?: string;
}

/** GET /api/about. */
export interface AboutResponse {
  components: AboutComponent[];
}

export interface BackendHealth {
  ok: boolean;
  running_containers: number;
  max_concurrent: number;
}

/** One worker image on a backend's node, from GET /api/backends/{backend}/images. */
export interface BackendImageEntry {
  /** Repo tags that matched the backend's image_list_filters. */
  tags: string[];
  digests?: string[];
  /** Image creation time, unix seconds. */
  created?: number;
  /** Image size in bytes. */
  size?: number;
}

export interface BackendImagesResponse {
  ok: boolean;
  images: BackendImageEntry[];
}

export interface CreateProjectInput {
  name: string;
  display_name?: string;
  prefix: string;
  repo?: string;
  /** Boards repo to create the project in; sent when the instance has more than one boards repo, otherwise the server uses the only one. */
  boards_repo?: string;
  states: string[];
  types: string[];
  priorities: string[];
  transitions: Record<string, string[]>;
}

export interface UpdateProjectInput {
  repo?: string;
  states: string[];
  types: string[];
  priorities: string[];
  transitions: Record<string, string[]>;
  github?: GitHubImportConfig;
  default_skills?: string[] | null;
  /**
   * Pointer-application semantics on the server: key omitted (undefined)
   * preserves the current binding; "" clears it back to the instance
   * default; a name sets/replaces it (422 if unknown, multi mode only).
   */
  github_credential?: string;
  /** Pointer semantics like github_credential: omitted preserves, "" clears, a name sets. */
  knowledge_provider?: string;
  knowledge_scope?: string;
  /**
   * Field-level merge on the server: the whole object omitted preserves the
   * current config; each subfield present is applied (worker_image "" clears
   * the image). Sent only when the operator touched the section - see
   * ProjectSettings.handleSave.
   */
  remote_execution?: {
    worker_image?: string;
    chat_worker_image?: string;
  };
  /**
   * Replace-whole-struct on the server: the object omitted preserves the
   * current config; a present object replaces it (a zero-value object clears
   * it). Send only when the value changed from the loaded config.
   */
  verify?: {
    command?: string;
    timeout_seconds?: number;
    env?: string[];
  };
  /**
   * Replace-whole-struct on the server like verify: omitted preserves, a
   * present object replaces (built-in values clear it). Send only when the
   * value changed from the loaded config.
   */
  card_defaults?: CardDefaults;
  /**
   * Omitted preserves the flag; true or false sets it. Send only when it
   * changed, and send false explicitly - omitting it never switches it off.
   */
  poc?: boolean;
}

export interface StopAllResponse {
  affected_cards: string[];
}

export type WorkerStatus = NonNullable<Card['worker_status']>;

export type LogEntryType =
  | 'text'
  | 'thinking'
  | 'tool_call'
  | 'tool_result'
  | 'stderr'
  | 'system'
  | 'user'
  | 'gap';

export interface LogEntry {
  ts: string;
  card_id: string;
  type: LogEntryType;
  content: string;
  /** Sequence number from server, used for gap detection. */
  seq?: number;
  /**
   * Speaker attribution for mob session discussion frames ("seat-1",
   * "guest-laptop", "moderator", "human"). Absent on ordinary
   * single-agent frames.
   */
  agent?: string;
  /**
   * The model backing the speaker for mob session discussion frames
   * (e.g. "z-ai/glm-5.2"). Absent/empty on ordinary single-agent
   * frames and human participants. Rendered as a second pill on the
   * same line as the speaker chip (see SpeakerChip in ChatPanel).
   */
  model?: string;
  /** True when this message was produced during a chat-mode rehydration phase. */
  rehydration_phase?: boolean;
  /**
   * Structural marker for chat messages: "divider" for the "Context cleared"
   * row appended on Clear Context, "prompt" for an architect question or gate
   * whose content is a {text, prompt} JSON envelope, "marker" for a blueprint
   * stage divider (type system) or sheet reference (type text) whose content
   * is a {text, marker} JSON envelope, "round_chat" for a user message typed
   * in an open question round's chat box, "round_reply" for a user message
   * answering a round (hidden when its round is loaded, a plain message
   * otherwise), "command" for a user message that carries a command to the
   * architect (e.g. a cost cap change; never shown, answers no prompt),
   * "handoff" for a chat's system row whose content is a {title, need,
   * projects} JSON object, "handoff_need" for the user row that carries that
   * need into the blueprint. Empty / absent means a regular message. The
   * frontend matches on this rather than content strings so the rendering
   * rule is unambiguous and survives reloads.
   */
  kind?: string;
}

/** One answer in a question round (protocol RoundAnswer): option is 1-based; without it, text is the person's own answer. */
export interface RoundAnswer {
  number: number;
  option?: number;
  text?: string;
}

/** An assumption accepted, or turned into a question when accept is false (protocol AssumptionDecision). */
export interface AssumptionDecision {
  id: string;
  accept: boolean;
}

/** A question round's answers as the block sends them (protocol RoundReply); final is "Submit all". */
export interface RoundReply {
  prompt_id: string;
  answers?: RoundAnswer[];
  decisions?: AssumptionDecision[];
  final?: boolean;
}

/** What a chat send carries beside its content: a round's answers, or the prompt id of the open round a message is about. */
export type ChatSendExtra = { round: RoundReply } | { round_chat: string } | { mockup: MockupReply } | { handoff_need: true };

/** A reply to the mockup that waits for the person; settings are never sent on a skip. */
export interface MockupReply {
  prompt_id: string;
  revision: number;
  action: 'use' | 'skip' | 'chat';
  settings?: Record<string, string>;
}

export type AuthMode = 'multi' | 'none';

export interface AppConfig {
  theme: Palette;
  version: string;
  /**
   * Active auth mode: "multi" (login required) or "none" (single-tenant,
   * no auth). Absent on servers older than the multi-user rollout - treat
   * as "none". The slim pre-login shape (unauthenticated multi-mode
   * response) omits task_backend/favorites, hence both are optional below.
   */
  auth_mode?: AuthMode;
  /**
   * Active task-execution backend: "agent" (may be "" when no task backend
   * is configured). Drives which automation controls render.
   */
  task_backend?: string;
  /**
   * Whether a chat backend is configured. Drives the chat worker-image
   * picker in project settings. Full-payload-only, same posture as
   * task_backend.
   */
  chat_enabled?: boolean;
  /**
   * Whether an architect backend is configured. Drives the blueprint option
   * in the New Chat dialog. Full-payload-only, same posture as chat_enabled.
   */
  architect_enabled?: boolean;
  /** Whether Jira is configured (never probed); shows Import from Jira in the Playbooks tab toolbar. */
  jira_enabled?: boolean;
  /**
   * Operator-configured favorite model slugs per tier (key = tier name,
   * value = All slugs for that tier). Only present when the agent backend
   * has favorites configured. Tiers with only ByRole slugs are excluded.
   */
  favorites?: Record<string, string[]>;
  /**
   * Mob bounds and the guest registry NAMES for the card selector. Only
   * present on the full (post-login) payload - absent from the slim
   * pre-login multi-mode response, same as task_backend/favorites. Tokens
   * and URLs never reach the browser.
   */
  mob_max_participants?: number;
  mob_default_participants?: number;
  mob_guest_names?: string[];
  /** Configured knowledge provider names; omitted when none. */
  knowledge_providers?: string[];
  mob_execute_checkpoints?: boolean;
  /** This server's instance id on a shared boards repo; absent on private boards. */
  instance_id?: string;
  shared_boards?: boolean;
  /** Configured boards repositories in config order. */
  boards_repos?: BoardsRepoInfo[];
}

export interface SessionUser {
  username: string;
  display_name: string;
  is_admin: boolean;
}

/** One roster entry from GET /api/users, for assignee pickers. */
export interface UserSummary {
  username: string;
  display_name: string;
}

export interface TokenInfo {
  purpose: 'bootstrap' | 'invite' | 'reset';
  username: string;
}

export interface RedeemTokenInput {
  username?: string;
  display_name?: string;
  password: string;
}

// Admin - user and credential management (multi-user mode, admin-only).
export interface AdminUser {
  username: string;
  display_name: string;
  is_admin: boolean;
  disabled: boolean;
  has_password: boolean;
  last_login_at?: string;
}

export interface InviteInfo {
  token: string;
  purpose: 'invite' | 'reset';
  expires_at: string;
}

export interface CredentialInfo {
  name: string;
  kind: 'pat' | 'app';
  host: string;
  api_base_url: string;
  app_id: number;
  installation_id: number;
  created_by: string;
  disabled: boolean;
  created_at: string;
  updated_at: string;
  last_used_at?: string;
}

// Request-only input - carries the plaintext secret up to the server. Never
// mirrored back in CredentialInfo (the response type has no secret field).
export interface CreateCredentialInput {
  name: string;
  kind: 'pat' | 'app';
  host?: string;
  api_base_url?: string;
  app_id?: number;
  installation_id?: number;
  secret: string;
}

// Admin - blacklisted models (reported incapable by the agent backend).
// Timestamps are unix seconds.
export interface ModelBlacklistEntry {
  slug: string;
  reason: string;
  sample_card?: string;
  reported_by: string;
  first_seen: number;
  last_seen: number;
}

export interface ModelBlacklist {
  models: ModelBlacklistEntry[];
}

// Admin - selector tier ladders and the pick preview. Shapes mirror the
// /api/admin/selector/* endpoints; every tier is always present.
export type SelectorRole = 'coder' | 'reviewer';
export type SelectorTier = 'simple' | 'moderate' | 'complex' | 'critical';
export type TierBars = Record<SelectorTier, number>;
export type SelectorLadders = Record<SelectorRole, TierBars>;

export interface SelectorLaddersResponse {
  ladders: SelectorLadders;
  defaults: TierBars;
  /** The stored price headroom, or the built-in one when nothing is stored. */
  headroom: number;
  headroom_default: number;
  is_default: boolean;
  updated_at?: string;
}

/** Global LLM channel: the configured endpoint, or the Claude Code subscription. */
export type LLMChannel = 'endpoint' | 'claude_code';

export interface LLMChannelCounts {
  cards: number;
  chats: number;
  blueprints: number;
}

/** One subscription limit window: the newest reading a Claude Code run reported. */
export interface LLMChannelUsage {
  /** Vendor window name, e.g. "seven_day" or "five_hour". */
  window: string;
  /** Fraction used: 0.64 is 64%; above 1 during overage. */
  utilization: number;
  /** "allowed", "allowed_warning" or "rejected". */
  status: string;
  resets_at: string;
  seen_at: string;
  /** The window has reset since this reading. */
  stale: boolean;
}

/** Shape of GET /api/llm-channel and PUT /api/admin/llm-channel. */
export interface LLMChannelView {
  mode: LLMChannel;
  /** Both sides are configured. */
  switchable: boolean;
  endpoint: { type: string; label: string } | null;
  /** A Claude Code token is configured. */
  claude_code: boolean;
  /** Live work per mode; runs keep the mode they started with. */
  in_flight: Record<LLMChannel, LLMChannelCounts>;
  /** Backends not listed in `claude_code.backends`: they stay on the endpoint, or with none configured (`none`) cannot run. */
  exceptions: { backend: 'agent' | 'chat' | 'architect'; runs_on: 'endpoint' | 'none' }[];
  usage: LLMChannelUsage[];
  updated_at?: string;
  updated_by?: string;
}

export type SentinelState = 'off' | 'watching' | 'working' | 'paused' | 'not_running';

/** Sentinel's live status. `mode` is empty while it is off; `windows` is sent only on Claude Code. */
export interface SentinelStatus {
  enabled: boolean;
  state: SentinelState;
  reason?: string;
  mode: LLMChannel | '';
  healing: number;
  analysing: number;
  healed_today: number;
  spent_today_usd: number;
  /** Some of today's endpoint spend had no price: spent_today_usd leaves it out and the daily cap did not apply to it. */
  unpriced_today?: boolean;
  daily_cap_usd: number;
  headroom: number;
  windows?: Pick<LLMChannelUsage, 'window' | 'utilization'>[];
}

export interface SentinelSettings {
  enabled: boolean;
  healing: boolean;
  friction: boolean;
  ecosystem: boolean;
  daily_cap_usd: number;
  investigate_ceiling_usd: number;
  headroom: number;
  analyse_every_run: boolean;
  analyse_ceiling_usd: number;
}

/** Shape of GET /api/projects/{project}/cards/{id}/sentinel: the card's last run facts (null when this instance launched none), its heal and forward rows newest first, its friction findings, its run analyses newest first and the project's standing guidance PR (null when it has none). */
export interface SentinelCardView {
  run: SentinelRunView | null;
  heals: SentinelHealView[];
  findings: SentinelFindingView[];
  analyses: SentinelAnalysisView[];
  standing_pr: SentinelStandingPR | null;
  guidance_revision: SentinelGuidanceRevision | null;
}

export interface SentinelAnalysisView {
  id: number;
  run_id: string;
  stage: string;
  reason: string;
  spend_usd: number;
  /** The analysis had usage with no price, which spend_usd leaves out and the cost cap did not apply to. */
  unpriced?: boolean;
  created_at: string;
}

/** `state` is empty until CM's first GitHub read of the PR. */
export interface SentinelStandingPR {
  url: string;
  state: 'open' | 'changed_outside' | 'merged' | 'closed' | '';
  file: string;
  pushed_at: string;
}

/** The project's newest guidance revision when it ended without a push or an unchanged PR (`revision_failed`, `revision_stale` or `revision_refused`); `reason` says why. */
export interface SentinelGuidanceRevision {
  stage: 'revision_failed' | 'revision_stale' | 'revision_refused';
  reason: string;
  updated_at: string;
}

export interface SentinelVerify {
  command?: string;
  timeout_seconds?: number;
  env?: string[];
}

export interface SentinelChangeView {
  section_before: string;
  section_after: string;
  verify_before?: SentinelVerify;
  verify_after?: SentinelVerify;
  retired: string[];
  fresh: boolean;
}

/** One heal or forward row, newest first. `diagnosis` is empty until the investigation answers; `dropped` lists why vetting dropped the fix's section, empty when it did not. */
export interface SentinelHealView {
  id: number;
  kind: 'heal' | 'forward';
  cause: string;
  stage: string;
  reason: string;
  diagnosis: string;
  source_card?: string;
  change?: SentinelChangeView;
  dropped: string[];
  spend_usd: number;
  /** A charge of the heal had usage with no price, which spend_usd leaves out and the cost cap did not apply to. */
  unpriced?: boolean;
  created_at: string;
  updated_at: string;
}

export type SentinelFindingKind =
  | 'guidance'
  | 'code'
  | 'ecosystem'
  | 'card_advice'
  | 'project_verify'
  | 'hard_card';

export type SentinelFindingState =
  | 'queued'
  | 'pending'
  | 'proposed'
  | 'merged'
  | 'rejected'
  | 'duplicate'
  | 'dropped'
  | 'carded'
  | 'drafted'
  | 'blocked'
  | 'note'
  | 'held'
  | '';

/** `reason` says why a finding was dropped, a duplicate, rejected or blocked, or kept queued or held at the daily card limit; `output` is a friction card's ID, the standing PR's URL, or a drafted finding's new-issue link, empty when the viewer may not have it. */
export interface SentinelFindingView {
  id: number;
  state: SentinelFindingState;
  reason: string;
  output: string;
  /** The project an output card lives in; absent means the finding's own. */
  output_project?: string;
  kind: SentinelFindingKind;
  title: string;
  text: string;
  evidence: string;
  created_at: string;
}

export interface SentinelRunView {
  origin: 'rest' | 'mcp' | 'playbook' | 'sentinel';
  autonomous: boolean;
  attempts: number;
  max_attempts: number;
  started_at: string;
  stop_cause?: string;
  stopped_at?: string;
  human_stop: boolean;
}

/** Read-only mark on a card Sentinel touched. */
export interface SentinelMark {
  action: 'healing' | 'healed' | 'edited' | 'parked' | 'created' | 'analysing';
  label: string;
  /** True while Sentinel is acting on the card; the board tile animates the shield. */
  working?: boolean;
}

/** Shape of GET /api/sentinel and PUT /api/admin/sentinel. */
export interface SentinelInfo {
  status: SentinelStatus;
  settings: SentinelSettings;
  updated_at?: string;
  updated_by?: string;
}

/** Where a candidate's price came from; `aa` is the Artificial Analysis list price, shown when the gateway publishes none. */
export type SelectorPriceSource = 'gateway' | 'aa' | 'none' | '';

/** Whether a candidate's priors are AA scores or an operator model_priors entry. */
export type SelectorPriorSource = 'aa' | 'model_priors';

export interface SelectorCandidate {
  slug: string;
  creator: string;
  coder_prior: number;
  reviewer_prior: number;
  prompt_price_per_tok: number;
  completion_price_per_tok: number;
  context_window: number;
  price_source: SelectorPriceSource;
  /** The AA slug an automatic join scored the priors from; empty for a model_priors entry and for a served candidate on the OpenRouter leg. */
  scored_from: string;
  prior_source: SelectorPriorSource;
}

export interface SelectorFavoriteRule {
  tier: string;
  role?: string;
  models: string[];
}

/** The LLM channel mode whose catalog a selector response came from: the Claude Code catalog while card runs start on Claude Code, else the served one. */
export type SelectorCatalog = 'claude_code' | 'endpoint';

export interface SelectorCandidatesResponse {
  catalog: SelectorCatalog;
  candidates: SelectorCandidate[];
  favorites: SelectorFavoriteRule[];
  blacklist: string[];
  quality_floor: number;
  catalog_refreshed_at: string;
  /** llm_endpoint.reasoning_effort, the effort the gateway pins for its OpenAI models; empty when unset. */
  reasoning_effort: string;
  /** AA's intelligence_index_version; empty when AA sent none or the catalog has no AA data. */
  intelligence_index_version: string;
  /** AA rows with an intelligence index. */
  aa_scored_models: number;
  /** Gateway models with tool use (Claude Code catalog IDs for the claude_code catalog) joined to a scored AA row, before the allowlist and the floor; model_priors entries are not counted. */
  served_scored_models: number;
  /** The best AA score, the normalizer behind prior 1.00; 0 when there is none. */
  best_aa_score: number;
}

export type SelectorPickSource = 'auto' | 'favorite' | 'pinned' | 'capable-default';

export interface SelectorPick {
  model: string;
  context_window: number;
  role: SelectorRole;
  requested_tier: SelectorTier;
  /** Empty when the pick clears no rung (ok false). */
  met_tier: SelectorTier | '';
  requested_bar: number;
  prior: number;
  has_prior: boolean;
  source: SelectorPickSource;
  duplicate: boolean;
  ok: boolean;
  price_per_tok: number;
  price_source: SelectorPriceSource;
}

export interface SelectorPoolEntry {
  model: string;
  prior: number;
  price_per_tok: number;
  outcome: 'selected' | 'in-band' | 'out-of-band';
}

export interface SelectorFilteredOut {
  reason: string;
  models: string[];
}

export interface SelectorReport {
  rung: SelectorTier | '';
  bar: number;
  pool: SelectorPoolEntry[];
  filtered_out: SelectorFilteredOut[];
}

export interface SelectorPickReport {
  pick: SelectorPick;
  report: SelectorReport;
}

export interface SelectorSeat extends SelectorPickReport {
  walked: boolean;
}

export interface SelectorTierPreview {
  coder: SelectorPickReport;
  reviewer: SelectorPickReport;
  panel: SelectorSeat[];
}

export interface SelectorPreview {
  catalog: SelectorCatalog;
  tiers: Record<SelectorTier, SelectorTierPreview>;
}

export type ChatStatus = 'cold' | 'active' | 'warm-idle' | 'ending';

export type SessionKind = 'chat' | 'architect';

export interface ChatSession {
  id: string;
  title: string;
  project?: string;
  /** Session kind; absent on servers older than the architect backend (treat as 'chat'). */
  kind?: SessionKind;
  /** Architect autonomy mode; architect sessions only. */
  mode?: string;
  /** Architect cost cap in USD; architect sessions only. */
  cost_cap_usd?: number;
  /** Fixed at creation: the blueprint asks in plain language. */
  plain_language?: boolean;
  /** Fixed at creation: the blueprint is planned to run without waiting for a person. */
  unattended?: boolean;
  /** Blueprints started from a chat hand-off: the chat and the seq of its hand-off row. */
  origin_chat?: string;
  origin_seq?: number;
  status: ChatStatus;
  created_at: string;
  last_active: string;
  created_by: string;
  container_id?: string;
  workspace?: string[];
  model?: string;
  context_tokens?: number;
  context_tokens_updated_at?: string;
  rehydration_active?: boolean;
  // Token counters and cost - cumulative totals from all usage frames.
  prompt_tokens?: number;
  completion_tokens?: number;
  cache_read_tokens?: number;
  cache_creation_tokens?: number;
  /** Running total in USD. Precision floor ~$0.0001. */
  estimated_cost_usd?: number;
  /** The part of estimated_cost_usd that is API-equivalent subscription cost, not billed. */
  subscription_cost_usd?: number;
  /** Once set, never cleared: the session had usage with no price, which its cost (spent_usd for a blueprint) leaves out. */
  has_unpriced?: boolean;
  /** The LLM channel the session runs on: set at creation and at every cold open, kept while live. */
  llm_channel?: LLMChannel;
  /** Pinned sessions stay in the sidebar; omitted when false. */
  pinned?: boolean;
  /** Architect sessions only: the spend CM recorded from the architect; absent until recorded (0 is a recorded 0). */
  spent_usd?: number;
  /** True while a turn is in flight for this session. In-memory server state. */
  assistant_working?: boolean;
  /** RFC3339 UTC start of the in-flight turn. Absent when not working. */
  assistant_working_since?: string;
}

export interface ChatMessage {
  id: number;
  session_id: string;
  seq: number;
  role: string;
  content: string;
  created_at: string;
  rehydration_phase?: boolean;
  /** Structural marker (e.g. "divider"). See LogEntry.kind. */
  kind?: string;
}

export interface ChatModel {
  id: string;
  label: string;
  max_tokens: number;
  /** Present with true when the slug is on the ops.db model blacklist. */
  blacklisted?: boolean;
  /**
   * Endpoint channel only: present with true when CM has no price for the
   * model, so a blueprint cap cannot stop a run while it works; the next run
   * does not start once the spend the endpoint reports uses the cap up. Never
   * set on Claude Code, where Claude Code applies the cap per run.
   */
  unpriced?: boolean;
}

export interface ChatModelList {
  // source tells the New Chat picker which mode to render:
  //  - 'openrouter': dedicated chat backend serves chat → `models` is CM's
  //    vendor-screened OpenRouter catalog (id/label = slug, max_tokens =
  //    context window); empty only when the server catalog is unfetched.
  //  - 'endpoint': server-provided list from the configured OpenAI-compatible
  //    endpoint; rendered as a <select> over the server models[]. The
  //    no-backend fallback is an empty endpoint list.
  //  - 'claude_code': new chats start on the Claude subscription; `models` is
  //    the Claude Code catalog, which carries no prices.
  source: 'openrouter' | 'endpoint' | 'claude_code';
  models: ChatModel[];
  default: string;
  /** The architect backend's default model; "" when no architect backend is configured. */
  architect_default: string;
}

export interface ModelCatalogEntry {
  id: string;
  max_tokens: number;
  /** Present with true when the slug is on the ops.db model blacklist. */
  blacklisted?: boolean;
}

export interface ModelCatalogResponse {
  // 'openrouter' = CM's vendor-screened OpenRouter list; 'endpoint' = the
  // endpoint's served list; 'none' = no catalog builder configured server-side.
  source: 'openrouter' | 'endpoint' | 'none';
  models: ModelCatalogEntry[];
}

// Model rows - per channel and role, the ordered models the operator chose.
// Shapes mirror /api/admin/model-rows and /api/projects/{project}/model-rows.
export type ModelRole = 'orchestrator' | 'coder' | 'reviewer';

export const MODEL_ROLES: readonly ModelRole[] = ['orchestrator', 'coder', 'reviewer'];

/** Claude Code's --effort levels (config.ClaudeCodeEfforts on the server). */
export type Effort = 'low' | 'medium' | 'high' | 'xhigh' | 'max';

export const EFFORTS: readonly Effort[] = ['low', 'medium', 'high', 'xhigh', 'max'];

export interface ModelRow {
  models: string[];
  /** claude_code only; absent when the row has no effort of its own. */
  effort?: Effort;
}

/** A role key is present only when that role has a row. */
export type ChannelRows = Partial<Record<ModelRole, ModelRow>>;

/** One scope's rows; the server always sends both channel keys. */
export type ModelRowScope = Record<LLMChannel, ChannelRows>;

/** Body of PUT /api/projects/{project}/model-rows: a missing channel leaves no project rows on it. */
export type ProjectModelRowsInput = Partial<Record<LLMChannel, ChannelRows>>;

/** Each channel's default model settings from the config; unset values are "". */
export interface ModelRowsDefaults {
  endpoint: { model: string };
  claude_code: { model: string; effort: Effort | '' };
}

/** Shape of GET /api/admin/model-rows and PUT /api/admin/model-rows/{channel}. */
export interface ModelRowsResponse {
  rows: ModelRowScope;
  defaults: ModelRowsDefaults;
  /** The channels the agent backend can run on, endpoint first. */
  channels: LLMChannel[];
  /** Latest global row written; both absent while there are no global rows. */
  updated_at?: string;
  updated_by?: string;
}

/** Shape of GET and PUT /api/projects/{project}/model-rows. */
export interface ProjectModelRowsResponse {
  project: ModelRowScope;
  global: ModelRowScope;
  defaults: ModelRowsDefaults;
  channels: LLMChannel[];
  /** Latest row the project holds; both absent while the project has no rows. */
  updated_at?: string;
  updated_by?: string;
}

/** One entry of GET /api/models?channel=. */
export interface ChannelModel {
  id: string;
  /** Context window in tokens; 0 when the gateway publishes none. */
  max_tokens: number;
  /** USD per token; 0 on claude_code. */
  prompt_price_per_tok: number;
  completion_price_per_tok: number;
  /** False when nothing prices the model; a price of 0 is priced. Always false on claude_code. */
  priced: boolean;
  /** Endpoint only, present only on a blacklisted model. */
  blacklisted?: boolean;
  blacklist_reason?: string;
  /** claude_code only. */
  kind?: 'alias' | 'exact';
}

/** Shape of GET /api/models?channel=endpoint|claude_code. */
export interface ChannelModelList {
  source: 'openrouter' | 'endpoint' | 'none' | 'claude_code';
  channel: LLMChannel;
  /** False when the endpoint list cannot be loaded; always true on claude_code. */
  available: boolean;
  /** Present only when available is false. */
  error?: string;
  /** Always an array, [] when unavailable. */
  models: ChannelModel[];
}

// Playbooks - a checklist of card and manual entries tracked across
// projects. Progress and per-entry state derive from live card state on the
// server, so the summary segments must be refetched on card.* events too.
export type PlaybookSegment = 'complete' | 'active' | 'missing' | 'pending';

export interface PlaybookEntry {
  id: string;
  type: 'card' | 'manual';
  project?: string;
  card?: string;
  text?: string;
  done?: boolean;
  done_by?: string;
  done_at?: string;
  note?: string;
  card_title?: string;
  card_state?: string;
  card_assigned_agent?: string;
  missing?: boolean;
  complete: boolean;
}

/** The frontier entry of a playbook: the first one not yet complete. */
export interface PlaybookNext {
  type: 'card' | 'manual';
  project?: string;
  card?: string;
  /** Card title, or the step text for a manual entry. */
  title: string;
}

/** A playbook run's lifecycle. `running` and `waiting` are active. */
export type PlaybookRunStatus = 'running' | 'waiting' | 'stopped' | 'completed';

/** State of a playbook's current or last run; absent until it has run once. */
export interface PlaybookRun {
  status: PlaybookRunStatus;
  /** Owning instance on a shared board; empty on a private one. */
  instance?: string;
  started_by?: string;
  started_at: string;
  updated_at: string;
  /** Entry the run is on; empty once completed. */
  entry?: string;
  /** Explains a waiting status to a human. */
  reason?: string;
  ended_at?: string;
}

/** One repository a runnable playbook touches, with its GitHub compare URL. */
export interface PlaybookRepoLink {
  project: string;
  compare_url: string;
}

/** The runnable playbook that owns a card's five execution settings. */
export interface CardPlaybookLock {
  id: string;
  title: string;
  /** The owning playbook's run status while a run is active; else absent. */
  run_status?: PlaybookRunStatus;
}

export interface PlaybookSummary {
  id: string;
  title: string;
  complete: number;
  total: number;
  segments: PlaybookSegment[];
  projects: number;
  /** The distinct projects the card entries reference, sorted. */
  project_names: string[];
  /** Indexes of manual entries, omitted when there are none. */
  gates?: number[];
  /** Omitted once every entry is complete. */
  next?: PlaybookNext;
  updated_at: string;
  /** Boards repo the server stamps this playbook with on every read (the entry's configured name, boards for the map form); optional only for compatibility with older servers. */
  boards_repo?: string;
  runnable?: boolean;
  run_status?: PlaybookRunStatus;
  /** The viewer's own pin. */
  pinned?: boolean;
  /** Present on a playbook imported from a Jira epic. */
  source?: Source;
}

export interface PlaybookCardRef {
  project: string;
  card: string;
}

export interface PlaybookFollowup {
  id: string;
  text: string;
  cards: PlaybookCardRef[];
  done: boolean;
  done_by?: string;
  done_at?: string;
}

export interface PlaybookDetail {
  id: string;
  title: string;
  description?: string;
  created_by?: string;
  created_at: string;
  updated_at: string;
  complete: number;
  total: number;
  entries: PlaybookEntry[];
  /** Checks a person makes after a run; the runner never reads them. Read as `?? []` for older servers. */
  followups?: PlaybookFollowup[];
  /** Boards repo the server stamps this playbook with on every read (the entry's configured name, boards for the map form); optional only for compatibility with older servers. */
  boards_repo?: string;
  runnable?: boolean;
  base_branch?: string;
  /** Derived: playbook/<id>, only on a runnable playbook. */
  branch?: string;
  run?: PlaybookRun;
  repos?: PlaybookRepoLink[];
  /** Present on a playbook imported from a Jira epic. */
  source?: Source;
}

export interface JiraStatus {
  configured: boolean;
  authenticated?: boolean;
  account?: string;
  auth_mode?: string;
  writeback_enabled?: boolean;
  site_url?: string;
  writeback_paused?: boolean;
  /** Only when authenticated is false. */
  auth_error?: 'unauthorized' | 'captcha_required' | 'unreachable';
}

export interface JiraImportedRef {
  project: string;
  card: string;
  in_playbook: boolean;
}

export interface JiraIssueNode {
  key: string;
  id: string;
  summary: string;
  url: string;
  issue_type: string;
  status: string;
  /** Jira status category key: new, indeterminate or done. */
  status_category: string;
  jira_project: string;
  components?: string[];
  default_project?: string;
  imported?: JiraImportedRef;
  subtasks?: JiraIssueNode[];
}

export interface JiraEpicPreview {
  epic: { key: string; summary: string; url: string; description: string };
  children: JiraIssueNode[];
  /** The playbook an import would extend, when one exists for the epic. */
  playbook?: { id: string; title: string; boards_repo?: string; run_active?: boolean };
  /** The epic's import running on this server, which a reopened dialog rejoins. */
  active_import?: { id: string; keys: string[] };
}

export interface JiraImportSelection {
  key: string;
  project: string;
}

export interface JiraImportRequest {
  selections: JiraImportSelection[];
  vetted: boolean;
  include_epic_context: boolean;
  playbook: { title: string; description: string; boards_repo?: string };
}

export type JiraImportStatus = 'created' | 'skipped' | 'failed';

export interface JiraImportResult {
  key: string;
  status: JiraImportStatus;
  project?: string;
  card?: string;
  reason?: string;
}

export interface JiraImportStarted {
  import_id: string;
}

/** A background import as GET /api/jira/imports/{id} reports it. */
export interface JiraImportState {
  id: string;
  epic: string;
  status: 'running' | 'done' | 'failed';
  playbook_id?: string;
  total: number;
  results: JiraImportResult[];
  error?: string;
  started_at: string;
  finished_at?: string;
}

/** Data of a jira_import.progress event, one per issue. Strings the server has no value for are empty. */
export interface JiraImportProgressEvent {
  import_id: string;
  key: string;
  status: JiraImportStatus;
  project: string;
  card_id: string;
  reason: string;
}

/** Data of a jira_import.done event. playbook_id and error are empty when unset. */
export interface JiraImportDoneEvent {
  import_id: string;
  status: 'done' | 'failed';
  playbook_id: string;
  results: JiraImportResult[];
  error: string;
}

export interface NewPlaybookEntry {
  type: 'card' | 'manual';
  project?: string;
  card?: string;
  text?: string;
  note?: string;
}

export interface CreatePlaybookInput {
  title: string;
  description?: string;
  entries?: NewPlaybookEntry[];
  /** Boards repo to create the playbook in; sent when the instance has more than one boards repo, otherwise the server uses the only one. */
  boards_repo?: string;
}

export interface PatchPlaybookInput {
  title?: string;
  description?: string;
  runnable?: boolean;
  base_branch?: string;
}

export interface PatchPlaybookEntryInput {
  done?: boolean;
  note?: string;
  text?: string;
  position?: number;
}

export interface NewPlaybookFollowup {
  text: string;
  cards?: PlaybookCardRef[];
  position?: number;
}

export interface PatchPlaybookFollowupInput {
  done?: boolean;
  text?: string;
  cards?: PlaybookCardRef[];
  position?: number;
}

export interface ChatSessionUpdate {
  context_tokens?: number;
  context_tokens_updated_at?: string;
  model?: string;
  rehydration_active?: boolean;
  status?: ChatStatus;
  // Cost and token counters - new running totals after each usage frame.
  estimated_cost_usd?: number;
  subscription_cost_usd?: number;
  has_unpriced?: boolean;
  prompt_tokens?: number;
  completion_tokens?: number;
  cache_read_tokens?: number;
  cache_creation_tokens?: number;
  /** True while a turn is in flight for this session. In-memory server state. */
  assistant_working?: boolean;
  /** RFC3339 UTC start of the in-flight turn. Absent when not working. */
  assistant_working_since?: string;
}

/** A subscription usage limit that stopped a chat or blueprint session. */
export interface ChatUsageLimit {
  /** The vendor window that hit its limit, e.g. "five_hour"; absent when none was named. */
  window?: string;
  /** RFC 3339; absent when the vendor reported no reset time. */
  resets_at?: string;
}

// Blueprint sessions: the architect's view of one blueprint, proxied by CM
// unchanged (protocol v0.32.0). Go omits zero-valued omitempty fields, so
// those are optional here; normalizeView fills missing or null arrays.

/** One piece of a blueprint in slicing order; the id is SL<n>, shown as is and never parsed. */
export interface BlueprintSlice {
  id: string;
  title: string;
}

/** stopped: the step whose result ended the pipeline; not_reached: a step an ended pipeline never ran (no run, no artifact). */
export type BlueprintStepStatus =
  | 'pending'
  | 'running'
  | 'reviewing'
  | 'revising'
  | 'waiting'
  | 'done'
  | 'failed'
  | 'folded'
  | 'skipped'
  | 'stopped'
  | 'not_reached';

export interface BlueprintPipelineStep {
  /** Pack stage id, "signoff" or "emission". */
  stage: string;
  /** The piece this belongs to (SL<n>); absent for the whole blueprint. */
  slice?: string;
  persona: string;
  gate: boolean;
  /** "human" or "auto". */
  policy?: string;
  folds_into?: string;
  status: BlueprintStepStatus;
  attempt?: number;
  round?: number;
  max_rounds?: number;
  latest_version?: number;
  cost_usd: number;
}

export interface BlueprintCurrentRun {
  stage: string;
  /** The piece this belongs to (SL<n>); absent for the whole blueprint. */
  slice?: string;
  kind: 'stage' | 'reviewer' | 'responder';
  persona: string;
  model: string;
  started_at: string;
  turns: number;
  tool_calls: number;
  tokens: number;
}

export interface BlueprintOpenPrompt {
  /** "Q<n>", "gate:<stage>:v<n>", a slice's "gate:<stage>:<slice>:v<n>", "gate:signoff:v<n>" or "emission:v<n>" (kind gate, an emission resume), "mockup:<n>" (kind mockup while a revision waits for the person; <n> is opaque and the same across one mockup's revisions) or "mockup:offer" (kind gate); matched by equality only. */
  prompt_id: string;
  kind: 'question' | 'gate' | 'round' | 'mockup';
}

export interface BlueprintCost {
  /** The architect's ledger plus the in-flight run. */
  spent_usd: number;
  run_spent_usd: number;
  /** 0 means no blueprint cap. */
  cap_usd: number;
  run_cap_usd: number;
  /** False when any run was unpriced; a Claude Code session reads as priced whatever it says. */
  priced: boolean;
}

export interface BlueprintReviewFinding {
  /** Stable within the stage attempt (R1, R2, ...); absent, like severity and status, before protocol v0.28.0. */
  id?: string;
  /** "critical", "major" or "minor". */
  severity?: string;
  /** The reviewer's verdict: "open" when raised in this review, "fixed" or "still_open" when this round re-checked it. */
  status?: string;
  /** The version this round checked the finding against. */
  verified_in?: number;
  /** The reviewer's note on a finding a later round re-checked. */
  reviewer_note?: string;
  text: string;
  /** The revision version the finding went to. */
  sent_to?: number;
  /** The builder's claim, set only when that revision listed the finding as addressed; never the verdict. */
  addressed_in?: number;
  addressed_by?: string;
  addressed_note?: string;
}

export interface BlueprintArtifactReview {
  reviewer: string;
  score: number;
  threshold: number;
  /** Score at or above threshold and no open critical finding; absent before protocol v0.28.0. */
  passed?: boolean;
  /** True when this verdict sent the version back for a revision in the same attempt; false or absent when it went to the gate, and before protocol v0.31.0. */
  sent_back?: boolean;
  /** The reviewer round within the stage attempt, 1-based. */
  round?: number;
  /** The most reviewer rounds the stage's attempt runs; absent when unknown. */
  max_rounds?: number;
  /** The reviewer's own short account of the review in plain prose; absent when it gave none. */
  summary?: string;
  /** Every finding this round judged; re-checked ones keep their id, and an earlier version's review is never rewritten. */
  findings: BlueprintReviewFinding[];
}

export type BlueprintArtifactStatus =
  | 'current'
  | 'reviewing'
  | 'at_gate'
  | 'approved'
  | 'rejected'
  | 'superseded'
  | 'folded';

export interface BlueprintArtifactRef {
  stage: string;
  /** The piece this belongs to (SL<n>); absent for the whole blueprint. */
  slice?: string;
  version: number;
  created_at: string;
  status: BlueprintArtifactStatus;
  decided_at?: string;
  /** "responder" comes only from architects before protocol v0.28.0, for an auto stage gate. */
  decided_by?: 'you' | 'automatic' | 'responder';
  review?: BlueprintArtifactReview;
}

export interface BlueprintView {
  id: string;
  mode: string;
  /** The blueprint runs in plain language. */
  plain_language?: boolean;
  /** The blueprint is planned to run unattended. */
  unattended?: boolean;
  /** The architect's coarse state; "ended" when the pipeline stopped before the sign-off. Unknown states render neutrally. */
  state: string;
  /** One plain line on why the pipeline ended; set only when state is "ended". */
  end_reason?: string;
  /** The technical reason behind a plain end_reason; set only on a plain-language blueprint. */
  end_detail?: string;
  seq: number;
  /** The newest slicing version's pieces in order; [] before slicing stores one. */
  slices: BlueprintSlice[];
  pipeline: BlueprintPipelineStep[];
  current?: BlueprintCurrentRun;
  open?: BlueprintOpenPrompt;
  cost: BlueprintCost;
  artifacts: BlueprintArtifactRef[];
}

export interface BlueprintArtifact {
  stage: string;
  /** The piece this belongs to (SL<n>); absent for the whole blueprint. */
  slice?: string;
  version: number;
  body: string;
  data?: unknown;
  check_problems?: string[];
}

/** An artifact body a run is writing; offset counts code points sent before text. */
export interface ArtifactDraft {
  stage: string;
  /** The piece this belongs to (SL<n>); absent for the whole blueprint. */
  slice?: string;
  version: number;
  offset: number;
  text: string;
  refused?: boolean;
  reason?: string;
}

export interface BlueprintLiveFrame {
  type: 'snapshot' | 'artifact_stored' | 'draft';
  view?: BlueprintView;
  draft?: ArtifactDraft;
  stage?: string;
  /** With stage and version on an artifact_stored frame. */
  slice?: string;
  version?: number;
}

/** A blueprint transcript row's marker: a stage divider, a sheet reference, a reviewer's verdict on one version, or a decision the architect made itself on an open prompt. */
export interface LogMarker {
  kind: 'stage' | 'artifact' | 'review' | 'decision';
  stage: string;
  /** The piece the stage runs for; absent for the whole blueprint. */
  slice?: string;
  /** Who runs the stage on a divider; the reviewer on a review. */
  persona?: string;
  version?: number;
  note?: string;
}

/** One thing waiting for the viewer (`GET /api/attention`). */
export interface AttentionItem {
  kind: 'blueprint' | 'playbook' | 'card' | 'sentinel';
  id: string;
  project?: string;
  title: string;
  reason: string;
  since: string;
  mine?: boolean;
  /** The waiting run a card item holds. */
  playbook?: { id: string; title: string };
}
