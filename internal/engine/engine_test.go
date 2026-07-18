package engine_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathanctay/warden/internal/engine"
	"github.com/nathanctay/warden/internal/store"
)

func TestBuildingPermitScenario(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(t, nil)

	created, err := eng.CreateCase(ctx, engine.CreateCaseInput{
		Workflow:        "building_permit",
		WorkflowVersion: 2,
		Caller:          engine.Caller{Subject: "jane", Roles: []string{"applicant"}},
		Data:            json.RawMessage(`{"applicant":"jane@example.com"}`),
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if _, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "approved", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: 1,
	}); !errors.Is(err, engine.ErrIllegalTransition) {
		t.Fatalf("skip ahead: %v", err)
	}

	if _, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}}, ExpectedVersion: 1,
	}); !errors.Is(err, engine.ErrForbidden) {
		t.Fatalf("wrong role: %v", err)
	}

	reviewing, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: 1,
	})
	if err != nil {
		t.Fatalf("start review: %v", err)
	}
	if reviewing.State != "under_review" || reviewing.Version != 2 {
		t.Fatalf("reviewing: %+v", reviewing)
	}

	if _, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "approved", Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}}, ExpectedVersion: 2,
	}); !errors.Is(err, engine.ErrForbidden) {
		t.Fatalf("applicant approve: %v", err)
	}

	if _, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: 1,
	}); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("stale expected_version: %v", err)
	}

	approved, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "approved", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: 2,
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
	eng, err := engine.New(s, []engine.Definition{def}, reg, fixedIDs("g1"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	created, err := eng.CreateCase(ctx, engine.CreateCaseInput{
		Workflow: "guarded", WorkflowVersion: 1, Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "b", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: 1,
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
		Workflow: "building_permit", WorkflowVersion: 2, Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "needs_correction", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: 2,
	}); err != nil {
		t.Fatal(err)
	}
	_, err = eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}}, ExpectedVersion: 3,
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
	_, err = engine.New(openStore(t), []engine.Definition{def}, engine.NewGuardRegistry(), nil, nil, nil)
	if !errors.Is(err, engine.ErrInvalid) {
		t.Fatalf("got %v, want ErrInvalid", err)
	}
}

func TestUnavailableDefinition(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)

	created, err := s.CreateCase(ctx, store.Case{
		ID: "orphan", Workflow: "building_permit", WorkflowVersion: 99, State: "submitted",
	}, store.Event{ToState: "submitted", Actor: "user:jane"})
	if err != nil {
		t.Fatal(err)
	}

	eng := newTestEngineWithStore(t, s, fixedIDs("unused"))
	_, err = eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: 1,
	})
	if !errors.Is(err, engine.ErrUnavailableDefinition) {
		t.Fatalf("got %v, want ErrUnavailableDefinition", err)
	}
}

func TestConcurrentTransitionConflict(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(t, fixedIDs("race-case"))

	created, err := eng.CreateCase(ctx, engine.CreateCaseInput{
		Workflow: "building_permit", WorkflowVersion: 2, Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}},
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
				CaseID: created.ID, To: "under_review", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: 1,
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
		Workflow: "building_permit", WorkflowVersion: 2, Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "approved", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: 1,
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

func TestActiveBuildingPermitVersionRejectsNewV1Case(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	eng := newTestEngineWithStore(t, st, fixedIDs("old-version"))

	active, err := eng.ActiveWorkflowVersion("building_permit")
	if err != nil {
		t.Fatal(err)
	}
	if active != 2 {
		t.Fatalf("ActiveWorkflowVersion() = %d, want 2", active)
	}

	_, err = eng.CreateCase(ctx, engine.CreateCaseInput{
		Workflow: "building_permit", WorkflowVersion: 1, Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}},
	})
	if !errors.Is(err, engine.ErrInvalid) {
		t.Fatalf("CreateCase() error = %v, want ErrInvalid", err)
	}
	if _, err := st.GetCase(ctx, "old-version"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("rejected v1 creation mutated store: %v", err)
	}
}

func TestStoreInsertedV1CaseUsesPinnedEdgesWithoutSLA(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	created, err := st.CreateCase(ctx, store.Case{
		ID: "pinned-v1", Workflow: "building_permit", WorkflowVersion: 1, State: "submitted",
	}, store.Event{ToState: "submitted", Actor: "user:jane"})
	if err != nil {
		t.Fatal(err)
	}
	eng := newTestEngineWithStore(t, st, fixedIDs("unused"))

	reviewed, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: created.Version,
	})
	if err != nil {
		t.Fatalf("v1 transition: %v", err)
	}
	spec, err := eng.ResolveSLA(reviewed)
	if err != nil {
		t.Fatal(err)
	}
	if spec != nil {
		t.Fatalf("ResolveSLA() = %+v, want nil for v1", spec)
	}

	_, err = eng.Transition(ctx, engine.TransitionInput{
		CaseID: reviewed.ID, To: "escalated", Caller: engine.Caller{Subject: "scheduler", Roles: []string{"system"}}, ExpectedVersion: reviewed.Version,
	})
	if !errors.Is(err, engine.ErrIllegalTransition) {
		t.Fatalf("v2-only edge on v1 error = %v, want ErrIllegalTransition", err)
	}
	approved, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: reviewed.ID, To: "approved", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: reviewed.Version,
	})
	if err != nil {
		t.Fatalf("v1 declared edge: %v", err)
	}
	if approved.WorkflowVersion != 1 || approved.State != "approved" {
		t.Fatalf("approved = %+v, want pinned v1 approved case", approved)
	}
}

func TestV2CaseResolvesConfiguredSLA(t *testing.T) {
	ctx := context.Background()
	eng := newTestEngine(t, fixedIDs("pinned-v2"))
	created, err := eng.CreateCase(ctx, engine.CreateCaseInput{
		Workflow: "building_permit", WorkflowVersion: 2, Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	reviewed, err := eng.Transition(ctx, engine.TransitionInput{
		CaseID: created.ID, To: "under_review", Caller: engine.Caller{Subject: "tom", Roles: []string{"staff"}}, ExpectedVersion: created.Version,
	})
	if err != nil {
		t.Fatal(err)
	}
	spec, err := eng.ResolveSLA(reviewed)
	if err != nil {
		t.Fatal(err)
	}
	if spec == nil || spec.Hours != 48 || spec.Duration != 48*time.Hour || spec.Target != "escalated" {
		t.Fatalf("ResolveSLA() = %+v, want configured v2 SLA", spec)
	}
}

func TestGeneratedOversizedCaseIDRejectedBeforeStoreMutation(t *testing.T) {
	st := &recordingCaseStore{}
	eng := newRecordingTestEngine(t, st, func() string { return strings.Repeat("c", 129) })

	_, err := eng.CreateCase(context.Background(), engine.CreateCaseInput{
		Workflow: "building_permit", WorkflowVersion: 2, Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}},
	})
	if !errors.Is(err, engine.ErrInvalid) {
		t.Fatalf("CreateCase() error = %v, want ErrInvalid", err)
	}
	if st.createCalls != 0 || st.appendCalls != 0 || st.getCalls != 0 {
		t.Fatalf("store calls after invalid generated id: %+v", st)
	}
}

func TestOversizedInvalidDataRejectedBySizeBeforeStoreMutation(t *testing.T) {
	st := &recordingCaseStore{}
	eng := newRecordingTestEngine(t, st, fixedIDs("oversized-data"))
	data := json.RawMessage(bytes.Repeat([]byte{'x'}, (64<<10)+1))

	_, err := eng.CreateCase(context.Background(), engine.CreateCaseInput{
		Workflow: "building_permit", WorkflowVersion: 2, Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}}, Data: data,
	})
	if !errors.Is(err, engine.ErrInvalid) {
		t.Fatalf("CreateCase() error = %v, want ErrInvalid", err)
	}
	if !strings.Contains(err.Error(), "data exceeds") {
		t.Fatalf("CreateCase() error = %v, want direct size rejection", err)
	}
	if st.createCalls != 0 || st.appendCalls != 0 || st.getCalls != 0 {
		t.Fatalf("store calls after oversized data: %+v", st)
	}
}

func TestPostCommitResolutionFailureUsesInjectedLogger(t *testing.T) {
	var logs bytes.Buffer
	reconciler := &recordingReconciler{}
	eng := newPostCommitFailureEngine(t, reconciler, log.New(&logs, "", 0))

	created, err := eng.CreateCase(context.Background(), engine.CreateCaseInput{
		Workflow: "building_permit", WorkflowVersion: 2, Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}},
	})
	if err != nil {
		t.Fatalf("CreateCase() error = %v, want committed success", err)
	}
	if created.State != "missing-state" {
		t.Fatalf("CreateCase() state = %q, want corrupted committed state", created.State)
	}
	if reconciler.calls != 0 {
		t.Fatalf("reconciler calls = %d, want 0 after resolution failure", reconciler.calls)
	}
	got := logs.String()
	if !strings.Contains(got, "engine: post-commit ResolveSLA case=post-commit") ||
		!strings.Contains(got, "unknown state") {
		t.Fatalf("injected log = %q, want case and sanitized operational context", got)
	}
}

func TestNilLoggerDoesNotUsePackageGlobalLogger(t *testing.T) {
	var globalLogs bytes.Buffer
	previousOutput := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&globalLogs)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousOutput)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	eng := newPostCommitFailureEngine(t, &recordingReconciler{}, nil)
	if _, err := eng.CreateCase(context.Background(), engine.CreateCaseInput{
		Workflow: "building_permit", WorkflowVersion: 2, Caller: engine.Caller{Subject: "jane", Roles: []string{"applicant"}},
	}); err != nil {
		t.Fatal(err)
	}
	if got := globalLogs.String(); got != "" {
		t.Fatalf("package-global logger output = %q, want none", got)
	}
}

type recordingReconciler struct {
	calls int
}

func (r *recordingReconciler) ReconcileCommitted(store.Case, *engine.SLASpec) {
	r.calls++
}

type postCommitFailureStore struct{}

func (*postCommitFailureStore) CreateCase(_ context.Context, c store.Case, _ store.Event) (store.Case, error) {
	c.State = "missing-state"
	return c, nil
}

func (*postCommitFailureStore) AppendTransition(_ context.Context, _ string, _ int, _ store.Event) (store.Case, error) {
	return store.Case{}, errors.New("unexpected append")
}

func (*postCommitFailureStore) GetCase(_ context.Context, _ string) (store.Case, error) {
	return store.Case{}, errors.New("unexpected get")
}

func newPostCommitFailureEngine(t *testing.T, reconciler engine.CommitReconciler, logger *log.Logger) *engine.Engine {
	t.Helper()
	defs, err := engine.LoadDir(filepath.Join("..", "..", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	eng, err := engine.New(&postCommitFailureStore{}, defs, engine.DemoGuards(), fixedIDs("post-commit"), reconciler, logger)
	if err != nil {
		t.Fatal(err)
	}
	return eng
}

type recordingCaseStore struct {
	current     store.Case
	createCalls int
	appendCalls int
	getCalls    int
}

func (s *recordingCaseStore) CreateCase(_ context.Context, c store.Case, _ store.Event) (store.Case, error) {
	s.createCalls++
	return c, nil
}

func (s *recordingCaseStore) AppendTransition(_ context.Context, _ string, _ int, _ store.Event) (store.Case, error) {
	s.appendCalls++
	return s.current, nil
}

func (s *recordingCaseStore) GetCase(_ context.Context, _ string) (store.Case, error) {
	s.getCalls++
	return s.current, nil
}

func newRecordingTestEngine(t *testing.T, st *recordingCaseStore, ids engine.IDGenerator) *engine.Engine {
	t.Helper()
	defs, err := engine.LoadDir(filepath.Join("..", "..", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	eng, err := engine.New(st, defs, engine.DemoGuards(), ids, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return eng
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
	eng, err := engine.New(s, defs, engine.DemoGuards(), ids, nil, nil)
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
