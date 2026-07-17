package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nathanctay/warden/internal/store"
)

func TestSQLiteStore(t *testing.T) {
	ctx := context.Background()
	migrationsDir := filepath.Join("..", "..", "migrations")
	dbPath := filepath.Join(t.TempDir(), "warden.db")

	s, err := store.Open(dbPath, migrationsDir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	var clock time.Time
	s.Now = func() time.Time { return clock }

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
	s, err := store.Open(filepath.Join(t.TempDir(), "warden.db"), filepath.Join("..", "..", "migrations"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	var clock time.Time
	s.Now = func() time.Time { return clock }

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

func idsOf(cases []store.Case) []string {
	ids := make([]string, len(cases))
	for i, c := range cases {
		ids[i] = c.ID
	}
	return ids
}
