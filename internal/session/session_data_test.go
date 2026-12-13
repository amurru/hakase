package session

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// TestDescriptionTracksLatestUserMessage verifies the rolling description:
// it follows user turns only, collapses whitespace, and truncates.
func TestDescriptionTracksLatestUserMessage(t *testing.T) {
	s := NewSession("first")
	s.AddMessage("user", "how fast is the Syrian Hamster?", "")
	if s.Description != "how fast is the Syrian Hamster?" {
		t.Fatalf("description = %q, want the first user message", s.Description)
	}

	s.AddMessage("agent", "quite fast", "")
	if s.Description != "how fast is the Syrian Hamster?" {
		t.Fatalf("agent turn must not move the description, got %q", s.Description)
	}

	s.AddMessage("user", "and TOEFL in Latakia?\nsecond line", "")
	if s.Description != "and TOEFL in Latakia? second line" {
		t.Fatalf("description = %q, want whitespace collapsed", s.Description)
	}

	s.AddMessage("user", strings.Repeat("x", 200), "")
	if got := utf8.RuneCountInString(s.Description); got != 123 {
		t.Fatalf("long description runes = %d, want 120 + ellipsis", got)
	}

	for _, empty := range []string{"", "   \n\t "} {
		s.AddMessage("user", empty, "")
		if !strings.HasPrefix(s.Description, strings.Repeat("x", 120)) {
			t.Fatalf("empty user turn %q must keep the previous description, got %q", empty, s.Description)
		}
	}
}

func TestToolResultTruncationCountsRunes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		limit   int
		kind    string
		content string
		want    string
	}{
		{"ascii overflow", 0, MessageKindToolResult, strings.Repeat("a", 8193), strings.Repeat("a", 8192) + "\n...[truncated 1 chars]"},
		{"unicode below limit", 0, MessageKindToolResult, strings.Repeat("界", 4000), strings.Repeat("界", 4000)},
		{"unicode exact limit", 0, MessageKindToolResult, strings.Repeat("😀", 8192), strings.Repeat("😀", 8192)},
		{"unicode overflow", 0, MessageKindToolResult, strings.Repeat("a", 8191) + "界😀é", strings.Repeat("a", 8191) + "界\n...[truncated 2 chars]"},
		{"custom limit", 3, MessageKindToolResult, "a界😀é", "a界😀\n...[truncated 1 chars]"},
		{"text unaffected", 3, MessageKindText, "a界😀é", "a界😀é"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewSession("test")
			s.ToolOutputMaxChars = tc.limit
			s.AddMessageWithMeta("agent", tc.content, "", 0, tc.kind)
			got := s.Messages[0].Content
			if !utf8.ValidString(got) {
				t.Fatal("truncation produced invalid UTF-8")
			}
			if got != tc.want {
				t.Fatalf("unexpected persisted content: got %d runes, want %d", utf8.RuneCountInString(got), utf8.RuneCountInString(tc.want))
			}
		})
	}
}

func TestMessageJSONRoundTripNewFields(t *testing.T) {
	msg := Message{
		Role:      "agent",
		Content:   "hello world",
		Thinking:  "think",
		Timestamp: time.Now().UTC(),
		Tokens:    1234,
		Sequence:  7,
		InContext: false,
		Kind:      MessageKindToolResult,
	}
	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got Message
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Tokens != 1234 {
		t.Fatalf("Tokens = %d, want 1234", got.Tokens)
	}
	if got.Sequence != 7 {
		t.Fatalf("Sequence = %d, want 7", got.Sequence)
	}
	if got.InContext {
		t.Fatalf("InContext = true, want false (explicitly persisted)")
	}
	if got.Kind != MessageKindToolResult {
		t.Fatalf("Kind = %q, want %q", got.Kind, MessageKindToolResult)
	}
}

func TestMessageJSONRoundTripOmitEmpty(t *testing.T) {
	msg := Message{Role: "user", Content: "hi"}
	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// tokens/sequence/kind are omitempty; in_context is always present.
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal raw: %v", err)
	}
	if _, ok := raw["tokens"]; ok {
		t.Fatalf("tokens should be omitted when 0, got %v", raw["tokens"])
	}
	if _, ok := raw["in_context"]; !ok {
		t.Fatalf("in_context must always be present")
	}
}

func TestSequenceIncrementsPerMessage(t *testing.T) {
	s := NewSession("t")
	s.AddMessageWithMeta("user", "q1", "", 10, MessageKindText)
	s.AddMessageWithMeta("agent", "a1", "", 20, MessageKindText)
	s.AddMessageWithMeta("user", "q2", "", 30, MessageKindText)

	if len(s.Messages) != 3 {
		t.Fatalf("messages = %d, want 3", len(s.Messages))
	}
	for i, msg := range s.Messages {
		if msg.Sequence != int64(i) {
			t.Fatalf("Messages[%d].Sequence = %d, want %d", i, msg.Sequence, i)
		}
	}
	if !s.Messages[0].InContext || !s.Messages[1].InContext || !s.Messages[2].InContext {
		t.Fatalf("new messages must be in-context by default")
	}
	if s.Messages[0].Kind != MessageKindText {
		t.Fatalf("default kind = %q, want %q", s.Messages[0].Kind, MessageKindText)
	}
}

func TestAddMessageDelegatesToWithMeta(t *testing.T) {
	s := NewSession("t")
	s.AddMessage("user", "q", "think")
	if len(s.Messages) != 1 {
		t.Fatalf("messages = %d, want 1", len(s.Messages))
	}
	m := s.Messages[0]
	if m.Role != "user" || m.Content != "q" || m.Thinking != "think" {
		t.Fatalf("unexpected message: %+v", m)
	}
	if m.Kind != MessageKindText || m.Tokens != 0 || m.Sequence != 0 {
		t.Fatalf("metadata not defaulted: %+v", m)
	}
}

func TestSummaryMessageIDRoundTrip(t *testing.T) {
	s := NewSession("t")
	s.SummaryMessageID = "12"
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got Session
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.SummaryMessageID != "12" {
		t.Fatalf("SummaryMessageID = %q, want 12", got.SummaryMessageID)
	}
}

func TestNormalizeIngestedText(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		want  string
	}{
		{"crlf", "a\r\nb", "a\nb"},
		{"cr", "a\rb", "a\nb"},
		{"lf untouched", "a\nb", "a\nb"},
		{"nfd to nfc", "café", "café"},
		{"empty", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeIngestedText(tc.input); got != tc.want {
				t.Fatalf("NormalizeIngestedText(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestAddMessageNormalizesContent(t *testing.T) {
	s := NewSession("t")
	s.AddMessageWithMeta("user", "a\r\nb", "", 0, MessageKindText)
	if got := s.Messages[0].Content; got != "a\nb" {
		t.Fatalf("persisted content = %q, want LF-only", got)
	}
}

func TestAttachmentHashSnapshot(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/note.txt"
	if err := os.WriteFile(path, []byte("v1"), 0644); err != nil {
		t.Fatal(err)
	}
	s := NewSession("t")
	s.AddMessageWithMetaAndAttachments("user", "see", "", 0, MessageKindText,
		[]AttachmentRef{{Name: "note.txt", Path: path, MIME: "text/plain"}})
	if len(s.Messages) != 1 || len(s.Messages[0].Attachments) != 1 {
		t.Fatalf("attachment not persisted: %+v", s.Messages)
	}
	if h := s.Messages[0].Attachments[0].Hash; h == "" {
		t.Fatal("attachment hash not snapshotted at persist time")
	} else if h != HashAttachmentFile(path) {
		t.Fatalf("hash mismatch: %q", h)
	}
	// Drift: changed bytes hash differently.
	if err := os.WriteFile(path, []byte("v2"), 0644); err != nil {
		t.Fatal(err)
	}
	if h := HashAttachmentFile(path); h == s.Messages[0].Attachments[0].Hash {
		t.Fatal("changed file must hash differently (drift detectable)")
	}
}

func TestHashAttachmentFileRejectsUnsafePaths(t *testing.T) {
	for _, path := range []string{"", ".", "/nonexistent/hakase-attach.txt"} {
		if h := HashAttachmentFile(path); h != "" {
			t.Fatalf("HashAttachmentFile(%q) = %q, want empty", path, h)
		}
	}
	// Directories are not hashable.
	if h := HashAttachmentFile(t.TempDir()); h != "" {
		t.Fatalf("HashAttachmentFile(dir) = %q, want empty", h)
	}
	// Files over the cap fail safe instead of loading into memory. A
	// sparse truncate keeps the test instant.
	dir := t.TempDir()
	big := dir + "/big.bin"
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxAttachmentHashBytes + 1); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	if h := HashAttachmentFile(big); h != "" {
		t.Fatalf("HashAttachmentFile(oversize) = %q, want empty", h)
	}
	// A regular file at the boundary still hashes.
	small := dir + "/small.bin"
	if err := os.WriteFile(small, []byte("ok"), 0644); err != nil {
		t.Fatal(err)
	}
	if h := HashAttachmentFile(small); h == "" {
		t.Fatal("HashAttachmentFile(small regular file) must hash")
	}
}

func TestNormalizeLegacyMessages(t *testing.T) {
	// Legacy file: no in_context field anywhere -> all messages become true.
	legacy := &Session{Messages: []Message{
		{Role: "user", Content: "a"},
		{Role: "agent", Content: "b"},
	}}
	normalizeLegacyMessages(legacy)
	for i, msg := range legacy.Messages {
		if !msg.InContext {
			t.Fatalf("legacy message %d not normalized to in-context", i)
		}
	}

	// Context-managed file: some messages out-of-context -> untouched.
	managed := &Session{Messages: []Message{
		{Role: "user", Content: "a", InContext: false},
		{Role: "agent", Content: "b", InContext: true},
	}}
	normalizeLegacyMessages(managed)
	if managed.Messages[0].InContext {
		t.Fatalf("out-of-context message must stay out-of-context")
	}
	if !managed.Messages[1].InContext {
		t.Fatalf("in-context message must stay in-context")
	}
}
