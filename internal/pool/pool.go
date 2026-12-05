package pool

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"sync"
	"time"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
)

type Pool struct {
	ctx     context.Context
	backend backend.Definition
	mu      sync.Mutex
	current *shared
	catalog json.RawMessage
	cwd     string
	workers sync.WaitGroup
}

func New(ctx context.Context, definition backend.Definition, cwd string) *Pool {
	return &Pool{ctx: ctx, backend: definition, cwd: cwd}
}

// Definition returns a pooled backend definition: callers see a normal ACP backend,
// while connections actually share one process. Review mode bypasses this wrapper.
func (p *Pool) Definition() backend.Definition {
	return backend.Definition{ID: p.backend.ID, Name: p.backend.Name, Run: p.serve, Approval: p.backend.Approval}
}

func (p *Pool) Wait() { p.workers.Wait() }

// Shared connections may only advertise baseline capabilities supported by all clients;
// exposing client-specific capabilities would cause other clients to receive requests they cannot handle.
var initialize = acp.Raw(map[string]any{
	"protocolVersion":    1,
	"clientInfo":         map[string]string{"name": "acpcli", "title": "acpcli daemon", "version": "0.1.0"},
	"clientCapabilities": map[string]any{},
})

// get returns the shared process, starting it and waiting for initialize when needed.
// If a previous process is exiting, get waits until it finishes before starting a replacement to avoid duplicate launches.
func (p *Pool) get(ctx context.Context) (*shared, *acp.Error) {
	for {
		p.mu.Lock()
		if p.ctx.Err() != nil {
			p.mu.Unlock()
			return nil, acp.Failure(-32603, "backend pool is stopping")
		}
		group := p.current
		if group == nil {
			process, err := backend.Start(p.ctx, p.cwd, &p.backend)
			if err != nil {
				p.mu.Unlock()
				return nil, acp.Failure(-32603, err.Error())
			}
			group = &shared{process: process, owners: make(map[string]*attachment), remember: p.rememberCatalog, ready: make(chan struct{}), stopped: make(chan struct{}), openSlot: make(chan struct{}, 1)}
			p.current = group
			p.workers.Go(func() {
				stop := context.AfterFunc(p.ctx, process.Close)
				defer stop()
				_ = process.Serve(group.dispatch)
				p.mu.Lock()
				p.current = nil
				close(group.stopped)
				p.mu.Unlock()
			})
			p.workers.Go(func() {
				setup, cancel := context.WithTimeout(process.Context, 30*time.Second)
				defer cancel()
				group.hello, group.initErr = process.Peer.Call(setup, "initialize", initialize)
				if group.initErr != nil {
					process.Close()
				}
				close(group.ready)
			})
			log.Printf("shared backend started target=%s", p.backend.ID)
		}
		p.mu.Unlock()

		if group.process.Context.Err() == nil {
			select {
			case <-group.ready:
				return group, group.initErr
			case <-ctx.Done():
				return nil, acp.Failure(-32603, ctx.Err().Error())
			}
		}
		// The previous process may still be shutting down: wait until it exits before launching a replacement.
		select {
		case <-group.stopped:
		case <-ctx.Done():
			return nil, acp.Failure(-32603, ctx.Err().Error())
		}
	}
}

// serve exposes a synthetic ACP endpoint for each pooled client.
// initialize returns the shared process's hello directly; subsequent messages dispatch into shared as notifications or requests.
func (p *Pool) serve(ctx context.Context, _ string, reader io.Reader, writer io.Writer) error {
	a := &attachment{peer: acp.NewPeer(reader, writer), updates: make(chan []acp.Message, 128)}
	a.ctx, a.cancel = context.WithCancel(ctx)
	defer a.cancel()
	if closer, ok := reader.(io.Closer); ok {
		defer context.AfterFunc(a.ctx, func() { _ = closer.Close() })()
	}
	go a.writeUpdates()

	var group *shared
	var workers sync.WaitGroup
	readErr := a.peer.Read(func(msg acp.Message) {
		if msg.Method == "initialize" {
			if group != nil {
				a.peer.Reply(msg.ID, nil, acp.Failure(-32600, "already initialized"))
				return
			}
			g, err := p.get(a.ctx)
			if err != nil {
				a.peer.Reply(msg.ID, nil, err)
				return
			}
			group = g
			a.peer.Reply(msg.ID, g.hello, nil)
			return
		}
		if group == nil {
			if msg.ID != nil {
				a.peer.Reply(msg.ID, nil, acp.Failure(-32600, "initialize first"))
			}
			return
		}
		if msg.ID == nil {
			group.notify(a, msg)
			return
		}
		group.request(a, msg, &workers)
	})
	a.cancel()
	workers.Wait()
	if group != nil {
		group.release(a)
	}
	if readErr != nil && ctx.Err() == nil {
		return fmt.Errorf("pooled client: %w", readErr)
	}
	return ctx.Err()
}

func (p *Pool) Catalog() json.RawMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.catalog
}

func (p *Pool) rememberCatalog(result json.RawMessage) {
	options := acp.Decode[acp.Object](result)["configOptions"]
	if len(options) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.catalog = options
}
