package agent

import (
	"testing"

	"amurru/hakase/internal/config"
)

// TestLSPManagerGlobalGuard pins that rebuilding tools replaces the
// process-wide manager under the mutex and Close clears it.
func TestLSPManagerGlobalGuard(t *testing.T) {
	cfg := &config.Config{}
	cfg.LSP.Enabled = true
	cfg.LSP.ApplyDefaults()
	log := func(msg string) { t.Log(msg) }

	tools := buildLSPTools(cfg, nil, log)
	if len(tools) != 5 {
		t.Fatalf("first build returned %d tools, want 5", len(tools))
	}
	lspManagerMu.Lock()
	first := lspManager
	lspManagerMu.Unlock()
	if first == nil {
		t.Fatal("manager was not registered")
	}

	tools = buildLSPTools(cfg, nil, log)
	if len(tools) != 5 {
		t.Fatalf("second build returned %d tools, want 5", len(tools))
	}
	lspManagerMu.Lock()
	second := lspManager
	lspManagerMu.Unlock()
	if second == nil || second == first {
		t.Fatal("rebuild did not replace the process-wide manager")
	}

	CloseLSPLanguageServers()
	lspManagerMu.Lock()
	got := lspManager
	lspManagerMu.Unlock()
	if got != nil {
		t.Fatal("CloseLSPLanguageServers did not clear the manager")
	}
	CloseLSPLanguageServers() // idempotent
}
