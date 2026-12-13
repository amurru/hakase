//go:build !windows

package sandbox

import (
	"io"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestGitWorkdirConfigAuditNeverBlocksOnFifo pins the bounded-read rule:
// a FIFO at any audited path must never block the audit. A FIFO config
// (or an oversize/unauditable pointer) fails closed to approval without
// opening the file; a FIFO .git entry is skipped without opening while
// the walk continues.
func TestGitWorkdirConfigAuditNeverBlocksOnFifo(t *testing.T) {
	// FIFO config: fail closed to approval, without blocking.
	repo := t.TempDir()
	dotGit := mustMkdir(t, filepath.Join(repo, ".git"))
	if err := syscall.Mkfifo(filepath.Join(dotGit, "config"), 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() { done <- gitWorkdirConfigAskReason(repo) }()
	select {
	case reason := <-done:
		if !strings.Contains(reason, "requires user approval") {
			t.Fatalf("FIFO config should ask, got %q", reason)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("audit blocked on FIFO config")
	}

	// FIFO .git entry: not a repository config, skipped without opening.
	repo2 := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(repo2, ".git"), 0o644); err != nil {
		t.Fatal(err)
	}
	done2 := make(chan string, 1)
	go func() { done2 <- gitWorkdirConfigAskReason(repo2) }()
	select {
	case reason := <-done2:
		if reason != "" {
			t.Fatalf("FIFO .git entry should stay silent, got %q", reason)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("audit blocked on FIFO .git entry")
	}

	// Oversize .git pointer: too large to audit, fails closed.
	repo3 := t.TempDir()
	big := make([]byte, 64*1024+1)
	for i := range big {
		big[i] = 'x'
	}
	mustWriteFile(t, filepath.Join(repo3, ".git"), string(big))
	if reason := gitWorkdirConfigAskReason(repo3); !strings.Contains(reason, "requires user approval") {
		t.Fatalf("oversize .git pointer should ask, got %q", reason)
	}
}

// TestGitWorkdirConfigBadCommondirAsks pins the worktree commondir cap:
// a FIFO commondir must neither block the audit nor fall through to an
// unverified fallback path - it fails closed to approval.
func TestGitWorkdirConfigBadCommondirAsks(t *testing.T) {
	tmp := t.TempDir()
	mainGit := mustMkdir(t, filepath.Join(tmp, "main", ".git"))
	mustWriteFile(t, filepath.Join(mainGit, "config"), "[core]\n\trepositoryformatversion = 0\n")
	wtGitDir := mustMkdir(t, filepath.Join(mainGit, "worktrees", "wt1"))
	if err := syscall.Mkfifo(filepath.Join(wtGitDir, "commondir"), 0o644); err != nil {
		t.Fatal(err)
	}
	wt := mustMkdir(t, filepath.Join(tmp, "wt1"))
	mustWriteFile(t, filepath.Join(wt, ".git"), "gitdir: "+wtGitDir+"\n")
	done := make(chan string, 1)
	go func() { done <- gitWorkdirConfigAskReason(wt) }()
	select {
	case reason := <-done:
		if !strings.Contains(reason, "requires user approval") {
			t.Fatalf("FIFO commondir should ask, got %q", reason)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("audit blocked on FIFO commondir")
	}
}

// TestOpenAuditFileNeverBlocksOnFifo pins issue #177's non-blocking open:
// a FIFO is opened with O_NONBLOCK, fstat'ed as non-regular, and rejected -
// the call returns instead of waiting for a FIFO peer. This is exactly what
// the open sees when a path is swapped to a FIFO between the audit's Lstat
// and its open, the race the fix closes.
func TestOpenAuditFileNeverBlocksOnFifo(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}
	type result struct {
		regular bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		f, regular, err := openAuditFile(fifo, true)
		if f != nil {
			_ = f.Close()
		}
		done <- result{regular, err}
	}()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("FIFO open error: %v", got.err)
		}
		if got.regular {
			t.Fatal("FIFO must not be reported regular")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("openAuditFile blocked on FIFO")
	}
}

// TestOpenAuditFileClearsNonblockOnRegular pins the second half of issue
// #177's Unix fix: once the descriptor is known regular, O_NONBLOCK is
// cleared before the fd is wrapped, so the handle is a plain blocking
// regular-file fd that os.NewFile never registers with the runtime poller.
func TestOpenAuditFileClearsNonblockOnRegular(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	mustWriteFile(t, path, "hello")
	f, regular, err := openAuditFile(path, true)
	if err != nil || !regular {
		t.Fatalf("regular open = (regular %v, %v), want (true, nil)", regular, err)
	}
	defer func() { _ = f.Close() }()
	flags, err := unix.FcntlInt(f.Fd(), unix.F_GETFL, 0)
	if err != nil {
		t.Fatalf("fcntl F_GETFL: %v", err)
	}
	if flags&syscall.O_NONBLOCK != 0 {
		t.Fatalf("O_NONBLOCK still set on a regular audit fd (flags %#x)", flags)
	}
}

// TestOpenAuditFileNoFollowRetriesSymlink pins the race arm of the
// no-follow open: when the path is a symlink despite the caller's Lstat
// having seen none (a swap between Lstat and open), the O_NOFOLLOW refusal
// is retried with the historical follow instead of losing the audit.
func TestOpenAuditFileNoFollowRetriesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	mustWriteFile(t, target, "hello")
	link := filepath.Join(dir, "link")
	mustSymlink(t, target, link)
	f, regular, err := openAuditFile(link, true) // noFollow, but path is a symlink
	if err != nil || !regular {
		t.Fatalf("no-follow symlink retry = (regular %v, %v), want (true, nil)", regular, err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(f)
	if err != nil || string(data) != "hello" {
		t.Fatalf("read = (%q, %v), want (hello, nil)", data, err)
	}
}

// TestReadCappedAuditFileFollowsSymlink pins that the non-blocking open
// keeps the historical one-level .git symlink follow: a symlinked config
// is audited through its target.
func TestReadCappedAuditFileFollowsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real-config")
	mustWriteFile(t, target, "[core]\n")
	link := filepath.Join(dir, "config")
	mustSymlink(t, target, link)
	data, tooLarge, err := readCappedAuditFile(link, 64)
	if err != nil || tooLarge || string(data) != "[core]\n" {
		t.Fatalf("symlink read = (%q, tooLarge %v, %v), want ([core], false, nil)", data, tooLarge, err)
	}
}
