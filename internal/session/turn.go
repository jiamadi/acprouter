package session

import (
	"encoding/json"
	"log"
	"slices"
	"strings"
	"sync"

	"github.com/jiamadi/acpcli/internal/acp"
)

// promptTurn tracks cancellation from request acceptance through backend
// dispatch. Cancellation can run while the session operation lock is held.
type promptTurn struct {
	mu        sync.Mutex
	pending   bool
	cancelled bool
	backend   *connection
	assistant strings.Builder
	events    []acp.Object
}

func (t *promptTurn) begin() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pending = true
}

func (t *promptTurn) finish() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pending = false
	t.cancelled = false
	t.backend = nil
	t.assistant.Reset()
	t.events = nil
}

func (t *promptTurn) cancel() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.pending || t.cancelled {
		return
	}
	t.cancelled = true
	if b := t.backend; b != nil {
		_ = b.peer.Send(acp.Message{
			Method: "session/cancel",
			Params: acp.Raw(map[string]string{"sessionId": b.nativeID}),
		})
	}
}

func (s *session) prompt(b *connection, params acp.Object, userText string, originalPrompt []acp.Object) (json.RawMessage, *acp.Error) {
	t := &s.turn
	t.mu.Lock()
	if t.cancelled {
		t.mu.Unlock()
		return acp.Raw(map[string]string{"stopReason": "cancelled"}), nil
	}
	var index int
	if s.tracksHistory() {
		if len(s.History) != 0 && s.History[len(s.History)-1].Pending {
			t.mu.Unlock()
			return nil, acp.Failure(-32603, "previous turn status is unknown; reload this session before sending another prompt")
		}
		index = len(s.History)
		number := s.nextTurn()
		previousNumber := s.LastTurn
		s.LastTurn = number
		if s.router.options.Archive {
			t.events = originalPrompt
		}
		s.History = append(s.History, historyTurn{Number: number, Backend: b.spec.ID, NativeID: b.nativeID, Pending: true})
		if err := s.saveBinding(b.spec, b.nativeID); err != nil {
			s.History = s.History[:index]
			s.LastTurn = previousNumber
			t.mu.Unlock()
			return nil, err
		}
		s.markPrompt(params, number, s.handoffText(b))
	}
	wait, err := b.peer.Start("session/prompt", acp.Raw(params))
	if err == nil {
		s.started = true
		t.backend = b
	}
	t.mu.Unlock()
	if err != nil {
		return nil, err
	}
	result, err := wait(b.ctx)
	if err == nil && s.tracksHistory() {
		t.mu.Lock()
		assistant := t.assistant.String()
		events := slices.Clone(t.events)
		t.mu.Unlock()
		turn := &s.History[index]
		turn.Pending = false
		turn.Cancelled = acp.Decode[string](acp.Decode[acp.Object](result)["stopReason"]) == "cancelled"
		turn.Events = events
		if !turn.Cancelled {
			s.rememberTurn(handoffTurn{Number: turn.Number, User: userText, Assistant: assistant})
			s.Native[b.spec.ID] = nativeBinding{ID: b.nativeID, Seen: turn.Number}
		}
		if saveErr := s.saveBinding(b.spec, b.nativeID); saveErr != nil {
			turn.Pending = true
			log.Printf("history save failed session=%s code=%d", s.id, saveErr.Code)
			return nil, saveErr
		}
	}
	return result, err
}

func (t *promptTurn) captureEvent(b *connection, event acp.Object) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.backend == b {
		t.events = append(t.events, event)
	}
}
