package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestApprovalModeValidate pins strict mode validation at load.
func TestApprovalModeValidate(t *testing.T) {
	for _, mode := range []string{"", "interactive", "deny", "allow"} {
		if err := (ApprovalConfig{Mode: mode}.Validate()); err != nil {
			t.Errorf("mode %q: %v, want nil", mode, err)
		}
	}
	if err := (ApprovalConfig{Mode: "sometimes"}.Validate()); err == nil {
		t.Error("mode sometimes: nil error, want error")
	}
}

// TestLoadConfigRejectsBadApprovalMode pins fail-loud startup on a typo.
func TestLoadConfigRejectsBadApprovalMode(t *testing.T) {
	path := writeTempConfig(t, `{"approval": {"mode": "permissive"}}`)
	if _, err := LoadConfig(path); err == nil {
		t.Error("LoadConfig accepted approval.mode=permissive, want error")
	}
}

// TestPermissionsEnabledDefault pins loading enabled by default.
func TestPermissionsEnabledDefault(t *testing.T) {
	var c PermissionsConfig
	if !c.LoadEnabled() {
		t.Error("zero PermissionsConfig disabled, want enabled")
	}
	f := false
	c.Enabled = &f
	if c.LoadEnabled() {
		t.Error("explicit false enabled, want disabled")
	}
}

// TestPermissionsEnvOverrides pins the plumbing env vars.
func TestPermissionsEnvOverrides(t *testing.T) {
	path := writeTempConfig(t, `{}`)
	t.Setenv("HAKASE_PERMISSIONS_ENABLED", "false")
	t.Setenv("HAKASE_PERMISSIONS_ENTERPRISE_PATH", filepath.Join("x", "ent.json"))
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Permissions.LoadEnabled() {
		t.Error("HAKASE_PERMISSIONS_ENABLED=false ignored")
	}
	if cfg.Permissions.EnterprisePath != filepath.Join("x", "ent.json") {
		t.Errorf("enterprise path = %q, want override", cfg.Permissions.EnterprisePath)
	}
}

func skipNonPOSIXConfigPerms(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file permission bits are not enforceable on Windows")
	}
}

// LoadConfig tightens an existing user-level <HAKASE_HOME>/config.json before
// loading it, while leaving a project-scoped config.json mode untouched.
func TestLoadConfigTightensOnlyUserConfigMode(t *testing.T) {
	skipNonPOSIXConfigPerms(t)
	t.Setenv("HAKASE_TTS_ENABLED", "")
	t.Setenv("HAKASE_TELEGRAM_TTS_ENABLED", "")

	home := t.TempDir()
	t.Setenv("HAKASE_HOME", home)
	userCfg := filepath.Join(home, "config.json")
	if err := os.WriteFile(userCfg, []byte(`{"provider":"gemini"}`), 0o644); err != nil {
		t.Fatalf("write user config: %v", err)
	}
	if err := os.Chmod(userCfg, 0o644); err != nil {
		t.Fatalf("chmod user config: %v", err)
	}
	if _, err := LoadConfig(userCfg); err != nil {
		t.Fatalf("LoadConfig(user): %v", err)
	}
	info, err := os.Stat(userCfg)
	if err != nil {
		t.Fatalf("stat user config: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("user config mode after LoadConfig = %04o, want 0600", perm)
	}

	// A project-scoped path (not under HAKASE_HOME) must keep its mode on load.
	projCfg := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(projCfg, []byte(`{"provider":"gemini"}`), 0o644); err != nil {
		t.Fatalf("write project config: %v", err)
	}
	if err := os.Chmod(projCfg, 0o644); err != nil {
		t.Fatalf("chmod project config: %v", err)
	}
	if _, err := LoadConfig(projCfg); err != nil {
		t.Fatalf("LoadConfig(project): %v", err)
	}
	info, err = os.Stat(projCfg)
	if err != nil {
		t.Fatalf("stat project config: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o644 {
		t.Errorf("project config mode after LoadConfig = %04o, want unchanged 0644", perm)
	}
}
