package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/nathanctay/warden/internal/auth"
)

var _ auth.Repository = (*SQLiteStore)(nil)

func (s *SQLiteStore) CreateUser(ctx context.Context, user auth.User) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: create user begin: %w", err)
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO users (id, username, subject, password_hash, created_at)
		VALUES (?, ?, ?, ?, ?)
	`, user.ID, user.Username, user.Subject, user.PasswordHash, user.CreatedAt.UTC().UnixMilli())
	if err != nil {
		if isUniqueViolation(err) {
			return auth.ErrAlreadyExists
		}
		return fmt.Errorf("store: create user: %w", err)
	}
	for _, role := range user.Roles {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO user_roles (user_id, role) VALUES (?, ?)
		`, user.ID, role); err != nil {
			if isUniqueViolation(err) {
				return auth.ErrAlreadyExists
			}
			return fmt.Errorf("store: create user role: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: create user commit: %w", err)
	}
	return nil
}

func (s *SQLiteStore) GetUserByUsername(ctx context.Context, username string) (auth.User, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, username, subject, password_hash, created_at
		FROM users WHERE username = ? COLLATE NOCASE
	`, username)
	return s.scanUserWithRoles(ctx, row)
}

func (s *SQLiteStore) GetUserByID(ctx context.Context, id string) (auth.User, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, username, subject, password_hash, created_at
		FROM users WHERE id = ?
	`, id)
	return s.scanUserWithRoles(ctx, row)
}

func (s *SQLiteStore) scanUserWithRoles(ctx context.Context, row *sql.Row) (auth.User, error) {
	var u auth.User
	var createdMS int64
	err := row.Scan(&u.ID, &u.Username, &u.Subject, &u.PasswordHash, &createdMS)
	if errors.Is(err, sql.ErrNoRows) {
		return auth.User{}, auth.ErrNotFound
	}
	if err != nil {
		return auth.User{}, fmt.Errorf("store: get user: %w", err)
	}
	u.CreatedAt = time.UnixMilli(createdMS).UTC()
	roles, err := s.loadRoles(ctx, u.ID)
	if err != nil {
		return auth.User{}, err
	}
	u.Roles = roles
	return u, nil
}

func (s *SQLiteStore) loadRoles(ctx context.Context, userID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT role FROM user_roles WHERE user_id = ? ORDER BY role
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("store: list user roles: %w", err)
	}
	defer rows.Close()
	var roles []string
	for rows.Next() {
		var role string
		if err := rows.Scan(&role); err != nil {
			return nil, fmt.Errorf("store: scan user role: %w", err)
		}
		roles = append(roles, role)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate user roles: %w", err)
	}
	sort.Strings(roles)
	return roles, nil
}

func (s *SQLiteStore) CreateSession(ctx context.Context, session auth.Session) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO sessions (token_hash, user_id, expires_at, created_at)
		VALUES (?, ?, ?, ?)
	`, session.TokenHash, session.UserID, session.ExpiresAt.UTC().UnixMilli(), session.CreatedAt.UTC().UnixMilli())
	if err != nil {
		if isUniqueViolation(err) {
			return auth.ErrAlreadyExists
		}
		return fmt.Errorf("store: create session: %w", err)
	}
	return nil
}

func (s *SQLiteStore) GetSession(ctx context.Context, tokenHash []byte) (auth.Session, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT token_hash, user_id, expires_at, created_at
		FROM sessions WHERE token_hash = ?
	`, tokenHash)
	var sess auth.Session
	var expMS, createdMS int64
	err := row.Scan(&sess.TokenHash, &sess.UserID, &expMS, &createdMS)
	if errors.Is(err, sql.ErrNoRows) {
		return auth.Session{}, auth.ErrNotFound
	}
	if err != nil {
		return auth.Session{}, fmt.Errorf("store: get session: %w", err)
	}
	sess.ExpiresAt = time.UnixMilli(expMS).UTC()
	sess.CreatedAt = time.UnixMilli(createdMS).UTC()
	return sess, nil
}

func (s *SQLiteStore) DeleteSession(ctx context.Context, tokenHash []byte) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	if err != nil {
		return fmt.Errorf("store: delete session: %w", err)
	}
	return nil
}

func (s *SQLiteStore) DeleteExpiredSessions(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, before.UTC().UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("store: delete expired sessions: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
