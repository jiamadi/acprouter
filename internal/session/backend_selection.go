package session

import (
	"log"
	"maps"
	"path/filepath"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
)

// Backend selection and ownership are serialized by the session op lock to prevent concurrent switches.
// The warm map retains recently used backend connections so switching models back and forth avoids restarting processes.
func (s *session) selectBackend(spec *backend.Definition, init acp.Object) (acp.Object, *acp.Error) {
	b := s.warm[spec.ID]
	if s.backend != nil && s.backend.spec.ID == spec.ID {
		b = s.backend
	}
	if b == nil || b.ctx.Err() != nil {
		if b != nil {
			<-b.done
		}
		log.Printf("backend starting session=%s target=%s", s.id, spec.ID)
		return s.connect(spec, init, "")
	}
	if b != s.backend {
		if err := s.saveBinding(spec, b.nativeID); err != nil {
			return nil, err
		}
		s.activateBackend(b)
	}
	log.Printf("backend reused session=%s target=%s", s.id, spec.ID)
	b.mu.Lock()
	defer b.mu.Unlock()
	return acp.Object{"configOptions": b.configSnapshot}, nil
}

func (s *session) activateBackend(next *connection) {
	if old := s.backend; old != nil && old != next {
		old.mu.Lock()
		old.active = false
		old.parked = s.router.options.KeepBackendsWarm
		old.mu.Unlock()
		if !s.router.options.KeepBackendsWarm {
			old.close()
		}
	}
	if s.router.options.KeepBackendsWarm {
		if s.warm == nil {
			s.warm = make(map[string]*connection)
		}
		s.warm[next.spec.ID] = next
	}
	next.mu.Lock()
	next.parked = false
	snapshot := next.configSnapshot
	modelOpts := maps.Clone(next.modelOptions)
	next.mu.Unlock()
	s.backend = next
	s.syncActiveConfig(next.spec.ID, snapshot, modelOpts)
}

func (s *session) saveBinding(spec *backend.Definition, nativeID string) *acp.Error {
	var handoff *handoffState
	if s.tracksHistory() {
		state := s.handoffState
		state.Native = maps.Clone(s.Native)
		if state.Native == nil {
			state.Native = make(map[string]nativeBinding)
		}
		if state.Native[spec.ID].ID != nativeID {
			state.Native[spec.ID] = nativeBinding{ID: nativeID}
		}
		handoff = &state
	}
	if s.router.store != "" {
		cwd := filepath.Clean(acp.Decode[string](s.params["cwd"]))
		record := sessionRecord{ID: s.id, CWD: cwd, Backend: spec.ID, NativeID: nativeID, Handoff: handoff}
		if handoff != nil {
			persisted := *handoff
			persisted.Turns = nil
			record.Handoff = &persisted
		}
		if err := s.router.store.save(record); err != nil {
			return acp.Failure(-32603, "save session: "+err.Error())
		}
	}
	if handoff != nil {
		s.handoffState = *handoff
	}
	return nil
}

func (s *session) closeBackends() {
	if s.backend != nil {
		s.backend.close()
	}
	for _, b := range s.warm {
		if b != s.backend {
			b.close()
		}
	}
}

func (s *session) waitBackends() {
	if s.backend != nil {
		<-s.backend.done
	}
	for _, b := range s.warm {
		<-b.done
	}
}
