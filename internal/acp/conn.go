package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

// LogFunc receives diagnostic lines; the stdio bootstrap routes it to stderr
// so stdout carries only protocol messages.
type LogFunc func(format string, args ...any)

// Handler routes inbound requests and notifications. Implementations must be
// safe for the single read-loop goroutine Serve uses; outbound writes (Call /
// Notify) are safe from any goroutine.
type Handler interface {
	// HandleRequest serves one inbound request and returns its result or
	// error. Returning a nil *RPCError marshals Result.
	HandleRequest(ctx context.Context, c *Conn, method string, id *RPCID, params json.RawMessage) (any, *RPCError)
	// HandleNotification serves one inbound notification. Errors are
	// dropped: notifications get no response.
	HandleNotification(c *Conn, method string, params json.RawMessage)
}

// Conn is one JSON-RPC 2.0 connection over newline-delimited JSON. The same
// type serves the agent side: it reads the client's messages, dispatches them
// to the Handler, and issues outbound requests/notifications (gates, session
// updates) back to the client.
type Conn struct {
	r       *bufio.Reader
	w       io.Writer
	handler Handler
	log     LogFunc

	writeMu sync.Mutex

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan *Message
}

// NewConn builds a connection over r (client -> agent) and w (agent ->
// client). w must be exclusively owned by the connection.
func NewConn(r io.Reader, w io.Writer, h Handler, log LogFunc) *Conn {
	if log == nil {
		log = func(string, ...any) {}
	}
	return &Conn{
		r:       bufio.NewReaderSize(r, 1<<16),
		w:       w,
		handler: h,
		log:     log,
		pending: map[int64]chan *Message{},
	}
}

// Serve runs the read loop until the peer closes the stream, the context is
// cancelled, or a fatal write error occurs. Malformed input is answered with
// JSON-RPC errors and never panics the loop; each message is handled on its
// own goroutine so a slow handler cannot block the wire. The read itself runs
// on a helper goroutine so context cancellation interrupts an idle stream
// (a closed-but-silent stdin must not keep the process alive past SIGINT).
func (c *Conn) Serve(ctx context.Context) {
	type readResult struct {
		line []byte
		err  error
	}
	reads := make(chan readResult)
	go func() {
		for {
			line, err := c.readLine()
			select {
			case reads <- readResult{line, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case r := <-reads:
			if r.err != nil {
				return
			}
			if len(r.line) == 0 {
				continue
			}
			if !c.dispatch(ctx, r.line) {
				return
			}
		}
	}
}

// readLine reads one newline-delimited message. io.EOF on a partial buffer
// still returns the trailing bytes.
func (c *Conn) readLine() ([]byte, error) {
	line, err := c.r.ReadBytes('\n')
	if err != nil && err != io.EOF {
		return nil, err
	}
	if len(line) == 0 {
		return nil, io.EOF
	}
	return line, nil
}

// dispatch parses one message and routes it. Returns false on a fatal write
// failure (the peer is gone; the read loop should stop).
func (c *Conn) dispatch(ctx context.Context, line []byte) bool {
	var msg Message
	if err := json.Unmarshal(line, &msg); err != nil {
		c.replyError(ctx, NullID(), rpcErrorf(CodeParseError, "parse error: %v", err))
		return true
	}
	if msg.JSONRPC != "2.0" || msg.kind() == "invalid" {
		var id *RPCID
		if msg.kind() == "response" {
			id = msg.ID
		} else {
			id = NullID()
		}
		c.replyError(ctx, id, rpcErrorf(CodeInvalidRequest, "invalid request: jsonrpc must be \"2.0\" and the message must carry a method or a response id"))
		return true
	}
	switch msg.kind() {
	case "response":
		c.resolve(msg)
		return true
	case "notification":
		msg := msg
		go func() {
			defer c.recoverDispatch("notification " + msg.Method)
			c.handler.HandleNotification(c, msg.Method, msg.Params)
		}()
		return true
	default: // request
		msg := msg
		go func() {
			defer c.recoverDispatch("request " + msg.Method)
			result, rpcErr := c.handler.HandleRequest(ctx, c, msg.Method, msg.ID, msg.Params)
			if rpcErr != nil {
				if !c.replyError(ctx, msg.ID, rpcErr) {
					c.log("acp: writing error response for %s id %s failed", msg.Method, msg.ID)
				}
				return
			}
			if !c.reply(ctx, msg.ID, result) {
				c.log("acp: writing response for %s id %s failed", msg.Method, msg.ID)
			}
		}()
		return true
	}
}

// recoverDispatch turns a handler panic into a log line (the error response
// is already gone or never composed; the loop itself survives).
func (c *Conn) recoverDispatch(what string) {
	if r := recover(); r != nil {
		c.log("acp: panic handling %s: %v", what, r)
	}
}

// reply sends a success response.
func (c *Conn) reply(ctx context.Context, id *RPCID, result any) bool {
	raw, err := json.Marshal(result)
	if err != nil {
		return c.replyError(ctx, id, rpcErrorf(CodeInternalError, "marshal result: %v", err))
	}
	return c.write(Message{JSONRPC: "2.0", ID: id, Result: raw})
}

// replyError sends an error response.
func (c *Conn) replyError(ctx context.Context, id *RPCID, rpcErr *RPCError) bool {
	return c.write(Message{JSONRPC: "2.0", ID: id, Error: rpcErr})
}

// Notify sends an outbound notification (no id, no response expected).
func (c *Conn) Notify(method string, params any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("acp: marshal notification %s: %w", method, err)
	}
	if !c.write(Message{JSONRPC: "2.0", Method: method, Params: raw}) {
		return fmt.Errorf("acp: write notification %s failed", method)
	}
	return nil
}

// Call sends an outbound request and waits for the client's response, bounded
// by ctx — including the send phase: a client that stopped draining its read
// side must not wedge a gate past its expiry or past session/cancel. Outbound
// requests must never block the read loop: Serve handles each inbound message
// on its own goroutine, so the agent can call the client from inside a
// request handler (gates ride exactly that). A request whose send is
// abandoned by cancellation may still reach the client later; its response is
// then discarded because the pending entry is gone.
func (c *Conn) Call(ctx context.Context, method string, params any) (json.RawMessage, *RPCError) {
	rawParams, err := json.Marshal(params)
	if err != nil {
		return nil, rpcErrorf(CodeInternalError, "marshal params: %v", err)
	}

	c.mu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan *Message, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	sent := make(chan bool, 1)
	go func() { sent <- c.write(Message{JSONRPC: "2.0", ID: NumberID(id), Method: method, Params: rawParams}) }()

	select {
	case ok := <-sent:
		if !ok {
			c.dropPending(id)
			return nil, rpcErrorf(CodeInternalError, "write request %s failed", method)
		}
	case <-ctx.Done():
		c.dropPending(id)
		return nil, rpcErrorf(CodeInternalError, "%s cancelled: %v", method, ctx.Err())
	}

	select {
	case resp := <-ch:
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp.Result, nil
	case <-ctx.Done():
		c.dropPending(id)
		return nil, rpcErrorf(CodeInternalError, "%s cancelled: %v", method, ctx.Err())
	}
}

// dropPending removes one pending call; a late response is then discarded.
func (c *Conn) dropPending(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// resolve routes a client response to the waiting Call.
func (c *Conn) resolve(msg Message) {
	if msg.ID == nil || msg.ID.null {
		return
	}
	var id int64
	switch {
	case msg.ID.isStr:
		// hakase only issues numeric ids; a string response id cannot be
		// one of our calls.
		return
	default:
		id = msg.ID.num
	}
	c.mu.Lock()
	ch, ok := c.pending[id]
	if ok {
		delete(c.pending, id)
	}
	c.mu.Unlock()
	if ok {
		ch <- &msg
	}
}

// write marshals and writes one message under the write lock.
func (c *Conn) write(msg Message) bool {
	b, err := json.Marshal(msg)
	if err != nil {
		c.log("acp: marshal message: %v", err)
		return false
	}
	b = append(b, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.w.Write(b); err != nil {
		c.log("acp: write: %v", err)
		return false
	}
	return true
}
