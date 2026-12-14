//go:build windows

package sandbox

import "os"

// openAuditFile opens path for the capped audit read and reports whether
// the opened descriptor is a regular file (the caller reads only when it
// is). noFollow is ignored: Windows has no O_NOFOLLOW open flag, and
// os.Open follows reparse points exactly like the pre-fix code did.
//
// Residual risk (issue #177, accepted for Windows): Go exposes no
// non-blocking open on Windows - O_NONBLOCK does not exist, and
// FILE_FLAG_OVERLAPPED would make the handle asynchronous and break
// ordinary reads - so a path swapped between the caller's Lstat and this
// os.Open to a named pipe could still block until a pipe peer connects.
// That stays an audit/exec DoS, never a sandbox bypass: no denied path is
// read or executed and the command never runs. The fstat below still
// rejects every non-regular handle before any read.
func openAuditFile(path string, _ bool) (*os.File, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, false, err
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, false, nil
	}
	return f, true, nil
}
