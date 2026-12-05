package skill

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

var skillName = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// Load scans skill directories under <cwd>/.claude/skills.
// Each directory name becomes a slash command name and must contain a valid SKILL.md.
// Returns an empty catalog if the directory does not exist; does not scan ~/.agents/skills or other locations.
func Load(cwd string) Catalog {
	root := filepath.Join(cwd, ".claude", "skills")
	entries, err := os.ReadDir(root)
	if err != nil && !os.IsNotExist(err) {
		log.Printf("read skills: %v", err)
	}
	var skills []skill
	for _, entry := range entries {
		if !entry.IsDir() || !skillName.MatchString(entry.Name()) {
			continue
		}
		path := filepath.Join(root, entry.Name(), "SKILL.md")
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if item, ok := parseSkill(entry.Name(), path, data); ok {
			skills = append(skills, item)
		}
	}
	return skills
}

func parseSkill(name, path string, data []byte) (skill, bool) {
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	header, rest, ok := bytes.Cut(data, []byte("\n"))
	if !ok || string(header) != "---" {
		return skill{}, false
	}
	lines := bytes.Split(rest, []byte("\n"))
	end := 0
	for end < len(lines) && string(lines[end]) != "---" {
		end++
	}
	if end == len(lines) {
		return skill{}, false
	}
	var metadata struct {
		Description   string    `yaml:"description"`
		Hint          string    `yaml:"argument-hint"`
		UserInvocable *bool     `yaml:"user-invocable"`
		Context       yaml.Node `yaml:"context"`
		Hooks         yaml.Node `yaml:"hooks"`
		AllowedTools  yaml.Node `yaml:"allowed-tools"`
		Model         yaml.Node `yaml:"model"`
		Agent         yaml.Node `yaml:"agent"`
	}
	if yaml.Unmarshal(bytes.Join(lines[:end], []byte("\n")), &metadata) != nil ||
		(metadata.UserInvocable != nil && !*metadata.UserInvocable) {
		return skill{}, false
	}
	body := strings.TrimSpace(string(bytes.Join(lines[end+1:], []byte("\n"))))
	// Skills with Claude-specific execution metadata are left to the backend's native loader:
	// this router only performs plain text expansion and cannot enforce hooks, context, or allowed-tools.
	if metadata.Context.Kind != 0 || metadata.Hooks.Kind != 0 || metadata.AllowedTools.Kind != 0 ||
		metadata.Model.Kind != 0 || metadata.Agent.Kind != 0 || strings.Contains(body, "!`") {
		return skill{}, false
	}
	if body == "" {
		return skill{}, false
	}
	return skill{name, metadata.Description, metadata.Hint, body, path}, true
}
