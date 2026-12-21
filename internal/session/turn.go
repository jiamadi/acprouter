package session

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/review"
)

// promptTurn tracks a prompt from acceptance through backend dispatch.
// Cancellation must work independently of the session op lock: the backend may be waiting on a client callback
// while holding op, yet clicking cancel must deliver session/cancel to the backend immediately.
type promptTurn struct {
	mu         sync.Mutex
	pending    bool
	reviewOpen bool
	cancelled  bool
	backend    *connection
	assistant  strings.Builder
	events     []acp.Object
}

func (t *promptTurn) isPending() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.pending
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
	t.reviewOpen = false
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
	var reviewTurn *review.Turn
	if b.review != nil {
		b.reviewUse.RLock()
		defer b.reviewUse.RUnlock()
		if b.ctx.Err() != nil {
			return nil, acp.Failure(-32603, "review backend disconnected")
		}
		var err error
		reviewTurn, err = b.review.Begin()
		if err != nil {
			return nil, acp.Failure(-32603, "prepare review workspace: "+err.Error())
		}
	}
	t.mu.Lock()
	if t.cancelled {
		t.mu.Unlock()
		return acp.Raw(map[string]string{"stopReason": "cancelled"}), nil
	}
	var index, previousNumber int
	if s.tracksHistory() {
		if len(s.History) != 0 && s.History[len(s.History)-1].Pending {
			t.mu.Unlock()
			return nil, acp.Failure(-32603, "previous turn status is unknown; reload this session before sending another prompt")
		}
		index = len(s.History)
		number := s.nextTurn()
		previousNumber = s.LastTurn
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
		s.rememberPromptTitle(userText)
		s.markPrompt(params, number, s.handoffText(b))
	}
	if b.review != nil {
		params = b.review.ToBackend(params)
	}
	wait, err := b.peer.Start("session/prompt", acp.Raw(params))
	if err == nil {
		s.markStarted()
		t.backend = b
		t.reviewOpen = reviewTurn != nil
	} else if s.tracksHistory() {
		s.History = s.History[:index]
		s.LastTurn = previousNumber
		if saveErr := s.saveBinding(b.spec, b.nativeID); saveErr != nil {
			log.Printf("history rollback save failed session=%s code=%d", s.id, saveErr.Code)
		}
	}
	t.mu.Unlock()
	if err != nil {
		return nil, err
	}
	result, err := wait(b.ctx)
	b.reviewStream.flush(true)
	var writebackErr *acp.Error
	if reviewTurn != nil {
		t.mu.Lock()
		t.reviewOpen = false
		apply := err == nil && !t.cancelled && acp.Decode[string](acp.Decode[acp.Object](result)["stopReason"]) != "cancelled"
		t.mu.Unlock()
		if reviewErr := b.review.Finish(reviewTurn, apply, func(path, content string) error {
			ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
			defer cancel()
			_, rpcErr := s.router.front.Call(ctx, "fs/write_text_file", acp.Raw(map[string]string{
				"sessionId": s.id, "path": path, "content": content,
			}))
			if rpcErr != nil {
				return errors.New(rpcErr.Message)
			}
			return nil
		}); reviewErr != nil {
			if err != nil {
				log.Printf("review workspace session=%s: %v", s.id, reviewErr)
			} else {
				writebackErr = acp.Failure(-32603, "review writeback incomplete: "+reviewErr.Error())
			}
		}
	}
	if s.tracksHistory() {
		t.mu.Lock()
		assistant := t.assistant.String()
		events := slices.Clone(t.events)
		t.mu.Unlock()
		turn := &s.History[index]
		turn.Pending = false
		turn.Cancelled = err != nil || acp.Decode[string](acp.Decode[acp.Object](result)["stopReason"]) == "cancelled"
		turn.Events = events
		if !turn.Cancelled {
			s.rememberTurn(handoffTurn{Number: turn.Number, User: userText, Assistant: assistant})
			s.Native[b.spec.ID] = nativeBinding{ID: b.nativeID, Seen: turn.Number}
		}
		if saveErr := s.saveBinding(b.spec, b.nativeID); saveErr != nil {
			log.Printf("history save failed session=%s code=%d", s.id, saveErr.Code)
			if err == nil {
				turn.Pending = true
				return nil, saveErr
			}
		}
	}
	if writebackErr != nil {
		return nil, writebackErr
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
