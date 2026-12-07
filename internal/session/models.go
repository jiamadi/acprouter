package session

import (
	"encoding/json"
	"log"
	"maps"
	"strings"

	"github.com/jiamadi/acpcli/internal/acp"
)

const unifiedModelConfig = "acpcli/model"

func modelConfig(options []acp.Object) acp.Object {
	for _, option := range options {
		if acp.Decode[string](option["category"]) == "model" {
			return option
		}
	}
	return nil
}

func modelChoices(option acp.Object) []acp.Object {
	var choices []acp.Object
	for _, item := range acp.Decode[[]acp.Object](option["options"]) {
		if group := acp.Decode[[]acp.Object](item["options"]); group != nil {
			choices = append(choices, group...)
		} else {
			choices = append(choices, item)
		}
	}
	return choices
}

func (s *session) unifiedOptions(active string, native []acp.Object) []acp.Object {
	current := acp.Decode[string](modelConfig(native)["currentValue"])
	models := make([]acp.Object, 0)
	for _, spec := range s.router.backends {
		options := native
		if spec.ID != active {
			options = acp.Decode[[]acp.Object](s.router.options.ModelCatalog(spec.ID))
		}
		prefix := spec.ID
		if prefix == "antigravity" {
			prefix = "agy"
		}
		for _, item := range modelChoices(modelConfig(options)) {
			value := acp.Decode[string](item["value"])
			if value == "" {
				continue
			}
			if spec.ID != active {
				value = spec.ID + "/" + value
			}
			name := acp.Decode[string](item["name"])
			if name == "" {
				name, _ = nativeModelID(spec.ID, value)
			}
			item["value"], item["name"] = acp.Raw(value), acp.Raw(prefix+"-"+name)
			models = append(models, item)
		}
	}
	// Keep the active model as a first-class option even if an adapter omits it from its catalog,
	// so the client never sees a currentValue missing from options.
	if current == "" && len(models) != 0 {
		current = acp.Decode[string](models[0]["value"])
	}
	result := make([]acp.Object, 0, len(native)+1)
	if len(models) != 0 {
		result = append(result, acp.Object{"id": acp.Raw(unifiedModelConfig), "name": acp.Raw("Model"),
			"category": acp.Raw("model"), "type": acp.Raw("select"), "currentValue": acp.Raw(current), "options": acp.Raw(models)})
	}
	for _, option := range native {
		if acp.Decode[string](option["category"]) != "model" {
			result = append(result, option)
		}
	}
	return result
}

func (s *session) setUnifiedModel(id string, init acp.Object, replace bool) (json.RawMessage, *acp.Error, bool) {
	target, model, ok := strings.Cut(id, "/")
	spec := s.router.find(target)
	if !ok || model == "" || spec == nil {
		return nil, acp.Failure(-32602, "unknown model"), false
	}
	b := s.backend
	switching := replace || b == nil || b.ctx.Err() != nil || b.spec.ID != target
	opened := false
	if switching {
		b = s.warm[target]
		if replace || b == nil || b.ctx.Err() != nil {
			if !replace && b != nil && b.ctx.Err() != nil {
				<-b.done
			}
			binding := s.Native[target]
			if replace || binding.Seen == 0 {
				binding.ID = ""
			}
			var loadFailed bool
			var err *acp.Error
			b, _, loadFailed, err = s.openBackend(spec, init, binding.ID, true)
			if err != nil && binding.ID != "" && loadFailed && s.ctx.Err() == nil {
				log.Printf("model switch resume failed session=%s target=%s native=%s; starting fresh native session", s.id, target, binding.ID)
				b, _, _, err = s.openBackend(spec, init, "", true)
			}
			if err != nil {
				return nil, err, false
			}
			opened = true
			b.takeReplay()
		}
	}
	var committed bool
	defer func() {
		if opened && !committed {
			b.close()
		}
	}()

	b.mu.Lock()
	option := modelConfig(acp.Decode[[]acp.Object](b.nativeConfig))
	b.mu.Unlock()
	configID := acp.Decode[string](option["id"])
	if configID == "" {
		return nil, acp.Failure(-32603, "backend exposes no model configuration"), false
	}
	if model != acp.Decode[string](option["currentValue"]) {
		available := false
		for _, item := range modelChoices(option) {
			if acp.Decode[string](item["value"]) == model {
				available = true
				break
			}
		}
		if !available {
			return nil, acp.Failure(-32602, "model is no longer available on the target backend"), false
		}
		response, err := b.peer.Call(b.ctx, "session/set_config_option", acp.Raw(map[string]string{
			"sessionId": b.nativeID, "configId": configID, "value": model,
		}))
		if err != nil {
			return nil, err, false
		}
		native := acp.Decode[acp.Object](response)["configOptions"]
		if len(native) == 0 {
			return nil, acp.Failure(-32603, "backend returned no model configuration"), false
		}
		b.mu.Lock()
		snapshot := s.snapshotConfig(b, native)
		modelOpts := maps.Clone(b.modelOptions)
		b.mu.Unlock()
		if !switching {
			s.syncActiveConfig(b.spec.ID, snapshot, modelOpts)
		}
	}
	if switching {
		if err := s.saveBinding(spec, b.nativeID); err != nil {
			return nil, err, false
		}
		old := s.warm[target]
		s.activateBackend(b)
		if old != nil && old != b {
			old.close()
		}
		log.Printf("model backend switched session=%s target=%s", s.id, target)
	}
	committed = true
	b.mu.Lock()
	defer b.mu.Unlock()
	return acp.Raw(acp.Object{"configOptions": b.configSnapshot}), nil, switching
}
