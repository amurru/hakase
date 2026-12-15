// lsp_seams.go - wiring for the LSP-backed code intelligence tools
// (docs/lsp-tools/spec.md, issue #217). The manager lives here, next to
// knowledge_seams.go, so internal/agent stays the only integration point;
// disabled config means nothing is built and no process is ever started.
package agent

import (
	"fmt"
	"os"
	"sync"

	"amurru/hakase/internal/config"
	"amurru/hakase/internal/interfaces"
	"amurru/hakase/internal/lsp"
	"amurru/hakase/internal/sandbox"

	"google.golang.org/adk/v2/tool"
)

// lspManager holds the process-wide language-server manager. nil when the
// feature is disabled (the default) or the tools failed to build.
var (
	lspManagerMu sync.Mutex
	lspManager   *lsp.Manager
)

// buildLSPTools returns the lsp_* tool slice, empty when disabled. The
// manager is kept in lspManager so CloseLSPLanguageServers can shut every
// live server down on the host's exit path.
func buildLSPTools(cfg *config.Config, sb *sandbox.SandboxConfig, log interfaces.LogFunc) []tool.Tool {
	if cfg == nil || !cfg.LSP.Enabled {
		return nil
	}
	m := lsp.NewManager(cfg.LSP, sb, func(format string, args ...any) {
		log("INFO [lsp] " + fmt.Sprintf(format, args...))
	})
	if !m.Enabled() {
		return nil
	}
	logf := func(format string, args ...any) {
		log(fmt.Sprintf(format, args...))
	}
	tools, err := lsp.CreateTools(m, sb, workspaceBaseDir(sb), logf)
	if err != nil {
		log(fmt.Sprintf("WARN [lsp] tools disabled: %v", err))
		return nil
	}
	replaceLSPManager(m)
	return tools
}

// replaceLSPManager swaps the process-wide manager and closes any previous
// one so repeated setup cannot leak live language servers or race on the
// global pointer.
func replaceLSPManager(m *lsp.Manager) {
	lspManagerMu.Lock()
	prev := lspManager
	lspManager = m
	lspManagerMu.Unlock()
	if prev != nil && prev != m {
		prev.Close()
	}
}

// workspaceBaseDir resolves the directory relative tool paths anchor to:
// the sandbox workspace root when known, otherwise the process cwd.
func workspaceBaseDir(sb *sandbox.SandboxConfig) string {
	if sb != nil {
		if root := sb.WorkspaceRoot(); root != "" {
			return root
		}
	}
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	return wd
}

// CloseLSPLanguageServers shuts every live language server down (clean
// shutdown request, exit, tree kill). Safe to call always: a nil or closed
// manager is a no-op.
func CloseLSPLanguageServers() {
	lspManagerMu.Lock()
	m := lspManager
	lspManager = nil
	lspManagerMu.Unlock()
	if m != nil {
		m.Close()
	}
}
