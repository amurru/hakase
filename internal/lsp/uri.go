// uri.go - file URI conversion and sandbox-aware path resolution
// (docs/lsp-tools/spec.md LT-003/LT-004). Every path that leaves this
// package as a file:// URI is resolved against approved roots first; a
// path outside them is refused before the server ever sees it.
package lsp

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"amurru/hakase/internal/sandbox"
)

// pathToURI converts an absolute filesystem path to a file:// URI. The
// path component always starts with "/" (a Windows drive path "C:\foo"
// becomes "file:///C:/foo"; without the added slash url.URL would parse
// the drive letter as the host).
func pathToURI(path string) string {
	slash := filepath.ToSlash(path)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	return "file://" + (&url.URL{Path: slash}).String()
}

// uriToPath converts a file:// URI back to a filesystem path. Non-file
// schemes return "" (the caller skips them). Windows drive URIs carry the
// path as "/C:/...", so the leading slash is dropped for drive paths.
func uriToPath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return ""
	}
	if u.Host != "" && u.Host != "localhost" {
		return ""
	}
	p := u.Path
	if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	return filepath.FromSlash(p)
}

// resolveInRoots resolves a user-supplied path (absolute or relative to
// base) and verifies it falls inside one of the approved read roots.
// write additionally consults the sandbox's scoped-path resolution so
// deny rules and basenames apply exactly as they do for file tools.
func resolveInRoots(sb *sandbox.SandboxConfig, base, path string, write bool) (string, error) {
	abs := path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(base, path)
	}
	abs = filepath.Clean(abs)
	if _, err := os.Stat(abs); err != nil {
		return "", fmt.Errorf("lsp: %q: %w", path, err)
	}
	if sb == nil {
		return abs, nil
	}
	resolved, err := sb.ResolveScopedPath(abs, write)
	if err != nil {
		return "", fmt.Errorf("lsp: %q is outside the approved sandbox roots", path)
	}
	return resolved, nil
}

// DetectLanguage maps a filename to the language id used to pick a server
// (docs/lsp-tools/spec.md LT-003). Multi-dot suffixes (d.ts) check before
// single ones.
func DetectLanguage(name string) string {
	base := strings.ToLower(filepath.Base(name))
	switch {
	case strings.HasSuffix(base, ".d.ts"), strings.HasSuffix(base, ".tsx"), strings.HasSuffix(base, ".ts"):
		return "typescript"
	case strings.HasSuffix(base, ".jsx"), strings.HasSuffix(base, ".js"), strings.HasSuffix(base, ".mjs"), strings.HasSuffix(base, ".cjs"):
		return "javascript"
	case strings.HasSuffix(base, ".go"):
		return "go"
	case strings.HasSuffix(base, ".py"):
		return "python"
	case strings.HasSuffix(base, ".rs"):
		return "rust"
	case strings.HasSuffix(base, ".rb"):
		return "ruby"
	case strings.HasSuffix(base, ".java"):
		return "java"
	case strings.HasSuffix(base, ".c"), strings.HasSuffix(base, ".h"):
		return "c"
	case strings.HasSuffix(base, ".cpp"), strings.HasSuffix(base, ".cc"), strings.HasSuffix(base, ".hpp"), strings.HasSuffix(base, ".hh"):
		return "cpp"
	default:
		return ""
	}
}
