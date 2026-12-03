package session

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"path/filepath"
	"sync"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/skill"
)

type session struct {
	router *router
	id     string
	params acp.Object
	// op serializes attachment changes and requests. The turn has its own
	// lock so cancellation can arrive while a request holds op.
	op      sync.Mutex
	backend *connection
	warm    map[string]*connection
	started bool

	turn promptTurn
	handoffState

	skills        skill.Catalog
	historyReplay []acp.Message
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
		if err != nil {
			log.Printf("%s: %s", r.defaultBackend.Name, err.Message)
			result = acp.Object{"sessionId": acp.Raw(s.id), "configOptions": acp.Raw(s.options(r.defaultBackend, nil))}
		}
		s.reply(msg.ID, acp.Raw(result), nil, true)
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
		if cwd == "" || filepath.Clean(cwd) == record.CWD {
			items = append(items, map[string]string{"sessionId": record.ID, "cwd": record.CWD})
		}
	}
	r.front.Reply(msg.ID, acp.Raw(map[string]any{"sessions": items}), nil)
}

func (r *router) loadSession(msg acp.Message, params acp.Object) {
	id := acp.Decode[string](params["sessionId"])
	if existing := r.sessions[id]; existing != nil {
		if !existing.op.TryLock() {
			r.front.Reply(msg.ID, nil, acp.Failure(-32603, "session is busy"))
			return
		}
		active := existing.releaseRecord != nil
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
	if r.init == nil || spec == nil || filepath.Clean(acp.Decode[string](params["cwd"])) != record.CWD {
		release()
		r.front.Reply(msg.ID, nil, acp.Failure(-32602, "load requires initialization, the original workspace and its backend"))
		return
	}
	delete(params, "sessionId")
	s := &session{router: r, id: id, params: params, started: true, releaseRecord: release}
	if record.Handoff != nil {
		s.handoffState = *record.Handoff
	}
	s.op.Lock()
	r.sessions[id] = s
	init := r.init
	r.async(func() {
		s.skills = skill.Load(record.CWD)
		result, rpcErr := s.connect(spec, init, record.NativeID)
		if rpcErr != nil && s.canReplayArchive() {
			s.historyReplay = nil
			rpcErr = s.restoreHistory(nil, init, record.Backend, record.NativeID)
			if rpcErr == nil {
				result = acp.Object{"configOptions": acp.Raw(s.options(spec, nil))}
			}
		}
		delete(result, "sessionId")
		if rpcErr != nil {
			s.releaseSessionRecord()
		}
		s.reply(msg.ID, acp.Raw(result), rpcErr, rpcErr == nil)
	})
}

func (s *session) releaseSessionRecord() {
	if s.releaseRecord != nil {
		s.releaseRecord()
		s.releaseRecord = nil
	}
}
