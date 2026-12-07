package session

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"os"
	"sync"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
	"github.com/jiamadi/acpcli/internal/review"
)

type connection struct {
	review          *review.Workspace
	reviewStream    *reviewStream
	reviewUse       sync.RWMutex
	spec            *backend.Definition
	peer            *acp.Peer
	close           func()
	ctx             context.Context
	done            chan struct{}
	nativeID        string
	embeddedContext bool
	tools           *toolFilter // guarded by mu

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
	b, result, _, err := s.openBackend(spec, init, resumeID, false)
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

func (s *session) openBackend(spec *backend.Definition, init acp.Object, resumeID string, suppressReplay bool) (*connection, acp.Object, bool, *acp.Error) {
	cwd := acp.Decode[string](s.params["cwd"])
	params := s.params
	var workspace *review.Workspace
	if s.router.options.Review {
		capabilities := acp.Decode[acp.Object](init["clientCapabilities"])
		fs := acp.Decode[acp.Object](capabilities["fs"])
		if !acp.Decode[bool](fs["writeTextFile"]) {
			return nil, nil, false, acp.Failure(-32603, "review mode requires the client fs.writeTextFile capability")
		}
		var key string
		if s.id != "" {
			key = s.id + "\x00" + spec.ID
		}
		var err error
		workspace, err = review.OpenKeyed(s.ctx, cwd, key)
		if err != nil {
			return nil, nil, false, acp.Failure(-32603, err.Error())
		}
		cwd, params = workspace.Mount, workspace.ToBackend(params)
		init = maps.Clone(init)
		capabilities["fs"] = acp.Raw(map[string]bool{"readTextFile": true, "writeTextFile": true})
		capabilities["terminal"] = acp.Raw(false)
		init["clientCapabilities"] = acp.Raw(capabilities)
	}
	process, err := backend.Start(s.ctx, cwd, spec)
	if err != nil {
		closeReview(workspace)
		log.Printf("backend launch failed session=%s target=%s error=%q", s.id, spec.ID, err.Error())
		return nil, nil, false, acp.Failure(-32603, spec.Name+": "+err.Error())
	}
	b := &connection{tools: newToolFilter(s.router.options.HideTools), review: workspace, spec: spec, peer: process.Peer, ctx: process.Context, done: make(chan struct{}), suppressReplay: suppressReplay}
	if workspace != nil {
		b.reviewStream = newReviewStream(s, b)
	}
	b.close = func() {
		process.Close()
		b.reviewStream.close()
	}
	s.router.processes.Add(1)
	go func() {
		defer s.router.processes.Done()
		defer close(b.done)
		defer func() {
			b.reviewStream.close()
			b.reviewUse.Lock()
			defer b.reviewUse.Unlock()
			closeReview(workspace)
		}()
		if err := process.Serve(func(msg acp.Message) { s.fromBackend(b, msg) }); err != nil && s.ctx.Err() == nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, os.ErrClosed) {
				log.Printf("%s: %v", spec.Name, err)
			}
		}
	}()
	loadCalled := false
	result, nativeID, rpcErr := process.OpenSession(init, params, resumeID, func() {
		loadCalled = true
		b.mu.Lock()
		defer b.mu.Unlock()
		b.nativeID = resumeID
		b.collectReplay = s.tracksHistory()
		b.active = !suppressReplay && !b.collectReplay
	})
	if rpcErr != nil {
		log.Printf("backend setup failed session=%s target=%s code=%d", s.id, spec.ID, rpcErr.Code)
		b.close()
		<-b.done
		loadFailed := resumeID != "" && (loadCalled || rpcErr.Message == "backend does not support session/load")
		return nil, nil, loadFailed, rpcErr
	}

	b.mu.Lock()
	b.nativeID = nativeID
	b.embeddedContext = process.EmbeddedContext
	b.suppressReplay = false
	b.collectReplay = false
	b.mu.Unlock()
	result = s.applyApprovalMode(b, result)
	result["sessionId"] = acp.Raw(s.id)
	namespaceLegacyModels(result, spec.ID)
	b.mu.Lock()
	result["configOptions"] = s.snapshotConfig(b, result["configOptions"])
	b.mu.Unlock()
	return b, result, false, nil
}

// applyApprovalMode sends the configured approval mode to the backend before the client sees the session.
// Unknown modes are logged without failing startup; when auto-approval is enabled,
// subsequent session/request_permission calls are still answered directly by the router.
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
	return rewriteReplayMessages(b.review, replay)
}

func closeReview(w *review.Workspace) {
	if w != nil {
		if err := w.Close(); err != nil {
			log.Printf("review workspace cleanup: %v", err)
		}
	}
}
