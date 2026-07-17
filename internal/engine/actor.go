package engine

import (
	"fmt"
	"strings"
)

type Actor struct {
	Role string
	ID   string
	Raw  string
}

func ParseActor(raw string) (Actor, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Actor{}, fmt.Errorf("engine: actor: %w", ErrInvalid)
	}
	role, id, ok := strings.Cut(raw, ":")
	if !ok {
		return Actor{}, fmt.Errorf("engine: actor %q: expected role:id: %w", raw, ErrInvalid)
	}
	role = strings.TrimSpace(role)
	id = strings.TrimSpace(id)
	if role == "" || id == "" {
		return Actor{}, fmt.Errorf("engine: actor %q: empty role or id: %w", raw, ErrInvalid)
	}
	return Actor{Role: role, ID: id, Raw: role + ":" + id}, nil
}
