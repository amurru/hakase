// Package session holds the persisted conversation state: sessions,
// messages, attachments, gate pauses, and the Flow Guard session
// data-flow label.
//
// The Flow Guard parts are inspired by the OpenAPPA APPA model (Agentic
// Permissions Policy Algebra), paper arxiv 2607.24625, MIT (c) 2026
// Archestra Inc. No OpenAPPA code was copied: clean-room Go
// implementation, no TOML, no sidecar.
package session

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/text/unicode/norm"

	"amurru/hakase/internal/permissions"
)

const (
	// Dir is the directory where session JSON files are stored.
	Dir = "./sessions"
	// FileExt is the file extension for session files.
	FileExt = ".json"
)

// MessageKind values for the Message.Kind field. Tool transcripts are
// flagged trimmable so the compaction cascade can evict them first, and
// summaries are flagged for re-injection at the front of history.
const (
	MessageKindText       = "text"
	MessageKindToolCall   = "tool_call"
	MessageKindToolResult = "tool_result"
	MessageKindSummary    = "summary"
	// MessageKindSidekick marks advisory notes surfaced by the sidekick
	// watchdog. They are persisted in-context so the orchestrator sees them
	// across turns (per spec NotesInContext).
	MessageKindSidekick   = "sidekick"
	MessageKindDurablePin = "durable_pin"
	// MessageKindSessionStart marks a persisted SessionStart hook context
	// block (prompt-cache PC-004): inserted once at the store head before
	// the session's first render, then rendered from the store like any
	// other history message.
	MessageKindSessionStart = "sessionstart"
)

// Session represents a user chat session — a persistent conversation
// container that holds messages and optional task references.
// Sessions are stored as individual JSON files in ./sessions/.
type Session struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	// ProjectID/ProjectName bind the session to a registered remote project
	// (docs/git-tools/project-registry.md DP-7): when set, agent runs anchor
	// to that project's managed checkout. Empty for plain local sessions.
	ProjectID        string    `json:"project_id,omitempty"`
	ProjectName      string    `json:"project_name,omitempty"`
	TaskRefs         []TaskRef `json:"task_refs,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
	Archived         bool      `json:"archived"`
	Messages         []Message `json:"messages"`
	SummaryMessageID string    `json:"summary_message_id,omitempty"` // sequence of the running summary message
	// HintedContextFiles are the subdirectory AGENTS.md paths already
	// attached as context hints in this session. Persisted so a resumed
	// session does not re-attach them.
	HintedContextFiles []string `json:"hinted_context_files,omitempty"`
	// ToolOutputMaxChars overrides default persist-time tool-output cap (Spec CX-003).
	ToolOutputMaxChars int `json:"tool_output_max_chars,omitempty"`
	// Flow is the Flow Guard session data-flow label (FG-001/006). A
	// pointer so omitempty omits it when uninitialized (value structs
	// cannot be nil and a zero struct is not the start label). Nil =
	// uninitialized, fail-closed at call sites.
	Flow *permissions.SessionLabel `json:"flow,omitempty"`
	// FlowApplied is the idempotency set of admitted fold keys
	// (length-prefixed "seq:<dec>:<len>:<tool-id>"), persisted alongside
	// Flow so replay/resume cannot double-fold. Omitted when empty.
	FlowApplied map[string]bool `json:"flow_applied,omitempty"`
}

// Message represents a single turn in a chat session.
type Message struct {
	Role      string    `json:"role"`               // "user" or "agent"
	Content   string    `json:"content"`            // Main message text
	Thinking  string    `json:"thinking,omitempty"` // Optional reasoning text
	Timestamp time.Time `json:"timestamp"`
	Tokens    int       `json:"tokens,omitempty"`   // provider-reported or estimated at write time
	Sequence  int64     `json:"sequence,omitempty"` // monotonic cursor for pagination (letta pattern)
	InContext bool      `json:"in_context"`         // whether the message is currently in the model window
	Kind      string    `json:"kind,omitempty"`     // "text" | "tool_call" | "tool_result" | "summary"
	// Attachments are the files/images attached to this message. Only the
	// path + MIME are persisted; content is re-read on resume so session
	// files stay small.
	Attachments []AttachmentRef `json:"attachments,omitempty"`
}

// AttachmentRef is the persisted record of a file/image attached to a
// message. Content is not stored; it is re-read from Path when the history is
// rebuilt (messageToContent) and on resume.
type AttachmentRef struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	MIME  string `json:"mime"`
	Label string `json:"label,omitempty"` // chip text, e.g. "@file.go" or "[image 1]"
	// Hash is the sha256 hex of the file bytes at persist time ("" when the
	// file was unreadable). The renderer logs `cache: attachment drift` when
	// the re-read hash differs, since changed bytes invalidate the prefix
	// cache after the attachment. Additive: old session files omit it.
	Hash string `json:"hash,omitempty"`
}

// TaskRef is an embedded snapshot of task metadata stored directly
// in the session file. This ensures the session remains self-contained
// even if tasks.json is deleted or corrupted.
type TaskRef struct {
	TaskID      string    `json:"task_id"`
	Title       string    `json:"title"`
	Description string    `json:"description,omitempty"`
	Status      string    `json:"status"`
	Priority    string    `json:"priority,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// SessionSummary is a lightweight view of a session used for listing.
type SessionSummary struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Description  string    `json:"description,omitempty"`
	ProjectID    string    `json:"project_id,omitempty"`
	ProjectName  string    `json:"project_name,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
	MessageCount int       `json:"message_count"`
	Archived     bool      `json:"archived"`
}

// NewSession creates a new Session with a generated ID and current timestamps.
// The Flow Guard label starts at the start label (widest): a new session
// has observed nothing yet. A pre-v2 session file carries no flow field at
// all and resumes conservative instead (see RecomputeFlow).
func NewSession(title string) *Session {
	now := time.Now().UTC()
	s := &Session{
		ID:        generateSessionID(),
		Title:     title,
		CreatedAt: now,
		UpdatedAt: now,
		Messages:  make([]Message, 0),
		TaskRefs:  make([]TaskRef, 0),
	}
	s.EnsureFlow()
	return s
}

// AddMessage appends a plain text message to the session and updates the
// timestamp. Sequence and InContext are maintained for context management.
func (s *Session) AddMessage(role, content, thinking string) {
	s.AddMessageWithMeta(role, content, thinking, 0, MessageKindText)
}

// AddMessageWithMeta appends a message with token count and kind metadata.
// Sequence is the current message count (messages are append-only, so the
// count is a monotonic cursor), and new messages are in-context by default.
func (s *Session) AddMessageWithMeta(role, content, thinking string, tokens int, kind string) {
	s.AddMessageWithMetaAndAttachments(role, content, thinking, tokens, kind, nil)
}

// NormalizeIngestedText canonicalizes persisted message text once at
// ingestion (prompt-cache PC-001): CRLF/CR become LF, then Unicode NFC.
// The renderer is a pure function of these stored bytes, so live sends and
// replays emit identical output for identical prompts.
func NormalizeIngestedText(s string) string {
	if s == "" {
		return s
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return norm.NFC.String(s)
}

// maxAttachmentHashBytes caps drift-detection hashing. Creation paths
// already size-cap attachments (web: 200KB text / 10MB image); the hash
// re-read must never turn a session-supplied path into an unbounded read.
const maxAttachmentHashBytes = 32 << 20

// HashAttachmentFile returns the sha256 hex of the file at path, or "" when
// it cannot be safely read. Empty paths, non-regular files (directories,
// devices, fifos - a fifo would block the reader forever), files over
// maxAttachmentHashBytes, and any I/O error all yield "". Callers treat ""
// as "unknown, skip the drift check", so rejected paths fail safe. The path
// is cleaned before use, the content is streamed (constant memory), and only
// the hash is returned, never file bytes, so a tampered session path cannot
// exfiltrate data through this function.
func HashAttachmentFile(path string) string {
	clean := filepath.Clean(path)
	if clean == "." {
		return ""
	}
	st, err := os.Stat(clean)
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	if st.Size() > maxAttachmentHashBytes {
		return ""
	}
	f, err := os.Open(clean)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// AddMessageWithMetaAndAttachments is AddMessageWithMeta plus a persisted
// attachment list.
func (s *Session) AddMessageWithMetaAndAttachments(role, content, thinking string, tokens int, kind string, atts []AttachmentRef) {
	content = NormalizeIngestedText(content)
	// Persist-time tool-output cap (Spec CX-003)
	if kind == MessageKindToolResult {
		limit := 8192
		if s != nil && s.ToolOutputMaxChars > 0 {
			limit = s.ToolOutputMaxChars
		}
		if count := utf8.RuneCountInString(content); count > limit {
			content = string([]rune(content)[:limit]) + fmt.Sprintf("\n...[truncated %d chars]", count-limit)
		}
	}
	// Snapshot each attachment's content hash so the renderer can detect
	// on-disk drift between the live send and later replays.
	for i := range atts {
		if atts[i].Hash == "" {
			atts[i].Hash = HashAttachmentFile(atts[i].Path)
		}
	}
	s.Messages = append(s.Messages, Message{
		Role:        role,
		Content:     content,
		Thinking:    thinking,
		Timestamp:   time.Now().UTC(),
		Tokens:      tokens,
		Sequence:    int64(len(s.Messages)),
		InContext:   true,
		Kind:        kind,
		Attachments: atts,
	})
	// Rolling description: the title is fixed at the session's first
	// message, so keep a one-line preview of the latest user turn next to it.
	// The sessions page shows it and search matches it. A whitespace-only
	// turn normalizes to an empty preview and must not erase the last one.
	if role == "user" {
		if preview := previewText(content, 120); preview != "" {
			s.Description = preview
		}
	}
	s.UpdatedAt = time.Now().UTC()
}

// previewText collapses whitespace and truncates s to limit runes for a
// one-line session preview.
func previewText(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > limit {
		return string(r[:limit]) + "..."
	}
	return s
}

// AddTaskRef associates a task with the session. If a ref with the same
// task_id already exists, it is replaced with the new metadata.
func (s *Session) AddTaskRef(ref TaskRef) {
	for i, existing := range s.TaskRefs {
		if existing.TaskID == ref.TaskID {
			s.TaskRefs[i] = ref
			s.UpdatedAt = time.Now().UTC()
			return
		}
	}
	s.TaskRefs = append(s.TaskRefs, ref)
	s.UpdatedAt = time.Now().UTC()
}

// Summary returns a lightweight SessionSummary for listing purposes.
func (s *Session) Summary() SessionSummary {
	return SessionSummary{
		ID:           s.ID,
		Title:        s.Title,
		Description:  s.Description,
		ProjectID:    s.ProjectID,
		ProjectName:  s.ProjectName,
		UpdatedAt:    s.UpdatedAt,
		MessageCount: len(s.Messages),
		Archived:     s.Archived,
	}
}

// generateSessionID creates a unique session identifier.
func generateSessionID() string {
	return "sess_" + uuid.New().String()
}
