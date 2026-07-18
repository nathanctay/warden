package engine

import (
	"fmt"
	"sort"
	"strings"

	"github.com/nathanctay/warden/internal/actor"
)

// Caller is an authenticated principal for create/transition authorization.
// Reserved roles system and user are rejected; the scheduler uses an unexported path.
type Caller struct {
	Subject string
	Roles   []string
}

// authorize checks required roles against the caller's role set.
// required empty → unrestricted; audit actor is user:<subject>.
// required non-empty → first matching role in required order; audit is R:<subject>.
func authorize(caller Caller, required []string) (authorizedRole, auditActor string, err error) {
	subject, err := actor.CanonicalSubject(caller.Subject)
	if err != nil {
		return "", "", fmt.Errorf("engine: caller subject: %w", ErrInvalid)
	}
	roles, err := canonicalizeCallerRoles(caller.Roles)
	if err != nil {
		return "", "", err
	}
	if len(required) == 0 {
		raw, err := actor.Format(actor.RoleUser, subject)
		if err != nil {
			return "", "", fmt.Errorf("engine: audit actor: %v: %w", err, ErrInvalid)
		}
		return "", raw, nil
	}
	have := make(map[string]struct{}, len(roles))
	for _, r := range roles {
		have[r] = struct{}{}
	}
	for _, req := range required {
		req = strings.TrimSpace(req)
		if req == "" {
			continue
		}
		if req == actor.RoleUser {
			return "", "", fmt.Errorf("engine: role %q is not assignable: %w", req, ErrInvalid)
		}
		if _, ok := have[req]; !ok {
			continue
		}
		raw, err := actor.Format(req, subject)
		if err != nil {
			return "", "", fmt.Errorf("engine: audit actor: %v: %w", err, ErrInvalid)
		}
		return req, raw, nil
	}
	return "", "", fmt.Errorf("engine: role not authorized: %w", ErrForbidden)
}

func canonicalizeCallerRoles(roles []string) ([]string, error) {
	if len(roles) == 0 {
		return nil, fmt.Errorf("engine: caller has no roles: %w", ErrInvalid)
	}
	seen := make(map[string]struct{}, len(roles))
	out := make([]string, 0, len(roles))
	for _, raw := range roles {
		role := strings.TrimSpace(raw)
		if err := actor.ValidateRole(role); err != nil {
			return nil, fmt.Errorf("engine: caller role: %v: %w", err, ErrInvalid)
		}
		if actor.ReservedHTTPRole(role) {
			return nil, fmt.Errorf("engine: caller role %q is reserved: %w", role, ErrInvalid)
		}
		if _, ok := seen[role]; ok {
			continue
		}
		seen[role] = struct{}{}
		out = append(out, role)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("engine: caller has no roles: %w", ErrInvalid)
	}
	sort.Strings(out)
	return out, nil
}

func requiredRoles(role string) []string {
	role = strings.TrimSpace(role)
	if role == "" {
		return nil
	}
	return []string{role}
}

func authorizeTransition(in TransitionInput, requiresRole string) (authorizedRole, auditActor string, err error) {
	if in.system {
		return authorizeSystem(requiresRole)
	}
	return authorize(in.Caller, requiredRoles(requiresRole))
}

// authorizeSystem is the only path that may produce a system: audit actor.
func authorizeSystem(requiresRole string) (authorizedRole, auditActor string, err error) {
	requiresRole = strings.TrimSpace(requiresRole)
	if requiresRole != "" && requiresRole != actor.RoleSystem {
		return "", "", fmt.Errorf("engine: system caller cannot take role %q: %w", requiresRole, ErrForbidden)
	}
	if requiresRole == actor.RoleSystem {
		return actor.RoleSystem, SystemSchedulerActor, nil
	}
	// Unrestricted system edge (allowed by definition for SLA): still record system:scheduler.
	return "", SystemSchedulerActor, nil
}
