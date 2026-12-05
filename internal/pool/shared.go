package pool

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
)

type shared struct {
	process  *backend.Process
	remember func(json.RawMessage)
	ready    chan struct{}
	stopped  chan struct{}
	hello    []byte
	initErr  *acp.Error

	openSlot  chan struct{}
	mu        sync.Mutex
	opening   *attachment
	openingID string
	startup   []acp.Message
	replay    []acp.Message
	owners    map[string]*attachment
}

type attachment struct {
	peer    *acp.Peer
	ctx     context.Context
	cancel  context.CancelFunc
	updates chan []acp.Message
}

func (a *attachment) writeUpdates() {
	for {
		select {
		case batch := <-a.updates:
			for _, msg := range batch {
				if a.ctx.Err() != nil || a.peer.Send(msg) != nil {
					return
				}
			}
		case <-a.ctx.Done():
			return
		}
	}
}

// enqueue prevents a slow client from blocking the shared backend read loop.
// When the update queue fills up, the client is disconnected rather than buffering unboundedly or stalling other sessions.
func (a *attachment) enqueue(batch ...acp.Message) {
	select {
	case <-a.ctx.Done():
		return
	default:
	}
	select {
	case a.updates <- batch:
	default:
		a.cancel()
	}
}

func nativeSessionID(msg acp.Message) string {
	return acp.Decode[string](acp.Decode[acp.Object](msg.Params)["sessionId"])
}

// dispatch is the single entry point for all messages from the shared backend.
// Notifications route via owners[sessionId]; backend callbacks (with id) forward as requests to the owning client.
// Unowned callbacks immediately fail with -32601 so one client cannot touch another client's session.
func (g *shared) dispatch(msg acp.Message) {
	id := nativeSessionID(msg)
	g.mu.Lock()
	a := g.owners[id]
	if a == nil && id != "" && g.opening != nil {
		// When resuming, the native ID is known so replay goes to the opening attachment;
		// when creating a session, the ID is not assigned yet so only startup metadata updates are buffered
		// and delivered once open receives the sessionId.
		if g.openingID == id {
			a = g.opening
			if msg.ID == nil {
				g.replay = append(g.replay, msg)
				g.mu.Unlock()
				return
			}
		} else if g.openingID == "" && msg.ID == nil && isStartupUpdate(msg) && len(g.startup) < 128 {
			g.startup = append(g.startup, msg)
		}
	}
	g.mu.Unlock()
	if msg.ID != nil {
		if a == nil {
			g.process.Peer.Reply(msg.ID, nil, acp.Failure(-32601, "backend callback has no attached session"))
			return
		}
		go func() {
			res, err := a.peer.Call(a.ctx, msg.Method, msg.Params)
			g.process.Peer.Reply(msg.ID, res, err)
		}()
		return
	}
	if a == nil {
		return
	}
	a.enqueue(msg)
}

func isStartupUpdate(msg acp.Message) bool {
	if msg.Method != "session/update" {
		return false
	}
	update := acp.Decode[acp.Object](acp.Decode[acp.Object](msg.Params)["update"])
	switch acp.Decode[string](update["sessionUpdate"]) {
	case "available_commands_update", "config_option_update", "current_mode_update":
		return true
	default:
		return false
	}
}

func (g *shared) owns(a *attachment, id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return id != "" && g.owners[id] == a
}

func (g *shared) notify(a *attachment, msg acp.Message) {
	if msg.Method == "session/cancel" && g.owns(a, nativeSessionID(msg)) {
		_ = g.process.Peer.Send(msg)
	}
}

func (g *shared) request(a *attachment, msg acp.Message, workers *sync.WaitGroup) {
	if msg.Method == "session/new" || msg.Method == "session/load" {
		workers.Go(func() { g.open(a, msg) })
		return
	}
	if !g.owns(a, nativeSessionID(msg)) {
		a.enqueue(acp.ReplyMessage(msg.ID, nil, acp.Failure(-32602, "native session is not attached to this client")))
		return
	}
	// Dispatch prompt synchronously so the request reaches the backend before returning;
	// otherwise an immediately following session/cancel could overtake the prompt and be lost.
	wait, err := g.process.Peer.Start(msg.Method, msg.Params)
	if err != nil {
		a.enqueue(acp.ReplyMessage(msg.ID, nil, err))
		return
	}
	workers.Go(func() {
		res, err := wait(a.ctx)
		a.enqueue(acp.ReplyMessage(msg.ID, res, err))
	})
}

// open serializes session/new and session/load.
// Only one session open may run on the shared process at a time, and buffered startup updates
// are attached once the reply provides the native sessionId.
func (g *shared) open(a *attachment, msg acp.Message) {
	select {
	case g.openSlot <- struct{}{}:
	case <-a.ctx.Done():
		return
	case <-g.process.Context.Done():
		a.peer.Reply(msg.ID, nil, acp.Failure(-32603, "shared backend closed"))
		return
	}
	defer func() { <-g.openSlot }()
	id := nativeSessionID(msg)
	g.mu.Lock()
	if id != "" && g.owners[id] != nil {
		g.mu.Unlock()
		a.peer.Reply(msg.ID, nil, acp.Failure(-32603, "native session is already attached"))
		return
	}
	g.opening, g.openingID = a, id
	g.mu.Unlock()

	ctx, cancel := context.WithTimeout(g.process.Context, 30*time.Second)
	defer cancel()
	res, err := g.process.Peer.Call(ctx, msg.Method, msg.Params)
	if err == nil {
		g.remember(res)
	}
	g.mu.Lock()
	var updates []acp.Message
	if err == nil {
		if id == "" {
			id = acp.Decode[string](acp.Decode[acp.Object](res)["sessionId"])
		}
		if id != "" {
			g.owners[id] = a
			updates = g.replay
			for _, update := range g.startup {
				if nativeSessionID(update) == id {
					updates = append(updates, update)
				}
			}
		}
	}
	// Enqueue replay updates together with the session/new/load response as a single batch
	// so replay is observed before live updates without blocking the backend read loop.
	a.enqueue(append(updates, acp.ReplyMessage(msg.ID, res, err))...)
	g.opening, g.openingID = nil, ""
	g.startup, g.replay = nil, nil
	g.mu.Unlock()
}

func (g *shared) release(a *attachment) {
	g.mu.Lock()
	var ids []string
	for id, owner := range g.owners {
		if owner == a {
			ids = append(ids, id)
		}
	}
	g.mu.Unlock()
	for _, id := range ids {
		ctx, cancel := context.WithTimeout(g.process.Context, 3*time.Second)
		params := acp.Raw(map[string]string{"sessionId": id})
		_ = g.process.Peer.Send(acp.Message{Method: "session/cancel", Params: params})
		_, _ = g.process.Peer.Call(ctx, "session/close", params)
		cancel()
		g.mu.Lock()
		delete(g.owners, id)
		g.mu.Unlock()
	}
}
