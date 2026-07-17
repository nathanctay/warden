package engine_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathanctay/warden/internal/engine"
)

func TestLoadSLAValidation(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(strings.TrimSpace(body)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("pair required", func(t *testing.T) {
		p := write("hours_only.yaml", `
name: x
version: 1
initial: a
states:
  - id: a
    sla_hours: 1
    transitions:
      - to: b
  - id: b
    terminal: true
`)
		_, err := engine.LoadFile(p)
		if err == nil {
			t.Fatal("expected error")
		}
		if !errors.Is(err, engine.ErrInvalid) {
			t.Fatalf("err=%v", err)
		}
	})

	t.Run("terminal sla rejected", func(t *testing.T) {
		p := write("term.yaml", `
name: x
version: 1
initial: a
states:
  - id: a
    transitions:
      - to: b
  - id: b
    terminal: true
    sla_hours: 1
    on_sla_breach:
      to: a
`)
		_, err := engine.LoadFile(p)
		if err == nil {
			t.Fatal("expected error")
		}
	})

	t.Run("breach role must be system", func(t *testing.T) {
		p := write("role.yaml", `
name: x
version: 1
initial: a
states:
  - id: a
    sla_hours: 1
    on_sla_breach:
      to: b
    transitions:
      - to: b
        requires_role: staff
  - id: b
    terminal: true
`)
		_, err := engine.LoadFile(p)
		if err == nil || !strings.Contains(err.Error(), "requires_role") {
			t.Fatalf("err=%v", err)
		}
	})

	t.Run("sla_hours zero still present", func(t *testing.T) {
		p := write("zero.yaml", `
name: x
version: 1
initial: a
states:
  - id: a
    sla_hours: 0
    on_sla_breach:
      to: b
    transitions:
      - to: b
        requires_role: system
  - id: b
    terminal: true
`)
		_, err := engine.LoadFile(p)
		if err == nil {
			t.Fatal("expected error for sla_hours: 0")
		}
	})

	t.Run("ok", func(t *testing.T) {
		p := write("ok.yaml", `
name: x
version: 1
initial: a
states:
  - id: a
    sla_hours: 2
    on_sla_breach:
      to: b
    transitions:
      - to: b
        requires_role: system
  - id: b
    terminal: true
`)
		def, err := engine.LoadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !def.States[0].HasSLA || def.States[0].SLAHours != 2 || def.States[0].SLABreachTo != "b" {
			t.Fatalf("%+v", def.States[0])
		}
	})
}
