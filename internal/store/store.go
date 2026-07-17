package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

var (
	ErrNotFound      = errors.New("store: not found")
	ErrAlreadyExists = errors.New("store: already exists")
	ErrConflict      = errors.New("store: conflict")
	ErrInvalid       = errors.New("store: invalid argument")
)

type EventStore interface {
	CreateCase(ctx context.Context, c Case, e Event) error
	AppendTransition(ctx context.Context, caseID string, expectedVersion int, e Event) error
	GetCase(ctx context.Context, id string) (Case, error)
	ListCases(ctx context.Context, filter ListFilter) ([]Case, error)
	History(ctx context.Context, caseID string) ([]Event, error)
}

type Case struct {
	ID        string
	Workflow  string
	State     string
	Version   int
	Data      json.RawMessage // opaque JSON; empty means {}
	UpdatedAt time.Time
}

type Event struct {
	ID        int64
	CaseID    string
	Workflow  string
	FromState string
	ToState   string
	Actor     string
	Reason    string
	CreatedAt time.Time
}

type ListFilter struct {
	Workflow string
	State    string
}
