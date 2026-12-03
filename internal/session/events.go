package session

import (
	"encoding/json"

	"github.com/jiamadi/acpcli/internal/acp"
)

func (s *session) fromBackend(b *connection, msg acp.Message) {
	if len(msg.ID) != 0 {
		// A backend can wait on a client callback while the prompt is in flight.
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
			if b.spec.Approval.Auto && msg.Method == "session/request_permission" {
				if result, ok := acp.AutoApproveResult(msg.Params); ok {
					b.peer.Reply(msg.ID, result, nil)
					return
				}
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
	msg = s.update(b, msg)
	if s.router.options.Archive {
		if event := historyUpdate(msg); event != nil && acp.Decode[string](event["sessionUpdate"]) != "user_message_chunk" {
			s.turn.captureEvent(b, event)
		}
	}
	_ = s.router.front.Send(msg)
}

func (s *session) update(b *connection, msg acp.Message) acp.Message {
	params := acp.Decode[acp.Object](msg.Params)
	if acp.Decode[string](params["sessionId"]) == b.nativeID {
		params["sessionId"] = acp.Raw(s.id)
	}
	if msg.Method == "session/update" {
		update := acp.Decode[acp.Object](params["update"])
		switch acp.Decode[string](update["sessionUpdate"]) {
		case "agent_message_chunk":
			if s.router.options.ModelCatalog != nil || s.router.options.Archive {
				content := acp.Decode[acp.Object](update["content"])
				if acp.Decode[string](content["type"]) == "text" {
					s.turn.capture(b, acp.Decode[string](content["text"]))
				}
			}
		case "available_commands_update":
			b.commands = acp.Decode[[]acp.Object](update["availableCommands"])
			update["availableCommands"] = acp.Raw(s.commandList(b))
		case "current_model_update":
			prefixModel(update, "currentModelId", b.spec.ID)
		case "config_option_update":
			update["configOptions"] = s.snapshotConfig(b, update["configOptions"])
		}
		params["update"] = acp.Raw(update)
	}
	if params != nil {
		msg.Params = acp.Raw(params)
	}
	return msg
}

// Send the result before initial updates, while allowing a request that arrives
// immediately after the result to acquire the session lock.
func (s *session) reply(id, result json.RawMessage, err *acp.Error, publish bool) {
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
				updates = append(updates, s.update(b, msg))
			}
			b.queued = nil
		}
		updates = append(updates, acp.Message{Method: "session/update", Params: acp.Raw(map[string]any{
			"sessionId": s.id,
			"update":    map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": s.commandList(b)},
		})})
	}

	messages := append(replay, acp.ReplyMessage(id, result, err))
	messages = append(messages, updates...)
	s.router.front.SendOrdered(s.op.Unlock, messages...)
}
