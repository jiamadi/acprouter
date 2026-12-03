package session

import (
	"testing"

	"github.com/jiamadi/acpcli/internal/acp"
)

func TestNativeSkillUsesUnifiedSlashCommand(t *testing.T) {
	s := &session{}
	b := &connection{commands: []acp.Object{
		{"name": acp.Raw("$tv")},
		{"name": acp.Raw("$tv")},
		{"name": acp.Raw("status")},
	}}
	commands := s.commandList(b)
	if len(commands) != 2 || acp.Decode[string](commands[0]["name"]) != "tv" || commands[0]["input"] == nil {
		t.Fatalf("unexpected unified command list: %v", commands)
	}
	if acp.Decode[string](b.commands[0]["name"]) != "$tv" {
		t.Fatal("native catalog was modified")
	}
	for input, want := range map[string]string{"/tv ls": "$tv ls", "/status": "/status", "/tv-other ls": "/tv-other ls"} {
		params := acp.Object{"prompt": acp.Raw([]map[string]string{{"type": "text", "text": input}})}
		s.expandSkill(b, params)
		if got := promptText(params["prompt"]); got != want {
			t.Errorf("prompt %q became %q, want %q", input, got, want)
		}
	}
}
