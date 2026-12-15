package lsp

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"amurru/hakase/internal/config"
	"amurru/hakase/internal/sandbox"
)

// configLSPEnabled returns an enabled config with the built-in table.
func configLSPEnabled() config.LSPConfig {
	cfg := config.LSPConfig{Enabled: true}
	cfg.ApplyDefaults()
	return cfg
}

// testSandbox builds a paths-mode sandbox confined to dir.
func testSandbox(dir string) *sandbox.SandboxConfig {
	return &sandbox.SandboxConfig{
		Mode:           sandbox.SandboxModePaths,
		WorkspaceRoots: []string{dir},
		ReadRoots:      []string{dir},
	}
}

// newManagerForTools builds a manager whose startProc launches a fake
// server scripted for the tool tests: diagnostics on open, definition into
// helper.go, three references, hover markdown, nested document symbols,
// and a flat workspace symbol.
func newManagerForTools(t *testing.T, dir string) *Manager {
	t.Helper()
	m := &Manager{
		cfg:     configLSPEnabled(),
		roots:   []string{dir},
		clients: make(map[string]*Client),
		startProc: func(ctx context.Context, command string, args []string, opts ...SpawnOption) (Process, error) {
			s := startFakeServer(t, nil)
			s.mu.Lock()
			s.handlers[methodDidOpen] = func(id int64, params json.RawMessage) (any, *responseError) {
				var p didOpenTextDocumentParams
				_ = json.Unmarshal(params, &p)
				go func() {
					_ = s.notify(methodPublishDiagnostics, publishDiagnosticsParams{
						URI: p.TextDocument.URI,
						Diagnostics: []diagnostic{
							{Range: rangeSpan{Start: position{Line: 1, Character: 21}, End: position{Line: 1, Character: 30}}, Severity: severityError, Source: "go build", Message: "undefined: foo"},
							{Range: rangeSpan{Start: position{Line: 2, Character: 0}, End: position{Line: 2, Character: 5}}, Severity: severityWarning, Source: "govet", Message: "unused variable"},
							{Range: rangeSpan{Start: position{Line: 3, Character: 0}, End: position{Line: 3, Character: 1}}, Severity: severityHint, Source: "govet", Message: "hint three"},
							{Range: rangeSpan{Start: position{Line: 4, Character: 0}, End: position{Line: 4, Character: 1}}, Severity: severityInformation, Source: "govet", Message: "info four"},
						},
					})
				}()
				return nil, nil
			}
			s.handlers[methodDefinition] = func(id int64, params json.RawMessage) (any, *responseError) {
				return location{URI: pathToURI(dir + "/helper.go"), Range: rangeSpan{Start: position{Line: 1, Character: 5}, End: position{Line: 1, Character: 11}}}, nil
			}
			s.handlers[methodReferences] = func(id int64, params json.RawMessage) (any, *responseError) {
				return []location{
					{URI: pathToURI(dir + "/main.go"), Range: rangeSpan{Start: position{Line: 1, Character: 21}, End: position{Line: 1, Character: 27}}},
					{URI: pathToURI(dir + "/main.go"), Range: rangeSpan{Start: position{Line: 1, Character: 30}, End: position{Line: 1, Character: 36}}},
					{URI: pathToURI(dir + "/use.go"), Range: rangeSpan{Start: position{Line: 1, Character: 14}, End: position{Line: 1, Character: 20}}},
				}, nil
			}
			s.handlers[methodHover] = func(id int64, params json.RawMessage) (any, *responseError) {
				return hoverResult{Contents: "```go\nfunc helper()\n```"}, nil
			}
			s.handlers[methodDocumentSymbol] = func(id int64, params json.RawMessage) (any, *responseError) {
				return []documentSymbolItem{{
					Name:  "main",
					Kind:  12,
					Range: rangeSpan{Start: position{Line: 1, Character: 0}, End: position{Line: 1, Character: 20}},
					Children: []documentSymbolItem{{
						Name:  "closure",
						Kind:  13,
						Range: rangeSpan{Start: position{Line: 1, Character: 5}, End: position{Line: 1, Character: 15}},
					}},
				}}, nil
			}
			s.handlers[methodWorkspaceSymbol] = func(id int64, params json.RawMessage) (any, *responseError) {
				return []symbolInformation{{
					Name:     "main",
					Kind:     12,
					Location: location{URI: pathToURI(dir + "/main.go"), Range: rangeSpan{Start: position{Line: 1, Character: 5}, End: position{Line: 1, Character: 9}}},
				}}, nil
			}
			s.mu.Unlock()
			return s.proc, nil
		},
	}
	return m
}

// waitDiagnostics polls until the client has diagnostics for uri.
func waitDiagnostics(t *testing.T, c *Client, uri string) []diagnostic {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if d := c.Diagnostics(uri); len(d) > 0 {
			return d
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("diagnostics for %s never arrived", uri)
	return nil
}
