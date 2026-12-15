// manager.go - per-language language-server lifecycle (docs/lsp-tools/
// spec.md LT-003): lazy start on first use, one client per language,
// actionable degradation when the binary is missing, idempotent Close.
package lsp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"amurru/hakase/internal/config"
	"amurru/hakase/internal/sandbox"
)

// Manager owns one client per language for one agent runtime.
type Manager struct {
	mu      sync.Mutex
	cfg     config.LSPConfig
	roots   []string
	sb      *sandbox.SandboxConfig
	logf    func(format string, args ...any)
	clients map[string]*Client
	closed  bool

	// startProc is the process factory; swapped in tests.
	startProc func(ctx context.Context, command string, args []string, opts ...SpawnOption) (Process, error)
}

// NewManager builds the manager. roots are the approved workspace roots;
// sb, when non-nil, confines file access. cfg defaults are applied in place.
func NewManager(cfg config.LSPConfig, sb *sandbox.SandboxConfig, logf func(format string, args ...any)) *Manager {
	cfg.ApplyDefaults()
	var roots []string
	if sb != nil {
		roots = append(roots, sb.WorkspaceRoot())
	}
	m := &Manager{
		cfg:     cfg,
		sb:      sb,
		roots:   roots,
		logf:    logf,
		clients: make(map[string]*Client),
	}
	m.startProc = spawn
	return m
}

// Enabled reports whether the feature is switched on.
func (m *Manager) Enabled() bool { return m.cfg.Enabled }

// ClientFor returns (starting it if needed) the client for a language,
// initialized against the workspace root nearest to dir.
func (m *Manager) ClientFor(ctx context.Context, language, dir string) (*Client, error) {
	if !m.cfg.Enabled {
		return nil, fmt.Errorf("lsp: disabled (set lsp.enabled=true in config.json)")
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, fmt.Errorf("lsp: manager is closed")
	}
	cl, cached := m.clients[language]
	m.mu.Unlock()
	if cached {
		if err := cl.requestProbe(); err == nil {
			return cl, nil
		}
		// The server died (crash, timeout kill): drop it and restart
		// lazily below so one bad session does not poison the feature.
		m.mu.Lock()
		if m.clients[language] == cl {
			delete(m.clients, language)
		}
		m.mu.Unlock()
	}
	sc, ok := m.cfg.Servers[language]
	if !ok && language == "javascript" {
		// typescript-language-server serves JavaScript too; alias the
		// javascript language id to the typescript server config unless a
		// dedicated javascript entry is configured.
		sc, ok = m.cfg.Servers["typescript"]
	}
	if !ok || sc.Command == "" {
		return nil, fmt.Errorf("lsp: no language server configured for %q; set lsp.servers.%s in config.json", language, language)
	}

	root := m.workspaceRoot(dir, sc.RootMarkers)
	timeout := time.Duration(m.cfg.LSPTimeout()) * time.Second
	startCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	proc, err := m.startProc(startCtx, sc.Command, sc.Args,
		WithDir(root),
		WithEnv(sc.Env),
		WithLogf(m.logf),
	)
	if err != nil {
		return nil, err
	}
	cl, err = StartClient(startCtx, sc.Command, proc, root, sc.InitializationOptions, timeout)
	if err != nil {
		// StartClient owns process cleanup on every failure path.
		return nil, err
	}
	m.mu.Lock()
	// A concurrent start may have won; keep one client.
	if existing, ok := m.clients[language]; ok {
		m.mu.Unlock()
		cl.Shutdown()
		return existing, nil
	}
	// Close may have run while the handshake was in flight: do not
	// register a live client into a closed manager, where a later Close
	// would never see (or shut down) it.
	if m.closed {
		m.mu.Unlock()
		cl.Shutdown()
		return nil, fmt.Errorf("lsp: manager is closed")
	}
	m.clients[language] = cl
	m.mu.Unlock()
	return cl, nil
}

// requestProbe fails fast when a cached client's server has died, so the
// next call restarts lazily instead of erroring mid-session forever.
func (c *Client) requestProbe() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead {
		reason := c.deadReason
		if reason != "" {
			return fmt.Errorf("%s: %s", ErrClientDead, reason)
		}
		return ErrClientDead
	}
	return nil
}

// workspaceRoot picks the nearest ancestor of dir containing one of the
// server's root markers, falling back to the first approved root. The
// ancestor walk is clamped to the approved root containing dir: a marker
// above the sandbox boundary (e.g. a go.mod in /parent for a workspace at
// /parent/work) must not make the server's cwd and initialization root
// escape the approved scope.
func (m *Manager) workspaceRoot(dir string, markers []string) string {
	base := dir
	if base == "" && len(m.roots) > 0 {
		base = m.roots[0]
	}
	if base == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "."
		}
		base = wd
	}
	abs, err := filepath.Abs(base)
	if err != nil {
		return base
	}
	boundary := m.containingRoot(abs)
	if len(markers) == 0 {
		return boundary
	}
	cur := abs
	for {
		for _, marker := range markers {
			if fi, err := os.Stat(filepath.Join(cur, marker)); err == nil && !fi.IsDir() {
				return cur
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur || !withinRoot(parent, boundary) {
			break
		}
		cur = parent
	}
	return boundary
}

// containingRoot returns the longest approved root that contains abs, or
// abs itself when no approved root applies (no sandbox configured).
func (m *Manager) containingRoot(abs string) string {
	best := ""
	for _, root := range m.roots {
		if root == "" {
			continue
		}
		if withinRoot(abs, root) && len(root) > len(best) {
			best = root
		}
	}
	if best == "" {
		return abs
	}
	return best
}

// withinRoot reports whether path is inside root (inclusive).
func withinRoot(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, "..") && rel != "")
}

// Languages lists configured language ids (sorted; used by diagnostics).
func (m *Manager) Languages() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.cfg.Servers))
	for lang := range m.cfg.Servers {
		out = append(out, lang)
	}
	sort.Strings(out)
	return out
}

// liveClients returns every currently-alive client (dead ones excluded so
// callers never route work into a dead stream).
func (m *Manager) liveClients() []*Client {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Client, 0, len(m.clients))
	for _, cl := range m.clients {
		if cl.alive() {
			out = append(out, cl)
		}
	}
	return out
}

// liveClientsOrdered returns the live clients sorted by their language
// key, so merges across several servers are deterministic between calls
// (liveClients enumerates a map).
func (m *Manager) liveClientsOrdered() []*Client {
	m.mu.Lock()
	defer m.mu.Unlock()
	type langClient struct {
		lang string
		cl   *Client
	}
	pairs := make([]langClient, 0, len(m.clients))
	for lang, cl := range m.clients {
		if cl.alive() {
			pairs = append(pairs, langClient{lang, cl})
		}
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].lang < pairs[j].lang })
	out := make([]*Client, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, p.cl)
	}
	return out
}

// clientForPath returns the client for path's language, if one is running.
func (m *Manager) clientForPath(path string) *Client {
	language := DetectLanguage(path)
	if language == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cl := m.clients[language]
	if cl != nil && !cl.alive() {
		return nil
	}
	return cl
}

// Close shuts every live client down. Idempotent.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	clients := make([]*Client, 0, len(m.clients))
	for _, cl := range m.clients {
		clients = append(clients, cl)
	}
	m.clients = make(map[string]*Client)
	m.mu.Unlock()
	for _, cl := range clients {
		cl.Shutdown()
	}
}

// LanguageForPath detects the language id for a file path.
func (m *Manager) LanguageForPath(path string) (string, error) {
	lang := DetectLanguage(path)
	if lang == "" {
		return "", fmt.Errorf("lsp: cannot determine language for %q", path)
	}
	return lang, nil
}

// ConfigSnapshot returns the effective server table for diagnostics.
func (m *Manager) ConfigSnapshot() map[string]config.LSPServerConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]config.LSPServerConfig, len(m.cfg.Servers))
	for lang, sc := range m.cfg.Servers {
		out[lang] = sc
	}
	return out
}

// MaxResults returns the configured per-result cap.
func (m *Manager) MaxResults() int { return m.cfg.LSPMaxResults() }

// Timeout returns the configured per-request timeout.
func (m *Manager) Timeout() time.Duration {
	return time.Duration(m.cfg.LSPTimeout()) * time.Second
}
