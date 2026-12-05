package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

type Peer struct {
	reader  *bufio.Reader
	writer  io.Writer
	writeMu sync.Mutex
	seq     atomic.Uint64
	mu      sync.Mutex
	pending map[string]chan Message
	done    chan struct{}
}

func NewPeer(reader io.Reader, writer io.Writer) *Peer {
	return &Peer{reader: bufio.NewReader(reader), writer: writer, pending: make(map[string]chan Message), done: make(chan struct{})}
}

// Read consumes ACP messages line by line and routes them by JSON-RPC method/id:
// messages with a method go to handle; id-only messages are treated as replies to wake waiting callers.
// When the connection closes, done is closed so all pending requests fail immediately.
func (p *Peer) Read(handle func(Message)) error {
	defer close(p.done)
	for {
		line, err := p.reader.ReadBytes('\n')
		if err != nil {
			return err
		}
		var msg Message
		if err := json.Unmarshal(line, &msg); err != nil {
			return fmt.Errorf("invalid ACP message: %w", err)
		}
		if msg.Method != "" {
			handle(msg)
			continue
		}
		p.mu.Lock()
		if waiter := p.pending[string(msg.ID)]; waiter != nil {
			waiter <- msg
			delete(p.pending, string(msg.ID))
		}
		p.mu.Unlock()
	}
}

func (p *Peer) Send(msg Message) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	return p.write(msg)
}

func (p *Peer) write(msg Message) error {
	msg.Version = "2.0"
	return json.NewEncoder(p.writer).Encode(msg)
}

func (p *Peer) Reply(id, result json.RawMessage, err *Error) {
	_ = p.Send(ReplyMessage(id, result, err))
}

// Start sends a request with an ID and returns a closure that waits for its reply.
// Splitting Start and wait lets callers observe the "sent" point before blocking; Call is its synchronous wrapper.
func (p *Peer) Start(method string, params json.RawMessage) (func(context.Context) (json.RawMessage, *Error), *Error) {
	id := Raw(p.seq.Add(1))
	waiter := make(chan Message, 1)
	p.mu.Lock()
	p.pending[string(id)] = waiter
	p.mu.Unlock()
	remove := func() {
		p.mu.Lock()
		delete(p.pending, string(id))
		p.mu.Unlock()
	}
	if err := p.Send(Message{ID: id, Method: method, Params: params}); err != nil {
		remove()
		return nil, Failure(-32603, err.Error())
	}
	return func(ctx context.Context) (json.RawMessage, *Error) {
		defer remove()
		select {
		case reply := <-waiter:
			return reply.Result, reply.Error
		case <-ctx.Done():
			return nil, Failure(-32603, ctx.Err().Error())
		case <-p.done:
			select {
			case reply := <-waiter:
				return reply.Result, reply.Error
			default:
				return nil, Failure(-32603, "ACP connection closed")
			}
		}
	}, nil
}

func (p *Peer) Call(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, *Error) {
	wait, err := p.Start(method, params)
	if err != nil {
		return nil, err
	}
	return wait(ctx)
}

// SendOrdered serializes a batch of messages with other writes so replies never interleave with history replay.
// The release callback runs under the write lock before the first message is written,
// making "unlock session operation" and "publish reply" atomic from the client's view.
func (p *Peer) SendOrdered(release func(), messages ...Message) {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	release()
	for _, msg := range messages {
		if err := p.write(msg); err != nil {
			return
		}
	}
}
