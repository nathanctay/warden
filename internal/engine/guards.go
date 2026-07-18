package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nathanctay/warden/internal/store"
)

// GuardContext is the read-only view passed to transition guards.
type GuardContext struct {
	Current        store.Case
	ProposedData   json.RawMessage // informational only; guards must not treat this as trusted fact
	Subject        string
	Roles          []string
	AuthorizedRole string // empty when the transition has no role requirement
	To             string
	Reason         string
}

type GuardFunc func(context.Context, GuardContext) (bool, error)

type GuardRegistry struct {
	fns map[string]GuardFunc
}

func NewGuardRegistry() *GuardRegistry {
	return &GuardRegistry{fns: make(map[string]GuardFunc)}
}

func (r *GuardRegistry) Register(name string, fn GuardFunc) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("engine: guard name: %w", ErrInvalid)
	}
	if fn == nil {
		return fmt.Errorf("engine: guard %q: nil function: %w", name, ErrInvalid)
	}
	if _, exists := r.fns[name]; exists {
		return fmt.Errorf("engine: guard %q already registered: %w", name, ErrInvalid)
	}
	r.fns[name] = fn
	return nil
}

func (r *GuardRegistry) clone() map[string]GuardFunc {
	out := make(map[string]GuardFunc, len(r.fns))
	for k, v := range r.fns {
		out[k] = v
	}
	return out
}

func cloneJSON(data json.RawMessage) json.RawMessage {
	if data == nil {
		return nil
	}
	out := make(json.RawMessage, len(data))
	copy(out, data)
	return out
}
