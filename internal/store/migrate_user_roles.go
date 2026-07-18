package store

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/nathanctay/warden/internal/actor"
)

// migrate005ImplVersion is hashed into the recorded checksum for 005_user_roles.sql
// together with the sentinel file body. Bump when the Go migrator behavior changes.
const migrate005ImplVersion = "005-user-roles-v1"

func goMigrationImplVersion(name string) (string, bool) {
	switch name {
	case "005_user_roles.sql":
		return migrate005ImplVersion, true
	default:
		return "", false
	}
}

func migrate005UserRoles(tx *sql.Tx) error {
	hasSubject, err := tableHasColumn(tx, "users", "subject")
	if err != nil {
		return err
	}
	if hasSubject {
		// Already on the new schema (shouldn't normally re-run).
		return nil
	}
	hasActor, err := tableHasColumn(tx, "users", "actor")
	if err != nil {
		return err
	}
	if !hasActor {
		return fmt.Errorf("store: migrate 005: users.actor missing; unexpected schema")
	}

	type legacyUser struct {
		id, username, passwordHash, actor string
		createdAt                         int64
	}
	rows, err := tx.Query(`SELECT id, username, password_hash, actor, created_at FROM users`)
	if err != nil {
		return fmt.Errorf("store: migrate 005: list users: %w", err)
	}
	var users []legacyUser
	for rows.Next() {
		var u legacyUser
		if err := rows.Scan(&u.id, &u.username, &u.passwordHash, &u.actor, &u.createdAt); err != nil {
			rows.Close()
			return fmt.Errorf("store: migrate 005: scan user: %w", err)
		}
		users = append(users, u)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}

	type migrated struct {
		legacyUser
		subject string
		role    string
	}
	bySubject := make(map[string]string) // subject -> first username
	migratedUsers := make([]migrated, 0, len(users))
	for _, u := range users {
		parsed, err := actor.Parse(u.actor)
		if err != nil {
			return fmt.Errorf("store: migrate 005: user %q actor %q: %w", u.username, u.actor, err)
		}
		subject, err := actor.CanonicalSubject(parsed.ID)
		if err != nil {
			return fmt.Errorf("store: migrate 005: user %q actor id %q is incompatible with subject grammar (letters/digits/_-./ only, no '@' or spaces); resolve manually before upgrading: %w", u.username, parsed.ID, err)
		}
		if actor.ReservedHTTPRole(parsed.Role) {
			return fmt.Errorf("store: migrate 005: user %q has reserved role %q; resolve manually before upgrading", u.username, parsed.Role)
		}
		if _, err := actor.Format(parsed.Role, subject); err != nil {
			return fmt.Errorf("store: migrate 005: user %q role %q + subject %q cannot form audit actor; resolve manually before upgrading: %w", u.username, parsed.Role, subject, err)
		}
		if _, err := actor.Format(actor.RoleUser, subject); err != nil {
			return fmt.Errorf("store: migrate 005: user %q subject %q cannot form unrestricted audit actor; resolve manually before upgrading: %w", u.username, subject, err)
		}
		if prev, ok := bySubject[subject]; ok {
			return fmt.Errorf("store: migrate 005: subject %q collides for users %q and %q; resolve manually before upgrading", subject, prev, u.username)
		}
		bySubject[subject] = u.username
		migratedUsers = append(migratedUsers, migrated{legacyUser: u, subject: subject, role: parsed.Role})
	}

	type sessRow struct {
		tokenHash          []byte
		userID             string
		expiresAt, created int64
	}
	srows, err := tx.Query(`SELECT token_hash, user_id, expires_at, created_at FROM sessions`)
	if err != nil {
		return fmt.Errorf("store: migrate 005: list sessions: %w", err)
	}
	var sessions []sessRow
	for srows.Next() {
		var s sessRow
		if err := srows.Scan(&s.tokenHash, &s.userID, &s.expiresAt, &s.created); err != nil {
			srows.Close()
			return fmt.Errorf("store: migrate 005: scan session: %w", err)
		}
		sessions = append(sessions, s)
	}
	if err := srows.Close(); err != nil {
		return err
	}
	if err := srows.Err(); err != nil {
		return err
	}

	if _, err := tx.Exec(`DROP TABLE sessions`); err != nil {
		return fmt.Errorf("store: migrate 005: drop sessions: %w", err)
	}
	if _, err := tx.Exec(`DROP TABLE users`); err != nil {
		return fmt.Errorf("store: migrate 005: drop users: %w", err)
	}

	if _, err := tx.Exec(`
		CREATE TABLE users (
			id            TEXT PRIMARY KEY,
			username      TEXT NOT NULL COLLATE NOCASE,
			subject       TEXT NOT NULL,
			password_hash TEXT NOT NULL,
			created_at    INTEGER NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("store: migrate 005: create users: %w", err)
	}
	if _, err := tx.Exec(`CREATE UNIQUE INDEX users_username_uidx ON users(username)`); err != nil {
		return fmt.Errorf("store: migrate 005: users username index: %w", err)
	}
	if _, err := tx.Exec(`CREATE UNIQUE INDEX users_subject_uidx ON users(subject)`); err != nil {
		return fmt.Errorf("store: migrate 005: users subject index: %w", err)
	}
	if _, err := tx.Exec(`
		CREATE TABLE user_roles (
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			role    TEXT NOT NULL,
			PRIMARY KEY (user_id, role)
		)
	`); err != nil {
		return fmt.Errorf("store: migrate 005: create user_roles: %w", err)
	}
	if _, err := tx.Exec(`
		CREATE TABLE sessions (
			token_hash BLOB PRIMARY KEY,
			user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			expires_at INTEGER NOT NULL,
			created_at INTEGER NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("store: migrate 005: create sessions: %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX sessions_expires_at_idx ON sessions(expires_at)`); err != nil {
		return fmt.Errorf("store: migrate 005: sessions expires index: %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX sessions_user_id_idx ON sessions(user_id)`); err != nil {
		return fmt.Errorf("store: migrate 005: sessions user index: %w", err)
	}

	for _, u := range migratedUsers {
		if _, err := tx.Exec(`
			INSERT INTO users (id, username, subject, password_hash, created_at)
			VALUES (?, ?, ?, ?, ?)
		`, u.id, u.username, u.subject, u.passwordHash, u.createdAt); err != nil {
			return fmt.Errorf("store: migrate 005: insert user %q: %w", u.username, err)
		}
		if _, err := tx.Exec(`INSERT INTO user_roles (user_id, role) VALUES (?, ?)`, u.id, u.role); err != nil {
			return fmt.Errorf("store: migrate 005: insert role for %q: %w", u.username, err)
		}
	}
	for _, s := range sessions {
		if _, err := tx.Exec(`
			INSERT INTO sessions (token_hash, user_id, expires_at, created_at)
			VALUES (?, ?, ?, ?)
		`, s.tokenHash, s.userID, s.expiresAt, s.created); err != nil {
			return fmt.Errorf("store: migrate 005: insert session: %w", err)
		}
	}
	return nil
}

func tableHasColumn(tx *sql.Tx, table, column string) (bool, error) {
	rows, err := tx.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return false, fmt.Errorf("store: pragma table_info(%s): %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if strings.EqualFold(name, column) {
			return true, nil
		}
	}
	return false, rows.Err()
}
