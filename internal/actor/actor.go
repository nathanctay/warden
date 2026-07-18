// Package actor defines the shared role:id grammar used by the engine and auth.
package actor

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

const (
	MaxActorLen   = 128
	MaxRoleLen    = 64
	MaxSubjectLen = 64

	// RoleSystem is reserved for in-process callers (e.g. scheduler).
	RoleSystem = "system"
	// RoleUser is the identity prefix for unrestricted audit actors (user:<subject>).
	RoleUser = "user"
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

// ValidateSubject enforces a stable identity token for multi-role users.
func ValidateSubject(subject string) error {
	subject = strings.TrimSpace(subject)
	if subject == "" {
		return fmt.Errorf("subject is empty: %w", ErrInvalid)
	}
	if len(subject) > MaxSubjectLen {
		return fmt.Errorf("subject exceeds %d bytes: %w", MaxSubjectLen, ErrInvalid)
	}
	if strings.Contains(subject, ":") {
		return fmt.Errorf("subject %q must not contain ':': %w", subject, ErrInvalid)
	}
	for _, r := range subject {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.' {
			continue
		}
		return fmt.Errorf("subject %q has invalid character %q: %w", subject, r, ErrInvalid)
	}
	return nil
}

// CanonicalSubject trims and lowercases a subject after validation.
func CanonicalSubject(subject string) (string, error) {
	if err := ValidateSubject(subject); err != nil {
		return "", err
	}
	return strings.ToLower(strings.TrimSpace(subject)), nil
}

// Format builds role:id and enforces MaxActorLen.
func Format(role, id string) (string, error) {
	if err := ValidateRole(role); err != nil {
		return "", err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return "", fmt.Errorf("id is empty: %w", ErrInvalid)
	}
	raw := role + ":" + id
	if len(raw) > MaxActorLen {
		return "", fmt.Errorf("actor exceeds %d bytes: %w", MaxActorLen, ErrInvalid)
	}
	return raw, nil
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
	return role == RoleSystem || role == RoleUser
}
