package util

import (
	"errors"
	"strings"
	"testing"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool/functiontool"
)

type rewriteStubArgs struct {
	Title string   `json:"title" doc:"title"`
	Tags  []string `json:"tags,omitempty" doc:"tags"`
	Limit int      `json:"limit,omitempty" doc:"limit"`
}

type rewriteStubOut struct {
	OK bool `json:"ok"`
}

type runnableTestTool interface {
	Run(ctx agent.Context, args any) (map[string]any, error)
}

// TestNewDocToolRewritesValidationErrors drives the real wrapped tool's Run
// with invalid raw args and pins the actionable rewritten messages.
func TestNewDocToolRewritesValidationErrors(t *testing.T) {
	toolT, err := NewDocTool(functiontool.Config{
		Name:        "create_task",
		Description: "Create a task. There is NO status field.",
	}, func(ctx agent.Context, input rewriteStubArgs) (rewriteStubOut, error) {
		return rewriteStubOut{OK: true}, nil
	})
	if err != nil {
		t.Fatalf("NewDocTool: %v", err)
	}
	rt := toolT.(runnableTestTool)
	ctx := agent.NewContext(&agent.ContextMock{})

	cases := []struct {
		name       string
		args       map[string]any
		wantSubstr []string
		rejectSub  []string
	}{
		{
			name: "unknown field",
			args: map[string]any{"title": "t", "status": "pending"},
			wantSubstr: []string{
				`create_task has no field "status".`,
				"Unknown field(s): status.",
				"Valid fields: limit, tags, title.",
			},
			rejectSub: []string{"unexpected additional properties"},
		},
		{
			name: "multiple unknown fields",
			args: map[string]any{"title": "t", "status": "pending", "owner": "me"},
			wantSubstr: []string{
				"Unknown field(s): owner, status.",
				"Valid fields: limit, tags, title.",
			},
		},
		{
			name: "stringified array for array field",
			args: map[string]any{"title": "t", "tags": `["a","b"]`},
			wantSubstr: []string{
				`tags must be a JSON array of strings, e.g. ["a","b"]. Do not send a stringified array.`,
			},
			rejectSub: []string{"has type"},
		},
		{
			name: "wrong scalar type",
			args: map[string]any{"title": "t", "limit": "five"},
			wantSubstr: []string{
				`limit must be an integer (got string).`,
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := rt.Run(ctx, c.args)
			if err == nil {
				t.Fatal("Run returned nil error, want validation error")
			}
			msg := err.Error()
			for _, want := range c.wantSubstr {
				if !strings.Contains(msg, want) {
					t.Errorf("error %q does not contain %q", msg, want)
				}
			}
			for _, reject := range c.rejectSub {
				if strings.Contains(msg, reject) {
					t.Errorf("error %q unexpectedly contains %q", msg, reject)
				}
			}
		})
	}
}

// TestNewDocToolPassesHandlerErrorsThrough verifies non-schema errors are
// not rewritten.
func TestNewDocToolPassesHandlerErrorsThrough(t *testing.T) {
	boom := errors.New("handler boom")
	toolT, err := NewDocTool(functiontool.Config{
		Name:        "create_task",
		Description: "Create a task.",
	}, func(ctx agent.Context, input rewriteStubArgs) (rewriteStubOut, error) {
		return rewriteStubOut{}, boom
	})
	if err != nil {
		t.Fatalf("NewDocTool: %v", err)
	}
	_, err = toolT.(runnableTestTool).Run(agent.NewContext(&agent.ContextMock{}), map[string]any{"title": "t"})
	if !errors.Is(err, boom) {
		t.Fatalf("Run error = %v, want handler error passthrough", err)
	}
}

// TestNewDocToolProcessRequestKeepsWrapper verifies the wrapper forwards
// packing but leaves itself (not the inner tool) in the LLM request.
func TestNewDocToolProcessRequestKeepsWrapper(t *testing.T) {
	toolT, err := NewDocTool(functiontool.Config{
		Name:        "create_task",
		Description: "Create a task.",
	}, func(ctx agent.Context, input rewriteStubArgs) (rewriteStubOut, error) {
		return rewriteStubOut{OK: true}, nil
	})
	if err != nil {
		t.Fatalf("NewDocTool: %v", err)
	}
	packer, ok := toolT.(interface {
		ProcessRequest(ctx agent.Context, req *model.LLMRequest) error
	})
	if !ok {
		t.Fatal("wrapped tool does not implement ProcessRequest")
	}
	req := &model.LLMRequest{}
	if err := packer.ProcessRequest(agent.NewContext(&agent.ContextMock{}), req); err != nil {
		t.Fatalf("ProcessRequest: %v", err)
	}
	if req.Tools["create_task"] != toolT {
		t.Fatalf("req.Tools[create_task] = %T, want wrapper %T", req.Tools["create_task"], toolT)
	}
}
