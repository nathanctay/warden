package engine

import (
	"fmt"
	"strings"
)

// Definition is a structurally validated workflow loaded from YAML.
// It is not yet bound to guard implementations.
type Definition struct {
	Name               string
	Version            int
	Initial            string
	CreateRequiresRole string
	States             []StateDef
}

type StateDef struct {
	ID          string
	Terminal    bool
	Transitions []TransitionDef
}

type TransitionDef struct {
	To           string
	RequiresRole string
	Guard        string
}

func validateDefinition(d *Definition) error {
	d.Name = strings.TrimSpace(d.Name)
	d.Initial = strings.TrimSpace(d.Initial)
	d.CreateRequiresRole = strings.TrimSpace(d.CreateRequiresRole)

	if d.Name == "" {
		return fmt.Errorf("engine: workflow name is required: %w", ErrInvalid)
	}
	if d.Version < 1 {
		return fmt.Errorf("engine: workflow %q: version must be >= 1: %w", d.Name, ErrInvalid)
	}
	if d.Initial == "" {
		return fmt.Errorf("engine: workflow %q: initial is required: %w", d.Name, ErrInvalid)
	}
	if len(d.States) == 0 {
		return fmt.Errorf("engine: workflow %q: at least one state is required: %w", d.Name, ErrInvalid)
	}

	stateIDs := make(map[string]int, len(d.States))
	for i := range d.States {
		s := &d.States[i]
		s.ID = strings.TrimSpace(s.ID)
		if s.ID == "" {
			return fmt.Errorf("engine: workflow %q: state[%d] id is required: %w", d.Name, i, ErrInvalid)
		}
		if _, dup := stateIDs[s.ID]; dup {
			return fmt.Errorf("engine: workflow %q: duplicate state %q: %w", d.Name, s.ID, ErrInvalid)
		}
		stateIDs[s.ID] = i

		if s.Terminal && len(s.Transitions) > 0 {
			return fmt.Errorf("engine: workflow %q: terminal state %q has transitions: %w", d.Name, s.ID, ErrInvalid)
		}
		if !s.Terminal && len(s.Transitions) == 0 {
			return fmt.Errorf("engine: workflow %q: non-terminal state %q has no transitions: %w", d.Name, s.ID, ErrInvalid)
		}

		seenTo := make(map[string]struct{}, len(s.Transitions))
		for j := range s.Transitions {
			t := &s.Transitions[j]
			t.To = strings.TrimSpace(t.To)
			t.RequiresRole = strings.TrimSpace(t.RequiresRole)
			t.Guard = strings.TrimSpace(t.Guard)
			if t.To == "" {
				return fmt.Errorf("engine: workflow %q: state %q: transition[%d] to is required: %w", d.Name, s.ID, j, ErrInvalid)
			}
			if t.To == s.ID {
				return fmt.Errorf("engine: workflow %q: state %q: self-transition forbidden: %w", d.Name, s.ID, ErrInvalid)
			}
			if _, dup := seenTo[t.To]; dup {
				return fmt.Errorf("engine: workflow %q: state %q: duplicate transition to %q: %w", d.Name, s.ID, t.To, ErrInvalid)
			}
			seenTo[t.To] = struct{}{}
		}
	}

	if _, ok := stateIDs[d.Initial]; !ok {
		return fmt.Errorf("engine: workflow %q: initial state %q does not exist: %w", d.Name, d.Initial, ErrInvalid)
	}

	for _, s := range d.States {
		for _, t := range s.Transitions {
			if _, ok := stateIDs[t.To]; !ok {
				return fmt.Errorf("engine: workflow %q: state %q transitions to unknown %q: %w", d.Name, s.ID, t.To, ErrInvalid)
			}
		}
	}

	if err := checkReachable(d); err != nil {
		return err
	}
	return nil
}

func checkReachable(d *Definition) error {
	adj := make(map[string][]string, len(d.States))
	for _, s := range d.States {
		for _, t := range s.Transitions {
			adj[s.ID] = append(adj[s.ID], t.To)
		}
	}

	seen := map[string]struct{}{d.Initial: {}}
	queue := []string{d.Initial}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range adj[cur] {
			if _, ok := seen[next]; ok {
				continue
			}
			seen[next] = struct{}{}
			queue = append(queue, next)
		}
	}

	for _, s := range d.States {
		if _, ok := seen[s.ID]; !ok {
			return fmt.Errorf("engine: workflow %q: unreachable state %q: %w", d.Name, s.ID, ErrInvalid)
		}
	}
	return nil
}

func defKey(name string, version int) string {
	return fmt.Sprintf("%s@%d", name, version)
}
