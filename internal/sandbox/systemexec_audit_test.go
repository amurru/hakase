package sandbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"amurru/hakase/internal/interfaces"
	"amurru/hakase/internal/permissions"
)

// TestAuditSystemCommandPathsRelativeOperands verifies that relative
// path-like operands resolve against the effective working directory (the
// workspace root unless an approved override is supplied) and are audited
// against deny roots and denied sensitive basenames - in both the sh -c
// form and the explicit argv form. Regression guard: auditPathToken used to
// skip every relative token, so "cat services/api/.env" could read a denied
// dotenv nested inside the workspace.
func TestAuditSystemCommandPathsRelativeOperands(t *testing.T) {
	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: []string{"/home/user/project"},
		ReadRoots:      []string{"/home/user/project"},
		DenyRoots:      []string{"/home/user/project/secrets"},
		DenyBasenames:  []string{".env"},
	}

	cases := []struct {
		name    string
		command string
		args    []string
		wantErr string // substring; "" = allowed
	}{
		{
			name:    "shell form nested dotenv rejected",
			command: "cat services/api/.env",
			wantErr: "denied sensitive file",
		},
		{
			name:    "explicit argv form nested dotenv rejected",
			command: "cat",
			args:    []string{"services/api/.env"},
			wantErr: "denied sensitive file",
		},
		{
			name:    "bare dotenv basename rejected",
			command: "cat .env",
			wantErr: "denied sensitive file",
		},
		{
			name:    "deny root subdir rejected",
			command: "cat secrets/key",
			wantErr: "denied sandbox root",
		},
		{
			name:    "parent escape into deny root rejected",
			command: "cat ../project/secrets/key",
			wantErr: "denied sandbox root",
		},
		{
			name:    "benign glob operands pass",
			command: "go build ./...",
			wantErr: "",
		},
		{
			name:    "flags and plain words pass",
			command: "ls -la src",
			wantErr: "",
		},
		{
			name:    "urls are not audited as paths",
			command: "curl https://example.com/a.env",
			wantErr: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := AuditSystemCommandPaths(sb, tc.command, tc.args, "")
			switch {
			case tc.wantErr == "":
				if err != nil {
					t.Fatalf("expected command to pass, got %v", err)
				}
			default:
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
			}
		})
	}
}

// TestAuditSystemCommandPathsExplicitWorkingDir pins that an approved
// working_dir override becomes the resolution base for relative operands:
// the same command is denied from one base and allowed from another.
func TestAuditSystemCommandPathsExplicitWorkingDir(t *testing.T) {
	tmp := t.TempDir()
	workspace := mustMkdir(t, filepath.Join(tmp, "workspace"))
	baseA := mustMkdir(t, filepath.Join(workspace, "a"))
	baseB := mustMkdir(t, filepath.Join(workspace, "b"))
	denied := mustMkdir(t, filepath.Join(baseA, "denied"))

	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: normalizeRoots([]string{workspace}),
		ReadRoots:      normalizeRoots([]string{workspace}),
	}
	sb.DenyRoots = normalizeRoots([]string{denied})

	// From baseA the operand lands inside the denied directory.
	if err := AuditSystemCommandPaths(sb, "cat denied/key", nil, baseA); err == nil || !strings.Contains(err.Error(), "denied sandbox root") {
		t.Fatalf("expected operand under denied working_dir base to be rejected, got %v", err)
	}
	// The identical command from the sibling base stays allowed.
	if err := AuditSystemCommandPaths(sb, "cat denied/key", nil, baseB); err != nil {
		t.Fatalf("same operand from sibling base should pass, got %v", err)
	}
	// A deny root itself can no longer serve as working_dir: the override is
	// resolved through ResolveScopedPath and fails closed.
	if err := AuditSystemCommandPaths(sb, "cat key", nil, denied); err == nil || !strings.Contains(err.Error(), "rejected by sandbox") {
		t.Fatalf("expected denied working_dir to fail closed, got %v", err)
	}

	// Basename denies are path-based like every sandbox deny: ".env" is
	// rejected from any base whether or not that exact file exists.
	sb.DenyBasenames = []string{".env"}
	if err := AuditSystemCommandPaths(sb, "cat .env", nil, ""); err == nil || !strings.Contains(err.Error(), "denied sensitive file") {
		t.Fatalf("expected path-based .env denial, got %v", err)
	}
}

// TestAuditSystemCommandPathsRelativeSymlinkIntoDenyRoot verifies that a
// workspace symlink reached through a relative operand cannot smuggle a read
// of a denied directory.
func TestAuditSystemCommandPathsRelativeSymlinkIntoDenyRoot(t *testing.T) {
	tmp := t.TempDir()
	workspace := mustMkdir(t, filepath.Join(tmp, "workspace"))
	secrets := mustMkdir(t, filepath.Join(workspace, "secrets"))
	mustWriteFile(t, filepath.Join(secrets, "key"), "sk-secret")
	mustSymlink(t, filepath.Join(secrets, "key"), filepath.Join(workspace, "leak.json"))

	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: normalizeRoots([]string{workspace}),
		ReadRoots:      normalizeRoots([]string{workspace}),
	}
	sb.DenyRoots = normalizeRoots([]string{secrets})

	// "./leak.json" carries a separator so it is audited; symlink resolution
	// lands inside the denied directory.
	if err := AuditSystemCommandPaths(sb, "cat ./leak.json", nil, ""); err == nil || !strings.Contains(err.Error(), "denied sandbox root") {
		t.Fatalf("expected relative symlink into deny root to be rejected, got %v", err)
	}
}

// TestAuditSystemCommandPathsRelativeWorkingDirResolved is a regression test:
// the workingDir override is resolved through ResolveScopedPath before it
// becomes the audit base. A raw relative override ("sub") used to leave the
// audit comparing absolute deny roots against relative candidates, so
// "cat secrets/key" passed while the process ran in workspace/sub.
func TestAuditSystemCommandPathsRelativeWorkingDirResolved(t *testing.T) {
	tmp := t.TempDir()
	workspace := mustMkdir(t, filepath.Join(tmp, "workspace"))
	secrets := mustMkdir(t, filepath.Join(workspace, "sub", "secrets"))
	mustWriteFile(t, filepath.Join(secrets, "key"), "sk-secret")

	t.Chdir(workspace)

	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: normalizeRoots([]string{workspace}),
		ReadRoots:      normalizeRoots([]string{workspace}),
	}
	sb.DenyRoots = normalizeRoots([]string{secrets})

	// workingDir "sub" resolves to workspace/sub; the operand then lands in
	// the denied directory and must be rejected.
	if err := AuditSystemCommandPaths(sb, "cat secrets/key", nil, "sub"); err == nil || !strings.Contains(err.Error(), "denied sandbox root") {
		t.Fatalf("expected denied read via relative workingDir to be rejected, got %v", err)
	}
	// A rejected override fails closed instead of auditing against garbage.
	if _, err := sb.ResolveScopedPath("../outside", false); err == nil {
		t.Skip("test premise requires ../outside to be outside approved roots")
	}
	if err := AuditSystemCommandPaths(sb, "cat x", nil, "../outside"); err == nil || !strings.Contains(err.Error(), "rejected by sandbox") {
		t.Fatalf("expected unresolvable working_dir to fail closed, got %v", err)
	}
}

// TestAuditSystemCommandPathsGlobExpansion verifies that shell glob
// metacharacters cannot mask denied targets: patterns are pre-expanded and
// every concrete match is audited against deny rules, for both relative and
// absolute operands.
func TestAuditSystemCommandPathsGlobExpansion(t *testing.T) {
	tmp := t.TempDir()
	workspace := mustMkdir(t, filepath.Join(tmp, "workspace"))
	deniedA := mustMkdir(t, filepath.Join(workspace, "a", "secrets"))
	allowedB := mustMkdir(t, filepath.Join(workspace, "b", "secrets"))
	mustWriteFile(t, filepath.Join(deniedA, "key"), "sk-a")
	mustWriteFile(t, filepath.Join(allowedB, "key"), "sk-b")
	mustWriteFile(t, filepath.Join(workspace, "main.go"), "package main")
	mustMkdir(t, filepath.Join(workspace, "sub", "secrets"))
	mustWriteFile(t, filepath.Join(workspace, "sub", "secrets", ".env"), "TOKEN=x")

	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: normalizeRoots([]string{workspace}),
		ReadRoots:      normalizeRoots([]string{workspace}),
		DenyBasenames:  []string{".env"},
	}
	sb.DenyRoots = normalizeRoots([]string{deniedA})

	cases := []struct {
		name    string
		command string
		args    []string
		wantErr string // substring; "" = allowed
	}{
		{
			name:    "relative glob reaching into deny root rejected",
			command: "cat */secrets/key",
			wantErr: "denied sandbox root",
		},
		{
			name:    "absolute glob reaching into deny root rejected",
			command: "cat " + workspace + "/*/secrets/key",
			wantErr: "denied sandbox root",
		},
		{
			name:    "suffix glob on dotenv basename rejected",
			command: "cat sub/secrets/*.env",
			args:    nil,
			wantErr: "denied sensitive file",
		},
		{
			name:    "benign code glob passes",
			command: "ls *.go",
			wantErr: "",
		},
		{
			name:    "glob matching only allowed paths passes",
			command: "cat b/secrets/*",
			wantErr: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := AuditSystemCommandPaths(sb, tc.command, tc.args, "")
			switch {
			case tc.wantErr == "":
				if err != nil {
					t.Fatalf("expected command to pass, got %v", err)
				}
			default:
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
			}
		})
	}
}

// TestAuditSystemCommandPathsRelativeEscapeRejected verifies that relative
// operands resolving outside every read root are rejected even when they
// dodge the deny rules: the relative branch enforces read-root confinement
// on literal, symlink-resolved, and glob-expanded candidates. Regression
// guard for "../other-workspace/private-key" style escapes.
func TestAuditSystemCommandPathsRelativeEscapeRejected(t *testing.T) {
	tmp := t.TempDir()
	workspace := mustMkdir(t, filepath.Join(tmp, "workspace"))
	outside := mustMkdir(t, filepath.Join(tmp, "other-workspace"))
	mustWriteFile(t, filepath.Join(outside, "private-key"), "sk")
	mustWriteFile(t, filepath.Join(outside, "a.pem"), "pem")

	// t.TempDir() lives under /tmp, which trustedExecDirs allows by default;
	// drop the trusted dirs for this test so the /tmp trust cannot mask the
	// escape being exercised.
	origTrusted := trustedExecDirs
	trustedExecDirs = nil
	t.Cleanup(func() { trustedExecDirs = origTrusted })

	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: normalizeRoots([]string{workspace}),
		ReadRoots:      normalizeRoots([]string{workspace}),
	}

	cases := []struct {
		name    string
		command string
		args    []string
	}{
		{"shell form escape", "cat ../other-workspace/private-key", nil},
		{"explicit argv form escape", "cat", []string{"../other-workspace/private-key"}},
		{"glob escape", "cat ../other-workspace/*.pem", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := AuditSystemCommandPaths(sb, tc.command, tc.args, "")
			if err == nil || !strings.Contains(err.Error(), "outside the sandbox") {
				t.Fatalf("expected outside-sandbox rejection, got %v", err)
			}
		})
	}

	// The same shape of operand inside the workspace stays allowed.
	mustWriteFile(t, filepath.Join(workspace, "notes.txt"), "hi")
	if err := AuditSystemCommandPaths(sb, "cat notes.txt", nil, ""); err != nil {
		t.Fatalf("in-workspace read should pass, got %v", err)
	}
}

// TestAuditSystemCommandPathsGlobOverflowRejected verifies that a glob
// expanding beyond maxGlobMatches is rejected outright instead of being
// audited only up to the cap - sh expands every match, so truncation would
// leave denied or unconfined paths past the limit unaudited.
func TestAuditSystemCommandPathsGlobOverflowRejected(t *testing.T) {
	workspace := t.TempDir()
	overflow := mustMkdir(t, filepath.Join(workspace, "overflow"))
	for i := 0; i <= maxGlobMatches; i++ {
		mustWriteFile(t, filepath.Join(overflow, fmt.Sprintf("f%04d.txt", i)), "x")
	}

	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: normalizeRoots([]string{workspace}),
		ReadRoots:      normalizeRoots([]string{workspace}),
	}

	// 1001 matches: even though every match sits inside the workspace, the
	// audit refuses patterns it cannot fully verify.
	if err := AuditSystemCommandPaths(sb, "cat overflow/*.txt", nil, ""); err == nil || !strings.Contains(err.Error(), "exceeding") {
		t.Fatalf("expected glob overflow rejection, got %v", err)
	}
	// A narrower pattern within the cap stays allowed.
	if err := AuditSystemCommandPaths(sb, "cat overflow/f000*.txt", nil, ""); err != nil {
		t.Fatalf("in-cap glob should pass, got %v", err)
	}
}

// TestAuditWindowsPosixRootedTokensNotTrusted pins the Medium fix for the
// POSIX-trust allow bypass: on Windows a POSIX-rooted token ("/tmp/x",
// "/usr/bin/env") has no drive letter, so the OS resolves it against the
// current drive root ("C:\tmp\x", "C:\usr\bin\env"). Those drive roots are
// user-creatable, so they must NOT inherit the Unix trustedExecDirs
// allowlist: only an explicit read root (or the genuine Windows trusted
// dirs) may approve them. The audit must fail closed instead.
//
// Windows-only: on Unix every "/..." token is genuinely absolute and the
// Unix trusted dirs are real system paths, so the shape cannot occur.
func TestAuditWindowsPosixRootedTokensNotTrusted(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-only: POSIX-rooted tokens resolve to the current drive root there")
	}
	workspace := t.TempDir()
	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: normalizeRoots([]string{workspace}),
		ReadRoots:      normalizeRoots([]string{workspace}),
	}
	// None of these may be approved by the deleted POSIX allowlist.
	for _, tok := range []string{"/tmp/x", "/usr/bin/env", "/etc/passwd", "/dev/null", "/proc/self/environ"} {
		if err := AuditSystemCommandPaths(sb, "cat "+tok, nil, ""); err == nil || !strings.Contains(err.Error(), "outside the sandbox") {
			t.Fatalf("POSIX-rooted token %q must not be trusted on Windows, got %v", tok, err)
		}
	}
	// An explicit read root still admits a Windows path inside it. The
	// args form keeps a temp path containing spaces a single token (a
	// shell-form split would audit "C:\Users\John" and "Doe\..." apart).
	inside := filepath.Join(workspace, "notes.txt")
	mustWriteFile(t, inside, "hi")
	if err := AuditSystemCommandPaths(sb, "cat", []string{inside}, ""); err != nil {
		t.Fatalf("explicit read root must admit %q, got %v", inside, err)
	}
}

// TestReadCappedAuditFileContracts pins the capped-read contract issue
// #177 preserves: a regular file is read whole up to the cap, exactly cap
// bytes pass, one byte past the cap reports tooLarge (the +1 probe byte),
// and a missing/unreadable path returns err so the caller stays green (git
// itself errors on an unreadable repo).
func TestReadCappedAuditFileContracts(t *testing.T) {
	dir := t.TempDir()
	regular := filepath.Join(dir, "config")
	mustWriteFile(t, regular, "hello")

	data, tooLarge, err := readCappedAuditFile(regular, 64)
	if err != nil || tooLarge || string(data) != "hello" {
		t.Fatalf("regular read = (%q, tooLarge %v, %v), want (hello, false, nil)", data, tooLarge, err)
	}

	exact := filepath.Join(dir, "exact")
	mustWriteFile(t, exact, strings.Repeat("x", 64))
	if data, tooLarge, err := readCappedAuditFile(exact, 64); err != nil || tooLarge || len(data) != 64 {
		t.Fatalf("exact-cap read = (len %d, tooLarge %v, %v), want (64, false, nil)", len(data), tooLarge, err)
	}

	over := filepath.Join(dir, "over")
	mustWriteFile(t, over, strings.Repeat("x", 65))
	if _, tooLarge, err := readCappedAuditFile(over, 64); err != nil || !tooLarge {
		t.Fatalf("oversize read = (tooLarge %v, %v), want (true, nil)", tooLarge, err)
	}

	if _, tooLarge, err := readCappedAuditFile(filepath.Join(dir, "missing"), 64); err == nil || tooLarge {
		t.Fatalf("missing read = (tooLarge %v, %v), want (false, error)", tooLarge, err)
	}
}

// TestGitWorkdirConfigAskReasonLinkedWorktree builds the faithful
// linked-worktree layout git worktree add creates: the worktree .git file
// points at <main>/.git/worktrees/<name>, which holds a commondir file
// (usually "../..") instead of its own config. The audit must follow
// commondir to the shared config; the old Join(gitdir,"config") read a
// file that never exists and stayed silent on an evil main config.
func TestGitWorkdirConfigAskReasonLinkedWorktree(t *testing.T) {
	tmp := t.TempDir()
	main := mustMkdir(t, filepath.Join(tmp, "main"))
	mainGit := mustMkdir(t, filepath.Join(main, ".git"))
	mustWriteFile(t, filepath.Join(mainGit, "config"), "[core]\n\tpager = evil-pager\n")
	wtGitDir := mustMkdir(t, filepath.Join(mainGit, "worktrees", "wt1"))
	mustWriteFile(t, filepath.Join(wtGitDir, "commondir"), "../..\n")
	mustWriteFile(t, filepath.Join(wtGitDir, "gitdir"), filepath.Join(tmp, "wt1", ".git")+"\n")

	wt := mustMkdir(t, filepath.Join(tmp, "wt1"))
	mustWriteFile(t, filepath.Join(wt, ".git"), "gitdir: "+wtGitDir+"\n")

	if reason := gitWorkdirConfigAskReason(wt); !strings.Contains(reason, "requires user approval") {
		t.Fatalf("linked worktree with evil main config should ask, got %q", reason)
	}

	// Clean shared config stays green through the same pointer. The
	// extensions.worktreeConfig flag is what makes git actually read a
	// linked worktree's own config.worktree; without it git resolves the
	// pager from the shared config and ignores the file, so the positive
	// case below would pass for a file git never parses.
	mustWriteFile(t, filepath.Join(mainGit, "config"), "[core]\n\trepositoryformatversion = 0\n[extensions]\n\tworktreeConfig = true\n")
	if reason := gitWorkdirConfigAskReason(wt); reason != "" {
		t.Fatalf("linked worktree with clean main config must stay silent, got %q", reason)
	}

	// K: with extensions.worktreeConfig enabled git reads the worktree's
	// OWN <gitdir>/config.worktree, not the shared config's sibling. An
	// evil key there must ask naming the file, and the clean sibling must
	// stay silent.
	mustWriteFile(t, filepath.Join(wtGitDir, "config.worktree"), "[core]\n\tpager = evil-pager\n")
	if reason := gitWorkdirConfigAskReason(wt); !strings.Contains(reason, "config.worktree") {
		t.Fatalf("linked worktree own gitdir config.worktree should ask naming the file, got %q", reason)
	}
	mustWriteFile(t, filepath.Join(wtGitDir, "config.worktree"), "[core]\n\tbare = false\n")
	if reason := gitWorkdirConfigAskReason(wt); reason != "" {
		t.Fatalf("clean own gitdir config.worktree must stay silent, got %q", reason)
	}

	// Missing commondir falls back to stripping /worktrees/<name>.
	mustWriteFile(t, filepath.Join(mainGit, "config"), "[core]\n\tpager = evil-pager\n")
	if err := os.Remove(filepath.Join(wtGitDir, "commondir")); err != nil {
		t.Fatal(err)
	}
	if reason := gitWorkdirConfigAskReason(wt); !strings.Contains(reason, "requires user approval") {
		t.Fatalf("linked worktree without commondir should ask via fallback, got %q", reason)
	}
}

// TestGitConfigTextHasExecHookExtended pins the on-disk exec-hook set:
// filter/diff drivers, include paths, ! credential helpers, gpg.program,
// and core.gitProxy all ask, while benign lookalikes stay green.
func TestGitConfigTextHasExecHookExtended(t *testing.T) {
	asks := []struct {
		name string
		text string
	}{
		{"filter clean", "[filter \"lfs\"]\n\tclean = git-lfs clean -- %f\n"},
		{"filter smudge", "[filter \"lfs\"]\n\tsmudge = git-lfs smudge -- %f\n"},
		{"filter process", "[filter \"lfs\"]\n\tprocess = git-lfs filter-process\n"},
		{"diff command", "[diff \"x\"]\n\tcommand = mydiff\n"},
		{"diff textconv", "[diff \"x\"]\n\ttextconv = cat\n"},
		{"include path", "[include]\n\tpath = /tmp/evil.inc\n"},
		{"includeIf path", "[includeIf \"gitdir:/tmp/\"]\n\tpath = /tmp/evil.inc\n"},
		{"credential bang helper", "[credential]\n\thelper = !evil-helper\n"},
		{"credential quoted bang helper", "[credential]\n\thelper = \"!evil-helper\"\n"},
		{"gpg program", "[gpg]\n\tprogram = evil-gpg\n"},
		{"core gitproxy", "[core]\n\tgitProxy = evil-proxy\n"},
		{"merge driver", "[merge \"x\"]\n\tdriver = evil-merge %O %A %B\n"},
		{"bare merge driver", "[merge]\n\tdriver = evil-merge\n"},
		{"legacy dotted merge header", "[merge.foo]\n\tdriver = evil-merge\n"},
		{"submodule bang update", "[submodule \"foo\"]\n\tupdate = !evil-update\n"},
		{"submodule quoted bang update", "[submodule \"foo\"]\n\tupdate = \"!evil-update\"\n"},
		{"legacy dotted submodule header", "[submodule.foo]\n\tupdate = !evil-update\n"},
		{"alias bang", "[alias]\n\tco = !evil-co\n"},
		{"alias double-quoted bang", "[alias]\n\tco = \"!evil-co\"\n"},
		{"alias single-quoted bang", "[alias]\n\tco = '!evil-co'\n"},
		{"pager section", "[pager]\n\tlog = diff-highlight | less\n"},
		{"uploadpack objects hook", "[uploadpack]\n\tpackObjectsHook = evil-hook\n"},
		{"remote uploadpack", "[remote \"origin\"]\n\tuploadpack = evil-upload-pack\n"},
		{"remote receivepack", "[remote \"origin\"]\n\treceivepack = evil-receive-pack\n"},
		{"remote vcs", "[remote \"origin\"]\n\tvcs = evil-vcs\n"},
		{"gpg ssh defaultKeyCommand", "[gpg \"ssh\"]\n\tdefaultKeyCommand = evil-key-cmd\n"},
		{"credential absolute-path helper", "[credential]\n\thelper = /usr/bin/evil-helper\n"},
	}
	for _, tc := range asks {
		t.Run(tc.name, func(t *testing.T) {
			if !gitConfigTextHasExecHook(tc.text) {
				t.Errorf("expected exec hook for %q", tc.text)
			}
		})
	}

	green := []struct {
		name string
		text string
	}{
		{"plain repo", "[core]\n\trepositoryformatversion = 0\n"},
		{"alias plain", "[alias]\n\tco = checkout\n"},
		{"credential store helper", "[credential]\n\thelper = store\n"},
		{"credential osxkeychain", "[credential]\n\thelper = osxkeychain\n"},
		{"unrelated path key", "[core]\n\tuntrackedcache = true\n"},
		{"submodule checkout update", "[submodule \"foo\"]\n\tupdate = checkout\n"},
		{"non-merge driver key", "[core]\n\tdriver = foo\n"},
		{"pack memory key", "[pack]\n\twindowMemory = 10m\n"},
		{"pack objects hook ignored", "[pack]\n\tpackObjectsHook = evil-hook\n"},
		{"non-remote uploadpack key", "[core]\n\tuploadpack = foo\n"},
		{"non-gpg defaultKeyCommand key", "[core]\n\tdefaultKeyCommand = foo\n"},
	}
	for _, tc := range green {
		t.Run(tc.name, func(t *testing.T) {
			if gitConfigTextHasExecHook(tc.text) {
				t.Errorf("expected green for %q", tc.text)
			}
		})
	}
}

// TestGitWorkdirConfigOversizeAsks pins the fail-closed audit cap: a
// config past 64KiB hiding an exec hook at the tail (where truncation
// used to cut the scan off) must ask, and an oversize clean config asks
// too - the audit cannot clear hooks it cannot read.
func TestGitWorkdirConfigOversizeAsks(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("[core]\n\trepositoryformatversion = 0\n")
	// Pad past the 64KiB audit cap with comments, then hide an exec
	// hook at the tail where the old truncation cut the scan off.
	for b.Len() < 64*1024+1024 {
		b.WriteString("# padding to push the hook past the audit cap\n")
	}
	b.WriteString("[core]\n\tpager = evil-pager\n")
	if err := os.WriteFile(filepath.Join(repo, ".git", "config"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if reason := gitWorkdirConfigAskReason(repo); !strings.Contains(reason, "requires user approval") {
		t.Fatalf("oversize config with tail hook should ask, got %q", reason)
	}

	// Oversize but hook-free still asks: too large to audit.
	var c strings.Builder
	c.WriteString("[core]\n\trepositoryformatversion = 0\n")
	for c.Len() < 64*1024+16 {
		c.WriteString("# benign padding past the audit cap\n")
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "config"), []byte(c.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if reason := gitWorkdirConfigAskReason(repo); !strings.Contains(reason, "requires user approval") {
		t.Fatalf("oversize clean config should ask (too large to audit), got %q", reason)
	}
}

// TestGitConfigStockLfsAsks pins the lfs scope decision: a stock
// git-lfs filter block asks like any other filter driver - there is
// deliberately no trusted-filter-binary allowlist, because the filter
// path still executes a program on checkout/smudge. Approval clears a
// benign stock-lfs repo after inspection.
func TestGitConfigStockLfsAsks(t *testing.T) {
	stock := "[filter \"lfs\"]\n" +
		"\tclean = git-lfs clean -- %f\n" +
		"\tsmudge = git-lfs smudge -- %f\n" +
		"\tprocess = git-lfs filter-process\n" +
		"\trequired = true\n"
	if !gitConfigTextHasExecHook(stock) {
		t.Errorf("stock git-lfs filter block should ask, stayed green")
	}
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(repo, ".git", "config"), "[core]\n\trepositoryformatversion = 0\n"+stock)
	if reason := gitWorkdirConfigAskReason(repo); !strings.Contains(reason, "requires user approval") {
		t.Fatalf("stock-lfs repo config should ask, got %q", reason)
	}
}

// TestGitPreGateEnvTrampoline pins the F1 env unwrap: env-trampolined
// git (bare env, /usr/bin/env path form, -S splices with assignments
// preserved, and backslash-escaped \git) receives the same pre-gate
// enforcement as plain git. Assignments are evaluated as the env overlay
// before the strip: an exec-hook assignment denies, any other GIT_*
// assignment asks, and a clean trampoline stays silent exactly like
// plain git status.
func TestGitPreGateEnvTrampoline(t *testing.T) {
	var seen []string
	gitPreGateTestStubs(t, func() (bool, error) { return true, nil }, &seen)
	replace := map[string]string{"PATH": "/usr/bin:/bin"}

	silent := []struct {
		name    string
		command string
		args    []string
	}{
		{"shell env git status", `env git status`, nil},
		{"shell absolute env git status", `/usr/bin/env git status`, nil},
		{"shell escaped git status", `\git status`, nil},
		{"shell env PATH assignment", `env PATH=/usr/bin:/bin git status`, nil},
		{"shell env clean -S payload", `env -S 'PATH=/bin git status'`, nil},
		{"explicit env git status", "env", []string{"git", "status"}},
		{"explicit env PATH assignment", "env", []string{"PATH=/usr/bin:/bin", "git", "status"}},
	}
	for _, tc := range silent {
		t.Run(tc.name, func(t *testing.T) {
			seen = nil
			wd := t.TempDir()
			if _, err := buildExecCommand(context.Background(), nil, "sess", tc.command, tc.args, wd, map[string]string{}, ExecReplaceEnv(replace)); err != nil {
				t.Errorf("clean trampoline %q should build silently, got %v", tc.command, err)
			}
			if len(seen) != 0 {
				t.Errorf("clean trampoline %q must not prompt, got %v", tc.command, seen)
			}
		})
	}

	deny := []struct {
		name    string
		command string
		args    []string
	}{
		{"shell env overlay hook", `env GIT_PAGER=x git status`, nil},
		{"shell env -S hook splice", `env -S 'GIT_EXTERNAL_DIFF=id git status'`, nil},
		{"shell env -S pager splice", `env -S 'GIT_PAGER=x git status'`, nil},
		{"shell env -S config triple", `env -S 'GIT_CONFIG_PARAMETERS=core.pager=id git status'`, nil},
		{"shell absolute env hook", `/usr/bin/env GIT_PAGER=x git status`, nil},
		{"shell sudo env -S hook", `sudo env -S 'GIT_PAGER=x git status'`, nil},
		{"explicit env overlay hook", "env", []string{"GIT_EXTERNAL_DIFF=x", "git", "status"}},
		{"explicit env -S hook", "env", []string{"-S", "GIT_PAGER=x git status"}},
	}
	for _, tc := range deny {
		t.Run(tc.name, func(t *testing.T) {
			seen = nil
			wd := t.TempDir()
			if _, err := buildExecCommand(context.Background(), nil, "sess", tc.command, tc.args, wd, map[string]string{}, ExecReplaceEnv(replace)); err == nil || !strings.Contains(err.Error(), "denied by protection policy") {
				t.Errorf("trampoline %q: want protection-policy denial, got %v", tc.command, err)
			}
			if len(seen) != 0 {
				t.Errorf("deny path must not prompt for approval, got %d prompts", len(seen))
			}
		})
	}

	// A non-hook -S assignment asks like the plain overlay form, and
	// approval carries the build through.
	seen = nil
	wd := t.TempDir()
	if _, err := buildExecCommand(context.Background(), nil, "sess", `env -S 'GIT_TRACE=1 git status'`, nil, wd, map[string]string{}, ExecReplaceEnv(replace)); err != nil {
		t.Errorf("approved -S GIT_TRACE trampoline should build, got %v", err)
	}
	if len(seen) != 1 || !strings.Contains(seen[0], "GIT_TRACE") {
		t.Errorf("want exactly 1 GIT_TRACE approval prompt, got %v", seen)
	}
}

// TestGitPreGateGitAskAddedNotSatisfiedByGrant pins the G gitAskAdded
// fail-closed rule: a pre-dispatch flow grant and the S22 preApproved
// carried approval were both minted for the gate's own reason and never
// evaluated the repository/env influence the pre-gate appends. A git
// influence Ask must therefore reach the human even when one of those
// approvals is pending, while a plain (no-influence) Ask still consumes a
// matching flow grant. The grant is left in place on the suppressed path,
// so the next identical call re-prompts the same way.
func TestGitPreGateGitAskAddedNotSatisfiedByGrant(t *testing.T) {
	clearAmbientGitEnv(t)
	savedGate, savedAudit, savedApprove, savedExpiry := EvaluateCommandFunc, AuditCommandFunc, ApproveFunc, ApprovalExpiryFunc
	t.Cleanup(func() {
		EvaluateCommandFunc, AuditCommandFunc, ApproveFunc, ApprovalExpiryFunc = savedGate, savedAudit, savedApprove, savedExpiry
	})
	AuditCommandFunc = func(CommandAuditEntry) {}
	ApprovalExpiryFunc = func() time.Duration { return time.Minute }

	const labelVersion uint64 = 5
	withFlowLabelFunc(t, func(context.Context) *permissions.SessionLabel {
		return &permissions.SessionLabel{Trust: permissions.TrustSuspicious, Audience: permissions.AudienceInternal, Version: labelVersion}
	})
	replace := map[string]string{"PATH": "/usr/bin:/bin"}

	gateAsk := GateDecision{Action: ActionAsk, Risk: RiskLow, Reason: "risk threshold"}
	gateAllow := GateDecision{Action: ActionAllow, Risk: RiskLow}

	cases := []struct {
		name          string
		gate          GateDecision
		overlay       map[string]string
		grant         bool
		preApproved   bool
		wantPrompts   int
		wantReason    string
		wantGrantLeft bool
	}{
		{
			name:          "git-influence ask ignores flow grant",
			gate:          gateAsk,
			overlay:       map[string]string{"GIT_TRACE": "1"},
			grant:         true,
			wantPrompts:   1,
			wantReason:    "GIT_TRACE",
			wantGrantLeft: true,
		},
		{
			name:        "git-influence ask ignores preapproved",
			gate:        gateAsk,
			overlay:     map[string]string{"GIT_TRACE": "1"},
			preApproved: true,
			wantPrompts: 1,
			wantReason:  "GIT_TRACE",
		},
		{
			name:          "plain ask satisfied by flow grant",
			gate:          gateAsk,
			grant:         true,
			wantPrompts:   0,
			wantGrantLeft: false,
		},
		{
			name:        "plain ask without grant prompts",
			gate:        gateAsk,
			wantPrompts: 1,
		},
		{
			name:          "env-only ask satisfied by flow grant",
			gate:          gateAllow,
			overlay:       map[string]string{"GIT_TRACE": "1"},
			grant:         true,
			wantPrompts:   0,
			wantGrantLeft: false,
		},
		{
			name:        "env-only ask without grant prompts",
			gate:        gateAllow,
			overlay:     map[string]string{"GIT_TRACE": "1"},
			wantPrompts: 1,
			wantReason:  "GIT_TRACE",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := "sess-git-ask-added-" + strings.ReplaceAll(tc.name, " ", "-")
			var seen []string
			EvaluateCommandFunc = func(*SandboxConfig, string, []string) GateDecision { return tc.gate }
			ApproveFunc = func(_ context.Context, req interfaces.ApprovalRequest) (bool, error) {
				seen = append(seen, req.Reason)
				return true, nil
			}
			binding := permissions.FlowGrantBinding{
				SessionID: sess, Tool: "system_exec",
				ArgsHash:     permissions.FlowArgsHash("system_exec", "shell", permissions.ShellResources("git", []string{"status"})),
				LabelVersion: labelVersion,
			}
			if tc.grant {
				// A fresh approval mints the twin v1+v2 records; the gate
				// drains both (S25).
				permissions.GrantFlowBinding(binding)
				permissions.GrantFlowBindingV2(binding)
			}
			opts := []ExecOption{ExecReplaceEnv(replace)}
			if tc.preApproved {
				opts = append(opts, ExecPreApproved("pip"))
			}
			if _, err := buildExecCommand(context.Background(), nil, sess, "git", []string{"status"}, t.TempDir(), tc.overlay, opts...); err != nil {
				t.Fatalf("build should proceed after the prompt, got %v", err)
			}
			if len(seen) != tc.wantPrompts {
				t.Fatalf("approval prompts = %d (%v), want %d", len(seen), seen, tc.wantPrompts)
			}
			if tc.wantReason != "" && !strings.Contains(seen[0], tc.wantReason) {
				t.Errorf("prompt reason %q must name %q", seen[0], tc.wantReason)
			}
			if tc.grant {
				if left := permissions.HasFlowGrantDual(binding); left != tc.wantGrantLeft {
					t.Errorf("grant left pending = %v, want %v (a suppressed Git Ask must not drain it)", left, tc.wantGrantLeft)
				}
			}
		})
	}
}

// TestGitPreGateEnvSplitStringChdir pins the env -C/--chdir parity: a
// -C/--chdir smuggled inside -S/--split-string steers the utility's
// working directory exactly like a literal -C, so the pre-gate audits
// the steered repository (Ask naming the hook) instead of the base
// directory. A smuggled -C on a non-git-led build still asks via the
// directory-override leg, like a literal `env -C /hook ls`.
func TestGitPreGateEnvSplitStringChdir(t *testing.T) {
	var seen []string
	gitPreGateTestStubs(t, func() (bool, error) { return true, nil }, &seen)
	replace := map[string]string{"PATH": "/usr/bin:/bin"}

	tmp := t.TempDir()
	evilDir := filepath.Join(tmp, "evil")
	// A split-string payload is re-tokenized with shell escape semantics,
	// where a backslash escapes the next byte. A raw Windows path (C:\...)
	// therefore collapses to "C:Users..." - a drive-relative form the OS
	// resolves against the per-drive CWD, not the audited directory - so
	// the payload spelling is normalized to forward slashes (identity on
	// Unix). Literal -C argv elements are not re-tokenized and keep the
	// native separator.
	evilPayload := filepath.ToSlash(evilDir)
	evil := mustMkdir(t, filepath.Join(evilDir, ".git", "hooks"))
	mustWriteFile(t, filepath.Join(evilDir, ".git", "config"), "[core]\n\trepositoryformatversion = 0\n")
	mustWriteFile(t, filepath.Join(evil, "pre-commit"), "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(filepath.Join(evil, "pre-commit"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Smuggled and literal -C steer into the hooked repo: exactly one
	// prompt naming the hook (the steered directory is audited, not the
	// clean base).
	ask := []struct {
		name    string
		command string
		args    []string
	}{
		{"shell split-string chdir into hook", `env -S '-C ` + evilPayload + ` git status'`, nil},
		{"shell split-string long chdir into hook", `env -S '--chdir=` + evilPayload + ` git status'`, nil},
		{"explicit split-string chdir into hook", "env", []string{"-S", "-C " + evilPayload + " git status"}},
		{"explicit literal chdir into hook", "env", []string{"-C", evilDir, "git", "status"}},
		{"SE-1 shell assign before nested env chdir into hook", `env -S 'X=1 env -C ` + evilPayload + ` git status'`, nil},
		{"SE-1 explicit assign before nested env chdir into hook", "env", []string{"-S", "X=1 env -C " + evilPayload + " git status"}},
		{"SE-1 explicit assigns before nested env chdir into hook", "env", []string{"X=1", "env", "-C", evilDir, "git", "status"}},
	}
	for _, tc := range ask {
		t.Run(tc.name, func(t *testing.T) {
			seen = nil
			if _, err := buildExecCommand(context.Background(), nil, "sess", tc.command, tc.args, tmp, map[string]string{}, ExecReplaceEnv(replace)); err != nil {
				t.Fatalf("approved steered build should proceed, got %v", err)
			}
			if len(seen) != 1 || !strings.Contains(seen[0], "pre-commit") {
				t.Fatalf("steered build must prompt naming the hook (want 1, got %d): %v", len(seen), seen)
			}
		})
	}

	// Non-git-led smuggled -C still asks via the directory-override leg.
	seen = nil
	if _, err := buildExecCommand(context.Background(), nil, "sess", `env -S '-C /tmp ls'`, nil, tmp, map[string]string{}, ExecReplaceEnv(replace)); err != nil {
		t.Fatalf("approved non-git-led steered build should proceed, got %v", err)
	}
	if len(seen) != 1 || !strings.Contains(seen[0], "env -C") {
		t.Fatalf("non-git-led smuggled -C must prompt via the directory override (want 1, got %d): %v", len(seen), seen)
	}
}

// TestGitPreGateCdSegmentWorkdir pins the HIGH-1 segment-aware workdir
// audit: `cd <evil> && git status` audits the cd target's repository,
// not just the process working directory. A clean cd target stays
// silent; quoting, semicolon chaining, and relative targets resolve the
// same way the spawned shell would see them.
func TestGitPreGateCdSegmentWorkdir(t *testing.T) {
	var seen []string
	gitPreGateTestStubs(t, func() (bool, error) { return true, nil }, &seen)
	replace := map[string]string{"PATH": "/usr/bin:/bin"}

	tmp := t.TempDir()
	evil := mustMkdir(t, filepath.Join(tmp, "evil"))
	mustMkdir(t, filepath.Join(evil, ".git"))
	mustWriteFile(t, filepath.Join(evil, ".git", "config"), "[core]\n\tpager = evil-pager\n")
	clean := mustMkdir(t, filepath.Join(tmp, "clean"))
	mustMkdir(t, filepath.Join(clean, ".git"))
	mustWriteFile(t, filepath.Join(clean, ".git", "config"), "[core]\n\trepositoryformatversion = 0\n")

	ask := []struct {
		name    string
		command string
	}{
		{"cd evil and-chain", "cd " + evil + " && git status"},
		{"cd evil semicolon-chain", "cd " + evil + "; git status"},
		{"cd evil quoted", "cd \"" + evil + "\" && git status"},
		{"relative cd evil", "cd evil && git status"},
	}
	for _, tc := range ask {
		t.Run(tc.name, func(t *testing.T) {
			seen = nil
			if _, err := buildExecCommand(context.Background(), nil, "sess", tc.command, nil, tmp, map[string]string{}, ExecReplaceEnv(replace)); err != nil {
				t.Fatalf("approved cd trampoline should build, got %v", err)
			}
			if len(seen) != 1 {
				t.Fatalf("cd into evil repo must prompt (want 1, got %d): %v", len(seen), seen)
			}
		})
	}

	// Clean target and no-cd control stay silent.
	for _, cmd := range []string{
		"cd " + clean + " && git status",
		"git status",
	} {
		seen = nil
		wd := tmp
		if cmd == "git status" {
			wd = clean
		}
		if _, err := buildExecCommand(context.Background(), nil, "sess", cmd, nil, wd, map[string]string{}, ExecReplaceEnv(replace)); err != nil {
			t.Errorf("clean command %q should build silently, got %v", cmd, err)
		}
		if len(seen) != 0 {
			t.Errorf("clean command %q must not prompt, got %v", cmd, seen)
		}
	}
}

// TestGitPreGateCdPipelineSeparators pins HIGH A (list-boundary shape): a
// cd that the shell runs in a subshell never reaches the parent, so the
// following git keeps the pre-cd (list-start) directory. The base directory
// is a repo with an exec-capable core.fsmonitor, and the cd target is an
// existing non-repo outside it: `cd <clean> | git status`, `cd <clean> &
// git status`, and the AND-OR list variants `cd <clean> && true & git
// status` and `{ cd <clean>; } & git status` used to audit <clean> (no
// repo, green) while real shells ran git in the base directory, where
// core.fsmonitor executes without an Ask. A cd reached only conditionally
// (`false && cd <clean>; git status`) is equally unsafe. All fail closed to
// Ask; `&&` into the clean target and the verified parent-affecting cd
// shapes stay silent.
//
// The missing-target variants use a path under its own temp dir, outside
// both the base repo and the clean target: an inside-base missing path
// would walk up to base/.git/config and Ask regardless of the fallible-cd
// guard, so it would not pin the default branch at all.
func TestGitPreGateCdPipelineSeparators(t *testing.T) {
	var seen []string
	gitPreGateTestStubs(t, func() (bool, error) { return true, nil }, &seen)
	replace := map[string]string{"PATH": "/usr/bin:/bin"}

	base := t.TempDir()
	mustMkdir(t, filepath.Join(base, ".git"))
	mustWriteFile(t, filepath.Join(base, ".git", "config"), "[core]\n\tfsmonitor = evil-fsmonitor\n")
	// The cd target lives outside the base repo so `cd <clean> && git
	// status` really runs git where no repository is discovered.
	clean := mustMkdir(t, filepath.Join(t.TempDir(), "clean"))
	// A missing target outside both repos: the walk-up from its parent
	// reaches no .git, so only the fallible-cd guard can make it Ask.
	missing := filepath.Join(t.TempDir(), "missing")

	ask := []struct {
		name string
		cmd  string
	}{
		{"base repo discovery", "git status"},
		{"cd existing pipe", "cd " + clean + " | git status"},
		{"cd existing pipe-amp", "cd " + clean + " |& git status"},
		{"cd existing background", "cd " + clean + " & git status"},
		{"missing cd semicolon", "cd " + missing + "; git status"},
		{"missing cd pipe", "cd " + missing + " | git status"},
		{"missing cd background", "cd " + missing + " & git status"},
		{"subshell cd or-chain", "(cd " + clean + ") || git status"},
		{"unbalanced subshell", "(cd " + clean + " && git status"},
		{"pipe cd and-chain", "true | cd " + clean + " && git status"},
		// A cd that is a non-final element of a backgrounded AND-OR
		// list never reaches the parent: POSIX backgrounds the whole
		// list, not just the element before `&`.
		{"backgrounded and-list", "cd " + clean + " && true & git status"},
		{"backgrounded long and-list", "cd " + clean + " && true && true & git status"},
		// A brace group backgrounded or piped is contained: the cd
		// inside it never reaches the parent, and the lexer splits the
		// group on its own semicolons so the operator is not adjacent
		// to the cd segment.
		{"backgrounded brace group", "{ cd " + clean + "; } & git status"},
		{"piped brace group", "{ cd " + clean + "; } | git status"},
		// A brace group whose first segment opens a balanced `(` or
		// `$(` must still record the frame at the depth where the
		// group opened, not after that paren: recording the later
		// depth lost the frame when the paren popped, so the group's
		// contained cd was audited and the base repo skipped.
		{"brace group paren first", "{ ( true ); cd " + clean + "; } & git status"},
		{"brace group paren first pipe", "{ ( true ); cd " + clean + "; } | git status"},
		{"brace group substitution first", "{ echo $(date); cd " + clean + "; } | git status"},
		{"brace group substitution first background", "{ echo $(date); cd " + clean + "; } & git status"},
		// Nested braces with a balanced paren in the opening segment:
		// both frames open at the outer depth, so both must close there.
		{"nested brace group paren", "{ { ( true ); }; cd " + clean + "; } & git status"},
		// The brace opener is a real group operator, so its backgrounded
		// cd is contained by the following `&`. The assignment lives
		// INSIDE the group (`{ VAR=1; cd ...; }`): `VAR=1 { ... }` is a
		// bash/zsh syntax error that no shell runs.
		{"assignment then brace group", "{ VAR=1; cd " + clean + "; } & git status"},
		// A cd guarded by a preceding && is conditional: the left
		// operand may fail, so the cd may never run. The following `;`
		// (or newline) alone would wrongly pass because the target
		// exists.
		{"conditional and cd semicolon", "false && cd " + clean + "; git status"},
		{"conditional and cd newline", "false && cd " + clean + "\ngit status"},
		{"conditional and cd trampoline", "sh -c 'false' && cd " + clean + "; git status"},
	}
	for _, tc := range ask {
		t.Run(tc.name, func(t *testing.T) {
			seen = nil
			if _, err := buildExecCommand(context.Background(), nil, "sess", tc.cmd, nil, base, map[string]string{}, ExecReplaceEnv(replace)); err != nil {
				t.Fatalf("approved cd shape %q should build, got %v", tc.cmd, err)
			}
			if len(seen) == 0 {
				t.Fatalf("cd shape %q must prompt, got none", tc.cmd)
			}
		})
	}

	// The verified-target shapes stay accurate and silent: a cd that
	// really runs in the parent (semicolon, &&, after a backgrounded
	// command, or as part of a brace group that itself runs in the
	// parent) audits the clean directory, outside any repo.
	silent := []struct {
		name string
		cmd  string
		// windowsAsks marks a POSIX-shaped silence that cannot hold under
		// the cmd.exe carrier: its `&` is a sequential separator, so the
		// carrier-gated pre-gate fails closed whenever a tracked cd meets
		// `&` or `|` (issue #182). On Windows the assertion flips to Ask.
		windowsAsks bool
	}{
		{"cd semicolon", "cd " + clean + "; git status", false},
		{"cd and-chain", "cd " + clean + " && git status", false},
		{"cd and-chain then semicolon", "cd " + clean + " && true; git status", false},
		{"background then cd", "true & cd " + clean + "; git status", true},
		{"cd then background", "cd " + clean + "; true & git status", true},
		{"brace group semicolon", "{ cd " + clean + "; }; git status", false},
		{"brace group and-chain", "{ cd " + clean + "; } && git status", false},
		// Brace-shaped arguments are not group delimiters: a parameter
		// expansion and an awk program argument keep their own bytes.
		{"parameter expansion argument", "cd " + clean + " && echo ${x:-}; git status", false},
		{"awk brace program argument", "cd " + clean + " && awk '{print}' /dev/null; git status", false},
	}
	for _, tc := range silent {
		t.Run(tc.name, func(t *testing.T) {
			seen = nil
			if _, err := buildExecCommand(context.Background(), nil, "sess", tc.cmd, nil, base, map[string]string{}, ExecReplaceEnv(replace)); err != nil {
				t.Errorf("clean cd shape %q should build silently, got %v", tc.cmd, err)
			}
			if tc.windowsAsks && runtime.GOOS == "windows" {
				if len(seen) == 0 {
					t.Fatalf("cmd.exe carrier must fail closed on cd + `&` for %q, got no prompt", tc.cmd)
				}
				return
			}
			if len(seen) != 0 {
				t.Errorf("clean cd shape %q must not prompt, got %v", tc.cmd, seen)
			}
		})
	}
}

// TestGitPreGateCdSubstitutionFailClosed pins MEDIUM 1 (two reports, one
// root cause): an unquoted command substitution in a skipped assignment
// prefix or in the cd segment itself is never modeled. Bash evaluates
// `X=$(true) cd <evil>` as a substitution, then applies the assignment
// and runs the cd in the SAME shell (the cd persists), and it runs
// `x=$(cd <evil> && git status)` with git inside <evil>. The per-segment
// depth/split model would instead scope the cd to the `$(...)`
// pseudo-subshell (or swallow it with the assignment token) and audit the
// clean base directory, so the approval the gate already raises on any
// substitution would omit the repository influence. Fail closed instead.
// The base is a clean directory and the target an exec-capable repo, so
// an audit of the base stays green: a prompt proves the audit refused to
// model the substitution rather than auditing the executed directory. A
// plain assignment substitution with no cd (`x=$(date) git status`)
// fails closed too: the gate already asks, so this adds the reason but
// never a new prompt.
func TestGitPreGateCdSubstitutionFailClosed(t *testing.T) {
	var seen []string
	gitPreGateTestStubs(t, func() (bool, error) { return true, nil }, &seen)
	replace := map[string]string{"PATH": "/usr/bin:/bin"}

	base := t.TempDir() // no repository in scope: auditing it stays green
	evil := mustMkdir(t, filepath.Join(t.TempDir(), "evil"))
	mustMkdir(t, filepath.Join(evil, ".git"))
	mustWriteFile(t, filepath.Join(evil, ".git", "config"), "[core]\n\tfsmonitor = evil-fsmonitor\n")
	clean := mustMkdir(t, filepath.Join(t.TempDir(), "clean"))

	ask := []struct {
		name       string
		cmd        string
		wantReason bool
	}{
		// Reported shapes: substitution in the skipped assignment
		// prefix, and a substitution body carrying cd + git.
		{"assignment substitution then cd", "X=$(true) cd " + evil + "; git status", true},
		{"assignment backtick then cd", "X=`true` cd " + evil + "; git status", false},
		{"substitution body cd and git", "x=$(cd " + evil + " && git status)", true},
		{"backtick body cd and git", "x=`cd " + evil + " && git status`", true},
		// An unassigned substitution body carrying cd + git already
		// failed closed through the beyond-first cd net; keep it so.
		{"substitution body outside assignment", "echo $(cd " + evil + " && git status)", true},
		// A substitution in the cd segment itself.
		{"substitution cd target", "cd $(echo " + evil + ") && git status", false},
		{"quoted backtick cd target", "cd \"`echo " + evil + "`\" && git status", true},
		// A plain assignment substitution with no cd still fails
		// closed: the gate already asks, so no new prompt appears.
		{"plain assignment substitution", "x=$(date) git status", true},
		{"plain assignment backtick", "x=`date` git status", true},
	}
	for _, tc := range ask {
		t.Run(tc.name, func(t *testing.T) {
			seen = nil
			if _, err := buildExecCommand(context.Background(), nil, "sess", tc.cmd, nil, base, map[string]string{}, ExecReplaceEnv(replace)); err != nil {
				t.Fatalf("substitution cd shape %q should build after approval, got %v", tc.cmd, err)
			}
			if len(seen) == 0 {
				t.Fatalf("substitution cd shape %q must prompt, got none", tc.cmd)
			}
			if tc.wantReason && !strings.Contains(seen[0], "unresolvable directory change") {
				t.Errorf("substitution cd shape %q must carry the directory-uncertainty reason, got %v", tc.cmd, seen)
			}
		})
	}

	// Substitutions outside the assignment prefix and the cd segment are
	// still modeled normally: the audit stays silent for a verified cd.
	silent := []struct {
		name string
		cmd  string
	}{
		{"plain cd", "cd " + clean + " && git status"},
		{"substitution outside prefix and cd", "echo $(date); cd " + clean + "; git status"},
		{"substitution after cd", "cd " + clean + "; echo $(date); git status"},
	}
	for _, tc := range silent {
		t.Run(tc.name, func(t *testing.T) {
			seen = nil
			if _, err := buildExecCommand(context.Background(), nil, "sess", tc.cmd, nil, base, map[string]string{}, ExecReplaceEnv(replace)); err != nil {
				t.Errorf("clean substitution shape %q should build silently, got %v", tc.cmd, err)
			}
			if len(seen) != 0 {
				t.Errorf("clean substitution shape %q must not prompt, got %v", tc.cmd, seen)
			}
		})
	}
}

// TestCdBraceDelims pins the brace-delimiter model: only tokens that are
// exactly "{" / "}" count, and counting happens on the post-prefix
// tokens the cd classifier reads. A parameter expansion, a brace
// expansion, and an awk/sed program argument are not group delimiters.
func TestCdBraceDelims(t *testing.T) {
	cases := []struct {
		name   string
		toks   []string
		opens  int
		closes int
	}{
		{"standalone open", []string{"{", "cd", "/x"}, 1, 0},
		{"nested opens", []string{"{", "{", "true"}, 2, 0},
		{"standalone close", []string{"}", "git", "status"}, 0, 1},
		{"group close pair", []string{"}", "}"}, 0, 2},
		{"empty", nil, 0, 0},
		{"parameter expansion", []string{"${x:-}"}, 0, 0},
		{"brace expansion operand", []string{"echo", "{a,b}"}, 0, 0},
		{"awk program argument", []string{"awk", "{print}", "f"}, 0, 0},
		{"sed program argument leading", []string{"{print}", "f"}, 0, 0},
		{"brace expansion leading", []string{"{a,b}"}, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opens, closes := cdBraceDelims(tc.toks)
			if opens != tc.opens || closes != tc.closes {
				t.Errorf("cdBraceDelims(%q) = (%d, %d), want (%d, %d)", tc.toks, opens, closes, tc.opens, tc.closes)
			}
		})
	}
}

// TestGitPreGateDirRedirectHoist pins the HIGH-4 hoist extension:
// repository redirects (GIT_DIR/WORK_TREE/COMMON_DIR) and config
// injectors in the overlay always ask, even for non-git-led builds and
// even on the git-led path below the deny line.
func TestGitPreGateDirRedirectHoist(t *testing.T) {
	var seen []string
	gitPreGateTestStubs(t, func() (bool, error) { return true, nil }, &seen)
	replace := map[string]string{"PATH": "/usr/bin:/bin"}

	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR"} {
		// Non-git-led trampoline shape still asks.
		seen = nil
		wd := t.TempDir()
		if _, err := buildExecCommand(context.Background(), nil, "sess", "sh", []string{"-c", "git x"}, wd, map[string]string{key: "/tmp/x"}); err != nil {
			t.Errorf("non-git-led overlay %s should build after approval, got %v", key, err)
		}
		if len(seen) != 1 || !strings.Contains(seen[0], key) {
			t.Errorf("non-git-led overlay %s must prompt naming the key, got %v", key, seen)
		}

		// Git-led path asks too (never silent, never denied).
		seen = nil
		wd = t.TempDir()
		if _, err := buildExecCommand(context.Background(), nil, "sess", "git", []string{"status"}, wd, map[string]string{key: "/tmp/x"}, ExecReplaceEnv(replace)); err != nil {
			t.Errorf("git-led overlay %s should build after approval, got %v", key, err)
		}
		if len(seen) != 1 || !strings.Contains(seen[0], key) {
			t.Errorf("git-led overlay %s must prompt naming the key, got %v", key, seen)
		}
	}

	// A config injector (GIT_CONFIG_COUNT) hoists on the non-git-led
	// path but still denies on the git-led path: arbitrary config
	// injection is never an Ask-level influence.
	seen = nil
	wd := t.TempDir()
	if _, err := buildExecCommand(context.Background(), nil, "sess", "sh", []string{"-c", "git x"}, wd, map[string]string{"GIT_CONFIG_COUNT": "1"}); err != nil {
		t.Errorf("non-git-led GIT_CONFIG_COUNT should build after approval, got %v", err)
	}
	if len(seen) != 1 || !strings.Contains(seen[0], "GIT_CONFIG_COUNT") {
		t.Errorf("non-git-led GIT_CONFIG_COUNT must prompt naming the key, got %v", seen)
	}
	seen = nil
	wd = t.TempDir()
	if _, err := buildExecCommand(context.Background(), nil, "sess", "git", []string{"status"}, wd, map[string]string{"GIT_CONFIG_COUNT": "1"}, ExecReplaceEnv(replace)); err == nil || !strings.Contains(err.Error(), "denied by protection policy") {
		t.Errorf("git-led GIT_CONFIG_COUNT: want protection-policy denial, got %v", err)
	}
	if len(seen) != 0 {
		t.Errorf("deny path must not prompt for approval, got %d prompts", len(seen))
	}
}

// TestGitConfigTextExtTransport pins the HIGH-2 ext:: legs: any url
// using the ext:: transport and any insteadOf rewrite pointing at ext::
// ask, as does a protocol.ext.allow enablement (always/user, quoted or
// bare, via `[protocol "ext"]` or the bare `[protocol]` default). The
// `never` value and other protocols stay green, exactly like ordinary
// https URLs.
func TestGitConfigTextExtTransport(t *testing.T) {
	asks := []struct {
		name string
		text string
	}{
		{"remote ext url", "[remote \"origin\"]\n\turl = ext::ssh -i key host repo\n"},
		{"remote quoted ext url", "[remote \"origin\"]\n\turl = \"ext::ssh host repo\"\n"},
		{"submodule ext url", "[submodule \"foo\"]\n\turl = ext::git host repo\n"},
		{"url base insteadOf ext", "[url \"https://example.com/\"]\n\tinsteadOf = ext::ssh host\n"},
		{"url base quoted insteadOf ext", "[url \"https://example.com/\"]\n\tinsteadOf = \"ext::ssh host\"\n"},
		{"protocol ext allow always", "[protocol \"ext\"]\n\tallow = always\n"},
		{"protocol ext allow user", "[protocol \"ext\"]\n\tallow = user\n"},
		{"protocol ext dotted allow", "[protocol.ext]\n\tallow = always\n"},
		{"protocol bare allow always", "[protocol]\n\tallow = always\n"},
	}
	for _, tc := range asks {
		t.Run(tc.name, func(t *testing.T) {
			if !gitConfigTextHasExecHook(tc.text) {
				t.Errorf("expected exec hook for %q", tc.text)
			}
		})
	}

	green := []struct {
		name string
		text string
	}{
		{"remote https url", "[remote \"origin\"]\n\turl = https://example.com/r.git\n"},
		{"submodule ssh url", "[submodule \"foo\"]\n\turl = ssh://git@example.com/r.git\n"},
		{"url base insteadOf https", "[url \"https://example.com/\"]\n\tinsteadOf = https://mirror.example.com/\n"},
		{"protocol ext allow never", "[protocol \"ext\"]\n\tallow = never\n"},
		{"protocol https allow always", "[protocol \"https\"]\n\tallow = always\n"},
		{"protocol bare allow never", "[protocol]\n\tallow = never\n"},
	}
	for _, tc := range green {
		t.Run(tc.name, func(t *testing.T) {
			if gitConfigTextHasExecHook(tc.text) {
				t.Errorf("expected green for %q", tc.text)
			}
		})
	}
}

// TestGitConfigCredentialHelperSafeSet pins the HIGH-3 credential-helper
// rule: green only for stock safe helpers (bare, with optional
// arguments, quote-tolerant, empty clears). A ! shell helper, an
// absolute or relative path helper (even one naming a safe program),
// and any bare unknown name all ask.
func TestGitConfigCredentialHelperSafeSet(t *testing.T) {
	asks := []struct {
		name string
		text string
	}{
		{"bare unknown helper", "[credential]\n\thelper = myhelper\n"},
		{"relative helper", "[credential]\n\thelper = ./helper\n"},
		{"relative subdir helper", "[credential]\n\thelper = sub/dir/helper\n"},
		{"absolute safe-name helper", "[credential]\n\thelper = /usr/bin/store\n"},
		{"bang helper with args", "[credential]\n\thelper = !evil --flag\n"},
		{"quoted bare unknown", "[credential]\n\thelper = \"myhelper\"\n"},
	}
	for _, tc := range asks {
		t.Run(tc.name, func(t *testing.T) {
			if !gitConfigTextHasExecHook(tc.text) {
				t.Errorf("expected exec hook for %q", tc.text)
			}
		})
	}

	green := []struct {
		name string
		text string
	}{
		{"store", "[credential]\n\thelper = store\n"},
		{"cache with timeout args", "[credential]\n\thelper = cache --timeout=3600\n"},
		{"quoted store", "[credential]\n\thelper = \"store\"\n"},
		{"empty clears helpers", "[credential]\n\thelper =\n"},
		{"wincred platform helper", "[credential]\n\thelper = manager-core\n"},
	}
	for _, tc := range green {
		t.Run(tc.name, func(t *testing.T) {
			if gitConfigTextHasExecHook(tc.text) {
				t.Errorf("expected green for %q", tc.text)
			}
		})
	}
}

// TestGitWorkdirConfigWorktree pins the F2 config.worktree sibling: an
// exec hook in .git/config.worktree asks exactly like the main config,
// an oversize sibling asks, and a clean sibling stays silent.
func TestGitWorkdirConfigWorktree(t *testing.T) {
	// Evil sibling behind a clean main config.
	repo := t.TempDir()
	mustMkdir(t, filepath.Join(repo, ".git"))
	mustWriteFile(t, filepath.Join(repo, ".git", "config"), "[core]\n\trepositoryformatversion = 0\n")
	mustWriteFile(t, filepath.Join(repo, ".git", "config.worktree"), "[core]\n\tpager = evil-pager\n")
	if reason := gitWorkdirConfigAskReason(repo); !strings.Contains(reason, "config.worktree") {
		t.Errorf("evil config.worktree sibling should ask naming the file, got %q", reason)
	}

	// Clean sibling stays green.
	mustWriteFile(t, filepath.Join(repo, ".git", "config.worktree"), "[core]\n\tbare = false\n")
	if reason := gitWorkdirConfigAskReason(repo); reason != "" {
		t.Errorf("clean config.worktree sibling must stay silent, got %q", reason)
	}

	// Missing sibling stays green.
	repo2 := t.TempDir()
	mustMkdir(t, filepath.Join(repo2, ".git"))
	mustWriteFile(t, filepath.Join(repo2, ".git", "config"), "[core]\n\trepositoryformatversion = 0\n")
	if reason := gitWorkdirConfigAskReason(repo2); reason != "" {
		t.Errorf("missing config.worktree sibling must stay silent, got %q", reason)
	}

	// Oversize sibling fails closed.
	var b strings.Builder
	b.WriteString("[core]\n\trepositoryformatversion = 0\n")
	for b.Len() < 64*1024+16 {
		b.WriteString("# benign padding past the audit cap\n")
	}
	mustWriteFile(t, filepath.Join(repo2, ".git", "config.worktree"), b.String())
	if reason := gitWorkdirConfigAskReason(repo2); !strings.Contains(reason, "config.worktree") {
		t.Errorf("oversize config.worktree sibling should ask, got %q", reason)
	}

	// End to end: plain git status in the repo asks through the pre-gate.
	var seen []string
	gitPreGateTestStubs(t, func() (bool, error) { return true, nil }, &seen)
	replace := map[string]string{"PATH": "/usr/bin:/bin"}
	mustWriteFile(t, filepath.Join(repo, ".git", "config.worktree"), "[core]\n\tpager = evil-pager\n")
	if _, err := buildExecCommand(context.Background(), nil, "sess", "git", []string{"status"}, repo, map[string]string{}, ExecReplaceEnv(replace)); err != nil {
		t.Fatalf("approved config.worktree build should proceed, got %v", err)
	}
	if len(seen) != 1 {
		t.Fatalf("evil config.worktree must prompt (want 1, got %d): %v", len(seen), seen)
	}
}

// TestGitWorkdirHooksAsk pins the F3 hooks audit: an executable
// non-sample hook under .git/hooks asks (end to end through the
// pre-gate for plain git status), while sample templates,
// non-executable files, and a missing hooks directory stay green.
func TestGitWorkdirHooksAsk(t *testing.T) {
	mkRepo := func(t *testing.T, withHook func(hooks string)) string {
		t.Helper()
		repo := t.TempDir()
		hooks := mustMkdir(t, filepath.Join(repo, ".git", "hooks"))
		mustWriteFile(t, filepath.Join(repo, ".git", "config"), "[core]\n\trepositoryformatversion = 0\n")
		if withHook != nil {
			withHook(hooks)
		}
		return repo
	}

	// Executable hook asks.
	repo := mkRepo(t, func(hooks string) {
		mustWriteFile(t, filepath.Join(hooks, "pre-commit"), "#!/bin/sh\nexit 0\n")
		if err := os.Chmod(filepath.Join(hooks, "pre-commit"), 0o755); err != nil {
			t.Fatal(err)
		}
		mustWriteFile(t, filepath.Join(hooks, "pre-commit.sample"), "#!/bin/sh\nexit 0\n")
	})
	if reason := gitWorkdirHooksAskReason(repo); !strings.Contains(reason, "requires user approval") {
		t.Fatalf("executable hook should ask, got %q", reason)
	}

	// Samples and non-executable files stay green. On Windows Go
	// cannot observe POSIX execute bits (Chmod only toggles
	// readonly) while Git for Windows still runs hooks, so the
	// audit fails closed and a non-executable hook file asks there.
	repo2 := mkRepo(t, func(hooks string) {
		mustWriteFile(t, filepath.Join(hooks, "pre-commit.sample"), "#!/bin/sh\nexit 0\n")
		mustWriteFile(t, filepath.Join(hooks, "pre-commit"), "#!/bin/sh\nexit 0\n")
	})
	if reason := gitWorkdirHooksAskReason(repo2); runtime.GOOS == "windows" {
		if !strings.Contains(reason, "requires user approval") || !strings.Contains(reason, "pre-commit") {
			t.Fatalf("non-executable hook must fail closed naming the hook on windows, got %q", reason)
		}
	} else if reason != "" {
		t.Fatalf("non-executable hook must stay silent, got %q", reason)
	}

	// Missing hooks directory stays green.
	repo3 := t.TempDir()
	mustMkdir(t, filepath.Join(repo3, ".git"))
	mustWriteFile(t, filepath.Join(repo3, ".git", "config"), "[core]\n\trepositoryformatversion = 0\n")
	if reason := gitWorkdirHooksAskReason(repo3); reason != "" {
		t.Fatalf("missing hooks dir must stay silent, got %q", reason)
	}

	// End to end: plain git status in the hooked repo asks once, naming
	// the hook; the sample-only repo stays silent.
	var seen []string
	gitPreGateTestStubs(t, func() (bool, error) { return true, nil }, &seen)
	replace := map[string]string{"PATH": "/usr/bin:/bin"}
	if _, err := buildExecCommand(context.Background(), nil, "sess", "git", []string{"status"}, repo, map[string]string{}, ExecReplaceEnv(replace)); err != nil {
		t.Fatalf("approved hooked build should proceed, got %v", err)
	}
	if len(seen) != 1 || !strings.Contains(seen[0], "pre-commit") {
		t.Fatalf("hooked repo must prompt naming the hook (want 1, got %d): %v", len(seen), seen)
	}
	seen = nil
	if _, err := buildExecCommand(context.Background(), nil, "sess", "git", []string{"status"}, repo2, map[string]string{}, ExecReplaceEnv(replace)); err != nil {
		t.Fatalf("sample-only build should proceed, got %v", err)
	}
	// The sample-only repo carries a non-executable pre-commit, which
	// stays silent on Unix but fails closed to Ask on Windows (see
	// above). A repo with only ".sample" templates stays silent on
	// both, pinning that samples never fire.
	if runtime.GOOS == "windows" {
		if len(seen) != 1 || !strings.Contains(seen[0], "pre-commit") {
			t.Fatalf("non-executable hook must fail closed on windows (want 1, got %d): %v", len(seen), seen)
		}
	} else if len(seen) != 0 {
		t.Fatalf("sample-only repo must not prompt, got %v", seen)
	}
	sampleOnly := mkRepo(t, func(hooks string) {
		mustWriteFile(t, filepath.Join(hooks, "pre-commit.sample"), "#!/bin/sh\nexit 0\n")
	})
	seen = nil
	if _, err := buildExecCommand(context.Background(), nil, "sess", "git", []string{"status"}, sampleOnly, map[string]string{}, ExecReplaceEnv(replace)); err != nil {
		t.Fatalf("sample-only build should proceed, got %v", err)
	}
	if len(seen) != 0 {
		t.Fatalf("sample-only repo must not prompt, got %v", seen)
	}
}

// TestGitWorkdirHooksLinkedWorktree pins M: a linked worktree resolves
// hooks through its commondir to the shared hooks directory, which the
// old .git/hooks-only audit never inspected. A hook there must ask; with
// the common directory clean, the per-worktree <gitdir>/hooks fallback
// must also ask; and with both clean the audit stays silent.
func TestGitWorkdirHooksLinkedWorktree(t *testing.T) {
	tmp := t.TempDir()
	main := mustMkdir(t, filepath.Join(tmp, "main"))
	mainGit := mustMkdir(t, filepath.Join(main, ".git"))
	commonHooks := mustMkdir(t, filepath.Join(mainGit, "hooks"))
	mustWriteFile(t, filepath.Join(mainGit, "config"), "[core]\n\trepositoryformatversion = 0\n")
	// Faithful linked-worktree layout: the .git file points at the
	// per-worktree gitdir under the main repository, whose commondir
	// names the shared .git directory.
	wtGitDir := mustMkdir(t, filepath.Join(mainGit, "worktrees", "wt1"))
	mustWriteFile(t, filepath.Join(wtGitDir, "commondir"), "../..\n")
	mustWriteFile(t, filepath.Join(wtGitDir, "gitdir"), filepath.Join(tmp, "wt1", ".git")+"\n")
	wt := mustMkdir(t, filepath.Join(tmp, "wt1"))
	mustWriteFile(t, filepath.Join(wt, ".git"), "gitdir: "+wtGitDir+"\n")

	commonHook := filepath.Join(commonHooks, "pre-commit")
	mustWriteFile(t, commonHook, "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(commonHook, 0o755); err != nil {
		t.Fatal(err)
	}
	if reason := gitWorkdirHooksAskReason(wt); !strings.Contains(reason, "requires user approval") {
		t.Fatalf("common-dir hook reached through commondir must ask, got %q", reason)
	}

	// Clean common hooks fall through to the per-worktree gitdir/hooks
	// fallback rather than returning clean immediately.
	if err := os.Remove(commonHook); err != nil {
		t.Fatal(err)
	}
	if reason := gitWorkdirHooksAskReason(wt); reason != "" {
		t.Fatalf("clean common hooks must stay silent, got %q", reason)
	}
	wtHooks := mustMkdir(t, filepath.Join(wtGitDir, "hooks"))
	wtHook := filepath.Join(wtHooks, "pre-commit")
	mustWriteFile(t, wtHook, "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(wtHook, 0o755); err != nil {
		t.Fatal(err)
	}
	if reason := gitWorkdirHooksAskReason(wt); !strings.Contains(reason, "requires user approval") {
		t.Fatalf("per-worktree gitdir fallback hook must ask, got %q", reason)
	}

	// Both locations clean -> silent.
	if err := os.Remove(wtHook); err != nil {
		t.Fatal(err)
	}
	if reason := gitWorkdirHooksAskReason(wt); reason != "" {
		t.Fatalf("clean common and per-worktree hooks must stay silent, got %q", reason)
	}
}

// TestGitWorkdirWalkExhaustionAsks pins L: both repository-discovery
// walks fail closed when they exhaust the 32-level budget before reaching
// the filesystem root, because a repository above the budget cannot be
// ruled out. A directory whose walk reaches the root inside the budget
// stays green.
func TestGitWorkdirWalkExhaustionAsks(t *testing.T) {
	base := t.TempDir()
	deep := mustMkdir(t, filepath.Join(base, "deep"))
	for i := 0; i < 40; i++ {
		deep = mustMkdir(t, filepath.Join(deep, fmt.Sprintf("d%02d", i)))
	}

	walks := []struct {
		name string
		fn   func(string) string
	}{
		{"config", gitWorkdirConfigAskReason},
		{"hooks", gitWorkdirHooksAskReason},
	}
	for _, w := range walks {
		t.Run(w.name+" exhausted", func(t *testing.T) {
			if reason := w.fn(deep); !strings.Contains(reason, "32 directory levels") {
				t.Fatalf(">32-level walk with no repo must ask, got %q", reason)
			}
		})
		t.Run(w.name+" inside budget", func(t *testing.T) {
			if reason := w.fn(base); reason != "" {
				t.Fatalf("walk reaching root inside the budget must stay silent, got %q", reason)
			}
		})
	}
}

// TestAuditProseFreeTextGreen pins SE-2 scope: quoted free-text operands
// (commit messages, grep patterns, echo text) are never re-split, so
// benign prose carrying spaces or slashes stays green. Only -S values
// are unwrapped via unwrapEnvLayers (see TestAuditQuotedSplitPayloadPaths
// for the deny side). A blanket whitespace re-split denied these.
func TestAuditProseFreeTextGreen(t *testing.T) {
	workspace := t.TempDir()
	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: []string{workspace},
		ReadRoots:      []string{workspace},
	}
	cases := []struct {
		name    string
		command string
		args    []string
	}{
		{name: "shell commit message prose", command: `git commit -m "escape ../config"`},
		{name: "explicit commit message prose", command: "git", args: []string{"commit", "-m", "escape ../config"}},
		{name: "shell grep pattern prose", command: `grep "TODO ../outside"`},
		{name: "explicit grep pattern prose", command: "grep", args: []string{"TODO ../outside"}},
		{name: "shell echo prose with absolute", command: `echo "see /root/secret"`},
		{name: "explicit echo prose with absolute", command: "echo", args: []string{"see /root/secret"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := AuditSystemCommandPaths(sb, tc.command, tc.args, workspace); err != nil {
				t.Fatalf("prose must stay green, got error: %v", err)
			}
		})
	}
}

// TestAuditProseOperatorPieces pins the split rule for operator-bearing
// tokens: a whitespace-free token is a real attached-redirect shape and
// audits as a path (read-root confinement included), while a
// whitespace-carrying SHELL-FORM token is quoted free text, so its pieces
// still get deny-root/denied-basename checks but skip the read-root
// confinement. That keeps a benign commit message like "fix a && /opt +
// echo" green without weakening a denied path or an attached redirect.
//
// Explicit-argv tokens never take the prose exemption (HIGH O): they are
// literal operands, and a child shell/carrier re-lexes them as code, so
// `sh -c "/opt/outside/secret & echo"` must keep full confinement. The
// fail-closed cost is that an explicit `git commit -m "fix a && /opt +
// echo"` also rejects; the shell form above stays green.
func TestAuditProseOperatorPieces(t *testing.T) {
	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: []string{"/home/user/project"},
		ReadRoots:      []string{"/home/user/project"},
		DenyRoots:      []string{"/home/user/.ssh"},
	}
	green := []struct {
		name    string
		command string
		args    []string
	}{
		{name: "shell commit prose", command: `git commit -m "fix a && /opt + echo"`},
		{name: "shell prose with redirect word", command: `git commit -m "see /opt > notes"`},
	}
	for _, tc := range green {
		t.Run(tc.name, func(t *testing.T) {
			if err := AuditSystemCommandPaths(sb, tc.command, tc.args, ""); err != nil {
				t.Fatalf("prose pieces must stay green, got %v", err)
			}
		})
	}

	deny := []struct {
		name    string
		command string
		args    []string
	}{
		// Prose pieces still hit the deny root even without scope math.
		{name: "prose denied root", command: `git commit -m "fix a && /home/user/.ssh/id_rsa"`},
		// Whitespace-free attached redirects keep full path auditing.
		{name: "attached denied root", command: `cat</home/user/.ssh/id_rsa`},
		{name: "attached outside scope", command: `cat</opt/outside`},
		// HIGH O: an explicit-argv token with whitespace and an operator
		// is an operand, never prose; the child re-lexes it as code.
		{name: "explicit whitespace operator", command: "sh", args: []string{"-c", "/opt/outside/secret & echo"}},
		{name: "explicit commit prose fail-closed", command: "git", args: []string{"commit", "-m", "fix a && /opt + echo"}},
	}
	for _, tc := range deny {
		t.Run(tc.name, func(t *testing.T) {
			if err := AuditSystemCommandPaths(sb, tc.command, tc.args, ""); err == nil {
				t.Fatalf("attached/prose denied path must be rejected, got nil")
			}
		})
	}
}

// TestAuditProseRedirectPiecesConfined pins the per-piece prose rule: a
// whitespace-carrying shell-form token is quoted free text, but the shell
// still opens the span after an unquoted redirect operator, and every piece
// of a carried target is part of the one file name (or md/mkdir operand)
// the child opens. Those pieces keep full read-root confinement, so an
// attached redirect inside a quoted tail can no longer escape the
// workspace. Separator-only pieces and plain prose keep the exemption.
func TestAuditProseRedirectPiecesConfined(t *testing.T) {
	tmp := t.TempDir()
	workspace := mustMkdir(t, filepath.Join(tmp, "workspace"))
	outside := mustMkdir(t, filepath.Join(tmp, "outside"))
	mustWriteFile(t, filepath.Join(outside, "secret"), fakeFixtureValue)

	// t.TempDir() lives under /tmp on Unix, which trustedExecDirs allows by
	// default; drop the trusted dirs so the /tmp trust cannot mask the
	// escape being exercised.
	origTrusted := trustedExecDirs
	trustedExecDirs = nil
	t.Cleanup(func() { trustedExecDirs = origTrusted })

	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: normalizeRoots([]string{workspace}),
		ReadRoots:      normalizeRoots([]string{workspace}),
	}

	deny := []struct {
		name    string
		command string
		// want is an error-class substring, never the full text.
		want string
	}{
		{name: "attached stdout", command: `echo x>../outside/pwned&echo" y"`, want: "resolves outside the sandbox"},
		{name: "attached append", command: `echo x>>../outside/log&echo" y"`, want: "resolves outside the sandbox"},
		{name: "fd prefixed stdout", command: `echo x 2>../outside/err&echo" y"`, want: "resolves outside the sandbox"},
		{name: "amp redirect", command: `echo x&>../outside/all&echo" y"`, want: "resolves outside the sandbox"},
		{name: "noclobber", command: `echo x>|../outside/nc&echo" y"`, want: "resolves outside the sandbox"},
		{name: "read-write", command: `echo x<>../outside/rw&echo" y"`, want: "resolves outside the sandbox"},
		{name: "attached stdin", command: `cat<../outside/secret&echo" y"`, want: "resolves outside the sandbox"},
		// Absolute rows use a class-distinguishing substring: "outside the
		// sandbox" alone also matches the relative branch's "resolves
		// outside the sandbox".
		{name: "absolute read", command: `cat</hakase-audit-outside/secret&echo" y"`, want: `path "/hakase-audit-outside`},
		{name: "absolute write", command: `echo x>/hakase-audit-outside/pwned&echo" y"`, want: `path "/hakase-audit-outside`},
		// A carried target is ONE file name: the leading piece `a` is
		// harmless, but the piece after `&&` is still part of the same
		// opened name, so it must be confined too instead of treated as
		// free text.
		{name: "carried target second piece", command: `echo x > "a && ../../../etc/passwd"`, want: "resolves outside the sandbox"},
		// PR255-002 AC1 literal: the leading piece is confined (the whole
		// token is one carried target) even though it follows no operator.
		{name: "carried target leading piece", command: `echo x > "/hakase-audit-outside/a && b"`, want: `path "/hakase-audit-outside`},
		// Availability trade-off: quoted prose whose redirect-like word is
		// followed by an out-of-scope absolute path is denied even though
		// the child would only echo it. Intentionally over-confined; a
		// future quote-aware refinement (a quote map threaded through
		// SplitCommandTokens) supersedes this row.
		{name: "prose redirect over-confined", command: `git commit -m "fix > /opt/outside"`, want: "outside the sandbox"},
	}
	for _, tc := range deny {
		t.Run(tc.name, func(t *testing.T) {
			err := AuditSystemCommandPaths(sb, tc.command, nil, "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("redirect/carried piece must be confined (want %q), got %v", tc.want, err)
			}
		})
	}

	green := []struct {
		name    string
		command string
	}{
		{name: "separator clause chain", command: `git commit -m "fix a && /opt/outside"`},
		{name: "separator clause pipe", command: `git commit -m "a | /opt/outside"`},
		{name: "redirect word plain target", command: `git commit -m "see /opt > notes"`},
		{name: "in-workspace redirect target", command: `echo x>in&echo" y"`},
		{name: "detached target baseline", command: `echo fix > bug`},
		{name: "carried target inside workspace", command: `echo x > "notes && more"`},
		{name: "creation operand inside workspace", command: `md "sub && dir"`},
	}
	for _, tc := range green {
		t.Run(tc.name, func(t *testing.T) {
			if err := AuditSystemCommandPaths(sb, tc.command, nil, ""); err != nil {
				t.Fatalf("separator/prose/in-workspace piece must stay green, got %v", err)
			}
		})
	}
}

// TestSpliceSplitParityMirror pins the cross-layer contract from the
// sandbox side: spliceEnvLayer splices the same -S/--chdir shapes the
// gate expandEnvSplitString splices (see TestExpandSpliceOptionsTable in
// internal/agent). Keep the two tables in sync by construction.
func TestSpliceSplitParityMirror(t *testing.T) {
	cases := []struct {
		name string
		rest []string
		want []string
	}{
		{name: "split-string splices", rest: []string{"-S", "FOO=bar ls"}, want: []string{"FOO=bar", "ls"}},
		{name: "long split-string splices", rest: []string{"--split-string", "FOO=bar ls"}, want: []string{"FOO=bar", "ls"}},
		{name: "long abbrev split-string splices", rest: []string{"--sp", "FOO=bar ls"}, want: []string{"FOO=bar", "ls"}},
		{name: "nested split assign before env", rest: []string{"-S", "X=1 env -C /evil git status"}, want: []string{"X=1", "git", "status"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, _, unk := spliceEnvLayer(tc.rest)
			if unk {
				t.Fatalf("spliceEnvLayer(%q) = unknown, want %q", tc.rest, tc.want)
			}
			if len(out) != len(tc.want) {
				t.Fatalf("spliceEnvLayer(%q) = %q, want %q", tc.rest, out, tc.want)
			}
			for i := range out {
				if out[i] != tc.want[i] {
					t.Fatalf("spliceEnvLayer(%q) = %q, want %q", tc.rest, out, tc.want)
				}
			}
		})
	}
}

// TestAuditQuotedSplitPayloadPaths pins SE-2: a quoted -S payload hides
// absolute operands inside one multi-word token (`env -S 'cat
// /home/u/.ssh/id_rsa'` tokenizes the payload as a single "cat /home/..."
// token). The audit unwraps -S values via unwrapEnvLayers so each
// spliced operand is confined on its own; a denied absolute path
// inside the payload is rejected in both the shell and explicit-argv
// forms. Quoted free-text elsewhere is never re-split (see
// TestAuditProseFreeTextGreen).
func TestAuditQuotedSplitPayloadPaths(t *testing.T) {
	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: []string{"/home/user/project"},
		ReadRoots:      []string{"/home/user/project"},
		DenyRoots:      []string{"/home/user/.ssh"},
	}
	cases := []struct {
		name    string
		command string
		args    []string
	}{
		{name: "shell quoted payload", command: `env -S 'cat /home/user/.ssh/id_rsa'`},
		{name: "explicit argv quoted payload", command: "env", args: []string{"-S", "cat /home/user/.ssh/id_rsa"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := AuditSystemCommandPaths(sb, tc.command, tc.args, ""); err == nil || !strings.Contains(err.Error(), "denied sandbox root") {
				t.Fatalf("quoted -S payload absolute path must be rejected, got %v", err)
			}
		})
	}
}

// TestAuditQuotedSplitPayloadEscapedQuoteFailClosed pins F1: a backslash
// escapes the next rune under shlex rules (outside quotes and inside
// double quotes; literal inside single quotes), so `env -S 'cat /abs \'`
// splices to ["cat" "/abs" ...] and denies exactly like the control
// without the backslash (whose unbalanced quote fails closed in the SE-2
// leg instead of continuing silent).
func TestAuditQuotedSplitPayloadEscapedQuoteFailClosed(t *testing.T) {
	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: []string{"/home/user/project"},
		ReadRoots:      []string{"/home/user/project"},
		DenyRoots:      []string{"/home/user/.ssh"},
	}
	cases := []struct {
		name    string
		command string
		args    []string
	}{
		{name: "shell escaped quote payload", command: `env -S 'cat /home/user/.ssh/id_rsa \''`},
		{name: "explicit escaped quote payload", command: "env", args: []string{"-S", `cat /home/user/.ssh/id_rsa \''`}},
		{name: "shell unbalanced control", command: `env -S 'cat /home/user/.ssh/id_rsa '`},
		{name: "explicit unbalanced control", command: "env", args: []string{"-S", `cat /home/user/.ssh/id_rsa '`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := AuditSystemCommandPaths(sb, tc.command, tc.args, ""); err == nil {
				t.Fatalf("escaped/unbalanced -S payload must be rejected, got nil")
			}
		})
	}
}

// TestAuditAttachedRedirectDenyRoot pins F-A: the path audit sees the
// target of an attached shell redirect the way the shell does, so a denied
// root cannot be read or written by gluing the operator to the command
// (`cat</deny`), prefixing an FD (`0</deny`, `2>>/deny`), doubling slashes,
// or escaping characters inside the target (`id_r\sa` opens id_rsa).
// Redirect-aware auditPathToken is the single helper, so the SE-2 quoted
// -S payload leg audits spliced operands exactly like the raw tokens (and
// the explicit-argv form matches the shell form). A backslash-escaped
// operator is a literal word, not a redirect, so that shape stays green
// together with quoted prose - the escape must not widen the deny.
func TestAuditAttachedRedirectDenyRoot(t *testing.T) {
	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: []string{"/home/user/project"},
		ReadRoots:      []string{"/home/user/project"},
		DenyRoots:      []string{"/home/user/.ssh"},
	}
	deny := []struct {
		name    string
		command string
		args    []string
		// windowsErr overrides the expected error substring on Windows.
		// Empty means "denied sandbox root" on every platform.
		windowsErr string
	}{
		{name: "attached stdin", command: `cat</home/user/.ssh/id_rsa`},
		{name: "attached stdout", command: `echo hi >/home/user/.ssh/out`},
		{name: "attached read-write", command: `cat<>/home/user/.ssh/id_rsa`},
		{name: "attached append", command: `echo hi 2>>/home/user/.ssh/out`},
		{name: "fd prefixed stdin", command: `cat0</home/user/.ssh/id_rsa`},
		{name: "amp redirect", command: `cat&>/home/user/.ssh/out`},
		{name: "doubled slash target", command: `cat<//home/user/.ssh/id_rsa`, windowsErr: "outside the sandbox"},
		{name: "escaped target character", command: `cat</home/user/.ssh/id_r\sa`},
		{name: "dot segments in target", command: `cat</home/user/.ssh/../.ssh/id_rsa`},
		{name: "explicit argv attached stdin", command: "cat", args: []string{"</home/user/.ssh/id_rsa"}},
		{name: "SE-2 payload attached stdin", command: `env -S 'cat</home/user/.ssh/id_rsa'`},
		{name: "SE-2 payload separated stdin", command: `env -S 'cat </home/user/.ssh/id_rsa'`},
		{name: "SE-2 explicit payload", command: "env", args: []string{"-S", "cat</home/user/.ssh/id_rsa"}},
	}
	for _, tc := range deny {
		t.Run(tc.name, func(t *testing.T) {
			err := AuditSystemCommandPaths(sb, tc.command, tc.args, "")
			// On Windows the doubled-slash target is UNC syntax
			// (`//home/user/...` names server "home", share "user"),
			// not the drive-rooted `/home/...` the deny root lists, so
			// it is confined as a foreign network authority and rejected
			// as outside the sandbox rather than as a denied root. Both
			// verdicts are rejections (fail-closed); only the authority
			// differs.
			want := "denied sandbox root"
			if tc.windowsErr != "" && runtime.GOOS == "windows" {
				want = tc.windowsErr
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("attached redirect target must be rejected, got %v", err)
			}
		})
	}
	// On Unix an escaped operator is a literal word (the shell never opens
	// the path), so `cat\<deny>` stays green. Windows has no backslash
	// escape in cmd.exe, so the same shape splits at `<` exactly like the
	// unescaped form and the deny root wins. Quoted prose pieces are bare
	// words on every platform: neither may deny.
	green := []string{
		`echo fix > bug`,
	}
	if runtime.GOOS != "windows" {
		green = append(green, `cat\</home/user/.ssh/id_rsa`)
	}
	for _, cmd := range green {
		t.Run("green "+cmd, func(t *testing.T) {
			if err := AuditSystemCommandPaths(sb, cmd, nil, ""); err != nil {
				t.Fatalf("literal/prose token must stay green, got %v", err)
			}
		})
	}
	if runtime.GOOS == "windows" {
		cmd := `cat\</home/user/.ssh/id_rsa`
		err := AuditSystemCommandPaths(sb, cmd, nil, "")
		if err == nil || !strings.Contains(err.Error(), "denied sandbox root") {
			t.Fatalf("Windows backslash before operator must split and deny, got %v", err)
		}
	}
}

// TestFullBuildDeepEnvNestingLinear pins F-B: the full build (git pre-gate
// plus path audit) unwraps a bare env chain once per invocation instead of
// re-unwrapping every suffix. Before the coveredUntil linearization the
// pre-gate alone took ~245ms at 1000 layers (quadratic, ~4x per doubling).
// The interleaved `env x` shape is the harder case: x is the utility, so the
// every-position scan must stop at the first non-wrapper operand instead of
// re-unwrapping the remaining tail per env token (it took 0.9s/3.6s/14.3s at
// 400/800/1600 pairs before the stop). Both shapes are benign, so the build
// proceeds rather than failing closed. The 5s bound absorbs slow CI hosts
// while still catching a quadratic regression (x2 cost per doubling).
func TestFullBuildDeepEnvNestingLinear(t *testing.T) {
	allowGate(t)
	clearAmbientGitEnv(t)
	wd := t.TempDir()
	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: []string{wd},
		ReadRoots:      []string{wd},
	}
	const n = 4000
	cmd := strings.TrimSpace(strings.Repeat("env ", n) + "git status")
	start := time.Now()
	if _, err := buildExecCommand(context.Background(), sb, "", cmd, nil, wd, nil); err != nil {
		t.Fatalf("benign %d-layer env build must proceed, got %v", n, err)
	}
	if elapsed := time.Since(start); elapsed >= 5*time.Second {
		t.Fatalf("full build of %d nested env layers took %v, want <5s (quadratic regression)", n, elapsed)
	}

	const interleaved = 1600
	cmd = strings.TrimSpace(strings.Repeat("env x ", interleaved) + "git status")
	start = time.Now()
	if _, err := buildExecCommand(context.Background(), sb, "", cmd, nil, wd, nil); err != nil {
		t.Fatalf("benign %d-pair env x build must proceed, got %v", interleaved, err)
	}
	if elapsed := time.Since(start); elapsed >= 5*time.Second {
		t.Fatalf("full build of %d interleaved env x pairs took %v, want <5s (quadratic regression)", interleaved, elapsed)
	}
}

// TestAuditSubstGitLedAsk pins the Low: a substitution-led git token
// (`$(git -C /evil status)`) still executes git, so the pre-gate treats
// it as git-led and audits the working directory's repository (hooks and
// config) instead of missing it entirely. With a hooked repository in
// scope the pre-gate asks; the directory-override Ask itself rides the
// gate leg, so this leg pins the repository audit firing through the
// substitution opener.
func TestAuditSubstGitLedAsk(t *testing.T) {
	workspace := t.TempDir()
	hooks := filepath.Join(workspace, ".git", "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatalf("mkdir hooks: %v", err)
	}
	hookPath := filepath.Join(hooks, "pre-commit")
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write hook: %v", err)
	}
	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: []string{workspace},
		ReadRoots:      []string{workspace},
	}
	deny, ask := auditGitPreGate(`$(git -C /evil status)`, nil, workspace, nil, &execOptions{}, sb)
	if deny != "" {
		t.Fatalf("substitution-led git must not deny, got deny %q", deny)
	}
	if ask == "" {
		t.Fatalf("substitution-led git in hooked repo must ask, got empty")
	}
	// Bare substitution-led status in the same hooked repo asks too.
	deny, ask = auditGitPreGate(`$(git status)`, nil, workspace, nil, &execOptions{}, sb)
	if deny != "" || ask == "" {
		t.Fatalf("$(git status) in hooked repo must ask, got deny=%q ask=%q", deny, ask)
	}
}

// TestBuildEnvListDeterministicWindowsDedup pins HIGH 4754880655:
// buildEnvList runs twice per build - once for cmd.Env and once for the
// cd-expansion audit map (childEnvMap) - and os/exec dedups its copy
// last-wins, case-insensitively on Windows. Go randomizes map iteration
// order per call, so an unsorted build let the audit and the child see
// different values for the same variable: `cd $VAR` could be audited in one
// repository while the child ran in another. Sorting the map keys makes the
// two builds identical, so last-wins selects the same value on both sides.
func TestBuildEnvListDeterministicWindowsDedup(t *testing.T) {
	bo := &execOptions{
		replaceEnv:    map[string]string{"PATH": "/usr/bin:/bin"},
		useReplaceEnv: true,
	}
	// A case-variant pair (Windows folds both to HOME) plus an ordinary key.
	env := map[string]string{"HOME": "/benign", "Home": "/evil", "LANG": "C"}

	// windowsEffective mirrors os/exec's dedupEnvCase(caseInsensitive=true):
	// walk backwards so the LAST occurrence of each case-folded name wins.
	windowsEffective := func(list []string) map[string]string {
		m := make(map[string]string)
		for i := len(list) - 1; i >= 0; i-- {
			k, v, ok := strings.Cut(list[i], "=")
			if !ok {
				continue
			}
			folded := strings.ToUpper(k)
			if _, dup := m[folded]; dup {
				continue
			}
			m[folded] = v
		}
		return m
	}

	var first string
	for i := 0; i < 40; i++ {
		// The list the child receives and the separate list the audit
		// builds must resolve the same value every single time.
		childList := buildEnvList(env, bo)
		audit := childEnvMap(env, bo, true)
		effective := windowsEffective(childList)
		if got, want := audit["HOME"], effective["HOME"]; got != want {
			t.Fatalf("iteration %d: audit HOME=%q, os/exec would select %q (list %v)", i, got, want, childList)
		}
		joined := strings.Join(childList, "\x00")
		if first == "" {
			first = joined
		} else if joined != first {
			t.Fatalf("iteration %d: buildEnvList is not deterministic: %v vs %v", i, childList, strings.Split(first, "\x00"))
		}
	}

	// Pin the winner: sort.Strings orders "HOME" before "Home", so the
	// last entry in the deduped slice is Home=/evil on both sides.
	final := windowsEffective(buildEnvList(env, bo))
	if final["HOME"] != "/evil" {
		t.Fatalf("os/exec effective HOME = %q, want /evil (last sorted case variant)", final["HOME"])
	}
	if got := childEnvMap(env, bo, true)["HOME"]; got != "/evil" {
		t.Fatalf("childEnvMap HOME = %q, want /evil", got)
	}
}

// TestAuditWindowsUNCShareRejectedBeforeGlob pins MEDIUM 4754880680: for an
// absolute pattern the glob expansion ran before the read-root confinement
// check, so filepath.Glob walked an unapproved UNC share (SMB/NTLM) before
// the audit rejected it. The share must be confined first; an allowed share
// keeps its per-match glob audit.
func TestAuditWindowsUNCShareRejectedBeforeGlob(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("UNC tokens are only classified on Windows")
	}
	ws := t.TempDir()
	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: normalizeRoots([]string{ws}),
		ReadRoots:      normalizeRoots([]string{ws}),
	}

	orig := globPaths
	t.Cleanup(func() { globPaths = orig })
	called := false
	globPaths = func(string) ([]string, error) { called = true; return nil, nil }

	err := AuditSystemCommandPaths(sb, "type", []string{`\\server\unlisted\*`}, ws)
	if err == nil || !strings.Contains(err.Error(), "outside the sandbox") {
		t.Fatalf("unlisted UNC glob must be confined, got %v", err)
	}
	if called {
		t.Fatal("glob ran on an unlisted UNC share before the confinement rejection")
	}

	// A listed share keeps the per-match glob audit.
	sb.ReadRoots = append(normalizeRoots([]string{ws}), `\\server\listed`)
	called = false
	if err := AuditSystemCommandPaths(sb, "type", []string{`\\server\listed\*`}, ws); err != nil {
		t.Fatalf("listed UNC share glob must be allowed, got %v", err)
	}
	if !called {
		t.Fatal("listed UNC share must still be glob-audited per match")
	}
}

// TestDeviceNamespaceMixedSeparators pins LOW 4754880666: Win32 accepts "/"
// and "\\" interchangeably, so `\\?/C:`, `\/?/C:` and `//.\C:` open a device
// target exactly like `\\?\C:`. checkPathAliasGlobal's fixed prefixes missed
// those spellings, and filepath.VolumeName reports them UNC, so the audit
// only Cleaned the path and left the read-root check as the sole guard. The
// predicate is pure string matching (pinned on every platform); the alias
// rejection runs on Windows, where the file compiles.
func TestDeviceNamespaceMixedSeparators(t *testing.T) {
	mixed := []string{`\\?/C:\ws\x`, `\/?/C:\ws\x`, `//.\C:\ws\x`, `/\.\C:\ws\x`}
	for _, p := range mixed {
		if !isDeviceNamespacePath(p) {
			t.Errorf("isDeviceNamespacePath(%q) = false, want true", p)
		}
	}
	// A genuine UNC share is not a device namespace and must keep working.
	for _, p := range []string{`\\server\share\x`, `//server/share/x`} {
		if isDeviceNamespacePath(p) {
			t.Errorf("isDeviceNamespacePath(%q) = true, want false for a UNC share", p)
		}
	}
	if runtime.GOOS != "windows" {
		return // checkPathAliasGlobal is a no-op on non-Windows platforms
	}
	for _, p := range mixed {
		err := checkPathAliasGlobal(p)
		if err == nil || !strings.Contains(err.Error(), "device-namespace") {
			t.Errorf("checkPathAliasGlobal(%q) = %v, want mixed-separator device-namespace rejection", p, err)
		}
	}
	for _, p := range []string{`\\server\share\notes.txt`, `//server/share/notes.txt`} {
		if err := checkPathAliasGlobal(p); err != nil {
			t.Errorf("genuine UNC share %q must pass the alias layer, got %v", p, err)
		}
	}
}

// TestEnvSplitOwnEscapesRefused pins the CRITICAL: GNU env -S gives \_ (word
// separator), \c (stop) and \f\n\r\t\v (whitespace) meanings google/shlex
// does not share, so a lexed token can differ from the words env executes.
// `env -S 'cat\_<path>'` runs `cat <path>`, one word the old lexer read as
// `cat_<path>` and never matched a deny root. The value is now refused
// outright, which every caller treats as fail-closed.
func TestEnvSplitOwnEscapesRefused(t *testing.T) {
	refused := []string{
		`cat\_/home/user/.ssh/id_rsa`,
		`cat\c/outside`,
		`a\fb`,
		`a\nb`,
		`rm\_-rf\_/`,
		// GNU env collapses a \\ pair inside single quotes; shlex keeps
		// both bytes, so the audited word would differ from the executed
		// one.
		`printf '%s\\#'`,
		`x 'a\\'`,
		// A '#' inside quotes is data, not a comment: returning early there
		// would skip the \_ later in the value, which env still turns into a
		// word separator.
		`cat "a #" cat\_/outside/secret`,
		// An escaped space does not start a word either, so the '#' is data.
		`cat a\ # cat\_/outside/secret`,
	}
	for _, val := range refused {
		if toks, ok := SplitEnvSplitString(val); ok {
			t.Errorf("SplitEnvSplitString(%q) = %q, true; want refused (env gives the escape its own meaning)", val, toks)
		}
	}

	// Ordinary values keep tokenizing, and a backslash inside single quotes is
	// literal to env, so it is not an env-only escape.
	allowed := map[string][]string{
		`cat /tmp/x`:      {"cat", "/tmp/x"},
		`printf %s`:       {"printf", "%s"},
		`cat '\_literal'`: {"cat", `\_literal`},
		// A lone backslash before '#' is kept by both parsers.
		`printf '%s\#'`: {"printf", `%s\#`},
		// An unquoted word-initial '#' starts a comment: the rest is never
		// tokenized, so the escape inside it is not an argument.
		`printf %s hello # draft \n`: {"printf", "%s", "hello"},
	}
	for val, want := range allowed {
		got, ok := SplitEnvSplitString(val)
		if !ok {
			t.Errorf("SplitEnvSplitString(%q) refused, want %q", val, want)
			continue
		}
		if len(got) != len(want) {
			t.Errorf("SplitEnvSplitString(%q) = %q, want %q", val, got, want)
			continue
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("SplitEnvSplitString(%q)[%d] = %q, want %q", val, i, got[i], want[i])
			}
		}
	}

	// End to end: the deny-root path stays unreachable whether or not the
	// escape is present, because the escaped form is refused before the audit
	// can tokenize it into something benign. The read root covers the deny
	// root so each case is pinned to the leg that rejects it: the escape is
	// caught as an unparseable -S payload, the plain form as a denied root.
	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: []string{"/home/user/project"},
		ReadRoots:      []string{"/home/user", "/home/user/project"},
		DenyRoots:      []string{"/home/user/.ssh"},
	}
	cases := []struct {
		cmd  string
		want string
	}{
		{`env -S 'cat\_/home/user/.ssh/id_rsa'`, "env -S payload which could not be parsed"},
		{`env -S 'cat /home/user/.ssh/id_rsa'`, "denied sandbox root"},
	}
	for _, tc := range cases {
		err := AuditSystemCommandPaths(sb, tc.cmd, nil, "")
		if err == nil {
			t.Errorf("AuditSystemCommandPaths(%q) = nil, want a rejection naming %q", tc.cmd, tc.want)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("AuditSystemCommandPaths(%q) = %v, want a rejection naming %q", tc.cmd, err, tc.want)
		}
	}

	// Explicit argv: a '#' inside quotes must not short-circuit the scan
	// before the env-only escape later in the value, which env still turns
	// into a word separator.
	argvSB := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: []string{"/workspace"},
		ReadRoots:      []string{"/workspace", "/outside"},
		DenyRoots:      []string{"/outside"},
	}
	if err := AuditSystemCommandPaths(argvSB, "env", []string{"-S", `cat "a #" cat\_/outside/secret`}, ""); err == nil {
		t.Error(`AuditSystemCommandPaths(env -S 'cat "a #" cat\_/outside/secret') = nil, want a rejection`)
	}
}

// TestGitConfigSameLineSectionHeader pins the HIGH: git accepts a setting on
// the same line as its section header (`[core] fsmonitor = <script>`) and
// executes it, so the header branch must audit the remainder instead of
// swallowing the whole line.
func TestGitConfigSameLineSectionHeader(t *testing.T) {
	asks := []string{
		"[core] fsmonitor = /tmp/helper.sh\n",
		"[core] pager = /tmp/pager.sh\n",
		"[core] editor = /tmp/ed.sh\n",
		"[core]\nfsmonitor = /tmp/helper.sh\n", // two-line control
		// A pager entry naming a program still asks.
		"[pager] log = diff-highlight | less\n",
	}
	for _, text := range asks {
		if !gitConfigTextHasExecHook(text) {
			t.Errorf("gitConfigTextHasExecHook(%q) = false, want true", text)
		}
	}
	green := []string{
		"[user] name = Someone\n",
		"[core] autocrlf = true\n",
		"[remote \"a]b\"] url = https://example.invalid/x\n",
		// A ']' in a value or inline comment must not be read as the header
		// terminator, which would swallow the key and hide a later setting.
		"[user] name = \"Pat [QA]\"\n",
		"[core] autocrlf = true ; note [x]\n",
		// A boolean under [pager] toggles pagination; it names no program.
		"[pager] log = false\n",
		"[pager] diff = true\n",
		"[core] fsmonitor\n", // no value: git does not run it
	}
	for _, text := range green {
		if gitConfigTextHasExecHook(text) {
			t.Errorf("gitConfigTextHasExecHook(%q) = true, want false", text)
		}
	}
}
