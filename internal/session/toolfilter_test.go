package session

import (
	"testing"

	"github.com/jiamadi/acpcli/internal/acp"
)

func toolUpdate(kind, id, status string) acp.Object {
	update := acp.Object{"sessionUpdate": acp.Raw("tool_call_update"), "toolCallId": acp.Raw(id)}
	if kind != "" {
		update["sessionUpdate"] = acp.Raw("tool_call")
		update["kind"] = acp.Raw(kind)
	}
	if status != "" {
		update["status"] = acp.Raw(status)
	}
	return update
}

func TestToolFilterHidesKindsAndTheirUpdates(t *testing.T) {
	f := newToolFilter([]string{"read", "search"})
	steps := []struct {
		update acp.Object
		drop   bool
	}{
		{toolUpdate("read", "r1", "pending"), true},
		{toolUpdate("execute", "x1", "pending"), false},
		{toolUpdate("", "r1", "in_progress"), true},
		{toolUpdate("", "x1", "in_progress"), false},
		{toolUpdate("", "r1", "completed"), true},
		{toolUpdate("", "r1", "completed"), true}, // a late repeat must not orphan on the client
		{toolUpdate("", "x1", "completed"), false},
		{toolUpdate("search", "s1", "pending"), true},
		{toolUpdate("edit", "e1", "pending"), false},
		{acp.Object{"sessionUpdate": acp.Raw("agent_message_chunk")}, false},
	}
	for i, step := range steps {
		if got := f.dropUpdate(step.update); got != step.drop {
			t.Errorf("step %d: drop = %t, want %t", i, got, step.drop)
		}
	}
}

func TestToolFilterDisabledPassesEverything(t *testing.T) {
	for _, f := range []*toolFilter{nil, newToolFilter(nil)} {
		if f.dropUpdate(toolUpdate("read", "r1", "pending")) || f.dropMessage(acp.Message{Method: "session/update"}) {
			t.Fatal("empty filter dropped an update")
		}
	}
}

func TestToolFilterRevealsForPermission(t *testing.T) {
	f := newToolFilter([]string{"fetch"})
	f.dropUpdate(toolUpdate("fetch", "f1", "pending"))
	initial, ok := f.reveal("f1")
	if !ok || acp.Decode[string](initial["toolCallId"]) != "f1" {
		t.Fatalf("reveal = %v, %t", initial, ok)
	}
	if f.dropUpdate(toolUpdate("", "f1", "completed")) {
		t.Fatal("updates after reveal must reach the client")
	}
	if _, ok := f.reveal("f1"); ok {
		t.Fatal("a call is revealed once")
	}
	f.dropUpdate(toolUpdate("fetch", "f2", "pending"))
	f.dropUpdate(toolUpdate("", "f2", "completed"))
	if _, ok := f.reveal("f2"); ok {
		t.Fatal("finished calls cannot be revealed")
	}
}

func TestParseToolKinds(t *testing.T) {
	got, err := ParseToolKinds(" read, search ,,think")
	if err != nil || len(got) != 3 || got[2] != "think" {
		t.Fatalf("got %v, %v", got, err)
	}
	if got, err := ParseToolKinds(""); err != nil || len(got) != 0 {
		t.Fatalf("empty = %v, %v", got, err)
	}
	if _, err := ParseToolKinds("read,grep"); err == nil {
		t.Fatal("unknown kind accepted")
	}
}

func TestHistoryReplayHidesToolCallsButKeepsRecords(t *testing.T) {
	s := &session{router: &router{options: Options{HideTools: []string{"read"}}}}
	events := []acp.Object{
		{"sessionUpdate": acp.Raw("agent_message_chunk")},
		toolUpdate("read", "r1", "pending"),
		toolUpdate("", "r1", "completed"),
		toolUpdate("execute", "x1", "pending"),
	}
	s.appendHistory(events)
	if len(s.historyReplay) != 2 {
		t.Fatalf("replayed %d messages, want 2", len(s.historyReplay))
	}
	if len(events) != 4 {
		t.Fatal("stored events were modified")
	}
}
