package acp

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"amurru/hakase/internal/interfaces"
)

// approveClientCaps are the capabilities a gate-capable client advertises.
func gateClientCaps() map[string]any {
	return map[string]any{
		"elicitation": map[string]any{"form": map[string]any{}},
	}
}

func TestAskApprovalAllowAndReject(t *testing.T) {
	t.Run("allow", func(t *testing.T) {
		runner := &fakeRunner{answer: "ok", block: true}
		srv, client := setupServer(t, runner, gateClientCaps())
		gates := newTestGates(t, srv)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go client.respondTo(ctx, func(method string, params map[string]any) (any, *RPCError) {
			if method != "session/request_permission" {
				t.Fatalf("unexpected client request %q", method)
			}
			return map[string]any{
				"outcome": map[string]any{"outcome": "selected", "optionId": "allow"},
			}, nil
		})

		approved, err := gates.AskApproval(ctx, approvalRequest())
		if err != nil || !approved {
			t.Fatalf("AskApproval = %v, %v; want approved", approved, err)
		}
	})

	t.Run("reject", func(t *testing.T) {
		runner := &fakeRunner{answer: "ok", block: true}
		srv, client := setupServer(t, runner, gateClientCaps())
		gates := newTestGates(t, srv)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go client.respondTo(ctx, func(string, map[string]any) (any, *RPCError) {
			return map[string]any{
				"outcome": map[string]any{"outcome": "selected", "optionId": "reject"},
			}, nil
		})

		approved, err := gates.AskApproval(ctx, approvalRequest())
		if err != nil || approved {
			t.Fatalf("AskApproval = %v, %v; want rejected without error", approved, err)
		}
	})

	t.Run("cancelled outcome", func(t *testing.T) {
		runner := &fakeRunner{answer: "ok", block: true}
		srv, client := setupServer(t, runner, gateClientCaps())
		gates := newTestGates(t, srv)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go client.respondTo(ctx, func(string, map[string]any) (any, *RPCError) {
			return map[string]any{
				"outcome": map[string]any{"outcome": "cancelled"},
			}, nil
		})

		approved, err := gates.AskApproval(ctx, approvalRequest())
		if err != nil || approved {
			t.Fatalf("AskApproval = %v, %v; want rejected without error", approved, err)
		}
	})

	t.Run("unknown risk under allow mode still asks", func(t *testing.T) {
		// ApproveExec reaches the gate in mode=allow exactly for unknown
		// risk, flow asks and disable_bypass: none may auto-approve here.
		runner := &fakeRunner{answer: "ok", block: true}
		srv, client := setupServer(t, runner, gateClientCaps())
		gates := newTestGates(t, srv)
		gates.approvalC.Mode = "allow"

		asked := make(chan string, 1)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		go client.respondTo(ctx, func(method string, params map[string]any) (any, *RPCError) {
			if method != "session/request_permission" {
				t.Fatalf("unexpected client request %q", method)
			}
			opts, _ := params["options"].([]any)
			asked <- fmt.Sprintf("%d options", len(opts))
			return map[string]any{
				"outcome": map[string]any{"outcome": "selected", "optionId": "allow"},
			}, nil
		})

		req := approvalRequest()
		req.Risk = "unknown"
		approved, err := gates.AskApproval(ctx, req)
		if err != nil || !approved {
			t.Fatalf("unknown-risk ask under allow mode = %v, %v; want asked and approved", approved, err)
		}
		select {
		case got := <-asked:
			if got != "2 options" {
				t.Fatalf("permission options = %q, want 2 options", got)
			}
		case <-ctx.Done():
			t.Fatal("permission request never reached the client")
		}
	})

	t.Run("unrecognized option is a rejection", func(t *testing.T) {
		runner := &fakeRunner{answer: "ok", block: true}
		srv, client := setupServer(t, runner, gateClientCaps())
		gates := newTestGates(t, srv)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go client.respondTo(ctx, func(string, map[string]any) (any, *RPCError) {
			return map[string]any{
				"outcome": map[string]any{"outcome": "selected", "optionId": "surprise"},
			}, nil
		})

		approved, _ := gates.AskApproval(ctx, approvalRequest())
		if approved {
			t.Fatal("unrecognized optionId must not approve")
		}
	})
}

func TestAskApprovalFailClosed(t *testing.T) {
	t.Run("deny mode short-circuits", func(t *testing.T) {
		runner := &fakeRunner{answer: "ok", block: true}
		srv, _ := setupServer(t, runner, gateClientCaps())
		gates := newTestGates(t, srv)
		gates.approvalC.Mode = "deny"

		approved, err := gates.AskApproval(context.Background(), approvalRequest())
		if err != nil || approved {
			t.Fatalf("deny mode = %v, %v; want denied without error", approved, err)
		}
	})

	t.Run("no connection refuses", func(t *testing.T) {
		runner := &fakeRunner{answer: "ok", block: true}
		srv, _ := setupServer(t, runner, gateClientCaps())
		gates := NewGates(srv,
			interfaces.ApprovalConfig{Mode: "interactive", ExpirySeconds: 5},
			interfaces.ClarifyConfig{ExpirySeconds: 5},
			func(string, ...any) {},
		)

		_, err := gates.AskApproval(context.Background(), approvalRequest())
		if err == nil {
			t.Fatal("missing connection must fail closed")
		}
	})
}

func TestAskApprovalFlowAskNeverAutoAllows(t *testing.T) {
	runner := &fakeRunner{answer: "ok", block: true}
	srv, client := setupServer(t, runner, gateClientCaps())
	gates := newTestGates(t, srv)
	gates.approvalC.Mode = "allow"

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go client.respondTo(ctx, func(string, map[string]any) (any, *RPCError) {
		return map[string]any{
			"outcome": map[string]any{"outcome": "selected", "optionId": "reject"},
		}, nil
	})

	req := approvalRequest()
	req.FlowReason = "flow-guard ask"
	approved, err := gates.AskApproval(ctx, req)
	if err != nil || approved {
		t.Fatalf("flow ask under allow mode = %v, %v; want asked and rejected", approved, err)
	}
}

func TestAskClarifyFormMode(t *testing.T) {
	runner := &fakeRunner{answer: "ok", block: true}
	srv, client := setupServer(t, runner, gateClientCaps())
	gates := newTestGates(t, srv)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go client.respondTo(ctx, func(method string, params map[string]any) (any, *RPCError) {
		if method != "elicitation/create" {
			t.Fatalf("unexpected client request %q", method)
		}
		if params["mode"] != "form" {
			t.Fatalf("elicitation mode = %v, want form", params["mode"])
		}
		if params["message"] != "Proceed?" {
			t.Fatalf("elicitation message = %v, want the question", params["message"])
		}
		return map[string]any{
			"action":  "accept",
			"content": map[string]any{"answer": "go ahead"},
		}, nil
	})

	res, err := gates.AskClarify(ctx, interfaces.ClarifyRequest{Question: "Proceed?", SessionID: "s1"})
	if err != nil {
		t.Fatalf("AskClarify: %v", err)
	}
	if len(res.Answer) != 1 || res.Answer[0] != "go ahead" {
		t.Fatalf("clarify answer = %v, want [go ahead]", res.Answer)
	}
}

func TestAskClarifyMalformedAcceptedContent(t *testing.T) {
	multiReq := interfaces.ClarifyRequest{
		Question:    "Pick a branch",
		SessionID:   "s1",
		Choices:     []string{"main", "dev"},
		MultiSelect: true,
	}
	cases := []struct {
		name       string
		req        interfaces.ClarifyRequest
		content    any
		wantErr    bool
		wantAnswer []string
	}{
		{
			name:    "wrong answer type",
			req:     interfaces.ClarifyRequest{Question: "Proceed?", SessionID: "s1"},
			content: map[string]any{"answer": 42},
			wantErr: true,
		},
		{
			name:    "missing answer field",
			req:     interfaces.ClarifyRequest{Question: "Proceed?", SessionID: "s1"},
			content: map[string]any{},
			wantErr: true,
		},
		{
			name:       "valid string answer",
			req:        interfaces.ClarifyRequest{Question: "Proceed?", SessionID: "s1"},
			content:    map[string]any{"answer": "go ahead"},
			wantAnswer: []string{"go ahead"},
		},
		{
			name:    "missing answers field",
			req:     multiReq,
			content: map[string]any{},
			wantErr: true,
		},
		{
			name:       "valid multiselect answers",
			req:        multiReq,
			content:    map[string]any{"answers": []string{"main", "dev"}},
			wantAnswer: []string{"main", "dev"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{answer: "ok", block: true}
			srv, client := setupServer(t, runner, gateClientCaps())
			gates := newTestGates(t, srv)

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			go client.respondTo(ctx, func(string, map[string]any) (any, *RPCError) {
				return map[string]any{"action": "accept", "content": tc.content}, nil
			})

			res, err := gates.AskClarify(ctx, tc.req)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("AskClarify = %+v, nil; want malformed-response error", res)
				}
				return
			}
			if err != nil {
				t.Fatalf("AskClarify: %v", err)
			}
			if !slices.Equal(res.Answer, tc.wantAnswer) {
				t.Fatalf("clarify answer = %v, want %v", res.Answer, tc.wantAnswer)
			}
		})
	}
}

func TestAskClarifyUnsupportedFailsClosed(t *testing.T) {
	runner := &fakeRunner{answer: "ok", block: true}
	srv, _ := setupServer(t, runner, nil) // no elicitation capability
	gates := newTestGates(t, srv)

	_, err := gates.AskClarify(context.Background(), interfaces.ClarifyRequest{Question: "Proceed?"})
	if err == nil {
		t.Fatal("clarify without elicitation support must fail closed")
	}
}

func TestAskClarifyDeclineAndTimeout(t *testing.T) {
	t.Run("decline", func(t *testing.T) {
		runner := &fakeRunner{answer: "ok", block: true}
		srv, client := setupServer(t, runner, gateClientCaps())
		gates := newTestGates(t, srv)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		go client.respondTo(ctx, func(string, map[string]any) (any, *RPCError) {
			return map[string]any{"action": "decline"}, nil
		})

		res, err := gates.AskClarify(ctx, interfaces.ClarifyRequest{Question: "Proceed?"})
		if err != nil || !res.Canceled {
			t.Fatalf("decline = %+v, %v; want Canceled", res, err)
		}
	})

	t.Run("no answer times out", func(t *testing.T) {
		runner := &fakeRunner{answer: "ok", block: true}
		srv, client := setupServer(t, runner, gateClientCaps())
		gates := newTestGates(t, srv)
		gates.clarifyC.ExpirySeconds = 1

		// A real client keeps reading the wire even when it never answers;
		// drain so the gate's request write completes, but answer nothing.
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go client.drain(ctx)

		res, err := gates.AskClarify(context.Background(), interfaces.ClarifyRequest{Question: "Proceed?"})
		if err != nil {
			t.Fatalf("timeout clarify returned error: %v", err)
		}
		if !res.TimedOut {
			t.Fatalf("clarify result = %+v, want TimedOut", res)
		}
	})
}

// approvalRequest is a representative tool approval ask.
func approvalRequest() interfaces.ApprovalRequest {
	return interfaces.ApprovalRequest{
		Tool:      "system_exec",
		Command:   "rm -rf build/",
		Risk:      "medium",
		Reason:    "clean build output",
		SessionID: "sess_test",
	}
}

// newTestGates builds gates sharing the server's already-attached connection.
// The gates need their own SetConn because Conn is created inside setupServer;
// grab it from the server.
func newTestGates(t *testing.T, srv *Server) *Gates {
	t.Helper()
	gates := NewGates(srv,
		interfaces.ApprovalConfig{Mode: "interactive", ExpirySeconds: 5},
		interfaces.ClarifyConfig{ExpirySeconds: 5},
		func(string, ...any) {},
	)
	if srv.conn == nil {
		t.Fatal("server has no connection")
	}
	gates.SetConn(srv.conn)
	return gates
}
