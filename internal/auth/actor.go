package auth

import (
	"fmt"
	"sort"
	"strings"

	"github.com/nathanctay/warden/internal/actor"
)

// ParseRolesCSV splits a comma-separated role list, then canonicalizes it.
func ParseRolesCSV(raw string) ([]string, error) {
	parts := strings.Split(raw, ",")
	roles := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		roles = append(roles, p)
	}
	return canonicalizeRoles(roles)
}

// canonicalizeRoles validates, rejects reserved roles, deduplicates, and sorts.
func canonicalizeRoles(roles []string) ([]string, error) {
	if len(roles) == 0 {
		return nil, fmt.Errorf("%w: at least one role required", ErrInvalid)
	}
	if len(roles) > MaxRoles {
		return nil, fmt.Errorf("%w: at most %d roles", ErrInvalid, MaxRoles)
	}
	seen := make(map[string]struct{}, len(roles))
	out := make([]string, 0, len(roles))
	for _, raw := range roles {
		role := strings.TrimSpace(raw)
		if err := actor.ValidateRole(role); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		if actor.ReservedHTTPRole(role) {
			return nil, fmt.Errorf("%w: role %q is reserved", ErrInvalid, role)
		}
		if _, ok := seen[role]; ok {
			continue
		}
		seen[role] = struct{}{}
		out = append(out, role)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: at least one role required", ErrInvalid)
	}
	sort.Strings(out)
	return out, nil
}

// validateAuditActors ensures every role:subject and user:subject fits MaxActorLen.
func validateAuditActors(subject string, roles []string) error {
	if _, err := actor.Format(actor.RoleUser, subject); err != nil {
		return fmt.Errorf("%w: unrestricted audit actor: %v", ErrInvalid, err)
	}
	for _, role := range roles {
		if _, err := actor.Format(role, subject); err != nil {
			return fmt.Errorf("%w: audit actor for role %q: %v", ErrInvalid, role, err)
		}
	}
	return nil
}

func principalFromUser(u User) (Principal, error) {
	subject, err := actor.CanonicalSubject(u.Subject)
	if err != nil {
		return Principal{}, fmt.Errorf("%w: persisted subject: %v", ErrStoredPrincipal, err)
	}
	roles, err := canonicalizeRoles(u.Roles)
	if err != nil {
		return Principal{}, fmt.Errorf("%w: persisted roles: %v", ErrStoredPrincipal, err)
	}
	if err := validateAuditActors(subject, roles); err != nil {
		return Principal{}, fmt.Errorf("%w: %v", ErrStoredPrincipal, err)
	}
	return Principal{
		UserID:   u.ID,
		Username: u.Username,
		Subject:  subject,
		Roles:    roles,
	}, nil
}
