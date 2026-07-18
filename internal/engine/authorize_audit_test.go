package engine_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/nathanctay/warden/internal/engine"
	"github.com/nathanctay/warden/internal/store"
)

func TestCreateCaseAuditUsesUserPrefixWhenUnrestricted(t *testing.T) {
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
		Workflow:        "building_permit",
		WorkflowVersion: 2,
		Caller:          engine.Caller{Subject: "jane", Roles: []string{"applicant"}},
		Data:            json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	hist, err := st.History(ctx, created.ID, store.HistoryFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(hist.Events) != 1 || hist.Events[0].Actor != "user:jane" {
		t.Fatalf("create audit actor=%v", hist.Events)
	}

	reviewed, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review",
		Caller:          engine.Caller{Subject: "tom", Roles: []string{"staff"}},
		ExpectedVersion: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	hist, err = st.History(ctx, reviewed.ID, store.HistoryFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(hist.Events) < 2 || hist.Events[1].Actor != "staff:tom" {
		t.Fatalf("transition audit events=%v", hist.Events)
	}
}
