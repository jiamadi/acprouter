package session

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
)

func (s *session) options(spec *backend.Definition, native []acp.Object) []acp.Object {
	if s.router.options.ModelCatalog != nil {
		return s.unifiedOptions(spec.ID, native)
	}
	choices := make([]map[string]string, 0, len(s.router.backends))
	for _, b := range s.router.backends {
		choices = append(choices, map[string]string{"value": b.ID, "name": b.Name})
	}
	options := []acp.Object{{
		"id": acp.Raw(backendConfig), "name": acp.Raw("Backend"), "category": acp.Raw("_backend"),
		"type": acp.Raw("select"), "currentValue": acp.Raw(spec.ID), "options": acp.Raw(choices),
		"description": acp.Raw("Choose before sending the first prompt"),
	}}
	rank := map[string]int{"model": 0, "thought_level": 1, "mode": 2}
	priority := func(option acp.Object) int {
		if n, ok := rank[acp.Decode[string](option["category"])]; ok {
			return n
		}
		return 3
	}
	sort.SliceStable(native, func(i, j int) bool { return priority(native[i]) < priority(native[j]) })
	return append(options, native...)
}

// ACP presents qualified model IDs. Backend calls always use the original IDs.
func nativeModelID(backend, id string) (string, bool) {
	value, ok := strings.CutPrefix(id, backend+"/")
	return value, ok && value != ""
}

func prefixModel(item acp.Object, key, backend string) {
	if value := acp.Decode[string](item[key]); value != "" {
		item[key] = acp.Raw(backend + "/" + value)
	}
}

func namespaceLegacyModels(result acp.Object, backend string) {
	models := acp.Decode[acp.Object](result["models"])
	if models == nil {
		return
	}
	prefixModel(models, "currentModelId", backend)
	items := acp.Decode[[]acp.Object](models["availableModels"])
	for _, item := range items {
		prefixModel(item, "modelId", backend)
	}
	models["availableModels"] = acp.Raw(items)
	result["models"] = acp.Raw(models)
}

// The caller holds the connection mutex, which also orders config updates.
func (b *connection) configOptions(options []acp.Object) []acp.Object {
	b.modelOptions = make(map[string]bool)
	for _, option := range options {
		if acp.Decode[string](option["category"]) != "model" {
			continue
		}
		b.modelOptions[acp.Decode[string](option["id"])] = true
		prefixModel(option, "currentValue", b.spec.ID)
		items := acp.Decode[[]acp.Object](option["options"])
		for _, item := range items {
			prefixModel(item, "value", b.spec.ID)
			if group := acp.Decode[[]acp.Object](item["options"]); group != nil {
				for _, member := range group {
					prefixModel(member, "value", b.spec.ID)
				}
				item["options"] = acp.Raw(group)
			}
		}
		option["options"] = acp.Raw(items)
	}
	return options
}

const backendConfig = "acpcli/backend"

// nativeConfigValue translates a qualified model back to the active backend's ID.
func (b *connection) nativeConfigValue(method string, params acp.Object) *acp.Error {
	if method == "session/set_model" || method == "session/set_config_option" {
		key := "modelId"
		if method == "session/set_config_option" {
			key = "value"
		}
		b.mu.Lock()
		isModel := method == "session/set_model" || b.modelOptions[acp.Decode[string](params["configId"])]
		b.mu.Unlock()
		if isModel {
			value, ok := nativeModelID(b.spec.ID, acp.Decode[string](params[key]))
			if !ok {
				return acp.Failure(-32602, "expected a model ID prefixed by "+b.spec.ID+"/")
			}
			params[key] = acp.Raw(value)
		}
	}
	return nil
}

// snapshotConfig converts native options and retains the current client-facing copy.
// The caller holds b.mu.
func (s *session) snapshotConfig(b *connection, native json.RawMessage) json.RawMessage {
	b.nativeConfig = native
	b.configSnapshot = acp.Raw(s.options(b.spec, b.configOptions(acp.Decode[[]acp.Object](native))))
	return b.configSnapshot
}
