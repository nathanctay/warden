package engine

import (
	"fmt"
	"strings"
	"time"
)

// MaxSLAHours caps sla_hours before converting to time.Duration.
const MaxSLAHours = 8760 // 1 year

// SystemSchedulerActor is the actor used for declarative SLA breach transitions.
// ParseActor yields role "system".
const SystemSchedulerActor = "system:scheduler"

// SLASpec is the compiled SLA for a state.
type SLASpec struct {
	Hours    int
	Target   string
	Duration time.Duration
}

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
	HasSLA      bool // true when sla_hours / on_sla_breach were present in YAML
	SLAHours    int
	SLABreachTo string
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
	if len(d.Name) > maxWorkflowLen {
		return fmt.Errorf("engine: workflow name exceeds %d bytes: %w", maxWorkflowLen, ErrInvalid)
	}
	if err := validateOptionalRole(d.CreateRequiresRole); err != nil {
		return fmt.Errorf("engine: workflow %q: create_requires_role: %w", d.Name, err)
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
		s.SLABreachTo = strings.TrimSpace(s.SLABreachTo)
		if s.ID == "" {
			return fmt.Errorf("engine: workflow %q: state[%d] id is required: %w", d.Name, i, ErrInvalid)
		}
		if len(s.ID) > maxStateNameLen {
			return fmt.Errorf("engine: workflow %q: state %q id exceeds %d bytes: %w", d.Name, s.ID, maxStateNameLen, ErrInvalid)
		}
		if _, dup := stateIDs[s.ID]; dup {
			return fmt.Errorf("engine: workflow %q: duplicate state %q: %w", d.Name, s.ID, ErrInvalid)
		}
		stateIDs[s.ID] = i

		if s.HasSLA {
			if s.Terminal {
				return fmt.Errorf("engine: workflow %q: terminal state %q cannot have SLA: %w", d.Name, s.ID, ErrInvalid)
			}
			if s.SLABreachTo == "" {
				return fmt.Errorf("engine: workflow %q: state %q: on_sla_breach.to is required when SLA is set: %w", d.Name, s.ID, ErrInvalid)
			}
			if len(s.SLABreachTo) > maxStateNameLen {
				return fmt.Errorf("engine: workflow %q: state %q: on_sla_breach.to exceeds %d bytes: %w", d.Name, s.ID, maxStateNameLen, ErrInvalid)
			}
			if s.SLAHours < 1 {
				return fmt.Errorf("engine: workflow %q: state %q: sla_hours must be >= 1: %w", d.Name, s.ID, ErrInvalid)
			}
			if s.SLAHours > MaxSLAHours {
				return fmt.Errorf("engine: workflow %q: state %q: sla_hours exceeds %d: %w", d.Name, s.ID, MaxSLAHours, ErrInvalid)
			}
		} else if s.SLAHours != 0 || s.SLABreachTo != "" {
			return fmt.Errorf("engine: workflow %q: state %q: sla_hours and on_sla_breach.to must both be set or both absent: %w", d.Name, s.ID, ErrInvalid)
		}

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
			if len(t.To) > maxStateNameLen {
				return fmt.Errorf("engine: workflow %q: state %q: transition to exceeds %d bytes: %w", d.Name, s.ID, maxStateNameLen, ErrInvalid)
			}
			if err := validateOptionalRole(t.RequiresRole); err != nil {
				return fmt.Errorf("engine: workflow %q: state %q: transition to %q: %w", d.Name, s.ID, t.To, err)
			}
			if t.To == s.ID {
				return fmt.Errorf("engine: workflow %q: state %q: self-transition forbidden: %w", d.Name, s.ID, ErrInvalid)
			}
			if _, dup := seenTo[t.To]; dup {
				return fmt.Errorf("engine: workflow %q: state %q: duplicate transition to %q: %w", d.Name, s.ID, t.To, ErrInvalid)
			}
			seenTo[t.To] = struct{}{}
		}

		if s.HasSLA {
			tr, ok := findTransition(s.Transitions, s.SLABreachTo)
			if !ok {
				return fmt.Errorf("engine: workflow %q: state %q: on_sla_breach.to %q is not a declared transition: %w", d.Name, s.ID, s.SLABreachTo, ErrInvalid)
			}
			if tr.Guard != "" {
				return fmt.Errorf("engine: workflow %q: state %q: SLA breach transition %q must not have a guard: %w", d.Name, s.ID, s.SLABreachTo, ErrInvalid)
			}
			if tr.RequiresRole != "" && tr.RequiresRole != "system" {
				return fmt.Errorf("engine: workflow %q: state %q: SLA breach transition %q requires_role must be empty or %q: %w", d.Name, s.ID, s.SLABreachTo, "system", ErrInvalid)
			}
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

func findTransition(trs []TransitionDef, to string) (TransitionDef, bool) {
	for _, t := range trs {
		if t.To == to {
			return t, true
		}
	}
	return TransitionDef{}, false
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

func slaDuration(hours int) time.Duration {
	return time.Duration(hours) * time.Hour
}

func validateOptionalRole(role string) error {
	if role == "" {
		return nil
	}
	if err := validateRoleName(role); err != nil {
		return err
	}
	// "user" is the unrestricted audit namespace, not an assignable workflow role.
	if role == "user" {
		return fmt.Errorf("role %q is reserved for audit identity: %w", role, ErrInvalid)
	}
	return nil
}
