package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"modernc.org/sqlite"
)

// SQLite extended result codes for constraint failures.
const (
	sqliteConstraintPrimaryKey = 1555
	sqliteConstraintUnique     = 2067
)

var (
	_ EventStore = (*SQLiteStore)(nil)

	memorySeq atomic.Uint64
)

type SQLiteStore struct {
	db *sql.DB

	// Now, if set, is used instead of time.Now for event/case timestamps.
	Now func() time.Time
}

func Open(path, migrationsDir string) (*SQLiteStore, error) {
	dsn, err := buildDSN(path)
	if err != nil {
		return nil, err
	}

	if err := prepareDBFile(path); err != nil {
		return nil, err
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open sqlite: %w", err)
	}

	// Single connection avoids SQLite lock-upgrade deadlocks with deferred
	// read-then-write transactions across a pool. Do not raise without also
	// revisiting transaction locking (DSN _txlock=immediate helps, but one
	// writer connection remains the safe default for this driver pattern).
	db.SetMaxOpenConns(1)

	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: ping sqlite: %w", err)
	}

	s := &SQLiteStore{db: db}
	if err := s.migrate(migrationsDir); err != nil {
		db.Close()
		return nil, err
	}

	return s, nil
}

func prepareDBFile(path string) error {
	if path == ":memory:" {
		return nil
	}

	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("store: create db file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("store: close db file: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("store: chmod db file: %w", err)
	}
	return nil
}

// buildDSN accepts only ":memory:" or a filesystem path. Callers may not pass a
// raw SQLite DSN/URI — we construct the URI ourselves so query parameters cannot
// be hijacked by "?" in the path, and pragmas always apply.
func buildDSN(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("store: database path is required: %w", ErrInvalid)
	}
	if strings.HasPrefix(path, "file:") || strings.Contains(path, "://") {
		return "", fmt.Errorf("store: database path must be a filesystem path or :memory:: %w", ErrInvalid)
	}

	q := url.Values{}
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Set("_txlock", "immediate")

	if path == ":memory:" {
		name := fmt.Sprintf("warden_mem_%d", memorySeq.Add(1))
		q.Set("mode", "memory")
		q.Set("cache", "shared")
		return "file:" + url.PathEscape(name) + "?" + q.Encode(), nil
	}

	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("store: resolve database path: %w", err)
	}

	u := url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(abs),
		RawQuery: q.Encode(),
	}
	return u.String(), nil
}

func (s *SQLiteStore) Close() error {
	return s.db.Close()
}

func (s *SQLiteStore) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *SQLiteStore) migrate(dir string) error {
	if _, err := s.db.Exec(`
		CREATE TABLE IF NOT EXISTS schema_migrations (
			name TEXT PRIMARY KEY,
			applied_at INTEGER NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("store: create schema_migrations: %w", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("store: read migrations dir: %w", err)
	}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}

		body, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return fmt.Errorf("store: read migration %s: %w", entry.Name(), err)
		}

		tx, err := s.db.Begin()
		if err != nil {
			return fmt.Errorf("store: begin migration %s: %w", entry.Name(), err)
		}

		var applied string
		err = tx.QueryRow(
			`SELECT name FROM schema_migrations WHERE name = ?`,
			entry.Name(),
		).Scan(&applied)
		if err == nil {
			tx.Rollback()
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			tx.Rollback()
			return fmt.Errorf("store: check migration %s: %w", entry.Name(), err)
		}

		if _, err := tx.Exec(string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("store: apply migration %s: %w", entry.Name(), err)
		}

		if _, err := tx.Exec(
			`INSERT INTO schema_migrations (name, applied_at) VALUES (?, ?)`,
			entry.Name(),
			s.now().UnixNano(),
		); err != nil {
			tx.Rollback()
			return fmt.Errorf("store: record migration %s: %w", entry.Name(), err)
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("store: commit migration %s: %w", entry.Name(), err)
		}
	}

	return nil
}

func (s *SQLiteStore) CreateCase(ctx context.Context, c Case, e Event) error {
	if c.ID == "" || c.Workflow == "" || c.State == "" {
		return ErrInvalid
	}
	if strings.TrimSpace(e.Actor) == "" {
		return ErrInvalid
	}
	if e.FromState != "" || e.ToState != c.State {
		return ErrInvalid
	}

	data, err := normalizeData(c.Data)
	if err != nil {
		return err
	}

	ts := s.now().UnixNano()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: create case: begin: %w", err)
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO cases (id, workflow, state, version, data, updated_at)
		VALUES (?, ?, ?, 1, ?, ?)
	`, c.ID, c.Workflow, c.State, string(data), ts)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrAlreadyExists
		}
		return fmt.Errorf("store: create case: insert case: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO events (case_id, workflow, from_state, to_state, actor, reason, created_at)
		VALUES (?, ?, '', ?, ?, ?, ?)
	`, c.ID, c.Workflow, c.State, e.Actor, e.Reason, ts)
	if err != nil {
		return fmt.Errorf("store: create case: insert event: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: create case: commit: %w", err)
	}
	return nil
}

func (s *SQLiteStore) AppendTransition(ctx context.Context, caseID string, expectedVersion int, e Event) error {
	if caseID == "" || e.ToState == "" {
		return ErrInvalid
	}
	if strings.TrimSpace(e.Actor) == "" {
		return ErrInvalid
	}

	ts := s.now().UnixNano()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: append transition: begin: %w", err)
	}
	defer tx.Rollback()

	var state string
	var version int
	var workflow string
	err = tx.QueryRowContext(ctx, `
		SELECT state, version, workflow FROM cases WHERE id = ?
	`, caseID).Scan(&state, &version, &workflow)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("store: append transition: load case: %w", err)
	}

	if version != expectedVersion || state != e.FromState {
		return ErrConflict
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO events (case_id, workflow, from_state, to_state, actor, reason, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, caseID, workflow, e.FromState, e.ToState, e.Actor, e.Reason, ts)
	if err != nil {
		return fmt.Errorf("store: append transition: insert event: %w", err)
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE cases
		SET state = ?, version = version + 1, updated_at = ?
		WHERE id = ? AND version = ?
	`, e.ToState, ts, caseID, expectedVersion)
	if err != nil {
		return fmt.Errorf("store: append transition: update case: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: append transition: rows affected: %w", err)
	}
	if n != 1 {
		return ErrConflict
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: append transition: commit: %w", err)
	}
	return nil
}

func (s *SQLiteStore) GetCase(ctx context.Context, id string) (Case, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, workflow, state, version, data, updated_at
		FROM cases WHERE id = ?
	`, id)

	c, err := scanCase(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Case{}, ErrNotFound
	}
	if err != nil {
		return Case{}, fmt.Errorf("store: get case: %w", err)
	}
	return c, nil
}

func (s *SQLiteStore) ListCases(ctx context.Context, filter ListFilter) ([]Case, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, workflow, state, version, data, updated_at
		FROM cases
		WHERE (? = '' OR workflow = ?)
		  AND (? = '' OR state = ?)
		ORDER BY updated_at DESC, id DESC
	`, filter.Workflow, filter.Workflow, filter.State, filter.State)
	if err != nil {
		return nil, fmt.Errorf("store: list cases: %w", err)
	}
	defer rows.Close()

	cases := make([]Case, 0)
	for rows.Next() {
		c, err := scanCase(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list cases: %w", err)
		}
		cases = append(cases, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list cases: %w", err)
	}
	return cases, nil
}

func (s *SQLiteStore) History(ctx context.Context, caseID string) ([]Event, error) {
	var exists int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM cases WHERE id = ?`, caseID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: history: %w", err)
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, case_id, workflow, from_state, to_state, actor, reason, created_at
		FROM events
		WHERE case_id = ?
		ORDER BY id ASC
	`, caseID)
	if err != nil {
		return nil, fmt.Errorf("store: history: %w", err)
	}
	defer rows.Close()

	events := make([]Event, 0)
	for rows.Next() {
		var e Event
		var createdAt int64
		if err := rows.Scan(
			&e.ID, &e.CaseID, &e.Workflow, &e.FromState, &e.ToState, &e.Actor, &e.Reason, &createdAt,
		); err != nil {
			return nil, fmt.Errorf("store: history: %w", err)
		}
		e.CreatedAt = time.Unix(0, createdAt).UTC()
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: history: %w", err)
	}
	return events, nil
}

type scannable interface {
	Scan(dest ...any) error
}

func scanCase(row scannable) (Case, error) {
	var c Case
	var data string
	var updatedAt int64
	if err := row.Scan(&c.ID, &c.Workflow, &c.State, &c.Version, &data, &updatedAt); err != nil {
		return Case{}, err
	}
	c.Data = json.RawMessage(data)
	if len(c.Data) == 0 {
		c.Data = json.RawMessage("{}")
	}
	c.UpdatedAt = time.Unix(0, updatedAt).UTC()
	return c, nil
}

func normalizeData(data json.RawMessage) (json.RawMessage, error) {
	if len(data) == 0 {
		return json.RawMessage("{}"), nil
	}
	if !json.Valid(data) {
		return nil, fmt.Errorf("store: case data: %w", ErrInvalid)
	}
	return data, nil
}

func isUniqueViolation(err error) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code() {
	case sqliteConstraintPrimaryKey, sqliteConstraintUnique:
		return true
	default:
		return false
	}
}
