package session

import (
	"log"

	"github.com/jiamadi/acpcli/internal/acp"
)

func (r *router) handle(msg acp.Message) {
	params := acp.Decode[acp.Object](msg.Params)
	switch msg.Method {
	case "initialize":
		if version := acp.Decode[int](params["protocolVersion"]); version != 1 {
			r.front.Reply(msg.ID, nil, &acp.Error{
				Code: -32022, Message: "ACP protocol version 1 is required",
				Data: acp.Raw(map[string]any{"requested": version, "supported": []int{1}}),
			})
			return
		}
		r.init = params
		r.front.Reply(msg.ID, acp.Raw(map[string]any{
			"protocolVersion": 1,
			"agentInfo":       map[string]string{"name": "acpcli", "title": "ACP Router", "version": "0.1.0"},
			"agentCapabilities": map[string]any{
				"loadSession": r.store != "",
				// Image blocks pass through to the backend untouched. Codex, Cursor
				// and Antigravity all take them; embedded context stays off because
				// Cursor does not accept it.
				"promptCapabilities":  map[string]bool{"image": true, "audio": false, "embeddedContext": false},
				"sessionCapabilities": map[string]any{"list": map[string]any{}},
			},
			"authMethods": []any{},
		}), nil)
	case "session/list":
		r.listSessions(msg, params)
	case "session/load":
		r.loadSession(msg, params)
	case "session/new":
		r.newSession(msg, params)
	case "session/cancel":
		if s := r.sessions[acp.Decode[string](params["sessionId"])]; s != nil {
			s.turn.cancel()
		}
	default:
		if len(msg.ID) == 0 {
			return
		}
		s := r.sessions[acp.Decode[string](params["sessionId"])]
		switch msg.Method {
		case "session/prompt", "session/set_config_option", "session/set_mode", "session/set_model", "session/replace_backend", "session/close":
		default:
			r.front.Reply(msg.ID, nil, acp.Failure(-32601, "method not supported: "+msg.Method))
			return
		}
		switchBackend := msg.Method == "session/set_config_option" && acp.Decode[string](params["configId"]) == backendConfig
		if switchBackend {
			target := "unknown"
			if spec := r.find(acp.Decode[string](params["value"])); spec != nil {
				target = spec.ID
			}
			if s == nil {
				log.Printf("backend switch rejected target=%s reason=unknown_session", target)
			} else {
				log.Printf("backend switch requested session=%s target=%s", s.id, target)
			}
		}
		if s == nil {
			r.front.Reply(msg.ID, nil, acp.Failure(-32602, "unknown session"))
			return
		}
		if !s.op.TryLock() {
			if isOptionMethod(msg.Method) {
				if s.tryDeferOption(msg.ID, msg.Method, params) {
					return
				}
				s.op.Lock()
			} else {
				r.front.Reply(msg.ID, nil, acp.Failure(-32603, "session is busy"))
				return
			}
		}
		s.beginOp()
		if msg.Method == "session/close" {
			delete(r.sessions, s.id)
		}
		if msg.Method == "session/prompt" {
			s.turn.begin()
		}
		init := r.init
		r.async(func() {
			result, err, publish := s.request(msg.Method, params, init)
			if msg.Method == "session/prompt" {
				s.turn.finish()
			}
			extraPublish, updates := s.finishPending(init, msg.Method != "session/close")
			publish = publish || extraPublish
			s.reply(msg.ID, result, err, publish, updates...)
		})
	}
}
