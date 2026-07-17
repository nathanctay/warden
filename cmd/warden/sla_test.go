package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathanctay/warden/internal/engine"
	"github.com/nathanctay/warden/internal/scheduler"
	"github.com/nathanctay/warden/internal/store"
)

func TestRebuildMultiPageOverdueAndUntimed(t *testing.T) {
	ctx := context.Background()
	st := openCmdStore(t)

	wfPath := writeShortSLAWorkflow(t)
	defs, err := engine.LoadFile(wfPath)
	if err != nil {
		t.Fatal(err)
	}

	past := time.Now().Add(-2 * time.Hour)
	st.Now = func() time.Time { return past }

	var eng *engine.Engine
	sched, err := scheduler.New(scheduler.Options{
		Handler: func(ctx context.Context, tim scheduler.Timer) scheduler.Result {
			return classifyBreach(eng.ApplySLABreach(ctx, tim.CaseID, tim.State, tim.CaseVersion, tim.Target))
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	eng, err = engine.New(st, []engine.Definition{defs}, engine.NewGuardRegistry(), seqIDs(), &slaReconciler{sched: sched})
	if err != nil {
		t.Fatal(err)
	}

	// Untimed: remains in submitted (no SLA).
	_, err = eng.CreateCase(ctx, engine.CreateCaseInput{
		Workflow: "short_sla", WorkflowVersion: 1, Actor: "applicant:a",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Three overdue timed cases (entered 2h ago, SLA 1h).
	for i := 0; i < 3; i++ {
		c, err := eng.CreateCase(ctx, engine.CreateCaseInput{
			Workflow: "short_sla", WorkflowVersion: 1, Actor: "applicant:a",
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = eng.Transition(ctx, engine.TransitionInput{
			CaseID: c.ID, To: "under_review", Actor: "staff:tom", ExpectedVersion: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Fresh scheduler (restart recovery): rebuild then Start.
	var eng2 *engine.Engine
	var breached atomic.Int32
	sched2, err := scheduler.New(scheduler.Options{
		Handler: func(ctx context.Context, tim scheduler.Timer) scheduler.Result {
			err := eng2.ApplySLABreach(ctx, tim.CaseID, tim.State, tim.CaseVersion, tim.Target)
			res := classifyBreach(err)
			if err == nil {
				c, gerr := st.GetCase(ctx, tim.CaseID)
				if gerr == nil && c.State == "escalated" {
					breached.Add(1)
				}
			}
			return res
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	eng2, err = engine.New(st, []engine.Definition{defs}, engine.NewGuardRegistry(), nil, &slaReconciler{sched: sched2})
	if err != nil {
		t.Fatal(err)
	}

	st.Now = time.Now
	if err := rebuildSLATimersPaged(ctx, st, eng2, sched2, 2); err != nil {
		t.Fatal(err)
	}
	sched2.Start()
	defer stopCmdSched(t, sched2)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if breached.Load() == 3 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if breached.Load() != 3 {
		t.Fatalf("breached=%d, want 3", breached.Load())
	}

	page, err := st.ListCases(ctx, store.ListFilter{State: "submitted", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Cases) != 1 {
		t.Fatalf("untimed submitted cases=%d", len(page.Cases))
	}
}

func TestRebuildMissingDefinitionFails(t *testing.T) {
	ctx := context.Background()
	st := openCmdStore(t)

	_, err := st.CreateCase(ctx, store.Case{
		ID: "orphan", Workflow: "missing_wf", WorkflowVersion: 1, State: "a",
	}, store.Event{ToState: "a", Actor: "applicant:a"})
	if err != nil {
		t.Fatal(err)
	}

	defs, err := engine.LoadDir(filepath.Join("..", "..", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	sched, err := scheduler.New(scheduler.Options{
		Handler: func(context.Context, scheduler.Timer) scheduler.Result { return scheduler.Done() },
	})
	if err != nil {
		t.Fatal(err)
	}
	eng, err := engine.New(st, defs, engine.DemoGuards(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = rebuildSLATimers(ctx, st, eng, sched)
	if err == nil || !errors.Is(err, engine.ErrUnavailableDefinition) {
		t.Fatalf("want ErrUnavailableDefinition, got %v", err)
	}
}

func TestRebuildArmFailurePropagates(t *testing.T) {
	ctx := context.Background()
	st := openCmdStore(t)
	wfPath := writeShortSLAWorkflow(t)
	def, err := engine.LoadFile(wfPath)
	if err != nil {
		t.Fatal(err)
	}

	past := time.Now().Add(-2 * time.Hour)
	st.Now = func() time.Time { return past }

	eng, err := engine.New(st, []engine.Definition{def}, engine.NewGuardRegistry(), seqIDs(), nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := eng.CreateCase(ctx, engine.CreateCaseInput{
		Workflow: "short_sla", WorkflowVersion: 1, Actor: "applicant:a",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.Transition(ctx, engine.TransitionInput{
		CaseID: c.ID, To: "under_review", Actor: "staff:tom", ExpectedVersion: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	sched, err := scheduler.New(scheduler.Options{
		Handler: func(context.Context, scheduler.Timer) scheduler.Result { return scheduler.Done() },
	})
	if err != nil {
		t.Fatal(err)
	}
	stopCmdSched(t, sched)

	err = rebuildSLATimers(ctx, st, eng, sched)
	if err == nil || !errors.Is(err, scheduler.ErrStopped) {
		t.Fatalf("want ErrStopped, got %v", err)
	}
}

func TestClassifyBreach(t *testing.T) {
	if got := classifyBreach(nil); got.Outcome != scheduler.OutcomeDone {
		t.Fatalf("%+v", got)
	}
	if got := classifyBreach(engine.ErrConflict); got.Outcome != scheduler.OutcomeDone {
		t.Fatalf("%+v", got)
	}
	if got := classifyBreach(engine.ErrInvalid); got.Outcome != scheduler.OutcomePermanent {
		t.Fatalf("%+v", got)
	}
	if got := classifyBreach(errors.New("db down")); got.Outcome != scheduler.OutcomeRetry {
		t.Fatalf("%+v", got)
	}
}

func openCmdStore(t *testing.T) *store.SQLiteStore {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "warden.db"), filepath.Join("..", "..", "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func writeShortSLAWorkflow(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "short_sla.yaml")
	body := `
name: short_sla
version: 1
initial: submitted
states:
  - id: submitted
    transitions:
      - to: under_review
        requires_role: staff
  - id: under_review
    sla_hours: 1
    on_sla_breach:
      to: escalated
    transitions:
      - to: escalated
        requires_role: system
  - id: escalated
    terminal: true
`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func seqIDs() engine.IDGenerator {
	var n atomic.Int64
	return func() string {
		return "c" + strconv.FormatInt(n.Add(1), 10)
	}
}

func stopCmdSched(t *testing.T, s *scheduler.Scheduler) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.Stop(ctx); err != nil {
		t.Fatalf("stop: %v", err)
	}
}
