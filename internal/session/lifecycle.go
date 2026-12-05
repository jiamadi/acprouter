package session

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/jiamadi/acpcli/internal/acp"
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
	s := &session{router: r, id: hex.EncodeToString(id), params: params}
	release, err := r.store.lock(s.id)
	if err != nil {
		r.front.Reply(msg.ID, nil, acp.Failure(-32603, err.Error()))
		return
	}
	s.releaseRecord = release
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
	release, err := r.store.lock(id)
	if err != nil {
		r.front.Reply(msg.ID, nil, acp.Failure(-32603, err.Error()))
		return
	}
	record, err := r.store.load(id)
	if err != nil {
		release()
		r.front.Reply(msg.ID, nil, acp.Failure(-32603, err.Error()))
		return
	}
	spec := r.find(record.Backend)
	if spec == nil {
		release()
		r.front.Reply(msg.ID, nil, acp.Failure(-32602, "session backend is not configured: "+record.Backend))
		return
	}
	if !sameWorkspace(acp.Decode[string](params["cwd"]), record.CWD) {
		release()
		r.front.Reply(msg.ID, nil, acp.Failure(-32602, "session/load requires the original workspace: "+record.CWD))
		return
	}
	delete(params, "sessionId")
	s := &session{router: r, id: id, params: params, started: true, releaseRecord: release}
	if record.Handoff != nil {
		s.handoffState = *record.Handoff
	}
	s.op.Lock()
	s.beginOp()
	r.sessions[id] = s
	init := r.init
	r.async(func() {
		s.skills = skill.Load(record.CWD)
		result, rpcErr := s.connect(spec, init, record.NativeID)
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

func (s *session) releaseSessionRecord() {
	s.stateMu.Lock()
	release := s.releaseRecord
	s.releaseRecord = nil
	s.stateMu.Unlock()
	if release != nil {
		release()
	}
}
