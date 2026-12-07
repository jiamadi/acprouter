package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
	"github.com/jiamadi/acpcli/internal/skill"
)

type session struct {
	router *router
	id     string
	params acp.Object
	// op serializes backend switches and session requests.
	// Turns hold turn.mu separately so cancellation reaches the backend immediately even while op is held.
	op      sync.Mutex
	backend *connection
	warm    map[string]*connection
	started bool

	stateMu       sync.Mutex
	busy          bool
	activeBackend string
	baseConfig    json.RawMessage
	modelOpts     map[string]bool
	pending       []pendingOption

	turn promptTurn
	handoffState

	skills        skill.Catalog
	historyReplay []acp.Message
	promptTitle   atomic.Pointer[string]
	ctx           context.Context
	cancel        context.CancelFunc
	attached      bool
	releaseRecord func()
}

func (r *router) newSession(msg acp.Message, params acp.Object) {
	cwd := acp.Decode[string](params["cwd"])
	if r.init == nil || !filepath.IsAbs(cwd) {
		r.front.Reply(msg.ID, nil, acp.Failure(-32602, "initialize first and supply an absolute workspace path"))
		return
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		r.front.Reply(msg.ID, nil, acp.Failure(-32603, err.Error()))
		return
	}
	ctx, cancel := context.WithCancel(r.ctx)
	s := &session{router: r, id: hex.EncodeToString(id), params: params, ctx: ctx, cancel: cancel, attached: true}
	releaseClaim, err := r.options.Sessions.acquire(ctx, s.id, s)
	if err != nil {
		cancel()
		r.front.Reply(msg.ID, nil, acp.Failure(-32603, err.Error()))
		return
	}
	releaseLock, err := r.store.lock(s.id)
	if err != nil {
		releaseClaim()
		cancel()
		r.front.Reply(msg.ID, nil, acp.Failure(-32603, err.Error()))
		return
	}
	s.releaseRecord = func() {
		releaseLock()
		releaseClaim()
	}
	r.sessions[s.id] = s
	s.op.Lock()
	s.beginOp()
	init := r.init
	r.async(func() {
		s.skills = skill.Load(cwd)
		result, err := s.connect(r.defaultBackend, init, "")
		if err != nil && r.options.ModelCatalog != nil {
			for i := range r.backends {
				spec := &r.backends[i]
				if spec.ID == r.defaultBackend.ID || len(r.options.ModelCatalog(spec.ID)) == 0 {
					continue
				}
				result, err = s.connect(spec, init, "")
				if err == nil {
					break
				}
			}
		}
		if err != nil && r.options.Review {
			s.releaseSessionRecord()
			_, _ = s.finishPending(init, false)
			s.reply(msg.ID, nil, err, false)
			return
		}
		if err != nil {
			log.Printf("%s: %s", r.defaultBackend.Name, err.Message)
			fallback := acp.Raw(s.options(r.defaultBackend, nil))
			s.syncActiveConfig(r.defaultBackend.ID, fallback, nil)
			result = acp.Object{"sessionId": acp.Raw(s.id), "configOptions": fallback}
		}
		_, updates := s.finishPending(init, true)
		if s.backend != nil {
			s.backend.mu.Lock()
			if len(s.backend.configSnapshot) != 0 {
				result["configOptions"] = s.backend.configSnapshot
			}
			s.backend.mu.Unlock()
		}
		s.reply(msg.ID, acp.Raw(result), nil, true, updates...)
	})
}

func (r *router) listSessions(msg acp.Message, params acp.Object) {
	records, err := r.store.List()
	if err != nil {
		r.front.Reply(msg.ID, nil, acp.Failure(-32603, err.Error()))
		return
	}
	items := []map[string]string{}
	cwd := acp.Decode[string](params["cwd"])
	for _, record := range records {
		if cwd == "" || sameWorkspace(cwd, record.CWD) {
			items = append(items, map[string]string{"sessionId": record.ID, "cwd": record.CWD})
		}
	}
	r.front.Reply(msg.ID, acp.Raw(map[string]any{"sessions": items}), nil)
}

func sameWorkspace(requested, stored string) bool {
	if !filepath.IsAbs(requested) {
		return false
	}
	if filepath.Clean(requested) == stored {
		return true
	}
	requestedInfo, err := os.Stat(requested)
	if err != nil || !requestedInfo.IsDir() {
		return false
	}
	storedInfo, err := os.Stat(stored)
	return err == nil && os.SameFile(requestedInfo, storedInfo)
}

func (r *router) loadSession(msg acp.Message, params acp.Object) {
	if r.store == "" {
		r.front.Reply(msg.ID, nil, acp.Failure(-32601, "session/load is unavailable without a session registry"))
		return
	}
	if r.init == nil {
		r.front.Reply(msg.ID, nil, acp.Failure(-32602, "initialize before calling session/load"))
		return
	}
	id := acp.Decode[string](params["sessionId"])
	if existing := r.sessions[id]; existing != nil {
		if !existing.op.TryLock() {
			r.front.Reply(msg.ID, nil, acp.Failure(-32603, "session is busy"))
			return
		}
		active := existing.hasReleaseRecord()
		if !active {
			existing.closeBackends()
		}
		existing.op.Unlock()
		if active {
			r.front.Reply(msg.ID, nil, acp.Failure(-32603, "session is already attached"))
			return
		}
	}
	if _, _, rpcErr := r.validateLoad(id, acp.Decode[string](params["cwd"])); rpcErr != nil {
		r.front.Reply(msg.ID, nil, rpcErr)
		return
	}
	delete(params, "sessionId")
	ctx, cancel := context.WithCancel(r.ctx)
	s := &session{router: r, id: id, params: params, started: true, ctx: ctx, cancel: cancel, attached: true}
	s.op.Lock()
	s.beginOp()
	r.sessions[id] = s
	init := r.init
	r.async(func() {
		fail := func(rpcErr *acp.Error) {
			s.releaseSessionRecord()
			_, _ = s.finishPending(init, false)
			s.reply(msg.ID, nil, rpcErr, false)
		}
		record, spec, rpcErr := s.claimLoad(id, acp.Decode[string](params["cwd"]))
		if rpcErr != nil {
			fail(rpcErr)
			return
		}
		if record.Handoff != nil {
			s.handoffState = *record.Handoff
		}
		s.skills = skill.Load(record.CWD)
		result, rpcErr := s.connect(spec, init, record.NativeID)
		if rpcErr != nil && record.NativeID != "" && record.Handoff != nil && record.Handoff.Native[record.Backend].Seen == 0 && s.ctx.Err() == nil {
			result, rpcErr = s.connect(spec, init, "")
		}
		if rpcErr != nil && s.canReplayArchive() {
			s.historyReplay = nil
			rpcErr = s.restoreHistory(nil, init, record.Backend, record.NativeID)
			if rpcErr == nil {
				fallback := acp.Raw(s.options(spec, nil))
				s.syncActiveConfig(spec.ID, fallback, nil)
				result = acp.Object{"configOptions": fallback}
			}
		}
		delete(result, "sessionId")
		var updates []acp.Message
		if rpcErr != nil {
			s.releaseSessionRecord()
			_, _ = s.finishPending(init, false)
		} else {
			_, updates = s.finishPending(init, true)
			if s.backend != nil {
				s.backend.mu.Lock()
				if len(s.backend.configSnapshot) != 0 {
					result["configOptions"] = s.backend.configSnapshot
				}
				s.backend.mu.Unlock()
			}
		}
		s.reply(msg.ID, acp.Raw(result), rpcErr, rpcErr == nil, updates...)
	})
}

func (r *router) validateLoad(id, cwd string) (sessionRecord, *backend.Definition, *acp.Error) {
	record, err := r.store.load(id)
	if err != nil {
		return sessionRecord{}, nil, acp.Failure(-32603, err.Error())
	}
	spec := r.find(record.Backend)
	if spec == nil {
		return sessionRecord{}, nil, acp.Failure(-32602, "session backend is not configured: "+record.Backend)
	}
	if !sameWorkspace(cwd, record.CWD) {
		return sessionRecord{}, nil, acp.Failure(-32602, "session/load requires the original workspace: "+record.CWD)
	}
	return record, spec, nil
}

func (s *session) claimLoad(id, cwd string) (sessionRecord, *backend.Definition, *acp.Error) {
	releaseClaim, err := s.router.options.Sessions.acquire(s.ctx, id, s)
	if err != nil {
		return sessionRecord{}, nil, acp.Failure(-32603, err.Error())
	}
	releaseLock, err := s.router.store.lock(id)
	if err != nil {
		releaseClaim()
		return sessionRecord{}, nil, acp.Failure(-32603, err.Error())
	}
	s.setReleaseRecord(func() {
		releaseLock()
		releaseClaim()
	})
	return s.router.validateLoad(id, cwd)
}

func (s *session) setReleaseRecord(release func()) {
	s.stateMu.Lock()
	s.releaseRecord = release
	s.stateMu.Unlock()
}

func (s *session) releaseSessionRecord() {
	s.stateMu.Lock()
	release := s.releaseRecord
	s.releaseRecord = nil
	s.attached = false
	cancel := s.cancel
	s.stateMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if release != nil {
		release()
	}
}

// detach cancels any active work on the session, waits for backend processes and mounts to close,
// and releases the session lock so a reconnecting client can take over cleanly.
func (s *session) detach() {
	s.turn.cancel()
	if s.cancel != nil {
		s.cancel()
	}
	s.op.Lock()
	defer s.op.Unlock()
	s.closeBackends()
	s.waitBackends()
	s.releaseSessionRecord()
}
