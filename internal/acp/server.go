package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"amurru/hakase/internal/agentrun"
	"amurru/hakase/internal/project"
	"amurru/hakase/internal/registry"
	hakasesession "amurru/hakase/internal/session"

	"google.golang.org/genai"
)

// acpProtocolVersion is the ACP v1 protocol version hakase speaks.
const acpProtocolVersion = 1

// TurnRunner is the slice of agentrun.Driver the ACP surface needs; tests
// substitute a fake without a model.
type TurnRunner interface {
	RunTurn(ctx context.Context, sessionID string, content *genai.Content, sink agentrun.EventSink)
}

// Deps wires the ACP server to the agent stack. Runner and Sessions are
// required; Name/Version default to "hakase"/"dev".
type Deps struct {
	Runner   TurnRunner
	Sessions *hakasesession.SessionService
	Log      LogFunc
	Name     string
	Version  string
}

// ClientCapabilities is the subset of the client's initialize capabilities
// the agent acts on. Everything optional we use is represented as a pointer:
// present and non-null means advertised (ACP requires explicit advertising,
// notably for each elicitation mode).
type ClientCapabilities struct {
	FS struct {
		ReadTextFile  bool `json:"readTextFile"`
		WriteTextFile bool `json:"writeTextFile"`
	} `json:"fs"`
	Terminal    bool             `json:"terminal"`
	Elicitation *elicitationCaps `json:"elicitation"`
}

// elicitationCaps mirrors clientCapabilities.elicitation: each supported mode
// must be explicitly present and non-null.
type elicitationCaps struct {
	Form *struct{} `json:"form"`
	URL  *struct{} `json:"url"`
}

// SupportsFormElicitation reports whether the client advertised form mode,
// the only mode the clarify gate uses.
func (c ClientCapabilities) SupportsFormElicitation() bool {
	return c.Elicitation != nil && c.Elicitation.Form != nil
}

// acpSession is one editor-hosted conversation: the hakase session id doubles
// as the ACP session id, and cwd pins the run context to the editor checkout.
type acpSession struct {
	id  string
	cwd string
}

// Server is the agent side of one ACP connection. It implements the ACP v1
// agent methods and turns gate asks into outbound client requests.
type Server struct {
	deps Deps
	log  LogFunc

	mu          sync.Mutex
	conn        *Conn
	initialized bool
	client      ClientCapabilities
	sessions    map[string]*acpSession
	runs        map[string]context.CancelFunc
	busy        map[string]bool
	gateCounter int
}

// NewServer builds the agent-side server.
func NewServer(deps Deps) *Server {
	if deps.Log == nil {
		deps.Log = func(string, ...any) {}
	}
	if deps.Name == "" {
		deps.Name = "hakase"
	}
	if deps.Version == "" {
		deps.Version = "dev"
	}
	return &Server{
		deps:     deps,
		log:      deps.Log,
		sessions: map[string]*acpSession{},
		runs:     map[string]context.CancelFunc{},
		busy:     map[string]bool{},
	}
}

// SetConn attaches the connection whose outbound side the server uses for
// session/update notifications. Must be called before Serve.
func (s *Server) SetConn(c *Conn) {
	s.mu.Lock()
	s.conn = c
	s.mu.Unlock()
}

// SetRunner attaches the turn driver after agent.SetupRunner. Must be called
// before the first session/prompt.
func (s *Server) SetRunner(r TurnRunner) {
	s.deps.Runner = r
}

// ClientCapabilities returns the capabilities the client advertised during
// initialize; the gates consult it before using optional client methods.
func (s *Server) ClientCapabilities() ClientCapabilities {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client
}

// agentCapabilities is the initialize response's agentCapabilities object.
type agentCapabilities struct {
	LoadSession        bool               `json:"loadSession"`
	PromptCapabilities promptCapabilities `json:"promptCapabilities"`
	MCPCapabilities    mcpCapabilities    `json:"mcpCapabilities"`
	SessionCaps        sessionCaps        `json:"sessionCapabilities"`
}

// promptCapabilities advertises which ContentBlock variants session/prompt
// accepts. hakase v1 reads text, resource (text form) and resource_link.
type promptCapabilities struct {
	Audio           bool `json:"audio"`
	EmbeddedContext bool `json:"embeddedContext"`
	Image           bool `json:"image"`
}

// mcpCapabilities advertises which MCP server transports session/new accepts.
type mcpCapabilities struct {
	HTTP bool `json:"http"`
	SSE  bool `json:"sse"`
}

// sessionCaps advertises optional session methods. title rides the hakase
// session store's RenameSession (an object-shaped capability per the ACP
// schema: support is advertised with {}, never a bare boolean); everything
// else stays off for v1.
type sessionCaps struct {
	Title *struct{} `json:"title,omitempty"`
}

type initializeParams struct {
	ProtocolVersion    json.RawMessage    `json:"protocolVersion"`
	ClientCapabilities ClientCapabilities `json:"clientCapabilities"`
}

type initializeResult struct {
	ProtocolVersion   int               `json:"protocolVersion"`
	AgentCapabilities agentCapabilities `json:"agentCapabilities"`
	AgentInfo         *agentInfo        `json:"agentInfo,omitempty"`
	AuthMethods       []any             `json:"authMethods"`
}

type agentInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type sessionNewParams struct {
	CWD string `json:"cwd"`
}

type sessionNewResult struct {
	SessionID string `json:"sessionId"`
}

type sessionLoadParams struct {
	SessionID string `json:"sessionId"`
	CWD       string `json:"cwd"`
}

type promptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []contentBlock `json:"prompt"`
}

type promptResult struct {
	StopReason string `json:"stopReason"`
}

type cancelParams struct {
	SessionID string `json:"sessionId"`
}

type setTitleParams struct {
	SessionID string `json:"sessionId"`
	Title     string `json:"title"`
}

type setTitleResult struct {
	Title string `json:"title"`
}

// HandleRequest routes one client request.
func (s *Server) HandleRequest(ctx context.Context, c *Conn, method string, id *RPCID, params json.RawMessage) (any, *RPCError) {
	switch method {
	case "initialize":
		return s.handleInitialize(params)
	case "authenticate":
		return nil, rpcErrorf(CodeInvalidParams, "hakase advertises no authentication methods")
	case "session/new":
		if err := s.requireInitialized(); err != nil {
			return nil, err
		}
		return s.handleSessionNew(params)
	case "session/load":
		if err := s.requireInitialized(); err != nil {
			return nil, err
		}
		return s.handleSessionLoad(params)
	case "session/prompt":
		if err := s.requireInitialized(); err != nil {
			return nil, err
		}
		return s.handlePrompt(ctx, params)
	case "session/set_mode":
		return nil, rpcErrorf(CodeInvalidParams, "hakase advertises no session modes")
	case "session/set_title":
		if err := s.requireInitialized(); err != nil {
			return nil, err
		}
		return s.handleSetTitle(params)
	default:
		return nil, rpcErrorf(CodeMethodNotFound, "unknown method %q", method)
	}
}

// HandleNotification routes one client notification.
func (s *Server) HandleNotification(c *Conn, method string, params json.RawMessage) {
	switch method {
	case "session/cancel":
		var p cancelParams
		if err := json.Unmarshal(params, &p); err != nil || p.SessionID == "" {
			s.log("acp: ignoring malformed session/cancel: %v", err)
			return
		}
		s.cancelRun(p.SessionID)
	default:
		s.log("acp: ignoring unknown notification %q", method)
	}
}

func (s *Server) requireInitialized() *RPCError {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.initialized {
		return rpcErrorf(CodeInvalidRequest, "initialize must complete before this method")
	}
	return nil
}

func (s *Server) handleInitialize(params json.RawMessage) (any, *RPCError) {
	var p initializeParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, rpcErrorf(CodeInvalidParams, "invalid initialize params: %v", err)
	}
	// Version negotiation: hakase speaks v1 only; the response always
	// carries acpProtocolVersion, and a client asking for a later version
	// is told to use it (per spec, the client disconnects when it cannot).
	if _, err := parseProtocolVersion(p.ProtocolVersion); err != nil {
		return nil, rpcErrorf(CodeInvalidParams, "invalid initialize params: %v", err)
	}

	s.mu.Lock()
	s.initialized = true
	s.client = p.ClientCapabilities
	s.mu.Unlock()

	return initializeResult{
		ProtocolVersion: acpProtocolVersion,
		AgentCapabilities: agentCapabilities{
			LoadSession: true,
			SessionCaps: sessionCaps{Title: &struct{}{}},
		},
		AgentInfo:   &agentInfo{Name: s.deps.Name, Version: s.deps.Version},
		AuthMethods: []any{},
	}, nil
}

// parseProtocolVersion accepts the JSON number (or string) the client sent.
func parseProtocolVersion(raw json.RawMessage) (int, error) {
	var n int
	if err := json.Unmarshal(raw, &n); err == nil {
		return n, nil
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		var v int
		if _, err := fmt.Sscanf(str, "%d", &v); err == nil {
			return v, nil
		}
		return 0, fmt.Errorf("protocolVersion %q is not a version number", str)
	}
	return 0, fmt.Errorf("protocolVersion is required")
}

func (s *Server) handleSessionNew(params json.RawMessage) (any, *RPCError) {
	var p sessionNewParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, rpcErrorf(CodeInvalidParams, "invalid session/new params: %v", err)
	}
	if err := validateCWD(p.CWD); err != nil {
		return nil, rpcErrorf(CodeInvalidParams, "session/new: %v", err)
	}
	sess, err := s.deps.Sessions.CreateSession(filepath.Base(p.CWD))
	if err != nil {
		return nil, rpcErrorf(CodeInternalError, "create session: %v", err)
	}
	s.mu.Lock()
	s.sessions[sess.ID] = &acpSession{id: sess.ID, cwd: p.CWD}
	s.mu.Unlock()
	s.log("acp: session %s created for %s", sess.ID, p.CWD)
	return sessionNewResult{SessionID: sess.ID}, nil
}

func (s *Server) handleSessionLoad(params json.RawMessage) (any, *RPCError) {
	var p sessionLoadParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, rpcErrorf(CodeInvalidParams, "invalid session/load params: %v", err)
	}
	if err := validateCWD(p.CWD); err != nil {
		return nil, rpcErrorf(CodeInvalidParams, "session/load: %v", err)
	}
	sess, err := s.deps.Sessions.Store().Load(p.SessionID)
	if err != nil {
		return nil, rpcErrorf(CodeSessionNotFound, "session %q not found", p.SessionID)
	}
	if err := s.reconcileCWD(sess, p.CWD); err != nil {
		return nil, err
	}

	c := s.connLocked()
	if c == nil {
		return nil, rpcErrorf(CodeInternalError, "connection not attached")
	}
	// Replay stored history before responding, per the ACP load contract.
	// A failed notification means the client received an incomplete
	// history: fail the load instead of committing the session state.
	for _, m := range sess.Messages {
		if strings.TrimSpace(m.Content) == "" {
			continue
		}
		variant := "agent_message_chunk"
		if m.Role == "user" {
			variant = "user_message_chunk"
		}
		if err := c.Notify("session/update", sessionUpdateParams{
			SessionID: p.SessionID,
			Update: sessionUpdate{
				SessionUpdate: variant,
				Content:       &contentBlock{Type: "text", Text: m.Content},
			},
		}); err != nil {
			s.log("acp: history replay failed for session %s: %v", p.SessionID, err)
			return nil, rpcErrorf(CodeInternalError, "session/load: replaying history failed: %v", err)
		}
	}

	s.mu.Lock()
	s.sessions[p.SessionID] = &acpSession{id: p.SessionID, cwd: p.CWD}
	s.mu.Unlock()
	s.log("acp: session %s loaded for %s (%d messages)", p.SessionID, p.CWD, len(sess.Messages))
	return struct{}{}, nil
}

// reconcileCWD refuses to load a session whose stored project binding points
// at a different checkout than the client's cwd: RunTurn re-anchors
// project-bound runs to the registered checkout, so silently accepting a
// conflicting directory would run git tools somewhere the editor is not
// looking. Unbound sessions and a missing registry accept any absolute cwd.
func (s *Server) reconcileCWD(sess *hakasesession.Session, cwd string) *RPCError {
	if strings.TrimSpace(sess.ProjectID) == "" || registry.Current == nil {
		return nil
	}
	p, err := registry.Current.Store().Get(sess.ProjectID)
	if err != nil {
		return nil // unknown binding: fail-soft, like boundProject in agentrun
	}
	checkout := registry.Current.Store().CheckoutDir(p)
	if sameDir(checkout, cwd) {
		return nil
	}
	return rpcErrorf(CodeInvalidParams,
		"session/load: session %q is bound to registered project %q (checkout %s); the requested cwd %q does not match",
		sess.ID, p.Name, checkout, cwd)
}

// sameDir compares two paths after cleaning and symlink resolution.
func sameDir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	if errA != nil {
		ra = filepath.Clean(a)
	}
	if errB != nil {
		rb = filepath.Clean(b)
	}
	return ra == rb
}

func (s *Server) handleSetTitle(params json.RawMessage) (any, *RPCError) {
	var p setTitleParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, rpcErrorf(CodeInvalidParams, "invalid session/set_title params: %v", err)
	}
	title := strings.TrimSpace(p.Title)
	if title == "" {
		return nil, rpcErrorf(CodeInvalidParams, "session/set_title: title must not be empty")
	}
	// RenameSession is a whole-session Load-modify-Save. Holding the same
	// per-session slot a prompt run holds keeps a rename from saving its
	// copy of the session over a turn the prompt persisted mid-run. A
	// session that is not bound to this connection has no slot to hold:
	// cross-surface rename/prompt overlap is the store-level Load/modify/
	// Save pattern every transport shares, not something this one can
	// serialize.
	s.mu.Lock()
	busy := s.busy[p.SessionID]
	if !busy {
		s.busy[p.SessionID] = true
	}
	s.mu.Unlock()
	if busy {
		return nil, rpcErrorf(CodeInternalError, "session %q is running a prompt; retry the rename once it completes", p.SessionID)
	}
	defer func() {
		s.mu.Lock()
		delete(s.busy, p.SessionID)
		s.mu.Unlock()
	}()
	if err := s.deps.Sessions.RenameSession(p.SessionID, title); err != nil {
		return nil, rpcErrorf(CodeSessionNotFound, "session %q not found", p.SessionID)
	}
	return setTitleResult{Title: title}, nil
}

// handlePrompt runs one agent turn for the session. The run context is a
// child of the connection context with a per-session cancel (session/cancel),
// anchored to the client cwd like agentrun anchors registry-bound projects.
func (s *Server) handlePrompt(ctx context.Context, params json.RawMessage) (any, *RPCError) {
	var p promptParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, rpcErrorf(CodeInvalidParams, "invalid session/prompt params: %v", err)
	}
	text := promptText(p.Prompt)

	// Admit the prompt and install its cancel function in one critical
	// section, before user-turn persistence: a session/cancel arriving
	// during persistence must find this run's cancel function instead of
	// being discarded. The same lock serializes prompt runs against
	// session/set_title's busy slot.
	s.mu.Lock()
	sess, ok := s.sessions[p.SessionID]
	if !ok {
		s.mu.Unlock()
		return nil, rpcErrorf(CodeSessionNotFound, "session %q not found (create or load it first)", p.SessionID)
	}
	if s.busy[p.SessionID] {
		s.mu.Unlock()
		return nil, rpcErrorf(CodeInternalError, "session %q already has a run in flight", p.SessionID)
	}
	if strings.TrimSpace(text) == "" {
		s.mu.Unlock()
		return nil, rpcErrorf(CodeInvalidParams, "session/prompt: prompt carries no usable text content")
	}
	s.busy[p.SessionID] = true
	runCtx, cancel := context.WithCancel(ctx)
	s.runs[p.SessionID] = cancel
	c := s.conn
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.busy, p.SessionID)
		delete(s.runs, p.SessionID)
		s.mu.Unlock()
		cancel()
	}()

	// Persist the user turn first (same contract as the web chat handler),
	// then drive the turn. A persistence failure logs but does not stop
	// the run: the answer would still be lost only if the run also failed.
	if err := s.deps.Sessions.RecordUsageInSession(p.SessionID, "user", text, "", 0, nil); err != nil {
		s.log("acp: warning: failed to save user message for session %s: %v", p.SessionID, err)
	}

	// Anchor the run to the editor's cwd (git tools default there) and pin
	// the host sandbox to it when active — the same anchoring RunTurn
	// applies for registry-bound projects.
	runCtx = project.WithRoot(runCtx, sess.cwd)
	runCtx = agentrun.WithBoundSandbox(runCtx, sess.cwd)

	// A cancellation that arrived while the user turn was being persisted
	// must not start an uncancelled run.
	if runCtx.Err() != nil {
		return promptResult{StopReason: "cancelled"}, nil
	}

	sink := newTurnSink(c, p.SessionID, s.log)
	s.deps.Runner.RunTurn(runCtx, p.SessionID, genai.NewContentFromText(text, genai.RoleUser), sink)

	if err := runCtx.Err(); err != nil {
		return promptResult{StopReason: "cancelled"}, nil
	}
	if errMsg := sink.errLine(); errMsg != "" {
		return nil, rpcErrorf(CodeInternalError, "%s", errMsg)
	}
	return promptResult{StopReason: "end_turn"}, nil
}

// cancelRun aborts the in-flight run of one session, if any.
func (s *Server) cancelRun(sessionID string) {
	s.mu.Lock()
	cancel := s.runs[sessionID]
	s.mu.Unlock()
	if cancel != nil {
		s.log("acp: cancelling run for session %s", sessionID)
		cancel()
	}
}

// connLocked returns the attached connection; callers that already hold the
// lock use the field directly.
func (s *Server) connLocked() *Conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn
}

func validateCWD(cwd string) error {
	if !filepath.IsAbs(cwd) {
		return fmt.Errorf("cwd %q must be an absolute path", cwd)
	}
	info, err := os.Stat(cwd)
	if err != nil {
		return fmt.Errorf("cwd %q: %w", cwd, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("cwd %q is not a directory", cwd)
	}
	return nil
}

// promptText flattens the prompt's content blocks into the text the agent
// sees. Text blocks pass through; embedded text resources and resource links
// render as tagged lines. Image/audio blocks are rejected (not advertised).
func promptText(blocks []contentBlock) string {
	var b strings.Builder
	for _, blk := range blocks {
		switch blk.Type {
		case "text":
			b.WriteString(blk.Text)
		case "resource":
			if blk.Resource != nil {
				if blk.Resource.Text != "" {
					fmt.Fprintf(&b, "\n[resource %s]\n%s\n", blk.Resource.URI, blk.Resource.Text)
				} else if blk.Resource.Blob != "" {
					fmt.Fprintf(&b, "\n[resource %s: binary content omitted]\n", blk.Resource.URI)
				}
			}
		case "resource_link":
			fmt.Fprintf(&b, "\n[referenced file: %s]\n", blk.URI)
		default:
			// Unknown/unadvertised block types degrade to a note; the
			// capability advertisement keeps compliant clients from
			// sending images or audio in the first place.
			fmt.Fprintf(&b, "\n[unsupported content block type %q omitted]\n", blk.Type)
		}
	}
	return b.String()
}

// gateSeq returns the next gate correlation number (tool call ids for
// permission requests).
func (s *Server) gateSeq() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gateCounter++
	return s.gateCounter
}
