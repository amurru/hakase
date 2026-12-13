package session

import (
	"fmt"
	"log"
	"time"

	"amurru/hakase/internal/finops"
	"amurru/hakase/internal/util"
)

// SessionService manages the active session and provides
// higher-level session operations for the TUI and CLI.
type SessionService struct {
	store           *SessionStore
	activeSessionID string
	// snapshotsOn gates the pre-user-turn checkpoint hook (issue #21);
	// default on, disabled via config (session.snapshots.enabled=false).
	snapshotsOn bool
}

// NewSessionService creates a SessionService backed by the given store.
// On creation, it attempts to load the most recently updated
// non-archived session as the active session.
func NewSessionService(store *SessionStore) (*SessionService, error) {
	svc := &SessionService{
		store:       store,
		snapshotsOn: true,
	}
	// Try to restore the most recent non-archived session as active.
	summaries, err := store.List()
	if err != nil {
		return nil, fmt.Errorf("failed to list sessions on startup: %w", err)
	}
	if len(summaries) > 0 {
		svc.activeSessionID = summaries[0].ID
	}

	return svc, nil
}

// SetSnapshotsEnabled turns the pre-user-turn checkpoint hook on or off
// (config session.snapshots.enabled). The store's ring limit still applies.
func (s *SessionService) SetSnapshotsEnabled(on bool) { s.snapshotsOn = on }

// snapshotUserTurn best-effort captures the session state just before a user
// message is recorded (restore-to-message rewind). Non-user roles and empty
// sessions are skipped. Failures are logged and never block the turn: a
// missing snapshot degrades the feature, not the chat.
func (s *SessionService) snapshotUserTurn(role string, session *Session) {
	if !s.snapshotsOn || role != "user" || session == nil || len(session.Messages) == 0 {
		return
	}
	if _, err := s.store.SaveSnapshot(session, SnapshotTriggerPre); err != nil {
		log.Printf("session: warning: failed to snapshot session %s before user turn: %v", session.ID, err)
	}
}

// CreateSession creates a new session and sets it as active.
func (s *SessionService) CreateSession(title string) (*Session, error) {
	session := NewSession(title)
	if err := s.store.Save(session); err != nil {
		return nil, fmt.Errorf("failed to save session: %w", err)
	}
	s.activeSessionID = session.ID
	return session, nil
}

// BindProject attaches a registered remote project (id + display name) to the
// session (docs/git-tools/project-registry.md DP-7). The registry entry itself
// is validated by the caller; this only persists the binding.
func (s *SessionService) BindProject(sessionID, projectID, projectName string) error {
	sess, err := s.store.Load(sessionID)
	if err != nil {
		return fmt.Errorf("cannot bind project: %w", err)
	}
	sess.ProjectID = projectID
	sess.ProjectName = projectName
	sess.UpdatedAt = time.Now().UTC()
	return s.store.Save(sess)
}

// GetActiveSession returns the currently active session, or nil if none.
// Loading seeds the subdirectory-hint dedup set from the session so hints
// attached in a previous run are not re-attached on resume.
func (s *SessionService) GetActiveSession() (*Session, error) {
	if s.activeSessionID == "" {
		return nil, nil
	}
	session, err := s.store.Load(s.activeSessionID)
	if err != nil {
		return nil, err
	}
	if SeedHintedContextPathsHook != nil {
		SeedHintedContextPathsHook(session.HintedContextFiles)
	}
	return session, nil
}

// SetActiveSession switches to the session with the given ID.
func (s *SessionService) SetActiveSession(id string) error {
	if _, err := s.store.Load(id); err != nil {
		return fmt.Errorf("cannot switch to session %s: %w", id, err)
	}
	s.activeSessionID = id
	return nil
}

// ClearActiveSession clears the active session.
// The next user message will create a new session.
func (s *SessionService) ClearActiveSession() {
	s.activeSessionID = ""
}

// HasActiveSession returns whether there is a currently active session.
func (s *SessionService) HasActiveSession() bool {
	return s.activeSessionID != ""
}

// AddMessage appends a message to the active session.
// If no active session exists, a new one is created with a title
// derived from the first 60 characters of the content.
func (s *SessionService) AddMessage(role, content, thinking string) error {
	session, err := s.ensureActiveSession(role, content)
	if err != nil {
		return err
	}
	session.AddMessage(role, content, thinking)
	if BuildHintedPathsHook != nil {
		session.HintedContextFiles = BuildHintedPathsHook()
	}
	return s.store.Save(session)
}

// GetMessages returns the full message list for the session with the
// given ID. Returns an empty slice (nil, nil) when the ID is empty.
func (s *SessionService) GetMessages(id string) ([]Message, error) {
	if id == "" {
		return nil, nil
	}
	session, err := s.store.Load(id)
	if err != nil {
		return nil, err
	}
	return session.Messages, nil
}

// ActiveSessionID returns the ID of the currently active session, or ""
// when no session is active.
func (s *SessionService) ActiveSessionID() string {
	return s.activeSessionID
}

// RecordUsage appends a message with a token count to the active session.
// Like AddMessage, it creates a new session when none is active. The token
// count is the provider-reported usage when known, or an estimate.
func (s *SessionService) RecordUsage(role, content, thinking string, tokens int) error {
	return s.RecordUsageWithAttachments(role, content, thinking, tokens, nil)
}

// RecordUsageWithAttachments is RecordUsage plus a persisted attachment list.
func (s *SessionService) RecordUsageWithAttachments(role, content, thinking string, tokens int, atts []AttachmentRef) error {
	session, err := s.ensureActiveSession(role, content)
	if err != nil {
		return err
	}
	s.snapshotUserTurn(role, session)
	session.AddMessageWithMetaAndAttachments(role, content, thinking, tokens, MessageKindText, atts)
	if BuildHintedPathsHook != nil {
		session.HintedContextFiles = BuildHintedPathsHook()
	}
	return s.store.Save(session)
}

// RecordUsageInSession is RecordUsageWithAttachments targeting an explicit
// session id instead of the global active-session pointer. The agent-run
// path (web chat, channels) uses it because parallel runs in different
// sessions must not fight over that pointer: the last SetActiveSession
// would otherwise receive the other run's user turns (and, before
// HistoryBuilder resolved sessions per run, its whole history).
func (s *SessionService) RecordUsageInSession(id, role, content, thinking string, tokens int, atts []AttachmentRef) error {
	if id == "" {
		return fmt.Errorf("no session id")
	}
	session, err := s.store.Load(id)
	if err != nil {
		return err
	}
	s.snapshotUserTurn(role, session)
	session.AddMessageWithMetaAndAttachments(role, content, thinking, tokens, MessageKindText, atts)
	if BuildHintedPathsHook != nil {
		session.HintedContextFiles = BuildHintedPathsHook()
	}
	return s.store.Save(session)
}

// SetSummary persists the SummaryMessageID on the session. The ID is the
// sequence of the summary message that the summarizer appended.
func (s *SessionService) SetSummary(id, summaryMessageID string) error {
	if id == "" {
		return fmt.Errorf("no session id")
	}
	session, err := s.store.Load(id)
	if err != nil {
		return err
	}
	session.SummaryMessageID = summaryMessageID
	session.UpdatedAt = time.Now().UTC()
	return s.store.Save(session)
}

// AppendSummary appends a kind==summary message to the given session and
// updates its SummaryMessageID to point at the new message's sequence.
// This is the persistence path used by the async summarizer.
//
// PC-006 (prompt-cache D7): the summarizer merges the previous summary into
// the new one, so every prior in-context summary is evicted in the same save
// - the replayed head carries exactly one summary. One rewrite per
// compaction; the log line records direction, tokens before/after, reason.
func (s *SessionService) AppendSummary(id, content string) error {
	if id == "" {
		return fmt.Errorf("no session id")
	}
	session, err := s.store.Load(id)
	if err != nil {
		return err
	}
	before := 0
	for i := range session.Messages {
		msg := &session.Messages[i]
		if msg.Kind == MessageKindSummary && msg.InContext {
			before += util.EstimateTokens(msg.Content)
			msg.InContext = false
		}
	}
	session.AddMessageWithMeta("agent", content, "", 0, MessageKindSummary)
	after := util.EstimateTokens(content)
	direction := "add"
	if before > 0 {
		direction = "replace"
	}
	seq := session.Messages[len(session.Messages)-1].Sequence
	session.SummaryMessageID = fmt.Sprintf("%d", seq)
	session.UpdatedAt = time.Now().UTC()
	if err := s.store.Save(session); err != nil {
		return err
	}
	// Logged only after a successful save: a failed write must not claim a
	// rewrite that never landed.
	log.Printf("cache: rewrite direction=%s tokens %d->%d reason=summary", direction, before, after)
	return nil
}

// AddTaskRef associates a task with the active session.
func (s *SessionService) AddTaskRef(ref TaskRef) error {
	session, err := s.GetActiveSession()
	if err != nil {
		return err
	}
	if session == nil {
		return fmt.Errorf("no active session")
	}
	session.AddTaskRef(ref)
	return s.store.Save(session)
}

// SaveSession persists a session to the store. This is exported for use
// by context management (HistoryBuilder) which modifies session messages
// directly and needs to save without going through AddMessage.
func (s *SessionService) SaveSession(session *Session) error {
	return s.store.Save(session)
}

// Store returns the underlying SessionStore.
func (s *SessionService) Store() *SessionStore {
	return s.store
}

// DeleteSession removes a session by ID.
// If the deleted session was active, the active session is cleared.
func (s *SessionService) DeleteSession(id string) error {
	if id == s.activeSessionID {
		s.activeSessionID = ""
	}
	// Snapshots die with the session (covers the web delete handler and
	// CleanupStale through this single choke point). Best-effort.
	if err := s.store.DeleteSnapshots(id); err != nil {
		log.Printf("session: warning: failed to delete snapshots for %s: %v", id, err)
	}
	if err := s.store.Delete(id); err != nil {
		return err
	}
	// The once-per-session prompt-cache guard state dies with the session
	// too (PC-007): session IDs are never reused, so a stale entry would
	// only ever be dead memory.
	finops.CacheGuardForget(id)
	return nil
}

// RenameSession updates the title of a session without touching its messages.
func (s *SessionService) RenameSession(id, title string) error {
	if id == "" {
		return fmt.Errorf("no session id")
	}
	if title == "" {
		return fmt.Errorf("title must not be empty")
	}
	sess, err := s.store.Load(id)
	if err != nil {
		return err
	}
	sess.Title = title
	sess.UpdatedAt = time.Now().UTC()
	return s.store.Save(sess)
}

// ArchiveSession sets the archived flag on a session.
// If the archived session was active, the active session is cleared so the
// next message does not resume an archived conversation.
func (s *SessionService) ArchiveSession(id string) error {
	if id == s.activeSessionID {
		s.activeSessionID = ""
	}
	return s.store.Archive(id)
}

// UnarchiveSession clears the archived flag on a session.
func (s *SessionService) UnarchiveSession(id string) error {
	return s.store.Unarchive(id)
}

// ListSessions returns all non-archived sessions sorted by updated_at desc.
func (s *SessionService) ListSessions() ([]SessionSummary, error) {
	return s.store.List()
}

// ListArchivedSessions returns all archived sessions sorted by updated_at desc.
func (s *SessionService) ListArchivedSessions() ([]SessionSummary, error) {
	return s.store.ListArchived()
}

// SearchSessions returns non-archived sessions matching query in title,
// description or message content; an empty query lists everything.
func (s *SessionService) SearchSessions(query string) ([]SessionSummary, error) {
	return s.store.Search(query)
}

// CleanupStale removes sessions that have had no activity for longer
// than maxAge. Returns the number of sessions removed.
func (s *SessionService) CleanupStale(maxAge time.Duration) (int, error) {
	summaries, err := s.store.List()
	if err != nil {
		return 0, err
	}

	// Also check archived sessions for cleanup.
	archived, err := s.store.ListArchived()
	if err != nil {
		return 0, err
	}
	all := append(summaries, archived...)

	cutoff := time.Now().Add(-maxAge)
	removed := 0
	for _, summary := range all {
		// Never reap the session the user is in: a resumed conversation may
		// be older than maxAge but is actively in use, and deleting it would
		// silently start a fresh session on the next message.
		if summary.ID == s.activeSessionID {
			continue
		}
		if summary.UpdatedAt.Before(cutoff) {
			// DeleteSession (not store.Delete) so the session's snapshot
			// directory dies with it — stale snapshots must not accumulate.
			if err := s.DeleteSession(summary.ID); err != nil {
				// Log but continue cleaning up other sessions
				continue
			}
			removed++
		}
	}
	return removed, nil
}

// ensureActiveSession returns the active session, creating a new one
// if none exists. The title is derived from the first 60 chars of content.
func (s *SessionService) ensureActiveSession(role, content string) (*Session, error) {
	if s.activeSessionID != "" {
		session, err := s.store.Load(s.activeSessionID)
		if err == nil {
			return session, nil
		}
		// Active session file missing; clear and create new.
		s.activeSessionID = ""
	}

	// Create a new session. Title is the first 60 chars of the user's message.
	title := content
	if len(title) > 60 {
		title = title[:60] + "..."
	}
	if title == "" {
		title = "Untitled session"
	}

	session, err := s.CreateSession(title)
	if err != nil {
		return nil, err
	}
	return session, nil
}
