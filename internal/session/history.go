package session

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jiamadi/acpcli/internal/acp"
)

type historyTurn struct {
	Number    int          `json:"number"`
	Backend   string       `json:"backend"`
	NativeID  string       `json:"nativeSessionId"`
	Cancelled bool         `json:"cancelled,omitempty"`
	Pending   bool         `json:"pending,omitempty"`
	Events    []acp.Object `json:"events,omitempty"`
}

type historyBinding struct {
	Backend string `json:"backend"`
	ID      string `json:"nativeSessionId"`
}

func (s *session) tracksHistory() bool {
	return s.router.options.Archive || s.router.options.ModelCatalog != nil || len(s.History) != 0
}

func (s *session) nextTurn() int {
	number := s.LastTurn
	if len(s.Turns) != 0 {
		number = max(number, s.Turns[len(s.Turns)-1].Number)
	}
	if len(s.History) != 0 {
		number = max(number, s.History[len(s.History)-1].Number)
	}
	return number + 1
}

func (s *session) markerPrefix() string {
	return "[acpcli session " + s.id + " turn "
}

func (s *session) endHistoryContext(number int) string {
	return fmt.Sprintf("[end acpcli context %s/%d]", s.id, number)
}

// markPrompt prepends a turn marker and handoff context to the user prompt.
// The marker has the form [acpcli session <id> turn <n>]; backends echo it back on replay
// so indexReplay can slice the flat native history back into individual turns.
func (s *session) markPrompt(params acp.Object, number int, context string) {
	marker := fmt.Sprintf("%s%d]\n%s%s\n", s.markerPrefix(), number, context, s.endHistoryContext(number))
	blocks := acp.Decode[[]acp.Object](params["prompt"])
	params["prompt"] = acp.Raw(append([]acp.Object{{"type": acp.Raw("text"), "text": acp.Raw(marker)}}, blocks...))
}

func (s *session) rememberPromptTitle(text string) {
	if s.promptTitle.Load() != nil {
		return
	}
	title := strings.Join(strings.Fields(text), " ")
	if title == "" || strings.HasPrefix(title, s.markerPrefix()) {
		return
	}
	const maxTitleRunes = 256
	if utf8.RuneCountInString(title) > maxTitleRunes {
		title = strings.TrimRight(string([]rune(title)[:maxTitleRunes-1]), " ") + "…"
	}
	s.promptTitle.CompareAndSwap(nil, &title)
}

func historyUpdate(msg acp.Message) acp.Object {
	if msg.Method != "session/update" {
		return nil
	}
	update := acp.Decode[acp.Object](acp.Decode[acp.Object](msg.Params)["update"])
	switch acp.Decode[string](update["sessionUpdate"]) {
	case "user_message_chunk", "agent_message_chunk", "agent_thought_chunk", "tool_call", "tool_call_update", "plan":
		return update
	}
	return nil
}

// indexReplay slices a backend's flat replay stream into turns using the markers injected on prompt submission.
// Some backends return the marker and user text inside the same chunk, so any remainder after the marker is preserved.
func (s *session) indexReplay(messages []acp.Message) ([]acp.Object, map[int][]acp.Object) {
	var legacy []acp.Object
	turns := make(map[int][]acp.Object)
	number := 0
	for _, msg := range messages {
		update := historyUpdate(msg)
		if update == nil {
			continue
		}
		if acp.Decode[string](update["sessionUpdate"]) == "user_message_chunk" {
			content := acp.Decode[acp.Object](update["content"])
			text := acp.Decode[string](content["text"])
			if marker, ok := strings.CutPrefix(text, s.markerPrefix()); ok {
				raw, rest, found := strings.Cut(marker, "]\n")
				next, err := strconv.Atoi(raw)
				_, remainder, end := strings.Cut(rest, s.endHistoryContext(next))
				if found && err == nil && next > 0 && end {
					number = next
					turns[number] = nil
					if strings.TrimSpace(remainder) == "" {
						continue
					}
					content["text"] = acp.Raw(strings.TrimPrefix(remainder, "\n"))
					update["content"] = acp.Raw(content)
				}
			}
		}
		if number == 0 {
			legacy = append(legacy, update)
		} else {
			turns[number] = append(turns[number], update)
		}
	}
	return legacy, turns
}

func (s *session) appendHistory(events []acp.Object) {
	// Persisted events are kept unfiltered; hide-tools filtering is applied only when replaying to the client
	// so history remains complete across tool-filter changes and handoffs.
	hide := newToolFilter(s.router.options.HideTools)
	for _, event := range events {
		if s.promptTitle.Load() == nil && acp.Decode[string](event["sessionUpdate"]) == "user_message_chunk" {
			content := acp.Decode[acp.Object](event["content"])
			s.rememberPromptTitle(acp.Decode[string](content["text"]))
		}
		if hide.dropUpdate(event) {
			continue
		}
		s.historyReplay = append(s.historyReplay, acp.Message{Method: "session/update", Params: acp.Raw(acp.Object{
			"sessionId": acp.Raw(s.id), "update": acp.Raw(event),
		})})
	}
}

// restoreHistory must be called under the session op lock.
// It temporarily opens backend sessions to read native history without publishing raw updates to the client,
// then interleaves turns in unified order for replay.
func (s *session) restoreHistory(active *connection, init acp.Object, backendID, nativeID string) *acp.Error {
	cache := make(map[historyBinding]map[int][]acp.Object)
	legacy := s.ArchiveOrigin
	if active != nil {
		key := historyBinding{backendID, nativeID}
		unindexed, indexed := s.indexReplay(active.takeReplay())
		cache[key] = indexed
		if s.Origin == nil && len(unindexed) != 0 {
			s.Origin = &key
		}
		if s.Origin != nil && *s.Origin == key && legacy == nil {
			legacy = unindexed
		}
	}
	if legacy == nil && s.Origin != nil {
		unindexed, indexed, err := s.readHistory(*s.Origin, init)
		if err != nil {
			return err
		}
		legacy = unindexed
		cache[*s.Origin] = indexed
	}
	if s.router.options.Archive {
		s.ArchiveOrigin = legacy
	}
	s.appendHistory(legacy)
	if len(s.History) != 0 {
		s.Turns = nil
	}
	if len(s.Turns) == 0 && len(legacy) != 0 {
		s.rememberOrigin(legacy)
	} else if s.Origin != nil && s.OriginThrough == 0 && len(s.Turns) != 0 {
		s.OriginThrough = s.Turns[len(s.Turns)-1].Number
	}
	for i := range s.History {
		turn := &s.History[i]
		events := turn.Events
		if events == nil {
			key := historyBinding{turn.Backend, turn.NativeID}
			indexed, ok := cache[key]
			if !ok {
				_, replay, err := s.readHistory(key, init)
				if err != nil {
					return err
				}
				indexed = replay
				cache[key] = indexed
			}
			var found bool
			events, found = indexed[turn.Number]
			if !found {
				if turn.Pending && i == len(s.History)-1 {
					s.History = s.History[:i]
					break
				}
				if turn.Cancelled {
					continue
				}
				return acp.Failure(-32603, fmt.Sprintf("backend %s did not replay turn %d", key.Backend, turn.Number))
			}
		}
		if turn.Pending {
			turn.Pending = false
			s.Native[turn.Backend] = nativeBinding{ID: turn.NativeID, Seen: turn.Number}
		}
		if s.router.options.Archive {
			turn.Events = events
		}
		s.appendHistory(events)
		if !turn.Cancelled {
			s.rememberText(turn.Number, events)
		}
	}
	return nil
}

func (s *session) readHistory(key historyBinding, init acp.Object) ([]acp.Object, map[int][]acp.Object, *acp.Error) {
	spec := s.router.find(key.Backend)
	if spec == nil {
		return nil, nil, acp.Failure(-32602, "history backend is unavailable: "+key.Backend)
	}
	b, _, _, err := s.openBackend(spec, init, key.ID, true)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		b.close()
		<-b.done
	}()
	legacy, indexed := s.indexReplay(b.takeReplay())
	return legacy, indexed, nil
}

func (s *session) canReplayArchive() bool {
	if len(s.History) == 0 || (s.Origin != nil && s.ArchiveOrigin == nil) {
		return false
	}
	for _, turn := range s.History {
		if turn.Pending || len(turn.Events) == 0 {
			return false
		}
	}
	return true
}

func (s *session) rememberText(number int, events []acp.Object) {
	var user, assistant string
	for _, event := range events {
		content := acp.Decode[acp.Object](event["content"])
		if acp.Decode[string](content["type"]) != "text" {
			continue
		}
		text := acp.Decode[string](content["text"])
		switch acp.Decode[string](event["sessionUpdate"]) {
		case "user_message_chunk":
			user += limitText(text, maxTurnText-len(user))
		case "agent_message_chunk":
			assistant += limitText(text, maxTurnText-len(assistant))
		}
	}
	s.rememberTurn(handoffTurn{Number: number, User: user, Assistant: assistant})
}

// Legacy sessions may have only native backend history without acpcli turn markers.
// Split turns roughly at user_message_chunk boundaries so handoff context can still be built.
func (s *session) rememberOrigin(events []acp.Object) {
	var turns [][]acp.Object
	startedReply := false
	for _, event := range events {
		kind := acp.Decode[string](event["sessionUpdate"])
		if len(turns) == 0 || (kind == "user_message_chunk" && startedReply) {
			turns = append(turns, nil)
			startedReply = false
		}
		if kind == "agent_message_chunk" || kind == "tool_call" {
			startedReply = true
		}
		turns[len(turns)-1] = append(turns[len(turns)-1], event)
	}
	if s.OriginThrough == 0 {
		s.OriginThrough = len(turns)
	}
	if len(turns) > s.OriginThrough {
		turns = turns[len(turns)-s.OriginThrough:]
	}
	for i, turn := range turns {
		s.rememberText(s.OriginThrough-len(turns)+1+i, turn)
	}
	if s.Origin != nil {
		binding := s.Native[s.Origin.Backend]
		if binding.ID == s.Origin.ID && binding.Seen < s.OriginThrough {
			binding.Seen = s.OriginThrough
			s.Native[s.Origin.Backend] = binding
		}
	}
}
