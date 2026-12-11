package agent

import (
	"context"
	"testing"
	"time"

	"amurru/hakase/internal/config"
	"amurru/hakase/internal/permissions"
)

// TestApproveExecModeDeny pins approval.mode=deny auto-denying without
// touching a gate (works headless: rt is nil here).
func TestApproveExecModeDeny(t *testing.T) {
	savedDeps, savedRt := deps, rt
	deps = &Deps{ApprovalCfg: config.ApprovalConfig{Mode: "deny"}}
	rt = nil
	t.Cleanup(func() { deps, rt = savedDeps, savedRt })

	approved, err := ApproveExec(context.Background(), ApprovalRequest{
		Tool: "system_exec", Command: "ls", ExpiresAt: time.Now().Add(time.Minute),
	})
	if approved {
		t.Error("ApproveExec = true under mode=deny, want false")
	}
	if err == nil {
		t.Error("ApproveExec err = nil under mode=deny, want error")
	}
}

// TestApproveExecModeAllow pins approval.mode=allow auto-approving without
// blocking on a gate (works headless: rt is nil here).
func TestApproveExecModeAllow(t *testing.T) {
	savedDeps, savedRt := deps, rt
	deps = &Deps{ApprovalCfg: config.ApprovalConfig{Mode: "allow"}}
	rt = nil
	t.Cleanup(func() { deps, rt = savedDeps, savedRt })

	approved, err := ApproveExec(context.Background(), ApprovalRequest{
		Tool: "system_exec", Command: "ls", ExpiresAt: time.Now().Add(time.Minute),
	})
	if !approved || err != nil {
		t.Errorf("ApproveExec = %v/%v under mode=allow, want true/nil", approved, err)
	}
}

// TestApproveExecModeAllowRespectsDisableBypass pins enterprise
// disable_bypass neutralizing mode=allow back to interactive (fail-closed
// headless here: no gate wired, so it must deny, not auto-approve).
func TestApproveExecModeAllowRespectsDisableBypass(t *testing.T) {
	savedDeps, savedRt := deps, rt
	deps = &Deps{ApprovalCfg: config.ApprovalConfig{Mode: "allow"}}
	rt = nil
	t.Cleanup(func() { deps, rt = savedDeps, savedRt })

	lp, err := permissions.Compile(permissions.Policy{})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	permissions.InstallLayered(&permissions.LayeredPolicy{
		Policy:     lp,
		Enterprise: permissions.EnterprisePolicy{DisableBypass: true},
	})
	t.Cleanup(func() { permissions.InstallLayered(nil) })

	approved, err := ApproveExec(context.Background(), ApprovalRequest{
		Tool: "system_exec", Command: "ls", ExpiresAt: time.Now().Add(time.Minute),
	})
	if approved || err == nil {
		t.Errorf("ApproveExec = %v/%v under disable_bypass, want false/error", approved, err)
	}
}

// TestSetHeadlessGateConfigWiresModes pins that the headless bootstrap
// (CLI cron, sleep, skill evolve) applies the configured approval/clarify
// settings to ApproveExec: allow auto-approves, deny denies, and the default
// interactive mode stays fail-closed because no gate can be wired headless.
func TestSetHeadlessGateConfigWiresModes(t *testing.T) {
	savedDeps, savedRt := deps, rt
	rt = nil
	t.Cleanup(func() { deps, rt = savedDeps, savedRt })

	cases := []struct {
		name    string
		mode    string
		want    bool
		wantErr bool
	}{
		{name: "allow", mode: "allow", want: true},
		{name: "deny", mode: "deny", want: false, wantErr: true},
		{name: "interactive", mode: "interactive", want: false, wantErr: true},
		{name: "unset", mode: "", want: false, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deps = nil // pristine headless state: SetupRunner never ran
			SetHeadlessGateConfig(
				config.ApprovalConfig{Mode: tc.mode, ExpirySeconds: 45},
				config.ClarifyConfig{ExpirySeconds: 30},
			)
			if got := ApprovalExpiry(); got != 45*time.Second {
				t.Errorf("ApprovalExpiry() = %v, want 45s", got)
			}
			if got := clarifyTimeout(); got != 30*time.Second {
				t.Errorf("clarifyTimeout() = %v, want 30s", got)
			}
			approved, err := ApproveExec(context.Background(), ApprovalRequest{
				Tool: "system_exec", Command: "ls", ExpiresAt: time.Now().Add(time.Minute),
			})
			if approved != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("ApproveExec = %v/%v, want %v/err=%v", approved, err, tc.want, tc.wantErr)
			}
		})
	}
}

// TestApproveExecModeAllowNeverApprovesUnknownRisk pins the RiskUnknown
// invariant: mode=allow may skip the prompt for a classified call, but an
// unclassifiable one still Asks (fail-closed headless here: no gate).
func TestApproveExecModeAllowNeverApprovesUnknownRisk(t *testing.T) {
	savedDeps, savedRt := deps, rt
	deps = &Deps{ApprovalCfg: config.ApprovalConfig{Mode: "allow"}}
	rt = nil
	t.Cleanup(func() { deps, rt = savedDeps, savedRt })

	approved, err := ApproveExec(context.Background(), ApprovalRequest{
		Tool: "system_exec", Command: "custom_backup", Risk: approvalRiskUnknown,
	})
	if approved || err == nil {
		t.Errorf("ApproveExec = %v/%v for RiskUnknown under mode=allow, want false/error", approved, err)
	}

	// A classified risk still auto-approves under allow.
	approved, err = ApproveExec(context.Background(), ApprovalRequest{
		Tool: "system_exec", Command: "ls", Risk: "high",
	})
	if !approved || err != nil {
		t.Errorf("ApproveExec = %v/%v for known risk under mode=allow, want true/nil", approved, err)
	}
}

// TestSetHeadlessGateConfigDoesNotOverwriteRunner pins that a headless
// bootstrap running inside an initialized process (native sleep in the TUI)
// leaves the live runner gate config untouched.
func TestSetHeadlessGateConfigDoesNotOverwriteRunner(t *testing.T) {
	savedDeps := deps
	deps = &Deps{
		ApprovalCfg: config.ApprovalConfig{Mode: "deny", ExpirySeconds: 60},
		ClarifyCfg:  config.ClarifyConfig{ExpirySeconds: 90},
	}
	t.Cleanup(func() { deps = savedDeps })

	SetHeadlessGateConfig(
		config.ApprovalConfig{Mode: "allow", ExpirySeconds: 5},
		config.ClarifyConfig{ExpirySeconds: 5},
	)

	if got := approvalMode(); got != "deny" {
		t.Errorf("approvalMode() = %q, want deny (runner config preserved)", got)
	}
	if got := ApprovalExpiry(); got != 60*time.Second {
		t.Errorf("ApprovalExpiry() = %v, want 60s", got)
	}
	if got := clarifyTimeout(); got != 90*time.Second {
		t.Errorf("clarifyTimeout() = %v, want 90s", got)
	}
}

// TestApprovalModeAllowKeepsReplayNever pins the ReplayNever interaction:
// auto-approve only skips the prompt for a turn that already decided to
// execute - resume must still never replay side effects.
func TestApprovalModeAllowKeepsReplayNever(t *testing.T) {
	savedDeps := deps
	deps = &Deps{ApprovalCfg: config.ApprovalConfig{Mode: "allow"}}
	t.Cleanup(func() { deps = savedDeps })

	for _, tool := range []string{"system_exec", "git_push", "git_commit", "git_remote", "git_merge", "git_rebase", "unknown_tool_xyz"} {
		if got := ReplayPolicyFor(tool); got != ReplayNever {
			t.Errorf("ReplayPolicyFor(%q) = %q under mode=allow, want never", tool, got)
		}
	}
}
