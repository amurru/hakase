package acp

import (
	"encoding/json"
	"strings"
	"sync"

	"amurru/hakase/internal/interfaces"
)

// session/update wire shapes. The update object is flat: the sessionUpdate
// discriminator picks the variant, and the optional fields of that variant
// ride alongside (omitted when they do not apply).
type sessionUpdateParams struct {
	SessionID string        `json:"sessionId"`
	Update    sessionUpdate `json:"update"`
}

type sessionUpdate struct {
	SessionUpdate string        `json:"sessionUpdate"`
	Content       *contentBlock `json:"content,omitempty"`
	MessageID     string        `json:"messageId,omitempty"`

	// tool_call / tool_call_update fields.
	ToolCallID string          `json:"toolCallId,omitempty"`
	Title      string          `json:"title,omitempty"`
	Name       string          `json:"name,omitempty"`
	Kind       string          `json:"kind,omitempty"`
	Status     string          `json:"status,omitempty"`
	RawOutput  json.RawMessage `json:"rawOutput,omitempty"`
}

// ACP tool call statuses and kinds (subset the sink emits).
const (
	toolStatusPending   = "pending"
	toolStatusCompleted = "completed"
	toolStatusFailed    = "failed"
)

// turnSink adapts agentrun.EventSink to session/update notifications on one
// ACP connection. It is created per prompt turn: stream deltas become
// agent_message_chunk / agent_thought_chunk, graph events become tool_call /
// tool_call_update, and terminal failures ("Error: " lines and failed root
// agent_end events, including pre-turn budget blocks) are captured so the
// prompt handler can fail the request. OnUsage and OnDone have no ACP
// equivalent and are accepted as no-ops.
//
// The driver persists a turn's streamed answer (and its thinking) as one
// message each, so every chunk of a turn shares one stable messageId: ACP
// treats a changed id as the start of a new message, and per-chunk ids would
// split one answer into many on the client.
type turnSink struct {
	conn      *Conn
	sessionID string
	log       LogFunc
	answerID  string
	thoughtID string

	mu  sync.Mutex
	err string
}

func newTurnSink(c *Conn, sessionID string, log LogFunc) *turnSink {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		sid = "session"
	}
	return &turnSink{
		conn:      c,
		sessionID: sessionID,
		log:       log,
		answerID:  "msg_answer_" + sid + "_turn",
		thoughtID: "msg_thought_" + sid + "_turn",
	}
}

// errLine returns the captured driver error line, if any.
func (s *turnSink) errLine() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// captureError records the first terminal failure of the turn.
func (s *turnSink) captureError(msg string) {
	if msg == "" {
		return
	}
	s.mu.Lock()
	if s.err == "" {
		s.err = msg
	}
	s.mu.Unlock()
}

func (s *turnSink) OnStream(sessionID, content, thinking string) {
	if content != "" {
		s.emit(sessionUpdate{
			SessionUpdate: "agent_message_chunk",
			MessageID:     s.answerID,
			Content:       &contentBlock{Type: "text", Text: content},
		})
	}
	if thinking != "" {
		s.emit(sessionUpdate{
			SessionUpdate: "agent_thought_chunk",
			MessageID:     s.thoughtID,
			Content:       &contentBlock{Type: "text", Text: thinking},
		})
	}
}

func (s *turnSink) OnLog(sessionID, line string) {
	// The driver marks failures with an "Error: " line (keep in step with
	// agentrun.go and run.go's runErrorPrefix), and a blocking FinOps
	// budget with its "budget block: " denial (finops.BudgetStatus.Denial).
	// The prompt handler maps a captured failure to the request's JSON-RPC
	// error. Other activity lines are already represented as tool_call
	// updates.
	switch {
	case strings.HasPrefix(line, "Error: "):
		s.captureError(strings.TrimPrefix(line, "Error: "))
	case strings.HasPrefix(line, "budget block: "):
		s.captureError(line)
	}
}

func (s *turnSink) OnUsage(sessionID string, tokens, cached, percent int, costUSD float64, budgetPct int) {
	// No ACP equivalent for v1; usage persists to the FinOps ledger in the
	// driver regardless.
}

func (s *turnSink) OnDone(sessionID string) {
	// The session/prompt response ends the turn; no notification needed.
}

func (s *turnSink) OnGraphEvent(sessionID string, ev interfaces.GraphEvent) {
	switch ev.Type {
	case interfaces.GraphToolStart:
		s.emit(sessionUpdate{
			SessionUpdate: "tool_call",
			ToolCallID:    ev.CallID,
			Title:         toolTitle(ev),
			Name:          ev.Tool,
			Kind:          toolKind(ev.Tool),
			Status:        toolStatusPending,
		})
	case interfaces.GraphToolEnd:
		upd := sessionUpdate{
			SessionUpdate: "tool_call_update",
			ToolCallID:    ev.CallID,
			Status:        toolStatusCompleted,
		}
		if !ev.OK {
			upd.Status = toolStatusFailed
		}
		if ev.Result != "" {
			if json.Valid([]byte(ev.Result)) {
				upd.RawOutput = json.RawMessage(ev.Result)
			} else {
				upd.RawOutput, _ = json.Marshal(ev.Result)
			}
		}
		s.emit(upd)
	case interfaces.GraphAgentEnd:
		// A failed root agent_end (e.g. a mid-run budget block) is the
		// turn's terminal state; without capturing it the prompt would
		// answer end_turn with no content and no explanation.
		if ev.Status != interfaces.GraphStatusCompleted && ev.Error != "" {
			s.captureError(ev.Error)
		}
	}
}

// emit writes one session/update notification; a write failure is logged,
// never raised (the run continues, only the live view is lost).
func (s *turnSink) emit(update sessionUpdate) {
	if s.conn == nil {
		return
	}
	if err := s.conn.Notify("session/update", sessionUpdateParams{
		SessionID: s.sessionID,
		Update:    update,
	}); err != nil {
		s.log("acp: session/update for %s failed: %v", s.sessionID, err)
	}
}

// toolTitle renders the user-facing title of a tool call.
func toolTitle(ev interfaces.GraphEvent) string {
	title := ev.Tool
	if title == "" {
		title = "Working"
	}
	return title
}

// toolKind maps a hakase tool name to an ACP ToolKind for icon selection.
func toolKind(name string) string {
	n := strings.ToLower(name)
	switch {
	case strings.Contains(n, "exec"), strings.Contains(n, "python"), strings.Contains(n, "run"):
		return "execute"
	case strings.Contains(n, "edit"), strings.Contains(n, "write"), strings.Contains(n, "patch"):
		return "edit"
	case strings.Contains(n, "delete"), strings.Contains(n, "remove"):
		return "delete"
	case strings.Contains(n, "move"), strings.Contains(n, "rename"):
		return "move"
	case strings.Contains(n, "search"), strings.Contains(n, "find"), strings.Contains(n, "grep"):
		return "search"
	case strings.Contains(n, "read"), strings.Contains(n, "list"), strings.Contains(n, "show"):
		return "read"
	case strings.Contains(n, "fetch"), strings.Contains(n, "web"), strings.Contains(n, "url"):
		return "fetch"
	default:
		return "other"
	}
}
