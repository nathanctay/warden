// Package actor defines the shared role:id grammar used by the engine and auth.
package actor

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

const (
	MaxActorLen = 128
	MaxRoleLen  = 64

	// RoleSystem is reserved for in-process callers (e.g. scheduler).
	// It must not be assigned to HTTP-provisioned users.
	RoleSystem = "system"
)

var ErrInvalid = errors.New("actor: invalid")

// Actor is a parsed role:id principal.
type Actor struct {
	Role string
	ID   string
	Raw  string
}

// ValidateRole enforces the shared role grammar used by actors and workflow YAML.
// Roles are non-empty tokens without ':' (so role:id stays unambiguous).
func ValidateRole(role string) error {
	if role == "" {
		return fmt.Errorf("role is empty: %w", ErrInvalid)
	}
	if len(role) > MaxRoleLen {
		return fmt.Errorf("role exceeds %d bytes: %w", MaxRoleLen, ErrInvalid)
	}
	if strings.Contains(role, ":") {
		return fmt.Errorf("role %q must not contain ':': %w", role, ErrInvalid)
	}
	for _, r := range role {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' {
			continue
		}
		return fmt.Errorf("role %q has invalid character %q: %w", role, r, ErrInvalid)
	}
	return nil
}

// Parse parses a role:id actor string.
func Parse(raw string) (Actor, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Actor{}, fmt.Errorf("actor: %w", ErrInvalid)
	}
	if len(raw) > MaxActorLen {
		return Actor{}, fmt.Errorf("actor exceeds %d bytes: %w", MaxActorLen, ErrInvalid)
	}
	role, id, ok := strings.Cut(raw, ":")
	if !ok {
		return Actor{}, fmt.Errorf("actor %q: expected role:id: %w", raw, ErrInvalid)
	}
	role = strings.TrimSpace(role)
	id = strings.TrimSpace(id)
	if role == "" || id == "" {
		return Actor{}, fmt.Errorf("actor %q: empty role or id: %w", raw, ErrInvalid)
	}
	if err := ValidateRole(role); err != nil {
		return Actor{}, fmt.Errorf("actor %q: %w", raw, err)
	}
	if len(id) > MaxActorLen {
		return Actor{}, fmt.Errorf("actor id exceeds %d bytes: %w", MaxActorLen, ErrInvalid)
	}
	return Actor{Role: role, ID: id, Raw: role + ":" + id}, nil
}

// ReservedHTTPRole reports whether role must not be provisioned for HTTP users.
func ReservedHTTPRole(role string) bool {
	return role == RoleSystem
}
