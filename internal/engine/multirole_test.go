package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nathanctay/warden/internal/engine"
	"github.com/nathanctay/warden/internal/store"
)

func TestMultiRoleCallerAndGuardContext(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "warden.db"), filepath.Join("..", "..", "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	defs := []engine.Definition{{
		Name:    "multi_role",
		Version: 1,
		Initial: "a",
		States: []engine.StateDef{
			{ID: "a", Transitions: []engine.TransitionDef{{To: "b", RequiresRole: "staff", Guard: "see_roles"}}},
			{ID: "b", Terminal: true},
		},
	}}
	reg := engine.NewGuardRegistry()
	var seen engine.GuardContext
	if err := reg.Register("see_roles", func(_ context.Context, g engine.GuardContext) (bool, error) {
		seen = g
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	eng, err := engine.New(st, defs, reg, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	caller := engine.Caller{Subject: "pat", Roles: []string{"staff", "applicant"}}
	created, err := eng.CreateCase(ctx, engine.CreateCaseInput{
		Workflow: "multi_role", WorkflowVersion: 1, Caller: caller, Data: json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	hist, err := st.History(ctx, created.ID, store.HistoryFilter{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if hist.Events[0].Actor != "user:pat" {
		t.Fatalf("create actor=%q", hist.Events[0].Actor)
	}

	moved, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "b", Caller: caller, ExpectedVersion: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if moved.State != "b" {
		t.Fatalf("state=%q", moved.State)
	}
	if seen.Subject != "pat" || seen.AuthorizedRole != "staff" {
		t.Fatalf("guard context subject=%q authRole=%q", seen.Subject, seen.AuthorizedRole)
	}
	if !slices.Equal(seen.Roles, []string{"applicant", "staff"}) {
		t.Fatalf("guard roles=%v", seen.Roles)
	}
	hist, err = st.History(ctx, created.ID, store.HistoryFilter{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if hist.Events[1].Actor != "staff:pat" {
		t.Fatalf("transition actor=%q", hist.Events[1].Actor)
	}
}

func TestCallerCannotForgeSystemRole(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "warden.db"), filepath.Join("..", "..", "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	defs, err := engine.LoadDir(filepath.Join("..", "..", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	eng, err := engine.New(st, defs, engine.DemoGuards(), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	created, err := eng.CreateCase(ctx, engine.CreateCaseInput{
		Workflow: "building_permit", WorkflowVersion: 2,
		Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}},
		Data:   json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	reviewed, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review",
		Caller:          engine.Caller{Subject: "tom", Roles: []string{"staff"}},
		ExpectedVersion: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.Transition(ctx, engine.TransitionInput{
		CaseID: reviewed.ID, To: "escalated",
		Caller:          engine.Caller{Subject: "evil", Roles: []string{"system"}},
		ExpectedVersion: reviewed.Version,
	})
	if !errors.Is(err, engine.ErrInvalid) {
		t.Fatalf("forged system role: got %v, want ErrInvalid", err)
	}
}
