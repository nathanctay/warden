package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

var (
	ErrNotFound      = errors.New("store: not found")
	ErrAlreadyExists = errors.New("store: already exists")
	ErrConflict      = errors.New("store: conflict")
	ErrInvalid       = errors.New("store: invalid argument")
)

// MaxPageSize is the hard upper bound for ListCases / History limits.
const MaxPageSize = 1000

type ConflictKind string

const (
	ConflictVersionMismatch   ConflictKind = "version_mismatch"
	ConflictFromStateMismatch ConflictKind = "from_state_mismatch"
)

type ConflictError struct {
	Kind            ConflictKind
	CaseID          string
	ExpectedVersion int
	ActualVersion   int
	ExpectedState   string
	ActualState     string
}

func (e *ConflictError) Error() string {
	switch e.Kind {
	case ConflictVersionMismatch:
		return fmt.Sprintf("store: case %q version mismatch: expected %d, actual %d", e.CaseID, e.ExpectedVersion, e.ActualVersion)
	case ConflictFromStateMismatch:
		return fmt.Sprintf("store: case %q from-state mismatch: expected %q, actual %q", e.CaseID, e.ExpectedState, e.ActualState)
	default:
		return fmt.Sprintf("store: case %q conflict", e.CaseID)
	}
}

func (e *ConflictError) Unwrap() error {
	return ErrConflict
}

type StoreOptions struct {
	Now func() time.Time
}

type EventStore interface {
	CreateCase(ctx context.Context, c Case, e Event) (Case, error)
	AppendTransition(ctx context.Context, caseID string, expectedVersion int, e Event) (Case, error)
	GetCase(ctx context.Context, id string) (Case, error)
	ListCases(ctx context.Context, filter ListFilter) (ListPage, error)
	History(ctx context.Context, caseID string, filter HistoryFilter) (HistoryPage, error)
}

type Case struct {
	ID              string
	Workflow        string
	WorkflowVersion int
	State           string
	Version         int
	Data            json.RawMessage // opaque JSON; empty means {}
	UpdatedAt       time.Time
}

type Event struct {
	ID              int64
	CaseID          string
	Workflow        string
	WorkflowVersion int
	FromState       string
	ToState         string
	Actor           string
	Reason          string
	Data            json.RawMessage // post-transition snapshot; on append, empty means leave case data unchanged
	CreatedAt       time.Time
}

type ListFilter struct {
	Workflow string
	State    string
	Limit    int // required; must be > 0

	// Keyset cursor for descending (updated_at, id). Empty CursorID means first page.
	CursorUpdatedAt int64
	CursorID        string
}

type ListPage struct {
	Cases               []Case
	HasMore             bool
	NextCursorUpdatedAt int64
	NextCursorID        string
}

type HistoryFilter struct {
	Limit   int   // required; must be > 0
	AfterID int64 // exclusive lower bound; 0 = from the start
}

type HistoryPage struct {
	Events      []Event
	HasMore     bool
	NextAfterID int64
}
