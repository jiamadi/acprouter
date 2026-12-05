package session

import (
	"encoding/json"
	"log"
	"maps"
	"strings"

	"github.com/jiamadi/acpcli/internal/acp"
)

type pendingOption struct {
	key    string
	method string
	params acp.Object
}

func isOptionMethod(method string) bool {
	switch method {
	case "session/set_config_option", "session/set_model", "session/set_mode":
		return true
	}
	return false
}

func (s *session) beginOp() {
	s.stateMu.Lock()
	s.busy = true
	s.stateMu.Unlock()
}

func (s *session) markStarted() {
	s.stateMu.Lock()
	s.started = true
	s.stateMu.Unlock()
}

func (s *session) isStarted() bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.started
}

func (s *session) hasReleaseRecord() bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.releaseRecord != nil
}

func (s *session) isAttached() bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.router.store == "" || s.releaseRecord != nil
}

func (s *session) syncActiveConfig(backendID string, snapshot json.RawMessage, modelOpts map[string]bool) {
	s.stateMu.Lock()
	s.activeBackend = backendID
	s.baseConfig = snapshot
	s.modelOpts = modelOpts
	s.stateMu.Unlock()
}

// tryDeferOption queues configuration changes while the session is busy.
// It validates parameters first (rejecting unknown models/backends or invalid prefixes immediately),
// deduplicates queued entries by option key, and returns an optimistic snapshot for immediate UI feedback.
// Returning true means the request has already been handled.
func (s *session) tryDeferOption(id json.RawMessage, method string, params acp.Object) bool {
	turnPending := s.turn.isPending()

	s.stateMu.Lock()
	if !s.busy {
		s.stateMu.Unlock()
		return false
	}
	if s.router.store != "" && s.releaseRecord == nil {
		s.stateMu.Unlock()
		s.router.front.Reply(id, nil, acp.Failure(-32602, "load the session successfully before changing it"))
		return true
	}

	key, valKey, rpcErr := s.validateDeferredOptionLocked(method, params, turnPending)
	if rpcErr != nil {
		s.stateMu.Unlock()
		s.router.front.Reply(id, nil, rpcErr)
		return true
	}

	s.enqueuePendingLocked(pendingOption{key: key, method: method, params: maps.Clone(params)})

	var result json.RawMessage
	if method == "session/set_config_option" || (method == "session/set_model" && s.router.options.ModelCatalog != nil) {
		result = acp.Raw(acp.Object{"configOptions": s.optimisticConfigLocked()})
	} else {
		result = acp.Raw(acp.Object{})
	}
	value := acp.Decode[string](params[valKey])
	s.stateMu.Unlock()

	log.Printf("option change deferred session=%s method=%s key=%s value=%s", s.id, method, key, value)
	s.router.front.Reply(id, result, nil)
	return true
}

func (s *session) validateDeferredOptionLocked(method string, params acp.Object, turnPending bool) (string, string, *acp.Error) {
	if s.router.options.ModelCatalog != nil && (method == "session/set_model" ||
		(method == "session/set_config_option" && acp.Decode[string](params["configId"]) == unifiedModelConfig)) {
		valKey := "value"
		if method == "session/set_model" {
			valKey = "modelId"
		}
		target, model, ok := strings.Cut(acp.Decode[string](params[valKey]), "/")
		if !ok || model == "" || s.router.find(target) == nil {
			return "", "", acp.Failure(-32602, "unknown model")
		}
		return "unified_model", valKey, nil
	}
	if method == "session/set_config_option" && acp.Decode[string](params["configId"]) == backendConfig {
		spec := s.router.find(acp.Decode[string](params["value"]))
		if spec == nil {
			log.Printf("backend switch rejected session=%s reason=unknown_backend", s.id)
			return "", "", acp.Failure(-32602, "unknown backend")
		}
		if s.started || turnPending {
			log.Printf("backend switch rejected session=%s target=%s reason=session_backend_locked", s.id, spec.ID)
			return "", "", acp.Failure(-32602, "backend is locked after the first prompt or session restore; start a new thread to switch")
		}
		return "config:" + backendConfig, "value", nil
	}
	if method == "session/set_config_option" {
		configID := acp.Decode[string](params["configId"])
		if s.modelOpts[configID] && s.activeBackend != "" {
			if _, ok := nativeModelID(s.activeBackend, acp.Decode[string](params["value"])); !ok {
				return "", "", acp.Failure(-32602, "expected a model ID prefixed by "+s.activeBackend+"/")
			}
		}
		return "config:" + configID, "value", nil
	}
	if method == "session/set_model" {
		if s.activeBackend != "" {
			if _, ok := nativeModelID(s.activeBackend, acp.Decode[string](params["modelId"])); !ok {
				return "", "", acp.Failure(-32602, "expected a model ID prefixed by "+s.activeBackend+"/")
			}
		}
		return "set_model", "modelId", nil
	}
	return "set_mode", "modeId", nil
}

func (s *session) enqueuePendingLocked(item pendingOption) {
	filtered := s.pending[:0]
	for _, existing := range s.pending {
		if existing.key != item.key {
			filtered = append(filtered, existing)
		}
	}
	s.pending = append(filtered, item)
}

func (s *session) optimisticConfigLocked() json.RawMessage {
	var options []acp.Object
	if len(s.baseConfig) != 0 {
		options = acp.Decode[[]acp.Object](s.baseConfig)
	} else {
		spec := s.router.defaultBackend
		if s.activeBackend != "" {
			if found := s.router.find(s.activeBackend); found != nil {
				spec = found
			}
		}
		options = s.options(spec, nil)
	}
	unified := s.router.options.ModelCatalog != nil
	for _, item := range s.pending {
		applyOptimisticOption(options, item, unified)
	}
	return acp.Raw(options)
}

func applyOptimisticOption(options []acp.Object, item pendingOption, unified bool) {
	switch item.method {
	case "session/set_config_option":
		configID := acp.Decode[string](item.params["configId"])
		value := acp.Decode[string](item.params["value"])
		for _, opt := range options {
			if acp.Decode[string](opt["id"]) == configID {
				opt["currentValue"] = acp.Raw(value)
				return
			}
		}
	case "session/set_model":
		value := acp.Decode[string](item.params["modelId"])
		for _, opt := range options {
			if (unified && acp.Decode[string](opt["id"]) == unifiedModelConfig) ||
				(!unified && acp.Decode[string](opt["category"]) == "model") {
				opt["currentValue"] = acp.Raw(value)
				return
			}
		}
	case "session/set_mode":
		value := acp.Decode[string](item.params["modeId"])
		for _, opt := range options {
			if acp.Decode[string](opt["category"]) == "mode" || acp.Decode[string](opt["id"]) == "mode" {
				opt["currentValue"] = acp.Raw(value)
				return
			}
		}
	}
}

// finishPending applies queued configuration changes after the current operation completes.
// When allowApply is false (for example after a connection failure), it drains the queue without applying.
// After applying, it emits a final config_option_update so the client reconciles from the optimistic value to the real one.
func (s *session) finishPending(init acp.Object, allowApply bool) (bool, []acp.Message) {
	var publish bool
	var appliedAny bool
	var hadFailure bool
	var lastConfig json.RawMessage
	for {
		s.stateMu.Lock()
		if !allowApply || len(s.pending) == 0 || s.router.ctx.Err() != nil {
			s.pending = nil
			s.busy = false
			s.stateMu.Unlock()
			break
		}
		batch := s.pending
		s.pending = nil
		s.stateMu.Unlock()

		appliedAny = true
		for _, item := range batch {
			if s.router.ctx.Err() != nil {
				break
			}
			res, err, reqPublish := s.request(item.method, item.params, init)
			if reqPublish {
				publish = true
			}
			if err != nil {
				hadFailure = true
				log.Printf("deferred option failed session=%s method=%s code=%d message=%s", s.id, item.method, err.Code, err.Message)
				continue
			}
			log.Printf("deferred option applied session=%s method=%s", s.id, item.method)
			if opts := acp.Decode[acp.Object](res)["configOptions"]; len(opts) != 0 {
				lastConfig = opts
			}
		}
	}
	if !appliedAny {
		return false, nil
	}
	if s.backend != nil && (hadFailure || len(lastConfig) != 0) {
		s.backend.mu.Lock()
		if len(s.backend.configSnapshot) != 0 {
			lastConfig = s.backend.configSnapshot
		}
		s.backend.mu.Unlock()
	}
	var updates []acp.Message
	if len(lastConfig) != 0 {
		updates = append(updates, acp.Message{
			Method: "session/update",
			Params: acp.Raw(map[string]any{
				"sessionId": s.id,
				"update": map[string]any{
					"sessionUpdate": "config_option_update",
					"configOptions": lastConfig,
				},
			}),
		})
	}
	return publish, updates
}
