// process.go - spawning language servers with the same process hardening
// the rest of the agent uses (docs/lsp-tools/spec.md LT-003): process group
// + parent-death signal on Unix, Job Object tracking on Windows, whole-tree
// kill. File access stays confined because every file URI the client sends
// is resolved against the sandbox's approved roots first (uri.go).
package lsp

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"amurru/hakase/internal/sandbox"
)

// SpawnOption tunes process creation.
type SpawnOption func(*spawnConfig)

type spawnConfig struct {
	dir  string
	env  []string
	logf func(format string, args ...any)
}

// WithDir sets the server's working directory.
func WithDir(dir string) SpawnOption { return func(c *spawnConfig) { c.dir = dir } }

// WithEnv appends KEY=VALUE entries to the inherited environment.
func WithEnv(env []string) SpawnOption { return func(c *spawnConfig) { c.env = env } }

// WithLogf receives one line per server stderr chunk (best effort).
func WithLogf(logf func(format string, args ...any)) SpawnOption {
	return func(c *spawnConfig) { c.logf = logf }
}

// spawn launches a language server binary and returns the client-facing
// Process. The binary is resolved with exec.LookPath first so a missing
// server degrades with an actionable error instead of a raw fork failure.
func spawn(_ context.Context, command string, args []string, opts ...SpawnOption) (Process, error) {
	cfg := &spawnConfig{}
	for _, opt := range opts {
		opt(cfg)
	}
	bin, err := exec.LookPath(command)
	if err != nil {
		return nil, &MissingBinaryError{Command: command}
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = cfg.dir
	if len(cfg.env) > 0 {
		cmd.Env = append(os.Environ(), cfg.env...)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("lsp: stdout pipe: %w", err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("lsp: stdin pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("lsp: stderr pipe: %w", err)
	}
	sandbox.ConfigureProcess(cmd)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("lsp: start %s: %w", command, err)
	}
	if err := sandbox.AttachProcessTree(cmd); err != nil {
		// Tree tracking is best-effort everywhere it is offered.
		_ = err
	}
	go drainStderr(stderr, cfg.logf)
	return &execProcess{cmd: cmd, stdin: stdin, stdout: stdout}, nil
}

// maxStderrPending bounds a newline-less stderr run so a chatty server
// cannot grow the buffer indefinitely (bounded regardless of logf).
const maxStderrPending = 16 << 10

// drainStderr forwards server stderr to the logger in line chunks. It
// always keeps reading: a server blocked on a full stderr pipe would
// wedge, and its output must be drained even when nobody logs it.
func drainStderr(r io.Reader, logf func(format string, args ...any)) {
	if r == nil {
		return
	}
	buf := make([]byte, 4096)
	var pending []byte
	flush := func(line []byte) {
		if logf == nil {
			return
		}
		if len(line) > maxStderrPending {
			line = line[:maxStderrPending]
		}
		if msg := strings.TrimRight(string(line), "\r"); msg != "" {
			logf("lsp server: %s", msg)
		}
	}
	for {
		n, err := r.Read(buf)
		if n > 0 {
			pending = append(pending, buf[:n]...)
			for {
				idx := bytes.IndexByte(pending, '\n')
				if idx < 0 {
					break
				}
				line := pending[:idx]
				pending = pending[idx+1:]
				flush(line)
			}
			if len(pending) > maxStderrPending {
				flush(pending)
				pending = pending[:0]
			}
		}
		if err != nil {
			return
		}
	}
}

// execProcess adapts exec.Cmd to Process.
type execProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
}

func (p *execProcess) Stdin() io.WriteCloser { return p.stdin }

func (p *execProcess) Stdout() io.ReadCloser { return p.stdout }

func (p *execProcess) Stderr() io.ReadCloser { return nil }

func (p *execProcess) Wait() error {
	err := p.cmd.Wait()
	sandbox.ReleaseProcessTree(p.cmd)
	return err
}

func (p *execProcess) Kill() error {
	return sandbox.KillProcessTree(p.cmd)
}

// MissingBinaryError reports an unresolvable server command with the config
// knob to set instead (graceful degradation, spec LT-004).
type MissingBinaryError struct {
	Command string
}

func (e *MissingBinaryError) Error() string {
	return fmt.Sprintf(
		"language server %q is not installed or not on PATH. Install it (e.g. with your package manager), or set lsp.servers.<language>.command in config.json to point at a different binary",
		e.Command)
}
