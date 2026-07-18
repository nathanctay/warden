package auth

import (
	"fmt"

	"github.com/nathanctay/warden/internal/actor"
)

// parseHTTPActor parses role:id with engine-compatible limits and rejects
// reserved roles that must not be provisioned for HTTP users.
// Callers must persist parsed.Raw (canonical form).
func parseHTTPActor(raw string) (actor.Actor, error) {
	a, err := actor.Parse(raw)
	if err != nil {
		return actor.Actor{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if actor.ReservedHTTPRole(a.Role) {
		return actor.Actor{}, fmt.Errorf("%w: role %q is reserved for in-process callers", ErrInvalid, a.Role)
	}
	return a, nil
}
