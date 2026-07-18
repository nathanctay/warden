package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestMigrate005PreservesSessions(t *testing.T) {
	db := openLegacyAuthDB(t)
	defer db.Close()

	_, err := db.Exec(`
		INSERT INTO users (id, username, password_hash, actor, created_at)
		VALUES ('u1', 'jane', 'hash', 'applicant:jane', 1)
	`)
	if err != nil {
		t.Fatal(err)
	}
	token := []byte{1, 2, 3, 4}
	_, err = db.Exec(`
		INSERT INTO sessions (token_hash, user_id, expires_at, created_at)
		VALUES (?, 'u1', 999, 1)
	`, token)
	if err != nil {
		t.Fatal(err)
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate005UserRoles(tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	var subject string
	if err := db.QueryRow(`SELECT subject FROM users WHERE id = 'u1'`).Scan(&subject); err != nil {
		t.Fatal(err)
	}
	if subject != "jane" {
		t.Fatalf("subject=%q", subject)
	}
	var role string
	if err := db.QueryRow(`SELECT role FROM user_roles WHERE user_id = 'u1'`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	if role != "applicant" {
		t.Fatalf("role=%q", role)
	}
	var userID string
	if err := db.QueryRow(`SELECT user_id FROM sessions WHERE token_hash = ?`, token).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if userID != "u1" {
		t.Fatalf("session user_id=%q", userID)
	}
}

func TestMigrate005SubjectCollisionRollsBack(t *testing.T) {
	db := openLegacyAuthDB(t)
	defer db.Close()

	_, err := db.Exec(`
		INSERT INTO users (id, username, password_hash, actor, created_at) VALUES
		('u1', 'alice', 'hash', 'staff:pat', 1),
		('u2', 'bob', 'hash', 'applicant:pat', 1)
	`)
	if err != nil {
		t.Fatal(err)
	}
	token := []byte{9, 9, 9}
	_, err = db.Exec(`
		INSERT INTO sessions (token_hash, user_id, expires_at, created_at)
		VALUES (?, 'u1', 999, 1)
	`, token)
	if err != nil {
		t.Fatal(err)
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	err = migrate005UserRoles(tx)
	if err == nil || !strings.Contains(err.Error(), "collides") {
		_ = tx.Rollback()
		t.Fatalf("got %v, want subject collision", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	var actor string
	if err := db.QueryRow(`SELECT actor FROM users WHERE id = 'u1'`).Scan(&actor); err != nil {
		t.Fatalf("legacy schema should remain after rollback: %v", err)
	}
	if actor != "staff:pat" {
		t.Fatalf("actor=%q", actor)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("sessions count=%d err=%v", n, err)
	}
}

func TestMigrate005IncompatibleActorIDFails(t *testing.T) {
	db := openLegacyAuthDB(t)
	defer db.Close()

	_, err := db.Exec(`
		INSERT INTO users (id, username, password_hash, actor, created_at)
		VALUES ('u1', 'tom', 'hash', 'staff:tom@example.com', 1)
	`)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	err = migrate005UserRoles(tx)
	if err == nil || !strings.Contains(err.Error(), "incompatible with subject grammar") {
		_ = tx.Rollback()
		t.Fatalf("got %v, want incompatible subject grammar", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var actor string
	if err := db.QueryRow(`SELECT actor FROM users WHERE id = 'u1'`).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	if actor != "staff:tom@example.com" {
		t.Fatalf("actor=%q", actor)
	}
}

func TestOpenUpgradesLegacyAuthPreservingSession(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "warden.db")
	migDir := filepath.Join(root, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "migrations")
	for _, name := range []string{"001_init.sql", "002_list_index.sql", "003_list_filter_indexes.sql", "004_auth.sql"} {
		body, err := os.ReadFile(filepath.Join(src, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(migDir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	st, err := Open(dbPath, migDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		INSERT INTO users (id, username, password_hash, actor, created_at)
		VALUES ('u1', 'jane', 'hash', 'applicant:jane', 1)
	`)
	if err != nil {
		t.Fatal(err)
	}
	token := []byte{7, 7, 7, 7}
	_, err = db.Exec(`
		INSERT INTO sessions (token_hash, user_id, expires_at, created_at)
		VALUES (?, 'u1', 9999999999999, 1)
	`, token)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	body, err := os.ReadFile(filepath.Join(src, "005_user_roles.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(migDir, "005_user_roles.sql"), body, 0o600); err != nil {
		t.Fatal(err)
	}

	st, err = Open(dbPath, migDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	user, err := st.GetUserByID(t.Context(), "u1")
	if err != nil {
		t.Fatal(err)
	}
	if user.Subject != "jane" || len(user.Roles) != 1 || user.Roles[0] != "applicant" {
		t.Fatalf("user=%+v", user)
	}
	sess, err := st.GetSession(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	if sess.UserID != "u1" {
		t.Fatalf("session=%+v", sess)
	}
}

func TestGoMigrationChecksumBindsImplVersion(t *testing.T) {
	body := []byte("-- sentinel\nSELECT 1;\n")
	a := ChecksumMigration("005_user_roles.sql", body)
	b := migrationChecksum(body)
	if a == b {
		t.Fatal("Go-backed migration checksum must differ from body-only hash")
	}
	if ChecksumMigration("005_user_roles.sql", body) != a {
		t.Fatal("checksum must be stable")
	}
}

func openLegacyAuthDB(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join("..", "..", "migrations", "004_auth.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(body)); err != nil {
		t.Fatal(err)
	}
	return db
}
