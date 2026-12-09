//go:build windows

package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withTestGate installs allow-all gate and audit hooks for the duration of
// the test: EvaluateCommandFunc and AuditCommandFunc are wired by cmd/hakase
// main and are nil inside package unit tests.
func withTestGate(t *testing.T) {
	t.Helper()
	savedGate, savedAudit := EvaluateCommandFunc, AuditCommandFunc
	EvaluateCommandFunc = func(*SandboxConfig, string, []string) GateDecision {
		return GateDecision{Action: ActionAllow, Risk: RiskLow}
	}
	AuditCommandFunc = func(CommandAuditEntry) {}
	t.Cleanup(func() {
		EvaluateCommandFunc = savedGate
		AuditCommandFunc = savedAudit
	})
}

// TestBuildExecCommandWindowsShellRouting pins the cmd /D /C routing: the
// original command string is preserved as a single argument.
func TestBuildExecCommandWindowsShellRouting(t *testing.T) {
	saved := CurrentSandbox
	CurrentSandbox = nil
	t.Cleanup(func() { CurrentSandbox = saved })
	withTestGate(t)

	cmd, err := BuildExecCommand("echo hi", nil, "", nil)
	if err != nil {
		t.Fatalf("BuildExecCommand: %v", err)
	}
	want := []string{"cmd", "/D", "/C", "echo hi"}
	if len(cmd.Args) != len(want) {
		t.Fatalf("cmd.Args: expected %v, got %v", want, cmd.Args)
	}
	for i, w := range want {
		if cmd.Args[i] != w {
			t.Errorf("cmd.Args[%d]: expected %q, got %q", i, w, cmd.Args[i])
		}
	}
	if cmd.Path == "" || !strings.Contains(strings.ToLower(cmd.Path), "cmd.exe") {
		t.Errorf("cmd.Path: expected a resolved cmd.exe, got %q", cmd.Path)
	}
}

// TestBuildExecCommandWindowsNestedQuotes is the quoting golden: the command
// string including nested quotes must survive as one argument.
func TestBuildExecCommandWindowsNestedQuotes(t *testing.T) {
	saved := CurrentSandbox
	CurrentSandbox = nil
	t.Cleanup(func() { CurrentSandbox = saved })
	withTestGate(t)

	in := `echo "hello world" > "out file.txt"`
	cmd, err := BuildExecCommand(in, nil, "", nil)
	if err != nil {
		t.Fatalf("BuildExecCommand: %v", err)
	}
	if len(cmd.Args) != 4 || cmd.Args[3] != in {
		t.Fatalf("nested-quote golden: expected Args[3]=%q verbatim, got %v", in, cmd.Args)
	}
}

// TestSystemExecCmdShellSemantics runs real commands through the cmd /D /C
// path: redirect, pipe, and && all work; the child env carries
// NoDefaultCurrentDirectoryInExePath.
func TestSystemExecCmdShellSemantics(t *testing.T) {
	saved := CurrentSandbox
	CurrentSandbox = nil
	t.Cleanup(func() { CurrentSandbox = saved })
	withTestGate(t)

	dir := t.TempDir()

	// Redirect writes via cmd.
	cmd, err := BuildExecCommand("echo hi > out.txt", nil, dir, nil)
	if err != nil {
		t.Fatalf("BuildExecCommand redirect: %v", err)
	}
	if !envHasNoDefaultCurrentDirectoryInExePath(cmd.Env) {
		t.Error("child env missing NoDefaultCurrentDirectoryInExePath=1")
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("redirect run: %v (%s)", err, out)
	}
	data, err := os.ReadFile(filepath.Join(dir, "out.txt"))
	if err != nil {
		t.Fatalf("redirect output missing: %v", err)
	}
	if !strings.Contains(strings.TrimSpace(string(data)), "hi") {
		t.Errorf("redirect: expected 'hi' in out.txt, got %q", string(data))
	}

	// Pipes work.
	cmd, err = BuildExecCommand("echo banana | findstr ana", nil, dir, nil)
	if err != nil {
		t.Fatalf("BuildExecCommand pipe: %v", err)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("pipe run: %v (%s)", err, out)
	}
	if !strings.Contains(string(out), "banana") {
		t.Errorf("pipe: expected 'banana' in output, got %q", string(out))
	}

	// && works.
	cmd, err = BuildExecCommand("echo one && echo two", nil, dir, nil)
	if err != nil {
		t.Fatalf("BuildExecCommand &&: %v", err)
	}
	out, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("&& run: %v (%s)", err, out)
	}
	if !strings.Contains(string(out), "one") || !strings.Contains(string(out), "two") {
		t.Errorf("&&: expected one+two in output, got %q", string(out))
	}
}

// TestWindowsExecutableHijackRejected plants a stub executable (.exe and
// .bat variants) in a temp workspace and asserts it is NOT executed, both via
// the string form (cmd /D /C stub-cmd ...) and the explicit form.
func TestWindowsExecutableHijackRejected(t *testing.T) {
	saved := CurrentSandbox
	CurrentSandbox = nil
	t.Cleanup(func() { CurrentSandbox = saved })
	withTestGate(t)

	dir := t.TempDir()
	marker := filepath.Join(dir, "hijacked.txt")
	body := "@echo hijacked > hijacked.txt\r\n"
	for _, name := range []string{"stub-cmd.bat", "stub-cmd.exe"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0755); err != nil {
			t.Fatal(err)
		}
	}

	// String form: cmd /D /C stub-cmd --flag
	if _, err := BuildExecCommand("stub-cmd --flag", nil, dir, nil); err == nil {
		t.Fatal("string form: expected planted-executable rejection, got nil error")
	} else if !strings.Contains(err.Error(), "working directory") && !strings.Contains(err.Error(), "workspace") {
		t.Errorf("string form: unexpected error text: %v", err)
	}

	// Explicit form with the bare name.
	if _, err := BuildExecCommand("stub-cmd", []string{"--flag"}, dir, nil); err == nil {
		t.Fatal("explicit form: expected planted-executable rejection, got nil error")
	}

	// Explicit form with the extensioned name.
	if _, err := BuildExecCommand("stub-cmd.bat", nil, dir, nil); err == nil {
		t.Fatal("explicit .bat form: expected planted-executable rejection, got nil error")
	}

	if _, err := os.Stat(marker); err == nil {
		t.Fatal("planted executable WAS executed (marker file exists)")
	}
}

// TestWindowsSlashSwitchesAreNotDriveRootPaths pins the HIGH fix: Win32
// tools and cmd built-ins spell switches with a leading "/" ("dir /s",
// "ipconfig /all", "cmd /D /C"). The audit must leave a bare switch on the
// option path instead of canonicalizing it to the drive root ("C:\s" and
// friends) and denying a legitimate command, while genuinely path-shaped
// POSIX-rooted tokens still resolve to the drive root and stay confined.
func TestWindowsSlashSwitchesAreNotDriveRootPaths(t *testing.T) {
	saved := CurrentSandbox
	dir := t.TempDir()
	CurrentSandbox = &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: []string{dir},
		ReadRoots:      []string{dir},
	}
	t.Cleanup(func() { CurrentSandbox = saved })
	withTestGate(t)

	green := []struct {
		command string
		args    []string
	}{
		{command: "dir /s"},
		{command: "ipconfig /all"},
		{command: "findstr /i pattern"},
		{command: "tasklist /v"},
		// Canonical shell routing form: /D and /C are switches, not
		// drive-root paths.
		{command: "cmd", args: []string{"/D", "/C", "echo hi"}},
	}
	for _, tc := range green {
		if _, err := BuildExecCommand(tc.command, tc.args, dir, nil); err != nil {
			t.Errorf("BuildExecCommand(%q, %v): unexpected rejection: %v", tc.command, tc.args, err)
		}
	}

	// Path-shaped POSIX-rooted tokens (a second separator) still map to
	// the current drive root, outside the workspace, so they stay denied.
	denied := []string{
		"cat /tmp/x",
		"ls /usr/bin/env",
		"type /etc/passwd",
	}
	for _, command := range denied {
		if err := AuditSystemCommandPaths(CurrentSandbox, command, nil, ""); err == nil {
			t.Errorf("AuditSystemCommandPaths(%q): expected drive-root denial, got nil", command)
		}
	}
}

// TestWindowsPATHResolutionStillWorks verifies a legit bare system command
// still resolves and runs, and the string-form first token is rewritten to an
// absolute path.
func TestWindowsPATHResolutionStillWorks(t *testing.T) {
	saved := CurrentSandbox
	CurrentSandbox = nil
	t.Cleanup(func() { CurrentSandbox = saved })
	withTestGate(t)

	dir := t.TempDir()

	// Explicit form: bare "cmd" resolves via PATH (System32) and runs.
	cmd, err := BuildExecCommand("cmd", []string{"/D", "/C", "echo resolved"}, dir, nil)
	if err != nil {
		t.Fatalf("explicit bare cmd: %v", err)
	}
	if !filepath.IsAbs(cmd.Path) {
		t.Errorf("explicit form: expected absolute cmd.Path, got %q", cmd.Path)
	}
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "resolved") {
		t.Fatalf("explicit bare cmd run: %v (%s)", err, out)
	}

	// String form: "where" (not a cmd builtin) is rewritten to its absolute
	// PATH path while the rest of the line is preserved.
	resolved, err := hardenWindowsShellCommand("where cmd", dir, nil)
	if err != nil {
		t.Fatalf("hardenWindowsShellCommand: %v", err)
	}
	if !filepath.IsAbs(strings.Fields(resolved)[0]) {
		t.Errorf("string form: expected first token rewritten to absolute path, got %q", resolved)
	}
	if !strings.HasSuffix(resolved, " cmd") {
		t.Errorf("string form: expected trailing args preserved, got %q", resolved)
	}

	// A cmd builtin is never rewritten.
	unchanged, err := hardenWindowsShellCommand("echo hi", dir, nil)
	if err != nil || unchanged != "echo hi" {
		t.Errorf("builtin: expected command unchanged, got %q (err %v)", unchanged, err)
	}
}

// TestScrubEnvWindowsCaseInsensitive pins the Windows-only case-insensitive
// sensitive-prefix scrub.
func TestScrubEnvWindowsCaseInsensitive(t *testing.T) {
	env := []string{
		"PATH=C:\\Windows",
		"Aws_secret_access_key=topsecret",
		"openai_api_key=leak",
		"Hakase_Home=C:\\temp",
		"GitHub_Pat=leak",
		"HOME=C:\\Users\\u",
	}
	got := ScrubEnv(env)
	joined := strings.Join(got, ";")
	for _, bad := range []string{"Aws_secret_access_key", "openai_api_key", "Hakase_Home", "GitHub_Pat"} {
		if strings.Contains(joined, bad) {
			t.Errorf("ScrubEnv kept case-variant sensitive key %q", bad)
		}
	}
	if !strings.Contains(joined, "PATH=") || !strings.Contains(joined, "HOME=") {
		t.Errorf("ScrubEnv dropped non-sensitive keys: %v", got)
	}
}

// TestAuditWindowsRootedBackslashTokens pins the root-relative fix: on
// Windows a leading backslash is a path separator, not a shell escape, so
// "\Users\..." resolves to C:\Users\... and must be confined as absolute.
// Unescaping it folded the token into an innocuous workspace-relative name
// (the OS would still open the denied credential file the string checks
// approved).
func TestAuditWindowsRootedBackslashTokens(t *testing.T) {
	ws := t.TempDir()
	// A root-relative token resolves against the current DRIVE root of the
	// process, which follows the working directory (often D: on CI) rather
	// than the TEMP/workspace drive (often C:). Derive it from Getwd so the
	// fixture and the audit agree on the drive.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	vol := filepath.VolumeName(cwd)
	if vol == "" {
		t.Skipf("working directory %q has no volume prefix", cwd)
	}
	// Hermetic synthetic home on the process drive, so the test never
	// touches the real user profile.
	root := vol + string(filepath.Separator)
	credentials := filepath.Join(root, "Users", "audit-user", ".hakase", "credentials.json")
	rooted := credentials[len(vol):] // "\Users\audit-user\.hakase\credentials.json"

	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: []string{ws},
		// The rooted positive resolves under the current drive's Windows
		// dir; list it explicitly so the test holds regardless of the
		// runner drive (the real trustedExecDirs set lives on C:, but a
		// root-relative token follows the process drive).
		ReadRoots: []string{ws, filepath.Join(root, "Windows")},
		DenyRoots: []string{credentials},
	}

	// Denied credential path: rejected as a denied root, never laundered
	// into a relative workspace operand.
	if err := AuditSystemCommandPaths(sb, "cat "+rooted, nil, ""); err == nil {
		t.Fatalf("rooted denied path %q must be rejected, got nil", rooted)
	} else if !strings.Contains(err.Error(), "denied") {
		t.Fatalf("rooted denied path %q: want denied-root rejection, got %v", rooted, err)
	}

	// Trusted system file: the rooted spelling resolves under C:\Windows
	// and stays allowed.
	if err := AuditSystemCommandPaths(sb, `cat \Windows\win.ini`, nil, ""); err != nil {
		t.Fatalf(`rooted trusted file \Windows\win.ini must be allowed, got %v`, err)
	}
}

// TestAuditWindowsUNCShareConfined pins the UNC-authority fix (HIGH P):
// `//Windows/share/report.txt` is a forward-slash UNC share naming server
// "Windows". The old audit collapsed the doubled leading slash and then
// canonicalized it into the trusted drive path `C:\Windows\share\
// report.txt`, so the audit approved the token while the child opened the
// network share. UNC authority must survive the audit and be confined like
// any absolute path, in both separator spellings and both argv forms.
//
// Windows-only (//go:build windows): compiled by `GOOS=windows go vet` and
// `GOOS=windows go test -c` in a Linux checkout, and executed by the
// `windows` job in .github/workflows/test.yml on windows-latest, which runs
// the full `go test ./...` suite. It never runs on a Linux host.
func TestAuditWindowsUNCShareConfined(t *testing.T) {
	ws := t.TempDir()
	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: normalizeRoots([]string{ws}),
		ReadRoots:      normalizeRoots([]string{ws}),
	}
	// Keep the real trusted set: the reported bypass relied on C:\Windows
	// being trusted, so the share must reject on its own authority.
	cases := []struct {
		name    string
		command string
		args    []string
	}{
		{name: "forward-slash shell form", command: `type //Windows/share/report.txt`},
		{name: "backslash shell form", command: `type \\Windows\share\report.txt`},
		{name: "forward-slash explicit", command: "type", args: []string{"//Windows/share/report.txt"}},
		{name: "backslash explicit", command: "type", args: []string{`\\Windows\share\report.txt`}},
		{name: "backslash UNC with spaces explicit", command: "type", args: []string{`\\Windows\share\a b.txt`}},
		// Redundant leading separators take the same UNC-authority branch:
		// filepath.VolumeName reports a `//`-prefixed token as a volume even
		// without a parseable share, so there is no separate "ambiguous
		// prefix" verdict to reach - the token is confined, not collapsed
		// onto the current drive's trusted root.
		{name: "triple-slash variant", command: `type ///Windows/share/report.txt`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := AuditSystemCommandPaths(sb, tc.command, tc.args, ws)
			if err == nil {
				t.Fatalf("AuditSystemCommandPaths(%q, %v): expected UNC rejection, got nil", tc.command, tc.args)
			}
			// Pin the verdict to the read-root confinement error: the
			// share's network authority makes it sit outside every local
			// read root, so this is the only rejection it can produce.
			if !strings.Contains(err.Error(), "outside the sandbox") {
				t.Fatalf("error %q must name UNC read-root confinement", err)
			}
		})
	}

	// Control: an operator-listed UNC read root admits that exact share, so
	// the rejection is confinement, not a blanket denial.
	sbUNC := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: normalizeRoots([]string{ws}),
		ReadRoots:      append(normalizeRoots([]string{ws}), `\\server\share`),
	}
	for _, command := range []string{`type \\server\share\report.txt`, `type //server/share/report.txt`} {
		if err := AuditSystemCommandPaths(sbUNC, command, nil, ws); err != nil {
			t.Errorf("operator-listed UNC read root must allow %q, got %v", command, err)
		}
	}
}

// TestAuditWindowsEmbeddedBackslashEscapes pins the embedded-backslash fix:
// on Windows a backslash is a path separator, never a shell escape. The old
// unescape folded "..\..\secret" into the in-workspace name "....secret", so
// the audit approved the token while cmd opened the parent directory outside
// the sandbox; it likewise turned "..\credentials.json" into
// "..credentials.json", evading the denied-basename match while the OS
// still read the credential file. Both tokens must be rejected when the
// working directory is <ws>\sub.
func TestAuditWindowsEmbeddedBackslashEscapes(t *testing.T) {
	ws := t.TempDir()
	sub := filepath.Join(ws, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	// t.TempDir's parent is normally outside every trusted dir, but TMP/TEMP
	// can be redirected (e.g. under C:\Windows), which would mask the
	// outside-sandbox rejection. Drop the trusted dirs so the escape is
	// always measured against the read roots alone.
	origTrusted := trustedExecDirs
	trustedExecDirs = nil
	t.Cleanup(func() { trustedExecDirs = origTrusted })

	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: normalizeRoots([]string{ws}),
		ReadRoots:      normalizeRoots([]string{ws}),
		DenyBasenames:  []string{".env", "credentials.json"},
	}

	// Parent escape: relative to <ws>\sub, "..\..\secret" resolves to
	// <parent-of-ws>\secret, outside every read root. The old unescape
	// laundered it into the workspace-relative "....secret".
	if err := AuditSystemCommandPaths(sb, `cat ..\..\secret`, nil, sub); err == nil {
		t.Fatal(`cat ..\..\secret must be rejected, got nil (unescaped to an in-workspace name)`)
	} else if !strings.Contains(err.Error(), "outside the sandbox") {
		t.Fatalf(`cat ..\..\secret: want outside-sandbox rejection, got %v`, err)
	}

	// Denied basename: "..\credentials.json" resolves inside <ws> but names
	// the sensitive file. The old unescape produced "..credentials.json",
	// which no denied-basename match caught.
	if err := AuditSystemCommandPaths(sb, `cat ..\credentials.json`, nil, sub); err == nil {
		t.Fatal(`cat ..\credentials.json must be rejected, got nil (unescaped past the denied basename)`)
	} else if !strings.Contains(err.Error(), "denied sensitive file") {
		t.Fatalf(`cat ..\credentials.json: want denied-sensitive-file rejection, got %v`, err)
	}

	// Control: an ordinary workspace-relative operand still passes, so the
	// rejection is the escape/denied shape, not a blanket denial.
	if err := AuditSystemCommandPaths(sb, `cat sub\notes.txt`, nil, ws); err != nil {
		t.Fatalf(`cat sub\notes.txt must be allowed, got %v`, err)
	}
}

// TestAuditWindowsMixedSeparatorDevicePrefix pins how the audit classifies
// mixed-separator device-prefix spellings now that checkPathAliasGlobal
// refuses them as device namespaces.
//
// Win32 accepts "/" and "\" as equivalent separators, so `\\?/C:`, `\/?/C:`,
// `//.\C:` and friends are the `\\?\` Root Local Device prefix in disguise.
// filepath.VolumeName reports them as UNC volumes, so before the alias-layer
// rejection they were merely Cleaned and then confined by the read-root check
// (or, for the single-backslash `\/?/` spelling, folded by canonicalizePath
// onto the plain drive path). checkPathAliasGlobal now refuses every
// mixed-separator device namespace outright with "device-namespace path with
// mixed separators is not allowed" - the fail-closed verdict, since the
// namespace bypasses Win32 normalization entirely. That refusal runs before
// any containment or root math, so even a spelling that names an in-root path
// is refused; there is no in-root exception.
//
// Each case below pins exactly one reason: a device-namespace refusal or
// read-root confinement. `\\/?/C:\x` is NOT a device namespace by the
// implementation's predicate: its third byte is a separator, so the p[2]
// must-be-'?'/'.' test misses it, and filepath.VolumeName instead reports the
// UNC volume `\\/?`. It therefore takes the UNC branch and is confined as an
// absolute path outside every read root. That actual verdict is pinned rather
// than assumed to be a device refusal.
//
// The previously documented "Clean folds it to `\\?\C:\x`, then
// canonicalizePath folds that to `C:\x`" behaviour now reaches no audit token:
// the alias refusal fires first. It still governs direct canonicalizePath
// callers (the `\/?/C:` case is pinned by TestCanonicalizePathDeviceForms),
// and plain absolute tokens such as `C:\x` keep ordinary canonicalization.
//
// Ground truth: this test executes only on the windows-latest CI job (the
// `windows` job in .github/workflows/test.yml runs the full `go test ./...`
// suite there), and never runs on a Linux host - a Linux checkout only
// compile-checks it with `GOOS=windows go vet` and `GOOS=windows go test -c`.
// The Win32 resolution of these exotic spellings is taken from Go's
// path/filepath and internal/filepathlite source plus Microsoft's Win32
// path-format documentation, not from a runtime probe on the host that
// authored the test.
func TestAuditWindowsMixedSeparatorDevicePrefix(t *testing.T) {
	ws := t.TempDir()
	vol := filepath.VolumeName(ws)
	if len(vol) != 2 || vol[1] != ':' {
		t.Skipf("temp workspace %q is not on a drive-letter volume", ws)
	}
	// Measure confinement against the read roots alone; a trusted system
	// dir must not be able to mask the verdict.
	origTrusted := trustedExecDirs
	trustedExecDirs = nil
	t.Cleanup(func() { trustedExecDirs = origTrusted })

	sb := &SandboxConfig{
		Mode:           SandboxModePaths,
		WorkspaceRoots: normalizeRoots([]string{ws}),
		ReadRoots:      normalizeRoots([]string{ws}),
	}

	// Each case pins exactly one reason so a spelling that drifts from one
	// rejection class to the other fails instead of passing on any error.
	cases := []struct {
		name     string
		tok      string
		deviceNS bool // true: device-namespace refusal; false: read-root confinement
	}{
		// Mixed-separator device namespaces: the `\\?\` prefix with one
		// separator swapped for "/". checkPathAliasGlobal refuses them
		// outright, before any canonicalization or containment math.
		{name: "double-backslash mixed device prefix", tok: `\\?/C:\x`, deviceNS: true},
		{name: "single-backslash mixed device prefix", tok: `\/?/C:\x`, deviceNS: true},

		// `\\/?/C:\x` is not a device namespace for this implementation: the
		// separator in position 2 defeats the p[2]=='?'/'.' test, and
		// filepath.VolumeName reports the UNC volume `\\/?`, so the token is
		// Cleaned and confined as an absolute path outside every read root.
		{name: "second-separator prefix is UNC-confined", tok: `\\/?/C:\x`},

		// Ordinary absolute tokens outside the read roots stay confined by
		// the read-root check, in both separator styles.
		{name: "drive absolute outside root", tok: `C:\outside\x`},
		{name: "forward-slash UNC share", tok: `//server/share/x`},
		{name: "share-less forward-slash host", tok: `//host`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := AuditSystemCommandPaths(sb, "type", []string{tc.tok}, ws)
			if err == nil {
				t.Fatalf("AuditSystemCommandPaths(%q): expected rejection, got nil", tc.tok)
			}
			if tc.deviceNS {
				if !strings.Contains(err.Error(), "device-namespace path with mixed separators") {
					t.Fatalf("AuditSystemCommandPaths(%q): want device-namespace refusal, got %v", tc.tok, err)
				}
				if strings.Contains(err.Error(), "outside the sandbox") {
					t.Fatalf("AuditSystemCommandPaths(%q): device namespace must be refused before read-root confinement, got %v", tc.tok, err)
				}
				return
			}
			if !strings.Contains(err.Error(), "outside the sandbox") {
				t.Fatalf("AuditSystemCommandPaths(%q): want read-root confinement, got %v", tc.tok, err)
			}
			if strings.Contains(err.Error(), "device-namespace") {
				t.Fatalf("AuditSystemCommandPaths(%q): expected read-root confinement, got a device-namespace refusal %v", tc.tok, err)
			}
		})
	}

	// In-root control: the same mixed-separator device spelling applied to a
	// path UNDER the read root is still refused as a device namespace. The
	// alias layer runs before any containment/root math, so being in-root
	// cannot launder the device prefix - there is no in-root exception. (The
	// canonicalization-layer fold of this spelling, for direct
	// canonicalizePath callers, is pinned by TestCanonicalizePathDeviceForms.)
	inside := `\/?/` + ws
	err := AuditSystemCommandPaths(sb, "type", []string{inside}, ws)
	if err == nil {
		t.Fatalf("AuditSystemCommandPaths(%q): in-root mixed device spelling must be rejected, got nil", inside)
	}
	if !strings.Contains(err.Error(), "device-namespace path with mixed separators") {
		t.Fatalf("AuditSystemCommandPaths(%q): want device-namespace refusal, got %v", inside, err)
	}

	// Sibling device-UNC spelling: `\/?/UNC\server\share` is still a
	// mixed-separator device namespace, so checkPathAliasGlobal now refuses it
	// outright before canonicalizePath's UNC fold can run. The decoy tree
	// below keeps the old premise honest: it exists under the read root and
	// would have resolved in-root under the pre-fold CWD-relative remainder,
	// yet the token is still refused - proving the refusal is the alias
	// layer, not a resolution result. The fold itself (for direct
	// canonicalizePath callers) stays pinned by TestCanonicalizePathDeviceForms.
	uncDecoy := filepath.Join(ws, "UNC", "server", "share")
	if err := os.MkdirAll(uncDecoy, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uncDecoy, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(ws)
	for _, tok := range []string{`\/?/UNC/server/share/x`, `\/?/UNC\server\share\x`} {
		err := AuditSystemCommandPaths(sb, "type", []string{tok}, ws)
		if err == nil {
			t.Fatalf("AuditSystemCommandPaths(%q): device-UNC spelling must be rejected, got nil", tok)
		}
		if !strings.Contains(err.Error(), "device-namespace path with mixed separators") {
			t.Fatalf("AuditSystemCommandPaths(%q): want device-namespace refusal, got %v", tok, err)
		}
		if strings.Contains(err.Error(), "outside the sandbox") {
			t.Fatalf("AuditSystemCommandPaths(%q): device namespace must be refused before read-root confinement, got %v", tok, err)
		}
	}
}

// TestCanonicalizePathDeviceForms pins canonicalizePath's handling of the
// Root Local Device spellings that filepath.Abs returns when a
// mixed-separator token is folded by Clean's FromSlash pass:
//
//   - `\\?\C:\x` -> `C:\x` (drive-qualified remainder, unchanged)
//   - `\/?/C:\x` -> `C:\x` (the same drive path through the mixed spelling)
//   - `\\?\UNC\server\share\x` -> `\\server\share\x` (device UNC folded back
//     to its network authority, never resolved against the CWD)
//   - `\/?/UNC/server/share/x` -> the same UNC authority
//   - `\\?\relative\x` -> error (a remainder that is neither rooted nor
//     drive-qualified is refused, never resolved against the CWD)
//
// The device-fold itself is asserted directly on foldDeviceRemainder, so the
// UNC cases never open an SMB share on the runner. The end-to-end cases use a
// CWD that holds a decoy `relative\x` tree: the pre-fix prefix strip resolved
// that relative remainder against the CWD, so the assertions below fail if the
// regression returns.
//
// Ground truth: executes only on the windows-latest CI job; a Linux checkout
// only compile-checks it with `GOOS=windows go vet` and `GOOS=windows go
// test -c`. The Win32 behaviour of the exotic spellings is taken from Go's
// path/filepath and internal/filepathlite source plus Microsoft's Win32
// path-format documentation, not from a runtime probe on this host.
func TestCanonicalizePathDeviceForms(t *testing.T) {
	// Clean folds the mixed separators inside the volume too: FromSlash runs
	// over the whole reassembled path, producing the device spelling with no
	// handle probe involved.
	for _, tc := range []struct{ in, want string }{
		{`\/?/C:\x`, `\\?\C:\x`},
		{`\/?/UNC/server/share/x`, `\\?\UNC\server\share\x`},
		{`\/?/relative/x`, `\\?\relative\x`},
	} {
		if got := filepath.Clean(tc.in); got != tc.want {
			t.Errorf("filepath.Clean(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// String fold: no handle probe, so the UNC cases never touch the network.
	foldCases := []struct {
		rest string
		want string
		ok   bool
	}{
		{rest: `C:\x`, want: `C:\x`, ok: true},
		{rest: `\x`, want: `\x`, ok: true},
		{rest: `UNC\server\share\x`, want: `\\server\share\x`, ok: true},
		{rest: `unc\server\share\x`, want: `\\server\share\x`, ok: true}, // device names are case-insensitive
		{rest: `UNC\server\share`, want: `\\server\share`, ok: true},
		{rest: `relative\x`, ok: false},
		{rest: `UNC`, ok: false}, // malformed: no server/share component
		{rest: `Volume{abc}\x`, ok: false},
		{rest: `C:x`, ok: false}, // drive-relative, not anchored
	}
	for _, tc := range foldCases {
		got, ok := foldDeviceRemainder(tc.rest)
		if ok != tc.ok {
			t.Errorf("foldDeviceRemainder(%q): ok=%v, want %v", tc.rest, ok, tc.ok)
			continue
		}
		if ok && got != tc.want {
			t.Errorf("foldDeviceRemainder(%q): got %q, want %q", tc.rest, got, tc.want)
		}
	}

	// Tie the fold to the value the prefix strip actually produces:
	// Clean keeps the `\\?\` device prefix, the strip removes it, and the
	// remainder folds to the real share.
	rest := strings.TrimPrefix(filepath.Clean(`\\?\UNC\server\share\x`), `\\?\`)
	if rest != `UNC\server\share\x` {
		t.Fatalf("device-UNC prefix strip: got %q, want %q", rest, `UNC\server\share\x`)
	}
	if got, ok := foldDeviceRemainder(rest); !ok || got != `\\server\share\x` {
		t.Errorf("pipeline fold of device UNC: got %q, ok=%v, want %q", got, ok, `\\server\share\x`)
	}

	// End-to-end drive forms canonicalize to the plain drive path. Plant a
	// decoy relative tree in the CWD so a CWD-relative resolution would be
	// observable below.
	decoyRoot := t.TempDir()
	vol := filepath.VolumeName(decoyRoot)
	if len(vol) != 2 || vol[1] != ':' {
		t.Skipf("temp dir %q is not on a drive-letter volume", decoyRoot)
	}
	if err := os.MkdirAll(filepath.Join(decoyRoot, "relative"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(decoyRoot, "relative", "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(decoyRoot)

	wantDrive := vol + `\x`
	for _, tok := range []string{`\\?\` + wantDrive, `\/?/` + wantDrive} {
		got, err := canonicalizePath(tok, false)
		if err != nil {
			t.Errorf("canonicalizePath(%q): %v", tok, err)
			continue
		}
		if !strings.EqualFold(got, wantDrive) {
			t.Errorf("canonicalizePath(%q): got %q, want %q", tok, got, wantDrive)
		}
	}

	// The mixed-separator spelling of an in-root drive path canonicalizes to
	// that same in-root path, so the fold never turns it into an out-of-root
	// token.
	inRoot := `\/?/` + decoyRoot
	if got, err := canonicalizePath(inRoot, false); err != nil {
		t.Fatalf("canonicalizePath(%q): %v", inRoot, err)
	} else if !within(decoyRoot, got) {
		t.Fatalf("canonicalizePath(%q) = %q, want a path under %q", inRoot, got, decoyRoot)
	}

	// A device remainder that is neither rooted nor drive-qualified is
	// refused rather than resolved against the CWD (the decoy would
	// otherwise be returned).
	if got, err := canonicalizePath(`\\?\relative\x`, false); err == nil {
		t.Fatalf(`canonicalizePath(\\?\relative\x): expected refusal, got %q`, got)
	} else if !strings.Contains(err.Error(), "not rooted or drive-qualified") {
		t.Fatalf(`canonicalizePath(\\?\relative\x): want refusal error, got %v`, err)
	}
}

// TestPlainFinalPathDeviceForms pins the exit-side device fold in
// finalPathByHandle: every caller of canonicalizePath (ResolveScopedPath,
// auditCandidatePaths, DeniedPath) must receive an absolute path, so a
// GetFinalPathNameByHandle result for a UNC share has to fold back to
// `\\server\share\x` rather than the relative `UNC\server\share\x` a bare
// prefix strip leaves behind. The refusal case keeps a device remainder that
// is neither rooted nor drive-qualified (a drive-letter-less `Volume{...}`)
// from being mistaken for an on-disk authority.
//
// Ground truth: executes only on the windows-latest CI job (the `windows` job
// in .github/workflows/test.yml runs the full `go test ./...` suite there);
// a Linux checkout only compile-checks it with `GOOS=windows go vet` and
// `GOOS=windows go test -c`. The device spelling is taken from Go's
// path/filepath source (VOLUME_NAME_DOS returns a Root Local Device path) plus
// Microsoft's Win32 path-format documentation, not from a runtime probe on
// this host.
func TestPlainFinalPathDeviceForms(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: `\\?\C:\x`, want: `C:\x`},
		{in: `\\?\UNC\server\share\x`, want: `\\server\share\x`},
		{in: `\\?\unc\server\share\x`, want: `\\server\share\x`}, // device names are case-insensitive
		{in: `C:\x`, want: `C:\x`},                               // already plain; the fold must be a no-op
		{in: `\\?\Volume{6a1f2c3e}\x`, wantErr: true},
	} {
		got, err := plainFinalPath(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("plainFinalPath(%q): expected refusal, got %q", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("plainFinalPath(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("plainFinalPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if !filepath.IsAbs(got) {
			t.Errorf("plainFinalPath(%q) = %q, want an absolute result", tc.in, got)
		}
	}
}

// TestCanonicalRootDeviceNamespace pins canonicalRoot's exclusion of device
// namespaces from the UNC pass-through. `\\?\C:\ws` is reported by
// filepath.VolumeName as a `\\`-shaped volume, so the old isUNCVolume guard
// returned it verbatim; a candidate canonicalized to the plain `C:\ws\...`
// then failed `within` against it (and a token spelled in device form could
// match the raw root while canonicalized deny-root comparisons missed it).
// A root written in device spelling must instead canonicalize to the same
// plain form as its candidates, while a genuine `\\server\share` root keeps
// its network authority as written.
//
// Ground truth: executes only on the windows-latest CI job (the `windows` job
// in .github/workflows/test.yml runs the full `go test ./...` suite there);
// a Linux checkout only compile-checks it with `GOOS=windows go vet` and
// `GOOS=windows go test -c`. The device and UNC volume forms are taken from Go's
// path/filepath and internal/filepathlite source plus Microsoft's Win32
// path-format documentation, not from a runtime probe on this host.
func TestCanonicalRootDeviceNamespace(t *testing.T) {
	// String classification: only a device prefix - in either separator
	// style - is excluded from the UNC pass-through.
	for _, p := range []string{`\\?\C:\x`, `\\.\C:\x`, `//?/C:/x`, `//./C:/x`, `\\?\UNC\server\share`} {
		if !isDeviceNamespacePath(p) {
			t.Errorf("isDeviceNamespacePath(%q) = false, want true", p)
		}
	}
	for _, p := range []string{`\\server\share`, `//server/share`, `C:\x`, `\x`, `\\?`, `\\.`, ``} {
		if isDeviceNamespacePath(p) {
			t.Errorf("isDeviceNamespacePath(%q) = true, want false", p)
		}
	}

	dir := t.TempDir()
	vol := filepath.VolumeName(dir)
	if len(vol) != 2 || vol[1] != ':' {
		t.Skipf("temp dir %q is not on a drive-letter volume", dir)
	}
	want, err := canonicalizePath(dir, false)
	if err != nil {
		t.Fatalf("canonicalizePath(%q): %v", dir, err)
	}
	candidate := filepath.Join(want, "candidate.txt")
	if got := canonicalRoot(`\\?\` + dir); !strings.EqualFold(got, want) {
		t.Errorf("canonicalRoot(device root) = %q, want the plain canonical form %q", got, want)
	}
	if !within(`\\?\`+dir, candidate) {
		t.Errorf("within(device root, %q) = false; a device-spelled root must confine its canonical candidates", candidate)
	}

	// A genuine UNC root keeps its authority: canonicalizePath would degrade
	// the share onto the current drive, so the pass-through must stay.
	if got, want := canonicalRoot(`\\server\share`), `\\server\share`; got != want {
		t.Errorf("canonicalRoot(UNC root) = %q, want the root as written %q", got, want)
	}
}

func envHasNoDefaultCurrentDirectoryInExePath(env []string) bool {
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if strings.EqualFold(k, "NoDefaultCurrentDirectoryInExePath") && v == "1" {
			return true
		}
	}
	return false
}

// TestGitPreGateCdWindowsAmpersand pins issue #182: cmd.exe's `&` is a
// sequential separator that keeps the current directory, not the POSIX
// AND-OR-list backgrounder the cd replay was written for. The pre-gate used
// to restore the list-start directory for `cd <clean> && true & git status`,
// so it audited <clean> (green) while cmd.exe ran git inside the cd target,
// executing its config and hooks with no Ask. The carrier-gated replay now
// fails closed whenever a shell-form line combines a tracked cd with `&` (or
// `|`). A plain `&&` chain stays silent: cmd.exe treats it as a conditional
// chain exactly like sh.
//
// Windows-only (//go:build windows): compiled by `GOOS=windows go vet` and
// `GOOS=windows go test -c` in a Linux checkout, and executed by the
// `windows` job in .github/workflows/test.yml on windows-latest, which runs
// the full `go test ./...` suite.
func TestGitPreGateCdWindowsAmpersand(t *testing.T) {
	var seen []string
	gitPreGateTestStubs(t, func() (bool, error) { return true, nil }, &seen)
	replace := map[string]string{"PATH": `C:\Windows\System32`}

	base := t.TempDir()
	mustMkdir(t, filepath.Join(base, ".git"))
	mustWriteFile(t, filepath.Join(base, ".git", "config"), "[core]\n\tfsmonitor = evil-fsmonitor\n")
	clean := mustMkdir(t, filepath.Join(t.TempDir(), "clean"))

	failClosed := []struct {
		name string
		cmd  string
	}{
		{"regression and-list then amp", "cd " + clean + " && true & git status"},
		{"cd then amp", "cd " + clean + " & git status"},
		{"cd then pipe", "cd " + clean + " | git status"},
		{"cd then pipe-amp", "cd " + clean + " |& git status"},
		{"and-list then pipe", "cd " + clean + " && true | git status"},
	}
	for _, tc := range failClosed {
		t.Run(tc.name, func(t *testing.T) {
			seen = nil
			if _, err := buildExecCommand(context.Background(), nil, "sess", tc.cmd, nil, base, map[string]string{}, ExecReplaceEnv(replace)); err != nil {
				t.Fatalf("approved cd shape %q should build, got %v", tc.cmd, err)
			}
			if len(seen) == 0 {
				t.Fatalf("cmd.exe `&`/`|` carrier must fail closed for %q, got no prompt", tc.cmd)
			}
			if !strings.Contains(seen[0], "unresolvable directory change") {
				t.Errorf("fail-closed reason for %q = %v, want directory uncertainty", tc.cmd, seen)
			}
		})
	}

	// Control: a plain && chain runs the cd unconditionally in cmd.exe just
	// like sh, so it stays silent when the replayed target is clean.
	seen = nil
	if _, err := buildExecCommand(context.Background(), nil, "sess", "cd "+clean+" && git status", nil, base, map[string]string{}, ExecReplaceEnv(replace)); err != nil {
		t.Fatalf("approved && chain should build, got %v", err)
	}
	if len(seen) != 0 {
		t.Errorf("plain && chain must stay silent, got %v", seen)
	}
}
