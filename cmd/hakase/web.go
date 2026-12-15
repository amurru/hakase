// web.go - the `hakase web` and `hakase serve` server bootstrap.
// Lives in package main because handlers/cron.go imports internal/cli,
// preventing internal/cli from importing internal/web (import cycle).
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"amurru/hakase/internal/agent"
	"amurru/hakase/internal/auth"
	"amurru/hakase/internal/channel"
	"amurru/hakase/internal/channel/discord"
	"amurru/hakase/internal/channel/state"
	"amurru/hakase/internal/channel/telegram"
	"amurru/hakase/internal/cli"
	"amurru/hakase/internal/config"
	"amurru/hakase/internal/hooks"
	"amurru/hakase/internal/interfaces"
	"amurru/hakase/internal/knowledge"
	"amurru/hakase/internal/mcp"
	"amurru/hakase/internal/registry"
	"amurru/hakase/internal/sandbox"
	hakasesession "amurru/hakase/internal/session"
	"amurru/hakase/internal/skill"
	"amurru/hakase/internal/tracing"
	"amurru/hakase/internal/vision"
	"amurru/hakase/internal/web"
	"amurru/hakase/internal/web/handlers"
	"amurru/hakase/internal/web/sse"

	"google.golang.org/adk/v2/tool"
)

// minChannelGateExpirySeconds is the floor the bootstrap applies to the
// approval/clarify gate expiries when a channel is enabled: chat round-trips
// are slower than a desktop modal (Hermes defaults to 600s).
const minChannelGateExpirySeconds = 300

// insecureCookieFlag implements flag.Value for --insecure-cookie. Unlike a
// plain fs.Bool it records whether the flag was explicitly set, so the CLI can
// override the config file value in both directions (true and false) while an
// absent flag defers to the config file.
type insecureCookieFlag struct {
	value bool
	set   bool
}

// IsBoolFlag lets -insecure-cookie (no value) mean true, like the built-in
// bool flags.
func (f *insecureCookieFlag) IsBoolFlag() bool { return true }

func (f *insecureCookieFlag) Set(s string) error {
	b, err := strconv.ParseBool(s)
	if err != nil {
		return fmt.Errorf("invalid boolean value %q for -insecure-cookie: %v", s, err)
	}
	f.value = b
	f.set = true
	return nil
}

func (f *insecureCookieFlag) String() string { return strconv.FormatBool(f.value) }

// registerWebFlags registers the shared web/serve flags on fs and returns
// pointers to their parsed values. Single source of truth for the flag
// definitions so tests exercise the exact registration used by runServer.
func registerWebFlags(fs *flag.FlagSet) (port *int, host *string, insecureCookie *insecureCookieFlag) {
	port = fs.Int("port", 0, "port to listen on")
	host = fs.String("host", "", "host address to bind to")
	insecureCookie = &insecureCookieFlag{}
	fs.Var(insecureCookie, "insecure-cookie", "allow insecure (non-HTTPS) cookie transmission")
	return port, host, insecureCookie
}

// applyInsecureCookiePrecedence resolves the effective allow-insecure-cookie
// setting: an explicitly-set CLI flag wins over the config file value, which
// wins over the default (false).
func applyInsecureCookiePrecedence(cfgValue, flagSet, flagValue bool) bool {
	if flagSet {
		return flagValue
	}
	return cfgValue
}

// runWeb starts the full web UI server (SPA + API).
func runWeb(args []string) int {
	return runServer(args, true)
}

// runServe starts the API-only server (no SPA).
func runServe(args []string) int {
	return runServer(args, false)
}

// runServer is the shared bootstrap for web and serve modes.
func runServer(args []string, serveSPA bool) int {
	fs := flag.NewFlagSet("web", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	port, host, insecureCookie := registerWebFlags(fs)
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintf(os.Stderr, "hakase: invalid flags: %v\n", err)
		return 2
	}

	// Defaults: web=8080, serve=8081
	if *port == 0 {
		if serveSPA {
			*port = 8080
		} else {
			*port = 8081
		}
	}
	if *host == "" {
		*host = "127.0.0.1"
	}

	// Security: warn about network exposure.
	if *host == "0.0.0.0" {
		fmt.Fprintln(os.Stderr, "WARNING: Binding to 0.0.0.0 exposes the server on all network interfaces.")
		fmt.Fprintln(os.Stderr, "         Use a reverse proxy (nginx/Caddy) for TLS termination.")
	}

	// Security check: credentials must exist - unless unattended first-run
	// provisioning is configured (Tier 4: HAKASE_ADMIN_USERNAME +
	// HAKASE_ADMIN_PASSWORD), which lets a container image boot without a
	// manual setup step. The password env var is readable by same-user
	// processes: the standard container trade-off, never a replacement for
	// the interactive flow on an existing install.
	home := config.HakaseHome()
	credsPath := filepath.Join(home, "credentials.json")
	if _, err := os.Stat(credsPath); os.IsNotExist(err) {
		provisioned, perr := cli.ProvisionAdminFromEnv(credsPath)
		if perr != nil {
			fmt.Fprintf(os.Stderr, "hakase web: %v\n", perr)
			return 1
		}
		if !provisioned {
			fmt.Fprintln(os.Stderr,
				"hakase web: no admin login found at "+credsPath+".\n\n"+
					"Create one with:\n"+
					"  hakase auth set-password\n"+
					"or run 'hakase init' to configure hakase and set the admin login together.\n\n"+
					"For unattended boots, set both HAKASE_ADMIN_USERNAME and HAKASE_ADMIN_PASSWORD\n"+
					"(or pipe the password: printf %s \"$PASS\" | hakase auth set-password --username admin --password-stdin).")
			return 1
		}
		fmt.Fprintln(os.Stderr, "hakase web: admin login provisioned from HAKASE_ADMIN_USERNAME/HAKASE_ADMIN_PASSWORD (first run).")
	}

	// Load/generate JWT secret.
	jwtSecretPath := filepath.Join(home, "jwt-secret")
	jwtKey, err := auth.GenerateOrLoadSecret(jwtSecretPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hakase: failed to load JWT secret: %v\n", err)
		return 1
	}

	// Load config.
	cfg, err := config.LoadConfig(config.ResolveConfigPath("config.json"))
	if err != nil {
		if config.IsNoConfig(err) {
			fmt.Fprintf(os.Stderr, "hakase: %v\n", err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "hakase: failed to load config: %v\n", err)
		return 1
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
		fmt.Fprintf(os.Stderr, "hakase: %v\n", err)
		return 1
	}
	defer shutdownTracing()

	// --insecure-cookie (CLI) overrides auth.allow_insecure_cookie (config
	// file), which defaults to false. The cookie setter consumes the resolved
	// value (security-hardening Task 17 - W8).
	cfg.Auth.AllowInsecureCookie = applyInsecureCookiePrecedence(cfg.Auth.AllowInsecureCookie, insecureCookie.set, insecureCookie.value)

	// Init sandbox before any file or exec operations.
	// LoadConfig already refused landlock mode (issue #14); re-validate here
	// defensively so a directly-constructed config can never slip through.
	sandbox.CurrentSandbox = sandbox.LoadSandboxConfig(cfg.Sandbox)
	if err := sandbox.ValidateSandboxConfig(sandbox.CurrentSandbox); err != nil {
		fmt.Fprintf(os.Stderr, "hakase: invalid sandbox config: %v\n", err)
		return 1
	}
	if warn := sandbox.SandboxStartupWarning(sandbox.CurrentSandbox); warn != "" {
		fmt.Fprintf(os.Stderr, "hakase: WARNING: %s\n", warn)
		log.Printf("web: WARNING: %s", warn)
	}

	// Channels enabled? Approvals/clarifications may then be answered from a
	// phone, where sub-minute expiry is unanswerable (Hermes uses 600s).
	// Clamp to >=300s so the gates stay answerable over a chat round-trip.
	if cfg.Channels.Telegram.EnabledWithToken() || cfg.Channels.Discord.EnabledWithToken() {
		if cfg.Approval.ExpirySeconds > 0 && cfg.Approval.ExpirySeconds < minChannelGateExpirySeconds {
			log.Printf("web: channels enabled - approval expiry raised %ds -> %ds", cfg.Approval.ExpirySeconds, minChannelGateExpirySeconds)
			cfg.Approval.ExpirySeconds = minChannelGateExpirySeconds
		}
		if cfg.Clarify.ExpirySeconds > 0 && cfg.Clarify.ExpirySeconds < minChannelGateExpirySeconds {
			log.Printf("web: channels enabled - clarify expiry raised %ds -> %ds", cfg.Clarify.ExpirySeconds, minChannelGateExpirySeconds)
			cfg.Clarify.ExpirySeconds = minChannelGateExpirySeconds
		}
	}

	// Vision hooks: the BeforeModel callback rewrites user-attached image
	// parts into text (vision-model description) before the OpenAI-compatible
	// adapter sees them; without the config hook the rewrite is skipped and
	// InlineData parts crash the call with "openai: unsupported content part".
	// Config is load-once per process, so closing over cfg matches its lifecycle.
	vision.CurrentConfig = func() *config.Config { return cfg }

	// Init debug logging.
	_ = os.MkdirAll(filepath.Join(home, "logs"), 0o755)
	logToFile := func(msg string) {
		log.Printf("web: %s", msg)
	}

	// Create session service (snapshot ring from config, issue #21).
	var sessionSvc *hakasesession.SessionService
	if store, err := hakasesession.NewSessionStoreWithSnapshotLimit(hakasesession.Dir, config.SessionSnapshotsMax(cfg)); err == nil {
		if svc, err := hakasesession.NewSessionService(store); err == nil {
			svc.SetSnapshotsEnabled(config.SessionSnapshotsEnabled(cfg))
			sessionSvc = svc
		}
	}

	// Project registry (registered remote projects, project-registry DP-6+).
	// Checkouts live under the hakase home; a corrupt registry file disables
	// project features (registry.Current stays nil) without blocking the web
	// UI - the /api/projects endpoints then report 503.
	if st, err := registry.NewStore(registry.DefaultPath()); err == nil {
		registry.Current = registry.NewService(st, interfaces.LogFunc(logToFile))
	} else {
		log.Printf("web: project registry unavailable: %v", err)
	}

	// Build agent Deps (same wiring as main.go's runTUI).
	deps := &agent.Deps{
		Config:         cfg,
		Log:            interfaces.LogFunc(logToFile),
		SessionService: sessionSvc,

		NewMCPServerManagerFn: func(cfgAny any, logFn interfaces.LogFunc) (any, error) {
			c, ok := cfgAny.(*config.Config)
			if !ok {
				return nil, fmt.Errorf("NewMCPServerManagerFn: config is not *config.Config")
			}
			mgr, err := mcp.NewMCPServerManager(c, logFn)
			if err != nil {
				return nil, err
			}
			// Share the live manager through the package global so the web
			// API handlers and other consumers can reach it.
			mcp.MCPManager = mgr
			return mgr, nil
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
			// The background scheduler is TUI-only by default; channels
			// deployments opt in so scheduled jobs fire while headless.
			if cfg.Channels.EnableCronScheduler {
				cli.StartCronScheduler(logFn)
			}
		},

		BuildQueryExpansionPromptFn: knowledge.BuildQueryExpansionPrompt,
		ParseQueryExpansionsFn:      knowledge.ParseQueryExpansions,

		ResolveVisionProviderFn: resolveVisionProvider,
	}

	// Media generation (zero-config guarantee, same as TUI).
	setupMedia(cfg, deps, interfaces.LogFunc(logToFile))

	// Create the SSE bridge for real-time event streaming.
	bridge := sse.NewEventBridge()

	// Issue #14: per-exec sandbox fallback notices reach the run's web UI log
	// stream (visible) in addition to the audit trail (normative). Empty
	// sessionID falls back to the global topic so the notice is still seen.
	sandbox.SandboxNoticeFunc = func(sessionID, msg string) {
		log.Printf("web: sandbox fallback (session %s): %s", sessionID, msg)
		bridge.SendLog(sessionID, "WARNING: "+msg)
	}

	// Create web-based gates backed by the SSE bridge.
	approvalGate := handlers.NewWebApprovalGate(bridge, "", interfaces.ApprovalConfig{
		Mode:          cfg.Approval.Mode,
		ExpirySeconds: cfg.Approval.ExpirySeconds,
	})
	clarifyGate := handlers.NewWebClarifyGate(bridge, "", interfaces.ClarifyConfig{
		ExpirySeconds: cfg.Clarify.ExpirySeconds,
	})

	// Build Runtime and wire gates.
	runtime := &agent.Runtime{}
	runtime.SetApprovalGate(approvalGate)
	runtime.SetClarifyGate(clarifyGate)
	runtime.SetEventNotifier(bridge)
	// MCP elicitation prompts (2026-07-28 MRTR) ride the same gates, so a
	// remote server's confirm/form request lands in the web UI and Telegram
	// like any local approval/clarification. Headless processes never install
	// these and fail closed in internal/mcp.
	mcp.SetApprovalGate(approvalGate)
	mcp.SetClarifyGate(clarifyGate)

	// SetupRunner builds the ADK runner.
	ctx := context.Background()
	runner, err := agent.SetupRunner(ctx, deps, runtime)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hakase: failed to setup agent runner: %v\n", err)
		return 1
	}
	// Gateway nested calls (mcp_call_tool) enforce the target tool's
	// PreToolUse/PostToolUse hooks with the resolved tool name, and audit
	// nested denials like direct calls.
	if hooksRunner := deps.HooksRunner; hooksRunner != nil {
		mcp.SetGatewayPreToolUseCheck(hooksRunner.CheckPreToolUse)
		mcp.SetGatewayPostToolUseCheck(hooksRunner.CheckPostToolUse)
	}
	mcp.SetGatewayAuditHook(agent.AuditHookBlock)

	// Permissions refresh (M2): long-lived serve processes re-load the
	// layered policy on the enterprise poll interval so revocations land.
	// Stopped with the server below.
	permRoot, _ := os.Getwd()
	stopPermRefresh := agent.StartPermissionsRefresh(ctx, cfg, permRoot,
		hooks.OpenDefaultTrustStore(),
		func(msg string) { log.Printf("web: %s", msg) })
	defer stopPermRefresh()

	// NOTE (plan SL-001, audit B5): skill.EvolveMutateFn and
	// hctx.CurrentModelFunc are owned by agent.SetupRunner above; the
	// web/serve process (hosting cron-driven native jobs) needs no
	// per-entrypoint bridge.

	// Fetch model capabilities (context window, thinking support) in the
	// background and feed them to the HistoryBuilder for budget math and to
	// the vision package for main-model vision detection (mirrors runTUI in
	// main.go). Without this the HistoryBuilder has no budget limits; the
	// defensive nil guard in fitToBudget keeps runs safe until it lands.
	go func() {
		info, err := agent.FetchModelInfo(ctx, cfg)
		if err != nil {
			log.Printf("web: model info unavailable: %v", err)
			return
		}
		if deps.HistoryBuilder != nil {
			deps.HistoryBuilder.SetModelInfo(info)
		}
		vision.CurrentModelInfo = func() *interfaces.ModelInfo { return info }
	}()

	// Build the web server.
	handlers.HealthVersion = cli.Version
	handlers.HealthCommit = cli.Commit
	handlers.HealthDate = cli.Date
	srv := web.NewServer(jwtKey, sessionSvc)
	srv.SetAllowInsecureCookie(cfg.Auth.AllowInsecureCookie)
	srv.SetChatDeps(bridge, runner, runtime)
	srv.SetHistoryBuilder(deps.HistoryBuilder)
	srv.SetGates(approvalGate, clarifyGate)
	// Web RBAC (M4): parse auth.web_roles once from the loaded config -
	// never re-load by CWD - so a wrong working directory cannot silently
	// downgrade the queue to fully open.
	webRoles, err := handlers.ParseRoleMap(cfg.Auth.WebRoles)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hakase: %v\n", err)
		return 1
	}
	srv.SetApprovalRoles(webRoles)
	if len(webRoles) > 0 {
		log.Printf("web: approval RBAC active (%d listed identities)", len(webRoles))
	}

	// Cron lifecycle events reach the SSE bridge in web mode too (the TUI
	// wires its own listener in main.go); the channel router subscribes to
	// the same bridge events for push notifications.
	cli.CronJobNotify = bridge.CronJobEvent

	// Channel state store for the management API (status/pairing/revoke) -
	// opened even when channels are disabled so the UI can still show and
	// manage existing pairings. Cross-instance staleness is handled by the
	// store's reload-on-read.
	var chanStore *state.Store
	if st, err := state.OpenDefault(); err == nil {
		chanStore = st
	} else {
		log.Printf("web: channel state unavailable: %v", err)
	}

	// Communication channels (Telegram, Discord): start inside this process
	// so they share the runner, gates, bridge, sessions, and cron registry.
	// Fail-soft: a bad token logs loudly but never kills the web server.
	// One Service runs every enabled transport (each gets its own driver
	// label and goroutine).
	stopChannels := func() {}
	var chanRunning func() bool
	if cfg.Channels.Telegram.EnabledWithToken() || cfg.Channels.Discord.EnabledWithToken() {
		chanSvc, err := channel.NewService(channel.Deps{
			Bridge:   bridge,
			Runner:   runner,
			Sessions: sessionSvc,
			Approval: approvalGate,
			Clarify:  clarifyGate,
			Log:      func(format string, args ...any) { log.Printf("web: "+format, args...) },
		})
		if err != nil {
			log.Printf("web: channel service unavailable: %v", err)
		} else {
			if cfg.Channels.Telegram.EnabledWithToken() {
				tg, err := telegram.New(telegram.Deps{
					Service:      chanSvc,
					Config:       cfg.Channels.Telegram,
					SpeechToText: cfg.SpeechToText,
					TextToSpeech: cfg.TextToSpeech,
					Log:          func(format string, args ...any) { log.Printf("telegram: "+format, args...) },
				})
				if err != nil {
					log.Printf("web: telegram channel disabled: %v", err)
				} else {
					chanSvc.Register(tg, tg)
					log.Printf("web: telegram channel started")
				}
			}
			if cfg.Channels.Discord.EnabledWithToken() {
				dc, err := discord.New(discord.Deps{
					Service: chanSvc,
					Config:  cfg.Channels.Discord,
					Log:     func(format string, args ...any) { log.Printf("discord: "+format, args...) },
				})
				if err != nil {
					log.Printf("web: discord channel disabled: %v", err)
				} else {
					chanSvc.Register(dc, dc)
					log.Printf("web: discord channel started")
				}
			}
			chanSvc.Start()
			chanRunning = chanSvc.IsRunning
			stopChannels = func() { chanSvc.Stop(5 * time.Second) }
		}
	}

	// Expose channel status/pairing/revoke to the management API.
	srv.SetChannels(chanStore, chanRunning)

	// Register routes.
	if serveSPA {
		srv.RegisterDefaults(web.FrontendAssets())
	} else {
		srv.RegisterDefaults(nil)
	}

	// Start the HTTP server.
	addr := fmt.Sprintf("%s:%d", *host, *port)
	done := make(chan error, 1)

	go func() {
		if serveSPA {
			fmt.Printf("Hakase web UI: http://%s\n", addr)
		} else {
			fmt.Printf("Hakase API: http://%s\n", addr)
		}
		done <- srv.Run(addr)
	}()

	// Wait for shutdown signal.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	// External `hakase hooks ...` edits reload via SIGHUP (spec HK-111).
	installHooksReloadOnHup()

	select {
	case err := <-done:
		stopChannels()
		agent.CloseLSPLanguageServers()
		if err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(os.Stderr, "hakase: server error: %v\n", err)
			return 1
		}
		return 0
	case sig := <-sigCh:
		fmt.Fprintf(os.Stderr, "\nhakase: received %v, shutting down...\n", sig)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		agent.CloseLSPLanguageServers()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			fmt.Fprintf(os.Stderr, "hakase: shutdown error: %v\n", err)
			stopChannels()
			return 1
		}
		stopChannels()
		return 0
	}
}
