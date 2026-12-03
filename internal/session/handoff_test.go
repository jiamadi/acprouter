package session

import (
	"strings"
	"testing"

	"github.com/jiamadi/acpcli/internal/acp"
	"github.com/jiamadi/acpcli/internal/backend"
)

func TestHandoffOnlyIncludesUnseenTurns(t *testing.T) {
	codex := &connection{spec: &backend.Definition{ID: "codex"}, nativeID: "codex-thread"}
	cursor := &connection{spec: &backend.Definition{ID: "cursor"}, nativeID: "cursor-thread"}
	s := &session{}
	prompt := func(b *connection) string {
		params := acp.Object{"prompt": acp.Raw([]map[string]string{{"type": "text", "text": "latest request"}})}
		return s.handoffText(b) + promptText(params["prompt"])
	}
	s.rememberTurn(handoffTurn{Number: 1, User: "first question", Assistant: "first answer"})
	s.Native = map[string]nativeBinding{"codex": {ID: codex.nativeID, Seen: 1}}
	if got := prompt(codex); got != "latest request" {
		t.Fatalf("same backend received duplicated history: %q", got)
	}
	if got := prompt(cursor); !strings.Contains(got, "first answer") {
		t.Fatalf("new backend missed previous answer: %q", got)
	}
	s.rememberTurn(handoffTurn{Number: 2, User: "second question", Assistant: "second answer"})
	s.Native["cursor"] = nativeBinding{ID: cursor.nativeID, Seen: 2}
	got := prompt(codex)
	if !strings.Contains(got, "second answer") || strings.Contains(got, "first answer") {
		t.Fatalf("returning backend got incorrect history: %q", got)
	}
}
