// run.go - the `hakase run` one-shot prompt command: one prompt in, one
// answer out, no TTY. It is the CLI counterpart of the HTTP chat API: it
// boots the same agent stack, drives the transport-neutral agentrun.Driver,
// maps its EventSink onto stdout/stderr, and exits with the CLI's status
// convention (0 success, 1 runtime/agent error, 2 usage error).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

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
	"google.golang.org/genai"
)

// Output formats and approval policies accepted by `hakase run`.
const (
	runOutputText       = "text"
	runOutputJSON       = "json"
	runOutputStreamJSON = "stream-json"

	runApprovalDeny    = "deny"
	runApprovalAllow   = "allow"
	runApprovalAskFail = "ask-fail"

	// runErrorPrefix is the line agentrun emits when a turn fails
	// (agentrun.go: "Error: %v"); runSink mirrors it into the result's
	// error field, which drives exit code 1. Keep in step with the driver.
	runErrorPrefix = "Error: "

	// runTitleRunes caps a prompt-derived session title, mirroring
	// SessionService.ensureActiveSession's 60-rune cap.
	runTitleRunes = 60
)

// Stop reasons reported in the final result object.
const (
	runStopCompleted = "completed"
	runStopError     = "error"
	runStopTimeout   = "timeout"
	runStopCancelled = "cancelled"
)

// runOptions is the parsed `hakase run` invocation.
type runOptions struct {
	output    string
	sessionID string
	project   string
	model     string
	provider  string
	approval  string
	cwd       string
	timeout   time.Duration
	maxTurns  int

	prompt string
	stdin  bool // prompt comes from stdin ("-")
}

// parseRunArgs parses and validates the flags after "run". The returned code
// is -1 when the caller should execute, or the exit code for help/usage
// errors.
func parseRunArgs(args []string) (runOptions, int) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var opts runOptions
	fs.StringVar(&opts.output, "output", runOutputText, "output format: text, json or stream-json")
	fs.StringVar(&opts.sessionID, "session", "", "resume an existing session by id")
	fs.StringVar(&opts.project, "project", "", "bind the run to a registered project by name")
	fs.StringVar(&opts.model, "model", "", "override the configured model id")
	fs.StringVar(&opts.provider, "provider", "", "override the configured provider (gemini, openai, openai-compatible)")
	fs.StringVar(&opts.approval, "approval", runApprovalDeny, "approval policy for tool calls: deny, allow or ask-fail")
	fs.StringVar(&opts.cwd, "cwd", "", "change to this directory before running")
	fs.DurationVar(&opts.timeout, "timeout", 0, "abort the run after this duration (0 = no limit)")
	fs.IntVar(&opts.maxTurns, "max-turns", 0, "cap model calls for this prompt (0 = ADK default, -1 = unlimited)")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: hakase run [flags] <prompt>")
		fmt.Fprintln(os.Stderr, "       hakase run [flags] -        read the prompt from stdin")
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "Run one prompt non-interactively and print the answer.")
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "Flags:")
		fs.PrintDefaults()
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "Output formats:")
		fmt.Fprintln(os.Stderr, "  text         stream the answer to stdout (logs and thinking to stderr)")
		fmt.Fprintln(os.Stderr, `  json         one object at exit: {"session_id","reply","usage","cost_usd","tool_calls","stop_reason","error"}`)
		fmt.Fprintln(os.Stderr, `  stream-json  one NDJSON event per line (stream, thinking, log, usage, tool_call,`)
		fmt.Fprintln(os.Stderr, `               tool_result, done) ending with {"type":"result","result":<json object>}`)
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "Exit codes: 0 success, 1 runtime/agent error, 2 usage error.")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return opts, 0
		}
		return opts, 2
	}
	if fs.NArg() != 1 {
		if fs.NArg() == 0 {
			fmt.Fprintln(os.Stderr, "hakase run: missing prompt (pass text, or - to read stdin)")
		} else {
			fmt.Fprintf(os.Stderr, "hakase run: unexpected argument %q (quote the prompt; flags go before it)\n", fs.Arg(1))
		}
		fs.Usage()
		return opts, 2
	}
	opts.prompt = fs.Arg(0)
	if opts.prompt == "-" {
		opts.stdin = true
		opts.prompt = ""
	}

	switch opts.output {
	case runOutputText, runOutputJSON, runOutputStreamJSON:
	default:
		fmt.Fprintf(os.Stderr, "hakase run: invalid --output %q (want text, json or stream-json)\n", opts.output)
		return opts, 2
	}
	switch opts.approval {
	case runApprovalDeny, runApprovalAllow, runApprovalAskFail:
	default:
		fmt.Fprintf(os.Stderr, "hakase run: invalid --approval %q (want deny, allow or ask-fail)\n", opts.approval)
		return opts, 2
	}
	if opts.timeout < 0 {
		fmt.Fprintln(os.Stderr, "hakase run: --timeout must not be negative")
		return opts, 2
	}
	if opts.maxTurns < -1 {
		fmt.Fprintln(os.Stderr, "hakase run: --max-turns must be -1 (unlimited), 0 (ADK default) or positive")
		return opts, 2
	}
	return opts, -1
}

// resolvePrompt returns the prompt text from the positional argument or, for
// "-", from stdin. An empty prompt is a usage error: a run with nothing to
// say still boots the whole agent stack and burns a model call.
func resolvePrompt(opts runOptions, stdin io.Reader) (string, error) {
	prompt := opts.prompt
	if opts.stdin {
		b, err := io.ReadAll(stdin)
		if err != nil {
			return "", fmt.Errorf("reading prompt from stdin: %w", err)
		}
		prompt = string(b)
	}
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		if opts.stdin {
			return "", errors.New("empty prompt on stdin")
		}
		return "", errors.New("empty prompt")
	}
	return prompt, nil
}

// runPromptCommand is the `hakase run` dispatcher handler. It parses the
// invocation, resolves the prompt, and executes the run; the exit code
// follows the CLI convention.
func runPromptCommand(args []string) int {
	opts, code := parseRunArgs(args)
	if code >= 0 {
		return code
	}
	if opts.cwd != "" {
		if err := os.Chdir(opts.cwd); err != nil {
			fmt.Fprintf(os.Stderr, "hakase run: --cwd: %v\n", err)
			return 2
		}
	}
	prompt, err := resolvePrompt(opts, os.Stdin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hakase run: %v\n", err)
		return 2
	}
	return runPrompt(opts, prompt)
}

// runPrompt boots the agent stack and drives one turn. It mirrors the
// web/serve bootstrap (cmd/hakase/web.go) minus the HTTP surfaces: the same
// Deps factories, the same session store, and a non-interactive gate pair
// instead of the web approval/clarify gates.
func runPrompt(opts runOptions, prompt string) int {
	cfg, err := config.LoadConfig(config.ResolveConfigPath("config.json"))
	if err != nil {
		if config.IsNoConfig(err) {
			fmt.Fprintf(os.Stderr, "hakase: %v\n", err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "hakase run: failed to load config: %v\n", err)
		return 1
	}
	if opts.model != "" {
		cfg.ModelName = opts.model
	}
	if opts.provider != "" {
		cfg.Provider = opts.provider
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
		fmt.Fprintf(os.Stderr, "hakase run: %v\n", err)
		return 1
	}
	defer shutdownTracing()

	// Init sandbox before any file or exec operations (same validation as
	// the web bootstrap; landlock mode was already refused at config load).
	sandbox.CurrentSandbox = sandbox.LoadSandboxConfig(cfg.Sandbox)
	if err := sandbox.ValidateSandboxConfig(sandbox.CurrentSandbox); err != nil {
		fmt.Fprintf(os.Stderr, "hakase run: invalid sandbox config: %v\n", err)
		return 1
	}
	if warn := sandbox.SandboxStartupWarning(sandbox.CurrentSandbox); warn != "" {
		fmt.Fprintf(os.Stderr, "hakase run: WARNING: %s\n", warn)
	}

	// Vision hooks (same rationale as web.go: without the config hook,
	// attached image parts crash the OpenAI-compatible adapter).
	vision.CurrentConfig = func() *config.Config { return cfg }

	logFn := func(msg string) { fmt.Fprintf(os.Stderr, "hakase run: %s\n", msg) }

	// Per-exec sandbox fallback notices reach stderr in addition to the
	// audit trail (normative), same contract as the web/TUI bootstraps.
	sandbox.SandboxNoticeFunc = func(sessionID, msg string) {
		if sessionID != "" {
			logFn(fmt.Sprintf("WARNING [session %s]: %s", sessionID, msg))
		} else {
			logFn("WARNING: " + msg)
		}
	}

	// Session service: the run persists its user turn and answer here, and
	// --session resumes from it (the history builder reads the active one).
	store, err := hakasesession.NewSessionStoreWithSnapshotLimit(hakasesession.Dir, config.SessionSnapshotsMax(cfg))
	if err != nil {
		fmt.Fprintf(os.Stderr, "hakase run: session store: %v\n", err)
		return 1
	}
	sessionSvc, err := hakasesession.NewSessionService(store)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hakase run: session service: %v\n", err)
		return 1
	}
	sessionSvc.SetSnapshotsEnabled(config.SessionSnapshotsEnabled(cfg))

	// Project registry (fail-soft, same as web.go: a corrupt file disables
	// project features without blocking the run).
	if st, err := registry.NewStore(registry.DefaultPath()); err == nil {
		registry.Current = registry.NewService(st, interfaces.LogFunc(logFn))
	} else {
		logFn(fmt.Sprintf("project registry unavailable: %v", err))
	}

	sessionID, err := prepareRunSession(sessionSvc, opts.sessionID, prompt)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hakase run: %v\n", err)
		return runErrorCode(err)
	}
	if opts.project != "" {
		if err := bindRunProject(sessionSvc, sessionID, opts.project); err != nil {
			fmt.Fprintf(os.Stderr, "hakase run: %v\n", err)
			return runErrorCode(err)
		}
	}

	// Build agent Deps with the same bridge factories as the TUI/web
	// bootstraps so a one-shot run has the full tool set.
	deps := &agent.Deps{
		Config:         cfg,
		Log:            interfaces.LogFunc(logFn),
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
			// Share the live manager so gateway calls resolve the same
			// servers the run connected.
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
		// A one-shot run never starts the background scheduler: scheduled
		// jobs firing mid-run would interleave with the prompt's turn.
		StartCronSchedulerFn: func(interfaces.LogFunc) {},

		BuildQueryExpansionPromptFn: knowledge.BuildQueryExpansionPrompt,
		ParseQueryExpansionsFn:      knowledge.ParseQueryExpansions,

		ResolveVisionProviderFn: resolveVisionProvider,
	}

	// Media generation (zero-config guarantee, same as TUI and web).
	setupMedia(cfg, deps, interfaces.LogFunc(logFn))

	// Non-interactive gates: policy answers every ask, so a gate can never
	// block on a human that is not attached to this process. The CLI policy is
	// resolved into cfg before the stack is built because ApproveExec reads
	// it before the gate.
	approvalCfg := applyRunApproval(opts, cfg)
	gates := newRunGates(approvalCfg, cfg)
	runtime := &agent.Runtime{}
	runtime.SetApprovalGate(gates)
	runtime.SetClarifyGate(gates)

	// SIGINT/SIGTERM cancel the run (one more signal kills the process);
	// --timeout additionally bounds boot + turn.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if opts.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opts.timeout)
		defer cancel()
	}

	runner, err := agent.SetupRunner(ctx, deps, runtime)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hakase run: failed to setup agent runner: %v\n", err)
		return 1
	}
	// Gateway nested calls (mcp_call_tool) enforce the target tool's
	// PreToolUse/PostToolUse hooks with the resolved tool name, and audit
	// nested denials like direct calls (same wiring as web.go).
	if hooksRunner := deps.HooksRunner; hooksRunner != nil {
		mcp.SetGatewayPreToolUseCheck(hooksRunner.CheckPreToolUse)
		mcp.SetGatewayPostToolUseCheck(hooksRunner.CheckPostToolUse)
	}
	mcp.SetGatewayAuditHook(agent.AuditHookBlock)

	// Feed model capabilities to the HistoryBuilder for budget math and to
	// the vision package for main-model vision detection (mirrors web.go).
	// The accessor reads through the history builder's mutex, so the fetch
	// goroutine only calls SetModelInfo: swapping the global function while a
	// model request reads it would be a data race.
	if deps.HistoryBuilder != nil {
		vision.CurrentModelInfo = deps.HistoryBuilder.ModelInfo
		go func() {
			info, err := agent.FetchModelInfo(ctx, cfg)
			if err != nil {
				logFn(fmt.Sprintf("model info unavailable: %v", err))
				return
			}
			deps.HistoryBuilder.SetModelInfo(info)
		}()
	}

	driver := agentrun.NewForTransport(runner, sessionSvc, "cli")
	driver.MaxLLMCalls = opts.maxTurns

	sink := newRunSink(opts.output, os.Stdout, os.Stderr)
	res := runOneTurn(ctx, driver, sessionID, prompt, sink)
	if err := emitRunOutput(opts.output, os.Stdout, os.Stderr, res); err != nil {
		fmt.Fprintf(os.Stderr, "hakase run: writing output: %v\n", err)
		return 1
	}
	// A streamed event that failed to write means the consumer did not get
	// the full output, even when the final line made it: still a failure.
	if err := sink.outputError(); err != nil {
		fmt.Fprintf(os.Stderr, "hakase run: writing output: %v\n", err)
		return 1
	}
	return res.exitCode()
}

// titleFromPrompt derives a session title from the prompt, mirroring
// SessionService.ensureActiveSession's 60-rune cap (rune-safe).
func titleFromPrompt(prompt string) string {
	r := []rune(prompt)
	if len(r) > runTitleRunes {
		return string(r[:runTitleRunes]) + "..."
	}
	return prompt
}

// prepareRunSession resolves the session a run executes in: it resumes
// sessionID (which must exist) or creates a fresh session titled from the
// prompt, records the user turn, and leaves the session active so the
// history builder injects its history. Returns the session id.
func prepareRunSession(svc *hakasesession.SessionService, sessionID, prompt string) (string, error) {
	if sessionID != "" {
		if err := svc.SetActiveSession(sessionID); err != nil {
			return "", fmt.Errorf("%w: %v", errUnknownSession, err)
		}
	} else {
		sess, err := svc.CreateSession(titleFromPrompt(prompt))
		if err != nil {
			return "", err
		}
		sessionID = sess.ID
	}
	// Persist the user turn before the run, the same contract as the web
	// handler and the channels: the prompt survives even a failed turn.
	if err := svc.RecordUsageInSession(sessionID, "user", prompt, "", 0, nil); err != nil {
		return "", fmt.Errorf("record user message: %w", err)
	}
	return sessionID, nil
}

// bindRunProject attaches a registered project to the session so the run is
// anchored to its checkout (project-registry DP-7, resolved by agentrun).
func bindRunProject(svc *hakasesession.SessionService, sessionID, name string) error {
	if registry.Current == nil {
		return fmt.Errorf("cannot bind --project %q: the project registry is unavailable", name)
	}
	p, err := registry.Current.Store().GetByName(name)
	if err != nil {
		if errors.Is(err, registry.ErrNotFound) {
			return usagef("unknown project %q (see `hakase projects list`)", name)
		}
		return err
	}
	if p.Status != registry.StatusReady {
		return fmt.Errorf("project %q is %s, not ready; sync it first (`hakase projects sync %s`)", p.Name, p.Status, p.Name)
	}
	return svc.BindProject(sessionID, p.ID, p.Name)
}

// errUnknownSession marks a --session id that does not exist: the caller's
// mistake, so exit code 2, not a runtime failure.
var errUnknownSession = errors.New("unknown session")

// usageError marks a failure that is the caller's fault (exit code 2).
type usageError struct{ err error }

func (e usageError) Error() string { return e.err.Error() }
func (e usageError) Unwrap() error { return e.err }

func usagef(format string, args ...any) error {
	return usageError{err: fmt.Errorf(format, args...)}
}

// runErrorCode maps a setup error onto the CLI convention: usage mistakes
// exit 2, everything else is a runtime failure (1).
func runErrorCode(err error) int {
	var ue usageError
	if errors.As(err, &ue) || errors.Is(err, errUnknownSession) {
		return 2
	}
	return 1
}

// turnDriver is the slice of agentrun.Driver the run command needs; tests
// substitute a fake to pin output formats and exit codes without a model.
type turnDriver interface {
	RunTurn(ctx context.Context, sessionID string, content *genai.Content, sink agentrun.EventSink)
}

// runOneTurn drives one turn and returns the stable result object. The run's
// context error distinguishes timeout/cancel from an agent error.
func runOneTurn(ctx context.Context, d turnDriver, sessionID, prompt string, sink *runSink) runResult {
	sink.sessionID = sessionID
	d.RunTurn(ctx, sessionID, genai.NewContentFromText(prompt, genai.RoleUser), sink)
	return sink.finish(ctx)
}

// runApprovalConfig maps the CLI policy onto the runtime approval config.
// deny/allow pass through; ask-fail maps onto "interactive" so ApproveExec
// consults the gate, which fails fast instead of waiting on a prompt no one
// can answer.
func runApprovalConfig(mode string, cfg *config.Config) interfaces.ApprovalConfig {
	effective := "interactive"
	switch mode {
	case runApprovalDeny:
		effective = "deny"
	case runApprovalAllow:
		effective = "allow"
	}
	return interfaces.ApprovalConfig{Mode: effective, ExpirySeconds: cfg.Approval.ExpirySeconds}
}

// applyRunApproval resolves the CLI policy into cfg before the agent stack is
// built. ApproveExec reads cfg.Approval.Mode (copied into Deps.ApprovalCfg by
// SetupRunner) before it consults the gate, so a config-file "allow" would
// otherwise auto-approve past a CLI --approval deny, and a config-file "deny"
// would override --approval allow. The flag always wins for this run;
// unknown-risk and Flow Guard asks stay fail-closed inside ApproveExec.
func applyRunApproval(opts runOptions, cfg *config.Config) interfaces.ApprovalConfig {
	approval := runApprovalConfig(opts.approval, cfg)
	cfg.Approval.Mode = approval.Mode
	return approval
}

// runGates implements interfaces.ApprovalGate and interfaces.ClarifyGate for
// `hakase run`. A one-shot process has no human attached, so every ask that
// needs a decision is answered by policy immediately: the pure allow/deny
// modes are resolved by ApproveExec before the gate is consulted, and
// anything that still lands here (unknown risk, a Flow Guard ask, or
// --approval ask-fail) fails closed with an actionable error instead of
// blocking.
type runGates struct {
	approval interfaces.ApprovalConfig
	clarify  interfaces.ClarifyConfig
}

// newRunGates builds the non-interactive gate pair for a run from the
// resolved approval config (see applyRunApproval).
func newRunGates(approval interfaces.ApprovalConfig, cfg *config.Config) *runGates {
	return &runGates{
		approval: approval,
		clarify:  interfaces.ClarifyConfig{ExpirySeconds: cfg.Clarify.ExpirySeconds},
	}
}

// AskApproval never blocks. In deny mode it refuses quietly (consistent with
// the MCP headless gates); otherwise the call needs a human decision this
// process cannot collect, so it fails closed with the policy hint.
func (g *runGates) AskApproval(_ context.Context, req interfaces.ApprovalRequest) (bool, error) {
	if g.approval.Mode == runApprovalDeny {
		return false, nil
	}
	return false, fmt.Errorf(
		"approval required for %s (risk: %s) but this run is non-interactive; rerun with --approval allow to auto-approve or --approval deny to refuse",
		req.Tool, req.Risk)
}

// ApprovalConfig returns the runtime approval configuration.
func (g *runGates) ApprovalConfig() interfaces.ApprovalConfig { return g.approval }

// ApprovalExpiry returns the configured approval expiry (default 60s).
func (g *runGates) ApprovalExpiry() time.Duration {
	if g.approval.ExpirySeconds <= 0 {
		return 60 * time.Second
	}
	return time.Duration(g.approval.ExpirySeconds) * time.Second
}

// AskClarify never blocks: the question is reported back as a tool error so
// the model continues with what it has instead of waiting for an answer.
func (g *runGates) AskClarify(_ context.Context, req interfaces.ClarifyRequest) (interfaces.ClarifyResponse, error) {
	return interfaces.ClarifyResponse{}, fmt.Errorf(
		"the agent asked for clarification (%q) but this run is non-interactive; answer it by passing a more specific prompt",
		req.Question)
}

// ClarifyConfig returns the runtime clarify configuration.
func (g *runGates) ClarifyConfig() interfaces.ClarifyConfig { return g.clarify }

// ClarifyExpiry returns the configured clarify expiry (default 120s).
func (g *runGates) ClarifyExpiry() time.Duration {
	if g.clarify.ExpirySeconds <= 0 {
		return 120 * time.Second
	}
	return time.Duration(g.clarify.ExpirySeconds) * time.Second
}

// runUsage is the token usage summary of one run.
type runUsage struct {
	Tokens    int `json:"tokens"`
	Cached    int `json:"cached"`
	BudgetPct int `json:"budget_pct"`
}

// runToolCall is one tool invocation of the run, reconstructed from the
// driver's structured graph events.
type runToolCall struct {
	Name       string          `json:"name"`
	Args       json.RawMessage `json:"args,omitempty"`
	OK         bool            `json:"ok"`
	Error      string          `json:"error,omitempty"`
	DurationMs int64           `json:"duration_ms,omitempty"`
}

// runResult is the stable object `--output json` prints and the payload of
// stream-json's final `result` line. Every field is always present so
// consumers can rely on the shape.
type runResult struct {
	SessionID  string        `json:"session_id"`
	Reply      string        `json:"reply"`
	Usage      runUsage      `json:"usage"`
	CostUSD    float64       `json:"cost_usd"`
	ToolCalls  []runToolCall `json:"tool_calls"`
	StopReason string        `json:"stop_reason"`
	Error      string        `json:"error"`
}

// exitCode maps the outcome onto the CLI convention: 0 success, 1 runtime.
func (r runResult) exitCode() int {
	if r.StopReason == runStopCompleted {
		return 0
	}
	return 1
}

// runStreamEvent is one NDJSON line of --output stream-json. Every line
// carries a type (and, except for result payloads, the session id); fields
// are omitted when empty. Types:
//
//	stream       answer delta (content)
//	thinking     reasoning delta (content)
//	log          activity line (line)
//	usage        token usage update (tokens, cached, cost_usd, budget_pct)
//	tool_call    tool invocation started (tool, call_id, args)
//	tool_result  tool invocation finished (tool, call_id, ok, error, duration_ms)
//	done         the turn ended; the result line follows
//	result       final line: result carries the runResult object
type runStreamEvent struct {
	Type       string          `json:"type"`
	SessionID  string          `json:"session_id,omitempty"`
	Content    string          `json:"content,omitempty"`
	Line       string          `json:"line,omitempty"`
	Tokens     int             `json:"tokens,omitempty"`
	Cached     int             `json:"cached,omitempty"`
	CostUSD    float64         `json:"cost_usd,omitempty"`
	BudgetPct  int             `json:"budget_pct,omitempty"`
	Tool       string          `json:"tool,omitempty"`
	CallID     string          `json:"call_id,omitempty"`
	Args       json.RawMessage `json:"args,omitempty"`
	OK         *bool           `json:"ok,omitempty"`
	Error      string          `json:"error,omitempty"`
	DurationMs int64           `json:"duration_ms,omitempty"`
	Result     *runResult      `json:"result,omitempty"`
}

// writeStreamEvent prints one NDJSON event line. The write error is returned
// so a broken stdout (closed pipe, full disk) reaches the exit code instead of
// silently truncating the event stream.
func writeStreamEvent(w io.Writer, ev runStreamEvent) error {
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(b))
	return err
}

// runSink maps agentrun.EventSink onto the run command's output and
// accumulates the final result:
//
//	text         answer deltas stream to out; thinking and activity to errOut
//	json         nothing until the end (activity still goes to errOut); the
//	             caller prints one runResult object
//	stream-json  one NDJSON event per line as it happens, final result line
//
// The driver calls it from one goroutine; the mutex keeps the accumulated
// state consistent for the post-run read anyway.
type runSink struct {
	format    string
	out       io.Writer
	errOut    io.Writer
	sessionID string

	mu           sync.Mutex
	answer       strings.Builder
	usage        runUsage
	costUSD      float64
	tools        []runToolCall
	openCalls    map[string]int
	errorLine    string
	thinkingOpen bool
	outputErr    error // first failed stdout write, surfaced as exit code 1
}

// newRunSink creates a sink for the given output format.
func newRunSink(format string, out, errOut io.Writer) *runSink {
	return &runSink{
		format:    format,
		out:       out,
		errOut:    errOut,
		openCalls: map[string]int{},
	}
}

// emit writes one stream-json event and remembers the first write failure:
// EventSink callbacks cannot return errors, so the failure is reported after
// the run (outputError) and turns the exit code into 1.
func (s *runSink) emit(ev runStreamEvent) {
	if err := writeStreamEvent(s.out, ev); err != nil && s.outputErr == nil {
		s.outputErr = err
	}
}

// outputError returns the first failed stdout write, if any.
func (s *runSink) outputError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.outputErr
}

// OnStream reports a text delta: content for the answer, thinking for
// reasoning.
func (s *runSink) OnStream(_, content, thinking string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if content != "" {
		s.answer.WriteString(content)
	}
	if thinking != "" {
		s.writeThinking(thinking)
	}
	switch s.format {
	case runOutputText:
		if content != "" {
			s.breakThinking()
			if _, err := fmt.Fprint(s.out, content); err != nil && s.outputErr == nil {
				s.outputErr = err
			}
		}
	case runOutputStreamJSON:
		if content != "" {
			s.emit(runStreamEvent{Type: "stream", SessionID: s.sessionID, Content: content})
		}
		if thinking != "" {
			s.emit(runStreamEvent{Type: "thinking", SessionID: s.sessionID, Content: thinking})
		}
	}
}

// writeThinking renders a reasoning delta on stderr for the human formats.
// The "[thinking] " prefix opens once per contiguous block.
func (s *runSink) writeThinking(delta string) {
	if s.format == runOutputStreamJSON {
		return
	}
	if !s.thinkingOpen {
		_, _ = fmt.Fprint(s.errOut, "[thinking] ")
		s.thinkingOpen = true
	}
	_, _ = fmt.Fprint(s.errOut, delta)
}

// breakThinking closes an open thinking block so the next stderr line starts
// on its own line.
func (s *runSink) breakThinking() {
	if s.thinkingOpen {
		_, _ = fmt.Fprintln(s.errOut)
		s.thinkingOpen = false
	}
}

// OnLog reports one activity line (tool call/response, errors). Error lines
// are mirrored into the result's error field, which drives exit code 1.
func (s *runSink) OnLog(_, line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.HasPrefix(line, runErrorPrefix) {
		s.errorLine = strings.TrimSpace(strings.TrimPrefix(line, runErrorPrefix))
	}
	if s.format == runOutputStreamJSON {
		s.emit(runStreamEvent{Type: "log", SessionID: s.sessionID, Line: line})
		return
	}
	s.breakThinking()
	_, _ = fmt.Fprintln(s.errOut, line)
}

// OnUsage aggregates token usage and cost across the turn's model calls.
// The driver reports each response separately (per-call totals, not a running
// total), so summing is what makes the final result the turn's spend; the
// budget fill is a percentage and only the latest value is meaningful.
func (s *runSink) OnUsage(_ string, tokens, cached, _ int, costUSD float64, budgetPct int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.usage.Tokens += tokens
	s.usage.Cached += cached
	s.usage.BudgetPct = budgetPct
	s.costUSD += costUSD
	if s.format == runOutputStreamJSON {
		s.emit(runStreamEvent{
			Type: "usage", SessionID: s.sessionID, Tokens: tokens, Cached: cached,
			CostUSD: costUSD, BudgetPct: budgetPct,
		})
	}
}

// OnDone signals turn completion; stream-json closes with a done event
// before the caller writes the final result line.
func (s *runSink) OnDone(_ string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.format == runOutputStreamJSON {
		s.emit(runStreamEvent{Type: "done", SessionID: s.sessionID})
	}
}

// OnGraphEvent records tool calls and the root run's terminal status for the
// result object, and forwards tool events to stream-json. Other agent
// lifecycle and transfer events are not part of the CLI output contract and
// are dropped.
func (s *runSink) OnGraphEvent(_ string, ev interfaces.GraphEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch ev.Type {
	case interfaces.GraphToolStart:
		s.openCalls[ev.CallID] = len(s.tools)
		s.tools = append(s.tools, runToolCall{Name: ev.Tool, Args: ev.Args})
		if s.format == runOutputStreamJSON {
			s.emit(runStreamEvent{
				Type: "tool_call", SessionID: s.sessionID, Tool: ev.Tool, CallID: ev.CallID, Args: ev.Args,
			})
		}
	case interfaces.GraphToolEnd:
		idx, ok := s.openCalls[ev.CallID]
		if !ok {
			s.tools = append(s.tools, runToolCall{Name: ev.Tool})
			idx = len(s.tools) - 1
		} else {
			delete(s.openCalls, ev.CallID)
		}
		s.tools[idx].Name = ev.Tool
		s.tools[idx].OK = ev.OK
		s.tools[idx].Error = ev.Error
		s.tools[idx].DurationMs = ev.DurationMs
		if s.format == runOutputStreamJSON {
			ok := ev.OK
			s.emit(runStreamEvent{
				Type: "tool_result", SessionID: s.sessionID, Tool: ev.Tool, CallID: ev.CallID,
				OK: &ok, Error: ev.Error, DurationMs: ev.DurationMs,
			})
		}
	case interfaces.GraphAgentEnd:
		// The root run's terminal event carries failures that never surface
		// as an "Error: " log line - a FinOps budget block logs
		// "budget block: ..." and ends the root as failed. Only root nodes
		// (no parent) count: a delegated child agent failing or a failed
		// tool call must not fail the whole prompt.
		if ev.ParentID == "" && ev.Status == interfaces.GraphStatusFailed && ev.Error != "" && s.errorLine == "" {
			s.errorLine = ev.Error
		}
	}
}

// finish closes the run and returns the stable result object. ctx is the run
// context: its error distinguishes timeout/cancel from an agent error.
func (s *runSink) finish(ctx context.Context) runResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.breakThinking()
	tools := s.tools
	if tools == nil {
		tools = []runToolCall{}
	}
	res := runResult{
		SessionID: s.sessionID,
		Reply:     s.answer.String(),
		Usage:     s.usage,
		CostUSD:   s.costUSD,
		ToolCalls: tools,
		Error:     s.errorLine,
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		res.StopReason = runStopTimeout
	case ctx.Err() != nil:
		res.StopReason = runStopCancelled
	case res.Error != "":
		res.StopReason = runStopError
	default:
		res.StopReason = runStopCompleted
	}
	if res.Error == "" && ctx.Err() != nil {
		res.Error = ctx.Err().Error()
	}
	return res
}

// emitRunOutput writes the final result for the chosen format. text already
// streamed the answer, so it only terminates the line and prints the session
// hint on stderr; the machine formats print the stable object on stdout.
func emitRunOutput(format string, out, errOut io.Writer, res runResult) error {
	switch format {
	case runOutputJSON:
		b, err := json.Marshal(res)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, string(b))
		return err
	case runOutputStreamJSON:
		return writeStreamEvent(out, runStreamEvent{Type: "result", SessionID: res.SessionID, Result: &res})
	default:
		if res.Reply != "" && !strings.HasSuffix(res.Reply, "\n") {
			if _, err := fmt.Fprintln(out); err != nil {
				return err
			}
		}
		_, _ = fmt.Fprintf(errOut, "hakase run: session %s (%s)\n", res.SessionID, res.StopReason)
		return nil
	}
}
