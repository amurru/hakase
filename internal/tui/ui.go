package tui

import (
	hakaseagent "amurru/hakase/internal/agent"
	hctx "amurru/hakase/internal/context"
	"amurru/hakase/internal/finops"
	"amurru/hakase/internal/herdr"
	mcp "amurru/hakase/internal/mcp"
	"amurru/hakase/internal/session"
	"amurru/hakase/internal/tracing"
	"amurru/hakase/internal/util"
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/genai"
)

// inputPadV is the vertical padding (rows) added inside the input pane border
// to enlarge the prompt's click target. reservedRows must stay in sync:
// status(1) + chat borders(2) + input(border 2 + 2*inputPadV + 1 line min) + hint(1).
// The textarea uses DynamicHeight (1..inputLines), so reservedRows budgets for
// the minimum; the chat viewport shrinks dynamically when the input grows.
const inputPadV = 1

// inputLines is the maximum number of visible text lines in the multi-line input.
const inputLines = 3

// reservedRows is the screen-row budget consumed by everything except the
// chat / log / task viewports.
const reservedRows = 1 + 2 + (2 + 2*inputPadV + 1) + 1

var (
	inactiveBorder = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("240"))

	activeBorder = lipgloss.NewStyle().
			Border(lipgloss.DoubleBorder()).
			BorderForeground(lipgloss.Color("63"))

	// Input pane uses extra vertical padding so the prompt is a larger, easier
	// click target and visually roomier than the single-line editor alone.
	inputInactive = inactiveBorder.Padding(inputPadV, 0)
	inputActive   = activeBorder.Padding(inputPadV, 0)

	// highlightStyle inverts selected lines in output panes so the
	// selection survives both dark and light terminal themes. A plain
	// gray wash (bg 238) is nearly invisible against the 240 borders
	// and vanishes entirely on light backgrounds.
	highlightStyle = lipgloss.NewStyle().
			Reverse(true).
			Bold(true)

	thinkingStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("244")).
			Italic(true).
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("238")).
			Padding(0, 1)

	// thinkingHiddenStyle is the collapsed one-line placeholder shown
	// when a message carries thinking but showThinking is off, so the
	// reader knows reasoning exists and how to reveal it.
	thinkingHiddenStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("244")).
				Italic(true)

	agentLabelStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("63"))

	sidekickLabelStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("99"))

	hintBarStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("245")).
			Padding(0, 1)

	// startupTaglineStyle renders the tagline under the startup logo banner.
	startupTaglineStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("244")).
				Italic(true)

	statusBarStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("245")).
			Padding(0, 1)

	helpBoxStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("63")).
			Padding(1, 2)

	helpTitleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("63"))

	helpSectionStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("214"))

	helpKeyStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("252")).
			Width(22)

	helpDescStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("245"))

	helpFooterStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("240")).
			Italic(true)

	// Approval modal styles.
	approvalBoxStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(lipgloss.Color("214")).
				Padding(1, 2)

	approvalTitleStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("214"))

	approvalCommandStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("252"))

	approvalHintStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("245")).
				Italic(true)

	riskBadgeHigh = lipgloss.NewStyle().
			Background(lipgloss.Color("124")).
			Foreground(lipgloss.Color("15")).
			Bold(true).
			Padding(0, 1)

	riskBadgeMed = lipgloss.NewStyle().
			Background(lipgloss.Color("178")).
			Foreground(lipgloss.Color("0")).
			Bold(true).
			Padding(0, 1)

	riskBadgeLow = lipgloss.NewStyle().
			Background(lipgloss.Color("28")).
			Foreground(lipgloss.Color("15")).
			Bold(true).
			Padding(0, 1)

	riskBadgeUnknown = lipgloss.NewStyle().
				Background(lipgloss.Color("240")).
				Foreground(lipgloss.Color("15")).
				Bold(true).
				Padding(0, 1)

	// menuBoxStyle is the overlay box used by the slash command and @ file
	// menus (rendered above the input pane).
	menuBoxStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("63")).
			Padding(0, 1)

	// chooserBoxStyle frames the chooser modals (sessions, MCP servers).
	chooserBoxStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("63")).
			Padding(1, 2)

	chooserTitleStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("63"))

	// chipStyle renders attachment chips in the input pane.
	chipStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("214")).
			Bold(true)
)

type focusedPane int

const (
	inputFocus focusedPane = iota
	chatFocus
	logFocus
	taskFocus
)

// Pane layer identifiers used by the lipgloss Compositor for mouse
// hit-testing. Each on-screen pane is rendered as a Layer carrying one of
// these IDs; clicks are resolved via compositor.Hit(x,y).ID() instead of
// hand-computed coordinate thresholds.
const (
	paneStatus = "status"
	paneChat   = "chat"
	paneLog    = "log"
	paneInput  = "input"
	paneTask   = "task"
	paneHint   = "hint"
	paneMenu   = "menu"
)

// paneIDToFocus maps a hit-tested pane layer ID to its focus value.
// ok is false for the status/hint bars and for clicks outside any pane.
func paneIDToFocus(id string) (focusedPane, bool) {
	switch id {
	case paneChat:
		return chatFocus, true
	case paneLog:
		return logFocus, true
	case paneTask:
		return taskFocus, true
	case paneInput:
		return inputFocus, true
	}
	return 0, false
}

// mousePane resolves the layer ID of the pane under the given screen
// coordinate using the compositor from the last View() render. Returns ""
// when no pane is hit (or before the first render).
func (m *AppModel) mousePane(x, y int) string {
	if m.compositor == nil {
		return ""
	}
	hit := m.compositor.Hit(x, y)
	if hit.Empty() {
		return ""
	}
	return hit.ID()
}

type agentTextMsg string
type agentLogMsg string
type agentDoneMsg struct{}

// escInterruptWindow is how long a single Esc press stays "armed" before a
// second press is required to interrupt the running agent. Guards against
// accidental cancellation by a stray Esc.
const escInterruptWindow = 2 * time.Second

// escArmTimeoutMsg fires when the double-Esc window expires with no second
// press, disarming the pending interrupt so a later Esc starts fresh. at
// carries the arm timestamp so a stale tick from a previous arm cannot clear
// a newer one (e.g. after an interrupt + re-arm within the old window).
type escArmTimeoutMsg struct{ at time.Time }

// approvalPromptMsg carries an approval request from a tool handler to the TUI.
// The Resp channel is written to by the Update handler when the user answers.
type approvalPromptMsg struct {
	Req  hakaseagent.ApprovalRequest
	Resp chan bool
}

// approvalResultMsg is a noop message sent after the approval channel is
// resolved so the TUI loop can re-render without the modal.
type approvalResultMsg struct{}

type agentStreamMsg struct {
	Content  string
	Thinking string
}

// ModelInfoMsg carries the provider-reported model capabilities once the
// async model-info fetch completes.
type ModelInfoMsg struct {
	Info *hakaseagent.ModelInfo
}

// UsageUpdateMsg carries the token usage of the most recent completed turn.
type UsageUpdateMsg struct {
	Usage *finops.UsageRecord
}

// StatusLogMsg represents a background status message sent to the side pane
type StatusLogMsg struct {
	Text string
}

// TaskUpdateMsg represents a task board update
type TaskUpdateMsg struct {
	Task   hakaseagent.TaskMeta
	Action string // "created", "updated", "completed", "failed", "claimed"
}

// DelegationProgressMsg represents a delegation task progress update
// sent from a sub-agent to the orchestrator TUI.
type DelegationProgressMsg struct {
	TaskID  string
	Agent   string
	Status  string // "started", "running", "thinking", "tool_call", "tool_result", "log", "completed", "failed", "timed_out"
	Message string
}

// CronJobMsg represents a cron job lifecycle event from the background
// scheduler. Status values: "scheduled", "started", "completed", "failed",
// "silent", "triggered".
type CronJobMsg struct {
	JobID      string
	Name       string
	Status     string
	Summary    string
	OutputPath string
}

// SidekickMsg represents a sidekick advisory note surfaced from the watchdog.
// Severity values: "info" | "suggestion" | "warning" | "critical".
type SidekickMsg struct {
	Severity string
	Text     string
}

// SidekickAnswerMsg carries the answer to an explicit /sidekick question back
// from the sidekick model into the chat pane.
type SidekickAnswerMsg struct {
	SessionID string
	Question  string
	Answer    string
	Err       error
}

// TaskBoardMsg represents a full task board refresh
type TaskBoardMsg struct {
	Tasks []hakaseagent.TaskMeta
}

type ChatMessage struct {
	Role     string
	Content  string
	Thinking string
}

type AppModel struct {
	chatViewport viewport.Model
	logViewport  viewport.Model
	taskViewport viewport.Model
	input        textarea.Model

	focus          focusedPane
	chatBufferSize int

	chatHistory      []ChatMessage
	chatScrollOffset int
	renderedLines    []string // cached, fully rendered chat lines (styled + wrapped)
	lastMsgStart     int      // index into renderedLines where the last chatHistory message starts

	// streamingThinking is true while the model is actively streaming the
	// current thinking block. A thinking chunk that arrives while this is
	// false starts a NEW thinking block (fresh reasoning episode) and must
	// open a new agent message instead of appending to a previous one.
	streamingThinking bool

	// math renders LaTeX math in the chat output: kitty graphics PNGs when
	// the terminal + toolchain support it, Unicode char-grid otherwise.
	math *MathRenderer
	// mathImages gates the kitty PNG path. False while a message is still
	// streaming (equations are incomplete and per-chunk recompilation would
	// be wasteful); true once a message is complete so display math renders
	// as images.
	mathImages bool

	// runStartHistoryLen is the len(m.chatHistory) when the current agent run
	// started. agentDoneMsg persists every agent message appended from this
	// index onward, since a single run can now produce multiple messages (one
	// per thinking block) and only the last one used to be saved.
	runStartHistoryLen int
	logLines           []string // cached log pane lines
	taskLines          []string // cached task board lines

	// Text selection state for auto-copy on selection end.
	selectionStartLine int
	selectionEndLine   int
	selectionActive    bool
	selectionPane      focusedPane

	r            *runner.Runner
	ctx          context.Context
	program      *tea.Program
	width        int
	height       int
	ready        bool
	IsProcessing bool
	showThinking bool
	showHelp     bool
	// helpViewport scrolls the help overlay content so it stays usable
	// on short terminals instead of clipping past the screen.
	helpViewport viewport.Model
	// helpLoaded tracks whether helpViewport holds fresh content; View
	// builds it lazily so direct showHelp flips (tests) also render.
	helpLoaded bool
	// hideLog, hideTask, and hideSidebar collapse right-column panes
	// (P-07). Per-pane flags compose with the sidebar flag: a pane is
	// visible only when its own flag and the sidebar flag are both off,
	// so hiding log+tasks equals hiding the sidebar, and reshowing the
	// sidebar restores the per-pane states.
	hideLog     bool
	hideTask    bool
	hideSidebar bool
	// showStartupLogo renders the startup logo banner in the chat pane while no
	// conversation has started yet. True only at program boot; cleared on the
	// first user message, /new, or a session switch.
	showStartupLogo bool

	// compositor holds the layer tree from the most recent View() render,
	// used to resolve mouse clicks to a pane by layer ID. Kept on the model
	// so Update can hit-test synchronously instead of routing through the
	// async OnMouse path (which made drag-selection lag the pointer).
	compositor *lipgloss.Compositor

	modelInfo     *hakaseagent.ModelInfo
	modelName     string
	thinkingLevel string
	usage         *finops.UsageRecord

	// Session management
	sessionService      *session.SessionService
	showSessionList     bool
	sessionListIndex    int
	sessionListFilter   string
	sessionListSessions []session.SessionSummary
	sessionListFiltered []session.SessionSummary
	// sessionSearchText caches lowercased message text per session id so the
	// chooser filter can match content without re-reading files on every
	// keystroke. Reset each time the chooser opens.
	sessionSearchText map[string]string

	// MCP server list modal state (/mcp).
	showMCPList     bool
	mcpListIndex    int
	mcpListFiltered []mcp.MCPServerStatus

	// Slash command menu state (visibility is derived from the input value).
	commandMenuIndex int

	// @ file menu state.
	mentionFiles     []string
	mentionFiltered  []string
	mentionMenuIndex int
	// mentionWasOpen tracks the menu across filter recomputes so the
	// workspace walk refreshes on open, not on every keystroke.
	mentionWasOpen bool

	// Attachments (files via @, images via paste) for the message being
	// composed. Cleared on submit and on session switch.
	attachments []attachment

	// Approval modal state.
	pendingApproval *approvalPromptMsg

	// Clarify modal state.
	pendingClarify   *clarifyPromptMsg
	clarifySelection []int          // transient multi-select state; reset on arrival + clear
	clarifyInput     textarea.Model // dedicated free-text answer field

	// Mid-run message queue: prompts typed while the agent is busy. Steered
	// into the running session by the HistoryBuilder callback, drained into
	// fresh runs at agentDoneMsg.
	pendingQueue *util.PendingQueue

	// runCtrl shares the active run's cancel func and interrupt flag across
	// the TUI goroutine (Esc / Ctrl+C) and the runAgentTask goroutine.
	runCtrl *util.RunControl

	// escArmedAt records when the first Esc press happened while the agent
	// was busy. A second press within escInterruptWindow cancels the run;
	// the single-press guard prevents accidental interruption. Zero = not
	// armed.
	escArmedAt time.Time

	// herdrReporter pushes lifecycle state to a Herdr pane when hakase runs
	// inside one. Nil means hakase is not running inside Herdr (no-op).
	herdrReporter herdrReporter
}

// herdrReporter is the subset of the Herdr reporter the TUI uses. It is an
// interface so tests can supply a fake without exec'ing the Herdr CLI.
type herdrReporter interface {
	Report(state, message, sessionID string)
	Release()
}

// SetHerdrReporter installs the Herdr lifecycle reporter. A nil reporter is a
// no-op (hakase is not running inside Herdr).
func (m *AppModel) SetHerdrReporter(r herdrReporter) {
	m.herdrReporter = r
}

// HerdrRelease relinquishes Herdr lifecycle authority on exit. Safe to call
// when no reporter is installed.
func (m *AppModel) HerdrRelease() {
	if m.herdrReporter != nil {
		m.herdrReporter.Release()
	}
}

// reportAgentState pushes the current lifecycle state to Herdr. It is called
// from View() so every state transition that triggers a re-render is reported
// exactly once (the reporter itself suppresses identical consecutive reports).
// It is a no-op when no reporter is installed.
func (m *AppModel) reportAgentState() {
	if m.herdrReporter == nil {
		return
	}
	state := herdr.StateIdle
	message := ""
	switch {
	case m.pendingApproval != nil:
		state = herdr.StateBlocked
		message = m.approvalBlockMessage()
	case m.pendingClarify != nil:
		state = herdr.StateBlocked
		message = m.pendingClarify.Req.Question
	case m.IsProcessing:
		state = herdr.StateWorking
	}
	sessionID := ""
	if m.sessionService != nil {
		sessionID = m.sessionService.ActiveSessionID()
	}
	m.herdrReporter.Report(state, message, sessionID)
}

// approvalBlockMessage builds the human-readable reason shown when Herdr marks
// the agent blocked on an approval prompt.
func (m *AppModel) approvalBlockMessage() string {
	req := m.pendingApproval.Req
	if req.Reason != "" {
		return req.Reason
	}
	if req.Tool != "" {
		return "approval: " + req.Tool
	}
	return "awaiting approval"
}

func newModel(
	ctx context.Context,
	r *runner.Runner,
	sessionSvc *session.SessionService,
	chatBufferSize int,
	showThinking bool,
	modelName string,
	thinkingLevel string,
) AppModel {
	ta := textarea.New()
	ta.Placeholder = "Ask me anything and I will do it..."
	ta.ShowLineNumbers = false
	ta.Prompt = ""
	ta.DynamicHeight = true
	ta.MinHeight = 1
	ta.MaxHeight = inputLines
	ta.Focus()

	// Enter sends the message; shift+enter / ctrl+j inserts a newline.
	ta.KeyMap.InsertNewline.SetKeys("shift+enter", "ctrl+j")

	// Dedicated free-text answer field for the clarify modal. A separate
	// textarea keeps the answer separate from any half-composed message in the
	// main input and lets the modal render the field visibly.
	ci := textarea.New()
	ci.Placeholder = clarifyInputPlaceholder
	ci.ShowLineNumbers = false
	ci.Prompt = ""
	ci.DynamicHeight = true
	ci.MinHeight = 1
	ci.MaxHeight = 2
	ci.KeyMap.InsertNewline.SetKeys("shift+enter", "ctrl+j")

	// Default to 1000 lines if not configured
	if chatBufferSize <= 0 {
		chatBufferSize = 1000
	}

	return AppModel{
		input:           ta,
		r:               r,
		ctx:             ctx,
		chatBufferSize:  chatBufferSize,
		chatHistory:     make([]ChatMessage, 0),
		logLines:        make([]string, 0),
		taskLines:       make([]string, 0),
		showThinking:    showThinking,
		showStartupLogo: true,
		modelName:       modelName,
		thinkingLevel:   thinkingLevel,
		sessionService:  sessionSvc,
		mentionFiltered: make([]string, 0),
		attachments:     make([]attachment, 0),
		pendingQueue:    util.NewPendingQueue(),
		runCtrl:         util.NewRunControl(),
		clarifyInput:    ci,
		math:            newMathRenderer(),
	}
}

func (m *AppModel) Init() tea.Cmd {
	cmds := []tea.Cmd{textarea.Blink}
	// Ask the terminal for its background color through bubbletea's event
	// loop (not a raw /dev/tty write) so the OSC 11 query and its response
	// stay inside the alt screen and never leak to the visible main screen.
	if m.math.kittyOK {
		cmds = append(cmds, func() tea.Msg { return tea.RequestBackgroundColor() })
	}
	return tea.Batch(cmds...)
}

// cycleFocus moves focus by dir (+1 forward, -1 backward) through the panes:
// input -> chat -> log -> task.
func (m *AppModel) cycleFocus(dir int) {
	const paneCount = 4
	for range paneCount {
		m.focus = focusedPane((int(m.focus) + dir + paneCount) % paneCount)
		if m.paneVisible(m.focus) {
			break
		}
	}

	if m.focus == inputFocus {
		m.input.Focus()
	} else {
		m.input.Blur()
	}
}

// paneVisible reports whether a focus target is currently on-screen.
// Hidden right-column panes are skipped by focus cycling.
func (m *AppModel) paneVisible(p focusedPane) bool {
	switch p {
	case logFocus:
		return m.logVisible()
	case taskFocus:
		return m.taskVisible()
	default:
		return true
	}
}

// logVisible and taskVisible combine the per-pane and sidebar flags.
func (m *AppModel) logVisible() bool  { return !m.hideLog && !m.hideSidebar }
func (m *AppModel) taskVisible() bool { return !m.hideTask && !m.hideSidebar }

// sidebarHidden is true when no right-column pane is on-screen.
func (m *AppModel) sidebarHidden() bool { return !m.logVisible() && !m.taskVisible() }

// paneBadge summarizes hidden panes for the status bar, or "" when the
// full layout is visible.
func (m *AppModel) paneBadge() string {
	if m.hideSidebar {
		return "sidebar off"
	}
	var hidden []string
	if m.hideLog {
		hidden = append(hidden, "log off")
	}
	if m.hideTask {
		hidden = append(hidden, "tasks off")
	}
	return strings.Join(hidden, " · ")
}

// ensureFocusVisible moves focus to input when the focused pane just hid.
func (m *AppModel) ensureFocusVisible() {
	if !m.paneVisible(m.focus) {
		m.focus = inputFocus
		m.input.Focus()
	}
}

// sizePanes recomputes every viewport width/height from the terminal size
// and the P-07 visibility flags. Hidden right-column panes yield their
// width to chat/input; a lone visible right pane takes the full column.
func (m *AppModel) sizePanes() {
	rightWidth := m.width / 5
	leftWidth := m.width - rightWidth - 4
	if m.sidebarHidden() {
		leftWidth = m.width - 2
	}
	avail := m.height - reservedRows

	// Right column fills from status bar (Y=1) to just above hint bar
	// (Y=m.height-2). Total viewport rows = m.height - 5 (accounting for
	// lipgloss trailing newline). One visible pane absorbs the divider
	// row the two-pane split would use.
	rightAvail := m.height - 5
	logH := rightAvail * 3 / 5
	taskH := rightAvail - logH - 1 // remainder goes to task so they sum exactly
	if m.logVisible() != m.taskVisible() {
		if m.logVisible() {
			logH = rightAvail + 1
		} else {
			taskH = rightAvail + 1
		}
	}

	m.chatViewport.SetWidth(leftWidth)
	m.chatViewport.SetHeight(avail)
	m.logViewport.SetWidth(rightWidth)
	m.logViewport.SetHeight(logH)
	m.taskViewport.SetWidth(rightWidth)
	m.taskViewport.SetHeight(taskH)

	// Input pane extends to the right column boundary (X=rightColStart-2),
	// or the full width when the sidebar is hidden.
	m.input.SetWidth(leftWidth)
	m.rebuildRenderedLines()
}

// SessionService exposes the active session service so package main slash
// command handlers can persist sidekick Q&A against the open session.
func (m *AppModel) SessionService() *session.SessionService {
	return m.sessionService
}

// appendLog appends a line to the log pane, keeping the view pinned to the
// bottom only when the user is already there so reading earlier logs is not
// disrupted by new entries.
func (m *AppModel) AppendLog(line string) {
	stick := m.logViewport.AtBottom()
	m.logLines = append(m.logLines, line)
	m.logViewport.SetContentLines(m.highlightLines(m.logLines, 0))
	if stick {
		m.logViewport.GotoBottom()
	}
}

// formatDelegationProgress renders a delegation progress event for the log
// pane with a status-specific marker.
func formatDelegationProgress(msg DelegationProgressMsg) string {
	prefix := fmt.Sprintf("[delegate %s] %s", msg.TaskID, msg.Agent)
	switch msg.Status {
	case "started":
		return fmt.Sprintf("🚀 %s started: %s", prefix, msg.Message)
	case "completed":
		return fmt.Sprintf("✅ %s completed", prefix)
	case "failed":
		return fmt.Sprintf("❌ %s failed: %s", prefix, msg.Message)
	case "timed_out":
		return fmt.Sprintf("⏰ %s timed out: %s", prefix, msg.Message)
	case "thinking":
		return fmt.Sprintf("💭 %s: %s", prefix, msg.Message)
	case "tool_call":
		return fmt.Sprintf("🛠️ %s: %s", prefix, msg.Message)
	case "tool_result":
		return fmt.Sprintf("📥 %s: %s", prefix, msg.Message)
	default: // "running", "log"
		return fmt.Sprintf("🔀 %s: %s", prefix, msg.Message)
	}
}

// formatCronJob renders a cron job lifecycle event for the log pane with a
// status-specific marker. Summary is truncated to ~200 runes.
func formatCronJob(msg CronJobMsg) string {
	label := msg.Name
	if label == "" {
		label = msg.JobID
	}
	prefix := fmt.Sprintf("[cron %s] %s", msg.JobID, label)
	switch msg.Status {
	case "scheduled":
		return fmt.Sprintf("📅 %s scheduled", prefix)
	case "started":
		return fmt.Sprintf("▶️ %s started", prefix)
	case "completed":
		line := fmt.Sprintf("✅ %s completed", prefix)
		if s := truncateRunes(msg.Summary, 200); s != "" {
			line += ": " + s
		}
		if msg.OutputPath != "" {
			line += "\n         output: " + msg.OutputPath
		}
		return line
	case "failed":
		line := fmt.Sprintf("❌ %s failed", prefix)
		if s := truncateRunes(msg.Summary, 200); s != "" {
			line += ": " + s
		}
		if msg.OutputPath != "" {
			line += "\n         output: " + msg.OutputPath
		}
		return line
	case "silent":
		return fmt.Sprintf("🤫 %s ran silently (output suppressed)", prefix)
	case "triggered":
		return fmt.Sprintf("🔔 %s triggered", prefix)
	default:
		return fmt.Sprintf("🔀 %s: %s", prefix, msg.Status)
	}
}

// truncateRunes returns s truncated to at most n runes, preserving on
// multi-byte boundaries. Returns s unchanged when len(s) <= n.
func truncateRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "..."
}

// formatSidekickNote renders a sidekick advisory note for the log pane. It is
// intentionally quiet (per Phase 0 decision Q3): a single severity-tagged line,
// no notification, no modal.
func formatSidekickNote(msg SidekickMsg) string {
	sev := msg.Severity
	if sev == "" {
		sev = "info"
	}
	text := truncateRunes(msg.Text, 300)
	return fmt.Sprintf("[sidekick %s] %s", sev, text)
}

// appendCronChatNotice puts a system-style cron notice into the chat pane so
// completed / failed jobs are visible even when the log pane is hidden.
func (m *AppModel) appendCronChatNotice(msg CronJobMsg) {
	label := msg.Name
	if label == "" {
		label = msg.JobID
	}

	var sb strings.Builder
	sb.WriteString("─── ")
	switch msg.Status {
	case "completed":
		sb.WriteString("Cron job completed: ")
	case "failed":
		sb.WriteString("Cron job failed: ")
	}
	sb.WriteString(label)
	sb.WriteString(" ───")

	if s := truncateRunes(msg.Summary, 200); s != "" {
		sb.WriteString("\n")
		sb.WriteString(s)
	}
	if msg.OutputPath != "" {
		sb.WriteString("\nOutput: ")
		sb.WriteString(msg.OutputPath)
	}

	m.chatHistory = append(m.chatHistory, ChatMessage{
		Role:    "system",
		Content: sb.String(),
	})
	m.rebuildRenderedLines()
	m.chatScrollOffset = m.maxChatScrollOffset()
	m.renderChatViewport()
}

func (m *AppModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	// The mention menu's workspace walk refreshes on closed-to-open
	// transitions tracked by mentionWasOpen. Update only recomputes
	// candidates while the menu is open, so reset the flag here whenever
	// the menu is closed (esc/backspace remove the @ token without a
	// recompute); otherwise reopening @ would reuse a stale listing and
	// miss files created mid-session.
	if !m.mentionMenuOpen() {
		m.mentionWasOpen = false
	}

	switch msg := msg.(type) {
	case tea.BackgroundColorMsg:
		// Bubbletea delivered the terminal background color it requested
		// inside the alt screen, so no OSC 11 response leaks to the main
		// screen. Use it to pick a contrasting glyph color for kitty PNGs.
		m.math.ApplyBackgroundColor(msg)
	case tea.KeyPressMsg:
		key := msg.String()

		// Clarify modal interception: when the agent asks a mid-task question, all
		// keys except those handling the clarify modal are blocked. Takes
		// precedence over the approval modal (both cannot be active at once).
		if m.pendingClarify != nil {
			q := m.pendingClarify
			switch {
			case len(q.Req.Choices) > 0:
				// Choice mode: digit keys select; enter confirms; esc cancels;
				// ctrl+c cancels + quits.
				switch key {
				case "1", "2", "3", "4":
					idx := int(key[0] - '1')
					if idx < len(q.Req.Choices) {
						if q.Req.MultiSelect {
							m.clarifySelection = toggleInt(m.clarifySelection, idx)
						} else {
							m.clarifySelection = nil
							q.Resp <- hakaseagent.ClarifyResponse{Answer: []string{q.Req.Choices[idx]}}
							m.closeClarify()
						}
					}
				case "enter":
					if q.Req.MultiSelect {
						ans := make([]string, 0, len(m.clarifySelection))
						for _, idx := range m.clarifySelection {
							if idx < len(q.Req.Choices) {
								ans = append(ans, q.Req.Choices[idx])
							}
						}
						q.Resp <- hakaseagent.ClarifyResponse{Answer: ans}
						m.closeClarify()
					}
				case "esc":
					q.Resp <- hakaseagent.ClarifyResponse{Canceled: true}
					m.closeClarify()
				case "ctrl+c":
					q.Resp <- hakaseagent.ClarifyResponse{Canceled: true}
					m.closeClarify()
					if m.runCtrl != nil {
						m.runCtrl.Interrupt()
					}
					return m, m.quitCmd()
				}
				return m, nil
			default:
				// Free-text mode: edit the dedicated answer field here so
				// typing works even when the main input is blurred.
				switch key {
				case "enter":
					ans := strings.TrimSpace(m.clarifyInput.Value())
					q.Resp <- hakaseagent.ClarifyResponse{Answer: []string{ans}}
					m.closeClarify()
				case "esc":
					q.Resp <- hakaseagent.ClarifyResponse{Canceled: true}
					m.closeClarify()
				case "ctrl+c":
					q.Resp <- hakaseagent.ClarifyResponse{Canceled: true}
					m.closeClarify()
					if m.runCtrl != nil {
						m.runCtrl.Interrupt()
					}
					return m, m.quitCmd()
				default:
					updated, cmd := m.clarifyInput.Update(msg)
					m.clarifyInput = updated
					return m, cmd
				}
				return m, nil
			}
		}

		// Approval modal interception: when a tool needs user approval, all keys
		// except y/n/esc/ctrl+c are swallowed and normal input is blocked.
		if m.pendingApproval != nil {
			switch key {
			case "y", "Y":
				m.pendingApproval.Resp <- true
				m.pendingApproval = nil
			case "n", "N", "esc":
				m.pendingApproval.Resp <- false
				m.pendingApproval = nil
			case "ctrl+c":
				m.pendingApproval.Resp <- false
				m.pendingApproval = nil
				if m.runCtrl != nil {
					m.runCtrl.Interrupt()
				}
				return m, m.quitCmd()
			}
			return m, nil
		}

		// While the help overlay is open, swallow all keys except close/quit.
		if m.showHelp {
			switch key {
			case "ctrl+c":
				if m.runCtrl != nil {
					m.runCtrl.Interrupt()
				}
				return m, m.quitCmd()
			case "esc", "ctrl+/", "ctrl+_", "ctrl+?", "?":
				m.showHelp = false
				m.helpLoaded = false
			case "up", "k":
				m.helpViewport.ScrollUp(1)
			case "down", "j":
				m.helpViewport.ScrollDown(1)
			case "pgup", "b":
				m.helpViewport.ScrollUp(m.helpViewport.Height())
			case "pgdown", "f":
				m.helpViewport.ScrollDown(m.helpViewport.Height())
			case "u", "ctrl+u":
				m.helpViewport.ScrollUp(m.helpViewport.Height() / 2)
			case "d", "ctrl+d":
				m.helpViewport.ScrollDown(m.helpViewport.Height() / 2)
			case "home", "g":
				m.helpViewport.GotoTop()
			case "end", "G":
				m.helpViewport.GotoBottom()
			}
			return m, nil
		}

		// The /mcp modal owns all keys while open. It is handled before the
		// main switch (unlike the session modal, which is closed while the
		// agent works) so Esc closes it even during a run instead of arming
		// the double-Esc interrupt; toggles apply on the next run anyway.
		if m.showMCPList {
			return m, m.handleMCPListKey(key)
		}

		// Slash command and @ file menus are input-focus interactions. They
		// intercept navigation/selection keys (up/down/tab/enter/esc) before
		// the main switch; character keys fall through to the textarea so the
		// filter updates naturally. The session-list and /mcp modals take
		// precedence (their own key handlers own the keys while open).
		if m.focus == inputFocus && !m.IsProcessing && !m.showSessionList && !m.showMCPList {
			if m.commandMenuOpen() {
				if cmd, handled := m.handleCommandMenuKey(key); handled {
					return m, cmd
				}
			}
			if m.mentionMenuOpen() {
				m.filterMentionCandidates()
				if cmd, handled := m.handleMentionMenuKey(key); handled {
					return m, cmd
				}
			}
		}

		switch key {
		// Esc closes the help overlay (guard above) and is otherwise a no-op
		// that never quits. While the agent is busy, a double-Esc within
		// escInterruptWindow is a hard interrupt (Codex-style): it cancels
		// the run; queued messages then drain as a single merged turn. A
		// single Esc just arms the press so a stray key can't cancel a run.
		case "esc":
			if m.IsProcessing && !m.showSessionList {
				now := time.Now()
				if m.escArmedAt.IsZero() || now.Sub(m.escArmedAt) > escInterruptWindow {
					// First press: arm the double-press interrupt.
					m.escArmedAt = now
					m.AppendLog("⚡ press Esc again within 2s to interrupt")
					return m, tea.Tick(escInterruptWindow, func(t time.Time) tea.Msg {
						return escArmTimeoutMsg{at: now}
					})
				}
				// Second press within the window: cancel the run.
				m.escArmedAt = time.Time{}
				m.runCtrl.Interrupt()
				m.AppendLog("⏹ interrupt requested (Esc) - stopping agent")
				return m, nil
			}
			return m, nil
		case "ctrl+c":
			// Cancel the running agent goroutine so it cannot outlive the
			// program (goroutine leak fix).
			if m.runCtrl != nil {
				m.runCtrl.Interrupt()
			}
			return m, m.quitCmd()
		// Ctrl+/ sends byte 0x1F, decoded as "ctrl+_" on standard terminals,
		// "ctrl+/" via the kitty protocol, and "ctrl+?" on some emulators.
		case "ctrl+/", "ctrl+_", "ctrl+?":
			m.openHelp()
		case "?":
			if m.focus != inputFocus {
				m.openHelp()
			}
		// Ctrl+Shift+C copies the focused pane's content to clipboard.
		case "ctrl+shift+c":
			m.copyFocusedPaneContent()

		// Ctrl+V: try to paste an image from the clipboard as an attachment
		// chip. When the clipboard holds no image, fall through so the
		// textarea handles text paste. Allowed while processing so a queued
		// message can carry attachments.
		case "ctrl+v":
			if m.focus == inputFocus {
				if data, mimeType, err := readImageFromClipboard(); err == nil && len(data) > 0 {
					m.addImageAttachment(data, mimeType)
					return m, nil
				}
			}

		// Backspace on an empty input removes the last attachment chip.
		case "backspace":
			if m.focus == inputFocus && m.input.Value() == "" && len(m.attachments) > 0 {
				m.removeLastAttachment()
				return m, nil
			}

		// Ctrl+T toggles thinking display.
		case "ctrl+t":
			m.showThinking = !m.showThinking
			m.rebuildRenderedLines()
			m.renderChatViewport()
		// Ctrl+L / Ctrl+K toggle the log and task panes; Ctrl+B toggles
		// the whole right sidebar (P-07). Hidden panes yield their width
		// to chat/input. Focus never rests on a hidden pane.
		case "ctrl+l":
			m.hideLog = !m.hideLog
			m.ensureFocusVisible()
			m.sizePanes()
			m.renderChatViewport()
			m.RefreshTaskBoard()
			m.AppendLog(fmt.Sprintf("log pane %s (ctrl+l to show)", map[bool]string{true: "hidden", false: "shown"}[m.hideLog]))
		case "ctrl+k":
			m.hideTask = !m.hideTask
			m.ensureFocusVisible()
			m.sizePanes()
			m.renderChatViewport()
			m.RefreshTaskBoard()
			m.AppendLog(fmt.Sprintf("task pane %s (ctrl+k to show)", map[bool]string{true: "hidden", false: "shown"}[m.hideTask]))
		case "ctrl+b":
			m.hideSidebar = !m.hideSidebar
			m.ensureFocusVisible()
			m.sizePanes()
			m.renderChatViewport()
			m.RefreshTaskBoard()
			m.AppendLog(fmt.Sprintf("sidebar %s (ctrl+b to show)", map[bool]string{true: "hidden", false: "shown"}[m.hideSidebar]))
		case "tab":
			m.cycleFocus(1)
		case "shift+tab":
			m.cycleFocus(-1)
		case "enter":
			// Enter sends when there is text or at least one attachment chip.
			if m.input.Value() != "" || len(m.attachments) > 0 {
				prompt := m.input.Value()

				// Slash commands are handled locally and never reach the model.
				if name, args, ok := parseSlashCommand(prompt); ok {
					m.input.Reset()
					cmd := runSlashCommand(m, name, args)
					return m, cmd
				}

				if m.IsProcessing {
					// The agent is busy: queue the message instead of
					// dropping it. It is steered into the running session at
					// the next model-call boundary (HistoryBuilder callback)
					// and drained into its own turn when the run completes.
					attached := m.attachments
					m.input.Reset()
					m.attachments = nil
					m.pendingQueue.Push(util.QueuedPrompt{Text: prompt, Attach: attachmentsToUtil(attached)})
					m.AppendLog(fmt.Sprintf("⏳ queued: %s (%d pending)", prompt, m.pendingQueue.Len()))
					return m, nil
				}

				m.input.Reset()
				m.IsProcessing = true

				// Build the request content from the prompt text plus any
				// attachment chips (files/images), then clear the chips.
				content := genai.NewContentFromParts(buildMessageParts(prompt, m.attachments), genai.RoleUser)
				attached := m.attachments
				m.attachments = nil

				display := prompt
				if labels := attachmentLabels(attached); labels != "" {
					display = prompt + "\n" + labels
				}

				m.chatHistory = append(m.chatHistory, ChatMessage{
					Role:    "user",
					Content: display,
				})
				m.rebuildRenderedLines()
				m.chatScrollOffset = m.maxChatScrollOffset()
				m.renderChatViewport()

				// Persist the user message before the run starts so it lands in
				// the right session even if the agent never completes. This is
				// also what creates the active session on the first send. The
				// prompt text is persisted raw; attachment content is rebuilt
				// from Message.Attachments on resume and history rebuilds.
				if m.sessionService != nil {
					tokens := util.EstimateTokens(prompt)
					refs := make([]session.AttachmentRef, 0, len(attached))
					for _, a := range attached {
						tokens += attachmentTokens(a)
						refs = append(refs, session.AttachmentRef{
							Name:  a.Name,
							Path:  a.Path,
							MIME:  a.MIME,
							Label: a.Label,
						})
					}
					_ = m.sessionService.RecordUsageWithAttachments("user", prompt, "", tokens, refs)
				}

				// Surface a context-fill warning before sending when the
				// in-context history approaches the effective budget.
				if pct, _ := m.sessionFillPercent(); pct >= 80 {
					m.AppendLog(fmt.Sprintf("⚠ context %d%% full (effective budget)", pct))
				}

				// Record where this run's streamed agent messages begin so
				// agentDoneMsg can persist every message the run produces
				// (a run may now emit several: one per thinking block).
				m.streamingThinking = false
				m.runStartHistoryLen = len(m.chatHistory)
				go m.runAgentTask(content, session.GenerateTaskID())
			}
		case "up", "k":
			if m.focus == chatFocus {
				m.scrollChatDown(1)
			}
		case "down", "j":
			if m.focus == chatFocus {
				m.scrollChatUp(1)
			}
		case "pgup", "b":
			if m.focus == chatFocus {
				m.scrollChatDown(m.chatViewport.Height())
			}
		case "pgdown", "f":
			if m.focus == chatFocus {
				m.scrollChatUp(m.chatViewport.Height())
			}
		case "u", "ctrl+u":
			if m.focus == chatFocus {
				m.scrollChatDown(m.chatViewport.Height() / 2)
			}
		case "d", "ctrl+d":
			if m.focus == chatFocus {
				m.scrollChatUp(m.chatViewport.Height() / 2)
			}
		// Home/end and g/G jump to the top/bottom of the focused pane.
		// log/task viewports handle their own pager keys; only the jumps are
		// routed here.
		case "home", "g":
			switch m.focus {
			case chatFocus:
				m.chatScrollOffset = 0
				m.renderChatViewport()
			case logFocus:
				m.logViewport.GotoTop()
			case taskFocus:
				m.taskViewport.GotoTop()
			}
		case "end", "G":
			switch m.focus {
			case chatFocus:
				m.chatScrollOffset = m.maxChatScrollOffset()
				m.renderChatViewport()
			case logFocus:
				m.logViewport.GotoBottom()
			case taskFocus:
				m.taskViewport.GotoBottom()
			}
		// Session management keybindings.
		case "ctrl+n":
			return m, m.newSession()
		case "ctrl+s":
			return m, m.toggleSessionList()
		}

		// Handle session list modal keybindings when the modal is open.
		if m.showSessionList {
			return m, m.handleSessionListKey(key)
		}

	case tea.MouseClickMsg:
		if msg.Button != tea.MouseLeft {
			break
		}
		// Clicking a pane moves focus to it (like Tab), including the input
		// pane so the user can click back into the prompt.
		if fp, ok := paneIDToFocus(m.mousePane(msg.X, msg.Y)); ok {
			m.focus = fp
			if fp == inputFocus {
				m.input.Focus()
			} else {
				m.input.Blur()
			}
		}
		m.selectionActive = true
		m.selectionPane = m.focus
		m.selectionStartLine = m.mouseYToContentLine(msg.Y)
		m.selectionEndLine = m.selectionStartLine
		m.renderSelectionPane()

	case tea.MouseMotionMsg:
		// CellMotion mode only reports motion while a button is held, so
		// selectionActive alone is a reliable guard for an active drag.
		if m.selectionActive {
			m.selectionEndLine = m.mouseYToContentLine(msg.Y)
			m.renderSelectionPane()
		}

	case tea.MouseReleaseMsg:
		if m.selectionActive {
			m.selectionEndLine = m.mouseYToContentLine(msg.Y)
			m.copySelection()
			m.selectionActive = false
			m.renderSelectionPane()
		}

	case tea.MouseWheelMsg:
		// The open help overlay owns the wheel so its content scrolls.
		if m.showHelp {
			if msg.Button == tea.MouseWheelUp {
				m.helpViewport.ScrollUp(m.helpViewport.MouseWheelDelta)
			} else if msg.Button == tea.MouseWheelDown {
				m.helpViewport.ScrollDown(m.helpViewport.MouseWheelDelta)
			}
			break
		}
		// Wheel scrolls the focused pane (preserves prior behaviour).
		switch m.focus {
		case chatFocus:
			switch msg.Button {
			case tea.MouseWheelUp:
				m.scrollChatDown(m.chatViewport.MouseWheelDelta)
			case tea.MouseWheelDown:
				m.scrollChatUp(m.chatViewport.MouseWheelDelta)
			}
		case logFocus:
			if msg.Button == tea.MouseWheelUp {
				m.logViewport.ScrollUp(m.logViewport.MouseWheelDelta)
			} else if msg.Button == tea.MouseWheelDown {
				m.logViewport.ScrollDown(m.logViewport.MouseWheelDelta)
			}
		case taskFocus:
			if msg.Button == tea.MouseWheelUp {
				m.taskViewport.ScrollUp(m.taskViewport.MouseWheelDelta)
			} else if msg.Button == tea.MouseWheelDown {
				m.taskViewport.ScrollDown(m.taskViewport.MouseWheelDelta)
			}
		}

	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		firstResize := !m.ready

		if !m.ready {
			m.chatViewport = viewport.New(
				viewport.WithWidth(80),
				viewport.WithHeight(20),
			)
			m.logViewport = viewport.New(
				viewport.WithWidth(20),
				viewport.WithHeight(10),
			)
			m.taskViewport = viewport.New(
				viewport.WithWidth(20),
				viewport.WithHeight(10),
			)

			// Disable viewport's built-in mouse wheel - we handle it manually
			m.chatViewport.MouseWheelEnabled = false
			m.logViewport.MouseWheelEnabled = false
			m.taskViewport.MouseWheelEnabled = false

			// AppendLog can run before the first resize (e.g. the startup
			// "Continuing session" announcement); the fresh viewport starts
			// empty, so restore the lines it collected.
			m.logViewport.SetContentLines(m.highlightLines(m.logLines, 0))

			m.ready = true
		}
		m.sizePanes()

		// A resize re-wraps the help text to the new viewport width,
		// preserving the reader's scroll position when it still fits.
		if m.showHelp {
			yo := m.helpViewport.YOffset()
			m.sizeHelpViewport()
			m.helpViewport.SetContent(m.helpContent())
			m.helpViewport.SetYOffset(yo)
			m.helpLoaded = true
		}

		// Re-render chat viewport on resize
		m.renderChatViewport()
		// A resumed session loads before the first resize, when the viewport
		// height is unknown and the offset is forced to zero - leaving the
		// oldest turns on screen. Pin the view to the newest turn once the
		// real dimensions exist; later resizes keep the reader's position.
		if firstResize {
			m.chatScrollOffset = m.maxChatScrollOffset()
			m.renderChatViewport()
		}
		m.RefreshTaskBoard()

	case agentTextMsg:
		content, thinking := extractThinking(string(msg))
		m.chatHistory = append(m.chatHistory, ChatMessage{
			Role:     "agent",
			Content:  content,
			Thinking: thinking,
		})
		m.streamingThinking = false
		m.mathImages = true // complete message: display math may render as PNGs
		m.rebuildRenderedLines()
		m.chatScrollOffset = m.maxChatScrollOffset()
		m.renderChatViewport()
		cmds = append(cmds, m.mathRawCmds()...)

	case agentStreamMsg:
		if msg.Content == "" && msg.Thinking == "" {
			m.renderChatViewport()
			break
		}
		wasAtBottom := m.atBottom()

		// A thinking chunk that arrives outside an in-flight thinking block
		// is the START of a new thinking block: a fresh reasoning episode,
		// e.g. the model's response to a mid-run interjected question. It
		// must open a NEW agent message so it renders as its own block
		// instead of being appended to a previous, already-answered
		// message's thinking. Chunks that arrive while streamingThinking is
		// true are the same block being streamed by the model itself and
		// keep merging into it.
		newThinkingBlock := msg.Thinking != "" && !m.streamingThinking
		if newThinkingBlock {
			m.chatHistory = append(m.chatHistory, ChatMessage{
				Role:     "agent",
				Content:  "",
				Thinking: msg.Thinking,
			})
			m.lastMsgStart = len(m.renderedLines)
		} else if len(m.chatHistory) > 0 && m.chatHistory[len(m.chatHistory)-1].Role == "agent" {
			last := &m.chatHistory[len(m.chatHistory)-1]
			last.Content += msg.Content
			last.Thinking += msg.Thinking
		} else {
			m.chatHistory = append(m.chatHistory, ChatMessage{
				Role:     "agent",
				Content:  msg.Content,
				Thinking: msg.Thinking,
			})
			m.lastMsgStart = len(m.renderedLines)
		}
		m.streamingThinking = msg.Thinking != ""
		// Keep images disabled while streaming: the equation is incomplete
		// and recompiling per chunk would be wasteful. Display math upgrades
		// to PNGs when the message completes (agentDoneMsg / agentTextMsg).
		m.mathImages = false
		m.refreshLastMessage()
		if wasAtBottom {
			m.chatScrollOffset = m.maxChatScrollOffset()
		}
		m.renderChatViewport()

	case agentLogMsg:
		m.AppendLog(string(msg))

	// The double-Esc window expired with no second press: disarm so a later
	// Esc starts a fresh armed state instead of cancelling. A stale tick
	// (at != current arm) is ignored so an old window can't clear a newer arm.
	case escArmTimeoutMsg:
		if !m.escArmedAt.IsZero() && m.escArmedAt.Equal(msg.at) {
			m.escArmedAt = time.Time{}
		}
		return m, nil

	case chooserTickMsg:
		// Periodic re-snapshot while a chooser is open; a closed modal
		// stops the chain by returning no follow-up tick.
		switch {
		case m.showMCPList:
			m.RefreshMCPList()
			return m, tickChooser()
		case m.showSessionList:
			m.refreshSessionList()
			return m, tickChooser()
		}
		return m, nil

	case mcpProbeDoneMsg:
		m.RefreshMCPList()
		if msg.err != nil {
			m.AppendLog(fmt.Sprintf("⚠ MCP server %q failed: %v", msg.name, msg.err))
			return m, nil
		}
		count := 0
		if mcp.MCPManager != nil {
			if st, ok := mcp.MCPManager.ServerStatus(msg.name); ok {
				count = st.ToolCount
			}
		}
		m.AppendLog(fmt.Sprintf("MCP server %q connected (%d tools)", msg.name, count))
		return m, nil

	case StatusLogMsg:
		m.AppendLog(msg.Text)
	case DelegationProgressMsg:
		m.AppendLog(formatDelegationProgress(msg))
	case CronJobMsg:
		m.AppendLog(formatCronJob(msg))
		if msg.Status == "completed" || msg.Status == "failed" {
			m.appendCronChatNotice(msg)
		}
	case SidekickMsg:
		// Quiet inline advisory note (per Phase 0 decision Q3): show it in the
		// log pane only. No notification dispatch, no modal, no run disruption.
		m.AppendLog(formatSidekickNote(msg))
	case SidekickAnswerMsg:
		// Explicit /sidekick question: surface the answer as its own chat
		// message (quiet inline chip, no notification dispatch).
		if msg.Err != nil {
			m.AppendLog(fmt.Sprintf("[sidekick] error: %v", msg.Err))
			break
		}
		m.chatHistory = append(m.chatHistory, ChatMessage{
			Role:    "sidekick",
			Content: msg.Answer,
		})
		m.streamingThinking = false
		m.rebuildRenderedLines()
		m.chatScrollOffset = m.maxChatScrollOffset()
		m.renderChatViewport()
	case TaskUpdateMsg:
		m.RefreshTaskBoard()
	case TaskBoardMsg:
		m.RefreshTaskBoard()
	case agentDoneMsg:
		interrupted := m.runCtrl.ConsumeInterrupt()
		// A run ended: clear any armed double-Esc state so a stray Esc can't
		// cancel the next run within the window.
		m.escArmedAt = time.Time{}

		// Save every agent message the run produced with the provider-
		// reported token count (UsageUpdateMsg arrives before agentDoneMsg,
		// so m.usage is current here). A single run can now produce several
		// agent messages - one per thinking block (e.g. a mid-run
		// interjection response opens a fresh block) - so persist the whole
		// range the run appended rather than only the last message.
		if m.sessionService != nil && len(m.chatHistory) > m.runStartHistoryLen {
			// Provider usage is attributed to the final agent message of the
			// run; earlier ones get token estimates so the session fill
			// estimate stays reasonable.
			tokens := 0
			if m.usage != nil {
				tokens = int(m.usage.TotalTokens())
			}
			lastAgent := -1
			for i := m.runStartHistoryLen; i < len(m.chatHistory); i++ {
				if m.chatHistory[i].Role == "agent" {
					lastAgent = i
				}
			}
			for i := m.runStartHistoryLen; i < len(m.chatHistory); i++ {
				msg := m.chatHistory[i]
				if msg.Role != "agent" {
					continue
				}
				msgTokens := util.EstimateTokens(msg.Content) + util.EstimateTokens(msg.Thinking)
				if i == lastAgent && tokens > 0 {
					msgTokens = tokens
				}
				_ = m.sessionService.RecordUsage("agent", msg.Content, msg.Thinking, msgTokens)
			}
		}
		m.runStartHistoryLen = len(m.chatHistory)
		m.streamingThinking = false

		// The run is complete: upgrade display math in the last streamed
		// message from Unicode to PNGs (when the kitty path is available) and
		// flush the transmitted image sequences to the terminal.
		if !m.mathImages && len(m.chatHistory) > 0 {
			m.mathImages = true
			m.refreshLastMessage()
			m.renderChatViewport()
			cmds = append(cmds, m.mathRawCmds()...)
		}

		// Drain the mid-run message queue: chain fresh runs for queued
		// prompts. On an Esc interrupt all pending steers merge into a single
		// turn (Codex semantics); otherwise FIFO, one run per prompt, with
		// isProcessing staying true until the queue drains.
		if m.pendingQueue.Len() > 0 {
			if interrupted {
				text, attached := MergeQueued(m.pendingQueue.PopAll())
				m.launchTurn(text, attached)
				return m, nil
			}
			if next, ok := m.pendingQueue.Pop(); ok {
				m.launchTurn(next.Text, utilAttachmentsToRoot(next.Attach))
				return m, nil
			}
		}

		m.IsProcessing = false
		if interrupted {
			m.AppendLog("Conversation interrupted - tell the model what to do differently.")
		}
		if SidekickEndRun != nil {
			SidekickEndRun()
		}
	case clarifyPromptMsg:
		m.pendingClarify = &msg
		m.clarifySelection = nil
		if len(msg.Req.Choices) == 0 {
			return m, m.openClarifyInput()
		}
		return m, nil
	case clarifyTimeoutMsg:
		if m.pendingClarify != nil {
			m.closeClarify()
		}
		return m, nil
	case approvalPromptMsg:
		m.pendingApproval = &msg
		return m, nil
	case approvalResultMsg:
		// no-op: already cleared; just re-renders.
		return m, nil
	case ModelInfoMsg:
		if msg.Info != nil {
			m.modelInfo = msg.Info
			if msg.Info.Name != "" {
				m.modelName = msg.Info.Name
			}
			if msg.Info.ThinkingLevel != "" {
				m.thinkingLevel = msg.Info.ThinkingLevel
			}
		}
	case UsageUpdateMsg:
		if msg.Usage != nil {
			m.usage = msg.Usage
		}
	}

	var vpCmd tea.Cmd
	if m.focus == chatFocus {
		m.chatViewport, vpCmd = m.chatViewport.Update(msg)
		cmds = append(cmds, vpCmd)
	} else if m.focus == logFocus {
		m.logViewport, vpCmd = m.logViewport.Update(msg)
		cmds = append(cmds, vpCmd)
	} else if m.focus == taskFocus {
		m.taskViewport, vpCmd = m.taskViewport.Update(msg)
		cmds = append(cmds, vpCmd)
	}

	var tiCmd tea.Cmd
	if m.pendingClarify != nil && len(m.pendingClarify.Req.Choices) == 0 {
		// Non-key messages (e.g. paste) while the free-text clarify modal is
		// open go into the visible answer field, not the hidden main input.
		m.clarifyInput, tiCmd = m.clarifyInput.Update(msg)
	} else {
		m.input, tiCmd = m.input.Update(msg)
	}
	cmds = append(cmds, tiCmd)

	return m, tea.Batch(cmds...)
}

var thinkingSeparator = "__THINKING_SEPARATOR__"

func extractThinking(content string) (string, string) {
	idx := strings.Index(content, thinkingSeparator)
	if idx >= 0 {
		cleanContent := strings.TrimSpace(content[:idx])
		thinking := strings.TrimSpace(content[idx+len(thinkingSeparator):])
		return cleanContent, thinking
	}
	return content, ""
}

func (m *AppModel) maxChatScrollOffset() int {
	if len(m.renderedLines) == 0 {
		return 0
	}
	viewportHeight := m.chatViewport.Height()
	if viewportHeight <= 0 {
		viewportHeight = 1
	}
	totalLines := len(m.renderedLines)
	if totalLines <= viewportHeight {
		return 0
	}
	return totalLines - viewportHeight
}

// atBottom reports whether the chat view is currently pinned to the newest
// lines. Streaming only auto-scrolls when the user is already at the bottom so
// reading earlier history is not disrupted.
func (m *AppModel) atBottom() bool {
	return m.chatScrollOffset >= m.maxChatScrollOffset()
}

// mathRawCmds converts the queued kitty APC sequences (produced while
// rendering display math) into tea.Raw commands for the update loop. Called
// after any render that may have queued image transmissions.
func (m *AppModel) mathRawCmds() []tea.Cmd {
	raw := m.math.FlushRaw()
	if len(raw) == 0 {
		return nil
	}
	cmds := make([]tea.Cmd, 0, len(raw))
	for _, seq := range raw {
		cmds = append(cmds, tea.Raw(seq))
	}
	return cmds
}

// quitCmd returns the ordered command sequence for a clean TUI exit: first
// delete any kitty images this process placed (so they do not linger in the
// terminal after the app exits), then quit. Used at every tea.Quit site.
func (m *AppModel) quitCmd() tea.Cmd {
	if m.math == nil || !m.math.canRenderImages() {
		return tea.Quit
	}
	return tea.Sequence(tea.Raw(m.math.ClearAll()), tea.Quit)
}

// renderMsgLines renders a single chat message into styled, width-wrapped
// lines. The thinking text is rendered as ONE bordered block so empty interior
// lines (paragraph breaks) do not show up as separate empty boxes.
func (m *AppModel) renderMsgLines(msg ChatMessage, wrapWidth int) []string {
	prefix := "🤖 Agent: "
	labelStyle := agentLabelStyle
	if msg.Role == "user" {
		prefix = "👤 User: "
	}
	if msg.Role == "system" {
		prefix = ""
	}
	if msg.Role == "sidekick" {
		prefix = "🤖 Sidekick: "
		labelStyle = sidekickLabelStyle
	}

	var lines []string

	// Guard-tag leakage is render-filtered: the model sometimes echoes
	// <UNTRUSTED_DATA> framing into visible replies.
	thinking := stripUntrustedMarkers(msg.Thinking)
	if m.showThinking && strings.TrimSpace(thinking) != "" {
		block := thinkingStyle.Width(wrapWidth).Render("💭 " + strings.TrimSpace(thinking))
		lines = append(lines, strings.Split(block, "\n")...)
		lines = append(lines, "")
	} else if !m.showThinking && strings.TrimSpace(thinking) != "" {
		hidden := thinkingHiddenStyle.Width(wrapWidth).Render("◇ thinking hidden (ctrl+t to show)")
		lines = append(lines, strings.Split(hidden, "\n")...)
		lines = append(lines, "")
	}

	if strings.TrimSpace(msg.Content) != "" {
		if msg.Role == "agent" || msg.Role == "sidekick" {
			lines = append(lines, labelStyle.Render(prefix))
			content := stripUntrustedMarkers(msg.Content)
			mdLines := strings.Split(m.math.RenderMarkdown(content, wrapWidth, m.mathImages), "\n")
			lines = append(lines, mdLines...)
		} else {
			contentLines := strings.Split(msg.Content, "\n")
			for i, line := range contentLines {
				var wrapped string
				if i == 0 && prefix != "" {
					wrapped = lipgloss.NewStyle().Width(wrapWidth).Render(prefix + line)
				} else {
					wrapped = lipgloss.NewStyle().Width(wrapWidth).Render(line)
				}
				lines = append(lines, strings.Split(wrapped, "\n")...)
			}
		}
		lines = append(lines, "")
	}

	return lines
}

// rebuildRenderedLines re-renders the entire chat history. Only needed for
// rare events: window resize, thinking toggle, and new user messages.
func (m *AppModel) rebuildRenderedLines() {
	wrapWidth := m.chatViewport.Width()
	if wrapWidth <= 0 {
		wrapWidth = 80
	}

	m.renderedLines = m.renderedLines[:0]
	lastCount := 0
	for _, msg := range m.chatHistory {
		msgLines := m.renderMsgLines(msg, wrapWidth)
		lastCount = len(msgLines)
		m.renderedLines = append(m.renderedLines, msgLines...)
	}
	m.lastMsgStart = len(m.renderedLines) - lastCount
}

// refreshLastMessage re-renders only the last chat message in place. This is
// the hot path: it runs for every streamed chunk and must stay O(chunk), not
// O(history), to keep the UI responsive.
func (m *AppModel) refreshLastMessage() {
	if len(m.chatHistory) == 0 {
		m.renderedLines = m.renderedLines[:0]
		m.lastMsgStart = 0
		return
	}
	wrapWidth := m.chatViewport.Width()
	if wrapWidth <= 0 {
		wrapWidth = 80
	}
	msgLines := m.renderMsgLines(m.chatHistory[len(m.chatHistory)-1], wrapWidth)
	m.renderedLines = append(m.renderedLines[:m.lastMsgStart], msgLines...)
	m.lastMsgStart = len(m.renderedLines) - len(msgLines)
}

func (m *AppModel) scrollChatUp(lines int) {
	maxOffset := m.maxChatScrollOffset()
	m.chatScrollOffset += lines
	if m.chatScrollOffset > maxOffset {
		m.chatScrollOffset = maxOffset
	}
	m.renderChatViewport()
}

func (m *AppModel) scrollChatDown(lines int) {
	m.chatScrollOffset -= lines
	if m.chatScrollOffset < 0 {
		m.chatScrollOffset = 0
	}
	m.renderChatViewport()
}

func (m *AppModel) renderChatViewport() {
	if !m.ready || len(m.renderedLines) == 0 {
		// The chat pane is empty: show the startup logo banner until the
		// first user message starts the conversation. Display-only - it is
		// never part of renderedLines and never persisted.
		if m.ready && m.showStartupLogo && len(startupLogoLines) > 0 {
			content := strings.Join(startupLogoLines, "\n")
			if startupTagline != "" {
				content += "\n\n" + startupTaglineStyle.Render(startupTagline)
			}
			m.chatViewport.SetContent(content)
			m.chatScrollOffset = 0
			return
		}
		m.chatViewport.SetContent("")
		m.chatScrollOffset = 0
		return
	}

	viewportHeight := m.chatViewport.Height()
	if viewportHeight <= 0 {
		viewportHeight = 1
	}
	if m.chatScrollOffset > m.maxChatScrollOffset() {
		m.chatScrollOffset = m.maxChatScrollOffset()
	}
	if m.chatScrollOffset < 0 {
		m.chatScrollOffset = 0
	}

	end := m.chatScrollOffset + viewportHeight
	if end > len(m.renderedLines) {
		end = len(m.renderedLines)
	}

	visibleLines := m.renderedLines[m.chatScrollOffset:end]
	m.chatViewport.SetContent(
		strings.Join(m.highlightLines(visibleLines, m.chatScrollOffset), "\n"),
	)
}

func (m *AppModel) RefreshTaskBoard() {
	registry, err := hakaseagent.LoadTaskRegistry()
	if err != nil {
		m.taskLines = []string{"Error loading tasks: " + err.Error()}
		m.renderTaskViewport()
		return
	}

	var lines []string
	lines = append(lines, "📋 Task Board")
	lines = append(lines, strings.Repeat("─", 30))

	statusOrder := []hakaseagent.TaskStatus{
		hakaseagent.TaskStatusPending,
		hakaseagent.TaskStatusInProgress,
		hakaseagent.TaskStatusCompleted,
		hakaseagent.TaskStatusFailed,
		hakaseagent.TaskStatusCancelled,
		hakaseagent.TaskStatusSkipped,
		hakaseagent.TaskStatusBlocked,
	}
	statusSymbols := map[hakaseagent.TaskStatus]string{
		hakaseagent.TaskStatusPending:    "⏳",
		hakaseagent.TaskStatusInProgress: "▶️",
		hakaseagent.TaskStatusCompleted:  "✅",
		hakaseagent.TaskStatusFailed:     "❌",
		hakaseagent.TaskStatusCancelled:  "🚫",
		hakaseagent.TaskStatusSkipped:    "⏭️",
		hakaseagent.TaskStatusBlocked:    "🔒",
	}
	prioritySymbols := map[hakaseagent.TaskPriority]string{
		hakaseagent.TaskPriorityCritical: "🔴",
		hakaseagent.TaskPriorityHigh:     "🟠",
		hakaseagent.TaskPriorityMedium:   "🟡",
		hakaseagent.TaskPriorityLow:      "🟢",
	}

	for _, status := range statusOrder {
		var statusTasks []hakaseagent.TaskMeta
		for _, task := range registry.Tasks {
			if task.Status == status {
				statusTasks = append(statusTasks, task)
			}
		}

		if len(statusTasks) == 0 {
			continue
		}

		symbol := statusSymbols[status]
		lines = append(lines, fmt.Sprintf("%s %s (%d)", symbol, status, len(statusTasks)))

		for _, task := range statusTasks {
			priSymbol := prioritySymbols[task.Priority]
			depsStr := ""
			if len(task.BlockedBy) > 0 {
				depsStr = fmt.Sprintf(" 🔗%d", len(task.BlockedBy))
			}
			assigneeStr := ""
			if task.Assignee != "" {
				assigneeStr = fmt.Sprintf(" @%s", task.Assignee)
			}
			lines = append(
				lines,
				fmt.Sprintf("  %s %s%s%s", priSymbol, task.Title, depsStr, assigneeStr),
			)
		}
		lines = append(lines, "")
	}

	activeCount := 0
	for _, task := range registry.Tasks {
		if task.Status != hakaseagent.TaskStatusArchived {
			activeCount++
		}
	}
	lines = append(lines, fmt.Sprintf("Total: %d tasks", activeCount))

	m.taskLines = lines
	m.renderTaskViewport()
}

func (m *AppModel) renderTaskViewport() {
	if !m.ready {
		return
	}
	m.taskViewport.SetContent(strings.Join(m.highlightLines(m.taskLines, 0), "\n"))
}

// inputHeight returns the current number of content lines rendered by the
// input area: the textarea plus one chip row when attachments are attached.
// Clamped so the layout never overflows the hint bar.
func (m *AppModel) inputHeight() int {
	v := m.input.View()
	h := strings.Count(v, "\n") + 1
	if len(m.attachments) > 0 {
		h++
	}
	if h < 1 {
		h = 1
	}
	if h > inputLines+1 {
		h = inputLines + 1
	}
	return h
}

// Change return type to tea.View
func (m *AppModel) View() tea.View {
	// Report lifecycle state to Herdr (no-op when not running inside Herdr).
	// View is called on every state-changing render, so this captures idle /
	// working / blocked transitions without scattering calls through Update.
	m.reportAgentState()

	if !m.ready {
		return tea.NewView("Initializing TUI...")
	}

	if m.showHelp {
		return m.helpView()
	}

	if m.pendingClarify != nil {
		return m.clarifyModalView()
	}

	if m.pendingApproval != nil {
		return m.approvalModalView()
	}

	// The textarea uses DynamicHeight (1..inputLines). When it grows beyond
	// 1 line, shrink the chat viewport by the extra rows so the input pane
	// never overlaps the hint bar. reservedRows budgets for the minimum.
	actualInputH := m.inputHeight()
	avail := m.height - reservedRows
	adjustedChatH := avail - max(0, actualInputH-1)
	if adjustedChatH < 1 {
		adjustedChatH = 1
	}
	m.chatViewport.SetHeight(adjustedChatH)

	chatStyle := inactiveBorder
	if m.focus == chatFocus {
		chatStyle = activeBorder
	}
	inputStyle := inputInactive
	if m.focus == inputFocus {
		inputStyle = inputActive
	}
	logStyle := inactiveBorder
	if m.focus == logFocus {
		logStyle = activeBorder
	}
	taskStyle := inactiveBorder
	if m.focus == taskFocus {
		taskStyle = activeBorder
	}

	chatRender := chatStyle.Render(m.chatViewport.View())
	inputInner := m.input.View()
	if chips := m.chipRow(); chips != "" {
		inputInner = chips + "\n" + inputInner
	}
	inputRender := inputStyle.Render(inputInner)
	logRender := logStyle.Render(m.logViewport.View())
	taskRender := taskStyle.Render(m.taskViewport.View())

	// Session chooser renders as a centered modal overlay.
	if m.showSessionList {
		return m.sessionModalView()
	}

	// /mcp server list renders as a centered modal overlay.
	if m.showMCPList {
		return m.mcpModalView()
	}

	// Main layout: each pane is a named Layer positioned at its exact screen
	// coordinates. The Compositor renders the whole screen and resolves mouse
	// clicks by layer ID, so hit-zones always match the drawn panes (borders
	// and gaps included) without any manual coordinate thresholds.
	m.compositor = m.buildCompositor(chatRender, logRender, inputRender, taskRender)

	v := tea.NewView(m.compositor.Render())
	v.MouseMode = tea.MouseModeCellMotion
	v.AltScreen = true
	return v
}

// buildCompositor assembles the named, positioned Layers for every on-screen
// pane and returns a Compositor that both renders the screen and answers
// mouse hit-tests by layer ID. Extracted from View so the geometry can be
// exercised directly in tests.
func (m *AppModel) buildCompositor(
	chatRender, logRender, inputRender, taskRender string,
) *lipgloss.Compositor {
	rightWidth := m.width / 5
	leftWidth := m.width - rightWidth - 4
	if m.sidebarHidden() {
		leftWidth = m.width - 2
	}
	rightColStart := leftWidth + 2 // chat pane width including its border

	chatH := m.chatViewport.Height()
	logH := m.logViewport.Height()

	layers := []*lipgloss.Layer{
		lipgloss.NewLayer(m.statusBar()).ID(paneStatus).X(0).Y(0),
		lipgloss.NewLayer(chatRender).ID(paneChat).X(0).Y(1),
		lipgloss.NewLayer(inputRender).ID(paneInput).X(0).Y(1 + chatH + 2),
		lipgloss.NewLayer(m.hintBar()).ID(paneHint).X(0).Y(m.height - 1),
	}
	// Hidden right-column panes get no layer, so mouse hit-testing can
	// never land on them. A lone visible pane starts at the top of the
	// column; otherwise log sits above task as before.
	if m.logVisible() {
		layers = append(layers, lipgloss.NewLayer(logRender).ID(paneLog).X(rightColStart).Y(1))
	}
	if m.taskVisible() {
		taskY := 1
		if m.logVisible() {
			taskY = 1 + logH + 2
		}
		layers = append(layers, lipgloss.NewLayer(taskRender).ID(paneTask).X(rightColStart).Y(taskY))
	}

	// Command / @-file menu overlay renders above the input pane (topmost so
	// it covers the bottom of the chat pane while open).
	inputY := 1 + chatH + 2
	var menu string
	switch {
	case m.commandMenuOpen():
		menu = m.commandMenuView()
	case m.mentionMenuOpen():
		menu = m.mentionMenuView()
	}
	if menu != "" {
		menuH := strings.Count(menu, "\n") + 1
		menuY := inputY - menuH
		if menuY < 1 {
			menuY = 1
		}
		layers = append(layers, lipgloss.NewLayer(menu).ID(paneMenu).X(0).Y(menuY))
	}

	return lipgloss.NewCompositor(layers...)
}

// hintBar renders the single-line footer that surfaces the most commonly used
// shortcuts together with the current focus and status.
func (m *AppModel) hintBar() string {
	focusNames := [...]string{"input", "chat", "log", "task"}
	status := "● " + focusNames[m.focus]
	if m.IsProcessing {
		status += " ⏳ working"
	}
	if n := m.pendingQueue.Len(); n > 0 {
		status += fmt.Sprintf(" · %d queued", n)
	}
	if m.showThinking {
		status += " 💭 thinking"
	}
	hints := ""
	switch m.focus {
	case inputFocus:
		hints = "@ attach · / commands · enter send"
	case chatFocus:
		hints = "up/down scroll · ctrl+t thinking"
	case logFocus:
		hints = "up/down scroll · drag selects"
	case taskFocus:
		hints = "/board manage · tab to move"
	}
	hints += " · tab focus · ctrl+/ help"
	if m.IsProcessing {
		hints = "esc esc interrupt · " + hints
	}
	return hintBarStyle.Render(status + "  │  " + hints)
}

// statusBar renders the header line: model name, context window, usage, thinking level.
// Optional segments drop by priority on narrow terminals so the bar stays
// on one line: budget, cost, then the ctx/usage group. Model and thinking
// level always survive. Widths use lipgloss.Width (display cells); when the
// terminal width is unknown (m.width <= 0) everything renders.
func (m *AppModel) statusBar() string {
	model := "🧠 " + m.modelName
	thinking := "thinking " + m.thinkingStatus()

	// Hidden-pane badge always survives truncation so collapsed layout
	// state stays discoverable.
	keep := []string{}
	if badge := m.paneBadge(); badge != "" {
		keep = append(keep, badge)
	}

	var ctxUsage string
	limit := int64(0)
	if m.modelInfo != nil {
		limit = m.modelInfo.ContextWindow
	}
	if limit > 0 {
		parts := []string{"ctx " + formatTokens(limit)}
		pct, used := m.usagePercent()
		if used > 0 {
			// Context-fill warning glyph at ~80% of the effective budget.
			fillPct, _ := m.sessionFillPercent()
			if fillPct >= 80 {
				parts = append(parts, "⚠")
			}
			parts = append(parts, fmt.Sprintf("%d%% %s", pct, usageBar(pct)))
		}
		ctxUsage = strings.Join(parts, " ")
	}
	costs := m.costParts()

	// candidates lists optional segments lowest-priority first; the join
	// below drops from the front until the bar fits.
	candidates := []string{}
	if n := len(costs); n > 0 && strings.HasPrefix(costs[n-1], "budget ") {
		candidates = append(candidates, costs[n-1])
		costs = costs[:n-1]
	}
	candidates = append(candidates, costs...)
	if ctxUsage != "" {
		candidates = append(candidates, ctxUsage)
	}

	sep := "  │  "
	join := func(optional []string) string {
		parts := []string{model}
		parts = append(parts, keep...)
		for i := len(optional) - 1; i >= 0; i-- {
			parts = append(parts, optional[i])
		}
		return strings.Join(append(parts, thinking), sep)
	}

	budget := m.width - 3 // statusBarStyle pads 1 cell on each side + safety
	full := join(candidates)
	if budget <= 0 || lipgloss.Width(full) <= budget {
		return statusBarStyle.Render(full)
	}
	for len(candidates) > 0 {
		candidates = candidates[1:]
		if bar := join(candidates); lipgloss.Width(bar) <= budget {
			return statusBarStyle.Render(bar)
		}
	}
	return statusBarStyle.Render(join(nil))
}

// costParts renders the FinOps meter for the status bar (FO-004): last-turn
// cost plus the budget fill bar. Empty when FinOps recording is off. Budget
// fill reads the cached counters file (one tiny read), never a ledger scan.
func (m *AppModel) costParts() []string {
	if finops.Active() == nil {
		return nil
	}
	var parts []string
	if m.usage != nil {
		cost, unknown := finops.CostOf(*m.usage)
		if !unknown {
			parts = append(parts, fmt.Sprintf("$%.4g", cost))
		}
	}
	if pct := finops.BudgetPct(); pct > 0 {
		parts = append(parts, fmt.Sprintf("budget %d%% %s", pct, usageBar(pct)))
	}
	return parts
}

// usagePercent returns the context-window usage percentage and used tokens,
// falling back to prompt+candidates when the total is unavailable.
func (m *AppModel) usagePercent() (int, int64) {
	limit := int64(0)
	if m.modelInfo != nil {
		limit = m.modelInfo.ContextWindow
	}
	if limit <= 0 || m.usage == nil {
		return 0, 0
	}
	used := m.usage.TotalTokens()
	pct := int(used * 100 / limit)
	if pct > 100 {
		pct = 100
	}
	return pct, used
}

// sessionFillPercent reports how full the session's in-context history is
// relative to the model's effective input budget (0.9 * window). This drives
// the status-bar warning and the pre-send compaction notice.
func (m *AppModel) sessionFillPercent() (int, int64) {
	var limit int64
	if m.modelInfo != nil {
		limit = util.MaxInputTokens(&util.ModelBudget{ContextWindow: m.modelInfo.ContextWindow, MaxInputTokens: m.modelInfo.MaxInputTokens})
	}
	if limit <= 0 || m.sessionService == nil {
		return 0, 0
	}
	session, err := m.sessionService.GetActiveSession()
	if err != nil || session == nil {
		return 0, 0
	}
	var used int64
	for _, msg := range session.Messages {
		if msg.InContext {
			used += int64(msg.Tokens)
		}
	}
	pct := int(used * 100 / limit)
	if pct > 100 {
		pct = 100
	}
	return pct, used
}

// thinkingStatus renders the thinking level as reported by the provider.
func (m *AppModel) thinkingStatus() string {
	level := m.thinkingLevel
	if m.modelInfo != nil && m.modelInfo.ThinkingLevel != "" {
		level = m.modelInfo.ThinkingLevel
	}
	if m.modelInfo != nil && !m.modelInfo.ThinkingEnabled && level == "" {
		return "off"
	}
	switch {
	case level == "" || strings.EqualFold(level, "on"):
		return "on"
	case strings.EqualFold(level, "off"):
		return "off"
	default:
		return strings.ToLower(level)
	}
}

func formatTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%dK", n/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func usageBar(pct int) string {
	const cells = 10
	filled := pct * cells / 100
	if filled > cells {
		filled = cells
	}
	return strings.Repeat("█", filled) + strings.Repeat("░", cells-filled)
}

// riskBadge renders a colored risk level badge.
func riskBadge(risk string) string {
	switch strings.ToLower(risk) {
	case "high":
		return riskBadgeHigh.Render("HIGH")
	case "medium":
		return riskBadgeMed.Render("MEDIUM")
	case "low":
		return riskBadgeLow.Render("LOW")
	default:
		return riskBadgeUnknown.Render(strings.ToUpper(risk))
	}
}

// approvalModalView renders the approval modal overlay on top of the normal
// TUI. Tool/risk/reason use an aligned grid, the command wraps to the
// modal width and caps at 6 rows (never truncated silently: a +N note
// marks hidden lines), and the key hints stay plain text.
func (m *AppModel) approvalModalView() tea.View {
	if m.pendingApproval == nil {
		return tea.NewView("")
	}
	req := m.pendingApproval.Req
	var b strings.Builder

	b.WriteString(approvalTitleStyle.Render("Command Approval Required"))
	b.WriteString(" ")
	b.WriteString(riskBadge(req.Risk))
	b.WriteString("\n\n")

	label := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("252")).Width(8)
	b.WriteString(label.Render("Tool") + req.Tool + "\n")
	b.WriteString(label.Render("Risk") + riskBadge(req.Risk) + "\n")
	reason := req.Reason
	if req.FlowReason != "" {
		// Flow ask marker (H3): the operator sees that this approval
		// authorizes exactly one flow-scoped call, never a reset.
		reason += " [flow: " + req.FlowReason + "]"
	}
	b.WriteString(label.Render("Reason") + reason + "\n\n")

	b.WriteString("Command:\n")
	// Wrap the command verbatim to the modal width and cap its height so
	// a long command cannot push the approve/deny hints off-screen.
	cmdWidth := m.width - 12
	if cmdWidth > 72 {
		cmdWidth = 72
	}
	if cmdWidth < 20 {
		cmdWidth = 20
	}
	cmdLines := strings.Split(lipgloss.NewStyle().Width(cmdWidth).Render(req.Command), "\n")
	const maxCmdLines = 6
	if len(cmdLines) > maxCmdLines {
		cmdLines = append(cmdLines[:maxCmdLines], fmt.Sprintf("… (+%d more lines)", len(cmdLines)-maxCmdLines))
	}
	b.WriteString(approvalCommandStyle.Render(strings.Join(cmdLines, "\n")) + "\n\n")

	b.WriteString(strings.Repeat("─", 40) + "\n")
	b.WriteString(approvalHintStyle.Render("[y]es approve / [n]o deny / esc deny"))

	box := approvalBoxStyle.Render(b.String())
	v := tea.NewView(lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, box))
	v.MouseMode = tea.MouseModeCellMotion
	v.AltScreen = true
	return v
}

// openHelp shows the shortcut overlay, sizing its scroll viewport to the
// terminal and starting at the top.
func (m *AppModel) openHelp() {
	m.showHelp = true
	m.sizeHelpViewport()
	m.helpViewport.SetContent(m.helpContent())
	m.helpViewport.GotoTop()
	m.helpLoaded = true
}

// sizeHelpViewport fits the help scroll viewport inside the terminal. The
// box keeps a small margin so the overlay reads as a modal; the viewport
// fills the box interior (border + padding excluded).
func (m *AppModel) sizeHelpViewport() {
	if m.helpViewport.Width() == 0 && m.helpViewport.Height() == 0 {
		m.helpViewport = viewport.New()
		m.helpViewport.MouseWheelEnabled = false
	}
	boxW := m.width - 8
	if boxW > 100 {
		boxW = 100
	}
	if boxW < 40 {
		boxW = 40
	}
	boxH := m.height - 5
	if boxH < 9 {
		boxH = 9
	}
	// helpBoxStyle pads 1 row / 2 cols inside a 1-cell border.
	m.helpViewport.SetWidth(boxW - 6)
	m.helpViewport.SetHeight(boxH - 4)
}

// helpContent builds the scrollable help text, wrapping descriptions to
// the viewport width so no horizontal scrolling is ever needed.
func (m *AppModel) helpContent() string {
	var b strings.Builder
	b.WriteString(helpTitleStyle.Render("⌨️  Keyboard Shortcuts"))
	b.WriteString("\n\n")

	sections := []struct {
		title   string
		entries []helpBinding
	}{
		{"Global", []helpBinding{
			{"ctrl+c", "Quit the application"},
			{"esc esc", "Double-press while the agent works to interrupt it (within 2s)"},
			{"esc", "Close the help overlay"},
			{"ctrl+/", "Toggle this help screen"},
			{"?", "Toggle help (when not typing)"},
			{"click pane", "Focus a pane (chat / log / task)"},
			{"tab / shift+tab", "Cycle focus between panes"},
			{"ctrl+t", "Toggle thinking display"},
		}},
		{"Input", []helpBinding{
			{"enter", "Send the message (queued while the agent is busy)"},
			{"shift+enter / ctrl+j", "Insert a newline"},
			{"ctrl+a / ctrl+e", "Jump to line start / end"},
			{"left / right", "Move the cursor"},
			{"ctrl+u", "Clear the input"},
			{"ctrl+v", "Paste text / attach an image from the clipboard"},
			{"@name", "Attach a file (pick from the @ menu)"},
		}},
		{"Slash Commands", []helpBinding{
			{"/board", "Task board: summary, list, new, get, update, done, fail, cancel, delete, archive, claim"},
			{"/mcp", "Manage MCP servers: open the panel, or list / enable / disable / reconnect"},
			{"/compact [focus]", "Summarize the conversation to free context"},
			{"/new", "Start a fresh session"},
			{"/sessions", "Open the session chooser"},
			{"/help", "Show this reference"},
			{"/exit", "Exit hakase"},
			{"/quit", "Exit hakase (alias)"},
		}},
		{"Panels (chat / log / task)", []helpBinding{
			{"up / k", "Scroll toward older content"},
			{"down / j", "Scroll toward newer content"},
			{"pgup / b", "Page up"},
			{"pgdown / f", "Page down"},
			{"u / d", "Half page up / down"},
			{"home / g", "Jump to top"},
			{"end / G", "Jump to bottom"},
			{"mouse wheel", "Scroll the focused pane"},
			{"ctrl+shift+c", "Copy focused pane to clipboard"},
			{"ctrl+l / ctrl+k", "Hide/show the log / task pane"},
			{"ctrl+b", "Hide/show the whole right sidebar"},
		}},
	}

	for _, sec := range sections {
		b.WriteString(helpSectionStyle.Render(sec.title))
		b.WriteString("\n")
		for _, e := range sec.entries {
			// The key column shrinks on narrow viewports so
			// descriptions keep room to wrap.
			keyW := 22
			if m.helpViewport.Width() < 70 {
				keyW = 14
			}
			descW := m.helpViewport.Width() - keyW - 3
			if descW < 20 {
				descW = 20
			}
			wrapped := strings.Split(lipgloss.NewStyle().Width(descW).Render(e.desc), "\n")
			b.WriteString("  ")
			b.WriteString(helpKeyStyle.Width(keyW).Render(e.keys))
			b.WriteString(wrapped[0])
			b.WriteString("\n")
			// Wrapped continuation lines align under the description.
			for _, cont := range wrapped[1:] {
				b.WriteString("  " + strings.Repeat(" ", keyW) + cont + "\n")
			}
		}
		b.WriteString("\n")
	}

	return b.String()
}

// helpView renders the keyboard shortcut overlay: a bordered scroll
// viewport plus a footer naming the scroll and close keys.
func (m *AppModel) helpView() tea.View {
	m.sizeHelpViewport()
	if !m.helpLoaded {
		m.helpViewport.SetContent(m.helpContent())
		m.helpViewport.GotoTop()
		m.helpLoaded = true
	}

	box := helpBoxStyle.Render(m.helpViewport.View())
	footer := helpFooterStyle.Render("up/down · pgup/pgdn scroll · esc to close")
	content := lipgloss.JoinVertical(lipgloss.Center, box, footer)
	v := tea.NewView(lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, content))
	v.MouseMode = tea.MouseModeCellMotion
	v.AltScreen = true
	return v
}

type helpBinding struct {
	keys string
	desc string
}

// launchTurn records a user turn (chat display + session persistence) and
// starts a fresh agent run for it. Used by the mid-run queue drain: queued
// prompts become their own turn after the current run completes.
func (m *AppModel) launchTurn(text string, attached []attachment) {
	content := genai.NewContentFromParts(buildMessageParts(text, attached), genai.RoleUser)
	display := text
	if labels := attachmentLabels(attached); labels != "" {
		display = text + "\n" + labels
	}
	m.chatHistory = append(m.chatHistory, ChatMessage{
		Role:    "user",
		Content: display,
	})
	m.rebuildRenderedLines()
	m.chatScrollOffset = m.maxChatScrollOffset()
	m.renderChatViewport()

	// Persist the user message before the run starts so it lands in the
	// right session even if the agent never completes.
	if m.sessionService != nil {
		tokens := util.EstimateTokens(text)
		refs := make([]session.AttachmentRef, 0, len(attached))
		for _, a := range attached {
			tokens += attachmentTokens(a)
			refs = append(refs, session.AttachmentRef{
				Name:  a.Name,
				Path:  a.Path,
				MIME:  a.MIME,
				Label: a.Label,
			})
		}
		_ = m.sessionService.RecordUsageWithAttachments("user", text, "", tokens, refs)
	}

	// Record where this run's streamed agent messages begin so agentDoneMsg
	// can persist every message the run produces (a run may now emit several:
	// one per thinking block).
	m.streamingThinking = false
	m.showStartupLogo = false
	m.runStartHistoryLen = len(m.chatHistory)
	m.IsProcessing = true
	if SidekickBeginRun != nil {
		SidekickBeginRun()
	}
	go m.runAgentTask(content, session.GenerateTaskID())
}

// utilAttachmentsToRoot converts util.Attachment to root attachment.
func utilAttachmentsToRoot(ua []util.Attachment) []attachment {
	out := make([]attachment, len(ua))
	for i, a := range ua {
		out[i] = attachment{ID: a.ID, Kind: a.Kind, Name: a.Name, Path: a.Path, MIME: a.MIME, Data: a.Data, Label: a.Label}
	}
	return out
}

// attachmentsToUtil converts root attachment to util.Attachment.
func attachmentsToUtil(atts []attachment) []util.Attachment {
	out := make([]util.Attachment, len(atts))
	for i, a := range atts {
		out[i] = util.Attachment{ID: a.ID, Kind: a.Kind, Name: a.Name, Path: a.Path, MIME: a.MIME, Data: a.Data, Label: a.Label}
	}
	return out
}

// mergeQueued joins multiple queued prompts into a single turn: texts joined
// with blank lines, attachments concatenated. Used for the Esc-interrupt
// drain (Codex semantics: all pending steers become one turn).
func MergeQueued(qs []util.QueuedPrompt) (string, []attachment) {
	var texts []string
	var atts []attachment
	for _, q := range qs {
		if strings.TrimSpace(q.Text) != "" {
			texts = append(texts, q.Text)
		}
		atts = append(atts, utilAttachmentsToRoot(q.Attach)...)
	}
	return strings.Join(texts, "\n\n"), atts
}

func (m *AppModel) runAgentTask(content *genai.Content, taskID string) {
	if m.r == nil {
		return
	}
	p := m.program
	msg := content
	util.DebugEvent("user_prompt", "task_id", taskID, "text", hctx.ContentText(content))

	// Wrap the passed context so the degeneration watchdogs can abort the run.
	runCtx, runCancel := context.WithCancel(m.ctx)
	defer runCancel()
	// Tracing run span: the trace root for this turn (tracing off = no-op);
	// ADK's invoke_agent / generate_content / execute_tool spans nest under
	// it. A user interrupt ends the turn completed; provider errors and
	// guard aborts end it failed.
	runCtx, runSpan := tracing.RunSpan(runCtx, tracing.RunParams{Transport: "tui", TaskID: taskID})
	runStatus, runErrMsg := tracing.StatusCompleted, ""
	var lastUsage *finops.UsageRecord
	defer func() { runSpan.EndWithUsage(runStatus, runErrMsg, tuiSpanUsage(lastUsage)) }()
	// Expose the cancel func to the TUI so Esc / Ctrl+C can interrupt.
	m.runCtrl.SetCancel(runCancel)
	defer m.runCtrl.SetCancel(nil)

	guard := hakaseagent.GuardDefaults(CurrentGuard)

	// FinOps pre-turn budget gate (FO-003), mirroring the agentrun driver:
	// block stops before any model spend, warn toasts and continues.
	budgetSession := ""
	if m.sessionService != nil {
		budgetSession = m.sessionService.ActiveSessionID()
	}
	if budget := finops.CheckBudget(budgetSession); budget.Enabled && len(budget.Breached) > 0 {
		if budget.Block {
			denial := budget.Denial()
			for _, scope := range budget.Breached {
				hakaseagent.AuditBudgetBlock(scope, denial, budgetSession)
			}
			runStatus, runErrMsg = tracing.StatusFailed, denial
			if p != nil {
				p.Send(agentLogMsg(denial))
				p.Send(agentDoneMsg{})
			}
			return
		}
		if budget.Warn != "" && p != nil {
			p.Send(agentLogMsg("Budget: " + budget.Warn))
		}
	}
outer:
	for attempt := 0; ; attempt++ {
		var parseErr error
		// Per-pass markers for the pseudo-XML repair below: only this pass's
		// model text is scanned, and only when the pass dispatched no native
		// function call.
		var passText strings.Builder
		sawFunctionCall := false
		for ev, err := range m.r.Run(runCtx, "user-1", taskID, msg, agent.RunConfig{}) {
			if err != nil {
				if hakaseagent.IsToolCallJSONErr(err) && attempt < hakaseagent.MaxToolCallRepairAttempts {
					parseErr = err
					break
				}
				if m.runCtrl.WasInterrupted() {
					// User-initiated interrupt (Esc): not an error, and the
					// agentDoneMsg handler will drain queued messages.
					util.DebugEvent("agent_interrupted", "task_id", taskID)
					break outer
				}
				runStatus, runErrMsg = tracing.StatusFailed, fmt.Sprintf("%v", err)
				if p != nil {
					p.Send(agentLogMsg(fmt.Sprintf("❌ Error: %v", err)))
				}
				util.DebugError("agent_error", "error", fmt.Sprintf("%v", err))
				break outer
			}
			if ev == nil {
				continue
			}
			if ev.UsageMetadata != nil {
				rec := finops.FromGenai(ev.UsageMetadata)
				rec.Reason = finops.ReasonMain
				if rec.Model == "" {
					rec.Model = m.modelName
				}
				lastUsage = &rec
			}
			if ev.Content != nil {
				for _, part := range ev.Content.Parts {
					if part.Text != "" {
						// Degeneration watchdog: run on every non-thought text
						// chunk independent of the TUI plumbing, so a headless
						// run is guarded too.
						if !part.Thought {
							if reason := guard.Feed(part.FunctionCall != nil, part.Text); reason != "" {
								runCancel()
								runStatus, runErrMsg = tracing.StatusFailed, hakaseagent.GuardReasonLog(reason)
								util.DebugError("guard_abort", "reason", reason)
								if p != nil {
									p.Send(agentLogMsg(fmt.Sprintf("⚠ %s", hakaseagent.GuardReasonLog(reason))))
								}
								break outer
							}
						}
					}
					if part.Text != "" && p != nil {
						if part.Thought {
							trimmed := strings.TrimSpace(part.Text)
							if trimmed != "" {
								p.Send(agentStreamMsg{Thinking: trimmed})
							}
						} else {
							passText.WriteString(part.Text)
							p.Send(agentStreamMsg{Content: part.Text})
						}
					}
					if part.Text != "" {
						util.DebugEvent("agent_text", "thought", part.Thought, "text", part.Text)
					}
					if part.FunctionCall != nil && p != nil {
						p.Send(
							agentLogMsg(
								fmt.Sprintf(
									"🛠️ Call: %s(%v)",
									part.FunctionCall.Name,
									part.FunctionCall.Args,
								),
							),
						)
					}
					if part.FunctionCall != nil {
						sawFunctionCall = true
						util.DebugEvent("agent_tool_call", "tool", part.FunctionCall.Name, "args", part.FunctionCall.Args)
					}
					if part.FunctionResponse != nil && p != nil {
						p.Send(agentLogMsg(fmt.Sprintf("📥 Response: %s", part.FunctionResponse.Name)))
					}
					if part.FunctionResponse != nil {
						util.DebugEvent("agent_tool_response", "tool", part.FunctionResponse.Name, "response", part.FunctionResponse.Response)
					}
				}
			}
		}
		if parseErr != nil {
			util.DebugWarn("tool_call_repair", "task_id", taskID, "attempt", attempt+1, "error", parseErr)
			msg = hakaseagent.ToolCallRepairMessage(parseErr, attempt)
			continue
		}
		// Pseudo-XML tool call: the model wrote a <tool_call> block instead
		// of dispatching a native function call, so nothing executed and the
		// raw markup is the visible answer. Re-enter with a corrective
		// message under the same attempt budget as the JSON repair.
		if !sawFunctionCall && attempt < hakaseagent.MaxToolCallRepairAttempts &&
			hakaseagent.ContainsPseudoToolCall(passText.String()) {
			util.DebugWarn("pseudo_tool_call_repair", "task_id", taskID, "attempt", attempt+1)
			msg = hakaseagent.PseudoToolCallRepairMessage(attempt)
			continue
		}
		break
	}

	if p != nil {
		p.Send(agentStreamMsg{})
		if lastUsage != nil {
			// Per-turn cache telemetry (PC-007) and the once-per-session
			// implicit-cache guard, keyed on the active session (an empty
			// key disables the guard, matching the shared contract).
			if line, ok := finops.CacheReadLine(*lastUsage); ok {
				util.DebugEvent("cache_read", "line", line)
			}
			if ok, msg := finops.CacheWarn(m.sessionService.ActiveSessionID(), *lastUsage, tuiCacheRatio(), finops.EndpointKind()); ok {
				p.Send(agentLogMsg(msg))
			}
			util.DebugEvent("usage", "prompt_tokens", lastUsage.Prompt, "candidates_tokens", lastUsage.Candidates, "cached_tokens", lastUsage.Cached, "thoughts_tokens", lastUsage.Thoughts, "tool_use_tokens", lastUsage.ToolUse, "total_tokens", lastUsage.Total)
			p.Send(UsageUpdateMsg{Usage: lastUsage})
		}
		util.DebugEvent("agent_done", "task_id", taskID)
		p.Send(agentDoneMsg{})
	}
}

// tuiCacheRatio returns the active prompt-cache guard threshold (0 = off).
func tuiCacheRatio() float64 {
	if s := finops.Active(); s != nil {
		return s.Budgets.CacheWarnRatio
	}
	return 0
}

// tuiSpanUsage converts the turn usage record to span attributes (FO-005).
func tuiSpanUsage(lastUsage *finops.UsageRecord) tracing.Usage {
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

// newSession clears the active session and starts fresh.
func (m *AppModel) newSession() tea.Cmd {
	if m.sessionService == nil {
		return nil
	}
	m.sessionService.ClearActiveSession()
	m.chatHistory = make([]ChatMessage, 0)
	m.showStartupLogo = false
	m.streamingThinking = false
	m.runStartHistoryLen = 0
	m.attachments = nil
	m.rebuildRenderedLines()
	m.chatScrollOffset = 0
	m.renderChatViewport()
	m.AppendLog("New session started")
	return nil
}

// compactSession manually compacts the active session's history: the
// deterministic snip runs immediately (archives everything but the last 2
// turns) and an async LLM summary condenses the surviving transcript,
// optionally focused by the /compact [focus] args. Reports the in-context
// fill percentage before and after the snip.
func (m *AppModel) compactSession(focus string) tea.Cmd {
	if m.sessionService == nil || CurrentHistoryBuilder == nil {
		m.AppendLog("⚠ compaction unavailable")
		return nil
	}
	session, err := m.sessionService.GetActiveSession()
	if err != nil {
		m.AppendLog("⚠ compaction failed: " + err.Error())
		return nil
	}
	if session == nil || len(session.Messages) == 0 {
		m.AppendLog("nothing to compact")
		return nil
	}
	before, _ := m.sessionFillPercent()

	// Deterministic snip: archive oldest messages, keep the last 2 turns.
	CurrentHistoryBuilder.StageBSnip(session, nil, 0, 8000, 0)

	// Async LLM summarization of the surviving transcript (falls back to the
	// deterministic snip on failure).
	CurrentHistoryBuilder.ScheduleSummarize(session.ID, focus)

	after, _ := m.sessionFillPercent()
	m.AppendLog(fmt.Sprintf("compacted: %d%% -> %d%% (summary generating)", before, after))
	return nil
}

// toggleSessionList opens or closes the session list modal.
func (m *AppModel) toggleSessionList() tea.Cmd {
	if m.showSessionList {
		m.showSessionList = false
		m.sessionListFilter = ""
		return nil
	}
	m.showSessionList = true
	m.showMCPList = false // modals are mutually exclusive
	m.sessionListIndex = 0
	m.sessionListFilter = ""
	m.sessionSearchText = make(map[string]string)
	if m.sessionService != nil {
		summaries, err := m.sessionService.ListSessions()
		if err == nil {
			m.sessionListSessions = summaries
		}
	}
	m.filterSessionList()
	return tickChooser()
}

// filterSessionList filters the session list by the current filter text.
func (m *AppModel) filterSessionList() {
	filter := strings.ToLower(m.sessionListFilter)
	var filtered []session.SessionSummary
	for _, s := range m.sessionListSessions {
		if filter == "" || m.sessionMatchesFilter(s, filter) {
			filtered = append(filtered, s)
		}
	}
	m.sessionListFiltered = filtered
	if m.sessionListIndex >= len(filtered) {
		m.sessionListIndex = len(filtered) - 1
		if m.sessionListIndex < 0 {
			m.sessionListIndex = 0
		}
	}
}

// sessionMatchesFilter reports whether the chooser filter matches the
// session's title, rolling description, or message content. Message text is
// loaded lazily and cached for the lifetime of one chooser opening, so a
// conversation can be found by something said in it, not just its title.
func (m *AppModel) sessionMatchesFilter(s session.SessionSummary, filter string) bool {
	if strings.Contains(strings.ToLower(s.Title), filter) ||
		strings.Contains(strings.ToLower(s.Description), filter) {
		return true
	}
	text, ok := m.sessionSearchText[s.ID]
	if !ok {
		text = m.loadSessionSearchText(s.ID)
		if m.sessionSearchText == nil {
			m.sessionSearchText = make(map[string]string)
		}
		m.sessionSearchText[s.ID] = text
	}
	return strings.Contains(text, filter)
}

// loadSessionSearchText returns the lowercased content+thinking of every
// message in the session, or "" when the session cannot be read. The store is
// local files, so this is a one-time read per session per chooser opening.
func (m *AppModel) loadSessionSearchText(id string) string {
	if m.sessionService == nil {
		return ""
	}
	sess, err := m.sessionService.Store().Load(id)
	if err != nil {
		return ""
	}
	var b strings.Builder
	for i := range sess.Messages {
		b.WriteString(strings.ToLower(sess.Messages[i].Content))
		b.WriteByte('\n')
		b.WriteString(strings.ToLower(sess.Messages[i].Thinking))
		b.WriteByte('\n')
	}
	return b.String()
}

// handleSessionListKey handles key presses within the session list modal.
func (m *AppModel) handleSessionListKey(key string) tea.Cmd {
	switch key {
	case "esc", "q":
		m.showSessionList = false
		m.sessionListFilter = ""
		return nil
	case "enter":
		if len(m.sessionListFiltered) > 0 && m.sessionListIndex < len(m.sessionListFiltered) {
			id := m.sessionListFiltered[m.sessionListIndex].ID
			m.showSessionList = false
			m.sessionListFilter = ""
			return m.switchToSession(id)
		}
		return nil
	case "up", "k":
		if m.sessionListIndex > 0 {
			m.sessionListIndex--
		}
		return nil
	case "down", "j":
		if m.sessionListIndex < len(m.sessionListFiltered)-1 {
			m.sessionListIndex++
		}
		return nil
	case "pgup":
		m.sessionListIndex -= m.sessionVisibleRows()
		if m.sessionListIndex < 0 {
			m.sessionListIndex = 0
		}
		return nil
	case "pgdown":
		m.sessionListIndex += m.sessionVisibleRows()
		if m.sessionListIndex > len(m.sessionListFiltered)-1 {
			m.sessionListIndex = len(m.sessionListFiltered) - 1
		}
		if m.sessionListIndex < 0 {
			m.sessionListIndex = 0
		}
		return nil
	case "home":
		m.sessionListIndex = 0
		return nil
	case "end":
		m.sessionListIndex = len(m.sessionListFiltered) - 1
		if m.sessionListIndex < 0 {
			m.sessionListIndex = 0
		}
		return nil
	case "d":
		if len(m.sessionListFiltered) > 0 && m.sessionListIndex < len(m.sessionListFiltered) {
			id := m.sessionListFiltered[m.sessionListIndex].ID
			m.showSessionList = false
			m.sessionListFilter = ""
			return m.deleteSessionConfirm(id)
		}
		return nil
	case "a":
		if len(m.sessionListFiltered) > 0 && m.sessionListIndex < len(m.sessionListFiltered) {
			id := m.sessionListFiltered[m.sessionListIndex].ID
			m.showSessionList = false
			m.sessionListFilter = ""
			return m.archiveSessionToggle(id)
		}
		return nil
	}
	if len(key) == 1 && !strings.HasPrefix(key, "ctrl+") {
		m.sessionListFilter += key
		m.sessionListIndex = 0
		m.filterSessionList()
		return nil
	}
	if key == "backspace" || key == "ctrl+h" {
		if len(m.sessionListFilter) > 0 {
			m.sessionListFilter = m.sessionListFilter[:len(m.sessionListFilter)-1]
			m.sessionListIndex = 0
			m.filterSessionList()
		}
		return nil
	}
	return nil
}

// switchToSession switches the active session to the one with the given ID.
func (m *AppModel) switchToSession(id string) tea.Cmd {
	if m.sessionService == nil {
		return nil
	}
	if err := m.sessionService.SetActiveSession(id); err != nil {
		m.AppendLog("Error switching session: " + err.Error())
		return nil
	}
	session, err := m.sessionService.GetActiveSession()
	if err != nil {
		m.AppendLog("Error loading session: " + err.Error())
		return nil
	}
	if session == nil {
		return nil
	}
	m.loadSessionIntoView(session)
	m.AppendLog("Resumed session: " + session.Title)
	return nil
}

// loadSessionIntoView replaces the chat pane with the given session's
// messages and resets the per-run bookkeeping so the next run does not
// re-persist history it did not produce.
func (m *AppModel) loadSessionIntoView(session *session.Session) {
	m.chatHistory = make([]ChatMessage, 0, len(session.Messages))
	for _, msg := range session.Messages {
		cm := ChatMessage{Role: msg.Role, Content: msg.Content, Thinking: msg.Thinking}
		if len(msg.Attachments) > 0 {
			var labels []string
			for _, att := range msg.Attachments {
				if att.Label != "" {
					labels = append(labels, att.Label)
				}
			}
			if len(labels) > 0 {
				cm.Content += "\n" + strings.Join(labels, " ")
			}
		}
		m.chatHistory = append(m.chatHistory, cm)
	}
	m.streamingThinking = false
	m.showStartupLogo = false
	m.runStartHistoryLen = len(m.chatHistory)
	m.attachments = nil
	m.rebuildRenderedLines()
	m.chatScrollOffset = m.maxChatScrollOffset()
	m.renderChatViewport()
}

// ResumeActiveSession loads the already-active session into the chat view.
// The launch path (--continue/--resume) selects the session before the model
// exists, so without this the TUI appends to a conversation that is invisible
// on screen. Returns the resumed session, nil when there is none.
func (m *AppModel) ResumeActiveSession() *session.Session {
	if m.sessionService == nil {
		return nil
	}
	sess, err := m.sessionService.GetActiveSession()
	if err != nil || sess == nil {
		return nil
	}
	m.loadSessionIntoView(sess)
	return sess
}

// deleteSessionConfirm deletes a session by ID.
func (m *AppModel) deleteSessionConfirm(id string) tea.Cmd {
	if m.sessionService == nil {
		return nil
	}
	summaries, err := m.sessionService.ListSessions()
	if err == nil {
		for _, s := range summaries {
			if s.ID == id {
				if err := m.sessionService.DeleteSession(id); err != nil {
					m.AppendLog("Error deleting session: " + err.Error())
				} else {
					m.AppendLog("Deleted session: " + s.Title)
					m.refreshSessionList()
				}
				return nil
			}
		}
	}
	m.AppendLog("Session not found for deletion.")
	return nil
}

// archiveSessionToggle archives or unarchives a session.
func (m *AppModel) archiveSessionToggle(id string) tea.Cmd {
	if m.sessionService == nil {
		return nil
	}
	summaries, err := m.sessionService.ListSessions()
	if err == nil {
		for _, s := range summaries {
			if s.ID == id {
				if err := m.sessionService.ArchiveSession(id); err != nil {
					m.AppendLog("Error archiving session: " + err.Error())
				} else {
					m.AppendLog("Archived session: " + s.Title)
					m.refreshSessionList()
				}
				return nil
			}
		}
	}
	archived, err := m.sessionService.ListArchivedSessions()
	if err == nil {
		for _, s := range archived {
			if s.ID == id {
				if err := m.sessionService.UnarchiveSession(id); err != nil {
					m.AppendLog("Error unarchiving session: " + err.Error())
				} else {
					m.AppendLog("Unarchived session: " + s.Title)
					m.refreshSessionList()
				}
				return nil
			}
		}
	}
	m.AppendLog("Session not found for archive toggle.")
	return nil
}

// refreshSessionList reloads the session list from the store.
func (m *AppModel) refreshSessionList() {
	if m.sessionService == nil {
		return
	}
	summaries, err := m.sessionService.ListSessions()
	if err == nil {
		m.sessionListSessions = summaries
		m.filterSessionList()
	}
}

// sessionVisibleRows is the number of session rows the chooser modal
// shows at once. The list windows over the filtered sessions and always
// contains the selected index, so long lists scroll instead of clipping.
func (m *AppModel) sessionVisibleRows() int {
	rows := m.height - 14 // modal margins + title/filter/divider + footer
	if rows < 3 {
		rows = 3
	}
	if rows > 12 {
		rows = 12
	}
	return rows
}

// sessionModalView renders the session chooser as a centered modal: a
// bordered box with the selected row highlighted, windowed scrolling
// that follows the cursor, and titles truncated to the box width.
func (m *AppModel) sessionModalView() tea.View {
	boxW := m.width - 4
	if boxW > 72 {
		boxW = 72
	}
	if boxW < 30 {
		boxW = 30
	}
	innerW := boxW - 6 // border + padding on both sides

	filtered := m.sessionListFiltered
	var activeID string
	if m.sessionService != nil {
		activeID = m.sessionService.ActiveSessionID()
	}

	var b strings.Builder
	b.WriteString(chooserTitleStyle.Render(fmt.Sprintf("Sessions (%d)", len(filtered))))
	b.WriteString("\n")
	b.WriteString("Filter: " + m.sessionListFilter + "_")
	b.WriteString("\n")
	b.WriteString(strings.Repeat("─", innerW))
	b.WriteString("\n")

	if len(filtered) == 0 {
		b.WriteString("  (no sessions)\n")
	} else {
		rows := m.sessionVisibleRows()
		start := m.sessionListIndex - rows + 1
		if start < 0 {
			start = 0
		}
		if maxStart := len(filtered) - rows; maxStart > 0 && start > maxStart {
			start = maxStart
		}
		if start > m.sessionListIndex {
			start = m.sessionListIndex
		}
		for i := start; i < len(filtered) && i < start+rows; i++ {
			s := filtered[i]
			suffix := ""
			if s.ID == activeID && activeID != "" {
				suffix += " ●"
			}
			if s.Archived {
				suffix += " [archived]"
			}
			title := truncateRunes(s.Title, innerW-2-lipgloss.Width(suffix))
			row := "> " + title + suffix
			if i != m.sessionListIndex {
				row = "  " + title + suffix
			}
			if pad := innerW - lipgloss.Width(row); pad > 0 {
				row += strings.Repeat(" ", pad)
			}
			if i == m.sessionListIndex {
				row = highlightStyle.Render(row)
			}
			b.WriteString(row + "\n")
		}
		if len(filtered) > rows {
			b.WriteString(fmt.Sprintf("… %d of %d (scroll for more)\n", rows, len(filtered)))
		}
	}

	box := chooserBoxStyle.Render(b.String())
	footer := helpFooterStyle.Render("↑↓ move · pgup/pgdn jump · enter open · d delete · a archive · esc close")
	content := lipgloss.JoinVertical(lipgloss.Center, box, footer)
	v := tea.NewView(lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, content))
	v.MouseMode = tea.MouseModeCellMotion
	v.AltScreen = true
	return v
}

// renderSelectionPane re-renders the currently selected pane so the selection
// highlight reflects the latest start/end lines. Called on click, drag, and
// release to keep the highlight live and to clear it once copying is done.
func (m *AppModel) renderSelectionPane() {
	switch m.selectionPane {
	case chatFocus:
		m.renderChatViewport()
	case logFocus:
		m.logViewport.SetContentLines(m.highlightLines(m.logLines, 0))
	case taskFocus:
		m.taskViewport.SetContent(strings.Join(m.highlightLines(m.taskLines, 0), "\n"))
	}
}

// highlightLines wraps lines within the active selection range with
// a highlight background style. The visibleStart parameter is the
// content index of the first visible line so the method can map
// viewport-relative indices to content indices.
func (m *AppModel) highlightLines(lines []string, visibleStart int) []string {
	if !m.selectionActive || m.selectionStartLine == m.selectionEndLine {
		return lines
	}

	start, end := m.selectionStartLine, m.selectionEndLine
	if start > end {
		start, end = end, start
	}

	result := make([]string, len(lines))
	for i, line := range lines {
		contentIdx := visibleStart + i
		if contentIdx >= start && contentIdx <= end {
			result[i] = highlightStyle.Render(line)
		} else {
			result[i] = line
		}
	}
	return result
}

// mouseYToContentLine maps a screen Y coordinate to a line index within the
// selected pane's content. Returns -1 if the coordinate is above the pane.
// Dragging past the bottom edge clamps to the last line so a drag-to-select
// that overshoots still selects through the end.
//
// Screen layout (rows, 0-indexed):
//
//	0            status bar
//	1            chat/log top border
//	2 ..         chat/log content
//	logH+2       log bottom border
//	logH+3       task top border
//	logH+4 ..    task content
func (m *AppModel) mouseYToContentLine(y int) int {
	switch m.selectionPane {
	case chatFocus:
		row := y - 2 // skip status bar + chat top border
		if row < 0 {
			return -1
		}
		if row >= m.chatViewport.Height() {
			row = m.chatViewport.Height() - 1
		}
		return clampLine(row+m.chatScrollOffset, len(m.renderedLines))
	case logFocus:
		if !m.logVisible() {
			return -1
		}
		row := y - 2
		if row < 0 {
			return -1
		}
		// Subtract 2 for top/bottom borders to get content rows.
		contentH := m.logViewport.Height() - 2
		if contentH < 0 {
			contentH = 0
		}
		if row >= contentH {
			row = contentH - 1
		}
		return clampLine(row, len(m.logLines))
	case taskFocus:
		if !m.taskVisible() {
			return -1
		}
		// The task pane starts below the log pane when both are visible,
		// otherwise at the top of the right column.
		taskContentStart := 2 // task top border + 1
		if m.logVisible() {
			taskContentStart = m.logViewport.Height() + 4 // status + log pane + task top border
		}
		row := y - taskContentStart
		if row < 0 {
			return -1
		}
		// Subtract 2 for top/bottom borders to get content rows.
		contentH := m.taskViewport.Height() - 2
		if contentH < 0 {
			contentH = 0
		}
		if row >= contentH {
			row = contentH - 1
		}
		return clampLine(row, len(m.taskLines))
	default:
		return -1
	}
}

// clampLine clamps idx into [0, n-1], returning -1 when there is no content.
func clampLine(idx, n int) int {
	if n <= 0 {
		return -1
	}
	if idx < 0 {
		return 0
	}
	if idx >= n {
		return n - 1
	}
	return idx
}

// copySelection copies the currently selected lines in the focused pane
// to the system clipboard, stripping ANSI escape sequences.
func (m *AppModel) copySelection() {
	if m.selectionStartLine < 0 || m.selectionEndLine < 0 {
		return
	}
	if m.selectionStartLine == m.selectionEndLine {
		return
	}

	start, end := m.selectionStartLine, m.selectionEndLine
	if start > end {
		start, end = end, start
	}

	var lines []string
	switch m.selectionPane {
	case chatFocus:
		if start < 0 {
			start = 0
		}
		if end >= len(m.renderedLines) {
			end = len(m.renderedLines) - 1
		}
		if start > end {
			return
		}
		lines = m.renderedLines[start : end+1]
	case logFocus:
		if start < 0 {
			start = 0
		}
		if end >= len(m.logLines) {
			end = len(m.logLines) - 1
		}
		if start > end {
			return
		}
		lines = m.logLines[start : end+1]
	case taskFocus:
		if start < 0 {
			start = 0
		}
		if end >= len(m.taskLines) {
			end = len(m.taskLines) - 1
		}
		if start > end {
			return
		}
		lines = m.taskLines[start : end+1]
	default:
		return
	}

	text := strings.Join(lines, "\n")
	text = ansi.Strip(text)
	if text == "" {
		return
	}
	_ = copyToClipboard(text)
}

// waitForApproval blocks on the response channel until the user answers or the
// expiry timer fires. Returns false (auto-deny) on expiry. Extracted so the
// select logic is unit-testable without a tea.Program.
func waitForApproval(ctx context.Context, resp chan bool, expiry time.Duration) bool {
	select {
	case ok := <-resp:
		return ok
	case <-ctx.Done():
		return false
	case <-time.After(expiry):
		return false
	}
}
