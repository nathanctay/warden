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
		ID:       "case-1",
		Workflow: "building_permit",
		State:    "submitted",
		Data:     json.RawMessage(`{"applicant":"jane@example.com"}`),
	}
	birth := store.Event{
		ToState: c.State,
		Actor:   "applicant:jane",
	}

	if err := s.CreateCase(ctx, c, birth); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := s.CreateCase(ctx, c, birth); !errors.Is(err, store.ErrAlreadyExists) {
		t.Fatalf("create duplicate: got %v, want ErrAlreadyExists", err)
	}

	badBirth := birth
	badBirth.ToState = "under_review"
	if err := s.CreateCase(ctx, store.Case{
		ID: "case-bad", Workflow: "building_permit", State: "submitted",
	}, badBirth); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("mismatched birth state: got %v, want ErrInvalid", err)
	}

	if err := s.CreateCase(ctx, store.Case{
		ID: "case-no-actor", Workflow: "building_permit", State: "submitted",
	}, store.Event{ToState: "submitted", Actor: "  "}); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("blank actor: got %v, want ErrInvalid", err)
	}

	got, err := s.GetCase(ctx, c.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.State != "submitted" || got.Version != 1 {
		t.Fatalf("get: state=%q version=%d", got.State, got.Version)
	}
	if !got.UpdatedAt.Equal(clock) {
		t.Fatalf("get updated_at=%v, want %v", got.UpdatedAt, clock)
	}
	if !bytes.Equal(got.Data, c.Data) {
		t.Fatalf("get data=%s, want %s", got.Data, c.Data)
	}

	clock = clock.Add(time.Second)
	transition := store.Event{
		FromState: "submitted",
		ToState:   "under_review",
		Actor:     "staff:tom",
		Reason:    "start review",
		Workflow:  "wrong_workflow",
	}
	if err := s.AppendTransition(ctx, c.ID, 1, transition); err != nil {
		t.Fatalf("append: %v", err)
	}

	got, err = s.GetCase(ctx, c.ID)
	if err != nil {
		t.Fatalf("get after append: %v", err)
	}
	if got.State != "under_review" || got.Version != 2 {
		t.Fatalf("after append: state=%q version=%d", got.State, got.Version)
	}

	if err := s.AppendTransition(ctx, c.ID, 1, transition); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale version: got %v, want ErrConflict", err)
	}

	history, err := s.History(ctx, c.ID)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(history) != 2 {
		t.Fatalf("history len=%d, want 2", len(history))
	}
	if history[0].ToState != "submitted" || history[1].ToState != "under_review" {
		t.Fatalf("history states: %+v", history)
	}
	if history[0].Workflow != "building_permit" || history[1].Workflow != "building_permit" {
		t.Fatalf("history workflow not taken from case: %+v", history)
	}

	listed, err := s.ListCases(ctx, store.ListFilter{State: "under_review"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != c.ID {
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
		if err := s.CreateCase(ctx, store.Case{
			ID: id, Workflow: "building_permit", State: "submitted",
		}, store.Event{ToState: "submitted", Actor: "applicant:jane"}); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}

	listed, err := s.ListCases(ctx, store.ListFilter{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	want := []string{"d", "c", "b", "a"}
	if len(listed) != len(want) {
		t.Fatalf("list len=%d, want %d", len(listed), len(want))
	}
	for i := range want {
		if listed[i].ID != want[i] {
			t.Fatalf("list order[%d]=%q, want %q (full=%v)", i, listed[i].ID, want[i], idsOf(listed))
		}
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
	if err := s.CreateCase(ctx, store.Case{
		ID: "c", Workflow: "w", State: "submitted", Data: raw,
	}, store.Event{ToState: "submitted", Actor: "actor"}); err != nil {
		t.Fatalf("create: %v", err)
	}

	got, err := s.GetCase(ctx, "c")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !bytes.Equal(got.Data, raw) {
		t.Fatalf("data=%s, want %s", got.Data, raw)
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

	if err := a.CreateCase(ctx, store.Case{
		ID: "shared", Workflow: "w", State: "submitted",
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

	if err := s.CreateCase(ctx, store.Case{
		ID: "c", Workflow: "w", State: "submitted",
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
	// Non-idempotent on purpose: a racy double-apply must fail without the in-tx check.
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
