package tui

import (
	"amurru/hakase/internal/session"
	"context"
	"regexp"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// ansiStrip removes SGR escape sequences so rendered output can be asserted
// on as plain text.
var ansiStrip = regexp.MustCompile("\x1b\\[[0-9;]*m")

func TestParseSlashCommand(t *testing.T) {
	cases := []struct {
		text string
		name string
		args string
		ok   bool
	}{
		{"/exit", "exit", "", true},
		{"/compact focus on auth", "compact", "focus on auth", true},
		{"/compact  focus on auth  ", "compact", "focus on auth", true},
		{"/", "", "", false},
		{"/ ", "", "", false},
		{"hello", "", "", false},
		{"/ help", "help", "", true}, // leading slash then space: name "help"
		{"", "", "", false},
	}
	for _, c := range cases {
		name, args, ok := parseSlashCommand(c.text)
		if name != c.name || args != c.args || ok != c.ok {
			t.Fatalf("parseSlashCommand(%q) = (%q, %q, %v), want (%q, %q, %v)",
				c.text, name, args, ok, c.name, c.args, c.ok)
		}
	}
}

func TestFindSlashCommandByNameAndAlias(t *testing.T) {
	if cmd := FindSlashCommand("compact"); cmd == nil || cmd.Name != "compact" {
		t.Fatalf("FindSlashCommand(compact) = %v", cmd)
	}
	if cmd := FindSlashCommand("COMPACT"); cmd == nil || cmd.Name != "compact" {
		t.Fatalf("findSlashCommand should be case-insensitive")
	}
	if cmd := FindSlashCommand("quit"); cmd == nil || cmd.Name != "exit" {
		t.Fatalf("FindSlashCommand(quit) should resolve to exit via alias")
	}
	if cmd := FindSlashCommand("bogus"); cmd != nil {
		t.Fatalf("FindSlashCommand(bogus) = %v, want nil", cmd)
	}
}

func TestRunSlashCommandExitReturnsQuit(t *testing.T) {
	m := newTestModel(t)

	// Dispatch via the enter path: /exit must produce a command and never
	// reach the runner.
	model, cmd := m.sendInput("/exit")
	mm := model
	if cmd == nil {
		t.Fatal("/exit must return a quit command")
	}
	if mm.IsProcessing {
		t.Fatal("/exit must not set isProcessing")
	}
	if len(mm.chatHistory) != 0 {
		t.Fatalf("/exit must not append to chat history")
	}
}

func TestRunSlashCommandUnknownLogsAndConsumes(t *testing.T) {
	m := newTestModel(t)
	model, cmd := m.sendInput("/bogus")
	mm := model
	if cmd != nil {
		t.Fatalf("unknown command must not return a command, got %v", cmd)
	}
	if mm.IsProcessing {
		t.Fatal("unknown command must not set isProcessing")
	}
	if mm.input.Value() != "" {
		t.Fatalf("unknown command input must be consumed (reset), got %q", mm.input.Value())
	}
	found := false
	for _, l := range mm.logLines {
		if strings.Contains(l, "unknown command") {
			found = true
		}
	}
	if !found {
		t.Fatalf("unknown command must log a hint, got %v", mm.logLines)
	}
}

func TestSlashNewClearsSessionAndHistory(t *testing.T) {
	m := newModelWithSvc(t)
	m.chatHistory = []ChatMessage{{Role: "user", Content: "old"}}
	m.attachments = []attachment{{ID: 1, Label: "[image 1]"}}

	model, cmd := m.sendInput("/new")
	mm := model
	if cmd != nil {
		t.Fatalf("/new returned unexpected cmd %v", cmd)
	}
	if len(mm.chatHistory) != 0 {
		t.Fatalf("/new must clear chat history")
	}
	if len(mm.attachments) != 0 {
		t.Fatalf("/new must clear attachments")
	}
}

func TestSlashSessionsOpensChooser(t *testing.T) {
	m := newTestModel(t)
	model, _ := m.sendInput("/sessions")
	mm := model
	if !mm.showSessionList {
		t.Fatal("/sessions must open the session chooser")
	}
}

func TestSlashHelpOpensHelpOverlay(t *testing.T) {
	m := newTestModel(t)
	model, _ := m.sendInput("/help")
	mm := model
	if !mm.showHelp {
		t.Fatal("/help must open the help overlay")
	}
}

func TestSlashCommandNotSentWhenProcessing(t *testing.T) {
	m := newTestModel(t)
	m.IsProcessing = true
	// Non-exit commands are blocked with a hint while processing.
	model, cmd := m.sendInput("/new")
	mm := model
	if cmd != nil {
		t.Fatalf("/new while processing must not run, got cmd %v", cmd)
	}
	if len(mm.chatHistory) != 0 {
		t.Fatal("blocked /new must not touch history")
	}
}

func TestCommandMenuFiltersAndNavigates(t *testing.T) {
	m := newTestModel(t)
	m.input.SetValue("/c")
	m.input.CursorEnd()

	if !m.commandMenuOpen() {
		t.Fatal("input starting with / must open the command menu")
	}
	filtered := m.filteredCommands()
	if len(filtered) != 1 || filtered[0].Name != "compact" {
		t.Fatalf("filter /c = %v, want [compact]", commandNames(filtered))
	}

	// Tab completes the highlighted command into the input.
	model, cmd := m.Update(keyMsg("tab"))
	mm := model.(*AppModel)
	if cmd != nil {
		t.Fatalf("tab completion must not return a command")
	}
	if got := mm.input.Value(); got != "/compact" {
		t.Fatalf("tab completion = %q, want /compact", got)
	}
}

func TestCommandMenuEnterRunsTypedCommand(t *testing.T) {
	m := newModelWithSvc(t)
	m.chatHistory = []ChatMessage{{Role: "user", Content: "old"}}
	model, _ := m.sendInput("/new")
	mm := model
	if len(mm.chatHistory) != 0 {
		t.Fatalf("enter with /new in command menu must run /new, not send a message")
	}
}

func TestEscInCommandMenuClearsInput(t *testing.T) {
	m := newTestModel(t)
	m.input.SetValue("/comp")
	m.input.CursorEnd()
	model, cmd := m.Update(keyMsg("esc"))
	mm := model.(*AppModel)
	if cmd != nil {
		t.Fatalf("esc in command menu must not return a command")
	}
	if mm.input.Value() != "" {
		t.Fatalf("esc in command menu must clear the input, got %q", mm.input.Value())
	}
}

func TestCommandMenuViewWrapsLongDescriptions(t *testing.T) {
	m := newTestModel(t)
	m.input.SetValue("/")
	m.input.CursorEnd()

	menu := m.commandMenuView()
	if menu == "" {
		t.Fatal("command menu must render")
	}
	// Every command description must be fully surfaced; wrapping may split a
	// description across lines (with the box border in between), so check the
	// words appear in order after stripping ANSI codes.
	plain := ansiStrip.ReplaceAllString(menu, "")
	menuWords := strings.Fields(plain)
	for _, c := range builtinCommands {
		if !isSubsequence(menuWords, strings.Fields(c.Description)) {
			t.Fatalf("command menu must surface full description for /%s, got:\n%s", c.Name, menu)
		}
	}
}

// isSubsequence reports whether want appears as a subsequence of have (in
// order, not necessarily contiguous).
func isSubsequence(have, want []string) bool {
	i := 0
	for _, w := range have {
		if i < len(want) && w == want[i] {
			i++
		}
	}
	return i == len(want)
}

func TestWrapCommandDesc(t *testing.T) {
	got := wrapCommandDesc("aa bb cc dd", 5, 2)
	want := "aa bb\n  cc\n  dd"
	if got != want {
		t.Fatalf("wrapCommandDesc = %q, want %q", got, want)
	}
	// Width large enough for one line: no wrap.
	if got := wrapCommandDesc("aa bb", 80, 0); got != "aa bb" {
		t.Fatalf("wrapCommandDesc short = %q, want %q", got, "aa bb")
	}
}

// commandNames extracts command names for assertion messages.
func commandNames(cmds []SlashCommand) []string {
	out := make([]string, 0, len(cmds))
	for _, c := range cmds {
		out = append(out, c.Name)
	}
	return out
}

// sendInput types text into the input and presses Enter through the real
// Update path, returning the resulting model and command.
func (m *AppModel) sendInput(text string) (*AppModel, tea.Cmd) {
	m.input.SetValue(text)
	m.input.CursorEnd()
	model, cmd := m.Update(keyMsg("enter"))
	return model.(*AppModel), cmd
}

// TestSlashCommandModelRemoved pins the H2 re-review decision: the /model
// switch claimed "applies to the next turn" but only updated the TUI
// display - the ADK runner bakes the model into its agents at SetupRunner
// time and exposes no per-turn swap, so the claim was false. The command
// is removed (not rewired) until a real runner-model swap lands; the
// active model still shows in the status bar from modelName.
func TestSlashCommandModelRemoved(t *testing.T) {
	if cmd := FindSlashCommand("model"); cmd != nil {
		t.Fatalf("FindSlashCommand(model) = %+v, want nil (switch removed as unwired)", cmd)
	}
	m := newTestModel(t)
	mm, _ := m.sendInput("/model foo-bar")
	found := false
	for _, l := range mm.logLines {
		if strings.Contains(l, "unknown command") && strings.Contains(l, "model") {
			found = true
		}
	}
	if !found {
		t.Fatalf("/model should be rejected as unknown, got %v", mm.logLines)
	}
	if mm.modelName != "test-model" {
		t.Fatalf("/model must not change the model, got %q", mm.modelName)
	}
}

// newModelWithSvc builds a TUI model backed by a real session service (needed
// for /new and other session-touching commands).
func newModelWithSvc(t *testing.T) *AppModel {
	t.Helper()
	store, err := session.NewSessionStore(t.TempDir() + "/sessions")
	if err != nil {
		t.Fatalf("session.NewSessionStore: %v", err)
	}
	svc, err := session.NewSessionService(store)
	if err != nil {
		t.Fatalf("session.NewSessionService: %v", err)
	}
	m := newModel(context.Background(), nil, svc, 100, true, "test-model", "")
	model, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	return model.(*AppModel)
}

// ResumeActiveSession must render the active conversation into the chat pane.
// --continue used to keep appending to a session whose history was invisible.
func TestResumeActiveSessionLoadsHistory(t *testing.T) {
	m := newModelWithSvc(t)
	if _, err := m.sessionService.CreateSession("old topic"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := m.sessionService.RecordUsage("user", "first question", "", 5); err != nil {
		t.Fatalf("RecordUsage user: %v", err)
	}
	if err := m.sessionService.RecordUsage("agent", "first answer", "", 5); err != nil {
		t.Fatalf("RecordUsage agent: %v", err)
	}

	// A fresh model at process start has an empty chat pane.
	fresh := newModel(context.Background(), nil, m.sessionService, 100, true, "test-model", "")
	freshModel, _ := fresh.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	mm := freshModel.(*AppModel)
	if len(mm.chatHistory) != 0 {
		t.Fatalf("fresh model chat history = %d, want 0", len(mm.chatHistory))
	}

	sess := mm.ResumeActiveSession()
	if sess == nil {
		t.Fatal("expected the active session to resume")
	}
	if len(mm.chatHistory) != 2 {
		t.Fatalf("resumed chat history = %d, want 2", len(mm.chatHistory))
	}
	if mm.chatHistory[0].Role != "user" || mm.chatHistory[0].Content != "first question" {
		t.Fatalf("first resumed message = %+v", mm.chatHistory[0])
	}
	// Old turns must not be re-persisted by the next run's done handler.
	if mm.runStartHistoryLen != 2 {
		t.Fatalf("runStartHistoryLen = %d, want 2", mm.runStartHistoryLen)
	}
	rendered := ansiStrip.ReplaceAllString(mm.View().Content, "")
	if !strings.Contains(rendered, "first question") {
		t.Fatalf("resumed history not rendered:\n%s", rendered)
	}
}

// TestResumeActiveSessionPinsLatestTurnAfterResize pins the launch order: the
// session loads before the first resize (viewport height unknown), so the
// first resize must pin the chat to the newest turn instead of leaving a long
// transcript at its oldest messages.
func TestResumeActiveSessionPinsLatestTurnAfterResize(t *testing.T) {
	m := newModelWithSvc(t)
	if _, err := m.sessionService.CreateSession("long conversation"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	for i := 0; i < 40; i++ {
		if err := m.sessionService.RecordUsage("user", strings.Repeat("question ", 5), "", 50); err != nil {
			t.Fatalf("RecordUsage user: %v", err)
		}
		if err := m.sessionService.RecordUsage("agent", strings.Repeat("answer ", 10), "", 50); err != nil {
			t.Fatalf("RecordUsage agent: %v", err)
		}
	}

	// Launch order: resume before the first WindowSizeMsg.
	fresh := newModel(context.Background(), nil, m.sessionService, 100, true, "test-model", "")
	if sess := fresh.ResumeActiveSession(); sess == nil {
		t.Fatal("expected the active session to resume")
	}
	model, _ := fresh.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	mm := model.(*AppModel)

	if max := mm.maxChatScrollOffset(); max == 0 {
		t.Fatal("fixture should exceed one viewport")
	}
	if mm.chatScrollOffset != mm.maxChatScrollOffset() {
		t.Fatalf("resumed chat not pinned to the latest turn: offset=%d max=%d",
			mm.chatScrollOffset, mm.maxChatScrollOffset())
	}
}
