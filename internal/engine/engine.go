package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"

	"github.com/google/uuid"
	"github.com/nathanctay/warden/internal/actor"
	"github.com/nathanctay/warden/internal/store"
)

type caseStore interface {
	CreateCase(ctx context.Context, c store.Case, e store.Event) (store.Case, error)
	AppendTransition(ctx context.Context, caseID string, expectedVersion int, e store.Event) (store.Case, error)
	GetCase(ctx context.Context, id string) (store.Case, error)
}

// CommitReconciler is notified after a successful create/transition commit.
// spec is nil when the case has no SLA in its current state (cancel timer).
// Implementations must not fail the engine call; adapters own logging.
type CommitReconciler interface {
	ReconcileCommitted(c store.Case, spec *SLASpec)
}

type IDGenerator func() string

func UUIDGenerator() string {
	return uuid.NewString()
}

type Engine struct {
	store        caseStore
	ids          IDGenerator
	defs         map[string]*workflow
	createActive map[string]int // workflow name → highest loaded version (only version allowed for CreateCase)
	reconciler   CommitReconciler
	logger       *log.Logger
}

type workflow struct {
	name               string
	version            int
	initial            string
	createRequiresRole string
	states             map[string]*state
}

type state struct {
	id          string
	terminal    bool
	sla         *SLASpec
	transitions map[string]*transition
}

type transition struct {
	to           string
	requiresRole string
	guard        GuardFunc
}

type CreateCaseInput struct {
	Workflow        string
	WorkflowVersion int
	Caller          Caller
	Data            json.RawMessage
}

// TransitionInput.Data is a full replacement of case JSON when non-empty.
// It is only allowed on transitions that have no guard (unguarded updates /
// resubmits). Guards always evaluate persisted Current data, never ProposedData.
// ExpectedVersion is required and must match the case's current version.
type TransitionInput struct {
	CaseID          string
	To              string
	Caller          Caller
	Reason          string
	Data            json.RawMessage
	ExpectedVersion int
	// system is set only by ApplySLABreach. It authorizes the in-process
	// scheduler without exposing RoleSystem through Caller.
	system bool
}

func New(s caseStore, defs []Definition, guards *GuardRegistry, ids IDGenerator, rec CommitReconciler, logger *log.Logger) (*Engine, error) {
	if s == nil {
		return nil, fmt.Errorf("engine: store is required: %w", ErrInvalid)
	}
	if guards == nil {
		return nil, fmt.Errorf("engine: guard registry is required: %w", ErrInvalid)
	}
	if ids == nil {
		ids = UUIDGenerator
	}
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	if len(defs) == 0 {
		return nil, fmt.Errorf("engine: at least one workflow definition is required: %w", ErrInvalid)
	}

	guardFns := guards.clone()
	compiled := make(map[string]*workflow, len(defs))
	createActive := make(map[string]int)
	for i := range defs {
		def := defs[i]
		if err := validateDefinition(&def); err != nil {
			return nil, err
		}
		key := defKey(def.Name, def.Version)
		if _, dup := compiled[key]; dup {
			return nil, fmt.Errorf("engine: duplicate workflow %s: %w", key, ErrInvalid)
		}
		wf, err := compileWorkflow(def, guardFns)
		if err != nil {
			return nil, err
		}
		compiled[key] = wf
		if def.Version > createActive[def.Name] {
			createActive[def.Name] = def.Version
		}
	}

	return &Engine{
		store: s, ids: ids, defs: compiled, createActive: createActive,
		reconciler: rec, logger: logger,
	}, nil
}

func compileWorkflow(def Definition, guards map[string]GuardFunc) (*workflow, error) {
	wf := &workflow{
		name:               def.Name,
		version:            def.Version,
		initial:            def.Initial,
		createRequiresRole: def.CreateRequiresRole,
		states:             make(map[string]*state, len(def.States)),
	}
	for _, sdef := range def.States {
		st := &state{
			id:          sdef.ID,
			terminal:    sdef.Terminal,
			transitions: make(map[string]*transition, len(sdef.Transitions)),
		}
		if sdef.HasSLA {
			st.sla = &SLASpec{
				Hours:    sdef.SLAHours,
				Target:   sdef.SLABreachTo,
				Duration: slaDuration(sdef.SLAHours),
			}
		}
		for _, tdef := range sdef.Transitions {
			tr := &transition{
				to:           tdef.To,
				requiresRole: tdef.RequiresRole,
			}
			if tdef.Guard != "" {
				fn, ok := guards[tdef.Guard]
				if !ok {
					return nil, fmt.Errorf("engine: workflow %s: unknown guard %q: %w", defKey(def.Name, def.Version), tdef.Guard, ErrInvalid)
				}
				tr.guard = fn
			}
			st.transitions[tdef.To] = tr
		}
		wf.states[sdef.ID] = st
	}
	return wf, nil
}

const (
	maxActorLen     = actor.MaxActorLen
	maxRoleLen      = actor.MaxRoleLen
	maxReasonLen    = 1024
	maxDataBytes    = 64 << 10 // 64 KiB
	maxWorkflowLen  = 128
	maxCaseIDLen    = 128
	maxStateNameLen = 128
)

func (e *Engine) CreateCase(ctx context.Context, in CreateCaseInput) (store.Case, error) {
	if err := validateWorkflowName(in.Workflow); err != nil {
		return store.Case{}, err
	}
	if err := validateDataSize(in.Data); err != nil {
		return store.Case{}, err
	}
	if err := validateOptionalJSON(in.Data); err != nil {
		return store.Case{}, err
	}

	wf, err := e.lookup(in.Workflow, in.WorkflowVersion)
	if err != nil {
		return store.Case{}, err
	}
	if active := e.createActive[wf.name]; in.WorkflowVersion != active {
		return store.Case{}, fmt.Errorf("engine: create %s: only active version %d may be used for new cases: %w", defKey(wf.name, wf.version), active, ErrInvalid)
	}
	_, auditActor, err := authorize(in.Caller, requiredRoles(wf.createRequiresRole))
	if err != nil {
		if errors.Is(err, ErrForbidden) {
			return store.Case{}, fmt.Errorf("engine: create %s: %w", defKey(wf.name, wf.version), ErrForbidden)
		}
		return store.Case{}, err
	}
	if err := validateActorSize(auditActor); err != nil {
		return store.Case{}, err
	}

	id := e.ids()
	if err := validateCaseID(id); err != nil {
		return store.Case{}, fmt.Errorf("engine: id generator returned invalid id: %w", ErrInvalid)
	}

	c := store.Case{
		ID:              id,
		Workflow:        wf.name,
		WorkflowVersion: wf.version,
		State:           wf.initial,
		Data:            in.Data,
	}
	ev := store.Event{
		ToState: wf.initial,
		Actor:   auditActor,
	}

	created, err := e.store.CreateCase(ctx, c, ev)
	if err != nil {
		return store.Case{}, mapStoreErr(err, "create case")
	}
	e.reconcile(created)
	return created, nil
}

func (e *Engine) Transition(ctx context.Context, in TransitionInput) (store.Case, error) {
	if err := validateCaseID(in.CaseID); err != nil {
		return store.Case{}, err
	}
	if err := validateStateName(in.To); err != nil {
		return store.Case{}, fmt.Errorf("engine: transition to: %w", err)
	}
	if in.ExpectedVersion < 1 {
		return store.Case{}, fmt.Errorf("engine: transition: %w", ErrInvalid)
	}
	if err := validateReasonSize(in.Reason); err != nil {
		return store.Case{}, err
	}
	if err := validateDataSize(in.Data); err != nil {
		return store.Case{}, err
	}
	if err := validateOptionalJSON(in.Data); err != nil {
		return store.Case{}, err
	}

	current, err := e.store.GetCase(ctx, in.CaseID)
	if err != nil {
		return store.Case{}, mapStoreErr(err, "get case")
	}
	if current.Version != in.ExpectedVersion {
		return store.Case{}, fmt.Errorf("engine: case %q: expected version %d, have %d: %w", in.CaseID, in.ExpectedVersion, current.Version, ErrConflict)
	}

	wf, err := e.lookup(current.Workflow, current.WorkflowVersion)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return store.Case{}, fmt.Errorf("engine: case %q references %s: %w", in.CaseID, defKey(current.Workflow, current.WorkflowVersion), ErrUnavailableDefinition)
		}
		return store.Case{}, err
	}

	st, ok := wf.states[current.State]
	if !ok {
		return store.Case{}, fmt.Errorf("engine: case %q in unknown state %q: %w", in.CaseID, current.State, ErrUnavailableDefinition)
	}
	if st.terminal {
		return store.Case{}, fmt.Errorf("engine: case %q state %q is terminal: %w", in.CaseID, current.State, ErrIllegalTransition)
	}

	tr, ok := st.transitions[in.To]
	if !ok {
		return store.Case{}, fmt.Errorf("engine: case %q: no transition %q → %q: %w", in.CaseID, current.State, in.To, ErrIllegalTransition)
	}
	authRole, auditActor, err := authorizeTransition(in, tr.requiresRole)
	if err != nil {
		if errors.Is(err, ErrForbidden) {
			return store.Case{}, fmt.Errorf("engine: case %q: %w", in.CaseID, ErrForbidden)
		}
		return store.Case{}, err
	}
	if err := validateActorSize(auditActor); err != nil {
		return store.Case{}, err
	}

	// Data is a full replace. Guarded transitions may not carry data — guards
	// must decide from persisted facts only.
	if len(in.Data) > 0 && tr.guard != nil {
		return store.Case{}, fmt.Errorf("engine: case %q: data updates are not allowed on guarded transitions: %w", in.CaseID, ErrInvalid)
	}

	if tr.guard != nil {
		if in.system {
			return store.Case{}, fmt.Errorf("engine: case %q: system transitions must not have guards: %w", in.CaseID, ErrInvalid)
		}
		roles, err := canonicalizeCallerRoles(in.Caller.Roles)
		if err != nil {
			return store.Case{}, err
		}
		subject, err := actor.CanonicalSubject(in.Caller.Subject)
		if err != nil {
			return store.Case{}, fmt.Errorf("engine: caller subject: %w", ErrInvalid)
		}
		currentForGuard := current
		currentForGuard.Data = cloneJSON(current.Data)
		ok, gerr := tr.guard(ctx, GuardContext{
			Current:        currentForGuard,
			ProposedData:   cloneJSON(in.Data),
			Subject:        subject,
			Roles:          roles,
			AuthorizedRole: authRole,
			To:             in.To,
			Reason:         in.Reason,
		})
		if gerr != nil {
			return store.Case{}, newOperationalError(
				fmt.Sprintf("engine: case %q: guard failed", in.CaseID),
				gerr,
			)
		}
		if !ok {
			return store.Case{}, fmt.Errorf("engine: case %q: guard denied %q → %q: %w", in.CaseID, current.State, in.To, ErrDenied)
		}
	}

	updated, err := e.store.AppendTransition(ctx, in.CaseID, current.Version, store.Event{
		FromState: current.State,
		ToState:   in.To,
		Actor:     auditActor,
		Reason:    in.Reason,
		Data:      in.Data,
	})
	if err != nil {
		return store.Case{}, mapStoreErr(err, "append transition")
	}
	e.reconcile(updated)
	return updated, nil
}

func (e *Engine) reconcile(c store.Case) {
	if e.reconciler == nil {
		return
	}
	spec, err := e.ResolveSLA(c)
	if err != nil {
		// Post-commit: never fail the write. Log and skip timer update.
		e.logger.Printf("engine: post-commit ResolveSLA case=%s: %v", c.ID, err)
		return
	}
	e.reconciler.ReconcileCommitted(c, spec)
}

// ResolveSLA returns the SLA for the case's pinned workflow version and state.
// ok is represented by a non-nil *SLASpec. Missing pinned definition is an error
// (startup rebuild must fail; post-commit reconcile skips on error).
func (e *Engine) ResolveSLA(c store.Case) (*SLASpec, error) {
	wf, err := e.lookup(c.Workflow, c.WorkflowVersion)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("engine: case %q references %s: %w", c.ID, defKey(c.Workflow, c.WorkflowVersion), ErrUnavailableDefinition)
		}
		return nil, err
	}
	st, ok := wf.states[c.State]
	if !ok {
		return nil, fmt.Errorf("engine: case %q in unknown state %q: %w", c.ID, c.State, ErrUnavailableDefinition)
	}
	if st.sla == nil {
		return nil, nil
	}
	cp := *st.sla
	return &cp, nil
}

// ActiveWorkflowVersion returns the highest loaded version for name, used for new cases.
func (e *Engine) ActiveWorkflowVersion(name string) (int, error) {
	if err := validateWorkflowName(name); err != nil {
		return 0, err
	}
	name = strings.TrimSpace(name)
	v, ok := e.createActive[name]
	if !ok {
		return 0, fmt.Errorf("engine: workflow not found: %w", ErrNotFound)
	}
	return v, nil
}

func (e *Engine) lookup(name string, version int) (*workflow, error) {
	if err := validateWorkflowName(name); err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if version < 1 {
		return nil, fmt.Errorf("engine: workflow identity: %w", ErrInvalid)
	}
	wf, ok := e.defs[defKey(name, version)]
	if !ok {
		return nil, fmt.Errorf("engine: workflow not found: %w", ErrNotFound)
	}
	return wf, nil
}

func validateOptionalJSON(data json.RawMessage) error {
	if len(data) == 0 {
		return nil
	}
	if !json.Valid(data) {
		return fmt.Errorf("engine: data: %w", ErrInvalid)
	}
	return nil
}

func validateDataSize(data json.RawMessage) error {
	if len(data) > maxDataBytes {
		return fmt.Errorf("engine: data exceeds %d bytes: %w", maxDataBytes, ErrInvalid)
	}
	return nil
}

func validateActorSize(auditActor string) error {
	if len(auditActor) > maxActorLen {
		return fmt.Errorf("engine: actor exceeds %d bytes: %w", maxActorLen, ErrInvalid)
	}
	return nil
}

func validateReasonSize(reason string) error {
	if len(reason) > maxReasonLen {
		return fmt.Errorf("engine: reason exceeds %d bytes: %w", maxReasonLen, ErrInvalid)
	}
	return nil
}

func validateWorkflowName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > maxWorkflowLen {
		return fmt.Errorf("engine: workflow name: %w", ErrInvalid)
	}
	return nil
}

func validateCaseID(id string) error {
	if id == "" || len(id) > maxCaseIDLen {
		return fmt.Errorf("engine: case id: %w", ErrInvalid)
	}
	return nil
}

func validateStateName(name string) error {
	if name == "" || len(name) > maxStateNameLen {
		return fmt.Errorf("engine: state name: %w", ErrInvalid)
	}
	return nil
}

func mapStoreErr(err error, op string) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return fmt.Errorf("engine: %s: %w", op, ErrNotFound)
	case errors.Is(err, store.ErrAlreadyExists):
		return fmt.Errorf("engine: %s: %w", op, ErrAlreadyExists)
	case errors.Is(err, store.ErrConflict):
		return fmt.Errorf("engine: %s: %w", op, ErrConflict)
	case errors.Is(err, store.ErrInvalid):
		return fmt.Errorf("engine: %s: %w", op, ErrInvalid)
	default:
		return fmt.Errorf("engine: %s: %w", op, err)
	}
}
