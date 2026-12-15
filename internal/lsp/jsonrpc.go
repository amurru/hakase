// jsonrpc.go - JSON-RPC 2.0 over stdio with Content-Length framing, the
// LSP base profile (docs/lsp-tools/spec.md LT-001). One reader goroutine
// dispatches responses by id and notifications by method; writes are
// serialized by a mutex.
package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
)

// maxHeaderLine bounds a single header line (Content-Length etc.) to keep a
// corrupt stream from buffering unbounded data.
const maxHeaderLine = 4096

// maxMessageSize bounds one framed message body.
const maxMessageSize = 32 << 20

// message is a JSON-RPC 2.0 message. Exactly one of ID (request/response)
// and method-only (notification) shapes apply per direction; error and
// result are response-only.
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *responseError  `json:"error,omitempty"`
}

// responseError is the JSON-RPC 2.0 error object.
type responseError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *responseError) Error() string {
	if e == nil {
		return "<nil>"
	}
	return fmt.Sprintf("jsonrpc error %d: %s", e.Code, e.Message)
}

// Well-known JSON-RPC error codes plus LSP's server-not-initialized.
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternalError  = -32603
	codeServerErrorMin = -32099
	// codeServerNotInitialized is returned by servers when a request
	// arrives before initialize completed.
	codeServerNotInitialized = -32002
	// codeRequestCancelled is LSP's cancellation code (ServerCancelled
	// is -32802; $/cancelRequest typically answers -32800).
	codeRequestCancelled = -32800
)

// writeMessage writes one Content-Length framed message. Safe for
// concurrent use.
func writeMessage(w io.Writer, msg *message) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("lsp: marshal message: %w", err)
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Content-Length: %d\r\n\r\n", len(body))
	out.Write(body)
	_, err = io.WriteString(w, out.String())
	if err != nil {
		return fmt.Errorf("lsp: write message: %w", err)
	}
	return nil
}

// messageWriter serializes concurrent writers to one stream.
type messageWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func newMessageWriter(w io.Writer) *messageWriter { return &messageWriter{w: w} }

func (mw *messageWriter) write(msg *message) error {
	mw.mu.Lock()
	defer mw.mu.Unlock()
	return writeMessage(mw.w, msg)
}

// writeContext writes one framed message bounded by ctx. A server that
// stopped reading stdin can block the underlying write forever, so the
// timed-out caller is released and the write goroutine abandoned; the
// stream itself is torn down by the client's cleanup owner (closing stdin
// unblocks the abandoned write). Timed-out writes may still land on the
// wire afterwards, which is harmless on a stream about to be killed.
func (mw *messageWriter) writeContext(ctx context.Context, msg *message) error {
	errCh := make(chan error, 1)
	go func() { errCh <- mw.write(msg) }()
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		return fmt.Errorf("lsp: write abandoned: %w", ctx.Err())
	}
}

// readMessage reads one Content-Length framed message from r. Returns
// io.EOF on clean stream end; any other failure is a framing error.
func readMessage(r *bufio.Reader) (*message, error) {
	contentLength := -1
	for {
		line, err := readHeaderLine(r)
		if err != nil {
			return nil, err
		}
		if line == "" {
			break // blank line: headers done
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("lsp: malformed header %q", line)
		}
		if strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || n < 0 {
				return nil, fmt.Errorf("lsp: bad Content-Length %q", value)
			}
			if n > maxMessageSize {
				return nil, fmt.Errorf("lsp: message of %d bytes exceeds %d limit", n, maxMessageSize)
			}
			contentLength = n
		}
		// Unknown headers (Content-Type) are ignored per the base profile.
	}
	if contentLength < 0 {
		return nil, fmt.Errorf("lsp: missing Content-Length header")
	}
	body := make([]byte, contentLength)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, fmt.Errorf("lsp: reading %d-byte body: %w", contentLength, err)
	}
	var msg message
	if err := json.Unmarshal(body, &msg); err != nil {
		return nil, fmt.Errorf("lsp: decoding message: %w", err)
	}
	return &msg, nil
}

// readHeaderLine reads one \r\n (or \n) terminated header line without the
// terminator; "" means the blank line before the body.
func readHeaderLine(r *bufio.Reader) (string, error) {
	var b strings.Builder
	for {
		c, err := r.ReadByte()
		if err != nil {
			if err == io.EOF && b.Len() == 0 {
				return "", io.EOF
			}
			return "", err
		}
		if c == '\n' {
			line := b.String()
			line = strings.TrimSuffix(line, "\r")
			if len(line) > maxHeaderLine {
				return "", fmt.Errorf("lsp: header line exceeds %d bytes", maxHeaderLine)
			}
			return line, nil
		}
		b.WriteByte(c)
		if b.Len() > maxHeaderLine {
			return "", fmt.Errorf("lsp: header line exceeds %d bytes", maxHeaderLine)
		}
	}
}
