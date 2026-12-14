//go:build unix

package sandbox

import (
	"os"
	"syscall"
)

// auditOpenFlags is the base open mode for the capped audit read (issue
// #177): read-only, close-on-exec, and O_NONBLOCK so opening a FIFO returns
// immediately instead of waiting for a peer.
const auditOpenFlags = syscall.O_RDONLY | syscall.O_NONBLOCK | syscall.O_CLOEXEC

// openAuditFile opens path for the capped audit read without ever blocking
// on a non-regular file, and reports whether the opened descriptor is a
// regular file (the caller reads only when it is).
//
// noFollow is set by the caller when its Lstat saw no symlink at the final
// component: the open then adds O_NOFOLLOW, and only a symlink refusal
// (ELOOP, or EMLINK on FreeBSD) retries following it. A symlink swapped in
// after the Lstat therefore stays auditable - the historical one-level
// .git follow - while any other error surfaces unchanged.
//
// The descriptor is fstat'ed before anything is read: a path swapped to a
// FIFO/socket/device between the Lstat and the open is rejected here
// (closed, regular=false) instead of blocking. Once the descriptor is known
// regular, O_NONBLOCK is cleared so os.NewFile sees a plain blocking
// regular-file fd and never registers it with the runtime poller (fcntl
// cannot block, and O_NONBLOCK has no effect on regular-file I/O anyway).
func openAuditFile(path string, noFollow bool) (*os.File, bool, error) {
	fd := -1
	var err error
	if noFollow {
		fd, err = syscall.Open(path, auditOpenFlags|syscall.O_NOFOLLOW, 0)
		if err == syscall.ELOOP || err == syscall.EMLINK {
			fd, err = syscall.Open(path, auditOpenFlags, 0)
		}
	} else {
		fd, err = syscall.Open(path, auditOpenFlags, 0)
	}
	if err != nil {
		return nil, false, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		_ = syscall.Close(fd)
		return nil, false, &os.PathError{Op: "fstat", Path: path, Err: err}
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		_ = syscall.Close(fd)
		return nil, false, nil
	}
	if err := syscall.SetNonblock(fd, false); err != nil {
		_ = syscall.Close(fd)
		return nil, false, &os.PathError{Op: "setnonblock", Path: path, Err: err}
	}
	// The fd is already opened and fstat'ed regular; the name is
	// display-only, so do not feed the untrusted path into a path sink
	// (CodeQL go/path-injection on os.NewFile). Error wrappers above
	// already carry the real path.
	return os.NewFile(uintptr(fd), "git-audit"), true, nil
}
