package commands

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

var commandNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

var ErrInvalidCommand = errors.New("invalid command")

type Handler func(context.Context, []string) (string, error)

type Definition struct {
	Name        string
	Description string
	Handler     Handler
}

type Registry struct{ commands map[string]Definition }

func NewRegistry() *Registry { return &Registry{commands: make(map[string]Definition)} }

func (r *Registry) Register(definition Definition) error {
	if r == nil || r.commands == nil || !commandNamePattern.MatchString(definition.Name) ||
		strings.TrimSpace(definition.Description) == "" || len(definition.Description) > 100 || definition.Handler == nil {
		return ErrInvalidCommand
	}
	if _, exists := r.commands[definition.Name]; exists {
		return ErrInvalidCommand
	}
	r.commands[definition.Name] = definition
	return nil
}

func (r *Registry) Definition(name string) (Definition, bool) {
	if r == nil {
		return Definition{}, false
	}
	definition, ok := r.commands[name]
	return definition, ok
}

func (r *Registry) Names() []string {
	if r == nil {
		return nil
	}
	names := make([]string, 0, len(r.commands))
	for name := range r.commands {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (r *Registry) Execute(ctx context.Context, name string, arguments []string) (string, bool, error) {
	definition, ok := r.Definition(name)
	if !ok {
		return "", false, nil
	}
	if ctx == nil {
		return "", true, ErrInvalidCommand
	}
	response, err := definition.Handler(ctx, append([]string(nil), arguments...))
	if err != nil {
		return "", true, fmt.Errorf("command %s failed: %w", name, err)
	}
	return response, true, nil
}

// ParsePrefix supports the shared legacy prefix and direct bot mentions. It
// does not parse commands from bots or empty arguments.
func ParsePrefix(content, botID string) (name string, arguments []string, matched bool) {
	content = strings.TrimSpace(content)
	if strings.HasPrefix(content, "j!") {
		content = strings.TrimSpace(strings.TrimPrefix(content, "j!"))
	} else if botID != "" {
		mention := "<@" + botID + ">"
		mentionNick := "<@!" + botID + ">"
		if strings.HasPrefix(content, mentionNick) {
			content = strings.TrimSpace(strings.TrimPrefix(content, mentionNick))
		} else if strings.HasPrefix(content, mention) {
			content = strings.TrimSpace(strings.TrimPrefix(content, mention))
		} else {
			return "", nil, false
		}
	}
	parts := strings.Fields(content)
	if len(parts) == 0 {
		return "", nil, false
	}
	arguments = append([]string(nil), parts[1:]...)
	return strings.ToLower(parts[0]), arguments, true
}

type HealthDatabase interface{ Health(context.Context) error }

func DefaultRegistry(database HealthDatabase) (*Registry, error) {
	registry := NewRegistry()
	if err := registry.Register(Definition{Name: "ping", Description: "Check whether Neko-Tori is responding.", Handler: func(context.Context, []string) (string, error) {
		return "Pong! Neko-Tori is awake.", nil
	}}); err != nil {
		return nil, err
	}
	if err := registry.Register(Definition{Name: "db-health", Description: "Check whether the connected NekoDB is reachable.", Handler: func(ctx context.Context, _ []string) (string, error) {
		if database == nil {
			return "NekoDB is not configured.", nil
		}
		if err := database.Health(ctx); err != nil {
			return "NekoDB is unavailable right now.", nil
		}
		return "NekoDB is reachable and authenticated.", nil
	}}); err != nil {
		return nil, err
	}
	return registry, nil
}
