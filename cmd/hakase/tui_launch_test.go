package main

import (
	"path/filepath"
	"testing"

	hakasesession "amurru/hakase/internal/session"
)

// TestParseTUILaunchFlags pins the flag contract: bare = fresh session,
// --continue = most recent, --resume <id> = named session, anything
// unexpected is a usage error.
func TestParseTUILaunchFlags(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want tuiLaunch
		code int
	}{
		{"bare", nil, tuiLaunch{}, -1},
		{"continue", []string{"--continue"}, tuiLaunch{continueLast: true}, -1},
		{"continue short", []string{"-c"}, tuiLaunch{continueLast: true}, -1},
		{"resume", []string{"--resume", "sess_x"}, tuiLaunch{resumeID: "sess_x"}, -1},
		{"resume short", []string{"-r", "sess_x"}, tuiLaunch{resumeID: "sess_x"}, -1},
		{"unexpected positional", []string{"sess_x"}, tuiLaunch{}, 2},
		{"unknown flag", []string{"--nope"}, tuiLaunch{}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, code := parseTUILaunchFlags(tc.args)
			if code != tc.code || got != tc.want {
				t.Fatalf("parseTUILaunchFlags(%v) = (%+v, %d), want (%+v, %d)",
					tc.args, got, code, tc.want, tc.code)
			}
		})
	}
}

// TestApplyTUILaunch pins the launch semantics against a real store: a bare
// launch starts fresh, --continue keeps the most recently updated session,
// and --resume selects a named one (or fails for an unknown id).
func TestApplyTUILaunch(t *testing.T) {
	store, err := hakasesession.NewSessionStore(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatalf("NewSessionStore: %v", err)
	}

	// Seed two sessions; the second is the most recently updated.
	svc, err := hakasesession.NewSessionService(store)
	if err != nil {
		t.Fatalf("NewSessionService: %v", err)
	}
	old, err := svc.CreateSession("old")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	recent, err := svc.CreateSession("recent")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// A fresh service restores the most recent session...
	svc, err = hakasesession.NewSessionService(store)
	if err != nil {
		t.Fatalf("NewSessionService: %v", err)
	}
	if got := svc.ActiveSessionID(); got != recent.ID {
		t.Fatalf("startup active = %q, want most recent %q", got, recent.ID)
	}

	// ...a bare launch clears it...
	if err := applyTUILaunch(svc, tuiLaunch{}); err != nil {
		t.Fatalf("applyTUILaunch(bare): %v", err)
	}
	if got := svc.ActiveSessionID(); got != "" {
		t.Fatalf("bare launch active = %q, want none", got)
	}

	// ...--continue keeps the restored most recent one (a new process
	// restores it again before the flag is applied)...
	svc, err = hakasesession.NewSessionService(store)
	if err != nil {
		t.Fatalf("NewSessionService: %v", err)
	}
	if err := applyTUILaunch(svc, tuiLaunch{continueLast: true}); err != nil {
		t.Fatalf("applyTUILaunch(continue): %v", err)
	}
	if got := svc.ActiveSessionID(); got != recent.ID {
		t.Fatalf("--continue active = %q, want %q", got, recent.ID)
	}

	// ...and --resume opens a named one, failing loudly on an unknown id.
	if err := applyTUILaunch(svc, tuiLaunch{resumeID: old.ID}); err != nil {
		t.Fatalf("applyTUILaunch(resume): %v", err)
	}
	if got := svc.ActiveSessionID(); got != old.ID {
		t.Fatalf("--resume active = %q, want %q", got, old.ID)
	}
	if err := applyTUILaunch(svc, tuiLaunch{resumeID: "sess_missing"}); err == nil {
		t.Fatal("--resume with an unknown id must fail, not fall back to a new session")
	}
}
