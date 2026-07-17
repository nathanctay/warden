package engine

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

type workflowDTO struct {
	Name               string     `yaml:"name"`
	Version            int        `yaml:"version"`
	Initial            string     `yaml:"initial"`
	CreateRequiresRole string     `yaml:"create_requires_role"`
	States             []stateDTO `yaml:"states"`
}

type stateDTO struct {
	ID          string          `yaml:"id"`
	Terminal    bool            `yaml:"terminal"`
	SLAHours    *int            `yaml:"sla_hours"`
	OnSLABreach *slaBreachDTO   `yaml:"on_sla_breach"`
	Transitions []transitionDTO `yaml:"transitions"`
}

type slaBreachDTO struct {
	To string `yaml:"to"`
}

type transitionDTO struct {
	To           string `yaml:"to"`
	RequiresRole string `yaml:"requires_role"`
	Guard        string `yaml:"guard"`
}

func LoadDir(dir string) ([]Definition, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("engine: read workflows dir: %w", err)
	}

	var defs []Definition
	seen := make(map[string]struct{})
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || (!strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".yml")) {
			continue
		}
		def, err := LoadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		key := defKey(def.Name, def.Version)
		if _, dup := seen[key]; dup {
			return nil, fmt.Errorf("engine: duplicate workflow %s: %w", key, ErrInvalid)
		}
		seen[key] = struct{}{}
		defs = append(defs, def)
	}
	if len(defs) == 0 {
		return nil, fmt.Errorf("engine: no workflow definitions in %s: %w", dir, ErrInvalid)
	}
	return defs, nil
}

func LoadFile(path string) (Definition, error) {
	f, err := os.Open(path)
	if err != nil {
		return Definition{}, fmt.Errorf("engine: open %s: %w", path, err)
	}
	defer f.Close()

	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)

	var dto workflowDTO
	if err := dec.Decode(&dto); err != nil {
		return Definition{}, fmt.Errorf("engine: decode %s: %w: %w", path, err, ErrInvalid)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return Definition{}, fmt.Errorf("engine: decode %s: multiple YAML documents are not allowed: %w", path, ErrInvalid)
		}
		return Definition{}, fmt.Errorf("engine: decode %s: %w: %w", path, err, ErrInvalid)
	}

	def := Definition{
		Name:               dto.Name,
		Version:            dto.Version,
		Initial:            dto.Initial,
		CreateRequiresRole: dto.CreateRequiresRole,
		States:             make([]StateDef, len(dto.States)),
	}
	for i, s := range dto.States {
		st := StateDef{
			ID:          s.ID,
			Terminal:    s.Terminal,
			Transitions: make([]TransitionDef, len(s.Transitions)),
		}
		hoursPresent := s.SLAHours != nil
		breachPresent := s.OnSLABreach != nil
		if hoursPresent || breachPresent {
			st.HasSLA = true
			if hoursPresent {
				st.SLAHours = *s.SLAHours
			}
			if breachPresent {
				st.SLABreachTo = s.OnSLABreach.To
			}
		}
		for j, t := range s.Transitions {
			st.Transitions[j] = TransitionDef{
				To:           t.To,
				RequiresRole: t.RequiresRole,
				Guard:        t.Guard,
			}
		}
		def.States[i] = st
	}

	if err := validateDefinition(&def); err != nil {
		return Definition{}, fmt.Errorf("%s: %w", path, err)
	}
	return def, nil
}
