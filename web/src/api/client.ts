import type {
  ChatSendExtra,
  AppConfig,
  JiraEpicPreview,
  JiraImportRequest,
  JiraImportStarted,
  JiraImportState,
  JiraStatus,
  Card,
  ProjectConfig,
  CardFilter,
  APIError,
  CreateCardInput,
  CreateProjectInput,
  UpdateProjectInput,
  PatchCardInput,
  DashboardData,
  SyncStatus,
  StopAllResponse,
  TaskSkillSummary,
  ChatSession,
  ChatStatus,
  ChatMessage,
  ChatModelList,
  ModelCatalogResponse,
  ChannelModelList,
  ChannelRows,
  ModelRowsResponse,
  ProjectModelRowsInput,
  ProjectModelRowsResponse,
  ActivityFeedResponse,
  AboutResponse,
  BackendHealth,
  BackendImagesResponse,
  SessionUser,
  UserSummary,
  TokenInfo,
  RedeemTokenInput,
  AdminUser,
  InviteInfo,
  CredentialInfo,
  CreateCredentialInput,
  ModelBlacklist,
  SelectorLadders,
  SelectorLaddersResponse,
  SelectorCandidatesResponse,
  SelectorPreview,
  PlaybookSummary,
  PlaybookDetail,
  CreatePlaybookInput,
  PatchPlaybookInput,
  NewPlaybookEntry,
  PatchPlaybookEntryInput,
  NewPlaybookFollowup,
  PatchPlaybookFollowupInput,
  BlueprintArtifact,
  BlueprintView,
  LLMChannel,
  LLMChannelView,
  SentinelCardView,
  AttentionItem,
  SentinelInfo,
  SentinelSettings,
} from '../types';

const BASE_URL = '/api';

// Fired (on window) when any non-auth request gets a 401 - the session
// died under us. AuthProvider listens and flips the app back to login.
export const SESSION_EXPIRED_EVENT = 'cm:session-expired';

// Default timeout for all requests: 30 seconds. Callers may supply their own
// AbortSignal via options.signal; the two signals are combined with
// AbortSignal.any so whichever fires first wins.
//
// AbortSignal.any is available in all modern browsers (Chrome 116+,
// Firefox 115+, Safari 17.4+) and Node 20+. AbortSignal.timeout is available
// from Chrome 103+, Firefox 100+, Safari 16+, Node 17.3+. Both are stable in
// the target browser matrix for this project.
const DEFAULT_TIMEOUT_MS = 30_000;

// Wire shape for GET /api/projects/:project/cards. Not exported - callers see
// the flat Card[] returned by getCards().
interface CardPage {
  items: Card[];
  next_cursor?: string;
  total?: number;
}

// Options accepted by request<T> in addition to the standard RequestInit fields.
interface RequestOptions extends RequestInit {
  signal?: AbortSignal;
}

class APIClient {
  private agentId: string | null = null;

  setAgentId(id: string | null): void {
    this.agentId = id;
  }

  getAgentId(): string | null {
    return this.agentId;
  }

  private async request<T>(
    path: string,
    options: RequestOptions = {}
  ): Promise<T> {
    const headers: HeadersInit = {
      'Content-Type': 'application/json',
      'X-Requested-With': 'contextmatrix',
      ...options.headers,
    };

    if (this.agentId) {
      (headers as Record<string, string>)['X-Agent-ID'] = this.agentId;
    }

    // Combine caller-supplied signal with a per-request timeout so hung
    // servers never block indefinitely. AbortSignal.any fires on whichever
    // signal aborts first.
    const timeoutSignal = AbortSignal.timeout(DEFAULT_TIMEOUT_MS);
    const signal = options.signal
      ? AbortSignal.any([options.signal, timeoutSignal])
      : timeoutSignal;

    const response = await fetch(`${BASE_URL}${path}`, {
      ...options,
      headers,
      signal,
    });

    if (!response.ok) {
      let error: APIError;
      try {
        error = await response.json();
      } catch {
        error = {
          error: response.statusText,
          code: 'UNKNOWN_ERROR',
        };
      }

      if (
        response.status === 401 &&
        error.code === 'UNAUTHORIZED' &&
        !path.startsWith('/auth/')
      ) {
        window.dispatchEvent(new Event(SESSION_EXPIRED_EVENT));
      }

      throw error;
    }

    if (response.status === 204) {
      return undefined as T;
    }

    return response.json();
  }

  // Projects
  async getProjects(): Promise<ProjectConfig[]> {
    return this.request<ProjectConfig[]>('/projects');
  }

  async getProject(name: string): Promise<ProjectConfig> {
    return this.request<ProjectConfig>(`/projects/${encodeURIComponent(name)}`);
  }

  async createProject(input: CreateProjectInput): Promise<ProjectConfig> {
    return this.request<ProjectConfig>('/projects', {
      method: 'POST',
      body: JSON.stringify(input),
    });
  }

  async updateProject(
    name: string,
    input: UpdateProjectInput
  ): Promise<ProjectConfig> {
    return this.request<ProjectConfig>(`/projects/${encodeURIComponent(name)}`, {
      method: 'PUT',
      body: JSON.stringify(input),
    });
  }

  async deleteProject(name: string): Promise<void> {
    return this.request<void>(`/projects/${encodeURIComponent(name)}`, {
      method: 'DELETE',
    });
  }

  // Cards
  //
  // The server paginates GET /api/projects/:project/cards via a cursor envelope
  // (items / next_cursor / total). This helper walks every page transparently
  // and returns the flat list existing callers (useBoard, etc.) already expect.
  // The default per-request limit matches the server default (500) so small
  // projects still complete in a single round-trip.
  async getCards(project: string, filter?: CardFilter): Promise<Card[]> {
    const baseParams = new URLSearchParams();
    if (filter) {
      if (filter.state) baseParams.set('state', filter.state);
      if (filter.type) baseParams.set('type', filter.type);
      if (filter.priority) baseParams.set('priority', filter.priority);
      if (filter.agent) baseParams.set('agent', filter.agent);
      if (filter.label) baseParams.set('label', filter.label);
      if (filter.parent) baseParams.set('parent', filter.parent);
      if (filter.external_id) baseParams.set('external_id', filter.external_id);
      if (filter.vetted !== undefined) baseParams.set('vetted', String(filter.vetted));
    }

    const MAX_PAGES = 200;
    const all: Card[] = [];
    let cursor: string | null = null;
    // Cap iterations as a sanity bound against a pathological server response
    // (e.g. a cursor that never advances). 200 pages × 500 items = 100k cards.
    for (let i = 0; i < MAX_PAGES; i++) {
      const params = new URLSearchParams(baseParams);
      if (cursor) {
        params.set('cursor', cursor);
      }
      const query = params.toString();
      const path = `/projects/${encodeURIComponent(project)}/cards${query ? `?${query}` : ''}`;
      const page = await this.request<CardPage>(path);
      all.push(...page.items);
      if (!page.next_cursor) {
        return all;
      }
      cursor = page.next_cursor;
    }
    // Cursor still set after the loop means the server returned more pages than
    // the sanity bound allows - surface this as an error rather than silently
    // returning a truncated result.
    throw new Error(`getCards: pagination exceeded ${MAX_PAGES} pages; result truncated`);
  }

  async getCard(project: string, id: string, signal?: AbortSignal): Promise<Card> {
    return this.request<Card>(`/projects/${encodeURIComponent(project)}/cards/${encodeURIComponent(id)}`, { signal });
  }

  async createCard(project: string, input: CreateCardInput): Promise<Card> {
    return this.request<Card>(`/projects/${encodeURIComponent(project)}/cards`, {
      method: 'POST',
      body: JSON.stringify(input),
    });
  }

  async patchCard(
    project: string,
    id: string,
    input: PatchCardInput
  ): Promise<Card> {
    return this.request<Card>(`/projects/${encodeURIComponent(project)}/cards/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(input),
    });
  }

  async deleteCard(project: string, id: string): Promise<void> {
    return this.request<void>(`/projects/${encodeURIComponent(project)}/cards/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    });
  }

  // Agent operations
  async claimCard(project: string, id: string, agentId: string): Promise<Card> {
    return this.request<Card>(`/projects/${encodeURIComponent(project)}/cards/${encodeURIComponent(id)}/claim`, {
      method: 'POST',
      body: JSON.stringify({ agent_id: agentId }),
    });
  }

  async releaseCard(
    project: string,
    id: string,
    agentId: string
  ): Promise<Card> {
    return this.request<Card>(`/projects/${encodeURIComponent(project)}/cards/${encodeURIComponent(id)}/release`, {
      method: 'POST',
      body: JSON.stringify({ agent_id: agentId }),
    });
  }

  // Human-only recovery: clears another agent's claim (crashed/wedged worker).
  // No body - identity comes from the session cookie or the X-Agent-ID header.
  async forceReleaseCard(project: string, id: string): Promise<Card> {
    return this.request<Card>(
      `/projects/${encodeURIComponent(project)}/cards/${encodeURIComponent(id)}/force-release`,
      { method: 'POST' }
    );
  }

  async getDashboard(project: string): Promise<DashboardData> {
    return this.request<DashboardData>(`/projects/${encodeURIComponent(project)}/dashboard`);
  }

  async getActivity(project: string, limit = 50): Promise<ActivityFeedResponse> {
    return this.request<ActivityFeedResponse>(`/projects/${encodeURIComponent(project)}/activity?limit=${limit}`);
  }

  async getBackendHealth(signal?: AbortSignal): Promise<BackendHealth> {
    return this.request<BackendHealth>(`/backend/health`, { signal });
  }

  async getAbout(signal?: AbortSignal): Promise<AboutResponse> {
    return this.request<AboutResponse>(`/about`, { signal });
  }

  async getBackendImages(
    backend: 'agent' | 'chat',
    signal?: AbortSignal,
  ): Promise<BackendImagesResponse> {
    return this.request<BackendImagesResponse>(
      `/backends/${encodeURIComponent(backend)}/images`,
      { signal },
    );
  }

  // App config
  async getAppConfig(): Promise<AppConfig> {
    return this.request<AppConfig>('/app/config');
  }

  // Auth
  async getAuthSession(): Promise<SessionUser> {
    return this.request<SessionUser>('/auth/session');
  }

  async login(username: string, password: string): Promise<SessionUser> {
    return this.request<SessionUser>('/auth/login', {
      method: 'POST',
      body: JSON.stringify({ username, password }),
    });
  }

  async logout(): Promise<void> {
    return this.request<void>('/auth/logout', { method: 'POST' });
  }

  async inspectToken(token: string): Promise<TokenInfo> {
    return this.request<TokenInfo>(`/auth/token/${encodeURIComponent(token)}`);
  }

  async redeemToken(token: string, input: RedeemTokenInput): Promise<SessionUser> {
    return this.request<SessionUser>(`/auth/token/${encodeURIComponent(token)}`, {
      method: 'POST',
      body: JSON.stringify(input),
    });
  }

  async changePassword(currentPassword: string, newPassword: string): Promise<void> {
    return this.request<void>('/auth/password', {
      method: 'POST',
      body: JSON.stringify({ current_password: currentPassword, new_password: newPassword }),
    });
  }

  // Users - roster for assignee pickers (session-gated, multi mode only;
  // 404s in none mode).
  async listUsers(): Promise<UserSummary[]> {
    return this.request<UserSummary[]>('/users');
  }

  // Admin
  async adminListUsers(): Promise<AdminUser[]> {
    return this.request<AdminUser[]>('/admin/users');
  }

  async adminCreateUser(input: { username: string; display_name?: string; is_admin?: boolean }): Promise<{ user: AdminUser; invite: InviteInfo }> {
    return this.request<{ user: AdminUser; invite: InviteInfo }>('/admin/users', {
      method: 'POST',
      body: JSON.stringify(input),
    });
  }

  async adminPatchUser(username: string, patch: { display_name?: string; is_admin?: boolean; disabled?: boolean }): Promise<AdminUser> {
    return this.request<AdminUser>(`/admin/users/${encodeURIComponent(username)}`, {
      method: 'PATCH',
      body: JSON.stringify(patch),
    });
  }

  async adminRegenerateLink(username: string): Promise<InviteInfo> {
    return this.request<InviteInfo>(`/admin/users/${encodeURIComponent(username)}/invite`, { method: 'POST' });
  }

  async adminListCredentials(): Promise<CredentialInfo[]> {
    return this.request<CredentialInfo[]>('/admin/credentials');
  }

  async adminCreateCredential(input: CreateCredentialInput): Promise<CredentialInfo> {
    return this.request<CredentialInfo>('/admin/credentials', {
      method: 'POST',
      body: JSON.stringify(input),
    });
  }

  async adminUpdateCredential(name: string, patch: { secret?: string; host?: string; api_base_url?: string; app_id?: number; installation_id?: number; disabled?: boolean }): Promise<CredentialInfo> {
    return this.request<CredentialInfo>(`/admin/credentials/${encodeURIComponent(name)}`, {
      method: 'PUT',
      body: JSON.stringify(patch),
    });
  }

  async adminDeleteCredential(name: string): Promise<void> {
    return this.request<void>(`/admin/credentials/${encodeURIComponent(name)}`, { method: 'DELETE' });
  }

  async adminListChats(): Promise<ChatSession[]> {
    return this.request<ChatSession[]>('/admin/chats');
  }

  async adminEndChat(id: string): Promise<ChatSession> {
    return this.request<ChatSession>(`/admin/chats/${encodeURIComponent(id)}/end`, { method: 'POST' });
  }

  async adminDeleteChat(id: string): Promise<void> {
    return this.request<void>(`/admin/chats/${encodeURIComponent(id)}`, { method: 'DELETE' });
  }

  async adminModelBlacklist(): Promise<ModelBlacklist> {
    return this.request<ModelBlacklist>('/admin/model-blacklist');
  }

  /** Blacklists a model by hand; idempotent per slug, like an agent report. */
  async adminBlacklistModel(slug: string): Promise<{ slug: string }> {
    return this.request<{ slug: string }>('/admin/model-blacklist', { method: 'POST', body: JSON.stringify({ slug }) });
  }

  // Slug goes into the path unencoded on purpose: model slugs contain a
  // slash (z-ai/glm-5.2) and the backend route is a rest wildcard.
  async adminDelistModel(slug: string): Promise<{ deleted: string }> {
    return this.request<{ deleted: string }>(`/admin/model-blacklist/${slug}`, { method: 'DELETE' });
  }

  async getModelRows(): Promise<ModelRowsResponse> {
    return this.request<ModelRowsResponse>('/admin/model-rows');
  }

  /** Replaces one channel's global rows; a role left out has no row afterwards. */
  async putModelRows(channel: LLMChannel, rows: ChannelRows): Promise<ModelRowsResponse> {
    return this.request<ModelRowsResponse>(`/admin/model-rows/${encodeURIComponent(channel)}`, {
      method: 'PUT',
      body: JSON.stringify(rows),
    });
  }

  async getProjectModelRows(project: string): Promise<ProjectModelRowsResponse> {
    return this.request<ProjectModelRowsResponse>(`/projects/${encodeURIComponent(project)}/model-rows`);
  }

  /** Replaces all of the project's rows on both channels. */
  async putProjectModelRows(project: string, body: ProjectModelRowsInput): Promise<ProjectModelRowsResponse> {
    return this.request<ProjectModelRowsResponse>(`/projects/${encodeURIComponent(project)}/model-rows`, {
      method: 'PUT',
      body: JSON.stringify(body),
    });
  }

  async adminSelectorLadders(): Promise<SelectorLaddersResponse> {
    return this.request<SelectorLaddersResponse>('/admin/selector/ladders');
  }

  async adminSelectorPutLadders(ladders: SelectorLadders, headroom: number): Promise<SelectorLaddersResponse> {
    return this.request<SelectorLaddersResponse>('/admin/selector/ladders', {
      method: 'PUT',
      body: JSON.stringify({ ladders, headroom }),
    });
  }

  async getLLMChannel(): Promise<LLMChannelView> {
    return this.request<LLMChannelView>('/llm-channel');
  }

  async getAttention(): Promise<AttentionItem[]> {
    return this.request<AttentionItem[]>('/attention');
  }

  async getSentinel(): Promise<SentinelInfo> {
    return this.request<SentinelInfo>('/sentinel');
  }

  async getCardSentinel(project: string, id: string, signal?: AbortSignal): Promise<SentinelCardView> {
    return this.request<SentinelCardView>(
      `/projects/${encodeURIComponent(project)}/cards/${encodeURIComponent(id)}/sentinel`,
      { signal },
    );
  }

  async putSentinelSettings(settings: SentinelSettings): Promise<SentinelInfo> {
    return this.request<SentinelInfo>('/admin/sentinel', { method: 'PUT', body: JSON.stringify(settings) });
  }

  async putLLMChannel(mode: LLMChannel): Promise<LLMChannelView> {
    return this.request<LLMChannelView>('/admin/llm-channel', { method: 'PUT', body: JSON.stringify({ mode }) });
  }

  async adminSelectorCandidates(): Promise<SelectorCandidatesResponse> {
    return this.request<SelectorCandidatesResponse>('/admin/selector/candidates');
  }

  // signal lets the ladders page drop a preview that a newer drag step has
  // already superseded.
  async adminSelectorPreview(ladders: SelectorLadders, headroom: number, signal?: AbortSignal): Promise<SelectorPreview> {
    return this.request<SelectorPreview>('/admin/selector/preview', {
      method: 'POST',
      body: JSON.stringify({ ladders, headroom }),
      signal,
    });
  }

  // Task skills (project default + per-card selectors)
  async getTaskSkills(): Promise<TaskSkillSummary[]> {
    const resp = await this.request<{ skills: TaskSkillSummary[] }>('/task-skills');
    return resp.skills;
  }

  // Sync
  async triggerSync(repo?: string): Promise<SyncStatus[]> {
    const query = repo ? `?repo=${encodeURIComponent(repo)}` : '';
    return this.request<SyncStatus[]>(`/sync${query}`, { method: 'POST' });
  }

  async getSyncStatuses(): Promise<SyncStatus[]> {
    return this.request<SyncStatus[]>('/sync');
  }

  // Worker runs
  async runCard(
    project: string,
    id: string,
    opts?: { interactive?: boolean }
  ): Promise<Card> {
    return this.request<Card>(`/projects/${encodeURIComponent(project)}/cards/${encodeURIComponent(id)}/run`, {
      method: 'POST',
      body: opts?.interactive ? JSON.stringify({ interactive: true }) : undefined,
    });
  }

  async sendCardMessage(
    project: string,
    id: string,
    content: string
  ): Promise<{ ok: boolean; message_id: string }> {
    return this.request<{ ok: boolean; message_id: string }>(
      `/projects/${encodeURIComponent(project)}/cards/${encodeURIComponent(id)}/message`,
      {
        method: 'POST',
        body: JSON.stringify({ content }),
      }
    );
  }

  async promoteCardToAutonomous(project: string, id: string): Promise<Card> {
    return this.request<Card>(`/projects/${encodeURIComponent(project)}/cards/${encodeURIComponent(id)}/promote`, {
      method: 'POST',
    });
  }

  async stopCard(project: string, id: string): Promise<Card> {
    return this.request<Card>(`/projects/${encodeURIComponent(project)}/cards/${encodeURIComponent(id)}/stop`, {
      method: 'POST',
    });
  }

  async stopAllCards(project: string): Promise<StopAllResponse> {
    return this.request<StopAllResponse>(
      `/projects/${encodeURIComponent(project)}/stop-all`,
      { method: 'POST' }
    );
  }

  async fetchBranches(project: string): Promise<string[]> {
    return this.request<string[]>(`/projects/${encodeURIComponent(project)}/branches`);
  }

  // Chat
  async listChats(filter: { project?: string; status?: ChatStatus } = {}): Promise<ChatSession[]> {
    const q = new URLSearchParams();
    if (filter.project) q.set('project', filter.project);
    if (filter.status) q.set('status', filter.status);
    const qs = q.toString();
    return this.request<ChatSession[]>(`/chats${qs ? `?${qs}` : ''}`);
  }

  async createChat(body: {
    title?: string;
    project?: string;
    model?: string;
    kind?: 'chat' | 'architect';
    projects?: string[];
    mode?: string;
    cost_cap_usd?: number;
    plain_language?: boolean;
    unattended?: boolean;
    origin_chat?: string;
    origin_seq?: number;
  }): Promise<ChatSession> {
    return this.request<ChatSession>('/chats', {
      method: 'POST',
      body: JSON.stringify(body),
    });
  }

  /** `architect` asks for the list new blueprints start on, which can differ from the chat list. */
  async listChatModels(kind?: 'architect'): Promise<ChatModelList> {
    return this.request<ChatModelList>(kind ? `/chats/models?kind=${kind}` : '/chats/models');
  }

  async getModelCatalog(): Promise<ModelCatalogResponse> {
    return this.request<ModelCatalogResponse>('/models');
  }

  async getChannelModels(channel: LLMChannel): Promise<ChannelModelList> {
    return this.request<ChannelModelList>(`/models?channel=${encodeURIComponent(channel)}`);
  }

  async getChat(id: string): Promise<ChatSession> {
    return this.request<ChatSession>(`/chats/${encodeURIComponent(id)}`);
  }

  async getBlueprintView(chatId: string): Promise<BlueprintView> {
    return this.request<BlueprintView>(`/chats/${encodeURIComponent(chatId)}/blueprint`);
  }

  async getBlueprintArtifact(chatId: string, stage: string, slice: string, version: number): Promise<BlueprintArtifact> {
    const query = slice ? `?slice=${encodeURIComponent(slice)}` : '';
    return this.request<BlueprintArtifact>(
      `/chats/${encodeURIComponent(chatId)}/blueprint/artifacts/${encodeURIComponent(stage)}/${version}${query}`,
    );
  }

  async deleteChat(id: string): Promise<void> {
    return this.request<void>(`/chats/${encodeURIComponent(id)}`, { method: 'DELETE' });
  }

  async openChat(id: string): Promise<ChatSession> {
    return this.request<ChatSession>(`/chats/${encodeURIComponent(id)}/open`, {
      method: 'POST',
      body: JSON.stringify({}),
    });
  }

  async endChat(id: string): Promise<ChatSession> {
    return this.request<ChatSession>(`/chats/${encodeURIComponent(id)}/end`, {
      method: 'POST',
      body: JSON.stringify({}),
    });
  }

  async clearChatContext(id: string): Promise<void> {
    return this.request<void>(`/chats/${encodeURIComponent(id)}/clear`, {
      method: 'POST',
      body: JSON.stringify({}),
    });
  }

  async sendChatMessage(id: string, content: string, extra?: ChatSendExtra): Promise<{ ok: boolean; message_id: string }> {
    return this.request<{ ok: boolean; message_id: string }>(`/chats/${encodeURIComponent(id)}/messages`, {
      method: 'POST',
      body: JSON.stringify({ content, ...extra }),
    });
  }

  /** Renames and/or pins a session; pinning leaves last_active alone. */
  async updateChat(id: string, patch: { title?: string; pinned?: boolean }): Promise<ChatSession> {
    return this.request<ChatSession>(`/chats/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(patch),
    });
  }

  /** Sets a blueprint session's cost cap in USD (0 removes it); the architect's republished view carries the new cap. */
  async setChatCostCap(id: string, costCapUSD: number): Promise<ChatSession> {
    return this.request<ChatSession>(`/chats/${encodeURIComponent(id)}/cap`, {
      method: 'POST',
      body: JSON.stringify({ cost_cap_usd: costCapUSD }),
    });
  }

  /** Switches a blueprint session's mode; the architect's republished view carries the new mode. */
  async setChatMode(id: string, mode: string): Promise<ChatSession> {
    return this.request<ChatSession>(`/chats/${encodeURIComponent(id)}/mode`, {
      method: 'POST',
      body: JSON.stringify({ mode }),
    });
  }

  async listChatMessages(
    id: string,
    sinceSeq: number,
    limit: number,
  ): Promise<{ messages: ChatMessage[] }> {
    const qs = new URLSearchParams({
      since_seq: String(sinceSeq),
      limit: String(limit),
    });
    return this.request<{ messages: ChatMessage[] }>(
      `/chats/${encodeURIComponent(id)}/messages?${qs.toString()}`,
    );
  }

  /** Newest `limit` messages in chronological order - the lazy-history
   *  bootstrap page. */
  async listChatMessagesTail(id: string, limit: number): Promise<{ messages: ChatMessage[] }> {
    const qs = new URLSearchParams({ tail: '1', limit: String(limit) });
    return this.request<{ messages: ChatMessage[] }>(
      `/chats/${encodeURIComponent(id)}/messages?${qs.toString()}`,
    );
  }

  /** Newest `limit` messages with seq strictly below `beforeSeq`, in
   *  chronological order - one backward history page. */
  async listChatMessagesBefore(
    id: string,
    beforeSeq: number,
    limit: number,
  ): Promise<{ messages: ChatMessage[] }> {
    const qs = new URLSearchParams({
      before_seq: String(beforeSeq),
      limit: String(limit),
    });
    return this.request<{ messages: ChatMessage[] }>(
      `/chats/${encodeURIComponent(id)}/messages?${qs.toString()}`,
    );
  }

  // Images - POST /api/images with multipart/form-data. The request() helper
  // hard-codes Content-Type: application/json, so this method talks to fetch
  // directly and threads the same X-Agent-ID / X-Requested-With headers used
  // by mutation endpoints. `project` tells the server which board the image
  // belongs to, so a project in a shared boards repo stores it as a file in
  // that repo; `signal` lets callers (e.g. useImageUpload) cancel an in-flight
  // upload when the editor unmounts.
  async uploadImage(
    file: File,
    opts: { project?: string; signal?: AbortSignal } = {},
  ): Promise<{ id: string; url: string }> {
    const headers: Record<string, string> = {
      'X-Requested-With': 'contextmatrix',
    };
    if (this.agentId) {
      headers['X-Agent-ID'] = this.agentId;
    }

    const body = new FormData();
    body.append('file', file);
    if (opts.project) {
      body.append('project', opts.project);
    }

    const response = await fetch(`${BASE_URL}/images`, {
      method: 'POST',
      headers,
      body,
      signal: opts.signal,
    });

    if (!response.ok) {
      let err: APIError;
      try {
        err = await response.json();
      } catch {
        err = { error: response.statusText, code: 'UNKNOWN_ERROR' };
      }
      throw err;
    }

    return response.json();
  }

  // Playbooks
  async listPlaybooks(): Promise<PlaybookSummary[]> {
    return this.request<PlaybookSummary[]>('/playbooks');
  }

  async createPlaybook(input: CreatePlaybookInput): Promise<PlaybookDetail> {
    return this.request<PlaybookDetail>('/playbooks', {
      method: 'POST',
      body: JSON.stringify(input),
    });
  }

  async getPlaybook(id: string): Promise<PlaybookDetail> {
    return this.request<PlaybookDetail>(`/playbooks/${encodeURIComponent(id)}`);
  }

  async patchPlaybook(id: string, input: PatchPlaybookInput): Promise<PlaybookDetail> {
    return this.request<PlaybookDetail>(`/playbooks/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(input),
    });
  }

  async deletePlaybook(id: string): Promise<void> {
    return this.request<void>(`/playbooks/${encodeURIComponent(id)}`, { method: 'DELETE' });
  }

  /** Pins or unpins a playbook for the viewer. */
  async pinPlaybook(id: string, pinned: boolean): Promise<void> {
    return this.request<void>(`/playbooks/${encodeURIComponent(id)}/pin`, { method: pinned ? 'PUT' : 'DELETE' });
  }

  async addPlaybookEntry(id: string, entry: NewPlaybookEntry): Promise<PlaybookDetail> {
    return this.request<PlaybookDetail>(`/playbooks/${encodeURIComponent(id)}/entries`, {
      method: 'POST',
      body: JSON.stringify(entry),
    });
  }

  async patchPlaybookEntry(
    id: string,
    entryId: string,
    input: PatchPlaybookEntryInput
  ): Promise<PlaybookDetail> {
    return this.request<PlaybookDetail>(
      `/playbooks/${encodeURIComponent(id)}/entries/${encodeURIComponent(entryId)}`,
      { method: 'PATCH', body: JSON.stringify(input) }
    );
  }

  async deletePlaybookEntry(id: string, entryId: string): Promise<PlaybookDetail> {
    return this.request<PlaybookDetail>(
      `/playbooks/${encodeURIComponent(id)}/entries/${encodeURIComponent(entryId)}`,
      { method: 'DELETE' }
    );
  }

  async addPlaybookFollowup(id: string, body: NewPlaybookFollowup): Promise<PlaybookDetail> {
    return this.request<PlaybookDetail>(`/playbooks/${encodeURIComponent(id)}/followups`, {
      method: 'POST',
      body: JSON.stringify(body),
    });
  }

  async patchPlaybookFollowup(
    id: string,
    followupId: string,
    body: PatchPlaybookFollowupInput
  ): Promise<PlaybookDetail> {
    return this.request<PlaybookDetail>(
      `/playbooks/${encodeURIComponent(id)}/followups/${encodeURIComponent(followupId)}`,
      { method: 'PATCH', body: JSON.stringify(body) }
    );
  }

  async deletePlaybookFollowup(id: string, followupId: string): Promise<PlaybookDetail> {
    return this.request<PlaybookDetail>(
      `/playbooks/${encodeURIComponent(id)}/followups/${encodeURIComponent(followupId)}`,
      { method: 'DELETE' }
    );
  }

  async runPlaybook(id: string): Promise<PlaybookDetail> {
    return this.request<PlaybookDetail>(`/playbooks/${encodeURIComponent(id)}/run`, { method: 'POST' });
  }

  async stopPlaybook(id: string): Promise<PlaybookDetail> {
    return this.request<PlaybookDetail>(`/playbooks/${encodeURIComponent(id)}/stop`, { method: 'POST' });
  }

  // Jira
  async getJiraStatus(): Promise<JiraStatus> {
    return this.request<JiraStatus>('/jira/status');
  }

  async previewJiraEpic(key: string): Promise<JiraEpicPreview> {
    return this.request<JiraEpicPreview>(`/jira/epics/${encodeURIComponent(key)}/preview`);
  }

  async importJiraEpic(key: string, input: JiraImportRequest): Promise<JiraImportStarted> {
    return this.request<JiraImportStarted>(`/jira/epics/${encodeURIComponent(key)}/import`, {
      method: 'POST',
      body: JSON.stringify(input),
    });
  }

  async getJiraImport(id: string): Promise<JiraImportState> {
    return this.request<JiraImportState>(`/jira/imports/${encodeURIComponent(id)}`);
  }
}

export const api = new APIClient();

export function isAPIError(err: unknown): err is { error: string; code?: string; details?: string } {
  return (
    err != null &&
    typeof err === 'object' &&
    'error' in err &&
    typeof (err as Record<string, unknown>).error === 'string'
  );
}

/** The API's message with its details appended when it has any; fallback for anything else. */
export function describeApiError(err: unknown, fallback: string): string {
  if (!isAPIError(err)) return fallback;
  return err.details ? `${err.error}: ${err.details}` : err.error;
}
