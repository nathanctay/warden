package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nathanctay/warden/internal/engine"
	"github.com/nathanctay/warden/internal/store"
)

func TestBuildingPermitScenario(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(t, nil)

	created, err := eng.CreateCase(ctx, engine.CreateCaseInput{
		Workflow:        "building_permit",
		WorkflowVersion: 1,
		Actor:           "applicant:jane",
		Data:            json.RawMessage(`{"applicant":"jane@example.com"}`),
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if _, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "approved", Actor: "staff:tom", ExpectedVersion: 1,
	}); !errors.Is(err, engine.ErrIllegalTransition) {
		t.Fatalf("skip ahead: %v", err)
	}

	if _, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Actor: "applicant:jane", ExpectedVersion: 1,
	}); !errors.Is(err, engine.ErrForbidden) {
		t.Fatalf("wrong role: %v", err)
	}

	reviewing, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Actor: "staff:tom", ExpectedVersion: 1,
	})
	if err != nil {
		t.Fatalf("start review: %v", err)
	}
	if reviewing.State != "under_review" || reviewing.Version != 2 {
		t.Fatalf("reviewing: %+v", reviewing)
	}

	if _, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "approved", Actor: "applicant:jane", ExpectedVersion: 2,
	}); !errors.Is(err, engine.ErrForbidden) {
		t.Fatalf("applicant approve: %v", err)
	}

	if _, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Actor: "staff:tom", ExpectedVersion: 1,
	}); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("stale expected_version: %v", err)
	}

	approved, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "approved", Actor: "staff:tom", ExpectedVersion: 2,
	})
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if approved.State != "approved" || approved.Version != 3 {
		t.Fatalf("approved: %+v", approved)
	}
}

func TestGuardExecutionError(t *testing.T) {
	ctx := context.Background()
	def, err := engine.LoadFile(filepath.Join("testdata", "with_guard.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	reg := engine.NewGuardRegistry()
	_ = reg.Register("needs_flag", func(context.Context, engine.GuardContext) (bool, error) {
		return false, fmt.Errorf("lookup: %w", store.ErrNotFound)
	})
	s := openStore(t)
	eng, err := engine.New(s, []engine.Definition{def}, reg, fixedIDs("g1"), nil)
	if err != nil {
		t.Fatal(err)
	}
	created, err := eng.CreateCase(ctx, engine.CreateCaseInput{
		Workflow: "guarded", WorkflowVersion: 1, Actor: "applicant:jane",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "b", Actor: "staff:tom", ExpectedVersion: 1,
	})
	if err == nil {
		t.Fatal("want operational error")
	}
	if !errors.Is(err, engine.ErrOperational) {
		t.Fatalf("want ErrOperational, got %v", err)
	}
	if errors.Is(err, engine.ErrDenied) {
		t.Fatalf("guard failure must not be Denied: %v", err)
	}
	if errors.Is(err, store.ErrNotFound) {
		t.Fatalf("underlying store sentinel must not remain in chain: %v", err)
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Fatalf("Error() should retain cause text for logs, got %v", err)
	}
}

func TestMalformedTransitionData(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(t, fixedIDs("bad-json"))
	created, err := eng.CreateCase(ctx, engine.CreateCaseInput{
		Workflow: "building_permit", WorkflowVersion: 1, Actor: "applicant:jane",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Actor: "staff:tom", ExpectedVersion: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "needs_correction", Actor: "staff:tom", ExpectedVersion: 2,
	}); err != nil {
		t.Fatal(err)
	}
	_, err = eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Actor: "applicant:jane", ExpectedVersion: 3,
		Data: json.RawMessage(`[`),
	})
	if !errors.Is(err, engine.ErrInvalid) {
		t.Fatalf("got %v, want ErrInvalid", err)
	}
}

func TestMissingGuardAtNew(t *testing.T) {
	def, err := engine.LoadFile(filepath.Join("testdata", "with_guard.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = engine.New(openStore(t), []engine.Definition{def}, engine.NewGuardRegistry(), nil, nil)
	if !errors.Is(err, engine.ErrInvalid) {
		t.Fatalf("got %v, want ErrInvalid", err)
	}
}

func TestUnavailableDefinition(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)

	created, err := s.CreateCase(ctx, store.Case{
		ID: "orphan", Workflow: "building_permit", WorkflowVersion: 99, State: "submitted",
	}, store.Event{ToState: "submitted", Actor: "applicant:jane"})
	if err != nil {
		t.Fatal(err)
	}

	eng := newTestEngineWithStore(t, s, fixedIDs("unused"))
	_, err = eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Actor: "staff:tom", ExpectedVersion: 1,
	})
	if !errors.Is(err, engine.ErrUnavailableDefinition) {
		t.Fatalf("got %v, want ErrUnavailableDefinition", err)
	}
}

func TestConcurrentTransitionConflict(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(t, fixedIDs("race-case"))

	created, err := eng.CreateCase(ctx, engine.CreateCaseInput{
		Workflow: "building_permit", WorkflowVersion: 1, Actor: "applicant:jane",
	})
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := eng.Transition(ctx, engine.TransitionInput{
				CaseID: created.ID, To: "under_review", Actor: "staff:tom", ExpectedVersion: 1,
			})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)

	var ok, conflict int
	for err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, engine.ErrConflict):
			conflict++
		default:
			t.Fatalf("unexpected err: %v", err)
		}
	}
	if ok != 1 || conflict != 1 {
		t.Fatalf("ok=%d conflict=%d", ok, conflict)
	}
}

func TestRejectedTransitionDoesNotAppend(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	eng := newTestEngineWithStore(t, s, fixedIDs("hist-case"))

	created, err := eng.CreateCase(ctx, engine.CreateCaseInput{
		Workflow: "building_permit", WorkflowVersion: 1, Actor: "applicant:jane",
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "approved", Actor: "staff:tom", ExpectedVersion: 1,
	}); !errors.Is(err, engine.ErrIllegalTransition) {
		t.Fatalf("got %v", err)
	}

	hist, err := s.History(ctx, created.ID, store.HistoryFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(hist.Events) != 1 {
		t.Fatalf("history len=%d, want 1", len(hist.Events))
	}
}

func newTestEngine(t *testing.T, ids engine.IDGenerator) *engine.Engine {
	t.Helper()
	return newTestEngineWithStore(t, openStore(t), ids)
}

func newTestEngineWithStore(t *testing.T, s store.EventStore, ids engine.IDGenerator) *engine.Engine {
	t.Helper()
	defs, err := engine.LoadDir(filepath.Join("..", "..", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	eng, err := engine.New(s, defs, engine.DemoGuards(), ids, nil)
	if err != nil {
		t.Fatal(err)
	}
	return eng
}

func openStore(t *testing.T) *store.SQLiteStore {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "warden.db"), filepath.Join("..", "..", "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func fixedIDs(id string) engine.IDGenerator {
	var n atomic.Uint64
	return func() string {
		i := n.Add(1)
		if i == 1 {
			return id
		}
		return id + "-" + string(rune('a'+int(i%26)))
	}
}
