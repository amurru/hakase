// Package agentrun drives a single agent turn against the ADK runner,
// transport-neutral: it persists the reply, handles project-bound sessions
// and sandbox pinning, repairs malformed tool calls, and reports progress
// through an EventSink. Consumers are the web chat handler (sink = SSE
// bridge) and the communication channels (sink = chat status updates);
// both previously (or would otherwise have to) carry their own copy of this
// loop, as the TUI and cron runner still do.
package agentrun

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	hakaseagent "amurru/hakase/internal/agent"
	"amurru/hakase/internal/finops"
	"amurru/hakase/internal/interfaces"
	"amurru/hakase/internal/project"
	"amurru/hakase/internal/registry"
	"amurru/hakase/internal/sandbox"
	hakasesession "amurru/hakase/internal/session"
	"amurru/hakase/internal/tracing"

	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

// EventSink receives progress from a turn. It mirrors the sse.EventBridge
// senders the web handler used, so transports map it onto their own output
// (SSE frames, chat status messages, ...).
type EventSink interface {
	// OnStream reports a text delta: content for the answer, thinking for
	// reasoning deltas (either may be empty).
	OnStream(sessionID, content, thinking string)
	// OnLog reports one activity line (tool call/response, errors).
	OnLog(sessionID, line string)
	// OnUsage reports a token usage update: tokens is the latest model call's
	// total, cached the prompt-cache read for the turn (PC-007), costUSD the
	// turn cost so far and budgetPct the FinOps budget fill percent.
	// percent is a legacy slot kept for wire compatibility (always 0): it
	// never carried context-window fill. Context fill is derived downstream
	// from tokens and the model's context window, which the web SSE usage
	// event carries as context_window.
	OnUsage(sessionID string, tokens, cached, percent int, costUSD float64, budgetPct int)
	// OnDone signals the turn has completed (success, error, or panic).
	OnDone(sessionID string)
	// OnGraphEvent reports one structured execution-canvas event (agent
	// lifecycle, tool call with args/result, transfer). Transports without a
	// canvas render nothing for it, but must still accept it.
	OnGraphEvent(sessionID string, ev interfaces.GraphEvent)
}

// Driver runs agent turns against the ADK runner and persists results to the
// session store. Safe for concurrent use; per-transport concurrency limits
// are the caller's concern (the web handler keeps its per-session semaphore).
type Driver struct {
	Runner   *runner.Runner
	Sessions *hakasesession.SessionService
	// Transport labels the surface runs come in on ("web", "telegram") for
	// the tracing run span; empty omits the attribute.
	Transport string
	// MaxLLMCalls bounds the model calls one turn may make (ADK RunConfig
	// MaxLLMCalls): a runaway tool-call loop ends with an error instead of
	// spending without limit. 0 keeps the ADK default (500), -1 disables.
	MaxLLMCalls int
}

// New creates a Driver.
func New(r *runner.Runner, s *hakasesession.SessionService) *Driver {
	return &Driver{Runner: r, Sessions: s}
}

// NewForTransport creates a Driver whose run spans carry the transport label.
func NewForTransport(r *runner.Runner, s *hakasesession.SessionService, transport string) *Driver {
	return &Driver{Runner: r, Sessions: s, Transport: transport}
}

// ActiveProjectRuns tracks in-flight agent runs per registered project id so
// the registry endpoints refuse to sync/delete a checkout an agent is
// actively working in (project-ui.md). Counts, not booleans: several sessions
// may run against the same project concurrently. Follows the package-global
// precedent of registry.Current.
var ActiveProjectRuns = newProjectRunTracker()

// projectRunTracker counts active agent runs per project id.
type projectRunTracker struct {
	mu    sync.Mutex
	count map[string]int
}

func newProjectRunTracker() *projectRunTracker {
	return &projectRunTracker{count: map[string]int{}}
}

func (t *projectRunTracker) Begin(projectID string) {
	if projectID == "" {
		return
	}
	t.mu.Lock()
	t.count[projectID]++
	t.mu.Unlock()
}

func (t *projectRunTracker) End(projectID string) {
	if projectID == "" {
		return
	}
	t.mu.Lock()
	if n := t.count[projectID]; n <= 1 {
		delete(t.count, projectID)
	} else {
		t.count[projectID] = n - 1
	}
	t.mu.Unlock()
}

// CountOn returns how many agent runs are active on projectID.
func (t *projectRunTracker) CountOn(projectID string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.count[projectID]
}

// ProjectRoot resolves the checkout dir for a session bound to a
// registered project, or "" when the session is unbound, the binding is
// unusable, or no registry is loaded. Used by surfaces that need the
// per-session project scope outside a run (e.g. the web hooks API); runs
// themselves resolve this inline in RunTurn.
func (d *Driver) ProjectRoot(sessionID string) string {
	if d == nil {
		return ""
	}
	p := d.boundProject(sessionID)
	if p == nil || registry.Current == nil {
		return ""
	}
	return registry.Current.Store().CheckoutDir(*p)
}

// boundProject resolves the registered project a chat session is bound to
// (session.project_id, project-registry DP-7). Returns nil when the session is
// unbound or the binding is unusable (entry missing, or not in status ready),
// so a run always proceeds - just without a project anchor.
func (d *Driver) boundProject(sessionID string) *registry.Project {
	if d.Sessions == nil || registry.Current == nil {
		return nil
	}
	sess, err := d.Sessions.Store().Load(sessionID)
	if err != nil || strings.TrimSpace(sess.ProjectID) == "" {
		return nil
	}
	p, err := registry.Current.Store().Get(sess.ProjectID)
	if err != nil {
		log.Printf("agentrun: session %s bound to unknown project %s: %v", sessionID, sess.ProjectID, err)
		return nil
	}
	if p.Status != registry.StatusReady {
		log.Printf("agentrun: session %s bound to project %s in status %s; skipping project anchor", sessionID, p.Name, p.Status)
		return nil
	}
	return &p
}

// WithBoundSandbox pins the effective sandbox of a project-bound run to the
// checkout (sandbox.PinnedTo -> sandbox.WithConfig), closing DP-7: while the
// host sandbox is active, the session's workspace/read roots are the project
// checkout. When the host sandbox is off nothing changes - confinement
// disabled stays disabled and the checkout is simply the git project root.
func WithBoundSandbox(ctx context.Context, checkout string) context.Context {
	base := sandbox.CurrentSandbox
	if base == nil || base.Mode == sandbox.SandboxModeOff {
		return ctx
	}
	return sandbox.WithConfig(ctx, sandbox.PinnedTo(base, checkout))
}

// projectWorkspaceSnapshot renders a fresh GIT WORKSPACE snapshot for a bound
// project checkout. Mirrors agent.SetupRunner's boot-time snapshot (status +
// latest commits) but reflects the session's project at run start. ctx carries
// the bound project root/sandbox so the snapshot resolves under confinement.
func projectWorkspaceSnapshot(ctx context.Context, checkout string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return sandbox.BuildGitWorkspaceBlock(runCtx, checkout, nil)
}

// RunTurn runs one agent turn for sessionID with the given user content,
// streaming progress to sink and persisting the final answer. It never
// panics past its own frame: a panic in the runner is recovered, persisted
// (partial output), and reported as done. ctx should be detached from any
// request lifecycle by the caller - cancelling it cancels the run.
func (d *Driver) RunTurn(ctx context.Context, sessionID string, content *genai.Content, sink EventSink) {
	var contentBuf, thinkBuf strings.Builder
	var lastUsage *finops.UsageRecord

	// boundProject is resolved below (after the defer is installed), so keep
	// the resolved id here: the defer releases the active-run slot exactly
	// once, whether the run ends normally, on error, or on a panic.
	var runProjectID string
	// Tracing run span is started below and captured here so the panic-path
	// defer (registered first, runs last) can still close it. End is
	// nil-safe.
	var runSpan *tracing.Run

	defer func() {
		if runProjectID != "" {
			ActiveProjectRuns.End(runProjectID)
		}
		if r := recover(); r != nil {
			log.Printf("agentrun: panic in agent run for session %s: %v", sessionID, r)
			d.persistAgentResponse(sessionID, contentBuf.String(), thinkBuf.String(), lastUsage, nil)
			runSpan.End(tracing.StatusFailed, fmt.Sprintf("panic in agent run: %v", r))
			sink.OnDone(sessionID)
		}
	}()

	// The run span is the trace root for everything this turn does (ADK's
	// invoke_agent / generate_content / execute_tool spans derive from the
	// ctx it returns). Started before project binding so the binding and
	// snapshot work is inside the trace too.
	taskID := hakasesession.GenerateTaskID()
	bind := d.boundProject(sessionID)
	runCtx, runSpan := tracing.RunSpan(ctx, tracing.RunParams{
		Transport: d.Transport,
		SessionID: sessionID,
		TaskID:    taskID,
		Project:   projectLabel(bind),
	})
	msg := content

	// Project-bound sessions (project-registry DP-7): anchor the run to the
	// registered project's checkout so git tools default there (resolveRepoDir
	// consults project.RootFrom), pin the effective sandbox to the checkout
	// when the host sandbox is active (per-run workspace roots), and render
	// a fresh per-turn GIT WORKSPACE snapshot for the history builder's
	// frozen turn block (prompt-cache PC-005). The snapshot rides the run
	// context — the persisted user message stays the bare prompt, so the
	// store render dedups exactly and the prompt appears once. Delegated
	// runs inherit the ctx root and sandbox override (delegate.go reuses
	// the agent.Context as the sub-run ctx).
	if bind != nil {
		// Register the active run against the bound project before the first
		// agent step so the registry refuses to sync/delete under it.
		runProjectID = bind.ID
		ActiveProjectRuns.Begin(bind.ID)
		checkout := registry.Current.Store().CheckoutDir(*bind)
		runCtx = project.WithRoot(runCtx, checkout)
		runCtx = WithBoundSandbox(runCtx, checkout)
		if snap, serr := projectWorkspaceSnapshot(runCtx, checkout); serr == nil && strings.TrimSpace(snap) != "" {
			header := fmt.Sprintf("\n### GIT WORKSPACE — session bound to registered project %q\n(checkout: %s)\n%s", bind.Name, checkout, snap)
			runCtx = project.WithSnapshot(runCtx, header)
		}
	}

	// The task id (generated with the run span above) doubles as the ADK
	// session id, so register the hakase session under it: gate prompts
	// raised inside tool execution resolve their session through it (gate
	// prompt routing).
	interfaces.RegisterTaskSession(taskID, sessionID)
	defer interfaces.UnregisterTask(taskID)

	// Execution-canvas tracking: the run is the root agent node; tool calls
	// hang off the currently active agent node (the root, or the agent a
	// transfer_to_agent switched to). Durations pair a tool_end with the
	// matching open call; providers that omit call ids are matched by name in
	// reverse order of opening (tool calls resolve before their responses).
	graph := newGraphTracker(sessionID, sink, taskID)
	graph.agentStart(firstTextPart(content))

	// FinOps pre-turn budget gate (FO-003): warn toasts and continues,
	// block stops the run before any model spend with a legible denial on
	// the audit trail. Mid-turn overrun is reported, never killed.
	if budget := finops.CheckBudget(sessionID); budget.Enabled && len(budget.Breached) > 0 {
		if budget.Block {
			denial := budget.Denial()
			for _, scope := range budget.Breached {
				hakaseagent.AuditBudgetBlock(scope, denial, sessionID)
			}
			sink.OnLog(sessionID, denial)
			graph.runStatus = interfaces.GraphStatusFailed
			graph.runError = denial
			graph.agentEnd("", denial)
			runSpan.End(graph.runStatus, denial)
			sink.OnDone(sessionID)
			return
		}
		if budget.Warn != "" {
			sink.OnLog(sessionID, budget.Warn)
		}
	}
	defer func() {
		// Panic path: the normal agent_end below never ran.
		if !graph.ended {
			graph.runStatus = interfaces.GraphStatusFailed
			graph.agentEnd(contentBuf.String(), "panic in agent run")
		}
	}()

	// llmBudget is the remaining model-call budget of the logical turn. ADK's
	// MaxLLMCalls is per invocation, and a repair re-enters the runner: reusing
	// the full limit would let repair rounds spend a multiple of it. Only an
	// explicit positive limit is tracked; 0 keeps the ADK default and -1
	// disables the limit.
	llmBudget := d.MaxLLMCalls
outer:
	for attempt := 0; ; attempt++ {
		var parseErr error
		// Per-pass markers for the pseudo-XML repair below: only this pass's
		// model text is scanned (the buffer accumulates across passes), and
		// only when the pass dispatched no native function call.
		passMark := contentBuf.Len()
		sawFunctionCall := false
		passCalls := 0
		for ev, err := range d.Runner.Run(runCtx, hakaseagent.ResumeUserID, taskID, msg, adkagent.RunConfig{MaxLLMCalls: llmBudget}) {
			if err != nil {
				// Malformed tool-call JSON: re-enter the runner with a
				// corrective user message instead of aborting the run. This
				// mirrors internal/tui/ui.go:runAgentTask and
				// internal/agent/delegate.go so every transport survives the
				// same provider hiccup. The budget check happens after the
				// pass (it needs this pass's call count).
				if hakaseagent.IsToolCallJSONErr(err) {
					parseErr = err
					break
				}
				log.Printf("agentrun: agent error for session %s: %v", sessionID, err)
				sink.OnLog(sessionID, fmt.Sprintf("Error: %v", err))
				graph.runStatus = interfaces.GraphStatusFailed
				graph.runError = err.Error()
				break outer
			}
			if ev == nil {
				continue
			}
			if isModelCallEvent(ev) {
				passCalls++
			}
			graph.observeEvent(ev)
			// Send usage update. The full record is kept (FO-001): cached,
			// thoughts, and tool-use counts survive instead of collapsing
			// to one int. Per-tool deltas snapshot in observeUsage.
			if ev.UsageMetadata != nil {
				rec := finops.FromGenai(ev.UsageMetadata)
				rec.Reason = finops.ReasonMain
				if rec.Model == "" && finops.ModelNameFunc != nil {
					rec.Model = finops.ModelNameFunc()
				}
				lastUsage = &rec
				graph.observeUsage(rec)
				emitUsage(sink, sessionID, rec)
			}
			if ev.Content != nil {
				for _, part := range ev.Content.Parts {
					if part.Text != "" {
						if part.Thought {
							thinkBuf.WriteString(part.Text)
							sink.OnStream(sessionID, "", part.Text)
						} else {
							contentBuf.WriteString(part.Text)
							sink.OnStream(sessionID, part.Text, "")
						}
					}
					if part.FunctionCall != nil {
						sawFunctionCall = true
						sink.OnLog(sessionID,
							fmt.Sprintf("Call: %s(%v)", part.FunctionCall.Name, part.FunctionCall.Args),
						)
						graph.toolStart(part.FunctionCall.ID, part.FunctionCall.Name, part.FunctionCall.Args)
					}
					if part.FunctionResponse != nil {
						sink.OnLog(sessionID,
							fmt.Sprintf("Response: %s", part.FunctionResponse.Name),
						)
						graph.toolEnd(part.FunctionResponse.ID, part.FunctionResponse.Name, part.FunctionResponse.Response)
					}
				}
			}
		}
		if parseErr != nil {
			// The malformed call produced no event: charge it too.
			passCalls++
		}
		if llmBudget > 0 {
			llmBudget -= passCalls
			if llmBudget < 0 {
				llmBudget = 0
			}
		}
		if parseErr != nil {
			// Repairs stay available while the turn budget has calls left;
			// an exhausted budget ends the turn with the parse error instead
			// of re-entering the runner with a fresh full limit.
			if attempt < hakaseagent.MaxToolCallRepairAttempts && (d.MaxLLMCalls <= 0 || llmBudget > 0) {
				log.Printf("agentrun: tool call repair for session %s (attempt %d): %v", sessionID, attempt+1, parseErr)
				msg = hakaseagent.ToolCallRepairMessage(parseErr, attempt)
				continue
			}
			log.Printf("agentrun: tool call repair budget exhausted for session %s: %v", sessionID, parseErr)
			sink.OnLog(sessionID, fmt.Sprintf("Error: %v", parseErr))
			graph.runStatus = interfaces.GraphStatusFailed
			graph.runError = parseErr.Error()
			break outer
		}
		// Pseudo-XML tool call: the model wrote a <tool_call> block instead
		// of dispatching a native function call, so nothing executed and the
		// raw markup is the visible answer. Re-enter with a corrective
		// message under the same attempt and turn budget as the JSON repair.
		if !sawFunctionCall && attempt < hakaseagent.MaxToolCallRepairAttempts &&
			(d.MaxLLMCalls <= 0 || llmBudget > 0) &&
			hakaseagent.ContainsPseudoToolCall(contentBuf.String()[passMark:]) {
			log.Printf("agentrun: pseudo tool call repair for session %s (attempt %d)", sessionID, attempt+1)
			msg = hakaseagent.PseudoToolCallRepairMessage(attempt)
			continue
		}
		break
	}
	if lastUsage != nil {
		// Per-turn cache telemetry (PC-007): "cache read X/Y (Z%)" on the
		// server log, then the once-per-session implicit-cache guard.
		if line, ok := finops.CacheReadLine(*lastUsage); ok {
			log.Printf("%s", line)
		}
		if ok, msg := finops.CacheWarn(sessionID, *lastUsage, cacheWarnRatio(), finops.EndpointKind()); ok {
			sink.OnLog(sessionID, msg)
		}
	}
	graph.agentEnd(contentBuf.String(), graph.runError)
	runSpan.EndWithUsage(graph.runStatus, graph.runError, turnUsage(lastUsage))
	d.persistAgentResponse(sessionID, contentBuf.String(), thinkBuf.String(), lastUsage, graph.ToolDeltas)
	sink.OnDone(sessionID)
}

// isModelCallEvent reports whether ev is a completed model response, for
// charging model calls against the turn's MaxLLMCalls budget. Streaming
// partials are skipped (the final aggregate carries the call); a provider
// that emits only partials overcounts, which errs on the safe side.
func isModelCallEvent(ev *session.Event) bool {
	return ev != nil && ev.Content != nil && ev.Content.Role == string(genai.RoleModel) && !ev.Partial
}

// turnUsage converts the turn's usage record to span attributes, pricing
// against the active table (0 + estimated when unknown or disabled).
func turnUsage(lastUsage *finops.UsageRecord) tracing.Usage {
	if lastUsage == nil {
		return tracing.Usage{}
	}
	cost, unknown := finops.CostOf(*lastUsage)
	return tracing.Usage{
		Input:     lastUsage.Prompt + lastUsage.ToolUse,
		Output:    lastUsage.Candidates + lastUsage.Thoughts,
		Cached:    lastUsage.Cached,
		CostUSD:   cost,
		Estimated: unknown,
	}
}

// cacheWarnRatio returns the active prompt-cache guard threshold (0 = off).
func cacheWarnRatio() float64 {
	if s := finops.Active(); s != nil {
		return s.Budgets.CacheWarnRatio
	}
	return 0
}

// emitUsage forwards one usage record to the transport sink: tokens and the
// prompt-cache read (PC-007) alongside cost and budget fill. percent stays 0
// by contract - budget fill rides budgetPct and context fill is computed by
// consumers from tokens and the model's context window (the web SSE usage
// event adds context_window from the HistoryBuilder's model info).
func emitUsage(sink EventSink, sessionID string, rec finops.UsageRecord) {
	cost, _ := finops.CostOf(rec)
	sink.OnUsage(sessionID, int(rec.TotalTokens()), int(rec.Cached), 0, cost, finops.BudgetPct())
}

// projectLabel renders the bound project's name for the tracing run span;
// empty when the session is unbound.
func projectLabel(p *registry.Project) string {
	if p == nil {
		return ""
	}
	return p.Name
}

// persistAgentResponse saves the agent's answer to the session store so a UI
// can render it after a reload. The message is appended to the session
// identified by sessionID directly (not the active session) so concurrent
// runs in different sessions cannot misroute replies. A run that produced no
// text (e.g. it only made tool calls and then errored) writes nothing.
func (d *Driver) persistAgentResponse(sessionID, content, thinking string, usage *finops.UsageRecord, tools []finops.ToolDelta) {
	// Ledger recording is independent of persistence: a tool-only run with
	// no text still burned tokens.
	if usage != nil {
		finops.Record(sessionID, *usage, tools)
	}
	if d.Sessions == nil || strings.TrimSpace(content) == "" && strings.TrimSpace(thinking) == "" {
		return
	}
	tokens := 0
	if usage != nil {
		tokens = int(usage.TotalTokens())
	}
	store := d.Sessions.Store()
	sess, err := store.Load(sessionID)
	if err != nil {
		log.Printf("agentrun: warning: failed to load session %s for persistence: %v", sessionID, err)
		return
	}
	// The load above is resume-only (it never overwrites live registry
	// folds, C1); sync the live label into the session before appending
	// so turn-end persistence cannot write a stale label back to disk.
	hakasesession.DefaultRegistry.Sync(sess)
	sess.AddMessageWithMetaAndAttachments("agent", content, thinking, tokens, hakasesession.MessageKindText, nil)
	if err := store.Save(sess); err != nil {
		log.Printf("agentrun: warning: failed to persist agent reply for session %s: %v", sessionID, err)
	}
}

// rootAgentLabel is the canvas node label for the run's root agent (the
// orchestrator built in internal/agent).
const rootAgentLabel = "orchestrator"

// openToolCall tracks one in-flight tool call for canvas duration pairing.
type openToolCall struct {
	name  string
	start time.Time
}

// graphTracker turns the ADK event stream of one run into structured canvas
// events on the run's EventSink. It owns the root agent node and the tool
// calls attributed to the currently active agent node (the root, or the agent
// a transfer_to_agent switched to); delegated sub-agents report through
// internal/agent's delegation path instead.
//
// All methods are called from the single RunTurn event loop goroutine.
type graphTracker struct {
	sessionID string
	sink      EventSink
	rootID    string
	started   time.Time

	activeNode string
	rootAuthor string // first non-empty event author; transfer-back detection

	transferSeq int // unique node ids for repeated transfers to the same target

	open      map[string]openToolCall // callID -> open call
	openOrder []string                // open call ids in opening order
	callSeq   int                     // synthesized call ids for providers that omit them

	// FO-001 capture: latest full usage record plus per-tool snapshots.
	// openUsage holds the usage at each open call's start; ToolDeltas
	// accumulates the growth per completed call for the Phase 2 ledger.
	last       finops.UsageRecord
	openUsage  map[string]finops.UsageRecord
	ToolDeltas []finops.ToolDelta

	runStatus string
	runError  string
	ended     bool // root agent_end emitted (panic-path guard)
}

func newGraphTracker(sessionID string, sink EventSink, rootID string) *graphTracker {
	return &graphTracker{
		sessionID:  sessionID,
		sink:       sink,
		rootID:     rootID,
		started:    time.Now(),
		activeNode: rootID,
		open:       map[string]openToolCall{},
		openUsage:  map[string]finops.UsageRecord{},
		runStatus:  interfaces.GraphStatusCompleted,
	}
}

func (g *graphTracker) emit(ev interfaces.GraphEvent) {
	g.sink.OnGraphEvent(g.sessionID, ev)
}

// agentStart announces the root node (called once per run, after the task id
// exists).
func (g *graphTracker) agentStart(goal string) {
	g.emit(interfaces.GraphEvent{
		Type:   interfaces.GraphAgentStart,
		NodeID: g.rootID,
		Agent:  rootAgentLabel,
		Goal:   interfaces.TruncateUTF8(goal, interfaces.GraphLabelCap),
	})
}

// observeEvent consumes the per-event metadata the text loop ignores:
// transfer actions (switch the active node, announce the new agent node) and
// author changes (transfer-back returns attribution to the root node).
func (g *graphTracker) observeEvent(ev *session.Event) {
	if ev == nil {
		return
	}
	if ev.Author != "" {
		if g.rootAuthor == "" {
			g.rootAuthor = ev.Author
		}
		if g.activeNode != g.rootID && ev.Author == g.rootAuthor {
			// The delegated agent handed control back to the root; close its
			// node best-effort (ADK exposes no explicit transfer-back event).
			g.endNode(g.activeNode, interfaces.GraphStatusCompleted, "", "")
			g.activeNode = g.rootID
		}
	}
	if target := ev.Actions.TransferToAgent; target != "" {
		// Unique per transfer instance: two hand-offs to the same target are
		// distinct nodes, not a reuse of the first one.
		g.transferSeq++
		nodeID := fmt.Sprintf("transfer:%s:%d", target, g.transferSeq)
		g.emit(interfaces.GraphEvent{Type: interfaces.GraphTransfer, NodeID: g.activeNode, Target: target})
		g.emit(interfaces.GraphEvent{
			Type:     interfaces.GraphAgentStart,
			NodeID:   nodeID,
			ParentID: g.activeNode,
			Agent:    target,
		})
		g.activeNode = nodeID
	}
}

// observeUsage records the latest full usage record for per-tool delta
// attribution (FO-001). Called once per event carrying usage metadata.
func (g *graphTracker) observeUsage(rec finops.UsageRecord) {
	g.last = rec
}

// toolStart records and announces a tool call. Empty provider call ids are
// synthesized.
func (g *graphTracker) toolStart(id, name string, args map[string]any) {
	if id == "" {
		g.callSeq++
		id = fmt.Sprintf("c%d", g.callSeq)
	}
	g.open[id] = openToolCall{name: name, start: time.Now()}
	g.openOrder = append(g.openOrder, id)
	g.openUsage[id] = g.last
	g.emit(interfaces.GraphEvent{
		Type:   interfaces.GraphToolStart,
		NodeID: g.activeNode,
		CallID: id,
		Tool:   name,
		Args:   interfaces.GraphArgs(args),
	})
}

// toolEnd pairs a tool response with its open call (by id, else by tool name
// in reverse opening order) and announces completion with the measured
// duration and serialized response.
func (g *graphTracker) toolEnd(id, name string, resp map[string]any) {
	if id == "" {
		for i := len(g.openOrder) - 1; i >= 0; i-- {
			if oc, ok := g.open[g.openOrder[i]]; ok && oc.name == name {
				id = g.openOrder[i]
				break
			}
		}
	}
	var durationMs int64
	if oc, ok := g.open[id]; ok {
		durationMs = time.Since(oc.start).Milliseconds()
		delete(g.open, id)
		for i, cid := range g.openOrder {
			if cid == id {
				g.openOrder = append(g.openOrder[:i], g.openOrder[i+1:]...)
				break
			}
		}
	} else if id == "" {
		g.callSeq++
		id = fmt.Sprintf("c%d", g.callSeq)
	}
	// Per-tool usage delta: growth between the call's start snapshot and
	// the latest observed record. Missing snapshots degrade to zero.
	if start, ok := g.openUsage[id]; ok {
		g.ToolDeltas = append(g.ToolDeltas, finops.ToolDelta{
			Tool:       name,
			CallID:     id,
			Usage:      g.last.Sub(start),
			DurationMs: durationMs,
		})
		delete(g.openUsage, id)
	}
	ok := true
	errMsg := ""
	if msg, failed := interfaces.ToolError(resp); failed {
		ok = false
		errMsg = msg
	}
	g.emit(interfaces.GraphEvent{
		Type:       interfaces.GraphToolEnd,
		NodeID:     g.activeNode,
		CallID:     id,
		Tool:       name,
		Result:     interfaces.TruncateUTF8(marshalGraphResult(resp), interfaces.GraphResultCap),
		OK:         ok,
		Error:      interfaces.TruncateUTF8(errMsg, interfaces.GraphLabelCap),
		DurationMs: durationMs,
	})
}

// agentEnd announces the root node's terminal state (armed the panic-path
// guard). Status/error come from the run outcome tracked on the tracker.
func (g *graphTracker) agentEnd(summary, errMsg string) {
	if g.ended {
		return
	}
	g.ended = true
	g.emit(interfaces.GraphEvent{
		Type:       interfaces.GraphAgentEnd,
		NodeID:     g.rootID,
		Agent:      rootAgentLabel,
		Status:     g.runStatus,
		Summary:    interfaces.TruncateUTF8(summary, interfaces.GraphLabelCap),
		Error:      interfaces.TruncateUTF8(errMsg, interfaces.GraphLabelCap),
		DurationMs: time.Since(g.started).Milliseconds(),
	})
}

// endNode announces a non-root agent node's terminal state (best-effort
// close of a transfer target when control returns to the root).
func (g *graphTracker) endNode(nodeID, status, summary, errMsg string) {
	g.emit(interfaces.GraphEvent{
		Type:    interfaces.GraphAgentEnd,
		NodeID:  nodeID,
		Agent:   rootAgentLabel,
		Status:  status,
		Summary: interfaces.TruncateUTF8(summary, interfaces.GraphLabelCap),
		Error:   interfaces.TruncateUTF8(errMsg, interfaces.GraphLabelCap),
	})
}

// marshalGraphResult serializes a tool response for a canvas payload; nil
// responses serialize to an empty string (omitted on the wire).
func marshalGraphResult(resp map[string]any) string {
	if resp == nil {
		return ""
	}
	b, err := json.Marshal(resp)
	if err != nil {
		return fmt.Sprintf("%v", resp)
	}
	return string(b)
}

// firstTextPart returns the first text part of a content, for the canvas
// root node's goal preview.
func firstTextPart(content *genai.Content) string {
	if content == nil {
		return ""
	}
	for _, p := range content.Parts {
		if p.Text != "" {
			return p.Text
		}
	}
	return ""
}
