package session

import (
	"encoding/json"
	"maps"
	"strings"

	"github.com/jiamadi/acpcli/internal/acp"
)

func (s *session) fromBackend(b *connection, msg acp.Message) {
	if len(msg.ID) != 0 {
		// Backends may call back to the client mid-prompt (permission prompts, file I/O, etc.).
		// Dispatch these on a separate goroutine so the backend read loop never deadlocks.
		go func() {
			params := acp.Decode[acp.Object](msg.Params)
			if id := acp.Decode[string](params["sessionId"]); id != "" {
				b.mu.Lock()
				active, nativeID := b.active, b.nativeID
				b.mu.Unlock()
				if !active {
					b.peer.Reply(msg.ID, nil, acp.Failure(-32603, "backend session is inactive"))
					return
				}
				if id == nativeID {
					params["sessionId"] = acp.Raw(s.id)
					msg.Params = acp.Raw(params)
				}
			}
			if b.review != nil {
				switch {
				case msg.Method == "fs/write_text_file" || msg.Method == "fs/read_text_file":
					s.turn.mu.Lock()
					if !s.turn.reviewOpen || s.turn.backend != b {
						s.turn.mu.Unlock()
						b.peer.Reply(msg.ID, nil, acp.Failure(-32603, "review file callbacks require an active prompt"))
						return
					}
					result, err := b.review.FileRequest(msg.Method, params)
					s.turn.mu.Unlock()
					if err != nil {
						b.peer.Reply(msg.ID, nil, acp.Failure(-32603, err.Error()))
					} else {
						b.peer.Reply(msg.ID, acp.Raw(result), nil)
					}
					return
				case strings.HasPrefix(msg.Method, "terminal/"):
					b.peer.Reply(msg.ID, nil, acp.Failure(-32601, "client terminals are disabled for review workspaces"))
					return
				default:
					msg.Params = acp.Raw(b.review.ToClient(params))
				}
			}
			if b.spec.Approval.Auto && msg.Method == "session/request_permission" {
				if result, ok := acp.AutoApproveResult(msg.Params); ok {
					b.peer.Reply(msg.ID, result, nil)
					return
				}
			}
			if msg.Method == "session/request_permission" {
				// If a hidden tool requires user permission, reveal its original tool card first
				// so the permission dialog has context for what the user is approving.
				id := acp.Decode[string](acp.Decode[acp.Object](acp.Decode[acp.Object](msg.Params)["toolCall"])["toolCallId"])
				b.mu.Lock()
				initial, revealed := b.tools.reveal(id)
				if revealed {
					_ = s.router.front.Send(acp.Message{Method: "session/update", Params: acp.Raw(acp.Object{
						"sessionId": acp.Raw(s.id), "update": acp.Raw(initial),
					})})
				}
				b.mu.Unlock()
			}
			result, err := s.router.front.Call(b.ctx, msg.Method, msg.Params)
			b.peer.Reply(msg.ID, result, err)
		}()
		return
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.collectReplay && historyUpdate(msg) != nil {
		b.replay = append(b.replay, msg)
		return
	}
	if !b.active {
		if b.parked || b.suppressReplay {
			update := acp.Decode[acp.Object](acp.Decode[acp.Object](msg.Params)["update"])
			switch acp.Decode[string](update["sessionUpdate"]) {
			case "available_commands_update", "config_option_update":
				s.update(b, msg)
			}
			return
		}
		if b.ctx.Err() == nil {
			b.queued = append(b.queued, msg)
		}
		return
	}
	if b.reviewStream != nil {
		if chunk, ok := readReviewChunk(msg); ok {
			if acp.Decode[string](chunk.params["sessionId"]) == b.nativeID {
				chunk.params["sessionId"] = acp.Raw(s.id)
			}
			b.reviewStream.push(chunk)
			return
		}
		b.reviewStream.flush(true)
	}
	msg = s.update(b, msg)
	s.recordUpdate(b, msg)
	if b.tools.dropMessage(msg) {
		return
	}
	_ = s.router.front.Send(msg)
}

// recordUpdate captures the text actually sent to the client after Review rewriting
// so archives and handoff summaries match what the user saw without leaking overlay mount paths.
func (s *session) recordUpdate(b *connection, msg acp.Message) {
	if !s.router.options.Archive && s.router.options.ModelCatalog == nil {
		return
	}
	event := historyUpdate(msg)
	kind := acp.Decode[string](event["sessionUpdate"])
	if kind == "agent_message_chunk" {
		content := acp.Decode[acp.Object](event["content"])
		if acp.Decode[string](content["type"]) == "text" {
			s.turn.capture(b, acp.Decode[string](content["text"]))
		}
	}
	if s.router.options.Archive && event != nil && kind != "user_message_chunk" {
		s.turn.captureEvent(b, event)
	}
}

func (s *session) update(b *connection, msg acp.Message) acp.Message {
	params := acp.Decode[acp.Object](msg.Params)
	if b.review != nil {
		params = b.review.ToClient(params)
	}
	if acp.Decode[string](params["sessionId"]) == b.nativeID {
		params["sessionId"] = acp.Raw(s.id)
	}
	if msg.Method == "session/update" {
		update := acp.Decode[acp.Object](params["update"])
		switch acp.Decode[string](update["sessionUpdate"]) {
		case "available_commands_update":
			b.commands = acp.Decode[[]acp.Object](update["availableCommands"])
			update["availableCommands"] = acp.Raw(s.commandList(b))
		case "current_model_update":
			prefixModel(update, "currentModelId", b.spec.ID)
		case "session_info_update":
			// The backend may derive a session title from our turn-marked prompt;
			// replace it with the real user text so internal markers never leak into session titles.
			if strings.HasPrefix(acp.Decode[string](update["title"]), s.markerPrefix()) {
				if title := s.promptTitle.Load(); title != nil {
					update["title"] = acp.Raw(*title)
				} else {
					delete(update, "title")
				}
			}
		case "config_option_update":
			update["configOptions"] = s.snapshotConfig(b, update["configOptions"])
			if b.active {
				s.syncActiveConfig(b.spec.ID, b.configSnapshot, maps.Clone(b.modelOptions))
			}
		}
		params["update"] = acp.Raw(update)
	}
	if params != nil {
		msg.Params = acp.Raw(params)
	}
	return msg
}

// Send the RPC reply first, followed by updates buffered during setup.
// The release callback unlocks the session op mutex under the write lock before writing,
// so a subsequent request can acquire op right away without interleaving into this batch.
func (s *session) reply(id, result json.RawMessage, err *acp.Error, publish bool, extra ...acp.Message) {
	replay := s.historyReplay
	var updates []acp.Message
	s.historyReplay = nil
	if err != nil {
		replay = nil
	}
	if publish {
		b := s.backend
		if b != nil {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.active = true
			for _, msg := range b.queued {
				msg = s.update(b, msg)
				if !b.tools.dropMessage(msg) {
					updates = append(updates, msg)
				}
			}
			b.queued = nil
		}
		updates = append(updates, acp.Message{Method: "session/update", Params: acp.Raw(map[string]any{
			"sessionId": s.id,
			"update":    map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": s.commandList(b)},
		})})
	}
	updates = append(updates, extra...)

	messages := append(replay, acp.ReplyMessage(id, result, err))
	messages = append(messages, updates...)
	s.router.front.SendOrdered(s.op.Unlock, messages...)
}
