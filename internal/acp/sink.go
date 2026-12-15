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
// tool_call_update, and the driver's "Error: " line is captured so the prompt
// handler can fail the request. OnUsage and OnDone have no ACP equivalent and
// are accepted as no-ops.
type turnSink struct {
	conn      *Conn
	sessionID string
	log       LogFunc

	mu     sync.Mutex
	msgSeq int
	err    string
}

func newTurnSink(c *Conn, sessionID string, log LogFunc) *turnSink {
	return &turnSink{conn: c, sessionID: sessionID, log: log}
}

// errLine returns the captured driver error line, if any.
func (s *turnSink) errLine() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// nextMessageID mints a per-turn message id: a changed id starts a new
// message on the client side.
func (s *turnSink) nextMessageID(kind string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.msgSeq++
	return "msg_" + kind + "_" + strings.TrimSpace(s.sessionID) + "_" + itoa(s.msgSeq)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func (s *turnSink) OnStream(sessionID, content, thinking string) {
	if content != "" {
		s.emit(sessionUpdate{
			SessionUpdate: "agent_message_chunk",
			MessageID:     s.nextMessageID("answer"),
			Content:       &contentBlock{Type: "text", Text: content},
		})
	}
	if thinking != "" {
		s.emit(sessionUpdate{
			SessionUpdate: "agent_thought_chunk",
			MessageID:     s.nextMessageID("thought"),
			Content:       &contentBlock{Type: "text", Text: thinking},
		})
	}
}

func (s *turnSink) OnLog(sessionID, line string) {
	// The driver marks failures with an "Error: " line (keep in step with
	// agentrun.go and run.go's runErrorPrefix); the prompt handler maps it
	// to the request's JSON-RPC error. Other activity lines are already
	// represented as tool_call updates.
	if strings.HasPrefix(line, "Error: ") {
		s.mu.Lock()
		if s.err == "" {
			s.err = strings.TrimPrefix(line, "Error: ")
		}
		s.mu.Unlock()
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
