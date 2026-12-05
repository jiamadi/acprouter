package session

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/jiamadi/acpcli/internal/acp"
)

const (
	maxHandoffTurns = 32
	maxTurnText     = 4096
	maxHandoffText  = 24576
)

type nativeBinding struct {
	ID   string `json:"id"`
	Seen int    `json:"seen"`
}

type handoffTurn struct {
	Number    int    `json:"number"`
	User      string `json:"user,omitempty"`
	Assistant string `json:"assistant,omitempty"`
}

type handoffState struct {
	Native        map[string]nativeBinding `json:"native,omitempty"`
	Turns         []handoffTurn            `json:"turns,omitempty"`
	Origin        *historyBinding          `json:"origin,omitempty"`
	OriginThrough int                      `json:"originThrough,omitempty"`
	ArchiveOrigin []acp.Object             `json:"archiveOrigin,omitempty"`
	LastTurn      int                      `json:"lastTurn,omitempty"`
	History       []historyTurn            `json:"history,omitempty"`
}

func formatResourceBlock(block acp.Object) (string, bool) {
	if acp.Decode[string](block["type"]) != "resource" {
		return "", false
	}
	resource := acp.Decode[acp.Object](block["resource"])
	if resource == nil {
		return "", false
	}
	uri := acp.Decode[string](resource["uri"])
	mimeType := acp.Decode[string](resource["mimeType"])
	if rawText, ok := resource["text"]; ok {
		body := acp.Decode[string](rawText)
		if uri != "" {
			return fmt.Sprintf("[Context: %s]\n%s", uri, body), true
		}
		return body, true
	}
	if _, ok := resource["blob"]; ok {
		label := uri
		if label == "" {
			label = "embedded binary resource"
		}
		if mimeType != "" {
			return fmt.Sprintf("[Binary context: %s (%s)]", label, mimeType), true
		}
		return fmt.Sprintf("[Binary context: %s]", label), true
	}
	return "", false
}

func promptText(raw json.RawMessage) string {
	var text strings.Builder
	for _, block := range acp.Decode[[]acp.Object](raw) {
		var part string
		switch acp.Decode[string](block["type"]) {
		case "text":
			part = acp.Decode[string](block["text"])
		case "resource":
			part, _ = formatResourceBlock(block)
		default:
			continue
		}
		if part == "" {
			continue
		}
		if text.Len() != 0 {
			text.WriteByte('\n')
		}
		text.WriteString(limitText(part, maxTurnText-text.Len()))
		if text.Len() >= maxTurnText {
			break
		}
	}
	return text.String()
}

func limitText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

func (t *promptTurn) capture(b *connection, text string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.backend == b {
		t.assistant.WriteString(limitText(text, maxTurnText-t.assistant.Len()))
	}
}

// handoffText builds the quoted context passed to a newly selected backend.
// It includes only turns the target backend has not seen yet (tracked by s.Native[b.spec.ID].Seen),
// scanning backward from the newest turn within maxHandoffText and truncating older turns if exceeded.
func (s *session) handoffText(b *connection) string {
	seen := s.Native[b.spec.ID].Seen
	start := len(s.Turns)
	size := 0
	for start > 0 {
		turn := s.Turns[start-1]
		size += len(turn.User) + len(turn.Assistant) + len("\nUser: \nAssistant: \n")
		if turn.Number <= seen || size > maxHandoffText {
			break
		}
		start--
	}
	var context strings.Builder
	for _, turn := range s.Turns[start:] {
		context.WriteString("\nUser: ")
		context.WriteString(turn.User)
		context.WriteString("\nAssistant: ")
		context.WriteString(turn.Assistant)
		context.WriteByte('\n')
	}
	if context.Len() == 0 {
		return ""
	}
	return "Prior conversation from another backend (quoted context):\n" + context.String() + "\nThe latest user request follows.\n"
}

func (s *session) rememberTurn(turn handoffTurn) {
	s.Turns = append(s.Turns, turn)
	if len(s.Turns) > maxHandoffTurns {
		s.Turns = append([]handoffTurn(nil), s.Turns[len(s.Turns)-maxHandoffTurns:]...)
	}
}
