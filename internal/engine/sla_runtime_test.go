package engine_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathanctay/warden/internal/engine"
	"github.com/nathanctay/warden/internal/scheduler"
	"github.com/nathanctay/warden/internal/store"
)

type testReconciler struct {
	sched *scheduler.Scheduler
}

func (r *testReconciler) ReconcileCommitted(c store.Case, spec *engine.SLASpec) {
	if spec == nil {
		r.sched.Cancel(c.ID)
		return
	}
	_ = r.sched.Arm(scheduler.Timer{
		CaseID: c.ID, State: c.State, CaseVersion: c.Version,
		EnteredAt: c.UpdatedAt, Deadline: c.UpdatedAt.Add(spec.Duration), Target: spec.Target,
	})
}

func TestSLABreachScenario(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)

	var eng *engine.Engine
	sched, err := scheduler.New(scheduler.Options{
		Handler: func(ctx context.Context, tim scheduler.Timer) scheduler.Result {
			err := eng.ApplySLABreach(ctx, tim.CaseID, tim.State, tim.CaseVersion, tim.Target)
			if err == nil {
				return scheduler.Done()
			}
			return scheduler.Retry(err)
		},
		MinBackoff: 5 * time.Millisecond,
		MaxBackoff: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	defs, err := engine.LoadDir(filepath.Join("..", "..", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	eng, err = engine.New(st, defs, engine.DemoGuards(), fixedIDs("sla1"), &testReconciler{sched: sched}, nil)
	if err != nil {
		t.Fatal(err)
	}

	created, err := eng.CreateCase(ctx, engine.CreateCaseInput{
		Workflow: "building_permit", WorkflowVersion: 2, Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	reviewed, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	_ = sched.Arm(scheduler.Timer{
		CaseID: reviewed.ID, State: reviewed.State, CaseVersion: reviewed.Version,
		EnteredAt: reviewed.UpdatedAt, Deadline: time.Now().Add(-time.Second), Target: "escalated",
	})
	sched.Start()
	defer stopEngineSched(t, sched)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		got, err := st.GetCase(ctx, reviewed.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State == "escalated" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	got, _ := st.GetCase(ctx, reviewed.ID)
	t.Fatalf("want escalated, got %s", got.State)
}

func TestStaleVersionFenceOnReentry(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)

	var eng *engine.Engine
	sched, err := scheduler.New(scheduler.Options{
		Handler: func(ctx context.Context, tim scheduler.Timer) scheduler.Result {
			err := eng.ApplySLABreach(ctx, tim.CaseID, tim.State, tim.CaseVersion, tim.Target)
			if err == nil {
				return scheduler.Done()
			}
			if errors.Is(err, engine.ErrInvalid) {
				return scheduler.Permanent(err)
			}
			return scheduler.Done()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defs, err := engine.LoadDir(filepath.Join("..", "..", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	eng, err = engine.New(st, defs, engine.DemoGuards(), fixedIDs("sla2"), &testReconciler{sched: sched}, nil)
	if err != nil {
		t.Fatal(err)
	}

	created, err := eng.CreateCase(ctx, engine.CreateCaseInput{
		Workflow: "building_permit", WorkflowVersion: 2, Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	v1, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	staleVersion := v1.Version

	v2, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "needs_correction", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	current, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}}, ExpectedVersion: v2.Version,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Call ApplySLABreach directly with the stale residency version — must not escalate.
	if err := eng.ApplySLABreach(ctx, created.ID, "under_review", staleVersion, "escalated"); err != nil {
		t.Fatalf("stale apply: %v", err)
	}
	got, err := st.GetCase(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "under_review" || got.Version != current.Version {
		t.Fatalf("got %+v", got)
	}
}

func TestBreachTargetMustMatchPinnedSLA(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	eng := newTestEngineWithStore(t, st, fixedIDs("sla3"))

	created, err := eng.CreateCase(ctx, engine.CreateCaseInput{
		Workflow: "building_permit", WorkflowVersion: 2, Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	reviewed, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	err = eng.ApplySLABreach(ctx, reviewed.ID, reviewed.State, reviewed.Version, "approved")
	if !errors.Is(err, engine.ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
	got, err := st.GetCase(ctx, reviewed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "under_review" {
		t.Fatalf("state=%s", got.State)
	}
}

func TestApplySLABreachRejectsOversizedIdentifiersBeforeCaseLoad(t *testing.T) {
	tests := []struct {
		name   string
		caseID string
		state  string
		target string
	}{
		{name: "case id", caseID: strings.Repeat("c", 129), state: "under_review", target: "escalated"},
		{name: "state", caseID: "sla-bounds", state: strings.Repeat("s", 129), target: "escalated"},
		{name: "target", caseID: "sla-bounds", state: "under_review", target: strings.Repeat("t", 129)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := &recordingCaseStore{current: store.Case{
				ID: "sla-bounds", Workflow: "building_permit", WorkflowVersion: 2,
				State: "under_review", Version: 2,
			}}
			eng := newRecordingTestEngine(t, st, fixedIDs("unused"))

			err := eng.ApplySLABreach(context.Background(), tt.caseID, tt.state, 2, tt.target)
			if !errors.Is(err, engine.ErrInvalid) {
				t.Fatalf("ApplySLABreach() error = %v, want ErrInvalid", err)
			}
			if st.getCalls != 0 || st.createCalls != 0 || st.appendCalls != 0 {
				t.Fatalf("store calls after invalid SLA identifiers: %+v", st)
			}
		})
	}
}

func TestSchedulerGenerationKeepsCurrentTimer(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)

	var eng *engine.Engine
	var firedOld atomic.Bool
	block := make(chan struct{})
	release := make(chan struct{})

	sched, err := scheduler.New(scheduler.Options{
		QueueSize: 1,
		Workers:   1,
		Handler: func(ctx context.Context, tim scheduler.Timer) scheduler.Result {
			if tim.CaseVersion == 2 {
				close(block)
				<-release
				firedOld.Store(true)
				_ = eng.ApplySLABreach(ctx, tim.CaseID, tim.State, tim.CaseVersion, tim.Target)
				return scheduler.Done()
			}
			err := eng.ApplySLABreach(ctx, tim.CaseID, tim.State, tim.CaseVersion, tim.Target)
			if err != nil {
				return scheduler.Retry(err)
			}
			return scheduler.Done()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defs, err := engine.LoadDir(filepath.Join("..", "..", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	eng, err = engine.New(st, defs, engine.DemoGuards(), fixedIDs("sla4"), &testReconciler{sched: sched}, nil)
	if err != nil {
		t.Fatal(err)
	}

	created, err := eng.CreateCase(ctx, engine.CreateCaseInput{
		Workflow: "building_permit", WorkflowVersion: 2, Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	v1, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Overdue arm for current residency, start, then leave/re-enter so reconcile replaces generation.
	_ = sched.Arm(scheduler.Timer{
		CaseID: v1.ID, State: v1.State, CaseVersion: v1.Version,
		EnteredAt: v1.UpdatedAt, Deadline: time.Now().Add(-time.Second), Target: "escalated",
	})
	sched.Start()
	defer stopEngineSched(t, sched)

	select {
	case <-block:
	case <-time.After(2 * time.Second):
		t.Fatal("old handler did not start")
	}

	_, err = eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "needs_correction", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: v1.Version,
	})
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	time.Sleep(100 * time.Millisecond)

	got, err := st.GetCase(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State == "escalated" {
		t.Fatal("old generation breached after leave")
	}
	if !firedOld.Load() {
		t.Fatal("expected old handler to have run")
	}
}

func stopEngineSched(t *testing.T, s *scheduler.Scheduler) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.Stop(ctx); err != nil {
		t.Fatalf("stop: %v", err)
	}
}
