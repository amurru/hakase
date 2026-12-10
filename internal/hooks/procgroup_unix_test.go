//go:build !windows

package hooks

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestTimeoutKillsBackgroundedGrandchild pins the pipe-holder fix: a hook
// that backgrounds a long sleep must resolve at the hook timeout, and the
// sleep must actually be dead afterwards - not merely detached from the pipe.
//
// The two shapes pin different halves:
//   - the shell exits immediately: Wait must still return bounded;
//   - the shell waits past the deadline: the timeout must fire and the
//     process-group kill must take the sleep down with it.
func TestTimeoutKillsBackgroundedGrandchild(t *testing.T) {
	t.Run("shell exits immediately", func(t *testing.T) {
		start := time.Now()
		_, _, _, _ = runCommand(context.Background(), 2*time.Second,
			[]string{"/bin/sh", "-c", "sleep 30 &"}, nil, "", nil)
		elapsed := time.Since(start)
		// Deliberately no timedOut assertion here: the shell is gone after a
		// few ms, so the 2s context deadline and the 2s WaitDelay timer
		// (started when Wait observed the exit) expire within milliseconds of
		// each other. Which one ends Run is a scheduling race, not a
		// contract - asserting it flaked on loaded CI runners (#205).
		if elapsed > 15*time.Second {
			t.Errorf("hook run took %v, want bounded by timeout+WaitDelay", elapsed)
		}
	})

	t.Run("shell waits past the deadline", func(t *testing.T) {
		start := time.Now()
		stdout, _, timedOut, _ := runCommand(context.Background(), 2*time.Second,
			[]string{"/bin/sh", "-c", "sleep 30 & echo $!; wait"}, nil, "", nil)
		elapsed := time.Since(start)
		// `wait` keeps the direct child alive past the deadline, so the
		// timeout is decided by the deadline alone - no timer race.
		if !timedOut {
			t.Error("backgrounded sleep must still trip the hook timeout")
		}
		if elapsed > 15*time.Second {
			t.Errorf("hook run took %v, want bounded by timeout+WaitDelay", elapsed)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(stdout)))
		if err != nil {
			t.Fatalf("stdout = %q, want the sleep pid", stdout)
		}
		waitGone(t, pid, 10*time.Second)
	})
}

// waitGone blocks until pid has exited - gone or a zombie awaiting its
// parent's reap - failing after budget. It polls a condition rather than
// assuming a latency, so a loaded runner only changes how long it takes,
// not whether the test passes.
func waitGone(t *testing.T, pid int, budget time.Duration) {
	t.Helper()
	deadline := time.Now().Add(budget)
	for {
		err := syscall.Kill(pid, 0)
		switch {
		case errors.Is(err, syscall.ESRCH):
			return // reaped: fully gone
		case err == nil || errors.Is(err, syscall.EPERM):
			if !alive(t, pid) {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("grandchild %d still running %v after the hook timeout", pid, budget)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// alive reports whether pid is more than a zombie: a zombie has already
// exited and only awaits its parent's reap, so it counts as dead.
func alive(t *testing.T, pid int) bool {
	t.Helper()
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return false // ps ran and found no such process
		}
		// ps itself could not run: never report that as "dead", or a
		// process-group-kill regression would pass silently.
		t.Fatalf("cannot verify grandchild %d is gone: %v", pid, err)
	}
	stat := strings.TrimSpace(string(out))
	return stat != "" && !strings.HasPrefix(stat, "Z")
}
