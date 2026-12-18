//go:build windows

package sandbox

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stubWindowsSlashDriveRootLstat replaces the drive-root existence probe
// seam for the duration of the test. Tests stay hermetic: no file is ever
// planted at a drive root.
func stubWindowsSlashDriveRootLstat(t *testing.T, fn func(string) (os.FileInfo, error)) {
	t.Helper()
	orig := windowsDriveRootLstat
	windowsDriveRootLstat = fn
	t.Cleanup(func() { windowsDriveRootLstat = orig })
}

// TestAuditWindowsSlashTokenDriveRootShadow pins the dual-interpretation
// probe for switch-shaped Windows "/" tokens: a drive-root path that
// exists and is not admitted by the sandbox denies, genuine switches whose
// drive-root candidate does not exist stay green, an admitted existing
// candidate allows and still audits the relative interpretation, and
// every probe uncertainty fails closed.
//
// Windows-only (//go:build windows): compiled by `GOOS=windows go vet` and
// `GOOS=windows go test -c` in a Linux checkout, and executed by the
// `windows` job in .github/workflows/test.yml on windows-latest.
func TestAuditWindowsSlashTokenDriveRootShadow(t *testing.T) {
	ws := t.TempDir()
	vol := filepath.VolumeName(ws)
	if len(vol) != 2 || vol[1] != ':' {
		t.Skipf("temp workspace %q is not on a drive-letter volume", ws)
	}
	rootPath := func(word string) string { return vol + `\` + word }

	// A real FileInfo to stand in for the existing drive-root entry; its
	// type (file or dir) is not itself a verdict.
	existsFile := filepath.Join(t.TempDir(), "exists")
	mustWriteFile(t, existsFile, "x")
	existsFI, err := os.Stat(existsFile)
	if err != nil {
		t.Fatal(err)
	}

	withTestGate(t)

	t.Run("existing out-of-scope candidate denies", func(t *testing.T) {
		sb := &SandboxConfig{
			Mode:           SandboxModePaths,
			WorkspaceRoots: normalizeRoots([]string{ws}),
			ReadRoots:      normalizeRoots([]string{ws}),
		}
		stubWindowsSlashDriveRootLstat(t, func(candidate string) (os.FileInfo, error) {
			if strings.EqualFold(candidate, rootPath("Users")) {
				return existsFI, nil
			}
			return nil, fs.ErrNotExist
		})

		saved := CurrentSandbox
		CurrentSandbox = sb
		t.Cleanup(func() { CurrentSandbox = saved })

		cases := []struct {
			name     string
			command  string
			args     []string
			useBuild bool
		}{
			{name: "explicit argv", command: "type", args: []string{"/Users"}},
			{name: "explicit argv BuildExecCommand", command: "type", args: []string{"/Users"}, useBuild: true},
			{name: "shell form", command: "type /Users"},
			{name: "redirect form", command: "type out > /Users"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var err error
				if tc.useBuild {
					_, err = BuildExecCommand(tc.command, tc.args, ws, nil)
				} else {
					err = AuditSystemCommandPaths(sb, tc.command, tc.args, ws)
				}
				if err == nil {
					t.Fatalf("expected drive-root shadow denial, got nil")
				}
				if !strings.Contains(err.Error(), "outside the sandbox") {
					t.Fatalf("want outside-sandbox rejection, got %v", err)
				}
			})
		}
	})

	t.Run("deny root wins over admitting read root", func(t *testing.T) {
		// The probe reuses auditCandidatePaths' established phrasing,
		// "resolves into a denied sandbox root" (wrapped with the
		// drive-rooted candidate), rather than ResolveScopedPath's
		// "is in a denied root". Use a drive-root directory that is not an
		// ancestor of the temp workspace: Windows runners put t.TempDir()
		// under C:\Users, so a C:\Users deny root would reject the working
		// directory in ResolveScopedPath before the probe ever runs.
		deniedRoot := rootPath("ProgramData")
		sb := &SandboxConfig{
			Mode:           SandboxModePaths,
			WorkspaceRoots: normalizeRoots([]string{ws}),
			ReadRoots:      normalizeRoots([]string{ws, deniedRoot}),
			DenyRoots:      normalizeRoots([]string{deniedRoot}),
		}
		stubWindowsSlashDriveRootLstat(t, func(candidate string) (os.FileInfo, error) {
			if strings.EqualFold(candidate, deniedRoot) {
				return existsFI, nil
			}
			return nil, fs.ErrNotExist
		})
		err := AuditSystemCommandPaths(sb, "type", []string{"/ProgramData"}, ws)
		if err == nil {
			t.Fatal("expected deny-root rejection, got nil")
		}
		if !strings.Contains(err.Error(), "denied sandbox root") {
			t.Fatalf("want denied-sandbox-root rejection, got %v", err)
		}
		if strings.Contains(err.Error(), "is in a denied root") {
			t.Fatalf("denial came from the working-dir path check, not the drive-root probe: %v", err)
		}
	})

	t.Run("absent drive-root candidate keeps switch forms green", func(t *testing.T) {
		sb := &SandboxConfig{
			Mode:           SandboxModePaths,
			WorkspaceRoots: normalizeRoots([]string{ws}),
			ReadRoots:      normalizeRoots([]string{ws}),
		}
		seen := map[string]bool{}
		stubWindowsSlashDriveRootLstat(t, func(candidate string) (os.FileInfo, error) {
			seen[strings.ToLower(candidate)] = true
			return nil, fs.ErrNotExist
		})
		cases := []struct {
			command string
			args    []string
		}{
			{command: "dir /s"},
			{command: "ipconfig /all"},
			{command: "findstr /i pattern"},
			{command: "tasklist /v"},
			{command: "cmd", args: []string{"/D", "/C", "echo hi"}},
		}
		for _, tc := range cases {
			if err := AuditSystemCommandPaths(sb, tc.command, tc.args, ws); err != nil {
				t.Errorf("AuditSystemCommandPaths(%q, %v): unexpected rejection: %v", tc.command, tc.args, err)
			}
		}
		for _, word := range []string{"s", "all", "i", "v", "D", "C"} {
			if !seen[strings.ToLower(rootPath(word))] {
				t.Errorf("probe never queried drive-root candidate for /%s", word)
			}
		}
	})

	t.Run("admitted existing candidate allows", func(t *testing.T) {
		sb := &SandboxConfig{
			Mode:           SandboxModePaths,
			WorkspaceRoots: normalizeRoots([]string{ws}),
			ReadRoots:      normalizeRoots([]string{ws, rootPath("Windows")}),
		}
		stubWindowsSlashDriveRootLstat(t, func(candidate string) (os.FileInfo, error) {
			if strings.EqualFold(candidate, rootPath("Windows")) {
				return existsFI, nil
			}
			return nil, fs.ErrNotExist
		})
		if err := AuditSystemCommandPaths(sb, "type /Windows", nil, ws); err != nil {
			t.Fatalf("admitted drive-root candidate must allow, got %v", err)
		}
	})

	t.Run("absent candidate falls through to relative audit", func(t *testing.T) {
		rel := filepath.Join(ws, "Users")
		mustMkdir(t, rel)
		sb := &SandboxConfig{
			Mode:           SandboxModePaths,
			WorkspaceRoots: normalizeRoots([]string{ws}),
			ReadRoots:      normalizeRoots([]string{ws}),
			DenyRoots:      normalizeRoots([]string{rel}),
		}
		stubWindowsSlashDriveRootLstat(t, func(string) (os.FileInfo, error) {
			return nil, fs.ErrNotExist
		})
		err := AuditSystemCommandPaths(sb, "type", []string{"/Users"}, ws)
		if err == nil {
			t.Fatal("relative interpretation under deny root must deny, got nil")
		}
		if !strings.Contains(err.Error(), "denied sandbox root") {
			t.Fatalf("want relative-branch denial, got %v", err)
		}
	})

	t.Run("colon switch with absent pre-colon base stays green", func(t *testing.T) {
		sb := &SandboxConfig{
			Mode:           SandboxModePaths,
			WorkspaceRoots: normalizeRoots([]string{ws}),
			ReadRoots:      normalizeRoots([]string{ws}),
		}
		var probed []string
		stubWindowsSlashDriveRootLstat(t, func(candidate string) (os.FileInfo, error) {
			probed = append(probed, candidate)
			return nil, fs.ErrNotExist
		})
		if err := AuditSystemCommandPaths(sb, "robocopy", []string{"/R:3"}, ws); err != nil {
			t.Fatalf("colon switch with absent pre-colon base must stay green, got %v", err)
		}
		wantProbe := rootPath("R")
		found := false
		for _, candidate := range probed {
			if strings.EqualFold(candidate, wantProbe) {
				found = true
			}
			if strings.EqualFold(candidate, rootPath("R:3")) {
				t.Errorf("probe must check the pre-colon base %q, not the stream spelling %q", wantProbe, candidate)
			}
		}
		if !found {
			t.Errorf("probe never queried pre-colon base %q (queried %v)", wantProbe, probed)
		}
	})

	t.Run("colon switch with existing out-of-scope pre-colon base denies", func(t *testing.T) {
		sb := &SandboxConfig{
			Mode:           SandboxModePaths,
			WorkspaceRoots: normalizeRoots([]string{ws}),
			ReadRoots:      normalizeRoots([]string{ws}),
		}
		stubWindowsSlashDriveRootLstat(t, func(candidate string) (os.FileInfo, error) {
			if strings.EqualFold(candidate, rootPath("R")) {
				return existsFI, nil
			}
			return nil, fs.ErrNotExist
		})
		err := AuditSystemCommandPaths(sb, "robocopy", []string{"/R:3"}, ws)
		if err == nil {
			t.Fatal("existing out-of-scope pre-colon base must deny a colon-bearing token, got nil")
		}
		if !strings.Contains(err.Error(), "outside the sandbox") {
			t.Fatalf("want outside-sandbox rejection for pre-colon base, got %v", err)
		}
		if !strings.Contains(err.Error(), "whose drive-rooted Windows path") {
			t.Fatalf("denial should come from the drive-root probe wrapping the pre-colon base, got %v", err)
		}
	})

	t.Run("stat error fails closed", func(t *testing.T) {
		sb := &SandboxConfig{
			Mode:           SandboxModePaths,
			WorkspaceRoots: normalizeRoots([]string{ws}),
			ReadRoots:      normalizeRoots([]string{ws}),
		}
		stubWindowsSlashDriveRootLstat(t, func(string) (os.FileInfo, error) {
			return nil, fs.ErrPermission
		})
		err := AuditSystemCommandPaths(sb, "type", []string{"/Users"}, ws)
		if err == nil {
			t.Fatal("non-ErrNotExist probe error must fail closed, got nil")
		}
		if !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("want wrapped permission error, got %v", err)
		}
	})

	t.Run("undeterminable drive root fails closed", func(t *testing.T) {
		const uncBase = `\\server\share\ws`
		sb := &SandboxConfig{
			Mode:           SandboxModePaths,
			WorkspaceRoots: []string{uncBase},
		}
		stubWindowsSlashDriveRootLstat(t, func(string) (os.FileInfo, error) {
			t.Error("probe must not Lstat when the drive root cannot be determined")
			return nil, fs.ErrNotExist
		})
		// Audit the switch-shaped token directly with the UNC base: going
		// through AuditSystemCommandPaths would audit the relative command
		// token ("type") first and reject it outside the empty read-root set
		// before the probe's fail-closed branch is reached.
		err := auditPathTokenScoped(sb, "/Users", uncBase, true, false)
		if err == nil {
			t.Fatal("UNC base must fail closed for a switch-shaped token, got nil")
		}
		if !strings.Contains(err.Error(), "drive root cannot be determined") {
			t.Fatalf("want undeterminable-drive-root error, got %v", err)
		}
	})
}
