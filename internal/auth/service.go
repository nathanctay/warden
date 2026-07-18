package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/nathanctay/warden/internal/actor"
)

// Options configures the auth service.
type Options struct {
	Repo            Repository
	Now             func() time.Time
	Argon2          Argon2Params
	MaxArgon2Concur int
	Throttle        *ThrottleConfig
	Logger          *log.Logger
}

// Service implements login, logout, session validation, and user creation.
type Service struct {
	repo     Repository
	now      func() time.Time
	hasher   *passwordHasher
	throttle *loginThrottle
	logger   *log.Logger
}

func NewService(opts Options) (*Service, error) {
	if opts.Repo == nil {
		return nil, fmt.Errorf("%w: repository required", ErrInvalid)
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	params := opts.Argon2
	if params == (Argon2Params{}) {
		params = DefaultArgon2Params()
	}
	maxConcur := opts.MaxArgon2Concur
	if maxConcur == 0 {
		maxConcur = 2
	}
	hasher, err := newPasswordHasher(params, maxConcur)
	if err != nil {
		return nil, err
	}
	tc := defaultThrottleConfig(now)
	if opts.Throttle != nil {
		tc = *opts.Throttle
		if tc.now == nil {
			tc.now = now
		}
	}
	logger := opts.Logger
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	return &Service{
		repo:     opts.Repo,
		now:      now,
		hasher:   hasher,
		throttle: newLoginThrottle(tc),
		logger:   logger,
	}, nil
}

// CreateUser hashes the password and persists a new user with subject + roles.
func (s *Service) CreateUser(ctx context.Context, username, password, subject string, roles []string) (User, error) {
	username, err := normalizeUsername(username)
	if err != nil {
		return User{}, err
	}
	if len(password) < MinPasswordLen || len(password) > MaxPasswordLen {
		return User{}, fmt.Errorf("%w: password length", ErrInvalid)
	}
	subject, err = actor.CanonicalSubject(subject)
	if err != nil {
		return User{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	roles, err = canonicalizeRoles(roles)
	if err != nil {
		return User{}, err
	}
	if err := validateAuditActors(subject, roles); err != nil {
		return User{}, err
	}

	hash, err := s.hasher.hash(ctx, password)
	if err != nil {
		return User{}, err
	}
	user := User{
		ID:           uuid.NewString(),
		Username:     username,
		Subject:      subject,
		PasswordHash: hash,
		Roles:        roles,
		CreatedAt:    s.now().UTC(),
	}
	if err := s.repo.CreateUser(ctx, user); err != nil {
		return User{}, err
	}
	user.PasswordHash = ""
	return user, nil
}

// LoginResult is returned on successful authentication.
type LoginResult struct {
	Token     string
	ExpiresAt time.Time
	Principal Principal
}

// Login validates credentials and creates a new session token.
func (s *Service) Login(ctx context.Context, username, password, remoteAddr string) (LoginResult, error) {
	addr := clientIP(remoteAddr)
	usernameNorm, err := normalizeUsername(username)
	if err != nil {
		if !s.throttle.admit("", addr) {
			return LoginResult{}, ErrThrottled
		}
		s.hasher.burn(ctx, password)
		s.throttle.failure("", addr)
		return LoginResult{}, ErrInvalidCredentials
	}

	if !s.throttle.admit(usernameNorm, addr) {
		return LoginResult{}, ErrThrottled
	}
	released := false
	release := func() {
		if !released {
			s.throttle.release(usernameNorm, addr)
			released = true
		}
	}
	fail := func() {
		if !released {
			s.throttle.failure(usernameNorm, addr)
			released = true
		}
	}

	user, err := s.repo.GetUserByUsername(ctx, usernameNorm)
	if errors.Is(err, ErrNotFound) {
		s.hasher.burn(ctx, password)
		fail()
		return LoginResult{}, ErrInvalidCredentials
	}
	if err != nil {
		release()
		s.logger.Printf("auth: get user: %v", err)
		return LoginResult{}, err
	}

	if err := s.hasher.verify(ctx, user.PasswordHash, password); err != nil {
		if errors.Is(err, ErrInvalidCredentials) {
			fail()
			return LoginResult{}, ErrInvalidCredentials
		}
		release()
		if errors.Is(err, ErrStoredHash) {
			s.logger.Printf("auth: stored hash for user %s: %v", user.ID, err)
		}
		return LoginResult{}, err
	}

	principal, err := principalFromUser(user)
	if err != nil {
		release()
		s.logger.Printf("auth: principal for user %s: %v", user.ID, err)
		return LoginResult{}, err
	}

	raw, tokenHash, err := newSessionToken()
	if err != nil {
		release()
		return LoginResult{}, err
	}
	now := s.now().UTC()
	expires := now.Add(SessionTTL)
	if err := s.repo.CreateSession(ctx, Session{
		TokenHash: tokenHash,
		UserID:    user.ID,
		ExpiresAt: expires,
		CreatedAt: now,
	}); err != nil {
		release()
		s.logger.Printf("auth: create session: %v", err)
		return LoginResult{}, err
	}
	if _, err := s.repo.DeleteExpiredSessions(ctx, now); err != nil {
		s.logger.Printf("auth: cleanup sessions: %v", err)
	}

	s.throttle.success(usernameNorm, addr)
	released = true

	return LoginResult{
		Token:     raw,
		ExpiresAt: expires,
		Principal: principal,
	}, nil
}

// Logout deletes the session for the raw token if present.
func (s *Service) Logout(ctx context.Context, rawToken string) error {
	if rawToken == "" {
		return nil
	}
	if err := s.repo.DeleteSession(ctx, hashSessionToken(rawToken)); err != nil {
		s.logger.Printf("auth: delete session: %v", err)
		return err
	}
	return nil
}

// Authenticate validates a session cookie value and returns the principal.
func (s *Service) Authenticate(ctx context.Context, rawToken string) (Principal, error) {
	if rawToken == "" {
		return Principal{}, ErrUnauthorized
	}
	sess, err := s.repo.GetSession(ctx, hashSessionToken(rawToken))
	if errors.Is(err, ErrNotFound) {
		return Principal{}, ErrUnauthorized
	}
	if err != nil {
		s.logger.Printf("auth: get session: %v", err)
		return Principal{}, err
	}
	now := s.now().UTC()
	if !sess.ExpiresAt.After(now) {
		if err := s.repo.DeleteSession(ctx, sess.TokenHash); err != nil {
			s.logger.Printf("auth: delete expired session: %v", err)
		}
		return Principal{}, ErrUnauthorized
	}
	user, err := s.repo.GetUserByID(ctx, sess.UserID)
	if errors.Is(err, ErrNotFound) {
		return Principal{}, ErrUnauthorized
	}
	if err != nil {
		s.logger.Printf("auth: get session user: %v", err)
		return Principal{}, err
	}
	principal, err := principalFromUser(user)
	if err != nil {
		s.logger.Printf("auth: principal for user %s: %v", user.ID, err)
		return Principal{}, err
	}
	return principal, nil
}

func normalizeUsername(username string) (string, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return "", fmt.Errorf("%w: username required", ErrInvalid)
	}
	if len(username) > MaxUsernameLen {
		return "", fmt.Errorf("%w: username too long", ErrInvalid)
	}
	for _, r := range username {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.' {
			continue
		}
		return "", fmt.Errorf("%w: username characters", ErrInvalid)
	}
	return strings.ToLower(username), nil
}

func clientIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}
