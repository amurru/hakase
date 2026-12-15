// protocol.go - the subset of LSP 3.17 types this package uses
// (docs/lsp-tools/spec.md LT-002). Positions are line/character pairs;
// character offset encoding follows the negotiated positionEncoding
// (utf-8 requested, utf-16 fallback, see client.go).
package lsp

import (
	"encoding/json"
	"strings"
)

// LSP method names used by this package.
const (
	methodInitialize          = "initialize"
	methodInitialized         = "initialized"
	methodShutdown            = "shutdown"
	methodExit                = "exit"
	methodCancelRequest       = "$/cancelRequest"
	methodPublishDiagnostics  = "textDocument/publishDiagnostics"
	methodDidChangeConfig     = "workspace/didChangeConfiguration"
	methodDidOpen             = "textDocument/didOpen"
	methodDidChange           = "textDocument/didChange"
	methodDidSave             = "textDocument/didSave"
	methodDidClose            = "textDocument/didClose"
	methodDefinition          = "textDocument/definition"
	methodReferences          = "textDocument/references"
	methodHover               = "textDocument/hover"
	methodDocumentSymbol      = "textDocument/documentSymbol"
	methodWorkspaceSymbol     = "workspace/symbol"
	positionEncodingUTF8      = "utf-8"
	positionEncodingUTF16     = "utf-16"
	positionEncodingUTF32     = "utf-32"
	textDocumentSyncFull      = 1
	textDocumentSyncIncrement = 2
)

// position is an LSP Position: zero-based line and character offsets.
type position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

// rangeSpan is an LSP Range (name avoids clashing with stdlib range).
type rangeSpan struct {
	Start position `json:"start"`
	End   position `json:"end"`
}

// location is an LSP Location.
type location struct {
	URI   string    `json:"uri"`
	Range rangeSpan `json:"range"`
}

// locationOrLocations decodes the definition response shape: Location,
// Location[], or null.
type locationOrLocations struct {
	Locations []location
}

func (l *locationOrLocations) UnmarshalJSON(data []byte) error {
	if string(data) == "null" || len(data) == 0 {
		return nil
	}
	var single location
	if err := json.Unmarshal(data, &single); err == nil && single.URI != "" {
		l.Locations = []location{single}
		return nil
	}
	var many []location
	if err := json.Unmarshal(data, &many); err != nil {
		return err
	}
	l.Locations = many
	return nil
}

// diagnostic is an LSP Diagnostic (subset: the fields surfaced by the tool).
type diagnostic struct {
	Range    rangeSpan       `json:"range"`
	Severity int             `json:"severity,omitempty"`
	Source   string          `json:"source,omitempty"`
	Message  string          `json:"message"`
	Code     json.RawMessage `json:"code,omitempty"`
}

// diagnosticSeverity names the LSP 1-4 scale.
const (
	severityError       = 1
	severityWarning     = 2
	severityInformation = 3
	severityHint        = 4
)

func (d diagnostic) severityName() string {
	switch d.Severity {
	case severityError:
		return "error"
	case severityWarning:
		return "warning"
	case severityInformation:
		return "info"
	case severityHint:
		return "hint"
	default:
		return ""
	}
}

// publishDiagnosticsParams is the textDocument/publishDiagnostics payload.
type publishDiagnosticsParams struct {
	URI         string       `json:"uri"`
	Diagnostics []diagnostic `json:"diagnostics"`
	Version     *int         `json:"version,omitempty"`
}

// textDocumentItem identifies an opened document for didOpen.
type textDocumentItem struct {
	URI        string `json:"uri"`
	LanguageID string `json:"languageId"`
	Version    int    `json:"version"`
	Text       string `json:"text"`
}

// didOpenTextDocumentParams is the textDocument/didOpen payload.
type didOpenTextDocumentParams struct {
	TextDocument textDocumentItem `json:"textDocument"`
}

// versionedTextDocumentIdentifier names a document for didChange/didSave.
type versionedTextDocumentIdentifier struct {
	URI     string `json:"uri"`
	Version int    `json:"version"`
}

// didChangeTextDocumentParams is the textDocument/didChange payload; this
// client always sends full-text changes.
type didChangeTextDocumentParams struct {
	TextDocument   versionedTextDocumentIdentifier `json:"textDocument"`
	ContentChanges []didChangeTextDocumentContent  `json:"contentChanges"`
}

// didChangeTextDocumentContent is one whole-document change event.
type didChangeTextDocumentContent struct {
	Text string `json:"text"`
}

// didCloseTextDocumentParams is the textDocument/didClose payload.
type didCloseTextDocumentParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
}

// textDocumentIdentifier names a document without a version.
type textDocumentIdentifier struct {
	URI string `json:"uri"`
}

// documentSymbolParams is the textDocument/documentSymbol payload: the
// identifier is wrapped in a textDocument field (LSP 3.17).
type documentSymbolParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
}

// textDocumentPositionParams is the shared shape of definition/references/
// hover requests.
type textDocumentPositionParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
	Position     position               `json:"position"`
}

// referenceContext carries includeDeclaration for references.
type referenceContext struct {
	IncludeDeclaration bool `json:"includeDeclaration"`
}

// referenceParams is the textDocument/references payload.
type referenceParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
	Position     position               `json:"position"`
	Context      referenceContext       `json:"context"`
}

// markupContent is the hover MarkupContent shape.
type markupContent struct {
	Kind  string `json:"kind"` // "markdown" or "plaintext"
	Value string `json:"value"`
}

// hoverResult decodes the hover response: Hover | null with contents as
// MarkupContent | MarkedString | MarkedString[].
type hoverResult struct {
	Contents string     `json:"contents"`
	Range    *rangeSpan `json:"range,omitempty"`
}

func (h *hoverResult) UnmarshalJSON(data []byte) error {
	if string(data) == "null" || len(data) == 0 {
		return nil
	}
	var raw struct {
		Contents json.RawMessage `json:"contents"`
		Range    *rangeSpan      `json:"range"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	h.Contents = decodeHoverContents(raw.Contents)
	h.Range = raw.Range
	return nil
}

// decodeHoverContents flattens MarkupContent, MarkedString, and
// MarkedString[] into one string.
func decodeHoverContents(data json.RawMessage) string {
	if len(data) == 0 || string(data) == "null" {
		return ""
	}
	var markup markupContent
	if err := json.Unmarshal(data, &markup); err == nil && markup.Value != "" {
		return markup.Value
	}
	var marked struct {
		Language string `json:"language"`
		Value    string `json:"value"`
	}
	if err := json.Unmarshal(data, &marked); err == nil {
		if marked.Language != "" {
			return "```" + marked.Language + "\n" + marked.Value + "\n```"
		}
		return marked.Value
	}
	var plain string
	if err := json.Unmarshal(data, &plain); err == nil {
		return plain
	}
	var list []json.RawMessage
	if err := json.Unmarshal(data, &list); err == nil {
		var parts []string
		for _, item := range list {
			if s := decodeHoverContents(item); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "\n\n")
	}
	return ""
}

// documentSymbolItem is a DocumentSymbol (hierarchical shape). Servers may
// answer with flat SymbolInformation instead; symbolResult decodes both.
type documentSymbolItem struct {
	Name           string               `json:"name"`
	Kind           int                  `json:"kind"`
	Range          rangeSpan            `json:"range"`
	SelectionRange rangeSpan            `json:"selectionRange"`
	Children       []documentSymbolItem `json:"children,omitempty"`
}

// symbolInformation is the flat symbol shape (also workspace/symbol).
type symbolInformation struct {
	Name          string   `json:"name"`
	Kind          int      `json:"kind"`
	Location      location `json:"location"`
	ContainerName string   `json:"containerName,omitempty"`
}

// symbolResult decodes documentSymbol's DocumentSymbol[] | SymbolInformation[]
// | null union. Element-wise probing: a SymbolInformation carries a
// "location" object, a DocumentSymbol does not.
type symbolResult struct {
	Symbols []documentSymbolItem
}

func (s *symbolResult) UnmarshalJSON(data []byte) error {
	if string(data) == "null" || len(data) == 0 {
		return nil
	}
	var elements []json.RawMessage
	if err := json.Unmarshal(data, &elements); err != nil {
		return err
	}
	for _, el := range elements {
		var probe struct {
			Location *location `json:"location"`
		}
		if err := json.Unmarshal(el, &probe); err == nil && probe.Location != nil {
			var si symbolInformation
			if err := json.Unmarshal(el, &si); err != nil {
				return err
			}
			s.Symbols = append(s.Symbols, documentSymbolItem{
				Name:  si.Name,
				Kind:  si.Kind,
				Range: si.Location.Range,
			})
			continue
		}
		var ds documentSymbolItem
		if err := json.Unmarshal(el, &ds); err != nil {
			return err
		}
		s.Symbols = append(s.Symbols, ds)
	}
	return nil
}

// workspaceSymbolParams is the workspace/symbol payload.
type workspaceSymbolParams struct {
	Query string `json:"query"`
}

// initializeParams is the initialize request payload (subset).
type initializeParams struct {
	ProcessID             int                `json:"processId"`
	RootURI               string             `json:"rootUri,omitempty"`
	Capabilities          clientCapabilities `json:"capabilities"`
	InitializationOptions json.RawMessage    `json:"initializationOptions,omitempty"`
	WorkspaceFolders      []workspaceFolder  `json:"workspaceFolders,omitempty"`
}

// clientCapabilities declares only what this client actually uses.
type clientCapabilities struct {
	TextDocument clientTextDocumentCapabilities `json:"textDocument"`
	General      clientGeneralCapabilities      `json:"general"`
}

// clientTextDocumentCapabilities negotiates document sync and symbols.
type clientTextDocumentCapabilities struct {
	Synchronization clientSynchronizationCapabilities `json:"synchronization"`
	Hover           struct {
		ContentFormat []string `json:"contentFormat"`
	} `json:"hover"`
}

// clientSynchronizationCapabilities requests full-document sync.
type clientSynchronizationCapabilities struct {
	DynamicRegistration bool `json:"dynamicRegistration"`
	DidSave             bool `json:"didSave"`
}

// clientGeneralCapabilities declares the position encodings we support.
type clientGeneralCapabilities struct {
	PositionEncodings []string `json:"positionEncodings"`
}

// workspaceFolder is one workspace root handed to the server.
type workspaceFolder struct {
	URI  string `json:"uri"`
	Name string `json:"name"`
}

// initializeResult is the initialize response (subset).
type initializeResult struct {
	Capabilities serverCapabilities `json:"capabilities"`
	ServerInfo   struct {
		Name    string `json:"name"`
		Version string `json:"version,omitempty"`
	} `json:"serverInfo"`
}

// serverCapabilities is the capability subset consumed by the client.
type serverCapabilities struct {
	PositionEncoding       string `json:"positionEncoding,omitempty"`
	TextDocumentSync       any    `json:"textDocumentSync,omitempty"`
	DocumentSymbolProvider any    `json:"documentSymbolProvider,omitempty"`
}
