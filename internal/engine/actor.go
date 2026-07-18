package engine

import (
	"fmt"

	"github.com/nathanctay/warden/internal/actor"
)

// Actor is a parsed role:id principal (shared grammar with auth).
type Actor = actor.Actor

func validateRoleName(role string) error {
	if err := actor.ValidateRole(role); err != nil {
		return fmt.Errorf("engine: %v: %w", err, ErrInvalid)
	}
	return nil
}

func ParseActor(raw string) (Actor, error) {
	a, err := actor.Parse(raw)
	if err != nil {
		return Actor{}, fmt.Errorf("engine: %v: %w", err, ErrInvalid)
	}
	return a, nil
}
