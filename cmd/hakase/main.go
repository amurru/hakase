// cmd/hakase is the entry point for the hakase binary, combining CLI dispatch
// (via internal/cli) and the interactive terminal UI (via internal/tui). Full
// dependency injection wires agent.Deps with all bridge factories, gates, and
// notifiers previously provided by root globals.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"amurru/hakase/internal/agent"
	"amurru/hakase/internal/cli"
	"amurru/hakase/internal/config"
	"amurru/hakase/internal/herdr"
	"amurru/hakase/internal/interfaces"
	"amurru/hakase/internal/knowledge"
	"amurru/hakase/internal/mcp"
	"amurru/hakase/internal/sandbox"
	hakasesession "amurru/hakase/internal/session"
	"amurru/hakase/internal/skill"
	"amurru/hakase/internal/tracing"
	"amurru/hakase/internal/tui"
	"amurru/hakase/internal/util"
	"amurru/hakase/internal/vision"

	tea "charm.land/bubbletea/v2"
	"google.golang.org/adk/v2/tool"
)

func main() {
	// Wire the real web/serve/TUI handlers into the dispatcher. They live in
	// package main (not internal/cli) because their dependencies import
	// internal/cli back (internal/web/handlers -> internal/cli): registering
	// from here keeps every subcommand on the uniform Dispatch path with no
	// import cycle.
	cli.RegisterCommand("web", "serve the web UI", runWeb)
	cli.RegisterCommand("serve", "run the API-only server", runServe)
	cli.RegisterCommand("tui", "launch the interactive terminal UI", runTUICommand)
	cli.RegisterCommand("run", "run one prompt non-interactively (scriptable)", runPromptCommand)
	// The agent-flavored MCP server (`mcp serve --agent`) needs the same
	// main-only deps factories as web/serve, so its bootstrap lives here and
	// internal/cli delegates through this hook.
	cli.MCPAgentServeFn = runMCPAgentServe

	// No subcommand falls through to the TUI handler via Dispatch, like
	// every other subcommand.
	os.Exit(cli.Dispatch(os.Args[1:]))
}

// tuiLaunch is the launch intent parsed from `hakase [tui]` flags. A bare
// launch starts a fresh session; --continue resumes the most recent session
// in the current directory; --resume <id> opens a named one.
type tuiLaunch struct {
	continueLast bool
	resumeID     string
}

// parseTUILaunchFlags parses the flags accepted by both `hakase` (bare)
// and `hakase tui ...`. The returned code is -1 when the caller should
// launch the TUI, or the exit code for help/usage errors.
func parseTUILaunchFlags(args []string) (tuiLaunch, int) {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var launch tuiLaunch
	fs.BoolVar(&launch.continueLast, "continue", false, "continue the most recent session in this directory")
	fs.BoolVar(&launch.continueLast, "c", false, "continue the most recent session (short)")
	fs.StringVar(&launch.resumeID, "resume", "", "resume the session with the given ID")
	fs.StringVar(&launch.resumeID, "r", "", "resume the session with the given ID (short)")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: hakase [tui] [--continue | --resume <session-id>]")
		fmt.Fprintln(os.Stderr, "A bare launch starts a new session.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return launch, 0
		}
		return launch, 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "unexpected argument %q\n\n", fs.Arg(0))
		fs.Usage()
		return launch, 2
	}
	return launch, -1
}

// applyTUILaunch sets the active session according to the launch intent.
// A bare launch clears it, so the first message creates a fresh session
// instead of silently appending to an old conversation; --continue keeps
// the most recent session NewSessionService restored; --resume opens a
// named one (a bad ID is an error, not a silent fallback).
func applyTUILaunch(svc *hakasesession.SessionService, launch tuiLaunch) error {
	switch {
	case launch.resumeID != "":
		return svc.SetActiveSession(launch.resumeID)
	case launch.continueLast:
		return nil
	default:
		svc.ClearActiveSession()
		return nil
	}
}

// runTUICommand adapts runTUI to the dispatcher handler shape: launching the
// interactive terminal UI, for both bare `hakase` and `hakase tui`.
func runTUICommand(args []string) int {
	launch, code := parseTUILaunchFlags(args)
	if code >= 0 {
		return code
	}
	return runTUI(launch)
}

// fatalConfigError reports a config-load failure and exits. A missing
// configuration is a first-run condition, not a bug, so its ErrNoConfig
// message (which already carries FirstRunHint) is printed without the log
// timestamp; every other load error stays fatal as before.
func fatalConfigError(err error) {
	if config.IsNoConfig(err) {
		fmt.Fprintln(os.Stderr, "hakase: "+err.Error())
		os.Exit(1)
	}
	log.Fatalf("Failed to load config: %v", err)
}

func runTUI(launch tuiLaunch) int {
	ctx := context.Background()

	cfg, err := config.LoadConfig(config.ResolveConfigPath("config.json"))
	if err != nil {
		fatalConfigError(err)
	}

	// Tracing (issue #18): install the OTLP provider before anything runs;
	// no-op unless tracing.enabled. Span export flushes on shutdown.
	shutdownTracing, err := tracing.Install(tracing.Options{
		Enabled:     cfg.Tracing.Enabled,
		Endpoint:    cfg.Tracing.Endpoint,
		Headers:     cfg.Tracing.Headers,
		SampleRatio: config.TracingSampleRatio(cfg),
		Version:     cli.Version,
	})
	if err != nil {
		log.Fatalf("tracing: %v", err)
	}
	defer shutdownTracing()

	// Init sandbox before any file or exec operations.
	// LoadConfig already refused landlock mode (issue #14); re-validate here
	// defensively so a directly-constructed config can never slip through.
	sandbox.CurrentSandbox = sandbox.LoadSandboxConfig(cfg.Sandbox)
	if err := sandbox.ValidateSandboxConfig(sandbox.CurrentSandbox); err != nil {
		log.Fatalf("Invalid sandbox config: %v", err)
	}

	// Vision hooks: feed the live config to the vision package so the
	// BeforeModel callback can rewrite user-attached image parts before the
	// OpenAI-compatible adapter rejects InlineData. init.go seeds nil; this
	// is the documented override point. Config is load-once per process.
	vision.CurrentConfig = func() *config.Config { return cfg }

	var program *tea.Program

	// Dev-mode structured JSON logging.
	if logPath := util.InitDebugLogging(cfg.Debug); logPath != "" {
		util.DebugEvent("startup", "log_file", logPath, "debug", true)
	}
	defer util.CloseDebugLogging()

	// Thread-safe log function that routes debug events to both the file
	// logger (via util.DebugEvent) and the TUI status bar (via program.Send).
	logToUI := func(msg string) {
		util.DebugEvent("status_log", "msg", msg)
		if program != nil {
			program.Send(tui.StatusLogMsg{Text: msg})
		}
	}

	// Issue #14: surface sandbox degradation visibly at startup (not just
	// debug logs) and per fallback exec. The audit trail is the normative
	// record; this hook is the TUI-visible half.
	if warn := sandbox.SandboxStartupWarning(sandbox.CurrentSandbox); warn != "" {
		log.Printf("WARNING: %s", warn)
		logToUI("WARNING: " + warn)
	}
	sandbox.SandboxNoticeFunc = func(sessionID, msg string) {
		if sessionID != "" {
			logToUI(fmt.Sprintf("WARNING [session %s]: %s", sessionID, msg))
		} else {
			logToUI("WARNING: " + msg)
		}
	}

	// Create the session service up front so the same instance backs both the
	// TUI (persistence) and the runner's HistoryBuilder (history injection).
	// Snapshot ring from config (issue #21).
	var sessionSvc *hakasesession.SessionService
	if store, err := hakasesession.NewSessionStoreWithSnapshotLimit(hakasesession.Dir, config.SessionSnapshotsMax(cfg)); err == nil {
		if svc, err := hakasesession.NewSessionService(store); err == nil {
			svc.SetSnapshotsEnabled(config.SessionSnapshotsEnabled(cfg))
			sessionSvc = svc
		}
	}

	// Launch intent: a bare launch starts a fresh session, --continue keeps
	// the most recent session restored by NewSessionService, and --resume
	// opens a named session. An explicit --resume must fail loudly when the
	// session store could not be opened instead of starting a fresh TUI.
	if sessionSvc != nil {
		if err := applyTUILaunch(sessionSvc, launch); err != nil {
			fmt.Fprintf(os.Stderr, "hakase: %v\n", err)
			return 1
		}
	} else if launch.resumeID != "" || launch.continueLast {
		// Both flags promise to reopen a session; a broken store must not
		// masquerade as "no previous session" (and silently lose messages).
		fmt.Fprintln(os.Stderr, "hakase: cannot reopen a session: the session store is unavailable")
		return 1
	}

	// Build Deps with all bridge factories that the agent package needs
	// during SetupRunner. These replace the old root-level global functions.
	deps := &agent.Deps{
		Config:         cfg,
		Log:            interfaces.LogFunc(logToUI),
		SessionService: sessionSvc,

		// MCP server manager factory: discovers, validates, and connects to
		// every configured MCP server (project config + user registry).
		NewMCPServerManagerFn: func(cfgAny any, logFn interfaces.LogFunc) (any, error) {
			c, ok := cfgAny.(*config.Config)
			if !ok {
				return nil, fmt.Errorf("NewMCPServerManagerFn: config is not *config.Config")
			}
			mgr, err := mcp.NewMCPServerManager(c, logFn)
			if err != nil {
				return nil, err
			}
			// Share the live manager through the package global so the TUI
			// (/mcp), slash commands, and other consumers can reach it.
			mcp.MCPManager = mgr
			return mgr, nil
		},

		// Markdown skill discovery: walks project directories and user skill
		// dirs for SKILL.md files.
		DiscoverMarkdownSkillsFn: func(cwd string, extraDirs []string, logFn interfaces.LogFunc) any {
			return skill.DiscoverMarkdownSkills(cwd, extraDirs, logFn)
		},

		// Knowledge base tools: save/recall/search/update/link/cite/list/lint.
		CreateKnowledgeToolsFn: func(logFn interfaces.LogFunc, dir string, expansion bool) ([]tool.Tool, error) {
			return knowledge.CreateKnowledgeToolsWithOptions(knowledge.LogFunc(logFn), dir, knowledge.SearchOptions{
				Expansion:  expansion,
				Hybrid:     cfg.HybridSearch,
				EmbedModel: cfg.KnowledgeEmbedModel,
			})
		},

		// Cron job tool: schedule one-shot or recurring agent tasks.
		CreateCronjobToolFn: func(logFn interfaces.LogFunc) (tool.Tool, error) {
			return cli.CreateCronjobTool(logFn)
		},

		// Background cron scheduler: ticks every 30s, fires due jobs.
		StartCronSchedulerFn: func(logFn interfaces.LogFunc) {
			cli.StartCronScheduler(logFn)
		},

		// HyDE-lite query expansion for search_knowledge.
		BuildQueryExpansionPromptFn: knowledge.BuildQueryExpansionPrompt,
		ParseQueryExpansionsFn:      knowledge.ParseQueryExpansions,

		// Vision model provider selection: config-driven (explicit provider,
		// base_url heuristic, or reuse primary).
		ResolveVisionProviderFn: resolveVisionProvider,
	}

	// Media generation: construct registry unconditionally (zero-config guarantee).
	setupMedia(cfg, deps, interfaces.LogFunc(logToUI))

	// Runtime holds interactive gates that are wired AFTER the tea.Program
	// exists (they need to Send tea.Msg into the TUI event loop).
	runtime := &agent.Runtime{}

	// SetupRunner builds all ADK agents, tools, context blocks, and the
	// ADK runner. Returns a *runner.Runner ready to serve agent runs.
	r, err := agent.SetupRunner(ctx, deps, runtime)
	if err != nil {
		log.Fatalf("Failed to setup agent runner: %v", err)
	}

	// NOTE (plan SL-001, audit B5): the skill-evolver mutator bridge
	// (skill.EvolveMutateFn) and the hctx.CurrentModelFunc hook are owned
	// by agent.SetupRunner above (it already imports internal/skill), so
	// live TUI runs mutate correctly with no per-entrypoint wiring.

	// Build the TUI model and the tea.Program.
	m := tui.NewModel(ctx, r, sessionSvc, cfg.ChatBufferSize, cfg.ShowThinking, cfg.ModelName, cfg.ThinkingLevel)
	program = tea.NewProgram(&m)
	m.SetProgram(program)

	// Resume paths only: render the active session's history into the chat
	// pane and announce it. Without the load the TUI would keep appending to
	// a conversation that is invisible on screen.
	if sessionSvc != nil && sessionSvc.HasActiveSession() {
		if sess := m.ResumeActiveSession(); sess != nil {
			m.AppendLog(fmt.Sprintf("Continuing session %q - /new starts a fresh one", sess.Title))
		}
	} else if launch.continueLast {
		m.AppendLog("No previous session in this directory - starting a new one")
	}

	// Install the Herdr lifecycle reporter when hakase runs inside a Herdr
	// pane. Releases authority on exit so Herdr stops tracking this agent.
	if rep := herdr.NewReporter(); rep != nil {
		m.SetHerdrReporter(rep)
	}
	defer m.HerdrRelease()

	// Wire TUI hook variables for slash command handlers that live in this
	// package (formerly in root). These are accessed by internal/tui/slash.go.
	tui.CurrentHistoryBuilder = deps.HistoryBuilder
	tui.RunBoardCommand = runBoardCommand
	tui.RunMCPCommand = runMCPCommand
	tui.RunHooksCommand = runHooksCommand
	tui.RunSidekickCommand = func(m *tui.AppModel, args string) tea.Cmd {
		return runSidekickCommand(m, args, runtime)
	}
	tui.SidekickBeginRun = func() {
		if sk := runtime.Sidekick(); sk != nil {
			sk.BeginRun()
		}
	}
	tui.SidekickEndRun = func() {
		if sk := runtime.Sidekick(); sk != nil {
			sk.EndRun()
		}
	}

	// Fatal shutdown path: release Herdr authority immediately before exiting.
	// The deferred release handles normal exits, but log.Fatalf bypasses defer.
	defer func() {
		if r := recover(); r != nil {
			m.HerdrRelease()
			log.Fatalf("fatal error: %v", r)
		}
	}()

	// Set approval and clarify configs on the TUI package so the gate
	// implementations (gates.go) can read expiry and mode at runtime.
	tui.SetApprovalConfig(interfaces.ApprovalConfig{
		Mode:          cfg.Approval.Mode,
		ExpirySeconds: cfg.Approval.ExpirySeconds,
	})
	tui.SetClarifyConfig(interfaces.ClarifyConfig{
		ExpirySeconds: cfg.Clarify.ExpirySeconds,
	})

	// Install interactive gates into the agent Runtime. The TUI model
	// implements interfaces.ApprovalGate, interfaces.ClarifyGate, and
	// interfaces.EventNotifier (see internal/tui/gates.go).
	runtime.SetApprovalGate(&m)
	runtime.SetClarifyGate(&m)
	runtime.SetEventNotifier(&m)
	// MCP elicitation prompts (2026-07-28 MRTR) ride the same TUI gates.
	mcp.SetApprovalGate(&m)
	mcp.SetClarifyGate(&m)
	// Gateway nested calls (mcp_call_tool) enforce the target tool's
	// PreToolUse/PostToolUse hooks with the resolved tool name, and audit
	// nested denials like direct calls.
	if hooksRunner := deps.HooksRunner; hooksRunner != nil {
		mcp.SetGatewayPreToolUseCheck(hooksRunner.CheckPreToolUse)
		mcp.SetGatewayPostToolUseCheck(hooksRunner.CheckPostToolUse)
	}
	mcp.SetGatewayAuditHook(agent.AuditHookBlock)

	// Wire the event notifier into the sidekick after the TUI model
	// exists. The sidekick is created during SetupRunner before the
	// tea.Program (and thus before the TUI model), so SetNotifier
	// must be called here to avoid nil-notifier drops on sidekick
	// events.
	if sk := runtime.Sidekick(); sk != nil {
		sk.SetNotifier(&m)
	}

	// Share the TUI's mid-run message queue with the HistoryBuilder so
	// prompts typed while the agent is busy are steered into the running
	// session at model-call boundaries (BeforeModelCallback).
	if deps.HistoryBuilder != nil {
		deps.HistoryBuilder.SetPendingQueue(m.PendingQueue())
	}

	// External `hakase hooks ...` edits reload via SIGHUP (spec HK-111).
	installHooksReloadOnHup()

	// Wire cron job lifecycle events to the TUI. This MUST happen before
	// the cron scheduler (started in SetupRunner) fires any jobs.
	cli.CronJobNotify = func(status, jobID, name, summary, outputPath string) {
		if program != nil {
			program.Send(tui.CronJobMsg{
				JobID:      jobID,
				Name:       name,
				Status:     status,
				Summary:    summary,
				OutputPath: outputPath,
			})
		}
	}

	// Stale session cleanup: run once at startup, then every 5 minutes.
	go func() {
		if sessionSvc != nil {
			removed, err := sessionSvc.CleanupStale(30 * 24 * time.Hour)
			if err == nil && removed > 0 {
				logToUI(fmt.Sprintf("Cleaned up %d stale session(s)", removed))
			}
		}
	}()
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			if sessionSvc != nil {
				removed, err := sessionSvc.CleanupStale(30 * 24 * time.Hour)
				if err == nil && removed > 0 {
					logToUI(fmt.Sprintf("Cleaned up %d stale session(s)", removed))
				}
			}
		}
	}()

	// Fetch model capabilities (context window, thinking support) in the
	// background so the status bar can show them once available.
	go func() {
		info, err := agent.FetchModelInfo(ctx, cfg)
		if err != nil {
			logToUI(fmt.Sprintf("Model info unavailable: %v", err))
			return
		}
		// Feed the model capabilities to the HistoryBuilder for budget math.
		if deps.HistoryBuilder != nil {
			deps.HistoryBuilder.SetModelInfo(info)
		}
		// Install the model info provider for vision and status bar use.
		vision.CurrentModelInfo = func() *interfaces.ModelInfo { return info }
		if program != nil {
			program.Send(tui.ModelInfoMsg{Info: info})
		}
	}()

	if _, err := program.Run(); err != nil {
		// log.Fatalf bypasses deferred functions; release Herdr authority
		// explicitly so Herdr stops tracking this agent on fatal exit.
		m.HerdrRelease()
		log.Fatalf("Error running program: %v", err)
	}
	util.DebugEvent("shutdown")
	return 0
}

// resolveVisionProvider selects the provider used to create the vision model.
// Precedence: an explicit vision_provider wins; otherwise vision_base_url
// forces an OpenAI-compatible endpoint; otherwise the main provider is reused.
func resolveVisionProvider(mainProvider agent.LLMProvider, cfg *config.Config) agent.LLMProvider {
	if cfg != nil && cfg.VisionProvider != "" {
		switch cfg.VisionProvider {
		case "gemini":
			return &agent.GeminiProvider{}
		case "openai", "openai-compatible":
			return &agent.OpenAIProvider{BaseURL: cfg.VisionBaseURL}
		}
	}
	if cfg != nil && cfg.VisionBaseURL != "" {
		return &agent.OpenAIProvider{BaseURL: cfg.VisionBaseURL}
	}
	return mainProvider
}
