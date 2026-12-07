package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"sync"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
)

type router struct {
	ctx            context.Context
	front          *acp.Peer
	backends       []backend.Definition
	defaultBackend *backend.Definition
	init           acp.Object
	sessions       map[string]*session
	workers        sync.WaitGroup
	processes      sync.WaitGroup
	store          Store
	options        Options
}

func (r *router) find(id string) *backend.Definition {
	for i := range r.backends {
		if r.backends[i].ID == id {
			return &r.backends[i]
		}
	}
	return nil
}

func (r *router) async(work func()) {
	r.workers.Add(1)
	go func() {
		defer r.workers.Done()
		work()
	}()
}

func (r *router) shutdown() {
	r.workers.Wait()
	for _, s := range r.sessions {
		s.closeBackends()
	}
	r.processes.Wait()
	for _, s := range r.sessions {
		s.releaseSessionRecord()
	}
}

type Options struct {
	Review           bool
	KeepBackendsWarm bool
	Archive          bool
	// HideTools lists ACP tool kinds hidden from the client.
	// Hidden tool calls do not create tool cards unless they later require user approval, in which case the card is revealed first.
	HideTools    []string
	ModelCatalog func(string) json.RawMessage
	Sessions     *Registry
}

// Serve drives one ACP client connection and owns all active sessions on that connection.
// On client disconnect it waits for in-flight requests to finish before closing backends and releasing session locks.
func Serve(ctx context.Context, in io.Reader, out io.Writer, definitions []backend.Definition, defaultID string, store Store, options Options) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r := &router{ctx: ctx, front: acp.NewPeer(in, out), backends: definitions, store: store, options: options, sessions: make(map[string]*session)}
	r.defaultBackend = r.find(defaultID)
	if r.defaultBackend == nil {
		return fmt.Errorf("unknown backend %q", defaultID)
	}
	log.Printf("ACP started default_backend=%s keep_backends_warm=%t", r.defaultBackend.ID, options.KeepBackendsWarm)
	err := r.front.Read(r.handle)
	cancel()
	r.shutdown()
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}
