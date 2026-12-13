import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import type { ReactElement } from 'react';
import { render, screen, waitFor, fireEvent, act, within } from '@testing-library/react';
import { resetChannelModelsCacheForTests } from '../../hooks/useChannelModels';
import type { ChannelDrafts } from '../ModelRows/useChannelDrafts';
import type {
  ChannelModel,
  ChannelModelList,
  CredentialInfo,
  LLMChannelView,
  ModelRowScope,
  ProjectConfig,
  ProjectModelRowsInput,
  ProjectModelRowsResponse,
} from '../../types';
import { ProjectSettings } from './ProjectSettings';

// Mirrors GitHubCredentialSection.test.tsx's vi.hoisted + vi.mock convention
// for the api client module.
const mocks = vi.hoisted(() => ({
  getProject: vi.fn(),
  getCards: vi.fn(),
  updateProject: vi.fn(),
  deleteProject: vi.fn(),
  adminListCredentials: vi.fn(),
  getTaskSkills: vi.fn(),
  getBackendImages: vi.fn(),
  getProjectModelRows: vi.fn(),
  putProjectModelRows: vi.fn(),
  getChannelModels: vi.fn(),
  useOptionalAuth: vi.fn(),
  useTheme: vi.fn(),
}));

const llmChannel = vi.hoisted(() => ({ view: null as LLMChannelView | null }));

// Tests can edit through the page's own model rows drafts, as the row editors do.
const modelDrafts = vi.hoisted(() => ({ current: null as ChannelDrafts | null }));

vi.mock('../../hooks/useLLMChannel', () => ({
  useLLMChannel: () => ({ view: llmChannel.view, setMode: async () => {}, error: null, clearError: () => {} }),
}));

vi.mock('../ModelRows/useChannelDrafts', async (importOriginal) => {
  const orig = await importOriginal<typeof import('../ModelRows/useChannelDrafts')>();
  return {
    ...orig,
    useChannelDrafts: (...args: Parameters<typeof orig.useChannelDrafts>) => {
      const result = orig.useChannelDrafts(...args);
      modelDrafts.current = result;
      return result;
    },
  };
});

vi.mock('../../api/client', async (importOriginal) => {
  const orig = await importOriginal<typeof import('../../api/client')>();
  return {
    ...orig,
    api: {
      ...orig.api,
      getProject: mocks.getProject,
      getCards: mocks.getCards,
      updateProject: mocks.updateProject,
      deleteProject: mocks.deleteProject,
      adminListCredentials: mocks.adminListCredentials,
      // DefaultSkillsSelector (always mounted as a ProjectSettings child)
      // calls this on mount - not otherwise relevant to this test file.
      getTaskSkills: mocks.getTaskSkills,
      getBackendImages: mocks.getBackendImages,
      getProjectModelRows: mocks.getProjectModelRows,
      putProjectModelRows: mocks.putProjectModelRows,
      getChannelModels: mocks.getChannelModels,
    },
  };
});

// Mocked directly (rather than mounting a real AuthProvider) so mode/isAdmin
// are asserted without an extra getAppConfig/getAuthSession round-trip -
// mirrors web/src/hooks/useIdentity.test.tsx's vi.mock('./useAuth', ...) style.
vi.mock('../../hooks/useAuth', () => ({
  useOptionalAuth: mocks.useOptionalAuth,
}));

// ProjectSettings now consumes useTheme() for chatEnabled; the test file
// renders without a ThemeProvider, so mock the hook directly.
vi.mock('../../hooks/useTheme', () => ({
  useTheme: mocks.useTheme,
}));

function baseConfig(overrides: Partial<ProjectConfig> = {}): ProjectConfig {
  return {
    name: 'alpha',
    display_name: 'Alpha',
    prefix: 'ALPHA',
    next_id: 1,
    repo: 'git@github.com:org/alpha.git',
    states: ['todo', 'in_progress', 'done'],
    types: ['task'],
    priorities: ['medium'],
    transitions: { todo: ['in_progress'], in_progress: ['done'], done: [] },
    ...overrides,
  };
}

function channelView(mode: LLMChannelView['mode']): LLMChannelView {
  return {
    mode,
    switchable: true,
    endpoint: { type: 'openrouter', label: 'OpenRouter' },
    claude_code: true,
    in_flight: { endpoint: { cards: 0, chats: 0, blueprints: 0 }, claude_code: { cards: 0, chats: 0, blueprints: 0 } },
    exceptions: [],
    usage: [],
  };
}

/** The project overrides the endpoint coder and the Claude Code reviewer; every other role uses the global row. */
function projectRows(): ModelRowScope {
  return {
    endpoint: { coder: { models: ['qwen/qwen3-coder', 'deepseek/deepseek-v4-flash'] } },
    claude_code: { reviewer: { models: ['opus'] } },
  };
}

function modelRowsResponse(overrides: Partial<ProjectModelRowsResponse> = {}): ProjectModelRowsResponse {
  return {
    project: projectRows(),
    global: {
      endpoint: {
        orchestrator: { models: ['anthropic/claude-sonnet-5.5', 'openai/gpt-5.5'] },
        coder: { models: ['deepseek/deepseek-v4-flash', 'z-ai/glm-5.3'] },
        reviewer: { models: ['openai/gpt-5.5'] },
      },
      claude_code: { orchestrator: { models: ['opus'], effort: 'high' } },
    },
    defaults: { endpoint: { model: 'deepseek/deepseek-v4-flash' }, claude_code: { model: 'claude-sonnet-5-5', effort: '' } },
    channels: ['endpoint', 'claude_code'],
    ...overrides,
  };
}

/** The PUT's answer: what the server keeps of the body, beside the same global rows. */
function savedAnswer(body: ProjectModelRowsInput): ProjectModelRowsResponse {
  return modelRowsResponse({ project: { endpoint: body.endpoint ?? {}, claude_code: body.claude_code ?? {} } });
}

function listed(id: string, extra: Partial<ChannelModel> = {}): ChannelModel {
  return { id, max_tokens: 1_000_000, prompt_price_per_tok: 1e-6, completion_price_per_tok: 2e-6, priced: true, ...extra };
}

function endpointList(): ChannelModelList {
  return {
    source: 'openrouter',
    channel: 'endpoint',
    available: true,
    models: [
      listed('anthropic/claude-sonnet-5.5'),
      listed('deepseek/deepseek-v4-flash'),
      listed('moonshotai/kimi-k3', { blacklisted: true, blacklist_reason: 'tool calls failed to parse' }),
      listed('openai/gpt-5.5'),
      listed('qwen/qwen3-coder'),
      listed('z-ai/glm-5.3'),
    ],
  };
}

function credential(overrides: Partial<CredentialInfo> = {}): CredentialInfo {
  return {
    name: 'acme-pat',
    kind: 'pat',
    host: '',
    api_base_url: '',
    app_id: 0,
    installation_id: 0,
    created_by: 'human:alice',
    disabled: false,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...overrides,
  };
}

beforeEach(() => {
  vi.resetAllMocks();
  mocks.useOptionalAuth.mockReturnValue({
    mode: 'multi',
    user: { username: 'admin', display_name: 'Admin', is_admin: true },
  });
  mocks.getCards.mockResolvedValue([]);
  mocks.adminListCredentials.mockResolvedValue([]);
  mocks.getTaskSkills.mockResolvedValue([]);
  mocks.getBackendImages.mockResolvedValue({ ok: true, images: [] });
  mocks.useTheme.mockReturnValue({ chatEnabled: true, taskBackend: 'agent' });
  mocks.deleteProject.mockResolvedValue(undefined);
  mocks.getProjectModelRows.mockResolvedValue(modelRowsResponse());
  mocks.putProjectModelRows.mockImplementation(async (_project: string, body: ProjectModelRowsInput) => savedAnswer(body));
  mocks.getChannelModels.mockResolvedValue(endpointList());
  llmChannel.view = channelView('endpoint');
  modelDrafts.current = null;
  resetChannelModelsCacheForTests();
});

async function renderSettings(props: { onDeleted?: () => void } = {}) {
  const onDeleted = props.onDeleted ?? vi.fn();
  const view = render(
    <ProjectSettings project="alpha" onUpdated={vi.fn()} onDeleted={onDeleted} showToast={vi.fn()} />,
  );
  await waitFor(() => expect(mocks.getProject).toHaveBeenCalled());
  await screen.findByLabelText(/repository url/i);
  return { ...view, onDeleted };
}

function openTab(name: RegExp) {
  fireEvent.click(screen.getByRole('tab', { name }));
}

/** Accessible names of every tab currently carrying the unsaved dot. */
function dirtyTabs(): string[] {
  return screen.queryAllByRole('tab', { name: /unsaved changes/i }).map((t) => t.textContent ?? '');
}

describe('ProjectSettings - handleSave payload construction for github_credential', () => {
  it('untouched stale binding: saving an unrelated field omits github_credential from the PUT body', async () => {
    mocks.getProject.mockResolvedValue(baseConfig({ github_credential: 'ghost' }));
    mocks.adminListCredentials.mockResolvedValue([credential({ name: 'acme-pat' })]);
    mocks.updateProject.mockResolvedValue(
      baseConfig({ github_credential: 'ghost', repo: 'git@github.com:org/new.git' }),
    );

    await renderSettings();

    // "ghost" is not in the pool - GitHubCredentialSection shows the stale warning.
    await screen.findByText(/credential no longer exists/i);

    // Edit an unrelated field (repo URL) without touching the credential select.
    fireEvent.change(screen.getByLabelText(/repository url/i), {
      target: { value: 'git@github.com:org/new.git' },
    });

    const saveButton = screen.getByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    fireEvent.click(saveButton);

    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalled());
    const [, body] = mocks.updateProject.mock.calls[0];
    expect(body).not.toHaveProperty('github_credential');
  });

  it('changed binding to instance default: PUT body carries github_credential: ""', async () => {
    mocks.getProject.mockResolvedValue(baseConfig({ github_credential: 'acme-pat' }));
    mocks.adminListCredentials.mockResolvedValue([credential({ name: 'acme-pat' })]);
    mocks.updateProject.mockResolvedValue(baseConfig({ github_credential: '' }));

    await renderSettings();

    const select = await screen.findByRole('combobox', { name: /github credential/i });
    await waitFor(() => expect(select).toHaveValue('acme-pat'));

    fireEvent.change(select, { target: { value: '' } });

    const saveButton = screen.getByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    fireEvent.click(saveButton);

    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalled());
    const [, body] = mocks.updateProject.mock.calls[0];
    expect(body).toHaveProperty('github_credential', '');
  });
});

describe('ProjectSettings - handleSave payload construction for knowledge', () => {
  beforeEach(() => {
    mocks.useTheme.mockReturnValue({ chatEnabled: true, taskBackend: 'agent', knowledgeProviders: ['intent'] });
  });

  async function saveAndGetBody() {
    const saveButton = screen.getByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    fireEvent.click(saveButton);
    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalled());
    return mocks.updateProject.mock.calls[0][1];
  }

  it('untouched stale provider: saving an unrelated field omits both knowledge keys', async () => {
    mocks.getProject.mockResolvedValue(baseConfig({ knowledge_provider: 'ghost', knowledge_scope: 'p' }));
    mocks.updateProject.mockResolvedValue(baseConfig({ knowledge_provider: 'ghost', knowledge_scope: 'p' }));
    await renderSettings();
    fireEvent.change(screen.getByLabelText(/repository url/i), { target: { value: 'git@github.com:org/new.git' } });
    const body = await saveAndGetBody();
    expect(body).not.toHaveProperty('knowledge_provider');
    expect(body).not.toHaveProperty('knowledge_scope');
  });

  it('choosing a provider and scope sends both', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    mocks.updateProject.mockResolvedValue(baseConfig());
    await renderSettings();
    fireEvent.change(screen.getByRole('combobox', { name: /knowledge provider/i }), { target: { value: 'intent' } });
    fireEvent.change(screen.getByRole('textbox', { name: /knowledge scope/i }), { target: { value: 'payments' } });
    const body = await saveAndGetBody();
    expect(body.knowledge_provider).toBe('intent');
    expect(body.knowledge_scope).toBe('payments');
  });

  it('choosing None sends both keys as empty strings', async () => {
    mocks.getProject.mockResolvedValue(baseConfig({ knowledge_provider: 'intent', knowledge_scope: 'payments' }));
    mocks.updateProject.mockResolvedValue(baseConfig());
    await renderSettings();
    fireEvent.change(screen.getByRole('combobox', { name: /knowledge provider/i }), { target: { value: '' } });
    const body = await saveAndGetBody();
    expect(body.knowledge_provider).toBe('');
    expect(body.knowledge_scope).toBe('');
  });

  it('a knowledge edit marks the Source tab dirty', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    await renderSettings();
    expect(dirtyTabs()).toEqual([]);
    fireEvent.change(screen.getByRole('combobox', { name: /knowledge provider/i }), { target: { value: 'intent' } });
    expect(dirtyTabs()).toEqual(['Source (unsaved changes)']);
  });
});

describe('ProjectSettings - handleSave payload construction for remote_execution', () => {
  it('untouched: saving an unrelated field omits remote_execution from the PUT body', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    mocks.updateProject.mockResolvedValue(baseConfig({ repo: 'git@github.com:org/new.git' }));

    await renderSettings();

    // Edit an unrelated field (repo URL) without touching remote execution.
    fireEvent.change(screen.getByLabelText(/repository url/i), {
      target: { value: 'git@github.com:org/new.git' },
    });

    const saveButton = screen.getByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    fireEvent.click(saveButton);

    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalled());
    const [, body] = mocks.updateProject.mock.calls[0];
    expect(body).not.toHaveProperty('remote_execution');
  });

  it('changed: picking a task image sends the images-only payload', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    mocks.getBackendImages.mockResolvedValue({
      ok: true,
      images: [{ tags: ['ghcr.io/org/worker:latest'] }],
    });
    mocks.updateProject.mockResolvedValue(
      baseConfig({ remote_execution: { worker_image: 'ghcr.io/org/worker:latest' } }),
    );

    await renderSettings();
    openTab(/execution/i);

    const imageSelect = await screen.findByLabelText(/agent worker image/i);
    fireEvent.change(imageSelect, { target: { value: 'ghcr.io/org/worker:latest' } });

    const saveButton = screen.getByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    fireEvent.click(saveButton);

    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalled());
    const [, body] = mocks.updateProject.mock.calls[0];
    expect(body.remote_execution).toEqual({
      worker_image: 'ghcr.io/org/worker:latest',
      chat_worker_image: '',
    });
  });

  it('changed: picking a chat image sends chat_worker_image in the payload', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    mocks.getBackendImages.mockImplementation((backend: string) =>
      Promise.resolve({
        ok: true,
        images:
          backend === 'chat'
            ? [{ tags: ['contextmatrix-chat-worker:go-node'] }]
            : [{ tags: ['contextmatrix-agent-worker:go-node'] }],
      }),
    );
    mocks.updateProject.mockResolvedValue(
      baseConfig({ remote_execution: { chat_worker_image: 'contextmatrix-chat-worker:go-node' } }),
    );

    await renderSettings();
    openTab(/execution/i);

    const chatSelect = await screen.findByLabelText(/chat worker image/i);
    await screen.findByRole('option', { name: 'contextmatrix-chat-worker:go-node' });
    fireEvent.change(chatSelect, { target: { value: 'contextmatrix-chat-worker:go-node' } });

    const saveButton = screen.getByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    fireEvent.click(saveButton);

    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalled());
    const [, body] = mocks.updateProject.mock.calls[0];
    // The payload is always the two image fields - nothing else exists to send.
    expect(body.remote_execution).toEqual({
      worker_image: '',
      chat_worker_image: 'contextmatrix-chat-worker:go-node',
    });
  });

  it('task picker is gated on a configured task backend; no enable toggle exists', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());

    await renderSettings();
    openTab(/execution/i);
    expect(screen.getByLabelText(/agent worker image/i)).toBeInTheDocument();
    expect(screen.getByLabelText(/chat worker image/i)).toBeInTheDocument();
    expect(
      screen.queryByRole('checkbox', { name: /enable remote execution/i }),
    ).not.toBeInTheDocument();
  });

  it('task picker is hidden when no task backend is configured', async () => {
    mocks.useTheme.mockReturnValue({ chatEnabled: true, taskBackend: '' });
    mocks.getProject.mockResolvedValue(baseConfig());

    await renderSettings();
    openTab(/execution/i);
    expect(screen.queryByLabelText(/agent worker image/i)).not.toBeInTheDocument();
  });

  it('chat picker is hidden when chat_enabled is false', async () => {
    mocks.useTheme.mockReturnValue({ chatEnabled: false, taskBackend: 'agent' });
    mocks.getProject.mockResolvedValue(baseConfig());

    await renderSettings();
    openTab(/execution/i);
    expect(screen.queryByLabelText(/chat worker image/i)).not.toBeInTheDocument();
  });

  it('consecutive unrelated-field saves keep omitting remote_execution', async () => {
    mocks.getProject.mockResolvedValue(
      baseConfig({ remote_execution: { worker_image: 'ghcr.io/org/worker:latest' } }),
    );
    mocks.updateProject.mockImplementation((_project: string, input: { repo?: string }) =>
      Promise.resolve(
        baseConfig({
          repo: input.repo ?? '',
          remote_execution: { worker_image: 'ghcr.io/org/worker:latest' },
        }),
      ),
    );

    await renderSettings();

    const repoInput = screen.getByLabelText(/repository url/i);

    fireEvent.change(repoInput, { target: { value: 'git@github.com:org/two.git' } });
    await waitFor(() => expect(screen.getByRole('button', { name: /save/i })).not.toBeDisabled());
    fireEvent.click(screen.getByRole('button', { name: /save/i }));

    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalledTimes(1));
    expect(mocks.updateProject.mock.calls[0][1]).not.toHaveProperty('remote_execution');

    // The PUT response becoming the baseline must not leave the form dirty.
    await waitFor(() => expect(screen.getByRole('button', { name: /save/i })).toBeDisabled());

    fireEvent.change(repoInput, { target: { value: 'git@github.com:org/three.git' } });
    await waitFor(() => expect(screen.getByRole('button', { name: /save/i })).not.toBeDisabled());
    fireEvent.click(screen.getByRole('button', { name: /save/i }));

    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalledTimes(2));
    expect(mocks.updateProject.mock.calls[1][1]).not.toHaveProperty('remote_execution');
  });
});

describe('ProjectSettings - remote_execution edited while a save runs', () => {
  it('stays unsaved when the images changed after the save sent them', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    mocks.getBackendImages.mockResolvedValue({ ok: true, images: [{ tags: ['ghcr.io/org/worker:a'] }, { tags: ['ghcr.io/org/worker:b'] }] });
    let resolve!: (v: ProjectConfig) => void;
    mocks.updateProject.mockReturnValueOnce(new Promise<ProjectConfig>((r) => { resolve = r; }));
    await renderSettings();
    openTab(/execution/i);
    const imageSelect = await screen.findByLabelText(/agent worker image/i);
    fireEvent.change(imageSelect, { target: { value: 'ghcr.io/org/worker:a' } });
    fireEvent.click(screen.getByRole('button', { name: /save/i }));
    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalledOnce());

    fireEvent.change(imageSelect, { target: { value: 'ghcr.io/org/worker:b' } });
    await act(async () => { resolve(baseConfig({ remote_execution: { worker_image: 'ghcr.io/org/worker:a' } })); });

    expect(screen.getByRole('tab', { name: /^Execution/ }).querySelector('.ps-tab-dot')).not.toBeNull();
    mocks.updateProject.mockResolvedValue(baseConfig({ remote_execution: { worker_image: 'ghcr.io/org/worker:b' } }));
    fireEvent.click(screen.getByRole('button', { name: /save/i }));
    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalledTimes(2));
    expect(mocks.updateProject.mock.calls[1][1].remote_execution).toEqual({ worker_image: 'ghcr.io/org/worker:b', chat_worker_image: '' });
  });
});

describe('ProjectSettings - handleSave payload construction for verify', () => {
  it('untouched: saving an unrelated field omits verify from the PUT body', async () => {
    mocks.getProject.mockResolvedValue(baseConfig({ verify: { command: 'make test' } }));
    mocks.updateProject.mockResolvedValue(baseConfig({ repo: 'git@github.com:org/new.git' }));

    await renderSettings();

    fireEvent.change(screen.getByLabelText(/repository url/i), {
      target: { value: 'git@github.com:org/new.git' },
    });

    const saveButton = screen.getByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    fireEvent.click(saveButton);

    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalled());
    const [, body] = mocks.updateProject.mock.calls[0];
    expect(body).not.toHaveProperty('verify');
  });

  it('changed: setting a command, timeout, and env sends the full verify object', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    mocks.updateProject.mockResolvedValue(
      baseConfig({ verify: { command: 'make test', timeout_seconds: 300, env: ['JAVA_HOME'] } }),
    );

    await renderSettings();
    openTab(/execution/i);

    fireEvent.change(screen.getByLabelText(/verify command/i), {
      target: { value: 'make test' },
    });
    fireEvent.change(screen.getByLabelText(/timeout \(seconds\)/i), {
      target: { value: '300' },
    });
    fireEvent.change(screen.getByLabelText(/passthrough env names/i), {
      target: { value: 'JAVA_HOME, CGO_ENABLED' },
    });

    const saveButton = screen.getByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    fireEvent.click(saveButton);

    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalled());
    const [, body] = mocks.updateProject.mock.calls[0];
    expect(body.verify).toEqual({
      command: 'make test',
      timeout_seconds: 300,
      env: ['JAVA_HOME', 'CGO_ENABLED'],
    });
  });

  it('cleared: emptying every field sends a zero-value verify object (server clears it)', async () => {
    mocks.getProject.mockResolvedValue(
      baseConfig({ verify: { command: 'make test', timeout_seconds: 600 } }),
    );
    mocks.updateProject.mockResolvedValue(baseConfig());

    await renderSettings();
    openTab(/execution/i);

    fireEvent.change(screen.getByLabelText(/verify command/i), { target: { value: '' } });
    fireEvent.change(screen.getByLabelText(/timeout \(seconds\)/i), { target: { value: '' } });

    const saveButton = screen.getByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    fireEvent.click(saveButton);

    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalled());
    const [, body] = mocks.updateProject.mock.calls[0];
    // A zero-value verify object clears it on the server; env is omitted (empty
    // env carries no intent at the project level).
    expect(body.verify).toEqual({ command: '', timeout_seconds: 0 });
    expect(body.verify).not.toHaveProperty('env');
  });

  it('command only: omits env from the verify object so .board.yaml stays clean', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    mocks.updateProject.mockResolvedValue(baseConfig({ verify: { command: 'make test' } }));

    await renderSettings();
    openTab(/execution/i);

    fireEvent.change(screen.getByLabelText(/verify command/i), {
      target: { value: 'make test' },
    });

    const saveButton = screen.getByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    fireEvent.click(saveButton);

    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalled());
    const [, body] = mocks.updateProject.mock.calls[0];
    expect(body.verify).toEqual({ command: 'make test', timeout_seconds: 0 });
    expect(body.verify).not.toHaveProperty('env');
  });
});

describe('ProjectSettings - handleSave payload construction for card_defaults', () => {
  it('untouched: saving an unrelated field omits card_defaults from the PUT body', async () => {
    mocks.getProject.mockResolvedValue(baseConfig({ card_defaults: { autonomous: true } }));
    mocks.updateProject.mockResolvedValue(baseConfig({ card_defaults: { autonomous: true }, repo: 'x' }));

    await renderSettings();
    openTab(/automation/i);
    expect(screen.getByLabelText('Default autonomous mode')).toBeChecked();

    openTab(/source/i);
    fireEvent.change(screen.getByLabelText(/repository url/i), { target: { value: 'x' } });
    const saveButton = screen.getByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    fireEvent.click(saveButton);

    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalled());
    const [, body] = mocks.updateProject.mock.calls[0];
    expect(body).not.toHaveProperty('card_defaults');
  });

  it('changed: enabling autonomous and mob seats sends the full explicit block', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    mocks.updateProject.mockResolvedValue(
      baseConfig({ card_defaults: { autonomous: true, mob_participants: 3, mob_phases: ['review'] } }),
    );

    await renderSettings();
    openTab(/automation/i);
    fireEvent.click(screen.getByLabelText('Default autonomous mode'));
    fireEvent.change(screen.getByLabelText('Default mob seats'), { target: { value: '3' } });

    const saveButton = screen.getByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    fireEvent.click(saveButton);

    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalled());
    const [, body] = mocks.updateProject.mock.calls[0];
    expect(body.card_defaults).toEqual({
      autonomous: true,
      mob_participants: 3,
      mob_phases: ['review'],
      create_pr: true,
      await_ci: false,
      await_copilot_review: false,
    });
  });

  it('reset: turning a stored default back off sends the built-in block so the server clears it', async () => {
    mocks.getProject.mockResolvedValue(baseConfig({ card_defaults: { autonomous: true } }));
    mocks.updateProject.mockResolvedValue(baseConfig());

    await renderSettings();
    openTab(/automation/i);
    fireEvent.click(screen.getByLabelText('Default autonomous mode'));

    const saveButton = screen.getByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    fireEvent.click(saveButton);

    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalled());
    const [, body] = mocks.updateProject.mock.calls[0];
    expect(body.card_defaults).toEqual({
      autonomous: false,
      mob_participants: 0,
      create_pr: true,
      await_ci: false,
      await_copilot_review: false,
    });
  });

  it('Automation tab lists card defaults before task skills', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    await renderSettings();
    openTab(/automation/i);

    const defaults = screen.getByRole('heading', { name: /card defaults/i });
    const skills = screen.getByRole('heading', { name: /task skills/i });
    expect(defaults.compareDocumentPosition(skills) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });
});

describe('ProjectSettings - rail tabs, header and dirty state', () => {
  it('renders six tabs with Source active and only its panel visible', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    await renderSettings();

    const tabs = screen.getAllByRole('tab');
    expect(tabs).toHaveLength(6);
    ['Source', 'Workflow', 'Automation', 'Models', 'Execution', 'Danger'].forEach((name, i) =>
      expect(tabs[i]).toHaveAccessibleName(name),
    );
    expect(screen.getByRole('tab', { name: 'Source' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByRole('tabpanel', { name: 'Source' })).toBeVisible();
    expect(screen.getByLabelText(/repository url/i)).toBeVisible();
    // Other panels stay mounted (state and fetches survive tab switches) but hidden.
    expect(screen.queryByRole('button', { name: 'Remove todo' })).not.toBeInTheDocument();
    expect(screen.getByLabelText(/verify command/i)).not.toBeVisible();
  });

  it('switching to Workflow shows the state chips and hides the repository field', async () => {
    mocks.getProject.mockResolvedValue(baseConfig({ states: ['todo', 'stalled', 'not_planned'] }));
    await renderSettings();
    openTab(/workflow/i);

    expect(screen.getByRole('tab', { name: 'Workflow' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByRole('tabpanel', { name: 'Workflow' })).toBeVisible();
    expect(screen.getByRole('tab', { name: 'Workflow' })).toHaveAttribute(
      'aria-controls',
      screen.getByRole('tabpanel').id,
    );
    expect(screen.getByRole('button', { name: 'Remove todo' })).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Remove stalled' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Remove not_planned' })).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'todo to stalled' })).toBeVisible();
    expect(screen.getByLabelText(/repository url/i)).not.toBeVisible();
  });

  it('marks only the edited tab as unsaved and clears the mark after saving', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    mocks.updateProject.mockResolvedValue(baseConfig({ repo: 'git@github.com:org/new.git' }));
    await renderSettings();

    expect(screen.queryByRole('tab', { name: /unsaved changes/i })).not.toBeInTheDocument();

    fireEvent.change(screen.getByLabelText(/repository url/i), {
      target: { value: 'git@github.com:org/new.git' },
    });

    expect(screen.getByRole('tab', { name: /source.*unsaved changes/i })).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Workflow' })).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Execution' })).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: /save/i }));
    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalled());
    await waitFor(() =>
      expect(screen.queryByRole('tab', { name: /unsaved changes/i })).not.toBeInTheDocument(),
    );
  });

  it('keeps the unsaved mark on a tab while another tab is open', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    await renderSettings();
    openTab(/execution/i);
    fireEvent.change(screen.getByLabelText(/verify command/i), { target: { value: 'make test' } });
    openTab(/workflow/i);

    expect(screen.getByRole('tab', { name: /execution.*unsaved changes/i })).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Workflow' })).toHaveAttribute('aria-selected', 'true');
  });

  it('Discard restores the loaded config and disables Save', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    await renderSettings();

    expect(screen.queryByRole('button', { name: /discard/i })).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText(/repository url/i), {
      target: { value: 'git@github.com:org/new.git' },
    });
    await waitFor(() => expect(screen.getByRole('button', { name: /save/i })).not.toBeDisabled());

    fireEvent.click(screen.getByRole('button', { name: /discard/i }));

    expect(screen.getByLabelText(/repository url/i)).toHaveValue('git@github.com:org/alpha.git');
    expect(screen.getByRole('button', { name: /save/i })).toBeDisabled();
    expect(screen.queryByRole('button', { name: /discard/i })).not.toBeInTheDocument();
    expect(mocks.updateProject).not.toHaveBeenCalled();
  });

  it('header carries the display name, prefix chip and card count', async () => {
    mocks.getProject.mockResolvedValue(baseConfig({ boards_repo: 'alpha-boards' }));
    mocks.getCards.mockResolvedValue([{ id: 'ALPHA-1' }, { id: 'ALPHA-2' }]);
    await renderSettings();

    expect(screen.getByRole('heading', { name: 'Alpha' })).toBeInTheDocument();
    expect(screen.getByText('ALPHA')).toBeInTheDocument();
    expect(screen.getByText('2 cards')).toBeInTheDocument();
    // A single-repo instance has nothing to distinguish, so the repo stays out.
    expect(screen.queryByText('alpha-boards')).not.toBeInTheDocument();
  });

  it('header names the boards repo on a multi-repo instance', async () => {
    mocks.useTheme.mockReturnValue({
      chatEnabled: true,
      taskBackend: 'agent',
      boardsRepos: [{ name: 'alpha-boards' }, { name: 'team-boards' }],
    });
    mocks.getProject.mockResolvedValue(baseConfig({ boards_repo: 'alpha-boards' }));
    await renderSettings();

    expect(screen.getByText('alpha-boards')).toBeInTheDocument();
  });

  it('Danger tab explains why delete is blocked while cards exist', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    mocks.getCards.mockResolvedValue([{ id: 'ALPHA-1' }]);
    await renderSettings();
    openTab(/danger/i);

    expect(screen.getByRole('button', { name: /delete project/i })).toBeDisabled();
    expect(screen.getByText(/this project has 1 card\. delete every card first/i)).toBeInTheDocument();
  });

  it('read-only: swaps the buttons for the lock note, disables fields, tabs still switch', async () => {
    mocks.useOptionalAuth.mockReturnValue({
      mode: 'multi',
      user: { username: 'viewer', display_name: 'Viewer', is_admin: false },
    });
    mocks.getProject.mockResolvedValue(baseConfig());
    await renderSettings();

    expect(screen.queryByRole('button', { name: /save/i })).not.toBeInTheDocument();
    expect(screen.getByText(/only admins/i)).toBeInTheDocument();
    expect(screen.getByLabelText(/repository url/i)).toBeDisabled();

    openTab(/workflow/i);
    expect(screen.getByRole('button', { name: 'todo to in_progress' })).toBeDisabled();
  });

  it('"Constrain to selected skills" survives a tab switch before any skill is ticked', async () => {
    mocks.getTaskSkills.mockResolvedValue([{ name: 'go-development', description: 'Go' }]);
    mocks.getProject.mockResolvedValue(baseConfig());
    await renderSettings();
    openTab(/automation/i);
    fireEvent.click(screen.getByLabelText('Constrain to selected skills'));
    await screen.findByLabelText(/go-development/);
    openTab(/source/i);
    openTab(/automation/i);
    expect(screen.getByLabelText('Constrain to selected skills')).toBeChecked();
  });

  it('section fetches run once per page load, not once per tab visit', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    await renderSettings();
    openTab(/execution/i);
    openTab(/automation/i);
    openTab(/execution/i);
    openTab(/source/i);
    expect(mocks.getBackendImages).toHaveBeenCalledTimes(2);
    expect(mocks.getTaskSkills).toHaveBeenCalledTimes(1);
    expect(mocks.adminListCredentials).toHaveBeenCalledTimes(1);
  });

  it('switching project resets the active tab to Source and reloads', async () => {
    mocks.getProject.mockImplementation((p: string) =>
      Promise.resolve(baseConfig({ name: p, display_name: p, repo: `git@github.com:org/${p}.git` })),
    );
    const { rerender } = await renderSettings();
    openTab(/workflow/i);
    expect(screen.getByRole('tab', { name: 'Workflow' })).toHaveAttribute('aria-selected', 'true');
    rerender(<ProjectSettings project="beta" onUpdated={vi.fn()} onDeleted={vi.fn()} showToast={vi.fn()} />);
    await waitFor(() => expect(mocks.getProject).toHaveBeenCalledWith('beta'));
    expect(await screen.findByLabelText(/repository url/i)).toHaveValue('git@github.com:org/beta.git');
    expect(screen.getByRole('tab', { name: 'Source' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByRole('heading', { name: 'beta' })).toBeInTheDocument();
  });

  it('Discard is disabled and Save reads Saving… while a save is in flight', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    let resolve!: (v: ProjectConfig) => void;
    mocks.updateProject.mockReturnValue(new Promise<ProjectConfig>((r) => { resolve = r; }));
    await renderSettings();
    fireEvent.change(screen.getByLabelText(/repository url/i), { target: { value: 'x' } });
    fireEvent.click(screen.getByRole('button', { name: /save/i }));
    expect(await screen.findByRole('button', { name: 'Saving…' })).toBeDisabled();
    expect(screen.getByRole('button', { name: /discard/i })).toBeDisabled();
    await act(async () => { resolve(baseConfig({ repo: 'x' })); });
    expect(screen.queryByRole('button', { name: /discard/i })).not.toBeInTheDocument();
  });
});

describe('ProjectSettings - unsaved dots per tab', () => {
  beforeEach(() => {
    mocks.getProject.mockResolvedValue(baseConfig());
  });

  it('Workflow dots when a type is added', async () => {
    await renderSettings();
    openTab(/workflow/i);
    fireEvent.change(screen.getByLabelText('Types'), { target: { value: 'bug' } });
    fireEvent.click(screen.getAllByRole('button', { name: 'Add' })[1]);
    expect(dirtyTabs()).toEqual(['Workflow (unsaved changes)']);
  });

  it('Workflow dots when a transition is toggled', async () => {
    await renderSettings();
    openTab(/workflow/i);
    fireEvent.click(screen.getByRole('button', { name: 'done to todo' }));
    expect(dirtyTabs()).toEqual(['Workflow (unsaved changes)']);
  });

  it('Automation dots when a card default is toggled', async () => {
    await renderSettings();
    openTab(/automation/i);
    fireEvent.click(screen.getByLabelText('Default autonomous mode'));
    expect(dirtyTabs()).toEqual(['Automation (unsaved changes)']);
  });

  it('Automation dots when default skills change', async () => {
    await renderSettings();
    openTab(/automation/i);
    fireEvent.click(screen.getByLabelText('Mount no skills'));
    expect(dirtyTabs()).toEqual(['Automation (unsaved changes)']);
  });

  it('Source dots when issue import is switched on, and the save carries the fields', async () => {
    mocks.updateProject.mockResolvedValue(
      baseConfig({ github: { import_issues: true, labels: ['bug', 'help wanted'] } }),
    );
    await renderSettings();
    expect(screen.queryByLabelText(/filter by github labels/i)).not.toBeInTheDocument();
    fireEvent.click(screen.getByLabelText(/import open issues from github/i));
    fireEvent.change(screen.getByLabelText(/filter by github labels/i), {
      target: { value: 'bug, help wanted' },
    });
    expect(dirtyTabs()).toEqual(['Source (unsaved changes)']);
    fireEvent.click(screen.getByRole('button', { name: /save/i }));
    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalled());
    expect(mocks.updateProject.mock.calls[0][1].github).toEqual({
      import_issues: true,
      labels: ['bug', 'help wanted'],
    });
  });
});

describe('ProjectSettings - Discard across tabs', () => {
  it('Discard on a non-active tab resets that section and clears its dot', async () => {
    mocks.getProject.mockResolvedValue(baseConfig({ verify: { command: 'make test' } }));
    await renderSettings();
    openTab(/execution/i);
    fireEvent.change(screen.getByLabelText(/verify command/i), { target: { value: 'go test ./...' } });
    openTab(/source/i);
    expect(dirtyTabs()).toEqual(['Execution (unsaved changes)']);
    fireEvent.click(screen.getByRole('button', { name: /discard/i }));
    expect(dirtyTabs()).toHaveLength(0);
    openTab(/execution/i);
    expect(screen.getByLabelText(/verify command/i)).toHaveValue('make test');
  });

  it('Discard clears the remote_execution touched flag so a later save omits the key', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    mocks.getBackendImages.mockResolvedValue({ ok: true, images: [{ tags: ['ghcr.io/org/worker:latest'] }] });
    mocks.updateProject.mockResolvedValue(baseConfig({ repo: 'x' }));
    await renderSettings();
    openTab(/execution/i);
    const sel = await screen.findByLabelText(/agent worker image/i);
    await screen.findAllByRole('option', { name: 'ghcr.io/org/worker:latest' });
    fireEvent.change(sel, { target: { value: 'ghcr.io/org/worker:latest' } });
    expect(dirtyTabs()).toEqual(['Execution (unsaved changes)']);
    fireEvent.click(screen.getByRole('button', { name: /discard/i }));
    expect(dirtyTabs()).toHaveLength(0);
    expect(screen.getByRole('button', { name: /save/i })).toBeDisabled();
    expect(screen.getByLabelText(/agent worker image/i)).toHaveValue('');
    openTab(/source/i);
    fireEvent.change(screen.getByLabelText(/repository url/i), { target: { value: 'x' } });
    fireEvent.click(screen.getByRole('button', { name: /save/i }));
    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalled());
    expect(mocks.updateProject.mock.calls[0][1]).not.toHaveProperty('remote_execution');
  });

  it('visiting Execution without touching it keeps remote_execution out of the PUT body', async () => {
    mocks.getProject.mockResolvedValue(
      baseConfig({ remote_execution: { worker_image: 'ghcr.io/org/worker:latest' } }),
    );
    mocks.getBackendImages.mockResolvedValue({ ok: true, images: [{ tags: ['ghcr.io/org/worker:latest'] }] });
    mocks.updateProject.mockResolvedValue(baseConfig({ repo: 'x' }));
    await renderSettings();
    openTab(/execution/i);
    await screen.findAllByRole('option', { name: 'ghcr.io/org/worker:latest' });
    expect(dirtyTabs()).toHaveLength(0);
    openTab(/source/i);
    openTab(/execution/i);
    expect(dirtyTabs()).toHaveLength(0);
    openTab(/source/i);
    fireEvent.change(screen.getByLabelText(/repository url/i), { target: { value: 'x' } });
    fireEvent.click(screen.getByRole('button', { name: /save/i }));
    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalled());
    expect(mocks.updateProject.mock.calls[0][1]).not.toHaveProperty('remote_execution');
  });
});

describe('ProjectSettings - Danger tab delete flow', () => {
  it('zero cards enables delete; confirming calls deleteProject and onDeleted', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    const { onDeleted } = await renderSettings();
    openTab(/danger/i);
    const del = screen.getByRole('button', { name: 'Delete project' });
    expect(del).toBeEnabled();
    fireEvent.click(del);
    expect(mocks.deleteProject).not.toHaveBeenCalled();
    const dialog = screen.getByRole('dialog', { name: /delete project alpha\?/i });
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Delete' }));
    });
    expect(dialog).not.toBeInTheDocument();
    expect(mocks.deleteProject).toHaveBeenCalledWith('alpha');
    expect(onDeleted).toHaveBeenCalledOnce();
  });

  it('Cancel closes the dialog without deleting', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    await renderSettings();
    openTab(/danger/i);
    fireEvent.click(screen.getByRole('button', { name: 'Delete project' }));
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(mocks.deleteProject).not.toHaveBeenCalled();
  });

  it('read-only viewer cannot open the confirm even with zero cards', async () => {
    mocks.useOptionalAuth.mockReturnValue({
      mode: 'multi',
      user: { username: 'viewer', display_name: 'Viewer', is_admin: false },
    });
    mocks.getProject.mockResolvedValue(baseConfig());
    await renderSettings();
    openTab(/danger/i);
    expect(screen.getByRole('button', { name: 'Delete project' })).toBeDisabled();
  });
});

describe('ProjectSettings - proof of concept switch', () => {
  const pocToggle = () => screen.getByRole('checkbox', { name: /proof of concept/i });

  async function save() {
    const saveButton = screen.getByRole('button', { name: /save/i });
    await waitFor(() => expect(saveButton).not.toBeDisabled());
    fireEvent.click(saveButton);
    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalled());
    return mocks.updateProject.mock.calls[0][1];
  }

  it('untouched: saving an unrelated field omits poc from the PUT body', async () => {
    mocks.getProject.mockResolvedValue(baseConfig({ poc: true }));
    mocks.updateProject.mockResolvedValue(baseConfig({ poc: true, repo: 'git@github.com:org/new.git' }));
    await renderSettings();
    fireEvent.change(screen.getByLabelText(/repository url/i), {
      target: { value: 'git@github.com:org/new.git' },
    });
    expect(await save()).not.toHaveProperty('poc');
  });

  it('switching on marks Execution unsaved and sends poc: true', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    mocks.updateProject.mockResolvedValue(baseConfig({ poc: true }));
    await renderSettings();
    openTab(/execution/i);
    expect(pocToggle()).not.toBeChecked();
    fireEvent.click(pocToggle());
    expect(dirtyTabs()).toEqual(['Execution (unsaved changes)']);
    expect(await save()).toHaveProperty('poc', true);
  });

  it('switching off a POC project sends poc: false rather than omitting it', async () => {
    mocks.getProject.mockResolvedValue(baseConfig({ poc: true }));
    mocks.updateProject.mockResolvedValue(baseConfig());
    await renderSettings();
    openTab(/execution/i);
    expect(pocToggle()).toBeChecked();
    fireEvent.click(pocToggle());
    expect(await save()).toHaveProperty('poc', false);
  });

  it('the switch is described by text visible on the Execution tab', async () => {
    mocks.getProject.mockResolvedValue(baseConfig());
    await renderSettings();
    openTab(/execution/i);
    expect(pocToggle()).toHaveAccessibleDescription();
    const descId = pocToggle().getAttribute('aria-describedby');
    expect(descId).toBeTruthy();
    expect(document.getElementById(descId!)).toBeVisible();
  });

  it('read-only viewers see the switch disabled', async () => {
    mocks.useOptionalAuth.mockReturnValue({
      mode: 'multi',
      user: { username: 'viewer', display_name: 'Viewer', is_admin: false },
    });
    mocks.getProject.mockResolvedValue(baseConfig({ poc: true }));
    await renderSettings();
    openTab(/execution/i);
    expect(pocToggle()).toBeDisabled();
  });

  it('Discard restores the loaded poc value and clears the dot', async () => {
    mocks.getProject.mockResolvedValue(baseConfig({ poc: true }));
    await renderSettings();
    openTab(/execution/i);
    fireEvent.click(pocToggle());
    expect(pocToggle()).not.toBeChecked();
    fireEvent.click(screen.getByRole('button', { name: /discard/i }));
    expect(pocToggle()).toBeChecked();
    expect(dirtyTabs()).toHaveLength(0);
  });
});

describe('ProjectSettings - Models tab', () => {
  const ROW_HEIGHT = 40;
  const SAVED_CLAUDE_CODE = { reviewer: { models: ['opus'] } };
  const region = (name: string) => screen.getByRole('region', { name });
  const rowIds = (role: string) => within(region(role)).getAllByRole('listitem').map((li) => li.querySelector('.ms-id')?.textContent);
  const modelsTab = () => screen.getByRole('tab', { name: /^Models/ });
  const isModelsDirty = () => modelsTab().querySelector('.ps-tab-dot') !== null;
  const saveButton = () => screen.getByRole('button', { name: /save changes|saving/i });
  const channelButton = (name: string) => within(screen.getByRole('group', { name: 'LLM channel' })).getByRole('button', { name: new RegExp(`^${name}`) });
  const removeButton = (id: string, role: string) => within(region(role)).getByRole('button', { name: `Remove ${id} from ${role}` });

  async function renderModels() {
    mocks.getProject.mockResolvedValue(baseConfig());
    mocks.updateProject.mockImplementation(async (_project: string, input: Partial<ProjectConfig>) => baseConfig({ repo: input.repo }));
    const showToast = vi.fn();
    const onUpdated = vi.fn();
    const view = render(<ProjectSettings project="alpha" onUpdated={onUpdated} onDeleted={vi.fn()} showToast={showToast} />);
    await screen.findByLabelText(/repository url/i);
    fireEvent.click(modelsTab());
    await screen.findByRole('region', { name: 'Coder' });
    // The endpoint list answers last; the Add buttons wait for it.
    await waitFor(() => expect(mocks.getChannelModels).toHaveBeenCalledWith('endpoint'));
    await act(async () => {});
    return { ...view, showToast, onUpdated };
  }

  function deferred<T>() {
    let resolve!: (v: T) => void;
    let reject!: (e: unknown) => void;
    const promise = new Promise<T>((res, rej) => {
      resolve = res;
      reject = rej;
    });
    return { promise, resolve, reject };
  }

  it('a role with a project row gets the editor; a role without one shows its global row read-only', async () => {
    await renderModels();

    expect(region('Coder')).toHaveAttribute('data-scope', 'project');
    expect(rowIds('Coder')).toEqual(['qwen/qwen3-coder', 'deepseek/deepseek-v4-flash']);
    expect(region('Coder').querySelectorAll('button.ms-grip')).toHaveLength(2);
    expect(removeButton('qwen/qwen3-coder', 'Coder')).toBeEnabled();
    expect(within(region('Coder')).getByRole('button', { name: 'Add a model to Coder' })).toBeEnabled();
    expect(within(region('Coder')).getByRole('button', { name: 'Use the global Coder row' })).toBeEnabled();

    for (const [role, ids] of [
      ['Orchestrator', ['anthropic/claude-sonnet-5.5', 'openai/gpt-5.5']],
      ['Reviewer', ['openai/gpt-5.5']],
    ] as const) {
      expect(region(role)).toHaveAttribute('data-scope', 'inherited');
      expect(rowIds(role)).toEqual(ids);
      // No grip, no remove and no add: the one button is the override.
      expect(within(region(role)).getAllByRole('button').map((b) => b.getAttribute('aria-label'))).toEqual([`Override ${role} for this project`]);
    }

    // The read-only panels carry the modifier the bottom spacing hangs on.
    expect(region('Orchestrator')).toHaveClass('ms-role--readonly');
    expect(region('Coder')).not.toHaveClass('ms-role--readonly');
    // Role titles sit under the page title (h2) and the Models eyebrow (h3).
    for (const role of ['Orchestrator', 'Coder', 'Reviewer']) expect(screen.getByRole('heading', { level: 4, name: role })).toBeInTheDocument();
  });

  it('on Claude Code only a role with a project row has an effort select', async () => {
    await renderModels();
    fireEvent.click(channelButton('Claude Code'));

    // The global orchestrator row has an effort, but the project has no row for it.
    expect(within(region('Orchestrator')).queryByRole('combobox', { name: 'Orchestrator effort' })).not.toBeInTheDocument();
    expect(within(region('Reviewer')).getByRole('combobox', { name: 'Reviewer effort' })).toBeEnabled();
  });

  it('a Models-only save sends only the rows PUT, carrying both channels, and moves the baseline', async () => {
    const { showToast } = await renderModels();
    fireEvent.click(removeButton('qwen/qwen3-coder', 'Coder'));
    expect(isModelsDirty()).toBe(true);

    fireEvent.click(saveButton());

    await waitFor(() => expect(showToast).toHaveBeenCalledWith('Project settings saved', 'success'));
    expect(mocks.putProjectModelRows).toHaveBeenCalledOnce();
    expect(mocks.putProjectModelRows).toHaveBeenCalledWith('alpha', {
      endpoint: { coder: { models: ['deepseek/deepseek-v4-flash'] } },
      claude_code: SAVED_CLAUDE_CODE,
    });
    expect(mocks.updateProject).not.toHaveBeenCalled();
    expect(showToast).toHaveBeenCalledOnce();
    expect(isModelsDirty()).toBe(false);
    expect(rowIds('Coder')).toEqual(['deepseek/deepseek-v4-flash']);
    expect(saveButton()).toBeDisabled();
  });

  it('a save of the Claude Code rows alone still sends the endpoint rows as saved', async () => {
    await renderModels();
    fireEvent.click(channelButton('Claude Code'));
    fireEvent.click(removeButton('opus', 'Reviewer'));

    fireEvent.click(saveButton());

    await waitFor(() => expect(mocks.putProjectModelRows).toHaveBeenCalledOnce());
    expect(mocks.putProjectModelRows).toHaveBeenCalledWith('alpha', { endpoint: projectRows().endpoint, claude_code: {} });
  });

  it('a mixed save sends the rows first, then the project, with one success toast', async () => {
    const { showToast } = await renderModels();
    fireEvent.click(removeButton('qwen/qwen3-coder', 'Coder'));
    fireEvent.click(screen.getByRole('tab', { name: /^Source/ }));
    fireEvent.change(screen.getByLabelText(/repository url/i), { target: { value: 'git@github.com:org/new.git' } });

    fireEvent.click(saveButton());

    await waitFor(() => expect(mocks.updateProject).toHaveBeenCalledOnce());
    expect(mocks.putProjectModelRows).toHaveBeenCalledOnce();
    expect(mocks.putProjectModelRows.mock.invocationCallOrder[0]).toBeLessThan(mocks.updateProject.mock.invocationCallOrder[0]);
    expect(mocks.updateProject.mock.calls[0][1]).toHaveProperty('repo', 'git@github.com:org/new.git');
    await waitFor(() => expect(showToast).toHaveBeenCalledOnce());
    expect(showToast).toHaveBeenCalledWith('Project settings saved', 'success');
    expect(dirtyTabs()).toEqual([]);
  });

  it('a refused rows save shows the details, sends no project PUT and keeps every edit', async () => {
    mocks.putProjectModelRows.mockRejectedValue({ code: 'VALIDATION_ERROR', error: 'invalid model row', details: 'endpoint: coder row: "x": blacklisted: broken' });
    const { showToast } = await renderModels();
    fireEvent.click(removeButton('qwen/qwen3-coder', 'Coder'));
    fireEvent.click(screen.getByRole('tab', { name: /^Source/ }));
    fireEvent.change(screen.getByLabelText(/repository url/i), { target: { value: 'git@github.com:org/new.git' } });

    fireEvent.click(saveButton());

    await waitFor(() => expect(showToast).toHaveBeenCalledWith('invalid model row: endpoint: coder row: "x": blacklisted: broken', 'error'));
    expect(mocks.updateProject).not.toHaveBeenCalled();
    expect(showToast).toHaveBeenCalledOnce();
    expect(isModelsDirty()).toBe(true);
    expect(screen.getByRole('tab', { name: /^Source/ }).querySelector('.ps-tab-dot')).not.toBeNull();
    expect(saveButton()).toBeEnabled();
  });

  it('Discard resets the Models drafts with the rest of the page', async () => {
    await renderModels();
    fireEvent.click(removeButton('qwen/qwen3-coder', 'Coder'));
    fireEvent.click(channelButton('Claude Code'));
    fireEvent.click(removeButton('opus', 'Reviewer'));
    fireEvent.click(channelButton('OpenRouter'));

    fireEvent.click(screen.getByRole('button', { name: /discard/i }));

    expect(rowIds('Coder')).toEqual(['qwen/qwen3-coder', 'deepseek/deepseek-v4-flash']);
    expect(isModelsDirty()).toBe(false);
    expect(channelButton('Claude Code')).not.toHaveAccessibleName(/unsaved changes/);
    expect(saveButton()).toBeDisabled();
    expect(mocks.putProjectModelRows).not.toHaveBeenCalled();
  });

  it('the channel switch opens on the active channel and marks each channel with unsaved project edits', async () => {
    llmChannel.view = channelView('claude_code');
    await renderModels();
    expect(channelButton('Claude Code')).toHaveAttribute('aria-pressed', 'true');
    expect(channelButton('OpenRouter')).toHaveAttribute('aria-pressed', 'false');
    expect(screen.getByRole('region', { name: 'Reviewer' }).getAttribute('data-channel')).toBe('claude_code');

    fireEvent.click(channelButton('OpenRouter'));
    expect(channelButton('OpenRouter')).toHaveAttribute('aria-pressed', 'true');
    fireEvent.click(removeButton('qwen/qwen3-coder', 'Coder'));

    expect(channelButton('OpenRouter')).toHaveAccessibleName(/unsaved changes/);
    expect(channelButton('OpenRouter').querySelector('.ps-tab-dot')).not.toBeNull();
    expect(channelButton('Claude Code')).not.toHaveAccessibleName(/unsaved changes/);
    expect(channelButton('Claude Code').querySelector('.ps-tab-dot')).toBeNull();
  });

  it('has no channel switch when the rows list one channel', async () => {
    mocks.getProjectModelRows.mockResolvedValue(modelRowsResponse({ channels: ['endpoint'] }));
    llmChannel.view = channelView('claude_code');
    await renderModels();

    expect(screen.queryByRole('group', { name: 'LLM channel' })).not.toBeInTheDocument();
    // A lone channel is the active one whatever the mode, so it is the one shown.
    expect(region('Coder').getAttribute('data-channel')).toBe('endpoint');
  });

  it('a blacklisted model from the endpoint list is flagged and cannot be added to a project row', async () => {
    mocks.getProjectModelRows.mockResolvedValue(
      modelRowsResponse({ project: { endpoint: { coder: { models: ['qwen/qwen3-coder', 'moonshotai/kimi-k3'] } }, claude_code: {} } }),
    );
    await renderModels();
    const flagged = within(region('Coder')).getAllByRole('listitem')[1];
    expect(flagged).toHaveClass('ms-row--flag-bl');
    fireEvent.click(removeButton('moonshotai/kimi-k3', 'Coder'));

    fireEvent.click(within(region('Coder')).getByRole('button', { name: 'Add a model to Coder' }));
    const input = screen.getByRole('combobox', { name: 'Search models' });
    fireEvent.change(input, { target: { value: 'moonshotai/kimi-k3' } });
    fireEvent.keyDown(input, { key: 'Enter' });

    expect(document.getElementById(input.getAttribute('aria-activedescendant') ?? '')).toHaveAttribute('aria-disabled', 'true');
    expect(rowIds('Coder')).toEqual(['qwen/qwen3-coder']);
  });

  it('a failed rows load shows in the Models tab only and leaves the rest of the page working', async () => {
    mocks.getProjectModelRows.mockRejectedValue({ code: 'INTERNAL_ERROR', error: 'failed to read model rows' });
    mocks.getProject.mockResolvedValue(baseConfig());
    mocks.updateProject.mockResolvedValue(baseConfig({ repo: 'git@github.com:org/new.git' }));
    const showToast = vi.fn();
    render(<ProjectSettings project="alpha" onUpdated={vi.fn()} onDeleted={vi.fn()} showToast={showToast} />);
    await screen.findByLabelText(/repository url/i);

    fireEvent.click(modelsTab());
    expect(await within(screen.getByRole('tabpanel', { name: /^Models/ })).findByRole('alert')).toHaveTextContent('failed to read model rows');
    expect(screen.queryByRole('region', { name: 'Coder' })).not.toBeInTheDocument();
    expect(isModelsDirty()).toBe(false);

    fireEvent.click(screen.getByRole('tab', { name: /^Source/ }));
    fireEvent.change(screen.getByLabelText(/repository url/i), { target: { value: 'git@github.com:org/new.git' } });
    fireEvent.click(saveButton());

    await waitFor(() => expect(showToast).toHaveBeenCalledWith('Project settings saved', 'success'));
    expect(mocks.updateProject).toHaveBeenCalledOnce();
    expect(mocks.putProjectModelRows).not.toHaveBeenCalled();
  });

  it('switching project drops the Models drafts and loads the new project rows', async () => {
    const { rerender } = await renderModels();
    fireEvent.click(removeButton('qwen/qwen3-coder', 'Coder'));
    expect(isModelsDirty()).toBe(true);

    rerender(<ProjectSettings project="beta" onUpdated={vi.fn()} onDeleted={vi.fn()} showToast={vi.fn()} />);
    await waitFor(() => expect(mocks.getProjectModelRows).toHaveBeenCalledWith('beta'));
    await screen.findByLabelText(/repository url/i);
    fireEvent.click(modelsTab());
    await screen.findByRole('region', { name: 'Coder' });

    expect(isModelsDirty()).toBe(false);
    expect(rowIds('Coder')).toEqual(['qwen/qwen3-coder', 'deepseek/deepseek-v4-flash']);
  });

  it("a rows answer that arrives after a project switch never becomes the new project's rows", async () => {
    const put = deferred<ProjectModelRowsResponse>();
    mocks.putProjectModelRows.mockReturnValue(put.promise);
    mocks.getProjectModelRows.mockImplementation(async (p: string) =>
      p === 'beta' ? modelRowsResponse({ project: { endpoint: { coder: { models: ['z-ai/glm-5.3'] } }, claude_code: {} } }) : modelRowsResponse(),
    );
    const { rerender } = await renderModels();
    fireEvent.click(removeButton('qwen/qwen3-coder', 'Coder'));
    fireEvent.click(saveButton());
    await waitFor(() => expect(mocks.putProjectModelRows).toHaveBeenCalledOnce());

    rerender(<ProjectSettings project="beta" onUpdated={vi.fn()} onDeleted={vi.fn()} showToast={vi.fn()} />);
    await screen.findByLabelText(/repository url/i);
    fireEvent.click(modelsTab());
    await waitFor(() => expect(rowIds('Coder')).toEqual(['z-ai/glm-5.3']));
    await act(async () => {
      put.resolve(savedAnswer({ endpoint: { coder: { models: ['deepseek/deepseek-v4-flash'] } }, claude_code: SAVED_CLAUDE_CODE }));
    });

    expect(rowIds('Coder')).toEqual(['z-ai/glm-5.3']);
    expect(isModelsDirty()).toBe(false);
  });

  describe('a save that outlives a switch to another project', () => {
    const projectConfig = (p: string) => baseConfig({ name: p, display_name: p, repo: `git@github.com:org/${p}.git` });

    async function editAndSave() {
      const view = await renderModels();
      fireEvent.click(screen.getByRole('tab', { name: /^Source/ }));
      fireEvent.change(screen.getByLabelText(/repository url/i), { target: { value: 'git@github.com:org/new.git' } });
      return view;
    }

    async function switchToBeta(rerender: (ui: ReactElement) => void, onUpdated: () => void, showToast: () => void) {
      mocks.getProject.mockImplementation(async (p: string) => projectConfig(p));
      rerender(<ProjectSettings project="beta" onUpdated={onUpdated} onDeleted={vi.fn()} showToast={showToast} />);
      expect(await screen.findByLabelText(/repository url/i)).toHaveValue('git@github.com:org/beta.git');
    }

    it("still sends the old project's PUT once its rows PUT answers, and lets nothing of it reach the new page", async () => {
      const put = deferred<ProjectModelRowsResponse>();
      mocks.putProjectModelRows.mockReturnValue(put.promise);
      const { rerender, onUpdated, showToast } = await editAndSave();
      fireEvent.click(modelsTab());
      fireEvent.click(removeButton('qwen/qwen3-coder', 'Coder'));
      fireEvent.click(saveButton());
      await waitFor(() => expect(mocks.putProjectModelRows).toHaveBeenCalledOnce());

      await switchToBeta(rerender, onUpdated, showToast);
      await act(async () => {
        put.resolve(savedAnswer({ endpoint: { coder: { models: ['deepseek/deepseek-v4-flash'] } }, claude_code: SAVED_CLAUDE_CODE }));
      });

      await waitFor(() => expect(mocks.updateProject).toHaveBeenCalledOnce());
      expect(mocks.updateProject.mock.calls[0][0]).toBe('alpha');
      expect(mocks.updateProject.mock.calls[0][1]).toHaveProperty('repo', 'git@github.com:org/new.git');
      await act(async () => {});
      expect(showToast).not.toHaveBeenCalled();
      expect(onUpdated).not.toHaveBeenCalled();
      expect(screen.getByLabelText(/repository url/i)).toHaveValue('git@github.com:org/beta.git');
      expect(dirtyTabs()).toEqual([]);
    });

    it("keeps the old project's saved config off the new page", async () => {
      const update = deferred<ProjectConfig>();
      const { rerender, onUpdated, showToast } = await editAndSave();
      mocks.updateProject.mockReturnValue(update.promise);
      fireEvent.click(saveButton());
      await waitFor(() => expect(mocks.updateProject).toHaveBeenCalledOnce());

      await switchToBeta(rerender, onUpdated, showToast);
      await act(async () => {
        update.resolve(baseConfig({ repo: 'git@github.com:org/new.git' }));
      });

      expect(showToast).not.toHaveBeenCalled();
      expect(onUpdated).not.toHaveBeenCalled();
      expect(screen.getByLabelText(/repository url/i)).toHaveValue('git@github.com:org/beta.git');
      expect(dirtyTabs()).toEqual([]);
    });
  });

  it.each([
    ['ends at the saved rows', ['qwen/qwen3-coder', 'deepseek/deepseek-v4-flash'], true],
    ['ends somewhere else', ['deepseek/deepseek-v4-flash', 'z-ai/glm-5.3'], true],
    ['ends at the rows sent', ['deepseek/deepseek-v4-flash'], false],
  ])('an edit made while the rows PUT is held open, which %s, is kept and dirties the tab when it differs from the answer', async (_case, edited, dirtyAfter) => {
    const put = deferred<ProjectModelRowsResponse>();
    mocks.putProjectModelRows.mockReturnValue(put.promise);
    const { showToast } = await renderModels();
    fireEvent.click(removeButton('qwen/qwen3-coder', 'Coder'));
    fireEvent.click(saveButton());
    await waitFor(() => expect(mocks.putProjectModelRows).toHaveBeenCalledOnce());

    act(() => modelDrafts.current!.setModels('endpoint', 'coder', ['z-ai/glm-5.3']));
    act(() => modelDrafts.current!.setModels('endpoint', 'coder', edited));
    await act(async () => {
      put.resolve(savedAnswer({ endpoint: { coder: { models: ['deepseek/deepseek-v4-flash'] } }, claude_code: SAVED_CLAUDE_CODE }));
    });

    await waitFor(() => expect(showToast).toHaveBeenCalledWith('Project settings saved', 'success'));
    expect(rowIds('Coder')).toEqual(edited);
    expect(isModelsDirty()).toBe(dirtyAfter);
    expect(channelButton('OpenRouter').querySelector('.ps-tab-dot') !== null).toBe(dirtyAfter);
    expect(saveButton()).toHaveProperty('disabled', !dirtyAfter);
    expect(mocks.updateProject).not.toHaveBeenCalled();
  });

  describe('inherited and overridden roles', () => {
    const overrideButton = (role: string) => within(region(role)).getByRole('button', { name: `Override ${role} for this project` });
    const useGlobalButton = (role: string) => within(region(role)).getByRole('button', { name: `Use the global ${role} row` });
    const removeRowButton = (role: string) => within(region(role)).getByRole('button', { name: `Remove the project ${role} row` });

    it('Override copies the global row, models and effort, dirties the tab and moves focus to Use the global row', async () => {
      await renderModels();
      fireEvent.click(channelButton('Claude Code'));
      expect(region('Orchestrator').querySelector('.ms-effort-line')).toHaveTextContent(/high/);

      fireEvent.click(overrideButton('Orchestrator'));

      expect(modelDrafts.current!.rowsFor('claude_code').orchestrator).toEqual({ models: ['opus'], effort: 'high' });
      expect(region('Orchestrator')).toHaveAttribute('data-scope', 'project');
      expect(region('Orchestrator').querySelector('.ms-effort-line')).toBeNull();
      expect(within(region('Orchestrator')).getByRole('combobox', { name: 'Orchestrator effort' })).toHaveValue('high');
      expect(useGlobalButton('Orchestrator')).toHaveFocus();
      expect(isModelsDirty()).toBe(true);
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
      expect(screen.getByTestId('ms-live').textContent).not.toBe('');

      // Still the one-model slot at project scope: a pick replaces the model and keeps the row's effort.
      fireEvent.click(within(region('Orchestrator')).getByRole('button', { name: 'Change the Orchestrator model' }));
      const input = screen.getByRole('combobox', { name: 'Search models' });
      fireEvent.change(input, { target: { value: 'sonnet' } });
      fireEvent.keyDown(input, { key: 'Enter' });
      expect(modelDrafts.current!.rowsFor('claude_code').orchestrator).toEqual({ models: ['sonnet'], effort: 'high' });

      fireEvent.click(saveButton());
      await waitFor(() => expect(mocks.putProjectModelRows).toHaveBeenCalledOnce());
      expect(mocks.putProjectModelRows.mock.calls[0][1].claude_code).toEqual({
        orchestrator: { models: ['sonnet'], effort: 'high' },
        reviewer: { models: ['opus'] },
      });
    });

    it('Use the global row drops the project row from the draft and moves focus to Override', async () => {
      await renderModels();
      fireEvent.click(useGlobalButton('Coder'));

      expect(modelDrafts.current!.rowsFor('endpoint').coder).toBeUndefined();
      expect(region('Coder')).toHaveAttribute('data-scope', 'inherited');
      expect(rowIds('Coder')).toEqual(['deepseek/deepseek-v4-flash', 'z-ai/glm-5.3']);
      expect(overrideButton('Coder')).toHaveFocus();
      expect(isModelsDirty()).toBe(true);

      fireEvent.click(saveButton());
      await waitFor(() => expect(mocks.putProjectModelRows).toHaveBeenCalledOnce());
      expect(mocks.putProjectModelRows.mock.calls[0][1].endpoint).toEqual({});
    });

    it('Override then Use the global row leaves the draft clean', async () => {
      await renderModels();
      fireEvent.click(overrideButton('Reviewer'));
      expect(isModelsDirty()).toBe(true);

      fireEvent.click(useGlobalButton('Reviewer'));

      expect(isModelsDirty()).toBe(false);
      expect(overrideButton('Reviewer')).toHaveFocus();
    });

    it('with no global row, Override starts an empty row with its picker open, and the button removes the project row', async () => {
      await renderModels();
      fireEvent.click(channelButton('Claude Code'));
      expect(region('Coder').querySelector('.ms-empty')).not.toBeNull();
      // No global row, so no global effort to show.
      expect(region('Coder').querySelector('.ms-effort-line')).toBeNull();

      fireEvent.click(overrideButton('Coder'));

      expect(modelDrafts.current!.rowsFor('claude_code').coder).toEqual({ models: [] });
      expect(screen.getByRole('dialog')).toBeInTheDocument();
      await waitFor(() => expect(screen.getByRole('combobox', { name: 'Search models' })).toHaveFocus());
      expect(isModelsDirty()).toBe(true);

      fireEvent.click(removeRowButton('Coder'));

      expect(modelDrafts.current!.rowsFor('claude_code').coder).toBeUndefined();
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
      expect(overrideButton('Coder')).toHaveFocus();
      expect(isModelsDirty()).toBe(false);
    });

    it('with no global row and the gateway list still loading, Override opens no picker and focuses Remove project row', async () => {
      const response = modelRowsResponse();
      delete response.global.endpoint.reviewer;
      mocks.getProjectModelRows.mockResolvedValue(response);
      mocks.getChannelModels.mockReturnValue(new Promise(() => {}));
      await renderModels();

      fireEvent.click(overrideButton('Reviewer'));

      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
      expect(removeRowButton('Reviewer')).toHaveFocus();
      expect(within(region('Reviewer')).getByRole('button', { name: 'Add a model to Reviewer' })).toBeDisabled();
    });

    it('Use the global row closes the role\'s picker, so the next Override does not reopen it', async () => {
      await renderModels();
      fireEvent.click(overrideButton('Reviewer'));
      fireEvent.click(within(region('Reviewer')).getByRole('button', { name: 'Add a model to Reviewer' }));
      expect(screen.getByRole('dialog')).toBeInTheDocument();

      fireEvent.click(useGlobalButton('Reviewer'));
      fireEvent.click(overrideButton('Reviewer'));

      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
      expect(useGlobalButton('Reviewer')).toHaveFocus();
    });

    it('an emptied project row saves as no row, and the role is inherited once the answer lands', async () => {
      const { showToast } = await renderModels();
      fireEvent.click(removeButton('qwen/qwen3-coder', 'Coder'));
      fireEvent.click(removeButton('deepseek/deepseek-v4-flash', 'Coder'));
      expect(region('Coder')).toHaveAttribute('data-scope', 'project');
      expect(region('Coder').querySelector('.ms-empty')).not.toBeNull();

      fireEvent.click(saveButton());

      await waitFor(() => expect(showToast).toHaveBeenCalledWith('Project settings saved', 'success'));
      expect(mocks.putProjectModelRows).toHaveBeenCalledWith('alpha', { endpoint: {}, claude_code: SAVED_CLAUDE_CODE });
      expect(region('Coder')).toHaveAttribute('data-scope', 'inherited');
      expect(rowIds('Coder')).toEqual(['deepseek/deepseek-v4-flash', 'z-ai/glm-5.3']);
      expect(isModelsDirty()).toBe(false);
    });

    it('an inherited row flags a blacklisted entry from the endpoint list', async () => {
      const response = modelRowsResponse();
      response.global.endpoint.reviewer = { models: ['openai/gpt-5.5', 'moonshotai/kimi-k3'] };
      mocks.getProjectModelRows.mockResolvedValue(response);
      await renderModels();
      await waitFor(() => expect(within(region('Reviewer')).getAllByRole('listitem')[1]).toHaveClass('ms-row--flag-bl'));
      expect(within(region('Reviewer')).getAllByRole('listitem')[0]).not.toHaveClass('ms-row--flag-bl');
    });
  });

  it('a picker open when the view moves the tab to the active channel does not reopen on the way back', async () => {
    llmChannel.view = null;
    const { rerender, onUpdated, showToast } = await renderModels();
    // Two channels and no view yet: the first channel shows, under its fallback name.
    expect(channelButton('Endpoint')).toHaveAttribute('aria-pressed', 'true');
    fireEvent.click(within(region('Coder')).getByRole('button', { name: 'Add a model to Coder' }));
    expect(screen.getByRole('dialog')).toBeInTheDocument();

    llmChannel.view = channelView('claude_code');
    rerender(<ProjectSettings project="alpha" onUpdated={onUpdated} onDeleted={vi.fn()} showToast={showToast} />);
    expect(channelButton('Claude Code')).toHaveAttribute('aria-pressed', 'true');
    fireEvent.click(channelButton('OpenRouter'));

    expect(region('Coder')).toHaveAttribute('data-channel', 'endpoint');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  describe('a keyboard move left lifted', () => {
    // dnd-kit's keyboard sorting reads the rows' rects; jsdom lays nothing out, so rows stack in DOM order.
    beforeEach(() => {
      Object.defineProperty(HTMLElement.prototype, 'getBoundingClientRect', {
        configurable: true,
        value(this: HTMLElement) {
          const parent = this.parentElement;
          const index = this.matches('li.ms-row') && parent ? [...parent.children].indexOf(this) : -1;
          const top = index < 0 ? 0 : 40 + index * ROW_HEIGHT;
          const height = index < 0 ? 0 : ROW_HEIGHT;
          const width = index < 0 ? 0 : 600;
          return { x: 0, y: top, top, left: 0, width, height, right: width, bottom: top + height, toJSON: () => ({}) };
        },
      });
    });
    afterEach(() => {
      Reflect.deleteProperty(HTMLElement.prototype, 'getBoundingClientRect');
    });

    const grip = (role: string) => within(region(role)).getAllByRole('listitem')[0].querySelector<HTMLButtonElement>('button.ms-grip')!;
    const key = (code: string, k = code) => fireEvent.keyDown(document.activeElement ?? document.body, { key: k, code });
    const override = (role: string) => fireEvent.click(within(region(role)).getByRole('button', { name: `Override ${role} for this project` }));
    const useGlobal = (role: string) => fireEvent.click(within(region(role)).getByRole('button', { name: `Use the global ${role} row` }));

    /** Lifts a role's first entry with Space and moves it down one place, without dropping it. */
    async function liftAndMove(role: string) {
      act(() => grip(role).focus());
      key('Space', ' ');
      await act(() => new Promise((resolve) => setTimeout(resolve, 0)));
      key('ArrowDown');
    }

    it('drops on Enter while the row stays a project row', async () => {
      await renderModels();
      override('Orchestrator');
      await liftAndMove('Orchestrator');
      key('Enter');
      expect(modelDrafts.current!.rowsFor('endpoint').orchestrator?.models).toEqual(['openai/gpt-5.5', 'anthropic/claude-sonnet-5.5']);
    });

    it.each([
      ['Use the global row', () => useGlobal('Orchestrator')],
      ['Discard', () => fireEvent.click(screen.getByRole('button', { name: /discard/i }))],
    ])('%s on an unsaved override abandons it: the next Enter brings no project row back', async (_action, leave) => {
      await renderModels();
      override('Orchestrator');
      await liftAndMove('Orchestrator');

      leave();
      key('Enter');

      expect(modelDrafts.current!.rowsFor('endpoint').orchestrator).toBeUndefined();
      expect(region('Orchestrator')).toHaveAttribute('data-scope', 'inherited');
      expect(isModelsDirty()).toBe(false);
    });

    it('Use the global row on a saved project row abandons it: the next Enter does not restore the row', async () => {
      await renderModels();
      await liftAndMove('Coder');

      useGlobal('Coder');
      key('Enter');

      expect(modelDrafts.current!.rowsFor('endpoint').coder).toBeUndefined();
      expect(region('Coder')).toHaveAttribute('data-scope', 'inherited');
    });

    it('a channel switch abandons it: the next Enter changes no draft', async () => {
      await renderModels();
      await liftAndMove('Coder');

      fireEvent.click(channelButton('Claude Code'));
      key('Enter');

      expect(modelDrafts.current!.rowsFor('endpoint').coder?.models).toEqual(['qwen/qwen3-coder', 'deepseek/deepseek-v4-flash']);
      expect(isModelsDirty()).toBe(false);
    });
  });

  describe('read-only viewers', () => {
    // dnd-kit's sorting reads the rows' rects; jsdom lays nothing out, so rows stack in DOM order.
    beforeEach(() => {
      mocks.useOptionalAuth.mockReturnValue({ mode: 'multi', user: { username: 'viewer', display_name: 'Viewer', is_admin: false } });
      Object.defineProperty(HTMLElement.prototype, 'getBoundingClientRect', {
        configurable: true,
        value(this: HTMLElement) {
          const parent = this.parentElement;
          const index = this.matches('li.ms-row') && parent ? [...parent.children].indexOf(this) : -1;
          const top = index < 0 ? 0 : 40 + index * ROW_HEIGHT;
          const height = index < 0 ? 0 : ROW_HEIGHT;
          const width = index < 0 ? 0 : 600;
          return { x: 0, y: top, top, left: 0, width, height, right: width, bottom: top + height, toJSON: () => ({}) };
        },
      });
    });
    afterEach(() => {
      Reflect.deleteProperty(HTMLElement.prototype, 'getBoundingClientRect');
    });

    const grip = (i: number) => within(region('Coder')).getAllByRole('listitem')[i].querySelector<HTMLButtonElement>('button.ms-grip')!;
    const pointer = (clientY: number) => ({ isPrimary: true, button: 0, pointerId: 1, clientX: 10, clientY });

    it('cannot reorder with the keyboard or the pointer', async () => {
      await renderModels();
      expect(grip(0)).toBeDisabled();

      fireEvent.keyDown(grip(0), { key: ' ', code: 'Space' });
      await act(() => new Promise((resolve) => setTimeout(resolve, 0)));
      fireEvent.keyDown(document.body, { key: 'ArrowDown', code: 'ArrowDown' });
      fireEvent.keyDown(document.body, { key: ' ', code: 'Space' });
      expect(grip(0)).not.toHaveAttribute('aria-pressed', 'true');
      expect(rowIds('Coder')).toEqual(['qwen/qwen3-coder', 'deepseek/deepseek-v4-flash']);

      fireEvent.pointerDown(grip(0), pointer(60));
      fireEvent.pointerMove(document, pointer(70));
      await act(async () => {});
      fireEvent.pointerMove(document, pointer(105));
      await act(async () => {});
      fireEvent.pointerUp(document, pointer(105));
      await act(async () => {});

      expect(rowIds('Coder')).toEqual(['qwen/qwen3-coder', 'deepseek/deepseek-v4-flash']);
      expect(isModelsDirty()).toBe(false);
    });

    it('cannot override a role or take a project row back', async () => {
      await renderModels();
      const override = within(region('Orchestrator')).getByRole('button', { name: 'Override Orchestrator for this project' });
      expect(override).toBeDisabled();
      fireEvent.click(override);
      expect(region('Orchestrator')).toHaveAttribute('data-scope', 'inherited');

      const useGlobal = within(region('Coder')).getByRole('button', { name: 'Use the global Coder row' });
      expect(useGlobal).toBeDisabled();
      fireEvent.click(useGlobal);
      expect(region('Coder')).toHaveAttribute('data-scope', 'project');
      expect(isModelsDirty()).toBe(false);
    });

    it('cannot open a picker or remove a model, but can switch the channel', async () => {
      await renderModels();
      const add = within(region('Coder')).getByRole('button', { name: 'Add a model to Coder' });
      expect(add).toBeDisabled();
      fireEvent.click(add);
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
      expect(removeButton('qwen/qwen3-coder', 'Coder')).toBeDisabled();

      expect(channelButton('Claude Code')).toBeEnabled();
      fireEvent.click(channelButton('Claude Code'));
      expect(channelButton('Claude Code')).toHaveAttribute('aria-pressed', 'true');
      expect(region('Reviewer').getAttribute('data-channel')).toBe('claude_code');
    });
  });
});
