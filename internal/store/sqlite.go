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

func validatePageLimit(limit int) error {
	if limit <= 0 {
		return fmt.Errorf("limit must be > 0: %w", ErrInvalid)
	}
	if limit > MaxPageSize {
		return fmt.Errorf("limit exceeds %d: %w", MaxPageSize, ErrInvalid)
	}
	return nil
}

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

func (s *SQLiteStore) CreateCase(ctx context.Context, c Case, e Event) (Case, error) {
	if c.ID == "" || c.Workflow == "" || c.State == "" || c.WorkflowVersion < 1 {
		return Case{}, ErrInvalid
	}
	if strings.TrimSpace(e.Actor) == "" {
		return Case{}, ErrInvalid
	}
	if e.FromState != "" || e.ToState != c.State {
		return Case{}, ErrInvalid
	}

	data, err := normalizeData(c.Data)
	if err != nil {
		return Case{}, err
	}

	ts := s.now().UnixNano()
	updatedAt := time.Unix(0, ts).UTC()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Case{}, fmt.Errorf("store: create case: begin: %w", err)
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO cases (id, workflow, workflow_version, state, version, data, updated_at)
		VALUES (?, ?, ?, ?, 1, ?, ?)
	`, c.ID, c.Workflow, c.WorkflowVersion, c.State, string(data), ts)
	if err != nil {
		if isUniqueViolation(err) {
			return Case{}, ErrAlreadyExists
		}
		return Case{}, fmt.Errorf("store: create case: insert case: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO events (
			case_id, workflow, workflow_version, from_state, to_state,
			actor, reason, data, created_at
		)
		VALUES (?, ?, ?, '', ?, ?, ?, ?, ?)
	`, c.ID, c.Workflow, c.WorkflowVersion, c.State, e.Actor, e.Reason, string(data), ts)
	if err != nil {
		return Case{}, fmt.Errorf("store: create case: insert event: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return Case{}, fmt.Errorf("store: create case: commit: %w", err)
	}

	return Case{
		ID:              c.ID,
		Workflow:        c.Workflow,
		WorkflowVersion: c.WorkflowVersion,
		State:           c.State,
		Version:         1,
		Data:            data,
		UpdatedAt:       updatedAt,
	}, nil
}

func (s *SQLiteStore) AppendTransition(ctx context.Context, caseID string, expectedVersion int, e Event) (Case, error) {
	if caseID == "" || e.ToState == "" {
		return Case{}, ErrInvalid
	}
	if strings.TrimSpace(e.Actor) == "" {
		return Case{}, ErrInvalid
	}

	ts := s.now().UnixNano()
	updatedAt := time.Unix(0, ts).UTC()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Case{}, fmt.Errorf("store: append transition: begin: %w", err)
	}
	defer tx.Rollback()

	var state string
	var version int
	var workflow string
	var workflowVersion int
	var currentData string
	err = tx.QueryRowContext(ctx, `
		SELECT state, version, workflow, workflow_version, data FROM cases WHERE id = ?
	`, caseID).Scan(&state, &version, &workflow, &workflowVersion, &currentData)
	if errors.Is(err, sql.ErrNoRows) {
		return Case{}, ErrNotFound
	}
	if err != nil {
		return Case{}, fmt.Errorf("store: append transition: load case: %w", err)
	}

	if version != expectedVersion || state != e.FromState {
		return Case{}, ErrConflict
	}

	data := json.RawMessage(currentData)
	if len(data) == 0 {
		data = json.RawMessage("{}")
	}
	if len(e.Data) > 0 {
		data, err = normalizeData(e.Data)
		if err != nil {
			return Case{}, err
		}
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO events (
			case_id, workflow, workflow_version, from_state, to_state,
			actor, reason, data, created_at
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, caseID, workflow, workflowVersion, e.FromState, e.ToState, e.Actor, e.Reason, string(data), ts)
	if err != nil {
		return Case{}, fmt.Errorf("store: append transition: insert event: %w", err)
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE cases
		SET state = ?, version = version + 1, data = ?, updated_at = ?
		WHERE id = ? AND version = ?
	`, e.ToState, string(data), ts, caseID, expectedVersion)
	if err != nil {
		return Case{}, fmt.Errorf("store: append transition: update case: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return Case{}, fmt.Errorf("store: append transition: rows affected: %w", err)
	}
	if n != 1 {
		return Case{}, ErrConflict
	}

	if err := tx.Commit(); err != nil {
		return Case{}, fmt.Errorf("store: append transition: commit: %w", err)
	}

	return Case{
		ID:              caseID,
		Workflow:        workflow,
		WorkflowVersion: workflowVersion,
		State:           e.ToState,
		Version:         expectedVersion + 1,
		Data:            data,
		UpdatedAt:       updatedAt,
	}, nil
}

func (s *SQLiteStore) GetCase(ctx context.Context, id string) (Case, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, workflow, workflow_version, state, version, data, updated_at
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

func (s *SQLiteStore) ListCases(ctx context.Context, filter ListFilter) (ListPage, error) {
	if err := validatePageLimit(filter.Limit); err != nil {
		return ListPage{}, fmt.Errorf("store: list cases: %w", err)
	}
	if (filter.CursorID == "") != (filter.CursorUpdatedAt == 0) {
		return ListPage{}, fmt.Errorf("store: list cases: cursor fields must both be set or both empty: %w", ErrInvalid)
	}

	var b strings.Builder
	args := make([]any, 0, 8)
	b.WriteString(`
		SELECT id, workflow, workflow_version, state, version, data, updated_at
		FROM cases
		WHERE 1=1`)
	if filter.Workflow != "" {
		b.WriteString(` AND workflow = ?`)
		args = append(args, filter.Workflow)
	}
	if filter.State != "" {
		b.WriteString(` AND state = ?`)
		args = append(args, filter.State)
	}
	if filter.CursorID != "" {
		b.WriteString(` AND (updated_at < ? OR (updated_at = ? AND id < ?))`)
		args = append(args, filter.CursorUpdatedAt, filter.CursorUpdatedAt, filter.CursorID)
	}
	b.WriteString(` ORDER BY updated_at DESC, id DESC LIMIT ?`)
	args = append(args, filter.Limit+1)

	rows, err := s.db.QueryContext(ctx, b.String(), args...)
	if err != nil {
		return ListPage{}, fmt.Errorf("store: list cases: %w", err)
	}
	defer rows.Close()

	cases := make([]Case, 0, filter.Limit)
	for rows.Next() {
		c, err := scanCase(rows)
		if err != nil {
			return ListPage{}, fmt.Errorf("store: list cases: %w", err)
		}
		cases = append(cases, c)
	}
	if err := rows.Err(); err != nil {
		return ListPage{}, fmt.Errorf("store: list cases: %w", err)
	}

	page := ListPage{Cases: cases}
	if len(cases) > filter.Limit {
		page.HasMore = true
		page.Cases = cases[:filter.Limit]
		last := page.Cases[len(page.Cases)-1]
		page.NextCursorUpdatedAt = last.UpdatedAt.UnixNano()
		page.NextCursorID = last.ID
	}
	return page, nil
}

func (s *SQLiteStore) History(ctx context.Context, caseID string, filter HistoryFilter) (HistoryPage, error) {
	if err := validatePageLimit(filter.Limit); err != nil {
		return HistoryPage{}, fmt.Errorf("store: history: %w", err)
	}
	if filter.AfterID < 0 {
		return HistoryPage{}, fmt.Errorf("store: history: after_id must be >= 0: %w", ErrInvalid)
	}

	var exists int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM cases WHERE id = ?`, caseID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return HistoryPage{}, ErrNotFound
	}
	if err != nil {
		return HistoryPage{}, fmt.Errorf("store: history: %w", err)
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, case_id, workflow, workflow_version, from_state, to_state,
		       actor, reason, data, created_at
		FROM events
		WHERE case_id = ? AND id > ?
		ORDER BY id ASC
		LIMIT ?
	`, caseID, filter.AfterID, filter.Limit+1)
	if err != nil {
		return HistoryPage{}, fmt.Errorf("store: history: %w", err)
	}
	defer rows.Close()

	events := make([]Event, 0, filter.Limit)
	for rows.Next() {
		var e Event
		var data string
		var createdAt int64
		if err := rows.Scan(
			&e.ID, &e.CaseID, &e.Workflow, &e.WorkflowVersion, &e.FromState, &e.ToState,
			&e.Actor, &e.Reason, &data, &createdAt,
		); err != nil {
			return HistoryPage{}, fmt.Errorf("store: history: %w", err)
		}
		e.Data = json.RawMessage(data)
		if len(e.Data) == 0 {
			e.Data = json.RawMessage("{}")
		}
		e.CreatedAt = time.Unix(0, createdAt).UTC()
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return HistoryPage{}, fmt.Errorf("store: history: %w", err)
	}

	page := HistoryPage{Events: events}
	if len(events) > filter.Limit {
		page.HasMore = true
		page.Events = events[:filter.Limit]
		page.NextAfterID = page.Events[len(page.Events)-1].ID
	}
	return page, nil
}

type scannable interface {
	Scan(dest ...any) error
}

func scanCase(row scannable) (Case, error) {
	var c Case
	var data string
	var updatedAt int64
	if err := row.Scan(
		&c.ID, &c.Workflow, &c.WorkflowVersion, &c.State, &c.Version, &data, &updatedAt,
	); err != nil {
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
	out := make(json.RawMessage, len(data))
	copy(out, data)
	return out, nil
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
