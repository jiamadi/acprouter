package skill

type skill struct {
	name, description, hint, body, path string
}

// Catalog is the set of portable workspace skills discovered for a session.
type Catalog []skill

type Command struct{ Name, Description, Hint string }

func (c Catalog) Commands() []Command {
	commands := make([]Command, 0, len(c))
	for _, skill := range c {
		commands = append(commands, Command{skill.name, skill.description, skill.hint})
	}
	return commands
}
