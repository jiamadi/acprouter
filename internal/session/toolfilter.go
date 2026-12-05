package session

import (
	"fmt"
	"strings"

	"github.com/jiamadi/acpcli/internal/acp"
)

// ToolKinds lists the ACP tool kinds clients can hide via --hide-tools.
// These values also define the valid flag options checked at startup.
var ToolKinds = []string{"read", "edit", "delete", "move", "search", "execute", "think", "fetch", "switch_mode", "other"}

// ParseToolKinds validates and parses a comma-separated list of tool kinds.
// Empty entries are ignored; unknown kinds return an error so configuration mistakes fail fast at startup.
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

// toolFilter suppresses configured tool kinds from reaching the client.
// Since the tool kind only appears on the initial tool_call and subsequent tool_call_update events only carry an id,
// hidden records each suppressed toolCallId so follow-up updates are dropped as well.
// History, archive, and handoff text are captured before this filter and remain complete.
type toolFilter struct {
	kinds map[string]bool
	// hidden maps suppressed toolCallIds to their initial tool_call object.
	// A nil value means the tool finished or was revealed, while follow-up updates for that id keep being dropped when finished.
	hidden map[string]acp.Object
}

func newToolFilter(kinds []string) *toolFilter {
	f := &toolFilter{kinds: make(map[string]bool, len(kinds)), hidden: make(map[string]acp.Object)}
	for _, kind := range kinds {
		f.kinds[kind] = true
	}
	return f
}

// dropUpdate reports whether a session/update should be withheld from the client.
// Hidden tools are recorded by id on first appearance so subsequent updates with the same id are dropped too.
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
				// Once finished, no permission request can follow; keep dropping trailing updates.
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

// reveal returns the suppressed initial tool card for requests that still require client action (permission prompts).
// Once revealed, subsequent updates for that id are forwarded normally.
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
