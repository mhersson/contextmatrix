import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { api, isAPIError, SESSION_EXPIRED_EVENT } from './client';
import type { Card, APIError } from '../types';

const baseCard: Card = {
  id: 'TEST-001',
  title: 'Test card',
  project: 'test-project',
  type: 'task',
  state: 'in_progress',
  priority: 'medium',
  created: '2026-01-01T00:00:00Z',
  updated: '2026-01-01T00:00:00Z',
  body: '',
};

function makeResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function makeErrorResponse(code: string, message: string, status: number): Response {
  const error: APIError = { error: message, code };
  return new Response(JSON.stringify(error), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

describe('api.runCard', () => {
  let fetchSpy: ReturnType<typeof vi.spyOn>;

  beforeEach(() => {
    fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(makeResponse(baseCard));
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('posts with no body when called without opts', async () => {
    await api.runCard('test-project', 'TEST-001');

    expect(fetchSpy).toHaveBeenCalledOnce();
    const [, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(init.method).toBe('POST');
    expect(init.body).toBeUndefined();
  });

  it('posts with no body when opts.interactive is false', async () => {
    await api.runCard('test-project', 'TEST-001', { interactive: false });

    const [, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(init.body).toBeUndefined();
  });

  it('posts {"interactive":true} when opts.interactive is true', async () => {
    await api.runCard('test-project', 'TEST-001', { interactive: true });

    const [, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(init.method).toBe('POST');
    expect(init.body).toBe(JSON.stringify({ interactive: true }));
  });

  it('returns the card from the response', async () => {
    const card = await api.runCard('test-project', 'TEST-001');
    expect(card).toEqual(baseCard);
  });

  it('treats 202 Accepted as success and parses the card', async () => {
    // /run is async; backend returns 202 after queuing the worker trigger.
    fetchSpy.mockResolvedValue(makeResponse(baseCard, 202));
    const card = await api.runCard('test-project', 'TEST-001');
    expect(card).toEqual(baseCard);
  });
});

describe('api.sendCardMessage', () => {
  let fetchSpy: ReturnType<typeof vi.spyOn>;

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('posts correct JSON and returns parsed response', async () => {
    const mockResponse = { ok: true, message_id: 'msg-123' };
    fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(makeResponse(mockResponse));

    const result = await api.sendCardMessage('test-project', 'TEST-001', 'Hello agent');

    expect(fetchSpy).toHaveBeenCalledOnce();
    const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/projects/test-project/cards/TEST-001/message');
    expect(init.method).toBe('POST');
    expect(init.body).toBe(JSON.stringify({ content: 'Hello agent' }));
    expect(result).toEqual(mockResponse);
  });

  it('surfaces 413 as a typed APIError', async () => {
    fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(
      makeErrorResponse('MESSAGE_TOO_LONG', 'message too long', 413)
    );

    let caught: unknown;
    try {
      await api.sendCardMessage('test-project', 'TEST-001', 'x'.repeat(5000));
    } catch (err) {
      caught = err;
    }

    expect(isAPIError(caught)).toBe(true);
    expect((caught as APIError).code).toBe('MESSAGE_TOO_LONG');
  });
});

describe('api.forceReleaseCard', () => {
  let fetchSpy: ReturnType<typeof vi.spyOn>;

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('posts to force-release endpoint with no body and returns the updated card', async () => {
    const updatedCard = { ...baseCard, assigned_agent: undefined };
    fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(makeResponse(updatedCard));

    const result = await api.forceReleaseCard('test-project', 'TEST-001');

    expect(fetchSpy).toHaveBeenCalledOnce();
    const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/projects/test-project/cards/TEST-001/force-release');
    expect(init.method).toBe('POST');
    expect(init.body).toBeUndefined();
    expect(result).toEqual(updatedCard);
  });
});

describe('api.promoteCardToAutonomous', () => {
  let fetchSpy: ReturnType<typeof vi.spyOn>;

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('posts to promote endpoint and returns the updated card', async () => {
    const updatedCard = { ...baseCard, autonomous: true };
    fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(makeResponse(updatedCard));

    const result = await api.promoteCardToAutonomous('test-project', 'TEST-001');

    expect(fetchSpy).toHaveBeenCalledOnce();
    const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/projects/test-project/cards/TEST-001/promote');
    expect(init.method).toBe('POST');
    expect(result).toEqual(updatedCard);
  });
});

describe('auth endpoints', () => {
  let fetchSpy: ReturnType<typeof vi.spyOn>;

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('login POSTs credentials and returns the user', async () => {
    fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(
      makeResponse({ username: 'alice', display_name: 'Alice', is_admin: true })
    );

    const user = await api.login('alice', 'pw1234567890');

    expect(user.username).toBe('alice');
    const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/auth/login');
    expect(init.method).toBe('POST');
    expect(JSON.parse(init.body as string)).toEqual({ username: 'alice', password: 'pw1234567890' });
  });

  it('redeemToken POSTs to the token path', async () => {
    fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(
      makeResponse({ username: 'carol', display_name: '', is_admin: false })
    );

    await api.redeemToken('tok-raw', { password: 'pw1234567890' });

    const [url] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/auth/token/tok-raw');
  });

  it('dispatches session-expired on 401 from a non-auth path', async () => {
    const fired = vi.fn();
    window.addEventListener(SESSION_EXPIRED_EVENT, fired);
    fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(
      makeErrorResponse('UNAUTHORIZED', 'authentication required', 401)
    );

    await expect(api.getProjects()).rejects.toMatchObject({ code: 'UNAUTHORIZED' });
    expect(fired).toHaveBeenCalledTimes(1);

    window.removeEventListener(SESSION_EXPIRED_EVENT, fired);
  });

  it('does NOT dispatch session-expired for auth-path 401s', async () => {
    const fired = vi.fn();
    window.addEventListener(SESSION_EXPIRED_EVENT, fired);

    fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(
      makeErrorResponse('UNAUTHORIZED', 'invalid credentials', 401)
    );
    await expect(api.login('alice', 'wrong')).rejects.toMatchObject({ code: 'UNAUTHORIZED' });

    fetchSpy.mockResolvedValue(makeErrorResponse('UNAUTHORIZED', 'authentication required', 401));
    await expect(api.getAuthSession()).rejects.toMatchObject({ code: 'UNAUTHORIZED' });

    expect(fired).not.toHaveBeenCalled();
    window.removeEventListener(SESSION_EXPIRED_EVENT, fired);
  });
});

describe('user endpoints', () => {
  let fetchSpy: ReturnType<typeof vi.spyOn>;

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('listUsers GETs /api/users and returns the roster', async () => {
    const roster = [
      { username: 'alice', display_name: 'Alice' },
      { username: 'bob', display_name: 'Bob' },
    ];
    fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(makeResponse(roster));

    const result = await api.listUsers();

    expect(fetchSpy).toHaveBeenCalledOnce();
    const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/users');
    expect(init.method).toBeUndefined();
    expect(result).toEqual(roster);
  });
});

describe('admin endpoints', () => {
  let fetchSpy: ReturnType<typeof vi.spyOn>;

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('adminCreateUser posts to /admin/users and returns the created user plus invite', async () => {
    const mockResponse = {
      user: {
        username: 'alice',
        display_name: 'Alice',
        is_admin: false,
        disabled: false,
        has_password: false,
      },
      invite: {
        token: 'tok-abc123',
        purpose: 'invite',
        expires_at: '2026-07-10T00:00:00Z',
      },
    };
    fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(makeResponse(mockResponse, 201));

    const result = await api.adminCreateUser({ username: 'alice' });

    expect(fetchSpy).toHaveBeenCalledOnce();
    const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/admin/users');
    expect(init.method).toBe('POST');
    expect(JSON.parse(init.body as string)).toEqual({ username: 'alice' });
    expect(result).toEqual(mockResponse);
    expect(result.invite.token).toBe('tok-abc123');
  });

  it('adminPatchUser sends only the fields present in the patch', async () => {
    const updatedUser = {
      username: 'bob',
      display_name: 'Bob',
      is_admin: true,
      disabled: false,
      has_password: true,
    };
    fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(makeResponse(updatedUser));

    const result = await api.adminPatchUser('bob', { is_admin: true });

    expect(fetchSpy).toHaveBeenCalledOnce();
    const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/admin/users/bob');
    expect(init.method).toBe('PATCH');
    // Only the supplied field should be present on the wire - display_name
    // and disabled were omitted by the caller and must not appear as
    // explicit nulls/undefined keys in the JSON body.
    expect(JSON.parse(init.body as string)).toEqual({ is_admin: true });
    expect(result).toEqual(updatedUser);
  });

  it('adminDeleteCredential issues a DELETE request to /admin/credentials/{name}', async () => {
    // A 204 response cannot carry a body per the Fetch spec - construct it
    // directly rather than through makeResponse (which always JSON-encodes).
    fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response(null, { status: 204 }));

    const result = await api.adminDeleteCredential('gh-main');

    expect(fetchSpy).toHaveBeenCalledOnce();
    const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/admin/credentials/gh-main');
    expect(init.method).toBe('DELETE');
    expect(result).toBeUndefined();
  });

  it('adminBlacklistModel POSTs the slug to the blacklist collection', async () => {
    fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(makeResponse({ slug: 'z-ai/glm-5.2' }));

    const result = await api.adminBlacklistModel('z-ai/glm-5.2');

    const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/admin/model-blacklist');
    expect(init.method).toBe('POST');
    expect(JSON.parse(init.body as string)).toEqual({ slug: 'z-ai/glm-5.2' });
    expect(result).toEqual({ slug: 'z-ai/glm-5.2' });
  });

  it('adminSelectorPutLadders PUTs both ladders and the headroom', async () => {
    const ladders = {
      coder: { simple: 0.65, moderate: 0.8, complex: 0.9, critical: 0.95 },
      reviewer: { simple: 0.65, moderate: 0.76, complex: 0.82, critical: 0.93 },
    };
    const reply = {
      ladders,
      defaults: { simple: 0.65, moderate: 0.76, complex: 0.82, critical: 0.9 },
      headroom: 2,
      headroom_default: 1.5,
      is_default: false,
      updated_at: '2026-09-10T12:00:00Z',
    };
    fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(makeResponse(reply));

    const result = await api.adminSelectorPutLadders(ladders, 2);

    const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/admin/selector/ladders');
    expect(init.method).toBe('PUT');
    expect(JSON.parse(init.body as string)).toEqual({ ladders, headroom: 2 });
    expect(result).toEqual(reply);
  });

  it('adminSelectorPreview POSTs the ladders and headroom and forwards the abort signal', async () => {
    const ladders = {
      coder: { simple: 0.65, moderate: 0.76, complex: 0.82, critical: 0.9 },
      reviewer: { simple: 0.65, moderate: 0.76, complex: 0.82, critical: 0.9 },
    };
    fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(makeResponse({ tiers: {} }));
    const controller = new AbortController();

    await api.adminSelectorPreview(ladders, 1.5, controller.signal);

    const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/admin/selector/preview');
    expect(init.method).toBe('POST');
    expect(JSON.parse(init.body as string)).toEqual({ ladders, headroom: 1.5 });
    expect(init.signal).toBeInstanceOf(AbortSignal);
    controller.abort();
    expect(init.signal?.aborted).toBe(true);
  });

  it('adminSelectorCandidates surfaces the 503 as a typed APIError', async () => {
    fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(makeErrorResponse('CATALOG_UNAVAILABLE', 'catalog not available yet', 503));

    await expect(api.adminSelectorCandidates()).rejects.toMatchObject({ code: 'CATALOG_UNAVAILABLE', error: 'catalog not available yet' });
  });
});


describe('api.importJiraEpic', () => {
  afterEach(() => vi.restoreAllMocks());

  it('starts an import with a POST to the epic route', async () => {
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(makeResponse({ import_id: 'ji-1' }, 202));
    const input = {
      selections: [{ key: 'PROJ-2', project: 'api' }],
      vetted: false,
      include_epic_context: true,
      playbook: { title: 'PROJ-1 Epic', description: 'Epic' },
    };

    await expect(api.importJiraEpic('PROJ-1', input)).resolves.toEqual({ import_id: 'ji-1' });

    const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/jira/epics/PROJ-1/import');
    expect(init.method).toBe('POST');
    expect(JSON.parse(init.body as string)).toEqual(input);
  });
});

describe('api Jira reads', () => {
  afterEach(() => vi.restoreAllMocks());

  it.each([
    ['getJiraStatus', () => api.getJiraStatus(), '/api/jira/status'],
    ['previewJiraEpic', () => api.previewJiraEpic('PROJ-1'), '/api/jira/epics/PROJ-1/preview'],
    ['getJiraImport', () => api.getJiraImport('ji-1'), '/api/jira/imports/ji-1'],
  ])('%s GETs its route', async (_name, call, want) => {
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(makeResponse({}));
    await call();
    const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit | undefined];
    expect(url).toBe(want);
    expect(init?.method ?? 'GET').toBe('GET');
  });
});

describe('api blueprint reads', () => {
  let fetchSpy: ReturnType<typeof vi.spyOn>;

  beforeEach(() => {
    fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(
      makeResponse({ stage: 'solution_design', version: 2, body: '' }),
    );
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('reads an artifact through the chat proxy', async () => {
    await api.getBlueprintArtifact('S 1', 'solution_design', '', 2);
    const [url] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/chats/S%201/blueprint/artifacts/solution_design/2');
  });

  it('reads a slice artifact with the slice as a query parameter', async () => {
    await api.getBlueprintArtifact('S1', 'solution_design', 'SL2', 1);
    const [url] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/chats/S1/blueprint/artifacts/solution_design/1?slice=SL2');
  });

  it('surfaces the proxy error code', async () => {
    fetchSpy.mockResolvedValue(makeErrorResponse('BLUEPRINT_NOT_FOUND', 'no blueprint', 404));
    await expect(api.getBlueprintView('S1')).rejects.toMatchObject({ code: 'BLUEPRINT_NOT_FOUND' });
  });
});

describe('api.sendChatMessage', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('posts a round reply or a round chat id beside the content when given, and only the content otherwise', async () => {
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation(async () => makeResponse({ ok: true, message_id: 'm1' }, 202));
    await api.sendChatMessage('S1', 'hi');
    await api.sendChatMessage('S1', 'Sent 1 of 3 answers', { round: { prompt_id: 'round:1', answers: [{ number: 1, option: 1 }] } });
    await api.sendChatMessage('S1', 'Why not Helm?', { round_chat: 'round:1' });
    const bodies = fetchSpy.mock.calls.map(([, init]) => JSON.parse((init as RequestInit).body as string));
    expect(bodies).toEqual([
      { content: 'hi' },
      { content: 'Sent 1 of 3 answers', round: { prompt_id: 'round:1', answers: [{ number: 1, option: 1 }] } },
      { content: 'Why not Helm?', round_chat: 'round:1' },
    ]);
  });
});

describe('api.setChatCostCap', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('posts the cap in USD to the session cap endpoint', async () => {
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation(async () => makeResponse({ id: 'S1' }));
    await api.setChatCostCap('S1', 4.5);
    const [url, init] = fetchSpy.mock.calls[0];
    expect(String(url)).toContain('/chats/S1/cap');
    expect((init as RequestInit).method).toBe('POST');
    expect(JSON.parse((init as RequestInit).body as string)).toEqual({ cost_cap_usd: 4.5 });
  });
});

describe('api.pinPlaybook', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('puts the pin to pin and deletes it to unpin', async () => {
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation(async () => new Response(null, { status: 204 }));
    await api.pinPlaybook('q3 epic', true);
    await api.pinPlaybook('q3 epic', false);
    const [[pinURL, pinInit], [unpinURL, unpinInit]] = fetchSpy.mock.calls;
    expect(String(pinURL)).toContain('/playbooks/q3%20epic/pin');
    expect((pinInit as RequestInit).method).toBe('PUT');
    expect(String(unpinURL)).toContain('/playbooks/q3%20epic/pin');
    expect((unpinInit as RequestInit).method).toBe('DELETE');
  });
});

describe('api.setChatMode', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('posts the mode to the session mode endpoint', async () => {
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation(async () => makeResponse({ id: 'S1' }));
    await api.setChatMode('S1', 'auto+emit');
    const [url, init] = fetchSpy.mock.calls[0];
    expect(String(url)).toContain('/chats/S1/mode');
    expect((init as RequestInit).method).toBe('POST');
    expect(JSON.parse((init as RequestInit).body as string)).toEqual({ mode: 'auto+emit' });
  });
});

describe('model rows endpoints', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  const rowsBody = {
    rows: { endpoint: {}, claude_code: { orchestrator: { models: ['opus'], effort: 'high' } } },
    defaults: { endpoint: { model: '' }, claude_code: { model: 'claude-sonnet-5-5', effort: '' } },
    channels: ['endpoint', 'claude_code'],
  };

  it.each([
    ['getModelRows', () => api.getModelRows(), '/api/admin/model-rows'],
    ['getProjectModelRows', () => api.getProjectModelRows('my project'), '/api/projects/my%20project/model-rows'],
    ['getChannelModels endpoint', () => api.getChannelModels('endpoint'), '/api/models?channel=endpoint'],
    ['getChannelModels claude_code', () => api.getChannelModels('claude_code'), '/api/models?channel=claude_code'],
  ])('%s GETs its route', async (_name, call, want) => {
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(makeResponse({}));
    await call();
    const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit | undefined];
    expect(url).toBe(want);
    expect(init?.method ?? 'GET').toBe('GET');
  });

  it('putModelRows PUTs the role map to the channel route with the CSRF header and returns the GET body', async () => {
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(makeResponse(rowsBody));
    const rows = { orchestrator: { models: ['opus'], effort: 'high' as const }, coder: { models: ['sonnet', 'claude-opus-5-5'] } };

    const result = await api.putModelRows('claude_code', rows);

    const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/admin/model-rows/claude_code');
    expect(init.method).toBe('PUT');
    expect((init.headers as Record<string, string>)['X-Requested-With']).toBe('contextmatrix');
    expect(JSON.parse(init.body as string)).toEqual(rows);
    expect(result).toEqual(rowsBody);
  });

  it('putModelRows surfaces a 422 with its details as a typed APIError', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValue(
      new Response(
        JSON.stringify({ error: 'invalid model row', code: 'VALIDATION_ERROR', details: 'coder row: "x": not a tool-capable model' }),
        { status: 422, headers: { 'Content-Type': 'application/json' } },
      ),
    );

    await expect(api.putModelRows('endpoint', { coder: { models: ['x'] } })).rejects.toMatchObject({
      code: 'VALIDATION_ERROR',
      details: 'coder row: "x": not a tool-capable model',
    });
  });

  it('putProjectModelRows PUTs the channel-keyed body to the project route', async () => {
    const reply = { ...rowsBody, project: rowsBody.rows, global: rowsBody.rows };
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(makeResponse(reply));
    const body = { endpoint: { coder: { models: ['moonshotai/kimi-k3'] } }, claude_code: {} };

    const result = await api.putProjectModelRows('my project', body);

    const [url, init] = fetchSpy.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/projects/my%20project/model-rows');
    expect(init.method).toBe('PUT');
    expect(JSON.parse(init.body as string)).toEqual(body);
    expect(result).toEqual(reply);
  });
});
