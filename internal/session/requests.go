package session

import (
	"encoding/json"
	"log"
	"maps"
	"time"

	"github.com/jiamadi/acpcli/internal/acp"
)

// request dispatches session-scoped requests by method name.
// Special methods (close, replace_backend, unified model, backend switch, prompt) are handled here;
// other methods strip model ID prefixes before forwarding to the backend and sync any returned config options.
// publish indicates whether commands/config updates should be republished after the call completes.
func (s *session) request(method string, params, init acp.Object) (response json.RawMessage, err *acp.Error, publish bool) {
	if method == "session/close" {
		s.closeBackends()
		s.waitBackends()
		s.releaseSessionRecord()
		return acp.Raw(acp.Object{}), nil, false
	}
	if !s.isAttached() {
		return nil, acp.Failure(-32602, "load the session successfully before changing it"), false
	}
	if method == "session/replace_backend" {
		if s.router.options.ModelCatalog == nil {
			return nil, acp.Failure(-32602, "backend replacement requires daemon mode"), false
		}
		if len(s.History) != 0 && s.History[len(s.History)-1].Pending {
			return nil, acp.Failure(-32603, "reload the session to recover the pending turn before replacing its backend"), false
		}
		return s.setUnifiedModel(acp.Decode[string](params["modelId"]), init, true)
	}
	if s.router.options.ModelCatalog != nil && (method == "session/set_model" ||
		(method == "session/set_config_option" && acp.Decode[string](params["configId"]) == unifiedModelConfig)) {
		key := "value"
		if method == "session/set_model" {
			key = "modelId"
		}
		return s.setUnifiedModel(acp.Decode[string](params[key]), init, false)
	}
	if method == "session/set_config_option" && acp.Decode[string](params["configId"]) == backendConfig {
		spec := s.router.find(acp.Decode[string](params["value"]))
		if spec == nil {
			log.Printf("backend switch rejected session=%s reason=unknown_backend", s.id)
			return nil, acp.Failure(-32602, "unknown backend"), false
		}
		if s.isStarted() {
			log.Printf("backend switch rejected session=%s target=%s reason=session_backend_locked", s.id, spec.ID)
			return nil, acp.Failure(-32602, "backend is locked after the first prompt or session restore; start a new thread to switch"), false
		}
		start := time.Now()
		result, err := s.selectBackend(spec, init)
		if err != nil {
			log.Printf("backend switch failed session=%s target=%s code=%d elapsed=%s", s.id, spec.ID, err.Code, time.Since(start).Round(time.Millisecond))
			return nil, err, false
		}
		log.Printf("backend switch succeeded session=%s target=%s elapsed=%s", s.id, spec.ID, time.Since(start).Round(time.Millisecond))
		return acp.Raw(acp.Object{"configOptions": result["configOptions"]}), nil, true
	}
	b := s.backend
	if b == nil {
		return nil, acp.Failure(-32603, "select an installed and authenticated backend using the Backend menu"), false
	}
	if err := b.nativeConfigValue(method, params); err != nil {
		return nil, err, false
	}
	params["sessionId"] = acp.Raw(b.nativeID)
	if method == "session/prompt" {
		userText := promptText(params["prompt"])
		var original []acp.Object
		if s.router.options.Archive {
			original = []acp.Object{}
			for _, block := range acp.Decode[[]acp.Object](params["prompt"]) {
				original = append(original, acp.Object{"sessionUpdate": acp.Raw("user_message_chunk"), "content": acp.Raw(block)})
			}
		}
		s.expandSkill(b, params)
		normalizePrompt(b, params)
		response, err := s.prompt(b, params, userText, original)
		return response, err, false
	}
	response, err = b.peer.Call(b.ctx, method, acp.Raw(params))
	if method == "session/set_config_option" && err == nil {
		result := acp.Decode[acp.Object](response)
		if result == nil {
			return nil, acp.Failure(-32603, "backend returned no configuration"), false
		}
		b.mu.Lock()
		snapshot := s.snapshotConfig(b, result["configOptions"])
		result["configOptions"] = snapshot
		modelOpts := maps.Clone(b.modelOptions)
		b.mu.Unlock()
		s.syncActiveConfig(b.spec.ID, snapshot, modelOpts)
		response = acp.Raw(result)
	}
	return response, err, false
}

// normalizePrompt converts embedded resource blocks into plain text blocks when the active
// backend does not advertise promptCapabilities.embeddedContext (for example, Cursor).
func normalizePrompt(b *connection, params acp.Object) {
	if b.embeddedContext {
		return
	}
	blocks := acp.Decode[[]json.RawMessage](params["prompt"])
	changed := false
	for i, raw := range blocks {
		block := acp.Decode[acp.Object](raw)
		formatted, ok := formatResourceBlock(block)
		if !ok {
			continue
		}
		blocks[i] = acp.Raw(acp.Object{
			"type": acp.Raw("text"),
			"text": acp.Raw(formatted),
		})
		changed = true
	}
	if changed {
		params["prompt"] = acp.Raw(blocks)
	}
}
