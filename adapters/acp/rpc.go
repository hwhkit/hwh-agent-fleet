package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"sync/atomic"

	"agentfleet/adapters"
)

// JSON-RPC 2.0 over newline-delimited stdio, as ACP uses it.

// RPCError is a JSON-RPC error object.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("%s (code %d)", e.Message, e.Code) }

// Standard and ACP error codes.
const (
	CodeMethodNotFound = -32601
	CodeInternal       = -32603
	CodeAuthRequired   = -32000
)

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// Handler serves what the peer sends. Requests run on their own goroutine
// and must return a result or an *RPCError; notifications are delivered in
// order on the reader goroutine.
type Handler interface {
	Request(ctx context.Context, method string, params json.RawMessage) (any, error)
	Notify(method string, params json.RawMessage)
}

// ErrClosed is returned by calls after the connection ended.
var ErrClosed = errors.New("acp: connection closed")

// maxLine bounds one JSON-RPC message (large tool outputs included).
const maxLine = 16 << 20

// Conn is one JSON-RPC peer.
type Conn struct {
	w   io.Writer
	wmu sync.Mutex
	h   Handler

	next    atomic.Int64
	mu      sync.Mutex
	pending map[string]chan message
	done    chan struct{}
	err     error
	ctx     context.Context
	cancel  context.CancelFunc
}

// NewConn starts reading r. The connection ends when r does.
func NewConn(r io.Reader, w io.Writer, h Handler) *Conn {
	c := &Conn{w: w, h: h, pending: map[string]chan message{}, done: make(chan struct{})}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	go c.read(r)
	return c
}

// Done is closed when the peer's output ends.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err is why the connection ended (nil on a clean EOF).
func (c *Conn) Err() error {
	<-c.done
	return c.err
}

func (c *Conn) read(r io.Reader) {
	err := adapters.ReadLines(r, maxLine, func(line []byte) {
		var m message
		if json.Unmarshal(line, &m) != nil || m.JSONRPC != "2.0" {
			return // not JSON-RPC: agents sometimes log to stdout
		}
		switch {
		case m.Method != "" && m.ID != nil:
			go c.serve(m)
		case m.Method != "":
			if c.h != nil {
				c.h.Notify(m.Method, m.Params)
			}
		case m.ID != nil:
			c.mu.Lock()
			ch := c.pending[string(m.ID)]
			delete(c.pending, string(m.ID))
			c.mu.Unlock()
			if ch != nil {
				ch <- m
			}
		}
	}, nil)
	c.mu.Lock()
	c.err = err
	for id, ch := range c.pending {
		close(ch)
		delete(c.pending, id)
	}
	c.mu.Unlock()
	c.cancel()
	close(c.done)
}

func (c *Conn) serve(m message) {
	var res any
	var err error = &RPCError{Code: CodeMethodNotFound, Message: "method not found: " + m.Method}
	if c.h != nil {
		res, err = c.h.Request(c.ctx, m.Method, m.Params)
	}
	out := message{JSONRPC: "2.0", ID: m.ID}
	if err != nil {
		var re *RPCError
		if !errors.As(err, &re) {
			re = &RPCError{Code: CodeInternal, Message: err.Error()}
		}
		out.Error = re
	} else {
		b, merr := json.Marshal(res)
		if merr != nil {
			out.Error = &RPCError{Code: CodeInternal, Message: merr.Error()}
		} else {
			out.Result = b
		}
	}
	_ = c.write(out)
}

func (c *Conn) write(m message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = c.w.Write(append(b, '\n'))
	return err
}

// Call sends a request and waits for its response. result may be nil.
func (c *Conn) Call(ctx context.Context, method string, params, result any) error {
	p, err := json.Marshal(params)
	if err != nil {
		return err
	}
	id := strconv.FormatInt(c.next.Add(1), 10)
	ch := make(chan message, 1)
	c.mu.Lock()
	select {
	case <-c.done:
		c.mu.Unlock()
		return ErrClosed
	default:
	}
	c.pending[id] = ch
	c.mu.Unlock()
	if err := c.write(message{JSONRPC: "2.0", ID: json.RawMessage(id), Method: method, Params: p}); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("acp: write %s: %w", method, err)
	}
	select {
	case m, ok := <-ch:
		if !ok {
			return ErrClosed
		}
		if m.Error != nil {
			return m.Error
		}
		if result != nil && len(m.Result) > 0 && string(m.Result) != "null" {
			return json.Unmarshal(m.Result, result)
		}
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return ctx.Err()
	}
}

// Notify sends a notification.
func (c *Conn) Notify(method string, params any) error {
	p, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return c.write(message{JSONRPC: "2.0", Method: method, Params: p})
}
