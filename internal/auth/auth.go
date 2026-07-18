package auth

import (
	"context"
	"errors"
	"time"

	"github.com/nathanctay/warden/internal/actor"
)

var (
	ErrInvalidCredentials = errors.New("auth: invalid credentials")
	ErrUnauthorized       = errors.New("auth: unauthorized")
	ErrNotFound           = errors.New("auth: not found")
	ErrAlreadyExists      = errors.New("auth: already exists")
	ErrInvalid            = errors.New("auth: invalid")
	ErrThrottled          = errors.New("auth: throttled")
	ErrStoredHash         = errors.New("auth: stored password hash invalid")
	// ErrStoredPrincipal is corrupt/invalid persisted subject or roles (operational; not 401).
	ErrStoredPrincipal = errors.New("auth: stored principal invalid")
)

const (
	CookieName     = "warden_session"
	SessionTTL     = 12 * time.Hour
	MaxUsernameLen = 64
	MinPasswordLen = 8
	MaxPasswordLen = 1024
	MaxActorLen    = actor.MaxActorLen
	MaxRoles       = 16
	TokenBytes     = 32
)

// User is a persisted authentication principal with a role set.
type User struct {
	ID           string
	Username     string
	Subject      string
	PasswordHash string
	Roles        []string
	CreatedAt    time.Time
}

// Session is a persisted server-side session row (token stored as hash only).
type Session struct {
	TokenHash []byte
	UserID    string
	ExpiresAt time.Time
	CreatedAt time.Time
}

// Principal is the authenticated caller attached to a request context.
type Principal struct {
	UserID   string
	Username string
	Subject  string
	Roles    []string
}

// Repository persists users, roles, and sessions. Implemented by store.SQLiteStore.
type Repository interface {
	CreateUser(ctx context.Context, user User) error
	GetUserByUsername(ctx context.Context, username string) (User, error)
	GetUserByID(ctx context.Context, id string) (User, error)
	CreateSession(ctx context.Context, session Session) error
	GetSession(ctx context.Context, tokenHash []byte) (Session, error)
	DeleteSession(ctx context.Context, tokenHash []byte) error
	DeleteExpiredSessions(ctx context.Context, before time.Time) (int64, error)
}
