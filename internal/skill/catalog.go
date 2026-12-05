package skill

type skill struct {
	name, description, hint, body, path string
}

// Catalog holds the portable workspace skills discovered for a session.
// "Portable" means they do not rely on Claude-specific execution semantics and can be expanded directly by this router.
type Catalog []skill

type Command struct{ Name, Description, Hint string }

func (c Catalog) Commands() []Command {
	commands := make([]Command, 0, len(c))
	for _, skill := range c {
		commands = append(commands, Command{skill.name, skill.description, skill.hint})
	}
	return commands
}
