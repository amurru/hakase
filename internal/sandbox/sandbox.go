package sandbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"amurru/hakase/internal/interfaces"
	"amurru/hakase/internal/permissions"

	"github.com/cyphar/filepath-securejoin"
)

// SandboxMode selects the sandboxing strategy.
type SandboxMode string

const (
	SandboxModeOff        SandboxMode = "off"
	SandboxModePaths      SandboxMode = "paths"
	SandboxModeBubblewrap SandboxMode = "bubblewrap"
	// SandboxModeLandlock is reserved for future in-process Landlock + seccomp
	// confinement (Phase 3). It is accepted as a string so existing configs
	// fail with an actionable error from ValidateSandboxConfig instead of a
	// JSON-shape error, but it is never enforced: buildExecCommand refuses it
	// and config loading must reject it (issue #14). Do not add it to any
	// "supported modes" list until a real LSM enforcement lands.
	SandboxModeLandlock SandboxMode = "landlock"
)

// SandboxConfig is the resolved, normalized sandbox configuration used
// throughout the runtime. Roots are absolute, cleaned, and symlink-evaluated.
// A nil *SandboxConfig means confinement is disabled.
type SandboxConfig struct {
	Mode           SandboxMode
	WorkspaceRoots []string
	ReadRoots      []string
	DenyRoots      []string
	// DenyBasenames rejects any file with one of these base names inside a
	// scoped root regardless of location (e.g. nested dotenv files such as
	// services/api/.env). Populated implicitly by LoadSandboxConfig.
	DenyBasenames   []string
	AllowNetwork    bool
	AllowPipInstall bool
	// PipAllowlist gates auto-pip installs by package name (S18): empty
	// means deny-all (fail-closed). Matching is exact lowercase, no globs.
	// Under S27 strict pins, entries may carry an exact pin (name==version);
	// the pin is what installs.
	PipAllowlist []string
	// PipStrictPins turns on the S27 lane (additive, default off = exact
	// S18 behavior, no v1 break): allowlist entries must carry exact
	// == pins, recorded hashes are required when PipHashes is non-empty,
	// and the .venv integrity gate runs before the choke.
	PipStrictPins bool
	// PipHashes maps lowercase package base name to allowed sha256 hex
	// digests (S27 require-hashes). Consulted only under PipStrictPins;
	// when non-empty, a package without a recorded hash is denied.
	PipHashes map[string][]string
	// PipTrustedSitecustomize holds allowed sha256 hex digests of
	// sitecustomize.py / usercustomize.py content (S27 .venv integrity).
	// Consulted only under PipStrictPins; empty means any such file
	// present in .venv denies (fail-closed: unexpected import hooks).
	PipTrustedSitecustomize []string
	Permissions             map[string]string
	AllowedCommands         []string
	DenyPatterns            []string
	RiskThreshold           string
	AllowFallback           bool
}

// SandboxJSON is the on-disk JSON shape for the "sandbox" config block.
type SandboxJSON struct {
	Mode            string   `json:"mode,omitempty"`
	WorkspaceRoots  []string `json:"workspace_roots,omitempty"`
	ReadRoots       []string `json:"read_roots,omitempty"`
	DenyRoots       []string `json:"deny_roots,omitempty"`
	AllowNetwork    bool     `json:"allow_network,omitempty"`
	AllowPipInstall bool     `json:"allow_pip_install,omitempty"`
	// PipAllowlist gates auto-pip installs by package name (S18, additive,
	// default empty = deny-all). Exact lowercase match, no globs.
	// Under S27 strict pins entries may carry == pins.
	PipAllowlist []string `json:"pip_allowlist,omitempty"`
	// PipStrictPins turns on the S27 lane (additive, default off).
	PipStrictPins bool `json:"pip_strict_pins,omitempty"`
	// PipHashes maps lowercase base name to allowed sha256 hex digests.
	PipHashes map[string][]string `json:"pip_hashes,omitempty"`
	// PipTrustedSitecustomize holds allowed import-hook content hashes.
	PipTrustedSitecustomize []string          `json:"pip_trusted_sitecustomize,omitempty"`
	Permissions             map[string]string `json:"permissions,omitempty"`
	AllowedCommands         []string          `json:"allowed_commands,omitempty"`
	DenyPatterns            []string          `json:"deny_patterns,omitempty"`
	RiskThreshold           string            `json:"risk_threshold,omitempty"`
	AllowFallback           bool              `json:"allow_fallback,omitempty"`
}

// CurrentSandbox is the package-level sandbox configuration consulted by
// buildExecCommand and file-ops tools. It is nil when sandboxing is disabled.
// Set at startup by the main package.
var CurrentSandbox *SandboxConfig

// Context-scoped sandbox override (project-registry DP-7): a project-bound
// agent run pins the run's workspace/read roots to the project checkout
// without touching the process-wide CurrentSandbox. The exec/file/git
// resolvers prefer the context value over CurrentSandbox.
type sandboxCtxKey struct{}

// WithConfig returns ctx carrying sb as the effective sandbox for that scope.
func WithConfig(ctx context.Context, sb *SandboxConfig) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, sandboxCtxKey{}, sb)
}

// ConfigFrom returns the sandbox that applies to ctx: the context-scoped
// override when present, otherwise CurrentSandbox.
func ConfigFrom(ctx context.Context) *SandboxConfig {
	if ctx != nil {
		if sb, ok := ctx.Value(sandboxCtxKey{}).(*SandboxConfig); ok {
			return sb
		}
	}
	return CurrentSandbox
}

// PinnedTo returns a copy of base whose workspace and read roots are pinned to
// root alone (typically a project checkout). Mode, deny roots/basenames,
// permissions, allowlist, deny patterns, risk threshold, and fallback are
// preserved. Returns nil when base is nil - confinement disabled stays
// disabled, and a pinned copy is only ever built on top of an active sandbox.
func PinnedTo(base *SandboxConfig, root string) *SandboxConfig {
	if base == nil {
		return nil
	}
	cp := *base
	cp.WorkspaceRoots = normalizeRoots([]string{root})
	cp.ReadRoots = append([]string(nil), cp.WorkspaceRoots...)
	return &cp
}

// LoadSandboxConfig converts a *SandboxJSON into a normalized *SandboxConfig,
// applying defaults and resolving roots.
func LoadSandboxConfig(s *SandboxJSON) *SandboxConfig {
	if s == nil {
		s = &SandboxJSON{}
	}
	sb := &SandboxConfig{
		Mode:            SandboxMode(s.Mode),
		WorkspaceRoots:  append([]string(nil), s.WorkspaceRoots...),
		ReadRoots:       append([]string(nil), s.ReadRoots...),
		DenyRoots:       append([]string(nil), s.DenyRoots...),
		AllowNetwork:    s.AllowNetwork,
		AllowPipInstall: s.AllowPipInstall,
		PipAllowlist:    append([]string(nil), s.PipAllowlist...),
		PipStrictPins:   s.PipStrictPins,
		PipHashes: func() map[string][]string {
			if s.PipHashes == nil {
				return nil
			}
			// Low config surface: keys normalize to lowercase at load so
			// "Requests" and "requests" bind the same allowlist entry
			// (matchStrictAllowlist compares lowercase).
			out := make(map[string][]string, len(s.PipHashes))
			for k, v := range s.PipHashes {
				out[strings.ToLower(strings.TrimSpace(k))] = append([]string(nil), v...)
			}
			return out
		}(),
		PipTrustedSitecustomize: append([]string(nil), s.PipTrustedSitecustomize...),
		Permissions:             s.Permissions,
		AllowedCommands:         append([]string(nil), s.AllowedCommands...),
		DenyPatterns:            append([]string(nil), s.DenyPatterns...),
		RiskThreshold:           s.RiskThreshold,
		AllowFallback:           s.AllowFallback,
	}

	switch sb.Mode {
	case SandboxModeOff, SandboxModePaths, SandboxModeBubblewrap, SandboxModeLandlock:
	default:
		sb.Mode = SandboxModePaths
	}

	// WIN-005: bubblewrap does not exist on Windows - coerce to paths mode
	// (the only supported v1 mode) with a logged warning. No hard error, no
	// silent bare-exec fallback; the audit trail shows the effective mode.
	// Landlock is deliberately NOT coerced here: it is unimplemented on every
	// platform (issue #14) and must fail loudly via ValidateSandboxConfig /
	// buildExecCommand instead of silently becoming paths.
	if runtime.GOOS == "windows" && sb.Mode == SandboxModeBubblewrap {
		// stderr, not stdout: this runs during config load, and stdout is the
		// machine-output channel for commands like `hakase run --output json`.
		fmt.Fprintf(os.Stderr, "hakase: sandbox mode %q is not supported on Windows; coercing to %q\n",
			sb.Mode, SandboxModePaths)
		sb.Mode = SandboxModePaths
	}

	if len(sb.WorkspaceRoots) == 0 {
		sb.WorkspaceRoots = []string{"."}
	}
	sb.WorkspaceRoots = normalizeRoots(sb.WorkspaceRoots)

	if len(sb.ReadRoots) == 0 {
		sb.ReadRoots = append([]string(nil), sb.WorkspaceRoots...)
	} else {
		sb.ReadRoots = normalizeRoots(sb.ReadRoots)
	}

	sb.DenyRoots = normalizeRoots(append(sensitiveFilePaths(), sb.DenyRoots...))
	sb.DenyBasenames = []string{".env"}

	if sb.Permissions == nil {
		sb.Permissions = map[string]string{
			"system_exec":        "ask",
			"python_interpreter": "allow",
			"write_file":         "allow",
		}
	}

	return sb
}

// ErrLandlockNotImplemented is returned when sandbox.mode is "landlock".
// Landlock LSM confinement is planned (Phase 3) but not implemented: accepting
// the mode and silently degrading to path-auditing-only exec would be silent
// isolation loss, the worst failure mode a harness can have (issue #14).
// Callers must surface this error at config load, never coerce it to paths.
var ErrLandlockNotImplemented = fmt.Errorf("sandbox.mode %q is not yet implemented (Phase 3 planned); use %q or %q",
	SandboxModeLandlock, SandboxModePaths, SandboxModeBubblewrap)

// ValidateSandboxConfig rejects sandbox configurations that cannot be
// enforced. Currently that is only landlock mode (unimplemented on every
// platform). A nil config means confinement disabled and is valid. Unknown
// modes are already normalized to paths by LoadSandboxConfig before this runs,
// so only the explicit landlock reservation fails here - consistent with the
// repo's config-honesty precedent (redact_secrets:false hard-errors rather
// than being ignored).
func ValidateSandboxConfig(sb *SandboxConfig) error {
	if sb == nil {
		return nil
	}
	if sb.Mode == SandboxModeLandlock {
		return ErrLandlockNotImplemented
	}
	return nil
}

// BwrapAvailable reports whether the bubblewrap binary resolves on PATH.
// It is the runtime counterpart to the config-time mode check: bubblewrap
// mode is enforceable only when this is true.
func BwrapAvailable() bool {
	_, err := bwrapPath()
	return err == nil
}

// SandboxStartupWarning returns a human-readable warning when the configured
// sandbox mode cannot actually be enforced in this process, or "" when the
// mode is enforceable. Callers (TUI, web/serve bootstrap) must surface a
// non-empty return loudly at startup (stderr + log + UI), not just debug
// logs (issue #14 acceptance: no sandboxed-to-unsandboxed transition without
// a visible notice).
//
// Cases:
//   - landlock: always unenforceable (unimplemented) - points at Validate.
//   - bubblewrap without bwrap on PATH and AllowFallback=false: hard error at
//     exec time, but warn at startup so the operator learns before the first
//     tool call fails.
//   - bubblewrap without bwrap on PATH and AllowFallback=true: every exec
//     degrades to path-auditing-only confinement - warn that isolation is
//     reduced and each fallback is audit-logged.
func SandboxStartupWarning(sb *SandboxConfig) string {
	if sb == nil || sb.Mode == SandboxModeOff {
		return ""
	}
	if sb.Mode == SandboxModeLandlock {
		return fmt.Sprintf("sandbox.mode %q is not implemented; system_exec will be refused - set mode to %q or %q",
			SandboxModeLandlock, SandboxModePaths, SandboxModeBubblewrap)
	}
	if sb.Mode == SandboxModeBubblewrap && !BwrapAvailable() {
		if sb.AllowFallback {
			return "sandbox.mode bubblewrap configured but bwrap not found on PATH; commands will run with path-confinement only (no kernel isolation) and each fallback is audit-logged - install the bubblewrap package for full isolation"
		}
		return "sandbox.mode bubblewrap configured but bwrap not found on PATH; system_exec will be refused until bwrap is installed or sandbox.allow_fallback is explicitly enabled"
	}
	return ""
}

// hakaseHomeDir mirrors config.HakaseHome without importing internal/config
// (which imports this package): $HAKASE_HOME when set, otherwise ~/.hakase.
func hakaseHomeDir() string {
	if h := os.Getenv("HAKASE_HOME"); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".hakase")
}

// sensitiveFilePaths lists well-known hakase-owned files whose contents are
// secrets: the project config with provider API keys, dotenv files, the
// user-level config fallback, MCP server tokens, the admin credential hash,
// and the JWT signing secret. LoadSandboxConfig appends them to DenyRoots on
// every construction, so no read or write scope can serve their contents no
// matter how permissive the configured workspace/read roots are.
func sensitiveFilePaths() []string {
	var paths []string
	if cwd, err := os.Getwd(); err == nil {
		paths = append(paths,
			filepath.Join(cwd, "config.json"),
			filepath.Join(cwd, ".env"),
		)
	}
	if home := hakaseHomeDir(); home != "" {
		paths = append(paths,
			filepath.Join(home, "config.json"),
			filepath.Join(home, "mcp.json"),
			filepath.Join(home, "credentials.json"),
			filepath.Join(home, "jwt-secret"),
			filepath.Join(home, "cronjobs.json"),
			filepath.Join(home, "channels.json"),
			// Hook trust store (docs/hooks/spec.md HK-105): the agent
			// must never rewrite its own trust decisions.
			filepath.Join(home, "hooks-trust.json"),
		)
	}
	return paths
}

// normalizeRoots cleans, evaluates symlinks, and de-duplicates a list of root paths.
func normalizeRoots(roots []string) []string {
	if len(roots) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(roots))
	out := make([]string, 0, len(roots))
	for _, r := range roots {
		if strings.TrimSpace(r) == "" {
			continue
		}
		abs, err := filepath.Abs(expandHome(r))
		if err != nil {
			continue
		}
		cleaned := filepath.Clean(abs)
		resolved, err := filepath.EvalSymlinks(cleaned)
		if err != nil {
			resolved = cleaned
		}
		if _, dup := seen[resolved]; dup {
			continue
		}
		seen[resolved] = struct{}{}
		out = append(out, resolved)
	}
	return out
}

// expandHome replaces a leading "~" with the user's home directory. Both
// "~/" and "~\" are expanded: Unix-flavored commands commonly emit "~/..."
// even on Windows, where filepath.Separator would otherwise miss it.
func expandHome(p string) string {
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
		return p
	}
	if strings.HasPrefix(p, "~"+string(filepath.Separator)) || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// canonicalRootCache memoizes canonicalizePath results for sandbox config
// roots. ResolveScopedPath and the command audit canonicalize the candidate
// path (folding 8.3 short names, case, and junctions on Windows), so a root
// registered in a non-canonical form - e.g. the RUNNER~1 style temp paths CI
// runners hand out - would never contain its own canonical candidates.
// Both sides must be in the same form. Best effort: a root that cannot be
// canonicalized (missing, inaccessible) keeps its raw form.
var canonicalRootCache sync.Map // string -> string

// canonicalRoot returns root in on-disk canonical form, cached per raw
// string. Identity on non-Windows platforms.
func canonicalRoot(root string) string {
	if runtime.GOOS != "windows" || root == "" {
		return root
	}
	// A genuine UNC read root keeps its network authority: canonicalizePath
	// would degrade `\\server\share` onto the current drive root (`C:\share`), so
	// the root would never contain its own share candidates. Compare it as
	// written (fail-closed when the share is not listed). Device namespaces
	// (`\\?\C:`, `\\.\C:`) are not shares even though filepath.VolumeName
	// reports a `\\`-shaped volume for them, so a root written in device
	// spelling is canonicalized below and then compares equal to its plain
	// candidates; passing it through would let a token match the raw device
	// root while canonicalized deny-root comparisons miss it.
	if isUNCVolume(root) && !isDeviceNamespacePath(root) {
		return root
	}
	if v, ok := canonicalRootCache.Load(root); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	c, err := canonicalizePath(root, false)
	if err != nil || c == "" {
		c = root
	}
	canonicalRootCache.Store(root, c)
	return c
}

// isDeviceNamespacePath reports whether p starts with a Win32 device namespace
// prefix (`\\?\` or `\\.\`), accepting "/" as a separator the way Win32 does.
// filepath.VolumeName reports such a prefix as a `\\`-shaped volume, so
// isUNCVolume alone cannot tell a device path from a network share. The check
// is pure string matching and safe on every platform; canonicalRoot guards the
// call behind its GOOS check.
func isDeviceNamespacePath(p string) bool {
	if len(p) < 4 {
		return false
	}
	sep := func(b byte) bool { return b == '\\' || b == '/' }
	return sep(p[0]) && sep(p[1]) && (p[2] == '?' || p[2] == '.') && sep(p[3])
}

// within reports whether target is contained under root. On Windows the
// comparison is case-insensitive (NTFS/Win32 path case-insensitivity:
// C:\Foo and c:\foo are the same path) and the root is canonicalized first
// so short-name/case variants of the same directory match their
// canonicalized candidates.
func within(root, target string) bool {
	root = canonicalRoot(root)
	if runtime.GOOS == "windows" {
		root = strings.ToLower(root)
		target = strings.ToLower(target)
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == ".." {
		return false
	}
	if strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// ResolveScopedPath is the core path-confinement helper. When the sandbox
// is off (sb == nil or Mode == off) it returns filepath.Abs(path).
func (sb *SandboxConfig) ResolveScopedPath(path string, write bool) (string, error) {
	if sb == nil || sb.Mode == SandboxModeOff {
		return filepath.Abs(path)
	}

	p := expandHome(path)
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("resolveScopedPath: cwd: %w", err)
		}
		p = filepath.Join(cwd, p)
	}
	p = filepath.Clean(p)

	// WIN-005: reject Win32 path aliases (trailing dots/spaces, ADS,
	// device namespaces, drive-relative forms) on the raw input before any
	// containment math - the OS would resolve them onto the base path the
	// string checks just approved.
	if err := checkPathAlias(path); err != nil {
		return "", fmt.Errorf("path %q rejected: %w", path, err)
	}
	// Canonicalize (handle-based on Windows): folds junctions, reparse
	// points, 8.3 short names, and case, so every check below runs against
	// the path the OS would actually open. Existing paths are opened with
	// the caller's intended access mode.
	if canon, cerr := canonicalizePath(p, write); cerr == nil {
		p = filepath.Clean(canon)
	}

	for _, d := range sb.DenyRoots {
		if within(d, p) {
			return "", fmt.Errorf("path %q is in a denied root", path)
		}
	}
	if write && isHookConfigPath(p) {
		return "", fmt.Errorf("path %q is a protected hook config (agent writes denied)", path)
	}
	if sb.deniedBasename(p) {
		return "", fmt.Errorf("path %q is a denied sensitive file", path)
	}

	roots := sb.WorkspaceRoots
	if !write {
		roots = sb.ReadRoots
	}
	for _, root := range roots {
		// Work against the canonical root form so SecureJoin (and the
		// returned path) share the canonical form of the candidate; the
		// containment checks canonicalize either way.
		root = canonicalRoot(root)
		if !within(root, p) {
			continue
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			continue
		}
		joined, err := securejoin.SecureJoin(root, rel)
		if err != nil {
			continue
		}
		resolved := joined
		if r, rerr := filepath.EvalSymlinks(joined); rerr == nil {
			if !within(root, r) {
				return "", fmt.Errorf("path %q escapes workspace root after symlink resolution", path)
			}
			resolved = r
		} else if r, rerr := filepath.EvalSymlinks(p); rerr == nil {
			if !within(root, r) {
				return "", fmt.Errorf("path %q escapes workspace root after symlink resolution", path)
			}
			resolved = r
		}
		// Re-check deny rules against the fully resolved path: a symlink
		// inside an approved root may resolve into a denied root or onto a
		// sensitive file, which would otherwise bypass the pre-join check.
		for _, d := range sb.DenyRoots {
			if within(d, resolved) {
				return "", fmt.Errorf("path %q resolves into a denied root", path)
			}
		}
		if write && isHookConfigPath(resolved) {
			return "", fmt.Errorf("path %q resolves to a protected hook config (agent writes denied)", path)
		}
		if sb.deniedBasename(resolved) {
			return "", fmt.Errorf("path %q resolves to a denied sensitive file", path)
		}
		return joined, nil
	}

	if write {
		return "", fmt.Errorf("path %q is outside approved workspace", path)
	}
	return "", fmt.Errorf("path %q is outside approved read roots", path)
}

// WorkspaceRoot returns the first workspace root, used by other agents to
// pin cmd.Dir. Returns "" when sb is nil or the sandbox is off.
func (sb *SandboxConfig) WorkspaceRoot() string {
	if sb == nil || sb.Mode == SandboxModeOff {
		return ""
	}
	if len(sb.WorkspaceRoots) == 0 {
		return ""
	}
	return sb.WorkspaceRoots[0]
}

// Permitted returns the permission action for a tool name and whether it
// was explicitly set. ok is false when the tool is not in the Permissions map.
func (sb *SandboxConfig) Permitted(tool string) (action string, ok bool) {
	if sb == nil || sb.Permissions == nil {
		return "", false
	}
	action, ok = sb.Permissions[tool]
	return action, ok
}

// isHookConfigPath reports paths of the form <dir>/.hakase/hooks.json:
// project (and user-level) hook files the agent must never overwrite.
// Reads stay allowed (transparency — the agent may inspect the automation
// that governs it); only writes are denied, enforced in ResolveScopedPath
// below. This is the CVE-2026-25725 control: sandboxed code must not buy
// host-privilege persistence by editing hook config — and even if a write
// lands through another path (e.g. shell redirection inside a permissive
// sandbox), the trust gate still refuses to execute untrusted hooks.
func isHookConfigPath(p string) bool {
	base, parent := filepath.Base(p), filepath.Base(filepath.Dir(p))
	if runtime.GOOS == "windows" {
		return strings.EqualFold(base, "hooks.json") && strings.EqualFold(parent, ".hakase")
	}
	return base == "hooks.json" && parent == ".hakase"
}

// deniedBasename reports whether the base name of p matches an implicitly
// denied sensitive basename (e.g. .env anywhere under a scoped root). The
// comparison is case-insensitive on Windows, where file names are too.
func (sb *SandboxConfig) deniedBasename(p string) bool {
	if sb == nil || len(sb.DenyBasenames) == 0 {
		return false
	}
	base := filepath.Base(p)
	for _, b := range sb.DenyBasenames {
		if runtime.GOOS == "windows" {
			if strings.EqualFold(base, b) {
				return true
			}
			continue
		}
		if base == b {
			return true
		}
	}
	return false
}

// DeniedPath reports whether target falls under any deny root (including the
// implicit sensitive-file denies added by LoadSandboxConfig) or carries a
// denied sensitive basename. It is a cheap
// string containment check for hiding entries from directory listings; the
// authoritative enforcement stays in ResolveScopedPath.
func (sb *SandboxConfig) DeniedPath(target string) bool {
	if sb == nil {
		return false
	}
	// WIN-005: alias rejection first - a listing entry like "config.json."
	// or "config.json:ads" must be treated as the denied base file.
	if err := checkPathAlias(target); err != nil {
		return true
	}
	if sb.deniedBasename(target) {
		return true
	}
	p := filepath.Clean(target)
	for _, d := range sb.DenyRoots {
		if within(d, p) {
			return true
		}
	}
	// The raw form missed: retry the canonical candidate (short-name/case
	// variants of the same file on Windows). The syscall only runs for
	// non-matches, keeping the common listing-filter path cheap.
	if cp, err := canonicalizePath(p, false); err == nil && cp != p {
		for _, d := range sb.DenyRoots {
			if within(d, cp) {
				return true
			}
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Cross-package function hooks set by the main package at startup.
// These bridge the sandbox package to root-level gate, approval, audit,
// and context functions that have not yet been migrated to internal packages.
// ---------------------------------------------------------------------------

// CommandAuditEntry records one command-execution decision.
type CommandAuditEntry struct {
	Timestamp time.Time `json:"timestamp"`
	Tool      string    `json:"tool"`
	Command   string    `json:"command"`
	Args      []string  `json:"args"`
	CWD       string    `json:"cwd"`
	// SessionID is the hakase session of the asking run (possibly empty).
	SessionID   string `json:"session_id,omitempty"`
	SandboxMode string `json:"sandbox_mode"`
	Decision    string `json:"decision"`
	Risk        string `json:"risk"`
	Reason      string `json:"reason"`
	DurationMs  int64  `json:"duration_ms"`
	ExitCode    int    `json:"exit_code"`
	// PolicyRule cites the permissions rule behind a policy decision
	// (docs/permissions/ PM-004); zero when the risk gate decided alone.
	PolicyRule permissions.PolicyRule `json:"policy_rule,omitempty"`
}

// GateDecision is the outcome of evaluating one command.
type GateDecision struct {
	Action GateAction
	Risk   CommandRisk
	Reason string
	// PolicyRule cites the permissions rule behind a policy deny/ask
	// (nil when the risk gate decided on its own).
	PolicyRule *permissions.Rule
}

// GateAction is the policy outcome.
type GateAction string

const (
	ActionAllow GateAction = "allow"
	ActionAsk   GateAction = "ask"
	ActionDeny  GateAction = "deny"
)

// CommandRisk classifies a parsed command's danger level.
type CommandRisk int

const (
	RiskLow CommandRisk = iota
	RiskMedium
	RiskHigh
	RiskUnknown
)

func (r CommandRisk) String() string {
	switch r {
	case RiskLow:
		return "low"
	case RiskMedium:
		return "medium"
	case RiskHigh:
		return "high"
	case RiskUnknown:
		return "unknown"
	default:
		return "unknown"
	}
}

// EvaluateCommandFunc is set by main to gate-evaluate a system command.
// When nil, gate evaluation is skipped (fail-open; tests with nil sandbox).
var EvaluateCommandFunc func(sb *SandboxConfig, command string, args []string) GateDecision

// EvaluateCommandWithLabelFunc is set by main to gate-evaluate a system
// command under a Flow Guard label (FG-003). When non-nil, buildExecCommand
// prefers it over EvaluateCommandFunc, resolving the label from the call
// context. A nil label is fail-closed. Nil = flow gate off (legacy path).
var EvaluateCommandWithLabelFunc func(sb *SandboxConfig, command string, args []string, label *permissions.SessionLabel) GateDecision

// AuditCommandFunc is set by main to audit-log a command execution.
// When nil, auditing is no-op.
var AuditCommandFunc func(entry CommandAuditEntry)

// ApproveFunc is set by main to ask the user for approval.
// When nil, approval is denied (fail-closed).
var ApproveFunc func(ctx context.Context, req interfaces.ApprovalRequest) (bool, error)

// ApprovalDenyAllFunc is set by main to report approval.mode=deny.
// When non-nil and true, buildExecCommand and taskResolve refuse
// everything up front (H1: mode=deny must cover the allow path too,
// not just the ApproveExec ask path). Nil = feature off.
var ApprovalDenyAllFunc func() bool

// ApprovalExpiryFunc is set by main to return the configured approval expiry.
// When nil, defaults to 60s.
var ApprovalExpiryFunc func() time.Duration

// SubdirContextHintFunc is set by main to return a subdirectory context hint.
// When nil, returns "" (no-op).
var SubdirContextHintFunc func(dir string) string

// WrapUntrustedDataFunc is set by main to wrap untrusted content (file reads,
// search matches) in <UNTRUSTED_DATA> tags after injection scanning.
// When nil, returns the input unchanged (no-op).
var WrapUntrustedDataFunc func(s string) string

// SandboxNoticeFunc surfaces a sandbox-degradation notice in the UI for the
// run that triggered it (web SSE log line, TUI status bar). Set by the main
// package at startup (TUI, web/serve); when nil, notices are audit-logged and
// debug-logged only. sessionID may be empty for session-less surfaces.
// Issue #14: a sandboxed-to-unsandboxed transition must never be debug-only.
var SandboxNoticeFunc func(sessionID, msg string)

// notifySandboxFallback fans a fallback notice out to the UI hook (when set).
// The audit entry is always emitted by the caller; this is the visible half.
func notifySandboxFallback(sessionID, msg string) {
	if SandboxNoticeFunc != nil {
		SandboxNoticeFunc(sessionID, msg)
	}
}

// fileOpsInfo mirrors the root FileOpsSession type for RootDir access.
type fileOpsInfo struct {
	RootDir string
}

// safeSubdirHint calls SubdirContextHintFunc when non-nil, returning empty otherwise.
func safeSubdirHint(dir string) string {
	if SubdirContextHintFunc != nil {
		return SubdirContextHintFunc(dir)
	}
	return ""
}
