package session

import (
	"fmt"
	"strings"

	"github.com/jiamadi/acpcli/internal/acp"
)

// ToolKinds are the ACP tool kinds a client can be told not to show.
var ToolKinds = []string{"read", "edit", "delete", "move", "search", "execute", "think", "fetch", "switch_mode", "other"}

// ParseToolKinds validates a comma-separated list of ACP tool kinds.
func ParseToolKinds(spec string) ([]string, error) {
	var kinds []string
	for _, kind := range strings.Split(spec, ",") {
		kind = strings.TrimSpace(kind)
		if kind == "" {
			continue
		}
		known := false
		for _, name := range ToolKinds {
			known = known || name == kind
		}
		if !known {
			return nil, fmt.Errorf("unknown tool kind %q (valid: %s)", kind, strings.Join(ToolKinds, ", "))
		}
		kinds = append(kinds, kind)
	}
	return kinds, nil
}

// toolFilter keeps tool calls of the configured kinds away from the client.
// The kind only arrives on the initial tool_call, so ids are remembered to
// drop their later tool_call_update messages too. History, archive and
// handoff data are captured before this filter and stay complete.
type toolFilter struct {
	kinds map[string]bool
	// hidden maps a dropped toolCallId to its initial tool_call update. A nil
	// value means the call finished or was revealed and its updates still drop.
	hidden map[string]acp.Object
}

func newToolFilter(kinds []string) *toolFilter {
	f := &toolFilter{kinds: make(map[string]bool, len(kinds)), hidden: make(map[string]acp.Object)}
	for _, kind := range kinds {
		f.kinds[kind] = true
	}
	return f
}

// dropUpdate reports whether the client must not see this session/update payload.
func (f *toolFilter) dropUpdate(update acp.Object) bool {
	if f == nil || len(f.kinds) == 0 {
		return false
	}
	id := acp.Decode[string](update["toolCallId"])
	switch acp.Decode[string](update["sessionUpdate"]) {
	case "tool_call":
		if !f.kinds[acp.Decode[string](update["kind"])] {
			return false
		}
		f.hidden[id] = update
		return true
	case "tool_call_update":
		initial, ok := f.hidden[id]
		if ok && initial != nil {
			switch acp.Decode[string](update["status"]) {
			case "completed", "failed":
				// Nothing can ask for permission after the call ends.
				f.hidden[id] = nil
			}
		}
		return ok
	}
	return false
}

func (f *toolFilter) dropMessage(msg acp.Message) bool {
	if f == nil || len(f.kinds) == 0 || msg.Method != "session/update" {
		return false
	}
	return f.dropUpdate(acp.Decode[acp.Object](acp.Decode[acp.Object](msg.Params)["update"]))
}

// reveal returns the hidden initial tool_call for id so a request that still
// needs the client (a permission prompt) has a card to attach to. Later
// updates for the id pass through.
func (f *toolFilter) reveal(id string) (acp.Object, bool) {
	if f == nil || id == "" {
		return nil, false
	}
	initial := f.hidden[id]
	if initial == nil {
		return nil, false
	}
	delete(f.hidden, id)
	return initial, true
}
