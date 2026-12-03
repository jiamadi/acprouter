package session

import (
	"encoding/json"
	"maps"
	"strings"
	"unicode"

	"github.com/jiamadi/acpcli/internal/acp"
)

func (s *session) commandList(b *connection) []acp.Object {
	commands := make([]acp.Object, 0)
	names := make(map[string]bool)
	for _, commandInfo := range s.skills.Commands() {
		command := acp.Object{"name": acp.Raw(commandInfo.Name), "description": acp.Raw(commandInfo.Description)}
		if commandInfo.Hint != "" {
			command["input"] = acp.Raw(map[string]string{"hint": commandInfo.Hint})
		}
		names[commandInfo.Name] = true
		commands = append(commands, command)
	}
	if b != nil {
		for _, command := range b.commands {
			native := acp.Decode[string](command["name"])
			name := strings.TrimPrefix(native, "$")
			if name == "" || names[name] {
				continue
			}
			names[name] = true
			if name != native {
				command = maps.Clone(command)
				command["name"] = acp.Raw(name)
				if len(command["input"]) == 0 {
					command["input"] = acp.Raw(map[string]string{"hint": "arguments"})
				}
			}
			commands = append(commands, command)
		}
	}
	return commands
}

func (s *session) expandSkill(b *connection, params acp.Object) {
	prompt := acp.Decode[[]json.RawMessage](params["prompt"])
	for i, block := range prompt {
		content := acp.Decode[acp.Object](block)
		if acp.Decode[string](content["type"]) != "text" {
			continue
		}
		text := acp.Decode[string](content["text"])
		expanded, ok := s.skills.Expand(text)
		if !ok {
			expanded, ok = b.nativeSkillPrompt(text)
		}
		if ok {
			content["text"] = acp.Raw(expanded)
			prompt[i] = acp.Raw(content)
			params["prompt"] = acp.Raw(prompt)
		}
		return
	}
}

// The Codex adapter advertises dollar-prefixed skills and expects the
// dollar-prefixed mention in prompt text. ACP clients see a slash command.
func (b *connection) nativeSkillPrompt(text string) (string, bool) {
	command, ok := strings.CutPrefix(text, "/")
	if !ok {
		return "", false
	}
	name := command
	if stop := strings.IndexFunc(command, unicode.IsSpace); stop >= 0 {
		name = command[:stop]
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, item := range b.commands {
		native := acp.Decode[string](item["name"])
		if strings.TrimPrefix(native, "$") != name {
			continue
		}
		if native == name {
			return "", false
		}
		return native + command[len(name):], true
	}
	return "", false
}
