package session

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"sync"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
)

type connection struct {
	spec     *backend.Definition
	peer     *acp.Peer
	close    func()
	ctx      context.Context
	done     chan struct{}
	nativeID string

	mu             sync.Mutex
	active         bool
	parked         bool
	configSnapshot json.RawMessage
	nativeConfig   json.RawMessage
	suppressReplay bool
	collectReplay  bool
	replay         []acp.Message
	queued         []acp.Message
	commands       []acp.Object
	modelOptions   map[string]bool
}

func (s *session) connect(spec *backend.Definition, init acp.Object, resumeID string) (acp.Object, *acp.Error) {
	b, result, err := s.openBackend(spec, init, resumeID, false)
	if err != nil {
		return nil, err
	}
	if resumeID != "" && s.tracksHistory() {
		if err := s.restoreHistory(b, init, spec.ID, resumeID); err != nil {
			b.close()
			return nil, err
		}
	}
	if resumeID == "" || s.tracksHistory() {
		if err := s.saveBinding(spec, b.nativeID); err != nil {
			b.close()
			return nil, err
		}
	}
	s.activateBackend(b)
	return result, nil
}

func (s *session) openBackend(spec *backend.Definition, init acp.Object, resumeID string, suppressReplay bool) (*connection, acp.Object, *acp.Error) {
	process, err := backend.Start(s.router.ctx, acp.Decode[string](s.params["cwd"]), spec)
	if err != nil {
		log.Printf("backend launch failed session=%s target=%s error=%q", s.id, spec.ID, err.Error())
		return nil, nil, acp.Failure(-32603, spec.Name+": "+err.Error())
	}
	b := &connection{spec: spec, peer: process.Peer, ctx: process.Context, close: process.Close, done: make(chan struct{}), suppressReplay: suppressReplay}
	s.router.processes.Add(1)
	go func() {
		defer s.router.processes.Done()
		defer close(b.done)
		if err := process.Serve(func(msg acp.Message) { s.fromBackend(b, msg) }); err != nil && s.router.ctx.Err() == nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, os.ErrClosed) {
				log.Printf("%s: %v", spec.Name, err)
			}
		}
	}()
	result, nativeID, rpcErr := process.OpenSession(init, s.params, resumeID, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.nativeID = resumeID
		b.collectReplay = s.tracksHistory()
		b.active = !suppressReplay && !b.collectReplay
	})
	if rpcErr != nil {
		log.Printf("backend setup failed session=%s target=%s code=%d", s.id, spec.ID, rpcErr.Code)
	}
	if rpcErr != nil {
		b.close()
		return nil, nil, rpcErr
	}

	b.mu.Lock()
	b.nativeID = nativeID
	b.suppressReplay = false
	b.collectReplay = false
	b.mu.Unlock()
	result = s.applyApprovalMode(b, result)
	result["sessionId"] = acp.Raw(s.id)
	namespaceLegacyModels(result, spec.ID)
	b.mu.Lock()
	result["configOptions"] = s.snapshotConfig(b, result["configOptions"])
	b.mu.Unlock()
	return b, result, nil
}

// applyApprovalMode pushes the backend's configured approval mode before the
// client sees the session. A backend that does not offer that mode keeps
// running; auto-reply still covers permission requests when the level says so.
func (s *session) applyApprovalMode(b *connection, result acp.Object) acp.Object {
	mode := b.spec.Approval.Mode
	if mode == "" {
		return result
	}
	response, err := b.peer.Call(b.ctx, "session/set_config_option", acp.Raw(map[string]string{
		"sessionId": b.nativeID, "configId": "mode", "value": mode,
	}))
	if err != nil {
		log.Printf("approval mode skipped session=%s target=%s mode=%s code=%d message=%s", s.id, b.spec.ID, mode, err.Code, err.Message)
		return result
	}
	if options := acp.Decode[acp.Object](response)["configOptions"]; len(options) != 0 {
		result["configOptions"] = options
	}
	return result
}

func (b *connection) takeReplay() []acp.Message {
	b.mu.Lock()
	defer b.mu.Unlock()
	replay := b.replay
	b.replay = nil
	return replay
}
