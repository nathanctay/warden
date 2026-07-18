package store_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathanctay/warden/internal/store"
)

func TestSQLiteStore(t *testing.T) {
	ctx := context.Background()
	migrationsDir := filepath.Join("..", "..", "migrations")
	dbPath := filepath.Join(t.TempDir(), "warden.db")

	var clock time.Time
	s, err := store.OpenWithOptions(dbPath, migrationsDir, store.StoreOptions{
		Now: func() time.Time { return clock },
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	clock = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	c := store.Case{
		ID:              "case-1",
		Workflow:        "building_permit",
		WorkflowVersion: 1,
		State:           "submitted",
		Data:            json.RawMessage(`{"applicant":"jane@example.com"}`),
	}
	birth := store.Event{
		ToState: c.State,
		Actor:   "applicant:jane",
	}

	created, err := s.CreateCase(ctx, c, birth)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.Version != 1 || created.WorkflowVersion != 1 || !created.UpdatedAt.Equal(clock) {
		t.Fatalf("create return: %+v", created)
	}
	if !bytes.Equal(created.Data, c.Data) {
		t.Fatalf("create data=%s, want %s", created.Data, c.Data)
	}

	if _, err := s.CreateCase(ctx, c, birth); !errors.Is(err, store.ErrAlreadyExists) {
		t.Fatalf("create duplicate: got %v, want ErrAlreadyExists", err)
	}

	badBirth := birth
	badBirth.ToState = "under_review"
	if _, err := s.CreateCase(ctx, store.Case{
		ID: "case-bad", Workflow: "building_permit", WorkflowVersion: 1, State: "submitted",
	}, badBirth); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("mismatched birth state: got %v, want ErrInvalid", err)
	}

	if _, err := s.CreateCase(ctx, store.Case{
		ID: "case-no-actor", Workflow: "building_permit", WorkflowVersion: 1, State: "submitted",
	}, store.Event{ToState: "submitted", Actor: "  "}); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("blank actor: got %v, want ErrInvalid", err)
	}

	if _, err := s.CreateCase(ctx, store.Case{
		ID: "case-no-ver", Workflow: "building_permit", WorkflowVersion: 0, State: "submitted",
	}, store.Event{ToState: "submitted", Actor: "actor"}); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("missing workflow version: got %v, want ErrInvalid", err)
	}

	got, err := s.GetCase(ctx, c.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.State != "submitted" || got.Version != 1 || got.WorkflowVersion != 1 {
		t.Fatalf("get: %+v", got)
	}

	clock = clock.Add(time.Second)
	transition := store.Event{
		FromState: "submitted",
		ToState:   "under_review",
		Actor:     "staff:tom",
		Reason:    "start review",
		Workflow:  "wrong_workflow",
	}
	updated, err := s.AppendTransition(ctx, c.ID, 1, transition)
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if updated.State != "under_review" || updated.Version != 2 || updated.WorkflowVersion != 1 {
		t.Fatalf("append return: %+v", updated)
	}
	if !bytes.Equal(updated.Data, c.Data) {
		t.Fatalf("append kept data=%s, want %s", updated.Data, c.Data)
	}
	if !updated.UpdatedAt.Equal(clock) {
		t.Fatalf("append updated_at=%v, want %v", updated.UpdatedAt, clock)
	}

	if _, err := s.AppendTransition(ctx, c.ID, 1, transition); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale version: got %v, want ErrConflict", err)
	}

	clock = clock.Add(time.Second)
	newData := json.RawMessage(`{"applicant":"jane@example.com","missing_docs":false}`)
	withData, err := s.AppendTransition(ctx, c.ID, 2, store.Event{
		FromState: "under_review",
		ToState:   "needs_correction",
		Actor:     "staff:tom",
		Data:      newData,
	})
	if err != nil {
		t.Fatalf("append with data: %v", err)
	}
	if !bytes.Equal(withData.Data, newData) {
		t.Fatalf("case data=%s, want %s", withData.Data, newData)
	}

	history, err := s.History(ctx, c.ID, store.HistoryFilter{Limit: 50})
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(history.Events) != 3 {
		t.Fatalf("history len=%d, want 3", len(history.Events))
	}
	if history.Events[0].ToState != "submitted" || history.Events[1].ToState != "under_review" || history.Events[2].ToState != "needs_correction" {
		t.Fatalf("history states: %+v", history.Events)
	}
	if history.Events[0].WorkflowVersion != 1 || history.Events[1].Workflow != "building_permit" {
		t.Fatalf("history workflow fields: %+v", history.Events)
	}
	if !bytes.Equal(history.Events[0].Data, c.Data) || !bytes.Equal(history.Events[1].Data, c.Data) || !bytes.Equal(history.Events[2].Data, newData) {
		t.Fatalf("history data snapshots: %s / %s / %s", history.Events[0].Data, history.Events[1].Data, history.Events[2].Data)
	}

	listed, err := s.ListCases(ctx, store.ListFilter{State: "needs_correction", Limit: 50})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(listed.Cases) != 1 || listed.Cases[0].ID != c.ID {
		t.Fatalf("list: %+v", listed)
	}

	if _, err := s.GetCase(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing get: got %v, want ErrNotFound", err)
	}
}

func TestListCasesOrdersByUpdatedAt(t *testing.T) {
	ctx := context.Background()
	var clock time.Time
	s, err := store.OpenWithOptions(
		filepath.Join(t.TempDir(), "warden.db"),
		filepath.Join("..", "..", "migrations"),
		store.StoreOptions{Now: func() time.Time { return clock }},
	)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	times := []time.Time{
		time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC),
		time.Date(2026, 1, 1, 12, 0, 0, 1_000_000, time.UTC),
		time.Date(2026, 1, 1, 12, 0, 0, 500_000_000, time.UTC),
		time.Date(2026, 1, 1, 12, 0, 0, 550_000_000, time.UTC),
	}
	ids := []string{"a", "b", "c", "d"}
	for i, id := range ids {
		clock = times[i]
		if _, err := s.CreateCase(ctx, store.Case{
			ID: id, Workflow: "building_permit", WorkflowVersion: 1, State: "submitted",
		}, store.Event{ToState: "submitted", Actor: "applicant:jane"}); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}

	listed, err := s.ListCases(ctx, store.ListFilter{Limit: 50})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	want := []string{"d", "c", "b", "a"}
	if len(listed.Cases) != len(want) {
		t.Fatalf("list len=%d, want %d", len(listed.Cases), len(want))
	}
	for i := range want {
		if listed.Cases[i].ID != want[i] {
			t.Fatalf("list order[%d]=%q, want %q (full=%v)", i, listed.Cases[i].ID, want[i], idsOf(listed.Cases))
		}
	}

	page1, err := s.ListCases(ctx, store.ListFilter{Limit: 2})
	if err != nil {
		t.Fatalf("page1: %v", err)
	}
	if !page1.HasMore || len(page1.Cases) != 2 {
		t.Fatalf("page1: %+v", page1)
	}
	page2, err := s.ListCases(ctx, store.ListFilter{
		Limit: 2, CursorUpdatedAt: page1.NextCursorUpdatedAt, CursorID: page1.NextCursorID,
	})
	if err != nil {
		t.Fatalf("page2: %v", err)
	}
	if len(page2.Cases) != 2 || page2.Cases[0].ID != "b" || page2.Cases[1].ID != "a" {
		t.Fatalf("page2: %+v", page2.Cases)
	}

	if _, err := s.ListCases(ctx, store.ListFilter{Limit: store.MaxPageSize + 1}); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("oversize list limit: %v", err)
	}
	if _, err := s.History(ctx, "a", store.HistoryFilter{Limit: store.MaxPageSize + 1}); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("oversize history limit: %v", err)
	}
}

func TestAppendTransitionConflictDetails(t *testing.T) {
	tests := []struct {
		name            string
		expectedVersion int
		fromState       string
		wantKind        store.ConflictKind
	}{
		{
			name:            "version mismatch",
			expectedVersion: 2,
			fromState:       "submitted",
			wantKind:        store.ConflictVersionMismatch,
		},
		{
			name:            "from-state mismatch",
			expectedVersion: 1,
			fromState:       "draft",
			wantKind:        store.ConflictFromStateMismatch,
		},
		{
			name:            "version mismatch takes precedence when both mismatch",
			expectedVersion: 2,
			fromState:       "draft",
			wantKind:        store.ConflictVersionMismatch,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			s, err := store.Open(":memory:", filepath.Join("..", "..", "migrations"))
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			t.Cleanup(func() { s.Close() })

			if _, err := s.CreateCase(ctx, store.Case{
				ID: "conflict-case", Workflow: "w", WorkflowVersion: 1, State: "submitted",
			}, store.Event{ToState: "submitted", Actor: "actor:a"}); err != nil {
				t.Fatalf("create: %v", err)
			}

			_, err = s.AppendTransition(ctx, "conflict-case", tt.expectedVersion, store.Event{
				FromState: tt.fromState,
				ToState:   "reviewing",
				Actor:     "actor:a",
			})
			if !errors.Is(err, store.ErrConflict) {
				t.Fatalf("errors.Is(%v, ErrConflict) = false", err)
			}

			var conflict *store.ConflictError
			if !errors.As(err, &conflict) {
				t.Fatalf("errors.As(%T, *ConflictError) = false: %v", err, err)
			}
			if conflict.Kind != tt.wantKind ||
				conflict.CaseID != "conflict-case" ||
				conflict.ExpectedVersion != tt.expectedVersion ||
				conflict.ActualVersion != 1 ||
				conflict.ExpectedState != tt.fromState ||
				conflict.ActualState != "submitted" {
				t.Fatalf("conflict details = %+v", conflict)
			}
		})
	}
}

func TestAppendTransitionPostCheckFailureIsInvariantError(t *testing.T) {
	ctx := context.Background()
	migrationsDir := copyMigrations(t)
	trigger := `
CREATE TRIGGER ignore_invariant_case_update
BEFORE UPDATE ON cases
WHEN OLD.id = 'invariant-case'
BEGIN
    SELECT RAISE(IGNORE);
END;
`
	if err := os.WriteFile(filepath.Join(migrationsDir, "999_ignore_update.sql"), []byte(trigger), 0o600); err != nil {
		t.Fatalf("write trigger migration: %v", err)
	}

	s, err := store.Open(filepath.Join(t.TempDir(), "warden.db"), migrationsDir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	if _, err := s.CreateCase(ctx, store.Case{
		ID: "invariant-case", Workflow: "w", WorkflowVersion: 1, State: "submitted",
	}, store.Event{ToState: "submitted", Actor: "actor:a"}); err != nil {
		t.Fatalf("create: %v", err)
	}

	_, err = s.AppendTransition(ctx, "invariant-case", 1, store.Event{
		FromState: "submitted",
		ToState:   "reviewing",
		Actor:     "actor:a",
	})
	if err == nil {
		t.Fatal("append succeeded, want invariant error")
	}
	if errors.Is(err, store.ErrConflict) {
		t.Fatalf("invariant error fabricated a conflict: %v", err)
	}
	if !strings.Contains(err.Error(), "invariant") {
		t.Fatalf("error = %v, want invariant context", err)
	}

	history, err := s.History(ctx, "invariant-case", store.HistoryFilter{Limit: 10})
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(history.Events) != 1 {
		t.Fatalf("history len = %d, want rolled-back birth event only", len(history.Events))
	}
}

func TestOpenWithOptionsCopiesClockForConcurrentUse(t *testing.T) {
	ctx := context.Background()
	fixed := time.Date(1969, 12, 31, 23, 59, 59, 0, time.UTC)
	opts := store.StoreOptions{Now: func() time.Time { return fixed }}
	s, err := store.OpenWithOptions(":memory:", filepath.Join("..", "..", "migrations"), opts)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	const count = 24
	start := make(chan struct{})
	results := make(chan store.Case, count)
	errs := make(chan error, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			created, err := s.CreateCase(ctx, store.Case{
				ID:       fmt.Sprintf("clock-case-%02d", i),
				Workflow: "w", WorkflowVersion: 1, State: "submitted",
			}, store.Event{ToState: "submitted", Actor: "actor:a"})
			if err != nil {
				errs <- err
				return
			}
			results <- created
		}(i)
	}

	opts.Now = func() time.Time { return time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC) }
	close(start)
	wg.Wait()
	close(errs)
	close(results)

	for err := range errs {
		t.Fatalf("concurrent create: %v", err)
	}
	for created := range results {
		if !created.UpdatedAt.Equal(fixed) {
			t.Fatalf("updated_at = %v, want construction clock %v", created.UpdatedAt, fixed)
		}
	}
}

func TestListCasesCursorAtEpochRoundTripsToPageTwo(t *testing.T) {
	testEqualTimestampPagination(t, time.Unix(0, 0).UTC())
}

func TestListCasesCursorBeforeEpochRoundTripsToPageTwo(t *testing.T) {
	testEqualTimestampPagination(t, time.Unix(0, -1).UTC())
}

func TestListCasesOrdersEqualTimestampsByDescendingID(t *testing.T) {
	ctx := context.Background()
	fixed := time.Date(2026, 2, 3, 4, 5, 6, 7, time.UTC)
	s, err := store.OpenWithOptions(":memory:", filepath.Join("..", "..", "migrations"), store.StoreOptions{
		Now: func() time.Time { return fixed },
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	for _, id := range []string{"middle", "z-last", "a-first"} {
		if _, err := s.CreateCase(ctx, store.Case{
			ID: id, Workflow: "w", WorkflowVersion: 1, State: "submitted",
		}, store.Event{ToState: "submitted", Actor: "actor:a"}); err != nil {
			t.Fatalf("create %q: %v", id, err)
		}
	}

	page, err := s.ListCases(ctx, store.ListFilter{Limit: 3})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	want := []string{"z-last", "middle", "a-first"}
	if got := idsOf(page.Cases); !slices.Equal(got, want) {
		t.Fatalf("ids = %v, want %v", got, want)
	}
}

func TestListCasesFilteredQueriesUseOrderIndexes(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "filtered-query-plan.db")
	s, err := store.Open(dbPath, filepath.Join("..", "..", "migrations"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	db := openTestSQLite(t, dbPath)
	tests := []struct {
		name      string
		where     string
		args      []any
		wantIndex string
	}{
		{
			name:      "workflow",
			where:     ` AND workflow = ?`,
			args:      []any{"permit", 11},
			wantIndex: "cases_workflow_updated_at_id_idx",
		},
		{
			name:      "workflow with cursor",
			where:     ` AND workflow = ? AND (updated_at < ? OR (updated_at = ? AND id < ?))`,
			args:      []any{"permit", int64(200), int64(200), "case-200", 11},
			wantIndex: "cases_workflow_updated_at_id_idx",
		},
		{
			name:      "state",
			where:     ` AND state = ?`,
			args:      []any{"submitted", 11},
			wantIndex: "cases_state_updated_at_id_idx",
		},
		{
			name:      "state with cursor",
			where:     ` AND state = ? AND (updated_at < ? OR (updated_at = ? AND id < ?))`,
			args:      []any{"submitted", int64(200), int64(200), "case-200", 11},
			wantIndex: "cases_state_updated_at_id_idx",
		},
		{
			name:      "workflow and state",
			where:     ` AND workflow = ? AND state = ?`,
			args:      []any{"permit", "submitted", 11},
			wantIndex: "cases_workflow_state_updated_at_id_idx",
		},
		{
			name:      "workflow and state with cursor",
			where:     ` AND workflow = ? AND state = ? AND (updated_at < ? OR (updated_at = ? AND id < ?))`,
			args:      []any{"permit", "submitted", int64(200), int64(200), "case-200", 11},
			wantIndex: "cases_workflow_state_updated_at_id_idx",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query := `
				EXPLAIN QUERY PLAN
				SELECT id, workflow, workflow_version, state, version, data, updated_at
				FROM cases
				WHERE 1=1` + tt.where + `
				ORDER BY updated_at DESC, id DESC LIMIT ?`
			details := queryPlanDetails(t, db, query, tt.args...)
			joined := strings.Join(details, " | ")
			if !strings.Contains(joined, "USING INDEX "+tt.wantIndex) {
				t.Fatalf("query plan = %q, want index %q", joined, tt.wantIndex)
			}
			if strings.Contains(joined, "USE TEMP B-TREE") {
				t.Fatalf("query plan uses temporary B-tree sort: %q", joined)
			}
		})
	}
}

func TestListCasesFilteredCursorPaginationPreservesOrder(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 7, 17, 12, 0, 0, 0, time.UTC)
	clock := base
	s, err := store.OpenWithOptions(":memory:", filepath.Join("..", "..", "migrations"), store.StoreOptions{
		Now: func() time.Time { return clock },
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	fixtures := []struct {
		id       string
		workflow string
		state    string
		offset   time.Duration
	}{
		{id: "ar-oldest", workflow: "alpha", state: "review", offset: 0},
		{id: "ar-a", workflow: "alpha", state: "review", offset: time.Nanosecond},
		{id: "ar-m", workflow: "alpha", state: "review", offset: time.Nanosecond},
		{id: "ar-z", workflow: "alpha", state: "review", offset: time.Nanosecond},
		{id: "aw-middle", workflow: "alpha", state: "submitted", offset: time.Nanosecond},
		{id: "ar-latest", workflow: "alpha", state: "review", offset: 2 * time.Nanosecond},
		{id: "aw-latest", workflow: "alpha", state: "submitted", offset: 2 * time.Nanosecond},
		{id: "br-middle", workflow: "beta", state: "review", offset: time.Nanosecond},
		{id: "br-latest", workflow: "beta", state: "review", offset: 3 * time.Nanosecond},
		{id: "irrelevant", workflow: "beta", state: "submitted", offset: 4 * time.Nanosecond},
	}
	for _, fixture := range fixtures {
		clock = base.Add(fixture.offset)
		if _, err := s.CreateCase(ctx, store.Case{
			ID: fixture.id, Workflow: fixture.workflow, WorkflowVersion: 1, State: fixture.state,
		}, store.Event{ToState: fixture.state, Actor: "actor:a"}); err != nil {
			t.Fatalf("create %q: %v", fixture.id, err)
		}
	}

	tests := []struct {
		name   string
		filter store.ListFilter
		want   []string
	}{
		{
			name:   "workflow",
			filter: store.ListFilter{Workflow: "alpha"},
			want:   []string{"aw-latest", "ar-latest", "aw-middle", "ar-z", "ar-m", "ar-a", "ar-oldest"},
		},
		{
			name:   "state",
			filter: store.ListFilter{State: "review"},
			want:   []string{"br-latest", "ar-latest", "br-middle", "ar-z", "ar-m", "ar-a", "ar-oldest"},
		},
		{
			name:   "workflow and state",
			filter: store.ListFilter{Workflow: "alpha", State: "review"},
			want:   []string{"ar-latest", "ar-z", "ar-m", "ar-a", "ar-oldest"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filter := tt.filter
			filter.Limit = 2
			var got []string
			seen := make(map[string]struct{})
			for {
				page, err := s.ListCases(ctx, filter)
				if err != nil {
					t.Fatalf("list with cursor (%d, %q): %v", filter.CursorUpdatedAt, filter.CursorID, err)
				}
				for _, c := range page.Cases {
					if _, duplicate := seen[c.ID]; duplicate {
						t.Fatalf("duplicate case %q across pages; ids so far = %v", c.ID, got)
					}
					seen[c.ID] = struct{}{}
					got = append(got, c.ID)
				}
				if !page.HasMore {
					break
				}
				if page.NextCursorID == "" {
					t.Fatal("page reports more results without a cursor")
				}
				filter.CursorUpdatedAt = page.NextCursorUpdatedAt
				filter.CursorID = page.NextCursorID
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("filtered page ids = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestReturnedDataDoesNotAliasInput(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(filepath.Join(t.TempDir(), "warden.db"), filepath.Join("..", "..", "migrations"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	raw := json.RawMessage(`{"a":1}`)
	created, err := s.CreateCase(ctx, store.Case{
		ID: "c", Workflow: "w", WorkflowVersion: 1, State: "submitted", Data: raw,
	}, store.Event{ToState: "submitted", Actor: "actor:a"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	raw[3] = '9'
	if string(created.Data) != `{"a":1}` {
		t.Fatalf("created.Data aliased input: %s", created.Data)
	}
}

func TestCaseDataPreservesLargeIntegers(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(filepath.Join(t.TempDir(), "warden.db"), filepath.Join("..", "..", "migrations"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	raw := json.RawMessage(`{"n":9007199254740993}`)
	created, err := s.CreateCase(ctx, store.Case{
		ID: "c", Workflow: "w", WorkflowVersion: 1, State: "submitted", Data: raw,
	}, store.Event{ToState: "submitted", Actor: "actor"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !bytes.Equal(created.Data, raw) {
		t.Fatalf("data=%s, want %s", created.Data, raw)
	}
}

func TestMemoryStoresAreIsolated(t *testing.T) {
	ctx := context.Background()
	mig := filepath.Join("..", "..", "migrations")

	a, err := store.Open(":memory:", mig)
	if err != nil {
		t.Fatalf("open a: %v", err)
	}
	t.Cleanup(func() { a.Close() })

	b, err := store.Open(":memory:", mig)
	if err != nil {
		t.Fatalf("open b: %v", err)
	}
	t.Cleanup(func() { b.Close() })

	if _, err := a.CreateCase(ctx, store.Case{
		ID: "shared", Workflow: "w", WorkflowVersion: 1, State: "submitted",
	}, store.Event{ToState: "submitted", Actor: "actor"}); err != nil {
		t.Fatalf("create: %v", err)
	}

	if _, err := b.GetCase(ctx, "shared"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("b saw a's case: err=%v", err)
	}
}

func TestDBFilePermissions(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "warden.db")
	s, err := store.Open(dbPath, filepath.Join("..", "..", "migrations"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	s.Close()

	fi, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("mode=%o, want 0600", perm)
	}
}

func TestOpenRejectsEmptyPath(t *testing.T) {
	_, err := store.Open("", filepath.Join("..", "..", "migrations"))
	if !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("got %v, want ErrInvalid", err)
	}
}

func TestOpenRejectsURIPath(t *testing.T) {
	_, err := store.Open("file:warden.db", filepath.Join("..", "..", "migrations"))
	if !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("got %v, want ErrInvalid", err)
	}
}

func TestOpenPathWithQuestionMark(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "requested?warden.db")
	mig := filepath.Join("..", "..", "migrations")

	s, err := store.Open(dbPath, mig)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	if _, err := s.CreateCase(ctx, store.Case{
		ID: "c", Workflow: "w", WorkflowVersion: 1, State: "submitted",
	}, store.Event{ToState: "submitted", Actor: "actor"}); err != nil {
		t.Fatalf("create: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 1 || names[0] != "requested?warden.db" {
		t.Fatalf("dir entries=%v, want only requested?warden.db", names)
	}
	fi, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("mode=%o, want 0600", perm)
	}
}

func TestOpenModeMemoryNamedFileGetsPermissions(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mode=memory.db")
	s, err := store.Open(dbPath, filepath.Join("..", "..", "migrations"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	s.Close()

	fi, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("mode=%o, want 0600", perm)
	}
}

func TestConcurrentMigrationAppliesOnce(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "race.db")
	mig := t.TempDir()
	if err := os.WriteFile(filepath.Join(mig, "001_race.sql"), []byte(
		`CREATE TABLE concurrent_migration (id INTEGER);`,
	), 0o644); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := store.Open(dbPath, mig)
			if err != nil {
				errs <- err
				return
			}
			s.Close()
			errs <- nil
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent open: %v", err)
		}
	}
}

func TestMigrationInventoryWaitsForImmediateLock(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "inventory-lock.db")
	migrationsDir := filepath.Join(t.TempDir(), "missing-migrations")

	lockDB := openTestSQLite(t, dbPath)
	conn, err := lockDB.Conn(ctx)
	if err != nil {
		t.Fatalf("get lock connection: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatalf("acquire immediate lock: %v", err)
	}

	releaseStarted := make(chan struct{})
	releaseDone := make(chan error, 1)
	go func() {
		time.Sleep(200 * time.Millisecond)
		close(releaseStarted)
		_, err := conn.ExecContext(ctx, `COMMIT`)
		releaseDone <- err
	}()

	s, openErr := store.Open(dbPath, migrationsDir)
	if s != nil {
		s.Close()
	}
	lockReleaseStartedBeforeOpenReturned := false
	select {
	case <-releaseStarted:
		lockReleaseStartedBeforeOpenReturned = true
	default:
	}
	if err := <-releaseDone; err != nil {
		t.Fatalf("release immediate lock: %v", err)
	}

	if openErr == nil {
		t.Fatal("open succeeded with a missing migrations directory")
	}
	if !strings.Contains(openErr.Error(), "read migrations dir") {
		t.Fatalf("open error = %v, want migrations directory context", openErr)
	}
	if !lockReleaseStartedBeforeOpenReturned {
		t.Fatal("migration directory was inventoried before the immediate lock was released")
	}
}

func TestFreshMigrationsRecordChecksums(t *testing.T) {
	migrationsDir := copyMigrations(t)
	dbPath := filepath.Join(t.TempDir(), "checksums.db")

	s, err := store.Open(dbPath, migrationsDir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	db := openTestSQLite(t, dbPath)
	rows, err := db.Query(`SELECT name, checksum FROM schema_migrations ORDER BY name`)
	if err != nil {
		t.Fatalf("query migration checksums: %v", err)
	}
	defer rows.Close()

	entries, err := os.ReadDir(migrationsDir)
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".sql" {
			continue
		}
		if !rows.Next() {
			t.Fatalf("missing schema_migrations row for %q", entry.Name())
		}
		var name, checksum string
		if err := rows.Scan(&name, &checksum); err != nil {
			t.Fatalf("scan migration checksum: %v", err)
		}
		body, err := os.ReadFile(filepath.Join(migrationsDir, entry.Name()))
		if err != nil {
			t.Fatalf("read migration %q: %v", entry.Name(), err)
		}
		want := store.ChecksumMigration(entry.Name(), body)
		if name != entry.Name() || checksum != want || checksum != strings.ToLower(checksum) {
			t.Fatalf("migration row = (%q, %q), want (%q, %q lowercase)", name, checksum, entry.Name(), want)
		}
	}
	if rows.Next() {
		t.Fatal("schema_migrations contains an unexpected extra row")
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate migration checksums: %v", err)
	}
}

func TestUnchangedMigrationReopenPreservesMetadata(t *testing.T) {
	migrationsDir := t.TempDir()
	name := "001_stable.sql"
	body := []byte(`CREATE TABLE stable_migration (id INTEGER);`)
	if err := os.WriteFile(filepath.Join(migrationsDir, name), body, 0o600); err != nil {
		t.Fatalf("write migration: %v", err)
	}
	dbPath := filepath.Join(t.TempDir(), "stable.db")
	firstTime := time.Unix(0, 111).UTC()

	s, err := store.OpenWithOptions(dbPath, migrationsDir, store.StoreOptions{
		Now: func() time.Time { return firstTime },
	})
	if err != nil {
		t.Fatalf("initial open: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close initial store: %v", err)
	}

	s, err = store.OpenWithOptions(dbPath, migrationsDir, store.StoreOptions{
		Now: func() time.Time { return time.Unix(0, 999).UTC() },
	})
	if err != nil {
		t.Fatalf("unchanged reopen: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close reopened store: %v", err)
	}

	db := openTestSQLite(t, dbPath)
	var appliedAt int64
	var checksum string
	if err := db.QueryRow(
		`SELECT applied_at, checksum FROM schema_migrations WHERE name = ?`, name,
	).Scan(&appliedAt, &checksum); err != nil {
		t.Fatalf("read stable migration metadata: %v", err)
	}
	if appliedAt != firstTime.UnixNano() {
		t.Fatalf("applied_at = %d, want unchanged %d", appliedAt, firstTime.UnixNano())
	}
	if want := fmt.Sprintf("%x", sha256.Sum256(body)); checksum != want {
		t.Fatalf("checksum = %q, want unchanged %q", checksum, want)
	}
}

func TestEditedAppliedMigrationIsRejected(t *testing.T) {
	migrationsDir := t.TempDir()
	migrationPath := filepath.Join(migrationsDir, "001_once.sql")
	original := []byte(`CREATE TABLE checksum_guard (id INTEGER);`)
	if err := os.WriteFile(migrationPath, original, 0o600); err != nil {
		t.Fatalf("write original migration: %v", err)
	}
	dbPath := filepath.Join(t.TempDir(), "edited.db")

	s, err := store.Open(dbPath, migrationsDir)
	if err != nil {
		t.Fatalf("initial open: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close initial store: %v", err)
	}

	edited := []byte(`CREATE TABLE checksum_guard (id INTEGER, edited TEXT);`)
	if err := os.WriteFile(migrationPath, edited, 0o600); err != nil {
		t.Fatalf("edit applied migration: %v", err)
	}

	s, err = store.Open(dbPath, migrationsDir)
	if err == nil {
		s.Close()
		t.Fatal("open succeeded after editing an applied migration")
	}
	if !strings.Contains(err.Error(), "checksum") || !strings.Contains(err.Error(), "001_once.sql") {
		t.Fatalf("open error = %v, want migration checksum context", err)
	}
}

func TestMissingAppliedMigrationIsRejected(t *testing.T) {
	migrationsDir := t.TempDir()
	migrationPath := filepath.Join(migrationsDir, "001_required.sql")
	if err := os.WriteFile(migrationPath, []byte(`CREATE TABLE required_migration (id INTEGER);`), 0o600); err != nil {
		t.Fatalf("write migration: %v", err)
	}
	dbPath := filepath.Join(t.TempDir(), "missing.db")

	s, err := store.Open(dbPath, migrationsDir)
	if err != nil {
		t.Fatalf("initial open: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close initial store: %v", err)
	}
	if err := os.Remove(migrationPath); err != nil {
		t.Fatalf("remove applied migration: %v", err)
	}

	s, err = store.Open(dbPath, migrationsDir)
	if err == nil {
		s.Close()
		t.Fatal("open succeeded with an applied migration missing from disk")
	}
	if !strings.Contains(err.Error(), "001_required.sql") || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("open error = %v, want missing applied migration context", err)
	}
}

func TestLegacyMigrationChecksumIsBackfilledWithoutRerun(t *testing.T) {
	migrationsDir := t.TempDir()
	name := "001_legacy.sql"
	body := []byte(`
CREATE TABLE legacy_execution_count (value INTEGER NOT NULL);
INSERT INTO legacy_execution_count (value) VALUES (1);
`)
	if err := os.WriteFile(filepath.Join(migrationsDir, name), body, 0o600); err != nil {
		t.Fatalf("write legacy migration: %v", err)
	}
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	const appliedAt int64 = 123456789
	seedLegacyMigrationDatabase(t, dbPath, name, body, appliedAt)

	s, err := store.Open(dbPath, migrationsDir)
	if err != nil {
		t.Fatalf("upgrade legacy database: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close upgraded store: %v", err)
	}

	db := openTestSQLite(t, dbPath)
	var checksum string
	var gotAppliedAt int64
	if err := db.QueryRow(
		`SELECT checksum, applied_at FROM schema_migrations WHERE name = ?`, name,
	).Scan(&checksum, &gotAppliedAt); err != nil {
		t.Fatalf("read backfilled migration: %v", err)
	}
	wantChecksum := fmt.Sprintf("%x", sha256.Sum256(body))
	if checksum != wantChecksum {
		t.Fatalf("checksum = %q, want %q", checksum, wantChecksum)
	}
	if gotAppliedAt != appliedAt {
		t.Fatalf("applied_at = %d, want unchanged %d", gotAppliedAt, appliedAt)
	}
	var executionCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM legacy_execution_count`).Scan(&executionCount); err != nil {
		t.Fatalf("count legacy executions: %v", err)
	}
	if executionCount != 1 {
		t.Fatalf("legacy migration execution count = %d, want 1", executionCount)
	}
}

func TestConcurrentLegacyMigrationUpgrade(t *testing.T) {
	migrationsDir := t.TempDir()
	name := "001_legacy.sql"
	body := []byte(`CREATE TABLE concurrent_legacy_upgrade (id INTEGER);`)
	if err := os.WriteFile(filepath.Join(migrationsDir, name), body, 0o600); err != nil {
		t.Fatalf("write legacy migration: %v", err)
	}
	dbPath := filepath.Join(t.TempDir(), "concurrent-legacy.db")
	const appliedAt int64 = 246813579
	seedLegacyMigrationDatabase(t, dbPath, name, body, appliedAt)

	const openers = 16
	start := make(chan struct{})
	errs := make(chan error, openers)
	var wg sync.WaitGroup
	for i := 0; i < openers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			s, err := store.Open(dbPath, migrationsDir)
			if err == nil {
				err = s.Close()
			}
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent legacy open: %v", err)
		}
	}

	db := openTestSQLite(t, dbPath)
	var gotAppliedAt int64
	var checksum string
	if err := db.QueryRow(
		`SELECT applied_at, checksum FROM schema_migrations WHERE name = ?`, name,
	).Scan(&gotAppliedAt, &checksum); err != nil {
		t.Fatalf("read upgraded metadata: %v", err)
	}
	if gotAppliedAt != appliedAt {
		t.Fatalf("applied_at = %d, want unchanged %d", gotAppliedAt, appliedAt)
	}
	if want := fmt.Sprintf("%x", sha256.Sum256(body)); checksum != want {
		t.Fatalf("checksum = %q, want %q", checksum, want)
	}
}

func idsOf(cases []store.Case) []string {
	ids := make([]string, len(cases))
	for i, c := range cases {
		ids[i] = c.ID
	}
	return ids
}

func testEqualTimestampPagination(t *testing.T, fixed time.Time) {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenWithOptions(":memory:", filepath.Join("..", "..", "migrations"), store.StoreOptions{
		Now: func() time.Time { return fixed },
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	for _, id := range []string{"a", "b"} {
		if _, err := s.CreateCase(ctx, store.Case{
			ID: id, Workflow: "w", WorkflowVersion: 1, State: "submitted",
		}, store.Event{ToState: "submitted", Actor: "actor:a"}); err != nil {
			t.Fatalf("create %q: %v", id, err)
		}
	}

	page1, err := s.ListCases(ctx, store.ListFilter{Limit: 1})
	if err != nil {
		t.Fatalf("page one: %v", err)
	}
	if !page1.HasMore || len(page1.Cases) != 1 || page1.Cases[0].ID != "b" {
		t.Fatalf("page one = %+v", page1)
	}
	if page1.NextCursorUpdatedAt != fixed.UnixNano() || page1.NextCursorID != "b" {
		t.Fatalf("page one cursor = (%d, %q), want (%d, %q)",
			page1.NextCursorUpdatedAt, page1.NextCursorID, fixed.UnixNano(), "b")
	}

	page2, err := s.ListCases(ctx, store.ListFilter{
		Limit:           1,
		CursorUpdatedAt: page1.NextCursorUpdatedAt,
		CursorID:        page1.NextCursorID,
	})
	if err != nil {
		t.Fatalf("page two: %v", err)
	}
	if page2.HasMore || len(page2.Cases) != 1 || page2.Cases[0].ID != "a" {
		t.Fatalf("page two = %+v", page2)
	}
}

func copyMigrations(t *testing.T) string {
	t.Helper()
	source := filepath.Join("..", "..", "migrations")
	destination := t.TempDir()
	entries, err := os.ReadDir(source)
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".sql" {
			continue
		}
		body, err := os.ReadFile(filepath.Join(source, entry.Name()))
		if err != nil {
			t.Fatalf("read migration %q: %v", entry.Name(), err)
		}
		if err := os.WriteFile(filepath.Join(destination, entry.Name()), body, 0o600); err != nil {
			t.Fatalf("copy migration %q: %v", entry.Name(), err)
		}
	}
	return destination
}

func openTestSQLite(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open test sqlite: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Ping(); err != nil {
		t.Fatalf("ping test sqlite: %v", err)
	}
	return db
}

func queryPlanDetails(t *testing.T, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatalf("explain query plan: %v", err)
	}
	defer rows.Close()

	var details []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatalf("scan query plan: %v", err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate query plan: %v", err)
	}
	return details
}

func seedLegacyMigrationDatabase(t *testing.T, dbPath, name string, body []byte, appliedAt int64) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open legacy sqlite: %v", err)
	}
	if _, err := db.Exec(`
		CREATE TABLE schema_migrations (
			name TEXT PRIMARY KEY,
			applied_at INTEGER NOT NULL
		)
	`); err != nil {
		db.Close()
		t.Fatalf("create legacy schema_migrations: %v", err)
	}
	if _, err := db.Exec(string(body)); err != nil {
		db.Close()
		t.Fatalf("apply legacy migration: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO schema_migrations (name, applied_at) VALUES (?, ?)`, name, appliedAt,
	); err != nil {
		db.Close()
		t.Fatalf("record legacy migration: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close legacy sqlite: %v", err)
	}
}
