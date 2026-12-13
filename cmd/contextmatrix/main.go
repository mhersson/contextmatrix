package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	protocol "github.com/mhersson/contextmatrix-protocol"
	"github.com/mhersson/contextmatrix/internal/githubauth"

	"github.com/mhersson/contextmatrix/internal/api"
	"github.com/mhersson/contextmatrix/internal/attention"
	"github.com/mhersson/contextmatrix/internal/auth"
	"github.com/mhersson/contextmatrix/internal/authstore"
	"github.com/mhersson/contextmatrix/internal/board"
	"github.com/mhersson/contextmatrix/internal/buildinfo"
	"github.com/mhersson/contextmatrix/internal/chat"
	"github.com/mhersson/contextmatrix/internal/clock"
	"github.com/mhersson/contextmatrix/internal/config"
	"github.com/mhersson/contextmatrix/internal/events"
	ghimport "github.com/mhersson/contextmatrix/internal/github"
	"github.com/mhersson/contextmatrix/internal/gitops"
	"github.com/mhersson/contextmatrix/internal/jiraimport"
	"github.com/mhersson/contextmatrix/internal/llmchannel"
	mcpserver "github.com/mhersson/contextmatrix/internal/mcp"
	"github.com/mhersson/contextmatrix/internal/metrics"
	"github.com/mhersson/contextmatrix/internal/modelcatalog"
	opsqlite "github.com/mhersson/contextmatrix/internal/opstore/sqlite"
	"github.com/mhersson/contextmatrix/internal/playbookrun"
	"github.com/mhersson/contextmatrix/internal/sentinel"
	"github.com/mhersson/contextmatrix/internal/service"
	"github.com/mhersson/contextmatrix/web"
)

var (
	version   string
	gitCommit string
	buildTime string
)

func buildVersion() string {
	if buildTime == "" {
		return ""
	}

	if version != "" {
		return buildTime + " " + version
	}

	if gitCommit != "" {
		return buildTime + " " + gitCommit
	}

	return buildTime
}

// llmEndpointFromConfig converts the on-disk llm_endpoint config into the
// wire-shape *protocol.LLMEndpoint carried on trigger/chat-start payloads.
// Nil when unconfigured (Type == "") so downstream consumers can treat
// "no endpoint" and "empty struct" identically. APIKey rides along on the
// returned value - never log it; log Type/BaseURL only if logging at all.
func llmEndpointFromConfig(e config.LLMEndpointConfig) *protocol.LLMEndpoint {
	if e.Type == "" {
		return nil
	}

	return &protocol.LLMEndpoint{
		Type:    e.Type,
		BaseURL: e.BaseURL,
		APIKey:  e.APIKey,
	}
}

func main() {
	// `contextmatrix auth <subcommand>` is a set of operator escape hatches
	// (admin recovery, master-key rotation) that run to completion and exit
	// without starting the server. Any other invocation falls through to the
	// unchanged server path below.
	if len(os.Args) > 1 && os.Args[1] == "auth" {
		os.Exit(runAuthCLI(os.Args[2:]))
	}

	// `contextmatrix config <subcommand>` prints defaults or validates a file
	// for contextmatrix-setup. Like auth it runs to completion and exits.
	if len(os.Args) > 1 && os.Args[1] == "config" {
		os.Exit(runConfigCLI(os.Args[2:]))
	}

	configPath := flag.String("config", "", "path to config file")

	flag.Usage = func() {
		out := flag.CommandLine.Output()

		fmt.Fprintf(out, "usage: %s [-config path]\n\n", os.Args[0])
		flag.PrintDefaults()
		fmt.Fprint(out, "\nsubcommands:\n"+
			"  config defaults                               print the complete default configuration as YAML\n"+
			"  config validate <file>                        load <file> as the server would; exit 1 on the first error\n"+
			"  auth reset-admin [--config PATH] <username>   issue a password-reset link for a locked-out admin\n"+
			"  auth rotate-master-key [--config PATH]        re-encrypt the credential pool under a fresh master key\n")
	}

	flag.Parse()

	if *configPath == "" {
		found := config.FindConfigPath()
		if found == "" {
			slog.New(slog.NewTextHandler(os.Stdout, nil)).Error(
				"no config file found; use -config to specify a path",
			)
			os.Exit(1)
		}

		configPath = &found
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		// Use a plain text handler for the startup error since config isn't loaded yet.
		slog.New(slog.NewTextHandler(os.Stdout, nil)).Error("failed to load config", "error", err)
		os.Exit(1)
	}

	// Register Prometheus metrics early, before building any component that
	// may observe them.
	metrics.Register(prometheus.DefaultRegisterer)

	logger := slog.New(cfg.BuildSlogHandler(os.Stdout))
	slog.SetDefault(logger)

	slog.Info("config loaded", "path", *configPath)

	// Construct the GitHub token provider (used by boards git, task-skills
	// git, REST API for issue importing, REST API for branch listing).
	var inner githubauth.TokenGenerator

	switch cfg.GitHub.AuthMode {
	case "app":
		inner, err = githubauth.NewAppProvider(
			cfg.GitHub.App.AppID,
			cfg.GitHub.App.InstallationID,
			cfg.GitHub.App.PrivateKeyPath,
			cfg.GitHub.ResolvedAPIBaseURL(),
		)
	case "pat":
		inner, err = githubauth.NewPATProvider(cfg.GitHub.PAT.Token)
	default:
		err = fmt.Errorf("unreachable: invalid auth_mode %q", cfg.GitHub.AuthMode)
	}

	if err != nil {
		slog.Error("failed to construct github token provider", "error", err)
		os.Exit(1)
	}

	tokenProvider := githubauth.NewCachingProvider(inner)

	slog.Info("github token provider initialized", "auth_mode", cfg.GitHub.AuthMode)

	heartbeatTimeout, err := cfg.HeartbeatDuration()
	if err != nil {
		slog.Error("invalid heartbeat_timeout", "error", err)
		os.Exit(1)
	}

	// Every boards repository: git manager (clone-on-empty first, so the
	// store sees the clone), store, commit queue and playbook store; then
	// the composite that routes by project name and one lock manager per
	// repo on the composite's view of it. Every manager shares one clock:
	// stall detection, the timeout-checker ticker and the lease rules
	// compare timestamps against the same monotonic reading.
	clk := clock.Real()

	boards, err := buildBoards(cfg, tokenProvider, heartbeatTimeout, clk)
	if err != nil {
		slog.Error("failed to initialize boards repositories", "error", err)
		os.Exit(1)
	}

	for _, b := range boards.repos {
		slog.Info("boards repository initialized", "repo", b.cfg.Name, "repo_path", b.cfg.Dir, "shared", b.cfg.Shared)
	}

	// Initialize task-skills git manager.
	taskSkillsCloneURL := ""
	if cfg.TaskSkills.GitCloneOnEmpty {
		taskSkillsCloneURL = cfg.TaskSkills.GitRemoteURL
	}

	// Capture whether the task-skills dir already has a .git before NewManager
	// runs PlainInit on an empty directory.
	taskSkillsHadGit := dirHasGit(cfg.TaskSkills.Dir)

	taskSkillsGit, err := gitops.NewManager(
		cfg.TaskSkills.Dir,
		taskSkillsCloneURL,
		"task-skills",
		tokenProvider,
	)
	if err != nil {
		slog.Error("failed to create task-skills git manager", "error", err)
		os.Exit(1)
	}

	slog.Info("task-skills git manager initialized", "repo_path", cfg.TaskSkills.Dir)

	startupPullTaskSkills(taskSkillsHadGit, cfg.TaskSkills.GitRemoteURL, taskSkillsGit)

	slog.Info("storage initialized", "repos", cfg.Boards.Names())

	// Initialize event bus
	bus := events.NewBus()

	slog.Info("event bus initialized")

	// Convert token costs from config to service types
	var tokenCosts map[string]service.ModelRate
	if cfg.TokenCosts != nil {
		tokenCosts = make(map[string]service.ModelRate, len(cfg.TokenCosts))
		for model, cost := range cfg.TokenCosts {
			tokenCosts[model] = service.ModelRate{
				Prompt:     cost.Prompt,
				Completion: cost.Completion,
				CacheRead:  cost.CacheRead,
				CacheWrite: cost.CacheWrite,
			}
		}
	}

	svc, err := service.NewCardServiceRepos(boards.composite, bus, tokenCosts, boards.svcRepos...)
	if err != nil {
		slog.Error("failed to create card service", "error", err)
		os.Exit(1)
	}

	slog.Info("card service initialized", "shared_boards", cfg.Boards.AnyShared(), "instance", cfg.Instance.ID)

	// A pre-existing project named "playbooks" in any boards repo collides
	// with that repo's playbooks directory, so the subsystem is disabled
	// (pbSvc stays nil) rather than failing startup - renaming that project
	// is an operator decision.
	var pbSvc *service.PlaybookService

	if boards.playbooksDisabledBy != "" {
		slog.Error("playbooks disabled: a project named \"playbooks\" exists in a boards repo; rename that project to enable playbooks",
			"repo", boards.playbooksDisabledBy)
	} else {
		pbSvc, err = service.NewPlaybookServiceRepos(boards.playbooks, boards.composite, bus, clk, boards.pbRepos...)
		if err != nil {
			slog.Error("failed to create playbook service", "error", err)
			os.Exit(1)
		}

		svc.SetPlaybookLister(boards.playbooks)
		pbSvc.SetCardForcer(svc)
		pbSvc.SetGitHubHosts(cfg.GitHub.AllowedHosts())

		slog.Info("playbook service initialized")
	}

	var pbRunner *playbookrun.Runner
	if pbSvc != nil {
		pbRunner = playbookrun.New(playbookrun.Config{
			Playbooks: pbSvc, Lister: boards.playbooks, Cards: svc, Bus: bus,
			Clock: clk, Instance: cfg.Instance.ID, Tick: 30 * time.Second,
		})
	}

	// Create context for background tasks
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// httpCtx is cancelled at the start of shutdown so that long-lived
	// connections (SSE streams) exit immediately instead of holding
	// server.Shutdown hostage until the timeout expires.
	httpCtx, httpCancel := context.WithCancel(ctx)
	defer httpCancel()

	// Validate guarantees stalled_check_interval parses and is positive.
	stalledTick, err := cfg.StalledCheckIntervalDuration()
	if err != nil {
		slog.Error("invalid stalled_check_interval", "error", err)
		cancel()
		os.Exit(1) //nolint:gocritic // cancel called explicitly above
	}

	// Initialize git sync
	syncGroup, err := wireGitSync(ctx, cfg, boards, svc, pbSvc, bus)
	if err != nil {
		slog.Error("failed to wire git sync", "error", err)
		cancel()
		os.Exit(1)
	}

	// After the sync wiring: on a shared board the checker's stall writes are
	// push-verified, so the sync runner must be in place before the first
	// tick can read it.
	svc.StartTimeoutChecker(ctx, stalledTick)

	// Multi-user auth: master key, auth.db, service, bootstrap link, janitor.
	// In auth.mode "none" every one of these stays nil/off and the router
	// behaves exactly as single-user CM always has.
	//
	// Declared and resolved before the GitHub issue syncer below so that
	// providerForProject (which closes over authSvc) never races the
	// syncer's background goroutine: authSvc is fully set - nil or not -
	// before ghSyncer.Start(ctx) ever runs.
	var authSvc *auth.Service

	if cfg.Auth.Mode == config.AuthModeMulti {
		masterKey, keyCreated, err := auth.LoadOrCreateMasterKey(cfg.Auth.MasterKeyFile)
		if err != nil {
			slog.Error("failed to load auth master key", "path", cfg.Auth.MasterKeyFile, "error", err)
			cancel()
			os.Exit(1)
		}

		if keyCreated {
			slog.Warn("auth: master key AUTO-GENERATED - move this file into real secret management",
				"path", cfg.Auth.MasterKeyFile)
		}

		authStore, err := authstore.Open(cfg.Auth.DBPath)
		if err != nil {
			slog.Error("failed to open auth store", "path", cfg.Auth.DBPath, "error", err)
			cancel()
			os.Exit(1)
		}
		defer authStore.Close()

		slog.Info("auth store opened", "path", cfg.Auth.DBPath)

		idleTTL, err := cfg.SessionIdleTTLDuration()
		if err != nil {
			// Unreachable: Validate() parses it. Belt and suspenders.
			slog.Error("invalid auth.session_idle_ttl", "error", err)
			cancel()
			os.Exit(1)
		}

		authSvc = auth.NewService(authStore, idleTTL)

		credKey, err := auth.DeriveKey(masterKey, auth.KeyPurposeCredentials)
		if err != nil {
			slog.Error("failed to derive credential key", "error", err)
			cancel()
			os.Exit(1)
		}

		authSvc.SetCredentialKey(credKey)

		// First-start bootstrap: with zero users nobody can log in, so mint
		// a one-time admin-creation link and print it. Re-issued on every
		// zero-user start; redemption re-checks the zero-user invariant.
		users, err := authStore.ListUsers(ctx)
		if err != nil {
			slog.Error("failed to check for existing users", "error", err)
			cancel()
			os.Exit(1)
		}

		if len(users) == 0 {
			bootstrapToken, err := authSvc.IssueBootstrapToken(ctx)
			if err != nil {
				slog.Error("failed to issue bootstrap token", "error", err)
				cancel()
				os.Exit(1)
			}

			slog.Info("=======================================================================")
			slog.Info("auth: no users exist yet - create the first admin account by opening:")
			slog.Info("auth: bootstrap link", "path", "/auth/token/"+bootstrapToken)
			slog.Info("auth: (prefix with this server's URL; the link is valid for 48h)")
			slog.Info("=======================================================================")
		}

		// Janitor: hourly sweep of expired sessions and unused expired
		// one-time tokens.
		go func() {
			ticker := time.NewTicker(time.Hour)
			defer ticker.Stop()

			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if n, err := authStore.DeleteExpiredSessions(ctx, time.Now()); err == nil && n > 0 {
						slog.Debug("auth janitor: swept expired sessions", "count", n)
					}

					if n, err := authStore.DeleteExpiredOneTimeTokens(ctx, time.Now()); err == nil && n > 0 {
						slog.Debug("auth janitor: swept expired tokens", "count", n)
					}
				}
			}
		}()

		slog.Info("multi-user auth enabled", "session_idle_ttl", idleTTL)
	}

	// ghAPIBase is the instance-wide GitHub API base URL - the fallback used
	// by providerForProject whenever a project has no credential binding, or
	// the instance runs in auth.mode "none".
	ghAPIBase := cfg.GitHub.ResolvedAPIBaseURL()

	// providerForProject resolves the token provider for a project's GitHub
	// operations. Used by both branch listing and GitHub issue sync below.
	// authSvc is fully resolved by this point (see comment above), so this
	// closure is race-free even though the issue syncer's background
	// goroutine may invoke it concurrently with later startup code. See
	// newProviderForProject (provider.go) for the resolution logic and its
	// direct test coverage.
	providerForProject := newProviderForProject(svc, authSvc, tokenProvider, ghAPIBase)

	// Compare links of a playbook without a base branch name the repository
	// default, looked up with the project's own credentials.
	if pbSvc != nil {
		pbSvc.SetDefaultBranchResolver(func(ctx context.Context, project, owner, repo string) (string, error) {
			provider, apiBase, err := providerForProject(ctx, project)
			if err != nil {
				return "", err
			}

			return ghimport.NewClientWithBaseURL(provider, apiBase).FetchDefaultBranch(ctx, owner, repo)
		})
	}

	// Start GitHub issue syncer if configured
	var ghSyncer *ghimport.Syncer

	if cfg.GitHub.IssueImporting.Enabled {
		syncInterval, _ := cfg.GitHub.IssueImporting.SyncIntervalDuration()
		ghClient := ghimport.NewClientWithBaseURL(tokenProvider, ghAPIBase)
		ghSyncer = ghimport.NewSyncer(svc, boards.composite, ghClient, syncInterval, cfg.GitHub.AllowedHosts())

		// Credential bindings only exist when auth is enabled - .board.yaml
		// bindings are validated against authSvc's credential pool, which is
		// nil in auth.mode "none". Leave clientFor unset (nil seam) there so
		// sync cycles keep using the constructor-injected static client.
		if authSvc != nil {
			ghSyncer.SetClientFor(func(ctx context.Context, pcfg *board.ProjectConfig) (*ghimport.Client, error) {
				provider, apiBase, err := providerForProject(ctx, pcfg.Name)
				if err != nil {
					return nil, err
				}

				return ghimport.NewClientWithBaseURL(provider, apiBase), nil
			})
		}

		ghSyncer.Start(ctx)
		slog.Info("github issue sync enabled", "interval", syncInterval)
	}

	// Images: images.db for private repos and project-less uploads, plus
	// the files of every shared boards repo layered in front of it. Runs
	// after the git sync wiring so the startup export sees the pulled cards.
	imageStore, err := wireImages(ctx, cfg, boards, svc)
	if err != nil {
		slog.Error("failed to initialize image store", "path", cfg.Images.DBPath, "error", err)
		cancel()
		os.Exit(1)
	}
	defer imageStore.Close()

	slog.Info("image store opened", "path", cfg.Images.DBPath, "repo_indexes", len(boards.imageIndexes()))

	// Op store: shared operational SQLite DB. Holds the chat schema (sessions,
	// messages, cost archive) and the model blacklist in one ops.db - the chat
	// manager, MCP report_incapable_model, and the runCard blacklist reader all
	// use this single store.
	opStore, err := opsqlite.Open(cfg.OpStore.DBPath)
	if err != nil {
		slog.Error("failed to open op store", "path", cfg.OpStore.DBPath, "error", err)
		cancel()
		os.Exit(1)
	}
	defer opStore.Close()

	slog.Info("op store opened", "path", cfg.OpStore.DBPath)

	svc.SetParkResetStore(opStore)
	svc.SetEditSnapshotStore(opStore)
	svc.SetModelRowCleaner(opStore)

	if pbSvc != nil {
		pbSvc.SetPinCleaner(opStore)
	}

	service.StartModelRowSweeper(ctx, bus, boards.composite, opStore)

	// Model catalog builder: constructed whenever there is a rate source. The
	// AA+agent path also yields selection candidates (routerCfg.Catalog below);
	// the endpoint-only path (chat-only deployments) yields pricing only.
	agentCfg, hasAgent := cfg.AgentBackend()

	chatBackendCfg, chatBackendEnabled := cfg.ChatBackend()
	chatOpenRouter := chatBackendEnabled && chatBackendCfg.APIKey != ""

	catalogBuilder := newCatalogBuilder(cfg, agentCfg, hasAgent, chatOpenRouter)

	llmChannel, err := llmchannel.New(ctx, llmchannel.Config{
		Endpoint:     llmEndpointFromConfig(cfg.LLMEndpoint),
		OAuthToken:   cfg.ClaudeCode.OAuthToken,
		Supported:    cfg.ClaudeCode.Backends,
		DefaultModel: cfg.ClaudeCode.DefaultModel,
		Effort:       cfg.ClaudeCode.Effort,
	}, opStore, bus)
	if err != nil {
		slog.Error("failed to init llm channel", "error", err)
		cancel()
		os.Exit(1)
	}

	slog.Info("llm channel ready", "mode", string(llmChannel.Mode()), "switchable", llmChannel.Switchable())

	// agentAA serves both the pricing warning and the routerCfg.Catalog guard.
	agentAA := hasAgent && agentCfg.AAAPIKey != ""

	if id := unpricedClaudeCodeDefault(cfg, agentAA); id != "" {
		slog.Warn("claude code models have no list price source; usage is recorded at $0 unless the endpoint catalog prices them",
			"default_model", id,
			"fix", "set backends.agent.aa_api_key or add token_costs rows for the models you use")
	}

	if catalogBuilder != nil {
		mode := "openrouter-catalog-only"

		if agentAA {
			if cfg.LLMEndpoint.Type == config.LLMEndpointTypeOpenAI {
				mode = "aa+candidates (openai)"
			} else {
				mode = "aa+candidates (openrouter)"
			}
		} else if cfg.LLMEndpoint.Type == config.LLMEndpointTypeOpenAI {
			mode = "endpoint-pricing-only"
		}

		slog.Info("model catalog builder initialized",
			"endpoint_type", cfg.LLMEndpoint.Type,
			"mode", mode,
			"quality_floor", catalogBuilder.Floor())
	}

	// Wire catalog rate lookup into the service so every cost path (ReportUsage,
	// RecalculateCosts, PriceTokens) can price models that are served but not in
	// the static token_costs override map (e.g. the agent's primary model when
	// no explicit rate is configured).
	var (
		servedModelsFn      func(context.Context) []api.ServedModelView
		validateChatModelFn func(context.Context, string) bool
		servedModelsSource  string
	)

	if catalogBuilder != nil {
		svc.SetCatalogRateLookup(catalogRateLookup(ctx, catalogBuilder))

		svc.SetModelValidator(catalogBuilder.Validate)

		routerServedModels := func(ctx context.Context) []api.ServedModelView {
			served := catalogBuilder.Served(ctx)
			views := make([]api.ServedModelView, len(served))

			for i, m := range served {
				views[i] = api.ServedModelView{ID: m.Slug, ContextWindow: m.ContextWindow}
			}

			return views
		}

		servedModelsFn = routerServedModels
		validateChatModelFn = catalogBuilder.Validate
		servedModelsSource = "openrouter"

		if cfg.LLMEndpoint.Type == config.LLMEndpointTypeOpenAI {
			servedModelsSource = "endpoint"
		}
	}

	// Chat: manager + SSE hub + idle reaper + warm-idle grace timer. The chat
	// store is the shared operational store (opStore) opened above.
	// ContextWindow is nil-receiver safe: a deployment without a catalog sends a window only for Claude Code aliases and IDs.
	attn := attention.New(bus)

	chatMgr, chatHub, chatCleanup, chatWorkerAPIKey := wireChat(ctx, cfg, svc, opStore, catalogBuilder.ContextWindow, llmChannel, llmChannel, attn.Notify)
	defer chatCleanup()

	// Wire backend subsystems: client, end-session subscriber, reconcile sweep,
	// and session-log manager.
	backendSys := wireBackendSubsystems(ctx, cfg, svc, bus, opStore)

	// Interface fields must stay untyped-nil when the backend is disabled -
	// a nil *backend.Client wrapped in the interface would defeat every
	// `!= nil` enablement check in the router.
	var taskBackend api.TaskBackend

	// Sentinel works only through the agent backend, so it has no controller without one.
	var sentinelCtl *sentinel.Controller

	if backendSys.Client != nil {
		taskBackend = backendSys.Client
		sentinelCfg := sentinel.Config{
			Store: opStore, Channel: llmChannel, Bus: bus, Clock: clk, Pricer: svc,
			Backend: backendSys.Client, Cards: svc, Instance: cfg.Instance.ID,
			Secrets: cfg.SecretValues, Locations: cfg.LocationValues, RepoURLs: cfg.RepoURLs, RepoOf: boards.composite.RepoOf,
			Version: buildinfo.Info().Version,
		}

		// A nil *PlaybookService or *Runner must stay a nil interface.
		if pbSvc != nil {
			sentinelCfg.Playbooks = pbSvc
		}

		if pbRunner != nil {
			sentinelCfg.Runner = pbRunner
		}

		sentinelCtl = sentinel.New(sentinelCfg)
		svc.SetSentinelMarks(sentinelCtl)
	}

	// A nil *PlaybookService or *Controller must stay a nil interface.
	attnSources := attention.Sources{Blueprints: chatMgr, Cards: svc}
	if pbSvc != nil {
		attnSources.Playbooks = pbSvc
	}

	if sentinelCtl != nil {
		attnSources.Holds = sentinelCtl
	}

	attn.Start(ctx, attnSources)

	// Attribute backend-generated audit-trail entries to the agent backend
	// when it resolves. Left unset otherwise - the affected service paths are
	// unreachable then, and the neutral "backend" default applies.
	if hasAgent {
		svc.SetTaskBackendName(config.BackendNameAgent)
	}

	sessionMgr := backendSys.SessionLog

	// run_card registers only when a task backend exists; the router fills the slot.
	var runnerSlot *mcpserver.RunnerSlot
	if taskBackend != nil {
		runnerSlot = &mcpserver.RunnerSlot{}
	}

	// Bound for blocking await_subtasks calls. Validate already rejects a value
	// that is unparseable or non-positive, so this only fires if the config was
	// hand-built. Zero hands the MCP server its own default rather than
	// duplicating the number here.
	awaitMax, err := cfg.AwaitMaxDuration()
	if err != nil {
		slog.Error("invalid await_max; falling back to the built-in default", "error", err)

		awaitMax = 0
	}

	// run_playbook registers only when a task backend can launch the cards.
	// The interface is assigned only when non-nil (typed-nil gotcha).
	var playbookPlayer mcpserver.PlaybookPlayer
	if taskBackend != nil && pbRunner != nil {
		playbookPlayer = pbRunner
	}

	_, architectConfigured := cfg.ArchitectBackend()

	knowledgeSvc, err := wireKnowledge(cfg.Knowledge)
	if err != nil {
		slog.Error("failed to start knowledge providers", "path", cfg.Knowledge.LogPath, "error", err)
		cancel()
		os.Exit(1)
	}

	// The knowledge tools register only when providers exist. The interface
	// is assigned only when non-nil (typed-nil gotcha).
	var knowledgeReader mcpserver.KnowledgeReader

	if knowledgeSvc != nil {
		defer func() {
			if err := knowledgeSvc.Close(); err != nil {
				slog.Warn("close knowledge service", "error", err)
			}
		}()

		knowledgeReader = knowledgeSvc

		slog.Info("knowledge providers configured", "providers", len(cfg.Knowledge.Providers), "log_path", cfg.Knowledge.LogPath)
	}

	// Create MCP server
	mcpSrv := mcpserver.NewServer(mcpserver.ServerConfig{
		Service:             svc,
		WorkflowSkillsDir:   cfg.WorkflowSkillsDir,
		ChatManager:         chatMgr,
		ImageStore:          imageStore,
		Blacklist:           opStore,
		Bus:                 bus,
		AwaitMax:            awaitMax,
		Playbooks:           pbSvc,
		CardRunner:          runnerSlot,
		PlaybookPlayer:      playbookPlayer,
		ArchitectConfigured: architectConfigured,
		Knowledge:           knowledgeReader,
		SubscriptionUsage:   llmChannel,
	})

	mcpHandler := mcpserver.NewHandler(mcpSrv, cfg.MCPAPIKey)
	if cfg.MCPAPIKey != "" {
		slog.Info("MCP authentication enabled")
	}

	jiraClient, err := wireJira(cfg.Jira)
	if err != nil {
		slog.Error("failed to construct jira client", "error", err)
		cancel()
		os.Exit(1)
	}

	if jiraClient != nil {
		if projects, listErr := svc.ListProjects(ctx); listErr != nil {
			slog.Warn("jira: could not check project_map targets", "error", listErr)
		} else {
			warnUnknownJiraTargets(cfg.Jira.ProjectMap, projects)
		}

		slog.Info("jira client initialized", "site_url", cfg.Jira.SiteURL, "auth_mode", cfg.Jira.AuthMode)
	}

	jiraWriteback, err := wireJiraWriteback(ctx, cfg.Jira, jiraClient, bus, svc, opStore)
	if err != nil {
		slog.Error("failed to start jira writeback", "error", err)
		cancel()
		os.Exit(1)
	}

	if jiraWriteback != nil {
		slog.Info("jira writeback started")
	}

	// An epic imports as a playbook, so the importer needs the playbook
	// subsystem. It runs imports on the app context, which shutdown cancels.
	var jiraImporter *jiraimport.Service

	switch {
	case jiraClient != nil && pbSvc != nil:
		jiraImporter = jiraimport.New(jiraClient, svc, pbSvc, jiraimport.Config{
			SiteURL: cfg.Jira.SiteURL, ProjectMap: cfg.Jira.ProjectMap, Bus: bus, Clock: clk,
		})
		jiraImporter.Start(ctx)
	case jiraClient != nil:
		slog.Warn("jira epic import disabled: playbooks are disabled")
	}

	// Create router with all API routes. MCP is registered on the inner mux
	// so it shares the same middleware chain as every other route - no
	// separate wrapping needed here.
	// Build RouterConfig with fields that are always present. Catalog is set
	// conditionally below to avoid boxing a nil *modelcatalog.Builder into the
	// catalogProvider interface - a typed nil defeats the h.catalog != nil guard
	// in runCard and causes a panic on the mutex lock (nil receiver dereference).
	// Blacklist, BlacklistAdmin and SelectorAdmin (all opStore) are always
	// non-nil so they are set unconditionally.
	// chatBackendCfg is the dedicated "chat" backend entry (nil when absent
	// or disabled), already fetched above for the catalog builder switch. Its
	// key authenticates the chat service's task-skills pointer fetch.
	routerCfg := api.RouterConfig{
		Service:                svc,
		Bus:                    bus,
		Syncer:                 syncGroup,
		Backend:                taskBackend,
		AgentBackendCfg:        agentCfg,
		MCPAPIKey:              cfg.MCPAPIKey,
		GitHubTokenProvider:    tokenProvider,
		WorkerDeniedRepoURLs:   workerDeniedRepoURLs(cfg, boards, taskSkillsGit),
		TaskSkillsDir:          cfg.TaskSkills.Dir,
		TaskSkillsGitRemoteURL: cfg.TaskSkills.GitRemoteURL,
		GitHubAPIBaseURL:       ghAPIBase,
		GitHubAllowedHosts:     cfg.GitHub.AllowedHosts(),
		ProviderForProject:     providerForProject,
		SessionManager:         sessionMgr,
		InstanceID:             cfg.Instance.ID,
		SharedBoards:           cfg.Boards.AnyShared(),
		BoardsRepos:            boardsRepoInfos(cfg.Boards),
		Theme:                  cfg.Theme,
		Version:                buildVersion(),
		Build:                  buildinfo.Info(),
		MCPHandler:             mcpHandler,
		ChatManager:            chatMgr,
		ChatHub:                chatHub,
		ChatBackendCfg:         chatBackendCfg,
		ArchitectBackendCfg:    cfg.Backends.Architect,
		ChatWorkerAPIKey:       chatWorkerAPIKey,
		ImageStore:             imageStore,
		Blacklist:              opStore,
		BlacklistAdmin:         opStore,
		ModelRows:              opStore,
		ModelRowsConfig:        modelRowsConfig(cfg),
		SelectorAdmin:          opStore,
		ServedModels:           servedModelsFn,      // nil when catalogBuilder == nil
		ServedModelsSource:     servedModelsSource,  // "" when catalogBuilder == nil
		ValidateChatModel:      validateChatModelFn, // nil when catalogBuilder == nil
		ClaudeCodeCatalog:      catalogBuilder,      // a nil builder is "no catalog"
		ModelLister:            catalogBuilder,      // a nil builder is "no catalog"
		ModelBlacklistEntries:  opStore,
		ClaudeCodeDefaultModel: cfg.ClaudeCode.DefaultModel,
		ChatModelPriced:        modelPricedFor(architectPriceFor(svc)),
		AuthService:            authSvc,
		AuthMode:               cfg.Auth.Mode,
		LLMChannel:             llmChannel,
		LLMChannelState:        llmChannel,
		LLMChannelStore:        opStore,
		Sentinel:               sentinelCtl,
		SentinelStore:          opStore,
		ConfiguredBackend:      configuredBackendKinds(cfg),
		CardRuns:               opStore,
		Mob:                    cfg.Mob,
		KnowledgeProviders:     cfg.Knowledge.ProviderNames(),
		Playbooks:              pbSvc,
		PlaybookRunner:         pbRunner,
		PlaybookPins:           opStore,
		MCPCardRunner:          runnerSlot,
		Attention:              attn,
	}

	routerCfg.JiraInfo = api.JiraInfo{
		SiteURL:          cfg.Jira.SiteURL,
		AuthMode:         cfg.Jira.AuthMode,
		WritebackEnabled: cfg.Jira.Writeback.Enabled,
	}

	if jiraClient != nil {
		routerCfg.Jira = jiraClient
	}

	if jiraWriteback != nil {
		routerCfg.JiraWriteback = jiraWriteback
	}

	if jiraImporter != nil {
		routerCfg.JiraImport = jiraImporter
	}

	if catalogBuilder != nil && agentAA {
		routerCfg.Catalog = catalogBuilder
		routerCfg.SelectorCatalog = catalogBuilder
		routerCfg.SelectorReasoningEffort = cfg.LLMEndpoint.ReasoningEffort
	}

	if authSvc != nil {
		routerCfg.CredentialExists = authSvc.CredentialExists
	}

	if cfg.LLMEndpoint.Type == config.LLMEndpointTypeOpenAI {
		// Serve the picker from the Builder's cached catalog - the same
		// /models fetch already shared by Rate and Candidates.
		routerCfg.ChatEndpointModels = func(ctx context.Context) ([]api.EndpointModelView, error) {
			eps := catalogBuilder.EndpointModels(ctx)
			out := make([]api.EndpointModelView, len(eps))

			for i, e := range eps {
				out[i] = api.EndpointModelView{ID: e.ID, Label: e.Label, MaxTokens: e.MaxTokens}
			}

			return out, nil
		}
	}

	mux := api.NewRouter(routerCfg)

	if pbRunner != nil {
		// After NewRouter: the router wires the launcher and stopper the
		// walkers need, and the sync wiring is already in place for the
		// run-state commits.
		pbRunner.Start(ctx)
	}

	if sentinelCtl != nil {
		sentinelCtl.Start(ctx)
	}

	slog.Info("MCP server registered", "endpoint", "/mcp")

	// Embed frontend and create SPA handler
	distFS, err := fs.Sub(web.DistFS, "dist")
	if err != nil {
		slog.Error("failed to create dist filesystem", "error", err)
		cancel()
		os.Exit(1)
	}

	handler := newSPAHandler(mux, distFS)

	server := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Port),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		BaseContext:       func(_ net.Listener) context.Context { return httpCtx },
	}

	errCh := make(chan error, 2)

	go func() {
		slog.Info("starting server", "port", cfg.Port)

		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server error", "error", err)

			errCh <- err
		}
	}()

	var adminServer *http.Server

	if cfg.AdminPort > 0 {
		adminBind := cfg.AdminBindAddr
		if adminBind == "" {
			adminBind = "127.0.0.1"
		}

		if adminBind != "127.0.0.1" && adminBind != "localhost" && adminBind != "::1" {
			slog.Warn("admin server bound to non-loopback address - pprof/metrics exposed; restrict via firewall",
				"addr", adminBind, "port", cfg.AdminPort)
		}

		adminServer = &http.Server{
			Addr:              net.JoinHostPort(adminBind, strconv.Itoa(cfg.AdminPort)),
			Handler:           newAdminMux(),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      60 * time.Second,
			IdleTimeout:       120 * time.Second,
		}

		go func() {
			slog.Info("starting admin server", "addr", adminServer.Addr)

			if err := adminServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				slog.Error("admin server error", "error", err)

				errCh <- err
			}
		}()
	}

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	select {
	case <-quit:
	case err := <-errCh:
		slog.Error("server failed, initiating shutdown", "error", err)
	}

	slog.Info("shutdown: initiated")

	// 5s is enough for in-flight REST requests to complete. Long-lived SSE
	// connections are already terminated by httpCancel() before Shutdown is
	// called.
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()

	if err := runShutdownSequence(shutdownCtx, shutdownComponents{
		HTTPServer:     server,
		AdminServer:    adminServer,
		SessionLog:     sessionMgr,
		CommitQueues:   boards.queues(),
		PlaybookRunner: pbRunner,
		Sentinel:       sentinelCtl,
		JiraImport:     jiraImporter,
		JiraWriteback:  jiraWriteback,
		Syncer:         syncGroup,
		GHSyncer:       ghSyncer,
		HTTPCancel:     httpCancel,
		AppCancel:      cancel,
	}); err != nil {
		slog.Error("server shutdown error", "error", err)
		os.Exit(1)
	}
}

// dirHasGit reports whether <dir>/.git exists (as a file or directory).
// Returns false for an empty dir string.
func dirHasGit(dir string) bool {
	if dir == "" {
		return false
	}

	_, err := os.Stat(filepath.Join(dir, ".git"))

	return err == nil
}

// catalogRateLookup prices a model from the served catalog, then from the
// Claude Code catalog.
func catalogRateLookup(ctx context.Context, b *modelcatalog.Builder) func(string) (service.ModelRate, bool) {
	return func(model string) (service.ModelRate, bool) {
		p, ok := b.Rate(ctx, model)
		if !ok {
			p, ok = b.ClaudeCodeRate(ctx, model)
		}

		if !ok {
			return service.ModelRate{}, false
		}

		return service.ModelRate{
			Prompt:     p.Prompt,
			Completion: p.Completion,
			CacheRead:  p.CacheRead,
			CacheWrite: p.CacheWrite,
		}, true
	}
}

// newCatalogBuilder constructs the model catalog Builder from the current
// configuration. Returns nil when there is no rate source (no AA key, no
// endpoint, and no OpenRouter catalog).
func newCatalogBuilder(cfg *config.Config, agentCfg *config.AgentBackendConfig, hasAgent bool, chatOpenRouter bool) *modelcatalog.Builder {
	agentAA := hasAgent && agentCfg.AAAPIKey != ""
	_, hasArchitect := cfg.ArchitectBackend()

	switch {
	case agentAA:
		var opts []modelcatalog.BuilderOption

		if cfg.LLMEndpoint.Type == config.LLMEndpointTypeOpenAI {
			priors := make(map[string]modelcatalog.PriorOverride, len(agentCfg.ModelPriors))
			for slug, p := range agentCfg.ModelPriors {
				priors[slug] = modelcatalog.PriorOverride{Coder: p.Coder, Reviewer: p.Reviewer}
			}

			opts = append(opts, modelcatalog.WithEndpoint(
				cfg.LLMEndpoint.BaseURL, cfg.LLMEndpoint.APIKey, priors),
				modelcatalog.WithReasoningEffort(cfg.LLMEndpoint.ReasoningEffort),
				modelcatalog.WithTokenCosts(catalogTokenCosts(cfg.TokenCosts)))
		}

		opts = append(opts, modelcatalog.WithFavorites(flattenFavorites(agentCfg.Favorites)))

		if cfg.ClaudeCode.Configured() {
			opts = append(opts, modelcatalog.WithClaudeCode())
		}

		return modelcatalog.NewBuilder(agentCfg.AAAPIKey, agentCfg.CatalogQualityFloor, agentCfg.ModelAllowlist, 0, opts...)

	case cfg.LLMEndpoint.Type == config.LLMEndpointTypeOpenAI:
		floor := 0.0
		if hasAgent {
			floor = agentCfg.CatalogQualityFloor
		}

		return modelcatalog.NewBuilder("", floor, nil, 0,
			modelcatalog.WithEndpoint(cfg.LLMEndpoint.BaseURL, cfg.LLMEndpoint.APIKey, nil),
			modelcatalog.WithTokenCosts(catalogTokenCosts(cfg.TokenCosts)))

	case hasAgent || chatOpenRouter || hasArchitect:
		var (
			allowlist []string
			favorites map[string]board.TierFavorites
		)

		if hasAgent {
			allowlist = agentCfg.ModelAllowlist
			favorites = agentCfg.Favorites
		}

		floor := 0.0
		if hasAgent {
			floor = agentCfg.CatalogQualityFloor
		}

		return modelcatalog.NewBuilder("", floor, allowlist, 0,
			modelcatalog.WithFavorites(flattenFavorites(favorites)))

	default:
		return nil
	}
}

// catalogTokenCosts projects the configured token_costs rate table for the
// catalog Builder, which uses it to price endpoint models the gateway serves
// without a pricing block.
func catalogTokenCosts(costs map[string]config.ModelRate) map[string]modelcatalog.ModelPrice {
	if len(costs) == 0 {
		return nil
	}

	out := make(map[string]modelcatalog.ModelPrice, len(costs))
	for model, c := range costs {
		out[model] = modelcatalog.ModelPrice{
			Prompt:     c.Prompt,
			Completion: c.Completion,
			CacheRead:  c.CacheRead,
			CacheWrite: c.CacheWrite,
		}
	}

	return out
}

// flattenFavorites de-duplicates every favorite slug across tiers and roles
// for the catalog Builder's vendor screen.
func flattenFavorites(favs map[string]board.TierFavorites) []string {
	seen := map[string]bool{}

	var out []string

	add := func(slugs []string) {
		for _, s := range slugs {
			if !seen[s] {
				seen[s] = true

				out = append(out, s)
			}
		}
	}

	for _, tf := range favs {
		add(tf.All)

		for _, slugs := range tf.ByRole {
			add(slugs)
		}
	}

	sort.Strings(out)

	return out
}

// startupPullTaskSkills performs a fast-forward pull of the task-skills repo
// at server startup. It is a best-effort operation: pull failures are logged
// as warnings but do not prevent the server from starting.
func startupPullTaskSkills(hadGit bool, remoteURL string, mgr *gitops.Manager) {
	if !hadGit || remoteURL == "" || mgr == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if err := mgr.PullFastForward(ctx); err != nil {
		slog.Warn("task-skills startup pull failed; serving cached copy",
			"dir", mgr.RepoPath(), "error", err)

		return
	}

	slog.Info("task-skills startup pull: ok", "dir", mgr.RepoPath())
}

// waitSyncer wraps a blocking Wait() call with a context deadline. It runs
// Wait() in a goroutine and returns nil as soon as it returns, or ctx.Err()
// if the deadline fires first. The goroutine is leaked in the timeout case -
// acceptable at shutdown because the process exits shortly after.
func waitSyncer(ctx context.Context, wait func()) error {
	done := make(chan struct{})

	go func() {
		defer close(done)

		wait()
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// newAdminMux returns a mux serving /debug/pprof/* and /metrics. The mux is
// intentionally scoped: it never mounts http.DefaultServeMux so nothing else
// that imports net/http/pprof (or blindly calls http.Handle) can leak through
// the admin listener.
func newAdminMux() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)

	mux.Handle("GET /metrics", promhttp.Handler())

	return mux
}

// spaContentSecurityPolicy backstops the markdown renderer: card bodies come
// from agents and external imports, so the page never runs inline script,
// loads plugins, gets framed, or submits a form off-site. Frames stay on CM's
// origin, where only the self-sealing mockup shell can be framed.
const spaContentSecurityPolicy = "script-src 'self'; object-src 'none'; frame-src 'self'; frame-ancestors 'none'; form-action 'self'; base-uri 'self'"

// mockupFramePath is the static shell that runs model-written mockups.
const mockupFramePath = "/mockup-frame.html"

// mockupFrameContentSecurityPolicy seals the shell in its own response: an
// opaque origin and no fetch, subresource or framed-URL load, however framed.
const mockupFrameContentSecurityPolicy = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; form-action 'none'; base-uri 'none'; frame-ancestors 'self'; sandbox allow-scripts"

// newSPAHandler wraps the API handler with static file serving and SPA fallback.
// API and health check routes are forwarded to the API handler. All other requests
// are served from the embedded frontend filesystem, falling back to index.html
// for client-side routing.
func newSPAHandler(apiHandler http.Handler, fsys fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(fsys))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/healthz" || r.URL.Path == "/readyz" || r.URL.Path == "/mcp" {
			apiHandler.ServeHTTP(w, r)

			return
		}

		if r.URL.Path == mockupFramePath {
			w.Header().Set("Content-Security-Policy", mockupFrameContentSecurityPolicy)
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("X-DNS-Prefetch-Control", "off")
			fileServer.ServeHTTP(w, r)

			return
		}

		w.Header().Set("Content-Security-Policy", spaContentSecurityPolicy)
		// External images in card bodies must not learn the board's origin.
		w.Header().Set("Referrer-Policy", "no-referrer")

		// Admin endpoints live on a separate listener; serving the SPA shell
		// for them on the main port would be confusing. 404 explicitly so
		// operators scraping the wrong port get a clear signal.
		if r.URL.Path == "/metrics" || strings.HasPrefix(r.URL.Path, "/debug/pprof/") {
			http.NotFound(w, r)

			return
		}

		// Try to serve a static file from the embedded dist
		path := strings.TrimPrefix(r.URL.Path, "/")
		if path == "" {
			path = "index.html"
		}

		if _, err := fs.Stat(fsys, path); err == nil {
			fileServer.ServeHTTP(w, r)

			return
		}

		// SPA fallback: serve index.html for client-side routes
		r.URL.Path = "/"
		fileServer.ServeHTTP(w, r)
	})
}

// chatBackendDisabled is a no-op chat.Backend used when no chat backend is
// configured. Every operation returns an error so callers fail fast instead
// of nil-panicking.
type chatBackendDisabled struct{}

func (chatBackendDisabled) StartChat(_ context.Context, _ chat.StartChatOpts) (string, error) {
	return "", fmt.Errorf("chat: no chat backend configured")
}

func (chatBackendDisabled) EndChat(_ context.Context, _ string) error {
	return fmt.Errorf("chat: no chat backend configured")
}

func (chatBackendDisabled) SendChatMessage(_ context.Context, _ protocol.MessagePayload) error {
	return fmt.Errorf("chat: no chat backend configured")
}

func (chatBackendDisabled) StreamLogs(ctx context.Context, _ string, _ func(chat.LogEntry)) error {
	<-ctx.Done()

	return ctx.Err()
}

// configuredBackendKinds lists the enabled backends: kinds in a fixed order.
func configuredBackendKinds(cfg *config.Config) []string {
	var kinds []string

	if _, ok := cfg.AgentBackend(); ok {
		kinds = append(kinds, config.BackendNameAgent)
	}

	if _, ok := cfg.ChatBackend(); ok {
		kinds = append(kinds, config.BackendNameChat)
	}

	if _, ok := cfg.ArchitectBackend(); ok {
		kinds = append(kinds, config.BackendNameArchitect)
	}

	return kinds
}

// modelRowsConfig is the configuration the model-rows routes report.
func modelRowsConfig(cfg *config.Config) api.ModelRowsConfig {
	out := api.ModelRowsConfig{
		EndpointType:           cfg.LLMEndpoint.Type,
		ClaudeCodeBackends:     cfg.ClaudeCode.Backends,
		ClaudeCodeDefaultModel: cfg.ClaudeCode.DefaultModel,
		ClaudeCodeEffort:       cfg.ClaudeCode.Effort,
	}

	if agent, ok := cfg.AgentBackend(); ok {
		out.EndpointDefaultModel = agent.DefaultModel
	}

	return out
}

// unpricedClaudeCodeDefault returns claude_code.default_model when it would be
// priced at $0: claude_code is configured, the Artificial Analysis catalog (the
// list price source) is not built, and token_costs has no row for it. Other
// Claude Code models need rows too; "" otherwise.
func unpricedClaudeCodeDefault(cfg *config.Config, agentAA bool) string {
	if !cfg.ClaudeCode.Configured() || agentAA {
		return ""
	}

	if _, ok := cfg.TokenCosts[cfg.ClaudeCode.DefaultModel]; ok {
		return ""
	}

	return cfg.ClaudeCode.DefaultModel
}
