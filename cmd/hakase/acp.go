// acp.go - the `hakase acp` bootstrap: the full agent wiring (config,
// sandbox, sessions, registry, runner, gates) served as an Agent Client
// Protocol v1 agent over stdio, so any ACP-compatible editor hosts hakase
// sessions natively. Lives in package main for the same reason as
// mcpserver.go: agent.Deps' factories reach main-only helpers (vision
// resolver, media setup), and internal/cli cannot import them back.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"amurru/hakase/internal/acp"
	"amurru/hakase/internal/agent"
	"amurru/hakase/internal/agentrun"
	"amurru/hakase/internal/cli"
	"amurru/hakase/internal/config"
	"amurru/hakase/internal/interfaces"
	"amurru/hakase/internal/knowledge"
	"amurru/hakase/internal/mcp"
	"amurru/hakase/internal/registry"
	"amurru/hakase/internal/sandbox"
	hakasesession "amurru/hakase/internal/session"
	"amurru/hakase/internal/skill"
	"amurru/hakase/internal/tracing"
	"amurru/hakase/internal/vision"

	"google.golang.org/adk/v2/tool"
)

func init() {
	cli.RegisterCommand("acp", "serve the Agent Client Protocol over stdio", runACP)
}

// runACP boots the agent stack exactly like `mcp serve --agent`, minus the
// MCP surfaces, and answers ACP v1 on stdin/stdout until stdin closes.
func runACP(_ []string) int {
	cfg, err := config.LoadConfig(config.ResolveConfigPath("config.json"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "hakase acp: loading config: %v\n", err)
		return 1
	}

	// Tracing (#18): install the OTLP provider before anything runs; no-op
	// unless tracing.enabled. Span export flushes on shutdown.
	shutdownTracing, err := tracing.Install(tracing.Options{
		Enabled:     cfg.Tracing.Enabled,
		Endpoint:    cfg.Tracing.Endpoint,
		Headers:     cfg.Tracing.Headers,
		SampleRatio: config.TracingSampleRatio(cfg),
		Version:     cli.Version,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "hakase acp: %v\n", err)
		return 1
	}
	defer shutdownTracing()

	// Init sandbox before any file or exec operations (same validation as
	// the web bootstrap; landlock mode was already refused at config load).
	sandbox.CurrentSandbox = sandbox.LoadSandboxConfig(cfg.Sandbox)
	if err := sandbox.ValidateSandboxConfig(sandbox.CurrentSandbox); err != nil {
		fmt.Fprintf(os.Stderr, "hakase acp: invalid sandbox config: %v\n", err)
		return 1
	}
	if warn := sandbox.SandboxStartupWarning(sandbox.CurrentSandbox); warn != "" {
		fmt.Fprintf(os.Stderr, "hakase acp: WARNING: %s\n", warn)
	}

	home := config.HakaseHome()
	_ = os.MkdirAll(filepath.Join(home, "logs"), 0o755)
	logFn := func(format string, args ...any) { log.Printf("acp: "+format, args...) }
	ifaceLog := interfaces.LogFunc(func(msg string) { logFn("%s", msg) })

	// stdout carries only JSON-RPC messages; keep every other writer off it.
	log.SetOutput(os.Stderr)

	// Vision hooks (same rationale as web.go: without the config hook,
	// image parts crash the OpenAI-compatible adapter).
	vision.CurrentConfig = func() *config.Config { return cfg }

	// Session service (snapshot ring from config, issue #21). Fail hard:
	// without sessions no ACP session can be created or loaded.
	store, err := hakasesession.NewSessionStoreWithSnapshotLimit(hakasesession.Dir, config.SessionSnapshotsMax(cfg))
	if err != nil {
		fmt.Fprintf(os.Stderr, "hakase acp: session store: %v\n", err)
		return 1
	}
	sessionSvc, err := hakasesession.NewSessionService(store)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hakase acp: session service: %v\n", err)
		return 1
	}
	sessionSvc.SetSnapshotsEnabled(config.SessionSnapshotsEnabled(cfg))

	// Project registry (fail-soft, same as web.go: a corrupt file disables
	// project features without blocking the server).
	if st, err := registry.NewStore(registry.DefaultPath()); err == nil {
		registry.Current = registry.NewService(st, ifaceLog)
	} else {
		logFn("project registry unavailable: %v", err)
	}

	// Build agent Deps (same wiring as mcpserver.go).
	deps := &agent.Deps{
		Config:         cfg,
		Log:            ifaceLog,
		SessionService: sessionSvc,

		NewMCPServerManagerFn: func(cfgAny any, logFn interfaces.LogFunc) (any, error) {
			c, ok := cfgAny.(*config.Config)
			if !ok {
				return nil, fmt.Errorf("NewMCPServerManagerFn: config is not *config.Config")
			}
			return mcp.NewMCPServerManager(c, logFn)
		},

		DiscoverMarkdownSkillsFn: func(cwd string, extraDirs []string, logFn interfaces.LogFunc) any {
			return skill.DiscoverMarkdownSkills(cwd, extraDirs, logFn)
		},

		CreateKnowledgeToolsFn: func(logFn interfaces.LogFunc, dir string, expansion bool) ([]tool.Tool, error) {
			return knowledge.CreateKnowledgeToolsWithOptions(knowledge.LogFunc(logFn), dir, knowledge.SearchOptions{
				Expansion:  expansion,
				Hybrid:     cfg.HybridSearch,
				EmbedModel: cfg.KnowledgeEmbedModel,
			})
		},

		CreateCronjobToolFn: func(logFn interfaces.LogFunc) (tool.Tool, error) {
			return cli.CreateCronjobTool(logFn)
		},
		StartCronSchedulerFn: func(logFn interfaces.LogFunc) {
			// Headless cron parity with the MCP agent server: scheduled
			// jobs fire only when the deployment opts in.
			if cfg.Channels.EnableCronScheduler {
				cli.StartCronScheduler(logFn)
			}
		},

		BuildQueryExpansionPromptFn: knowledge.BuildQueryExpansionPrompt,
		ParseQueryExpansionsFn:      knowledge.ParseQueryExpansions,

		ResolveVisionProviderFn: resolveVisionProvider,
	}

	// Media generation (zero-config guarantee, same as TUI and web).
	setupMedia(cfg, deps, ifaceLog)

	// The ACP server and its gates: the server must exist before the gates
	// (they consult its client capabilities), and both get the connection
	// once it is built.
	acpServer := acp.NewServer(acp.Deps{
		Runner:   nil,
		Sessions: sessionSvc,
		Log:      logFn,
		Name:     "hakase",
		Version:  cli.Version,
	})
	gates := acp.NewGates(acpServer,
		interfaces.ApprovalConfig{Mode: cfg.Approval.Mode, ExpirySeconds: cfg.Approval.ExpirySeconds},
		interfaces.ClarifyConfig{ExpirySeconds: cfg.Clarify.ExpirySeconds},
		logFn,
	)

	// Install the gates on the agent runtime BEFORE SetupRunner so the
	// very first tool call of the first turn already elicits the editor.
	runtime := &agent.Runtime{}
	runtime.SetApprovalGate(gates)
	runtime.SetClarifyGate(gates)

	// SIGINT/SIGTERM stop the server (editors normally just close stdin).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	runner, err := agent.SetupRunner(ctx, deps, runtime)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hakase acp: failed to setup agent runner: %v\n", err)
		return 1
	}
	// Gateway nested calls (mcp_call_tool) enforce the target tool's
	// PreToolUse/PostToolUse hooks with the resolved tool name, and audit
	// nested denials like direct calls (same wiring as mcpserver.go).
	if hooksRunner := deps.HooksRunner; hooksRunner != nil {
		mcp.SetGatewayPreToolUseCheck(hooksRunner.CheckPreToolUse)
		mcp.SetGatewayPostToolUseCheck(hooksRunner.CheckPostToolUse)
	}
	mcp.SetGatewayAuditHook(agent.AuditHookBlock)

	// Model capabilities feed the HistoryBuilder budget math and vision
	// detection (same background fetch as web.go / mcpserver.go).
	go func() {
		info, err := agent.FetchModelInfo(ctx, cfg)
		if err != nil {
			logFn("model info unavailable: %v", err)
			return
		}
		if deps.HistoryBuilder != nil {
			deps.HistoryBuilder.SetModelInfo(info)
		}
		vision.CurrentModelInfo = func() *interfaces.ModelInfo { return info }
	}()

	acpServer.SetRunner(agentrun.NewForTransport(runner, sessionSvc, "acp"))

	conn := acp.NewConn(os.Stdin, os.Stdout, acpServer, logFn)
	acpServer.SetConn(conn)
	gates.SetConn(conn)

	logFn("serving ACP v1 on stdio")
	conn.Serve(ctx)
	return 0
}
