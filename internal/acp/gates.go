package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"amurru/hakase/internal/interfaces"
	"amurru/hakase/internal/permissions"
)

// Gates implements interfaces.ApprovalGate + interfaces.ClarifyGate for ACP
// runs: hakase's mid-run approval/clarification prompts are delivered to the
// driving ACP client and answered by the human behind it. Approvals ride the
// baseline session/request_permission method; clarifications ride
// elicitation/create (form mode) — only when the client advertised it, and
// fail-closed otherwise (the same posture as every headless hakase process).
type Gates struct {
	approvalC interfaces.ApprovalConfig
	clarifyC  interfaces.ClarifyConfig
	server    *Server
	log       LogFunc

	mu   sync.Mutex
	conn *Conn
}

// NewGates builds the gates from the runtime gate config (cfg.Approval /
// cfg.Clarify). The server provides client capabilities and gate correlation
// ids; the connection is attached with SetConn once it exists.
func NewGates(server *Server, approval interfaces.ApprovalConfig, clarify interfaces.ClarifyConfig, log LogFunc) *Gates {
	if log == nil {
		log = func(string, ...any) {}
	}
	return &Gates{
		approvalC: approval,
		clarifyC:  clarify,
		server:    server,
		log:       log,
	}
}

// SetConn attaches the connection the gate asks ride. Must be called before
// the first prompt turn.
func (g *Gates) SetConn(c *Conn) {
	g.mu.Lock()
	g.conn = c
	g.mu.Unlock()
}

// conn returns the attached connection or nil (fail-closed callers).
func (g *Gates) gateConn() *Conn {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.conn
}

// ApprovalConfig returns the runtime approval configuration.
func (g *Gates) ApprovalConfig() interfaces.ApprovalConfig { return g.approvalC }

// ApprovalExpiry returns the configured approval expiry (default 60s).
func (g *Gates) ApprovalExpiry() time.Duration {
	if g.approvalC.ExpirySeconds <= 0 {
		return 60 * time.Second
	}
	return time.Duration(g.approvalC.ExpirySeconds) * time.Second
}

// ClarifyConfig returns the runtime clarify configuration.
func (g *Gates) ClarifyConfig() interfaces.ClarifyConfig { return g.clarifyC }

// ClarifyExpiry returns the configured clarify expiry (default 120s).
func (g *Gates) ClarifyExpiry() time.Duration {
	if g.clarifyC.ExpirySeconds <= 0 {
		return 120 * time.Second
	}
	return time.Duration(g.clarifyC.ExpirySeconds) * time.Second
}

// permissionOption is one session/request_permission option.
type permissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

// permissionResult is the client's session/request_permission response.
type permissionResult struct {
	Outcome struct {
		Outcome  string `json:"outcome"`
		OptionID string `json:"optionId"`
	} `json:"outcome"`
}

// ACP permission option ids and kinds.
const (
	optionAllow       = "allow"
	optionAllowAlways = "allow-always"
	optionReject      = "reject"
	kindAllowOnce     = "allow_once"
	kindAllowAlways   = "allow_always"
	kindRejectOnce    = "reject_once"
	outcomeSelected   = "selected"
	outcomeCancelled  = "cancelled"
)

// approvalRiskUnknown mirrors internal/agent/approval.go's approvalRiskUnknown:
// the risk label for a call the gate could not classify. The gate is reached
// in mode=allow exactly when ApproveExec refuses its own automatic path
// (unknown risk, a Flow Guard ask, or enterprise disable_bypass), so the same
// three conditions gate the short-circuit here.
const approvalRiskUnknown = "unknown"

// AskApproval resolves one approval request through session/request_permission.
// Mode allow/deny short-circuit under the same restrictions ApproveExec
// applies before consulting the gate: a Flow Guard ask, an unknown-risk call
// and an active enterprise disable_bypass always reach the client. Every
// failure path is fail-closed.
func (g *Gates) AskApproval(ctx context.Context, req interfaces.ApprovalRequest) (bool, error) {
	switch g.approvalC.Mode {
	case "allow":
		if req.Risk != approvalRiskUnknown && req.FlowReason == "" && !permissions.BypassDisabled() {
			return true, nil
		}
	case "deny":
		return false, nil
	}

	c := g.gateConn()
	if c == nil {
		return false, errors.New("approval refused (fail-closed): no ACP connection is attached")
	}

	command := req.Command
	if len(req.Args) > 0 && command != "" {
		command = command + " " + strings.Join(req.Args, " ")
	}
	title := fmt.Sprintf("hakase wants to execute %s (risk: %s)\n\n%s\n\nReason: %s",
		req.Tool, req.Risk, command, req.Reason)

	ctx, cancel := context.WithTimeout(ctx, g.ApprovalExpiry())
	defer cancel()
	raw, rpcErr := c.Call(ctx, "session/request_permission", map[string]any{
		"sessionId": req.SessionID,
		"toolCall": map[string]any{
			"toolCallId": fmt.Sprintf("gate-%d", g.server.gateSeq()),
			"title":      title,
			"name":       req.Tool,
			"kind":       toolKind(req.Tool),
		},
		"options": []permissionOption{
			{OptionID: optionAllow, Name: "Allow", Kind: kindAllowOnce},
			{OptionID: optionReject, Name: "Reject", Kind: kindRejectOnce},
		},
	})
	if rpcErr != nil {
		return false, fmt.Errorf("approval refused (fail-closed): %w", rpcErr)
	}
	var res permissionResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return false, fmt.Errorf("approval refused (fail-closed): malformed permission response: %w", err)
	}
	if res.Outcome.Outcome == outcomeCancelled {
		return false, nil
	}
	// Any outcome that is not a recognized allow is a rejection: agents
	// SHOULD NOT treat an outcome they don't recognize as approval.
	return res.Outcome.Outcome == outcomeSelected && res.Outcome.OptionID == optionAllow, nil
}

// elicitationResult is the client's elicitation/create response.
type elicitationResult struct {
	Action  string          `json:"action"`
	Content json.RawMessage `json:"content"`
}

// AskClarify resolves one mid-run question through elicitation/create (form
// mode). When the client did not advertise elicitation.form the gate fails
// closed with an actionable error instead of blocking or guessing.
func (g *Gates) AskClarify(ctx context.Context, req interfaces.ClarifyRequest) (interfaces.ClarifyResponse, error) {
	if !g.server.ClientCapabilities().SupportsFormElicitation() {
		return interfaces.ClarifyResponse{}, errors.New(
			"clarify unavailable (fail-closed): the ACP client did not advertise elicitation form support")
	}
	c := g.gateConn()
	if c == nil {
		return interfaces.ClarifyResponse{}, errors.New("clarify unavailable (fail-closed): no ACP connection is attached")
	}

	props := map[string]any{}
	required := []string{"answer"}
	switch {
	case len(req.Choices) > 0 && req.MultiSelect:
		props["answers"] = map[string]any{
			"type":        "array",
			"items":       map[string]any{"type": "string", "enum": req.Choices},
			"description": "Pick one or more",
			"maxItems":    len(req.Choices),
		}
		required = []string{"answers"}
	case len(req.Choices) > 0:
		props["answer"] = map[string]any{
			"type":        "string",
			"enum":        req.Choices,
			"description": "Pick one",
		}
	default:
		props["answer"] = map[string]any{
			"type":        "string",
			"description": "Your answer",
		}
	}

	ctx, cancel := context.WithTimeout(ctx, g.ClarifyExpiry())
	defer cancel()
	raw, rpcErr := c.Call(ctx, "elicitation/create", map[string]any{
		"sessionId": req.SessionID,
		"mode":      "form",
		"message":   req.Question,
		"requestedSchema": map[string]any{
			"type":       "object",
			"properties": props,
			"required":   required,
		},
	})
	if rpcErr != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(ctx.Err(), context.Canceled) {
			return interfaces.ClarifyResponse{TimedOut: true}, nil
		}
		return interfaces.ClarifyResponse{}, fmt.Errorf("clarify failed: %w", rpcErr)
	}
	var res elicitationResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return interfaces.ClarifyResponse{}, fmt.Errorf("clarify failed: malformed elicitation response: %w", err)
	}
	if res.Action != "accept" {
		return interfaces.ClarifyResponse{Canceled: true}, nil
	}

	// The requested schema requires "answers" for multi-select and "answer"
	// otherwise. Decode with a pointer so an absent field fails closed
	// instead of handing the model an empty answer as if the user had
	// spoken.
	var content struct {
		Answers []string `json:"answers"`
		Answer  *string  `json:"answer"`
	}
	if err := json.Unmarshal(res.Content, &content); err != nil {
		return interfaces.ClarifyResponse{}, fmt.Errorf("clarify failed: malformed accepted content: %w", err)
	}
	answer := interfaces.ClarifyResponse{}
	if len(req.Choices) > 0 && req.MultiSelect {
		if content.Answers == nil {
			return interfaces.ClarifyResponse{}, errors.New(`clarify failed: accepted content is missing required "answers" field`)
		}
		answer.Answer = content.Answers
		return answer, nil
	}
	if content.Answer == nil {
		return interfaces.ClarifyResponse{}, errors.New(`clarify failed: accepted content is missing required "answer" field`)
	}
	answer.Answer = []string{*content.Answer}
	return answer, nil
}
