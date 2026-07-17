package engine

import (
	"fmt"
	"strings"
	"unicode"
)

type Actor struct {
	Role string
	ID   string
	Raw  string
}

// validateRoleName enforces the shared role grammar used by actors and workflow YAML.
// Roles are non-empty tokens without ':' (so role:id stays unambiguous).
func validateRoleName(role string) error {
	if role == "" {
		return fmt.Errorf("engine: role is empty: %w", ErrInvalid)
	}
	if len(role) > maxRoleLen {
		return fmt.Errorf("engine: role exceeds %d bytes: %w", maxRoleLen, ErrInvalid)
	}
	if strings.Contains(role, ":") {
		return fmt.Errorf("engine: role %q must not contain ':': %w", role, ErrInvalid)
	}
	for _, r := range role {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' {
			continue
		}
		return fmt.Errorf("engine: role %q has invalid character %q: %w", role, r, ErrInvalid)
	}
	return nil
}

func ParseActor(raw string) (Actor, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Actor{}, fmt.Errorf("engine: actor: %w", ErrInvalid)
	}
	if len(raw) > maxActorLen {
		return Actor{}, fmt.Errorf("engine: actor exceeds %d bytes: %w", maxActorLen, ErrInvalid)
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
	if err := validateRoleName(role); err != nil {
		return Actor{}, fmt.Errorf("engine: actor %q: %w", raw, err)
	}
	if len(id) > maxActorLen {
		return Actor{}, fmt.Errorf("engine: actor id exceeds %d bytes: %w", maxActorLen, ErrInvalid)
	}
	return Actor{Role: role, ID: id, Raw: role + ":" + id}, nil
}
