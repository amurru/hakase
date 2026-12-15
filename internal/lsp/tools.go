// tools.go - the lsp_* agent tools (docs/lsp-tools/spec.md LT-004): one
// diagnostics surface, three navigation surfaces, one symbol surface.
// Paths resolve through the sandbox before any file URI reaches the
// server; every list result is capped by lsp.max_results.
package lsp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"amurru/hakase/internal/sandbox"
	"amurru/hakase/internal/util"

	"github.com/google/jsonschema-go/jsonschema"
	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
)

// DiagnosticsToolInput is the lsp_diagnostics argument schema.
type DiagnosticsToolInput struct {
	Path     string `json:"path,omitempty" doc:"File to diagnose. Relative to the working directory. Omit to list every published diagnostic across all files."`
	SettleMS int    `json:"settle_ms,omitempty" doc:"Milliseconds to wait for the server to finish publishing diagnostics after opening the file (default 750, max 5000)."`
	Offset   int    `json:"offset,omitempty" doc:"0-based index into the full result list; pass next_offset from a previous page. Default 0."`
}

// DiagnosticItem is one diagnostic rendered for the agent.
type DiagnosticItem struct {
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
	EndLine  int    `json:"end_line,omitempty"`
	Severity string `json:"severity,omitempty"`
	Message  string `json:"message"`
	Source   string `json:"source,omitempty"`
}

// FileDiagnostics groups one file's diagnostics.
type FileDiagnostics struct {
	Path        string           `json:"path"`
	Diagnostics []DiagnosticItem `json:"diagnostics"`
}

// DiagnosticsToolOutput is the lsp_diagnostics return payload.
type DiagnosticsToolOutput struct {
	Files      []FileDiagnostics `json:"files,omitempty"`
	Total      int               `json:"total"`
	Truncated  bool              `json:"truncated,omitempty"`
	Note       string            `json:"note,omitempty"`
	NextOffset int               `json:"next_offset,omitempty" doc:"Offset to pass as the next call's offset when has_more."`
	HasMore    bool              `json:"has_more,omitempty"`
}

// PositionToolInput is the shared argument schema of definition/references/
// hover: a file plus a 1-based line and column.
type PositionToolInput struct {
	Path      string `json:"path" doc:"File containing the symbol. Relative to the working directory."`
	Line      int    `json:"line" doc:"1-based line of the symbol."`
	Character int    `json:"character" doc:"1-based column of the symbol."`
}

// DefinitionToolInput adds pagination to the position schema for
// lsp_definition, which can return several locations (e.g. overload sites).
type DefinitionToolInput struct {
	Path      string `json:"path" doc:"File containing the symbol. Relative to the working directory."`
	Line      int    `json:"line" doc:"1-based line of the symbol."`
	Character int    `json:"character" doc:"1-based column of the symbol."`
	Offset    int    `json:"offset,omitempty" doc:"0-based index into the full result list; pass next_offset from a previous page. Default 0."`
}

// ReferencesToolInput adds include_declaration to the position schema.
type ReferencesToolInput struct {
	Path               string `json:"path" doc:"File containing the symbol. Relative to the working directory."`
	Line               int    `json:"line" doc:"1-based line of the symbol."`
	Character          int    `json:"character" doc:"1-based column of the symbol."`
	IncludeDeclaration bool   `json:"include_declaration,omitempty" doc:"Include the declaration site among the references (default false)."`
	Offset             int    `json:"offset,omitempty" doc:"0-based index into the full result list; pass next_offset from a previous page. Default 0."`
}

// Location is one definition/reference hit.
type Location struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Column  int    `json:"column"`
	Snippet string `json:"snippet,omitempty"`
}

// LocationsToolOutput is the lsp_definition/lsp_references return payload.
type LocationsToolOutput struct {
	Locations  []Location `json:"locations"`
	Total      int        `json:"total"`
	Truncated  bool       `json:"truncated,omitempty"`
	NextOffset int        `json:"next_offset,omitempty" doc:"Offset to pass as the next call's offset when has_more."`
	HasMore    bool       `json:"has_more,omitempty"`
}

// HoverToolOutput is the lsp_hover return payload.
type HoverToolOutput struct {
	Contents string `json:"contents"`
	Found    bool   `json:"found"`
}

// SymbolsToolInput is the lsp_symbols argument schema.
type SymbolsToolInput struct {
	Path   string `json:"path,omitempty" doc:"File to list symbols for (document symbols). Omit to search the whole workspace."`
	Query  string `json:"query,omitempty" doc:"Workspace symbol search query; requires omitting path."`
	Offset int    `json:"offset,omitempty" doc:"0-based index into the full result list; pass next_offset from a previous page. Document symbols page over top-level entries (children come whole). Default 0."`
}

// SymbolItem is one symbol rendered for the agent.
type SymbolItem struct {
	Name     string       `json:"name"`
	Kind     string       `json:"kind,omitempty"`
	Path     string       `json:"path,omitempty"`
	Line     int          `json:"line"`
	Column   int          `json:"column"`
	Children []SymbolItem `json:"children,omitempty"`
}

// SymbolsToolOutput is the lsp_symbols return payload.
type SymbolsToolOutput struct {
	Symbols    []SymbolItem `json:"symbols"`
	Total      int          `json:"total"`
	Truncated  bool         `json:"truncated,omitempty"`
	NextOffset int          `json:"next_offset,omitempty" doc:"Offset to pass as the next call's offset when has_more."`
	HasMore    bool         `json:"has_more,omitempty"`
}

// symbolsOutputSchema describes SymbolsToolOutput without reflecting its
// recursive SymbolItem type (jsonschema inference rejects type cycles).
func symbolsOutputSchema() *jsonschema.Schema {
	symbol := &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"name":     {Type: "string"},
			"kind":     {Type: "string"},
			"path":     {Type: "string"},
			"line":     {Type: "integer"},
			"column":   {Type: "integer"},
			"children": {Type: "array", Items: &jsonschema.Schema{Ref: "#/$defs/symbol"}},
		},
		Required: []string{"name", "line", "column"},
	}
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"symbols":     {Type: "array", Items: &jsonschema.Schema{Ref: "#/$defs/symbol"}},
			"total":       {Type: "integer"},
			"truncated":   {Type: "boolean"},
			"next_offset": {Type: "integer"},
			"has_more":    {Type: "boolean"},
		},
		Required: []string{"symbols", "total"},
		Defs:     map[string]*jsonschema.Schema{"symbol": symbol},
	}
}

// defaultSettleMS waits for push diagnostics after opening a file.
const defaultSettleMS = 750

// paginate slices the full result list into the page at offset under
// limit. It returns the window plus the fields list outputs report:
// total, the offset to pass for the next page (0 when done), and whether
// more results follow this one.
func paginate[T any](items []T, offset, limit int) (window []T, total, next int, hasMore bool) {
	total = len(items)
	if limit <= 0 {
		return items, total, 0, false
	}
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	// Bound the page length before adding it to the offset: a huge limit
	// (config passes ints through unchanged) must not overflow.
	remaining := total - offset
	end := total
	if limit < remaining {
		end = offset + limit
	}
	hasMore = end < total
	if hasMore {
		next = end
	}
	return items[offset:end], total, next, hasMore
}

// CreateTools builds the five lsp_* tools backed by m.
func CreateTools(m *Manager, sb *sandbox.SandboxConfig, base string, logf func(format string, args ...any)) ([]tool.Tool, error) {
	t := &lspTools{m: m, sb: sb, base: base, logf: logf}

	diagnosticsTool, err := util.NewDocTool(functiontool.Config{
		Name:        "lsp_diagnostics",
		Description: "Returns compiler diagnostics (errors, warnings, hints) for a file or the whole workspace via the configured language server. Use after write_file to catch compile errors before declaring work done; fix them and call again until clean. Requires lsp.enabled=true in config.json.",
	}, t.diagnostics)
	if err != nil {
		return nil, fmt.Errorf("lsp_diagnostics: %w", err)
	}
	definitionTool, err := util.NewDocTool(functiontool.Config{
		Name:        "lsp_definition",
		Description: "Goes to the definition of the symbol at a 1-based line/column and returns its location(s) as path/line/column. Use instead of re-reading whole files when navigating a large codebase. Requires lsp.enabled=true in config.json.",
	}, t.definition)
	if err != nil {
		return nil, fmt.Errorf("lsp_definition: %w", err)
	}
	referencesTool, err := util.NewDocTool(functiontool.Config{
		Name:        "lsp_references",
		Description: "Finds every reference to the symbol at a 1-based line/column, returned as path/line/column locations. Use to enumerate exact edit sites before a rename or signature change instead of guessing with text search. Requires lsp.enabled=true in config.json.",
	}, t.references)
	if err != nil {
		return nil, fmt.Errorf("lsp_references: %w", err)
	}
	hoverTool, err := util.NewDocTool(functiontool.Config{
		Name:        "lsp_hover",
		Description: "Returns signature and type information (hover markdown) for the symbol at a 1-based line/column. Use while writing call sites to confirm parameter types without opening the definition. Requires lsp.enabled=true in config.json.",
	}, t.hover)
	if err != nil {
		return nil, fmt.Errorf("lsp_hover: %w", err)
	}
	symbolsTool, err := util.NewDocTool(functiontool.Config{
		Name:         "lsp_symbols",
		Description:  "Lists document symbols (functions, types, methods) for a file, or searches workspace symbols by query - a cheap structural map before a refactor. Requires lsp.enabled=true in config.json.",
		OutputSchema: symbolsOutputSchema(),
	}, t.symbols)
	if err != nil {
		return nil, fmt.Errorf("lsp_symbols: %w", err)
	}
	return []tool.Tool{diagnosticsTool, definitionTool, referencesTool, hoverTool, symbolsTool}, nil
}

// lspTools holds the shared tool dependencies.
type lspTools struct {
	m    *Manager
	sb   *sandbox.SandboxConfig
	base string
	logf func(format string, args ...any)
}

// ctxOrBackground guards handlers against a nil agent context.
func ctxOrBackground(ctx adkagent.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// resolveOpen resolves a tool path against the sandbox, reads the file and
// syncs it to the right language server, returning the client, URI, and
// text. One entry point keeps confinement and sync uniform across tools.
func (t *lspTools) resolveOpen(ctx context.Context, rawPath string) (*Client, string, string, error) {
	path, err := resolveInRoots(t.sb, t.base, rawPath, false)
	if err != nil {
		return nil, "", "", err
	}
	language := DetectLanguage(path)
	if language == "" {
		return nil, "", "", fmt.Errorf("lsp: cannot determine language for %q", rawPath)
	}
	client, err := t.m.ClientFor(ctx, language, t.dirOf(path))
	if err != nil {
		return nil, "", "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", "", fmt.Errorf("lsp: reading %q: %w", path, err)
	}
	text := string(data)
	uri := pathToURI(path)
	if err := client.SyncDocumentCtx(ctx, uri, language, text); err != nil {
		return nil, "", "", err
	}
	return client, uri, text, nil
}

// dirOf returns the directory of an absolute path (native separators).
func (t *lspTools) dirOf(path string) string {
	return filepath.Dir(path)
}

// toPosition converts agent 1-based line/column into a server-encoded
// position.
func (t *lspTools) toPosition(client *Client, uri string, line, character int) (position, error) {
	if line < 1 || character < 1 {
		return position{}, fmt.Errorf("lsp: line and character are 1-based (got line=%d, character=%d)", line, character)
	}
	return client.convertPosition(uri, line-1, character-1), nil
}

// diagnostics implements lsp_diagnostics.
func (t *lspTools) diagnostics(ctx adkagent.Context, in DiagnosticsToolInput) (DiagnosticsToolOutput, error) {
	if in.Path == "" {
		return t.allDiagnostics(in.Offset)
	}
	settle := in.SettleMS
	if settle <= 0 {
		settle = defaultSettleMS
	}
	if settle > 5000 {
		settle = 5000
	}
	cctx := ctxOrBackground(ctx)
	client, uri, text, err := t.resolveOpen(cctx, in.Path)
	if err != nil {
		return DiagnosticsToolOutput{}, err
	}
	// Push diagnostics arrive asynchronously: open, settle (each wait is
	// bounded by settle itself; only invocation cancellation interrupts),
	// drain.
	if !sleepContext(cctx, time.Duration(settle)*time.Millisecond) {
		return DiagnosticsToolOutput{}, fmt.Errorf("lsp: cancelled while waiting for diagnostics")
	}
	diags := client.Diagnostics(uri)
	if len(diags) == 0 {
		// Give slow servers one extra bounded beat before concluding clean.
		if !sleepContext(cctx, time.Duration(settle)*time.Millisecond) {
			return DiagnosticsToolOutput{}, fmt.Errorf("lsp: cancelled while waiting for diagnostics")
		}
		diags = client.Diagnostics(uri)
	}
	path := uriToPath(uri)
	// Cap before rendering: displayColumn reads the file, so never do
	// that work for diagnostics that will be dropped.
	window, total, next, hasMore := paginate(diags, in.Offset, t.m.MaxResults())
	out := DiagnosticsToolOutput{
		Total:      total,
		Truncated:  hasMore || in.Offset > 0,
		NextOffset: next,
		HasMore:    hasMore,
	}
	if hasMore {
		out.Note = truncationNote(t.m.MaxResults())
	}
	enc := client.PositionEncoding()
	items := make([]DiagnosticItem, 0, len(window))
	for _, d := range window {
		items = append(items, t.renderDiagnosticWithText(path, d, text, enc))
	}
	out.Files = []FileDiagnostics{{Path: path, Diagnostics: items}}
	return out, nil
}

// sleepContext waits for d, reporting false when ctx ends first.
func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// allDiagnostics drains every published diagnostic, newest view of the
// workspace the server has pushed so far. Results are flattened in path
// order and paginated, so consecutive pages tile the full list.
func (t *lspTools) allDiagnostics(offset int) (DiagnosticsToolOutput, error) {
	cap0 := t.m.MaxResults()
	// Snapshot all (path, diagnostic) pairs first, then sort by path so
	// pages are deterministic instead of map iteration order.
	type flatDiag struct {
		path string
		d    diagnostic
		enc  string
	}
	var flat []flatDiag
	for _, client := range t.m.liveClientsOrdered() {
		enc := client.PositionEncoding()
		for uri, diags := range client.AllDiagnostics() {
			path := uriToPath(uri)
			if path == "" {
				path = uri
			}
			for _, d := range diags {
				flat = append(flat, flatDiag{path: path, d: d, enc: enc})
			}
		}
	}
	sort.Slice(flat, func(i, j int) bool {
		if flat[i].path != flat[j].path {
			return flat[i].path < flat[j].path
		}
		return flat[i].d.Range.Start.Line < flat[j].d.Range.Start.Line
	})
	window, total, next, hasMore := paginate(flat, offset, cap0)
	out := DiagnosticsToolOutput{
		Total:      total,
		Truncated:  hasMore || offset > 0,
		NextOffset: next,
		HasMore:    hasMore,
	}
	if total == 0 {
		out.Note = "no diagnostics published; open a file with a path argument to trigger analysis"
	} else if hasMore {
		out.Note = truncationNote(cap0)
	}
	for _, fd := range window {
		if n := len(out.Files); n > 0 && out.Files[n-1].Path == fd.path {
			out.Files[n-1].Diagnostics = append(out.Files[n-1].Diagnostics, t.renderDiagnostic(fd.path, fd.d, fd.enc))
			continue
		}
		out.Files = append(out.Files, FileDiagnostics{Path: fd.path, Diagnostics: []DiagnosticItem{t.renderDiagnostic(fd.path, fd.d, fd.enc)}})
	}
	return out, nil
}

// renderDiagnostic converts a server diagnostic (positions encoded in the
// producing client's negotiated encoding) into an agent item with 1-based
// columns, reading the file for conversion.
func (t *lspTools) renderDiagnostic(path string, d diagnostic, enc string) DiagnosticItem {
	return DiagnosticItem{
		Path:     path,
		Line:     d.Range.Start.Line + 1,
		Column:   t.displayColumn(path, d.Range.Start, enc) + 1,
		EndLine:  d.Range.End.Line + 1,
		Severity: d.severityName(),
		Message:  d.Message,
		Source:   d.Source,
	}
}

// renderDiagnosticWithText is renderDiagnostic with a caller-provided text
// snapshot, so capped rendering never re-reads the file per diagnostic.
func (t *lspTools) renderDiagnosticWithText(path string, d diagnostic, text, enc string) DiagnosticItem {
	return DiagnosticItem{
		Path:     path,
		Line:     d.Range.Start.Line + 1,
		Column:   columnFromText(text, d.Range.Start, enc) + 1,
		EndLine:  d.Range.End.Line + 1,
		Severity: d.severityName(),
		Message:  d.Message,
		Source:   d.Source,
	}
}

// definition implements lsp_definition.
func (t *lspTools) definition(ctx adkagent.Context, in DefinitionToolInput) (LocationsToolOutput, error) {
	cctx := ctxOrBackground(ctx)
	client, uri, _, err := t.resolveOpen(cctx, in.Path)
	if err != nil {
		return LocationsToolOutput{}, err
	}
	pos, err := t.toPosition(client, uri, in.Line, in.Character)
	if err != nil {
		return LocationsToolOutput{}, err
	}
	var result locationOrLocations
	if err := client.Request(cctx, methodDefinition, textDocumentPositionParams{
		TextDocument: textDocumentIdentifier{URI: uri},
		Position:     pos,
	}, &result); err != nil {
		return LocationsToolOutput{}, err
	}
	return t.renderLocations(client, result.Locations, in.Offset)
}

// references implements lsp_references.
func (t *lspTools) references(ctx adkagent.Context, in ReferencesToolInput) (LocationsToolOutput, error) {
	cctx := ctxOrBackground(ctx)
	client, uri, _, err := t.resolveOpen(cctx, in.Path)
	if err != nil {
		return LocationsToolOutput{}, err
	}
	pos, err := t.toPosition(client, uri, in.Line, in.Character)
	if err != nil {
		return LocationsToolOutput{}, err
	}
	var result locationOrLocations
	if err := client.Request(cctx, methodReferences, referenceParams{
		TextDocument: textDocumentIdentifier{URI: uri},
		Position:     pos,
		Context:      referenceContext{IncludeDeclaration: in.IncludeDeclaration},
	}, &result); err != nil {
		return LocationsToolOutput{}, err
	}
	return t.renderLocations(client, result.Locations, in.Offset)
}

// hover implements lsp_hover.
func (t *lspTools) hover(ctx adkagent.Context, in PositionToolInput) (HoverToolOutput, error) {
	cctx := ctxOrBackground(ctx)
	client, uri, _, err := t.resolveOpen(cctx, in.Path)
	if err != nil {
		return HoverToolOutput{}, err
	}
	pos, err := t.toPosition(client, uri, in.Line, in.Character)
	if err != nil {
		return HoverToolOutput{}, err
	}
	var result hoverResult
	if err := client.Request(cctx, methodHover, textDocumentPositionParams{
		TextDocument: textDocumentIdentifier{URI: uri},
		Position:     pos,
	}, &result); err != nil {
		return HoverToolOutput{}, err
	}
	return HoverToolOutput{Contents: result.Contents, Found: result.Contents != ""}, nil
}

// symbols implements lsp_symbols: document symbols with a path, workspace
// symbol search with a query.
func (t *lspTools) symbols(ctx adkagent.Context, in SymbolsToolInput) (SymbolsToolOutput, error) {
	cctx := ctxOrBackground(ctx)
	if in.Query != "" {
		return t.workspaceSymbols(cctx, in.Query, in.Offset)
	}
	if in.Path == "" {
		return SymbolsToolOutput{}, fmt.Errorf("lsp: provide path (document symbols) or query (workspace symbols)")
	}
	client, uri, _, err := t.resolveOpen(cctx, in.Path)
	if err != nil {
		return SymbolsToolOutput{}, err
	}
	var result symbolResult
	if err := client.Request(cctx, methodDocumentSymbol, documentSymbolParams{
		TextDocument: textDocumentIdentifier{URI: uri},
	}, &result); err != nil {
		return SymbolsToolOutput{}, err
	}
	path := uriToPath(uri)
	cap0 := t.m.MaxResults()
	window, total, next, hasMore := paginate(result.Symbols, in.Offset, cap0)
	out := SymbolsToolOutput{
		Total:      total,
		Truncated:  hasMore || in.Offset > 0,
		NextOffset: next,
		HasMore:    hasMore,
	}
	enc := client.PositionEncoding()
	var walk func(items []documentSymbolItem, parent *SymbolItem)
	walk = func(items []documentSymbolItem, parent *SymbolItem) {
		for _, it := range items {
			item := t.renderSymbol(it, path, enc)
			if parent == nil {
				out.Symbols = append(out.Symbols, item)
				walk(it.Children, &out.Symbols[len(out.Symbols)-1])
			} else {
				parent.Children = append(parent.Children, item)
				walk(it.Children, &parent.Children[len(parent.Children)-1])
			}
		}
	}
	walk(window, nil)
	return out, nil
}

// workspaceSymbols runs workspace/symbol on every live language server and
// merges the results in deterministic (language) order under one cap, so
// paging across several servers returns each symbol exactly once. The
// method answers SymbolInformation[] per LSP 3.17.
func (t *lspTools) workspaceSymbols(ctx context.Context, query string, offset int) (SymbolsToolOutput, error) {
	clients := t.m.liveClientsOrdered()
	if len(clients) == 0 {
		return SymbolsToolOutput{}, fmt.Errorf("lsp: no language server is running yet; call lsp_symbols with a path first")
	}
	cap0 := t.m.MaxResults()
	succeeded := 0
	var firstErr error
	type wsItem struct {
		si  symbolInformation
		enc string
	}
	var all []wsItem
	for _, client := range clients {
		var result []symbolInformation
		if err := client.Request(ctx, methodWorkspaceSymbol, workspaceSymbolParams{Query: query}, &result); err != nil {
			if ctx.Err() != nil {
				return SymbolsToolOutput{}, ctx.Err()
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		succeeded++
		enc := client.PositionEncoding()
		for _, si := range result {
			all = append(all, wsItem{si: si, enc: enc})
		}
	}
	if succeeded == 0 && firstErr != nil {
		return SymbolsToolOutput{}, fmt.Errorf("lsp: workspace/symbol failed on every running server: %w", firstErr)
	}
	window, total, next, hasMore := paginate(all, offset, cap0)
	out := SymbolsToolOutput{
		Total:      total,
		Truncated:  hasMore || offset > 0,
		NextOffset: next,
		HasMore:    hasMore,
	}
	for _, wi := range window {
		si := wi.si
		path := uriToPath(si.Location.URI)
		if path == "" {
			path = si.Location.URI
		}
		out.Symbols = append(out.Symbols, SymbolItem{
			Name:   si.Name,
			Kind:   symbolKindName(si.Kind),
			Path:   path,
			Line:   si.Location.Range.Start.Line + 1,
			Column: t.displayColumn(path, si.Location.Range.Start, wi.enc) + 1,
		})
	}
	return out, nil
}

// renderLocations converts server locations to one capped page of agent
// output. Server-returned paths are confinement-checked before any file
// read: a language server can name files outside the approved roots
// (standard library, module caches), and those are reported without
// snippets and with the server's own column instead of being read.
func (t *lspTools) renderLocations(client *Client, locs []location, offset int) (LocationsToolOutput, error) {
	valid := make([]location, 0, len(locs))
	for _, loc := range locs {
		if loc.URI != "" {
			valid = append(valid, loc)
		}
	}
	window, total, next, hasMore := paginate(valid, offset, t.m.MaxResults())
	out := LocationsToolOutput{
		Total:      total,
		Truncated:  hasMore || offset > 0,
		NextOffset: next,
		HasMore:    hasMore,
	}
	for _, loc := range window {
		path := uriToPath(loc.URI)
		if path == "" {
			path = loc.URI
		}
		out.Locations = append(out.Locations, Location{
			Path:    path,
			Line:    loc.Range.Start.Line + 1,
			Column:  t.displayColumn(path, loc.Range.Start, client.PositionEncoding()) + 1,
			Snippet: t.snippet(path, loc.Range.Start.Line),
		})
	}
	return out, nil
}

// displayColumn converts a server-encoded position into a zero-based
// column using the file's text from disk, but only when path passes the
// sandbox confinement check. Unreadable or outside-root paths keep the
// server's own offset and are never opened.
func (t *lspTools) displayColumn(path string, pos position, encoding string) int {
	if !t.pathReadable(path) {
		return pos.Character
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return pos.Character
	}
	return columnFromText(string(data), pos, encoding)
}

// pathReadable reports whether path passes the same sandbox resolution the
// tool inputs go through. Without an active sandbox it falls back to the
// workspace base directory, and any failure is denied (fail closed).
func (t *lspTools) pathReadable(path string) bool {
	if t.sb == nil || t.sb.Mode == sandbox.SandboxModeOff {
		return t.pathWithinBase(path)
	}
	_, err := resolveInRoots(t.sb, t.base, path, false)
	return err == nil
}

// pathWithinBase reports whether path resolves (after symlinks) inside the
// tool's workspace base directory. Used as the fail-closed fallback when no
// sandbox roots are configured.
func (t *lspTools) pathWithinBase(path string) bool {
	abs := path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(t.base, abs)
	}
	abs = filepath.Clean(abs)
	if _, err := os.Stat(abs); err != nil {
		return false
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return false
	}
	baseAbs, err := filepath.Abs(t.base)
	if err != nil {
		return false
	}
	baseResolved, err := filepath.EvalSymlinks(baseAbs)
	if err != nil {
		return false
	}
	return withinRoot(resolved, baseResolved)
}

// snippet returns the target line's text (bounded) for context. Paths
// outside the approved roots are never read.
func (t *lspTools) snippet(path string, line int) string {
	if line < 0 || !t.pathReadable(path) {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(data), "\n")
	if line >= len(lines) {
		return ""
	}
	s := strings.TrimRight(lines[line], "\r")
	const maxSnippet = 200
	if len(s) > maxSnippet {
		s = s[:maxSnippet] + "..."
	}
	return s
}

// renderSymbol converts one document symbol to an agent item.
func (t *lspTools) renderSymbol(it documentSymbolItem, path, enc string) SymbolItem {
	return SymbolItem{
		Name:   it.Name,
		Kind:   symbolKindName(it.Kind),
		Path:   path,
		Line:   it.Range.Start.Line + 1,
		Column: t.displayColumn(path, it.Range.Start, enc) + 1,
	}
}

// columnFromText converts a server-encoded position using an in-memory
// text snapshot.
func columnFromText(text string, pos position, encoding string) int {
	return fromServerPosition(text, pos.Line, pos.Character, encoding)
}

// symbolKindName renders the LSP SymbolKind enum subset.
func symbolKindName(kind int) string {
	names := map[int]string{
		1: "file", 2: "module", 3: "namespace", 4: "package", 5: "class",
		6: "method", 7: "property", 8: "field", 9: "constructor", 10: "enum",
		11: "interface", 12: "function", 13: "variable", 14: "constant",
		15: "string", 16: "number", 17: "boolean", 18: "array", 19: "object",
		20: "key", 21: "null", 22: "enum-member", 23: "struct", 24: "event",
		25: "operator", 26: "type-parameter",
	}
	if n, ok := names[kind]; ok {
		return n
	}
	return strconv.Itoa(kind)
}

// truncationNote explains a capped result list.
func truncationNote(cap0 int) string {
	return fmt.Sprintf("results capped at %d (lsp.max_results); narrow the query or pass next_offset to page through the rest", cap0)
}
