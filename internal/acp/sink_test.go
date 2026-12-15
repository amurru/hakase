package acp

import (
	"bufio"
	"io"
	"strings"
	"testing"
	"time"

	"amurru/hakase/internal/interfaces"
)

// wireCollector reads the agent's wire output line by line into a channel so
// sink emits never block on the unbuffered pipe.
type wireCollector struct {
	lines chan string
}

// next returns the next wire line with a bounded wait.
func (w *wireCollector) next(t *testing.T) string {
	t.Helper()
	select {
	case line := <-w.lines:
		return line
	case <-time.After(5 * time.Second):
		t.Fatal("timed out reading wire")
		return ""
	}
}

// newWiredSink builds a turnSink over a Conn whose writer side a collector
// reads continuously.
func newWiredSink(t *testing.T, sessionID string) (*turnSink, *wireCollector) {
	t.Helper()
	agentIn, _ := io.Pipe()        // client -> agent (never written; Serve unused)
	clientR, agentOut := io.Pipe() // agent -> client
	conn := NewConn(agentIn, agentOut, nil, func(string, ...any) {})
	w := &wireCollector{lines: make(chan string, 64)}
	go func() {
		reader := bufio.NewReader(clientR)
		for {
			line, err := reader.ReadString('\n')
			if line != "" {
				w.lines <- line
			}
			if err != nil {
				return
			}
		}
	}()
	return newTurnSink(conn, sessionID, func(string, ...any) {}), w
}

func TestTurnSinkStreamsAnswerAndThinking(t *testing.T) {
	sink, wire := newWiredSink(t, "sess_1")

	sink.OnStream("sess_1", "answer text", "thinking text")

	wire1, wire2 := wire.next(t), wire.next(t)
	combined := wire1 + wire2
	for _, want := range []string{
		`"sessionUpdate":"agent_message_chunk"`,
		`"sessionUpdate":"agent_thought_chunk"`,
		"answer text",
		"thinking text",
		`"sessionId":"sess_1"`,
	} {
		if !strings.Contains(combined, want) {
			t.Fatalf("wire output %q missing %q", combined, want)
		}
	}
}

func TestTurnSinkToolCallsAndErrorLine(t *testing.T) {
	sink, wire := newWiredSink(t, "sess_2")

	sink.OnGraphEvent("sess_2", interfaces.GraphEvent{
		Type: interfaces.GraphToolStart, CallID: "call_9", Tool: "system_exec",
	})
	sink.OnGraphEvent("sess_2", interfaces.GraphEvent{
		Type: interfaces.GraphToolEnd, CallID: "call_9", Tool: "system_exec",
		OK: false, Result: `{"error":"boom"}`,
	})
	sink.OnLog("sess_2", "Error: provider exploded")

	if err := sink.errLine(); err != "provider exploded" {
		t.Fatalf("errLine = %q, want provider exploded", err)
	}

	var sawCall, sawUpdate bool
	for i := 0; i < 2; i++ {
		line := wire.next(t)
		if strings.Contains(line, `"sessionUpdate":"tool_call"`) {
			sawCall = true
			for _, want := range []string{`"toolCallId":"call_9"`, `"kind":"execute"`, `"status":"pending"`} {
				if !strings.Contains(line, want) {
					t.Fatalf("tool_call line %q missing %q", line, want)
				}
			}
		}
		if strings.Contains(line, `"sessionUpdate":"tool_call_update"`) {
			sawUpdate = true
			for _, want := range []string{`"status":"failed"`, `"rawOutput":{"error":"boom"}`} {
				if !strings.Contains(line, want) {
					t.Fatalf("tool_call_update line %q missing %q", line, want)
				}
			}
		}
	}
	if !sawCall || !sawUpdate {
		t.Fatalf("sawCall=%v sawUpdate=%v", sawCall, sawUpdate)
	}
}

func TestToolKindMapping(t *testing.T) {
	cases := map[string]string{
		"system_exec":        "execute",
		"python_interpreter": "execute",
		"write_file":         "edit",
		"list_files":         "read",
		"web_search":         "search",
		"fetch_url":          "fetch",
		"mcp_call_tool":      "other",
	}
	for name, want := range cases {
		if got := toolKind(name); got != want {
			t.Fatalf("toolKind(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestTurnSinkAcceptsUsageAndDoneSilently(t *testing.T) {
	sink, _ := newWiredSink(t, "sess_3")
	sink.OnUsage("sess_3", 100, 10, 0, 0.01, 5)
	sink.OnDone("sess_3")
	if err := sink.errLine(); err != "" {
		t.Fatalf("unexpected captured error %q", err)
	}
}
