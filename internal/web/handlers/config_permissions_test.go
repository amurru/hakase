package handlers

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// skipNonPOSIXPermissions skips assertions on Unix permission-bit enforcement,
// which Windows does not provide (chmod leaves the reported mode effectively
// open there).
func skipNonPOSIXPermissions(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file permission bits are not enforceable on Windows")
	}
}

func configFilePerm(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Mode().Perm()
}

// isolateConfigTestEnv pins HOME and clears inherited TTS overrides that could
// otherwise change LoadConfig validation for GET /api/config tests.
func isolateConfigTestEnv(t *testing.T) {
	t.Helper()
	isolateHome(t)
	t.Setenv("HAKASE_TTS_ENABLED", "")
	t.Setenv("HAKASE_TELEGRAM_TTS_ENABLED", "")
}

// A PUT save writes config.json (which carries provider/channel secrets) with
// 0600 even when the existing file was 0644, and uses a unique temp file
// rather than reusing a stale fixed-name config.json.tmp.
func TestUpdateConfigSaveTightensFileModeTo0600(t *testing.T) {
	skipNonPOSIXPermissions(t)
	isolateConfigTestEnv(t)
	t.Setenv("HAKASE_HOME", t.TempDir())
	path := writeTestConfig(t, `{"provider":"gemini"}`)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("chmod existing config 0644: %v", err)
	}
	staleTmp := path + ".tmp"
	if err := os.WriteFile(staleTmp, []byte("stale"), 0o644); err != nil {
		t.Fatalf("write stale tmp: %v", err)
	}
	if err := os.Chmod(staleTmp, 0o644); err != nil {
		t.Fatalf("chmod stale tmp 0644: %v", err)
	}
	setTestConfigPath(t, path)

	rec := putConfigBody(t, `{"provider":"gemini"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/config = %d: %s", rec.Code, rec.Body.String())
	}
	if perm := configFilePerm(t, path); perm != 0o600 {
		t.Errorf("config file mode after PUT = %04o, want 0600", perm)
	}
	if data, err := os.ReadFile(staleTmp); err != nil || string(data) != "stale" {
		t.Errorf("stale fixed-name temp file was reused (err=%v data=%q), want untouched", err, data)
	}
	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*"))
	if err != nil {
		t.Fatalf("glob temp files: %v", err)
	}
	if len(leftovers) != 0 {
		t.Errorf("leftover unique temp files after atomic rename: %v", leftovers)
	}
}

// Loading the user-level <HAKASE_HOME>/config.json tightens a pre-existing
// loose mode to 0600.
func TestGetConfigTightensUserConfigMode(t *testing.T) {
	skipNonPOSIXPermissions(t)
	isolateConfigTestEnv(t)
	home := t.TempDir()
	t.Setenv("HAKASE_HOME", home)
	path := filepath.Join(home, "config.json")
	if err := os.WriteFile(path, []byte(`{"provider":"gemini"}`), 0o644); err != nil {
		t.Fatalf("write user config: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("chmod user config 0644: %v", err)
	}
	setTestConfigPath(t, path)

	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	rec := httptest.NewRecorder()
	(&ConfigAPI{}).GetConfig(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/config = %d: %s", rec.Code, rec.Body.String())
	}
	if perm := configFilePerm(t, path); perm != 0o600 {
		t.Errorf("user config file mode after GET = %04o, want 0600", perm)
	}
}

// A project-scoped config.json (not <HAKASE_HOME>/config.json) is not chmod'd
// on load because it may be a checked-in repository file.
func TestGetConfigLeavesProjectConfigModeOnLoad(t *testing.T) {
	skipNonPOSIXPermissions(t)
	isolateConfigTestEnv(t)
	t.Setenv("HAKASE_HOME", t.TempDir())
	projDir := t.TempDir()
	path := filepath.Join(projDir, "config.json")
	if err := os.WriteFile(path, []byte(`{"provider":"gemini"}`), 0o644); err != nil {
		t.Fatalf("write project config: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("chmod project config 0644: %v", err)
	}
	setTestConfigPath(t, path)

	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	rec := httptest.NewRecorder()
	(&ConfigAPI{}).GetConfig(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/config = %d: %s", rec.Code, rec.Body.String())
	}
	if perm := configFilePerm(t, path); perm != 0o644 {
		t.Errorf("project config file mode after GET = %04o, want unchanged 0644", perm)
	}
}
