import { useState, useCallback, useMemo, useEffect, useId, useRef } from 'react';
import { api, isAPIError } from '../../api/client';
import { useOptionalAuth } from '../../hooks/useAuth';
import { useTheme } from '../../hooks/useTheme';
import { errorMessage } from '../../lib/errors';
import { rowsToSave, sameProjectRows } from '../../lib/modelRows';
import { LLM_CHANNELS } from '../../types';
import type { GitHubImportConfig, ProjectConfig, ProjectModelRowsInput, ProjectModelRowsResponse, UpdateProjectInput } from '../../types';
import { useChannelDrafts } from '../ModelRows/useChannelDrafts';
import type { RowsByChannel } from '../ModelRows/useChannelDrafts';
import { CardDefaultsSection } from './CardDefaultsSection';
import {
  cardDefaultsKey,
  resolveCardDefaults,
  toWireCardDefaults,
  type ResolvedCardDefaults,
} from '../../lib/cardDefaults';
import { DangerSection } from './DangerSection';
import { DefaultSkillsSelector } from './DefaultSkillsSelector';
import { PocSection } from './PocSection';
import { GitHubCredentialSection } from './GitHubCredentialSection';
import { KnowledgeSection } from './KnowledgeSection';
import { GitHubImportSection } from './GitHubImportSection';
import { ModelsSection } from './ModelsSection';
import { RepoListSection } from './RepoListSection';
import { SettingsHeader } from './SettingsHeader';
import { SettingsSection } from './SettingsSection';
import { SettingsTabs, type SettingsTab } from './SettingsTabs';
import { settingsPanelId, settingsTabId, type SettingsTabKey } from './settingsTabIds';
import { StateTransitionEditor } from './StateTransitionEditor';
import { RemoteExecutionSection } from './RemoteExecutionSection';
import type { RemoteExecutionConfig } from './RemoteExecutionSection';
import { VerifySection } from './VerifySection';
import type { VerifyConfig } from './VerifySection';

interface ProjectSettingsProps {
  project: string;
  onUpdated: (config: ProjectConfig) => void;
  onDeleted: () => void;
  showToast: (message: string, type: 'success' | 'error' | 'info') => void;
}

const emptyGitHub: GitHubImportConfig = { import_issues: false };
const emptyRemoteExecution: RemoteExecutionConfig = {};
const emptyVerify: VerifyConfig = {};

/** A failed save as the page's error toast shows it, with the server's details. */
function saveErrorText(err: unknown): string {
  if (!isAPIError(err)) return 'Failed to save';
  return err.details ? `${err.error}: ${err.details}` : err.error;
}

/** The project's model rows, kept apart from its config: they live in this instance's ops.db, not in .board.yaml. */
interface ModelRowsLoad {
  /** The project they belong to, so an answer for a project left behind is dropped. */
  project: string;
  response: ProjectModelRowsResponse | null;
  error: string | null;
}

/** remote_execution as a save sends it: both images, "" for none. */
function imagesToSend(value: RemoteExecutionConfig): Required<RemoteExecutionConfig> {
  return { worker_image: value.worker_image ?? '', chat_worker_image: value.chat_worker_image ?? '' };
}

function ghToString(gh: GitHubImportConfig | undefined): string {
  return JSON.stringify(gh ?? emptyGitHub);
}

// verifyToString normalizes a verify config to a stable shape so the diff-guard
// treats absent and zero-value fields identically. remote_execution uses a
// touched flag instead (see handleSave).
function verifyToString(v: VerifyConfig | undefined): string {
  const vv = v ?? emptyVerify;
  return JSON.stringify({
    command: vv.command ?? '',
    timeout_seconds: vv.timeout_seconds ?? 0,
    env: vv.env ?? [],
  });
}

/**
 * Serialise a `Record<string, string[]>` with sorted keys so that the
 * comparison is deterministic regardless of insertion order. Without
 * sorting, `removeItem` rebuilds the map from `Object.keys(...)` which
 * may reorder keys and produce a false-positive dirty signal.
 */
function serializeTransitions(t: Record<string, string[]>): string {
  return JSON.stringify(
    Object.fromEntries(
      Object.keys(t)
        .sort()
        .map((k) => [k, [...t[k]].sort()]),
    ),
  );
}

export function ProjectSettings({ project, onUpdated, onDeleted, showToast }: ProjectSettingsProps) {
  const [config, setConfig] = useState<ProjectConfig | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [activeTab, setActiveTab] = useState<SettingsTabKey>('source');

  // Mirrors UserMenu/Sidebar's useOptionalAuth pattern - mode defaults to
  // 'none' and isAdmin to false when rendered without an AuthProvider (e.g.
  // in isolated tests), matching none-mode behavior.
  const auth = useOptionalAuth();
  const mode = auth?.mode ?? 'none';
  const isAdmin = Boolean(auth?.user?.is_admin);
  const readOnly = mode === 'multi' && !isAdmin;

  const {
    chatEnabled, taskBackend, mobMaxParticipants, mobDefaultParticipants, mobExecuteCheckpoints, boardsRepos = [], knowledgeProviders,
  } = useTheme();
  // Mirrors the sidebar: the boards repo only means something when the
  // instance serves more than one.
  const multiRepo = boardsRepos.length > 1;

  const repoId = useId();

  const [repo, setRepo] = useState('');
  const [states, setStates] = useState<string[]>([]);
  const [types, setTypes] = useState<string[]>([]);
  const [priorities, setPriorities] = useState<string[]>([]);
  const [transitions, setTransitions] = useState<Record<string, string[]>>({});
  const [newState, setNewState] = useState('');
  const [newType, setNewType] = useState('');
  const [newPriority, setNewPriority] = useState('');
  const [github, setGitHub] = useState<GitHubImportConfig>(emptyGitHub);
  // The Remote Execution section's value, and whether the operator interacted
  // with it this session - the payload signal for remote_execution: untouched
  // saves omit the key so the server preserves the stored config. One state,
  // so a save clears the flag only while the value is still the one it sent.
  const [remoteExecution, setRemoteExecution] = useState<{ value: RemoteExecutionConfig; touched: boolean }>({
    value: emptyRemoteExecution,
    touched: false,
  });
  const [verify, setVerify] = useState<VerifyConfig>(emptyVerify);
  const [cardDefaults, setCardDefaults] = useState<ResolvedCardDefaults>(() => resolveCardDefaults());
  const [defaultSkills, setDefaultSkills] = useState<string[] | null>(null);
  const [githubCredential, setGithubCredential] = useState('');
  const [knowledgeProvider, setKnowledgeProvider] = useState('');
  const [knowledgeScope, setKnowledgeScope] = useState('');
  const [poc, setPoc] = useState(false);
  const [isSaving, setIsSaving] = useState(false);
  const [isDeleting, setIsDeleting] = useState(false);
  const [cardCount, setCardCount] = useState(0);

  // The project shown now, so a save notices the page moved to another project while a request ran.
  const projectRef = useRef(project);
  useEffect(() => {
    projectRef.current = project;
  }, [project]);

  const [modelRows, setModelRows] = useState<ModelRowsLoad>({ project, response: null, error: null });
  // One PUT carries both channels: a channel left out would lose its project rows.
  const putModelRows = useCallback(
    async (sent: RowsByChannel) => {
      const body: ProjectModelRowsInput = {};
      for (const channel of LLM_CHANNELS) {
        const rows = sent[channel];
        if (rows) body[channel] = rowsToSave(channel, rows);
      }
      const response = await api.putProjectModelRows(project, body);
      setModelRows((m) => (m.project === project ? { ...m, response } : m));
    },
    [project],
  );
  const modelDrafts = useChannelDrafts({ saved: modelRows.response?.project ?? null, same: sameProjectRows, put: putModelRows });

  // Reset loading/error and the model rows on project change (render-time pattern).
  const [prevProject, setPrevProject] = useState(project);
  if (project !== prevProject) {
    setPrevProject(project);
    setLoading(true);
    setError(null);
    setActiveTab('source');
    setModelRows({ project, response: null, error: null });
    modelDrafts.reset();
  }

  // applyConfig seeds every form field from a (transition-normalized) config.
  // Used on load and by Discard, so both land on the identical baseline.
  const applyConfig = useCallback((cfg: ProjectConfig) => {
    setRepo(cfg.repo || '');
    setStates(cfg.states);
    setTypes(cfg.types);
    setPriorities(cfg.priorities);
    setTransitions(cfg.transitions);
    setNewState('');
    setNewType('');
    setNewPriority('');
    setGitHub(cfg.github ?? emptyGitHub);
    setRemoteExecution({ value: cfg.remote_execution ?? emptyRemoteExecution, touched: false });
    setVerify(cfg.verify ?? emptyVerify);
    setCardDefaults(resolveCardDefaults(cfg.card_defaults));
    setDefaultSkills(cfg.default_skills ?? null);
    setGithubCredential(cfg.github_credential ?? '');
    setKnowledgeProvider(cfg.knowledge_provider ?? '');
    setKnowledgeScope(cfg.knowledge_scope ?? '');
    setPoc(cfg.poc ?? false);
  }, []);

  useEffect(() => {
    let cancelled = false;
    Promise.all([
      api.getProject(project),
      api.getCards(project).then(cards => cards.length),
    ])
      .then(([cfg, count]) => {
        if (cancelled) return;
        // Normalize transitions: ensure all states have an entry (even if empty)
        // This prevents isDirty from being true immediately after load
        const normalizedTransitions: Record<string, string[]> = { ...cfg.transitions };
        cfg.states.forEach(s => {
          if (!(s in normalizedTransitions)) normalizedTransitions[s] = [];
        });
        const normalizedConfig = { ...cfg, transitions: normalizedTransitions };
        setConfig(normalizedConfig);
        applyConfig(normalizedConfig);
        setCardCount(count);
        setLoading(false);
      })
      .catch(err => {
        if (cancelled) return;
        setError(isAPIError(err) ? err.error : 'Failed to load project');
        setLoading(false);
      });
    // Apart from the loads above: the page works without its model rows, and only the Models tab says they failed.
    api.getProjectModelRows(project).then(
      (response) => {
        if (!cancelled) setModelRows({ project, response, error: null });
      },
      (err: unknown) => {
        if (!cancelled) setModelRows({ project, response: null, error: errorMessage(err, 'Failed to load model rows.') });
      },
    );
    return () => {
      cancelled = true;
    };
  }, [project, applyConfig]);

  // Per-section dirty flags feed the tab dots, the Save button and the
  // payload guards in handleSave, so a dotted tab always means "this save
  // will carry that section".
  const dirty = useMemo(() => {
    if (!config) return null;
    return {
      repo: repo !== (config.repo || ''),
      credential: githubCredential !== (config.github_credential ?? ''),
      import: ghToString(github) !== ghToString(config.github),
      knowledge:
        knowledgeProvider !== (config.knowledge_provider ?? '') ||
        knowledgeScope !== (config.knowledge_scope ?? ''),
      lists:
        JSON.stringify(states) !== JSON.stringify(config.states) ||
        JSON.stringify(types) !== JSON.stringify(config.types) ||
        JSON.stringify(priorities) !== JSON.stringify(config.priorities),
      transitions: serializeTransitions(transitions) !== serializeTransitions(config.transitions),
      cardDefaults:
        cardDefaultsKey(cardDefaults) !== cardDefaultsKey(resolveCardDefaults(config.card_defaults)),
      skills: JSON.stringify(defaultSkills) !== JSON.stringify(config.default_skills ?? null),
      images: remoteExecution.touched,
      verify: verifyToString(verify) !== verifyToString(config.verify),
      poc: poc !== (config.poc ?? false),
      models: LLM_CHANNELS.some(modelDrafts.isDirty),
    };
  }, [
    config,
    repo,
    states,
    types,
    priorities,
    transitions,
    github,
    remoteExecution,
    verify,
    defaultSkills,
    githubCredential,
    knowledgeProvider,
    knowledgeScope,
    cardDefaults,
    poc,
    modelDrafts.isDirty,
  ]);

  const isDirty = dirty !== null && Object.values(dirty).some(Boolean);

  // Save disables itself and Discard unmounts once the edits are gone, so
  // keyboard focus would otherwise drop to the body.
  const focusActiveTab = useCallback(() => {
    document.getElementById(settingsTabId(activeTab))?.focus();
  }, [activeTab]);

  const tabs: SettingsTab[] = [
    { key: 'source', label: 'Source', dirty: !!dirty && (dirty.repo || dirty.credential || dirty.import || dirty.knowledge) },
    { key: 'workflow', label: 'Workflow', dirty: !!dirty && (dirty.lists || dirty.transitions) },
    { key: 'automation', label: 'Automation', dirty: !!dirty && (dirty.cardDefaults || dirty.skills) },
    { key: 'models', label: 'Models', dirty: !!dirty && dirty.models },
    { key: 'execution', label: 'Execution', dirty: !!dirty && (dirty.images || dirty.verify || dirty.poc) },
    { key: 'danger', label: 'Danger', danger: true, dirty: false },
  ];

  const handleSave = useCallback(async () => {
    if (!dirty || !isDirty || isSaving) return;
    setIsSaving(true);
    // The save finishes for its own project; once the page shows another, only its error toasts reach it.
    const left = () => projectRef.current !== project;
    const sentImages = dirty.images ? imagesToSend(remoteExecution.value) : null;
    try {
      // The model rows go first, and a refused save of them sends nothing else.
      if (dirty.models) {
        const failed = await modelDrafts.save(LLM_CHANNELS);
        if (failed) {
          showToast(saveErrorText(failed.error), 'error');
          return;
        }
      }
      const input: UpdateProjectInput = {
        repo: repo || undefined,
        states,
        types,
        priorities,
        transitions,
        github: github.import_issues ? github : { import_issues: false },
        default_skills: defaultSkills,
        // Multi-mode only - omitting the key entirely in none mode keeps
        // the request body byte-identical to pre-binding behavior (none
        // mode also rejects a non-empty binding server-side, fail-closed).
        //
        // Within multi mode, only include the key when the value actually
        // changed from the loaded config. UpdateProjectInput.github_credential
        // has pointer semantics server-side: omitted = preserve, "" = clear,
        // name = set (re-validated against the pool, 422 if unknown). Always
        // sending it would force server-side re-validation on every save,
        // including saves that don't touch the binding at all - which fails
        // with 422 whenever the current binding has gone stale (its pool
        // entry was deleted), exactly the scenario GitHubCredentialSection's
        // warning exists for. Comparing against the loaded config preserves
        // "save without touching it" even for a stale binding.
        ...(mode === 'multi' && dirty.credential ? { github_credential: githubCredential } : {}),
        // Knowledge keys have pointer semantics like github_credential: send both
        // only when edited, so a stale stored provider never blocks an unrelated save.
        ...(dirty.knowledge
          ? { knowledge_provider: knowledgeProvider, knowledge_scope: knowledgeScope }
          : {}),
        // Send remote_execution only when the operator actually touched the
        // section this session; the server merges field-by-field and
        // preserves the stored config when the key is omitted. Both images
        // are always sent as strings ("" clears the override).
        ...(sentImages ? { remote_execution: sentImages } : {}),
        // Only send verify when it changed from the loaded config. The server
        // replaces the whole struct and normalizes a zero-value object to nil,
        // so clearing every field here clears the project's verify config; an
        // untouched save omits the key and preserves it. env is included only
        // when it has names: a project has nothing to inherit, so an empty env
        // is "no env" - omitting the key keeps `env: []` out of .board.yaml
        // (the server preserves a non-nil empty env for the card-override path,
        // which this project-level form never sends).
        ...(dirty.verify
          ? {
              verify: {
                command: verify.command ?? '',
                timeout_seconds: verify.timeout_seconds ?? 0,
                ...(verify.env && verify.env.length > 0 ? { env: verify.env } : {}),
              },
            }
          : {}),
        // Send card_defaults only when it changed from the loaded config; the
        // server replaces the whole block and normalizes built-ins to nil, so
        // resetting every row to the built-ins clears it from .board.yaml.
        ...(dirty.cardDefaults ? { card_defaults: toWireCardDefaults(cardDefaults) } : {}),
        // Sent only when changed; false goes out explicitly because an
        // omitted key preserves the flag server-side.
        ...(dirty.poc ? { poc } : {}),
      };
      // A save of the model rows alone leaves the project PUT nothing to carry.
      if (Object.entries(dirty).some(([section, changed]) => section !== 'models' && changed)) {
        const updated = await api.updateProject(project, input);
        if (left()) return;
        setConfig(updated);
        // The save landed: the section state is now the baseline, unless it changed while the save ran.
        if (sentImages) {
          setRemoteExecution((r) => {
            const now = imagesToSend(r.value);
            return now.worker_image === sentImages.worker_image && now.chat_worker_image === sentImages.chat_worker_image ? { ...r, touched: false } : r;
          });
        }
        onUpdated(updated);
      }
      if (left()) return;
      showToast('Project settings saved', 'success');
      focusActiveTab();
    } catch (err) {
      showToast(saveErrorText(err), 'error');
    } finally {
      setIsSaving(false);
    }
  }, [
    dirty,
    isDirty,
    isSaving,
    modelDrafts,
    repo,
    states,
    types,
    priorities,
    transitions,
    github,
    remoteExecution,
    verify,
    defaultSkills,
    githubCredential,
    knowledgeProvider,
    knowledgeScope,
    cardDefaults,
    poc,
    mode,
    project,
    onUpdated,
    showToast,
    focusActiveTab,
  ]);

  const handleDiscard = useCallback(() => {
    if (config) applyConfig(config);
    LLM_CHANNELS.forEach(modelDrafts.discard);
    focusActiveTab();
  }, [config, applyConfig, modelDrafts.discard, focusActiveTab]);

  const handleDelete = useCallback(async () => {
    if (isDeleting) return;
    setIsDeleting(true);
    try {
      await api.deleteProject(project);
      showToast(`Project "${project}" deleted`, 'success');
      onDeleted();
    } catch (err) {
      showToast(isAPIError(err) ? err.error : 'Failed to delete', 'error');
    } finally {
      setIsDeleting(false);
    }
  }, [isDeleting, project, onDeleted, showToast]);

  const removeState = useCallback((value: string) => {
    setStates(prev => prev.filter(v => v !== value));
    setTransitions(prev => {
      const next = { ...prev };
      delete next[value];
      for (const key of Object.keys(next)) {
        next[key] = next[key].filter(s => s !== value);
      }
      return next;
    });
  }, []);

  if (loading) {
    return (
      <div className="flex items-center justify-center h-full" style={{ color: 'var(--grey1)' }}>
        Loading project settings...
      </div>
    );
  }

  if (error || !config) {
    return (
      <div className="p-4 rounded m-4" style={{ backgroundColor: 'var(--bg-red)', color: 'var(--red)' }}>
        {error || 'Project not found'}
      </div>
    );
  }

  // Every panel stays mounted and inactive ones are hidden (the ARIA tabs
  // pattern). Sections keep their local state across tab switches - the
  // pending "Constrain to selected skills" choice, the raw env text - and
  // their fetches run once per page load, as they did before the tabs.
  const renderTab = (key: SettingsTabKey) => {
    switch (key) {
      case 'source':
        return (
          <>
            <SettingsSection title="Repository">
              <div className="ps-field">
                <label htmlFor={repoId} className="ps-label">Repository URL</label>
                <input
                  id={repoId}
                  type="text"
                  value={repo}
                  onChange={(e) => setRepo(e.target.value)}
                  placeholder="https://github.com/org/repo.git"
                  className="bf-input"
                />
              </div>

              {/*
                GitHub credential binding - multi-user mode only. Bindings are
                a multi-mode feature (the API rejects a non-empty binding in
                none mode), so the row is not rendered at all in none mode;
                that keeps none-mode settings byte-identical to pre-binding
                behavior.
              */}
              {mode === 'multi' && (
                <div className="mt-3">
                  <GitHubCredentialSection value={githubCredential} onChange={setGithubCredential} readOnly={readOnly} />
                </div>
              )}
            </SettingsSection>

            <SettingsSection title="GitHub issue import">
              <GitHubImportSection github={github} onChange={setGitHub} types={types} priorities={priorities} />
            </SettingsSection>

            <SettingsSection
              title="Knowledge"
              lead="A read-only source of the product's rules, decisions and architecture, served to agents as knowledge tools."
            >
              <KnowledgeSection
                provider={knowledgeProvider}
                scope={knowledgeScope}
                providers={knowledgeProviders ?? []}
                onProviderChange={(next) => {
                  setKnowledgeProvider(next);
                  if (next === '') setKnowledgeScope('');
                }}
                onScopeChange={setKnowledgeScope}
              />
            </SettingsSection>
          </>
        );
      case 'workflow':
        return (
          <>
            <SettingsSection title="States, types, priorities">
              <RepoListSection
                states={states}
                newState={newState}
                setNewState={setNewState}
                onAddState={() => {
                  const trimmed = newState.trim();
                  if (trimmed && !states.includes(trimmed)) {
                    setStates(prev => [...prev, trimmed]);
                    setTransitions(prev => (trimmed in prev ? prev : { ...prev, [trimmed]: [] }));
                    setNewState('');
                  }
                }}
                onRemoveState={removeState}
                types={types}
                newType={newType}
                setNewType={setNewType}
                onAddType={() => {
                  const trimmed = newType.trim();
                  if (trimmed && !types.includes(trimmed)) {
                    setTypes(prev => [...prev, trimmed]);
                    setNewType('');
                  }
                }}
                onRemoveType={(v) => setTypes(prev => prev.filter(x => x !== v))}
                priorities={priorities}
                newPriority={newPriority}
                setNewPriority={setNewPriority}
                onAddPriority={() => {
                  const trimmed = newPriority.trim();
                  if (trimmed && !priorities.includes(trimmed)) {
                    setPriorities(prev => [...prev, trimmed]);
                    setNewPriority('');
                  }
                }}
                onRemovePriority={(v) => setPriorities(prev => prev.filter(x => x !== v))}
              />
            </SettingsSection>

            <SettingsSection
              title="Transitions"
              lead="Which states a card may move to. Rows are where a card is, columns are where it can go."
            >
              <StateTransitionEditor states={states} transitions={transitions} onChange={setTransitions} />
            </SettingsSection>
          </>
        );
      case 'automation':
        return (
          <>
            {/* Card defaults - what a new card's Automation rail starts with */}
            <SettingsSection title="Card defaults">
              <CardDefaultsSection
                value={cardDefaults}
                onChange={setCardDefaults}
                taskBackend={taskBackend}
                mobMaxParticipants={mobMaxParticipants}
                mobDefaultParticipants={mobDefaultParticipants}
                mobExecuteCheckpoints={mobExecuteCheckpoints}
              />
            </SettingsSection>

            <SettingsSection title="Default task skills">
              <DefaultSkillsSelector value={defaultSkills} onChange={setDefaultSkills} />
            </SettingsSection>
          </>
        );
      case 'models':
        return <ModelsSection key={project} rows={modelRows.response} loadError={modelRows.error} drafts={modelDrafts} readOnly={readOnly} />;
      case 'execution':
        return (
          <>
            <SettingsSection title="Proof of concept">
              <PocSection value={poc} onChange={setPoc} />
            </SettingsSection>
            <SettingsSection title="Remote execution">
              <RemoteExecutionSection
                value={remoteExecution.value}
                onChange={(next) => setRemoteExecution({ value: next, touched: true })}
                readOnly={readOnly}
                taskBackendConfigured={!!taskBackend}
                chatEnabled={chatEnabled}
              />
            </SettingsSection>

            <SettingsSection title="Verify">
              <VerifySection value={verify} onChange={setVerify} />
            </SettingsSection>
          </>
        );
      case 'danger':
        return (
          <DangerSection
            project={project}
            cardCount={cardCount}
            isDeleting={isDeleting}
            onDelete={handleDelete}
          />
        );
    }
  };

  return (
    <div className="ps-page">
      <div className="ps-col">
        <SettingsHeader
          config={config}
          cardCount={cardCount}
          boardsRepo={multiRepo ? config.boards_repo : undefined}
          readOnly={readOnly}
          isDirty={isDirty}
          isSaving={isSaving}
          onSave={handleSave}
          onDiscard={handleDiscard}
        />

        <SettingsTabs tabs={tabs} active={activeTab} onChange={setActiveTab} />

        {/*
          readOnly (non-admin, multi mode) freezes every control below via
          native fieldset[disabled] propagation to descendant form elements
          (input/select/button/textarea) - every editable control here is a
          native form element, so this covers them without per-section changes.
          `contents` removes the fieldset's own box so it doesn't affect layout.
          The tab strip sits outside the fieldsets so read-only viewers can
          still move between tabs. The Models tab disables its own role panels
          and leaves its channel switch usable.
        */}
        {tabs.map((t) => (
          <div
            key={t.key}
            id={settingsPanelId(t.key)}
            role="tabpanel"
            tabIndex={0}
            aria-labelledby={settingsTabId(t.key)}
            hidden={t.key !== activeTab}
          >
            <fieldset disabled={readOnly && t.key !== 'models'} className="contents">
              {renderTab(t.key)}
            </fieldset>
          </div>
        ))}
      </div>
    </div>
  );
}
