// Package acp serves hakase sessions to ACP-compatible hosts (editors such
// as Zed) as an Agent Client Protocol v1 agent over stdio: JSON-RPC 2.0 with
// newline-delimited messages. It is a transport adapter, not a new run loop —
// session/prompt drives the same agentrun.Driver the web chat and the MCP
// agent server drive, and hakase's approval/clarify gates surface as the
// host's native session/request_permission and elicitation/create dialogs.
//
// Wire reference: https://agentclientprotocol.com/protocol/v1/overview
package acp

import (
	"encoding/json"
	"fmt"
	"strconv"
)

// JSON-RPC 2.0 / ACP error codes.
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
	// CodeAuthRequired is ACP's auth_required: an agent that requires
	// authentication refuses session setup with it. hakase advertises no
	// auth methods, so it is never sent.
	CodeAuthRequired = -32000
	// CodeSessionNotFound is ACP's -32002: an unknown session id.
	CodeSessionNotFound = -32002
)

// RPCError is a JSON-RPC error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// Error implements error so handlers can wrap and inspect codes.
func (e *RPCError) Error() string {
	return fmt.Sprintf("jsonrpc %d: %s", e.Code, e.Message)
}

// rpcErrorf builds an *RPCError.
func rpcErrorf(code int, format string, args ...any) *RPCError {
	return &RPCError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// RPCID is a JSON-RPC request id: a number, a string, or null. hakase always
// sends numbers; inbound ids are preserved verbatim.
type RPCID struct {
	num   int64
	str   string
	isStr bool
	null  bool
}

// NullID is the JSON-RPC null id (used for malformed-request error responses).
func NullID() *RPCID { return &RPCID{null: true} }

// NumberID builds a numeric id.
func NumberID(n int64) *RPCID { return &RPCID{num: n} }

// String builds the wire representation used in log lines.
func (id *RPCID) String() string {
	if id == nil {
		return ""
	}
	if id.null {
		return "null"
	}
	if id.isStr {
		return strconv.Quote(id.str)
	}
	return strconv.FormatInt(id.num, 10)
}

// UnmarshalJSON accepts numbers, strings and null.
func (id *RPCID) UnmarshalJSON(b []byte) error {
	s := string(b)
	if s == "null" {
		id.null, id.isStr, id.num, id.str = true, false, 0, ""
		return nil
	}
	if s[0] == '"' {
		if err := json.Unmarshal(b, &id.str); err != nil {
			return err
		}
		id.isStr, id.null = true, false
		return nil
	}
	if err := json.Unmarshal(b, &id.num); err != nil {
		return fmt.Errorf("jsonrpc id must be a number, string or null")
	}
	id.isStr, id.null = false, false
	return nil
}

// MarshalJSON emits the id in the shape it was parsed (numbers stay numbers).
func (id RPCID) MarshalJSON() ([]byte, error) {
	if id.null {
		return []byte("null"), nil
	}
	if id.isStr {
		return json.Marshal(id.str)
	}
	return json.Marshal(id.num)
}

// Message is one JSON-RPC 2.0 envelope in either direction. Exactly one of
// Result/Error is set on responses; Params on requests/notifications.
type Message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *RPCID          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`

	// idPresent distinguishes an explicit "id": null from an absent id
	// field: only an absent id makes a notification (JSON-RPC 2.0 §4.1
	// and its null-id note). Set by UnmarshalJSON on inbound messages.
	idPresent bool
}

// UnmarshalJSON decodes the envelope and records whether the id field was
// present, so `"id": null` and a missing id are distinguishable.
func (m *Message) UnmarshalJSON(b []byte) error {
	type alias Message
	aux := struct {
		ID json.RawMessage `json:"id,omitempty"`
		*alias
	}{alias: (*alias)(m)}
	if err := json.Unmarshal(b, &aux); err != nil {
		return err
	}
	if aux.ID != nil {
		var id RPCID
		if err := json.Unmarshal(aux.ID, &id); err != nil {
			return err
		}
		m.ID = &id
		m.idPresent = true
	}
	return nil
}

// kind classifies an inbound message.
func (m *Message) kind() string {
	switch {
	case m.Method != "" && m.idPresent:
		return "request"
	case m.Method != "":
		return "notification"
	case m.idPresent:
		return "response"
	default:
		return "invalid"
	}
}

// contentBlock is the subset of the ACP ContentBlock union the agent needs to
// read user prompts: text blocks, resource blocks (text form) and
// resource_link blocks. Unknown types are preserved for validation.
type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	// Resource wraps an embedded resource block (type: "resource").
	Resource *struct {
		URI      string `json:"uri,omitempty"`
		MimeType string `json:"mimeType,omitempty"`
		Text     string `json:"text,omitempty"`
		Blob     string `json:"blob,omitempty"`
	} `json:"resource,omitempty"`
	// ResourceLink fields (type: "resource_link").
	URI  string `json:"uri,omitempty"`
	Name string `json:"name,omitempty"`
}
