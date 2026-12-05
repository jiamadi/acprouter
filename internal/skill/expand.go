package skill

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Expand attempts to expand a "/skill-name args" prompt into the skill body.
// The command name must match the directory name exactly; if no skill matches, it returns ("", false)
// so the caller can try backend-native syntax. The boolean reports whether expansion occurred.
func (c Catalog) Expand(text string) (string, bool) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "/") {
		return "", false
	}
	name, args := text[1:], ""
	if split := strings.IndexFunc(name, unicode.IsSpace); split >= 0 {
		name, args = name[:split], strings.TrimSpace(name[split:])
	}
	for _, skill := range c {
		if skill.name == name {
			body := expandArguments(skill, args)
			return "Apply the workspace skill " + skill.name + " from " + skill.path + ":\n\n" + body + "\n\nUser arguments:\n" + args, true
		}
	}
	return "", false
}

var skillArgument = regexp.MustCompile(`\$ARGUMENTS\[([0-9]+)\]|\$([0-9]+)|\$ARGUMENTS\b|\$\{CLAUDE_SKILL_DIR\}`)

func expandArguments(skill skill, args string) string {
	words := strings.Fields(args)
	return skillArgument.ReplaceAllStringFunc(skill.body, func(token string) string {
		switch token {
		case "$ARGUMENTS":
			return args
		case "${CLAUDE_SKILL_DIR}":
			return filepath.Dir(skill.path)
		}
		index := strings.TrimPrefix(token, "$")
		if argumentIndex, ok := strings.CutPrefix(index, "ARGUMENTS["); ok {
			index = strings.TrimSuffix(argumentIndex, "]")
		}
		number, err := strconv.Atoi(index)
		if err == nil && number < len(words) {
			return words[number]
		}
		return ""
	})
}
