package auth_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathanctay/warden/internal/actor"
	"github.com/nathanctay/warden/internal/auth"
	"github.com/nathanctay/warden/internal/store"

	_ "modernc.org/sqlite"
)

func TestLoginLogoutSessionLifecycle(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	if _, err := svc.CreateUser(ctx, "Jane", "password-ok", "jane", []string{"applicant"}); err != nil {
		t.Fatal(err)
	}

	_, err := svc.Login(ctx, "jane", "wrong-pass", "127.0.0.1:1")
	if !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	_, err = svc.Login(ctx, "missing", "password-ok", "127.0.0.1:1")
	if !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("missing user: %v", err)
	}

	login, err := svc.Login(ctx, "jane", "password-ok", "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	if login.Principal.Subject != "jane" {
		t.Fatalf("subject=%q", login.Principal.Subject)
	}
	if len(login.Principal.Roles) != 1 || login.Principal.Roles[0] != "applicant" {
		t.Fatalf("roles=%v", login.Principal.Roles)
	}
	p, err := svc.Authenticate(ctx, login.Token)
	if err != nil || p.Username != "jane" {
		t.Fatalf("authenticate: %+v err=%v", p, err)
	}

	if err := svc.Logout(ctx, login.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, login.Token); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("after logout: %v", err)
	}
}

func TestSessionExpiry(t *testing.T) {
	st := openStore(t)
	now := time.Date(2026, 7, 17, 12, 0, 0, 0, time.UTC)
	svc, err := auth.NewService(auth.Options{
		Repo:   st,
		Now:    func() time.Time { return now },
		Argon2: auth.TestArgon2Params(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := svc.CreateUser(ctx, "tom", "password-ok", "tom", []string{"staff"}); err != nil {
		t.Fatal(err)
	}
	login, err := svc.Login(ctx, "tom", "password-ok", "127.0.0.1:9")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(auth.SessionTTL + time.Minute)
	if _, err := svc.Authenticate(ctx, login.Token); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expired: %v", err)
	}
}

func TestLogoutHTTPIdempotent(t *testing.T) {
	svc := newTestService(t)
	h := svc.Handler()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status=%d", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != auth.CookieName || cookies[0].MaxAge != -1 {
		t.Fatalf("cookies=%v, want cleared session cookie", cookies)
	}
}

func TestLoginThrottleAdmissionBounds(t *testing.T) {
	st := openStore(t)
	tc := auth.ThrottleConfig{
		MaxAttempts: 5,
		Window:      time.Minute,
		MaxEntries:  64,
		IdleTTL:     time.Minute,
	}
	svc, err := auth.NewService(auth.Options{
		Repo:     st,
		Argon2:   auth.TestArgon2Params(),
		Throttle: &tc,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := svc.CreateUser(ctx, "busy", "password-ok", "busy", []string{"staff"}); err != nil {
		t.Fatal(err)
	}

	var invalid, throttled atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := svc.Login(ctx, "busy", "wrong-pass", "203.0.113.10:1234")
			switch {
			case errors.Is(err, auth.ErrThrottled):
				throttled.Add(1)
			case errors.Is(err, auth.ErrInvalidCredentials):
				invalid.Add(1)
			}
		}()
	}
	wg.Wait()

	if got := invalid.Load(); got > 5 {
		t.Fatalf("credential checks=%d, want <= 5 (admission must bound Argon2 work)", got)
	}
	if throttled.Load() < 1 {
		t.Fatalf("expected some throttled attempts, got invalid=%d throttled=%d", invalid.Load(), throttled.Load())
	}
}

func TestDuplicateUsername(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	if _, err := svc.CreateUser(ctx, "sam", "password-ok", "sam", []string{"applicant"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateUser(ctx, "SAM", "password-ok", "sam2", []string{"applicant"}); !errors.Is(err, auth.ErrAlreadyExists) {
		t.Fatalf("got %v, want ErrAlreadyExists", err)
	}
}

func TestRejectReservedRoles(t *testing.T) {
	svc := newTestService(t)
	_, err := svc.CreateUser(context.Background(), "sched", "password-ok", "sched", []string{"system"})
	if !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("system: got %v, want ErrInvalid", err)
	}
	_, err = svc.CreateUser(context.Background(), "ident", "password-ok", "ident", []string{"user"})
	if !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("user: got %v, want ErrInvalid", err)
	}
}

func TestSubjectUniquenessAndCanonicalization(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	u, err := svc.CreateUser(ctx, "alice", "password-ok", " Tom ", []string{"staff", "applicant", "staff"})
	if err != nil {
		t.Fatal(err)
	}
	if u.Subject != "tom" {
		t.Fatalf("stored subject=%q, want tom", u.Subject)
	}
	if len(u.Roles) != 2 || u.Roles[0] != "applicant" || u.Roles[1] != "staff" {
		t.Fatalf("roles=%v, want sorted deduped [applicant staff]", u.Roles)
	}
	_, err = svc.CreateUser(ctx, "bob", "password-ok", "tom", []string{"staff"})
	if !errors.Is(err, auth.ErrAlreadyExists) {
		t.Fatalf("subject collision: got %v", err)
	}
}

func TestRejectOversizedSubject(t *testing.T) {
	svc := newTestService(t)
	raw := strings.Repeat("x", actor.MaxSubjectLen+1)
	_, err := svc.CreateUser(context.Background(), "big", "password-ok", raw, []string{"staff"})
	if !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("got %v, want ErrInvalid", err)
	}
}

func TestRejectAuditActorTooLong(t *testing.T) {
	svc := newTestService(t)
	role := strings.Repeat("r", actor.MaxRoleLen)
	subject := strings.Repeat("s", actor.MaxSubjectLen)
	_, err := svc.CreateUser(context.Background(), "big", "password-ok", subject, []string{role})
	if !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("got %v, want ErrInvalid for 129-byte actor", err)
	}
}

func TestCorruptPersistedRolesLoginIsOperational(t *testing.T) {
	st, dbPath := openStorePath(t)
	svc, err := auth.NewService(auth.Options{Repo: st, Argon2: auth.TestArgon2Params()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	user, err := svc.CreateUser(ctx, "pat", "password-ok", "pat", []string{"staff"})
	if err != nil {
		t.Fatal(err)
	}
	db := openRawDB(t, dbPath)
	if _, err := db.Exec(`UPDATE user_roles SET role = 'system' WHERE user_id = ?`, user.ID); err != nil {
		t.Fatal(err)
	}

	h := svc.Handler()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(
		`{"username":"pat","password":"password-ok"}`,
	))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:1"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d body=%s, want 500", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "invalid credentials") {
		t.Fatal("must not map stored principal corruption to invalid credentials")
	}
}

func TestSessionReloadsChangedRoles(t *testing.T) {
	st, dbPath := openStorePath(t)
	svc, err := auth.NewService(auth.Options{Repo: st, Argon2: auth.TestArgon2Params()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	user, err := svc.CreateUser(ctx, "pat", "password-ok", "pat", []string{"applicant"})
	if err != nil {
		t.Fatal(err)
	}
	login, err := svc.Login(ctx, "pat", "password-ok", "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	if len(login.Principal.Roles) != 1 || login.Principal.Roles[0] != "applicant" {
		t.Fatalf("roles=%v", login.Principal.Roles)
	}
	db := openRawDB(t, dbPath)
	if _, err := db.Exec(`INSERT INTO user_roles (user_id, role) VALUES (?, 'staff')`, user.ID); err != nil {
		t.Fatal(err)
	}
	p, err := svc.Authenticate(ctx, login.Token)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Roles) != 2 || p.Roles[0] != "applicant" || p.Roles[1] != "staff" {
		t.Fatalf("reloaded roles=%v", p.Roles)
	}
}

func TestRejectShortPassword(t *testing.T) {
	svc := newTestService(t)
	_, err := svc.CreateUser(context.Background(), "tiny", "short", "tiny", []string{"staff"})
	if !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("got %v, want ErrInvalid", err)
	}
}

func TestMultiRoleMeResponse(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	if _, err := svc.CreateUser(ctx, "pat", "password-ok", "pat", []string{"staff", "applicant"}); err != nil {
		t.Fatal(err)
	}
	login, err := svc.Login(ctx, "pat", "password-ok", "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	h := svc.Handler()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/auth/me", nil)
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: login.Token})
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"subject":"pat"`) || !strings.Contains(body, `"applicant"`) || !strings.Contains(body, `"staff"`) {
		t.Fatalf("body=%s", body)
	}
	if strings.Contains(body, `"actor"`) {
		t.Fatalf("legacy actor field still present: %s", body)
	}
}

func TestCookieMaxAgeUsesInjectedClock(t *testing.T) {
	st := openStore(t)
	now := time.Date(2026, 7, 17, 12, 0, 0, 0, time.UTC)
	svc, err := auth.NewService(auth.Options{
		Repo:   st,
		Now:    func() time.Time { return now },
		Argon2: auth.TestArgon2Params(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := svc.CreateUser(ctx, "clock", "password-ok", "clock", []string{"staff"}); err != nil {
		t.Fatal(err)
	}
	h := svc.Handler()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(
		`{"username":"clock","password":"password-ok"}`,
	))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:9"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.CookieName {
			cookie = c
			break
		}
	}
	if cookie == nil {
		t.Fatal("missing session cookie")
	}
	want := int(auth.SessionTTL.Seconds())
	if cookie.MaxAge != want {
		t.Fatalf("MaxAge=%d, want %d (must use injected clock, not wall time)", cookie.MaxAge, want)
	}
	if !cookie.Expires.Equal(now.Add(auth.SessionTTL)) {
		t.Fatalf("Expires=%v, want %v", cookie.Expires, now.Add(auth.SessionTTL))
	}
}

func TestRepoFailureIsNotInvalidCredentials(t *testing.T) {
	svc, err := auth.NewService(auth.Options{
		Repo:   failingRepo{err: errors.New("db down")},
		Argon2: auth.TestArgon2Params(),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Login(context.Background(), "jane", "password-ok", "127.0.0.1:1")
	if errors.Is(err, auth.ErrInvalidCredentials) || errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("operational error mapped to auth failure: %v", err)
	}
	if err == nil || err.Error() != "db down" {
		t.Fatalf("got %v, want db down", err)
	}
}

func TestLogoutDeleteFailure(t *testing.T) {
	svc, err := auth.NewService(auth.Options{
		Repo:   failingRepo{err: errors.New("db down")},
		Argon2: auth.TestArgon2Params(),
	})
	if err != nil {
		t.Fatal(err)
	}
	h := svc.Handler()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: "tok"})
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d, want 500", rec.Code)
	}
}

func TestCrossOriginUnsafeRejected(t *testing.T) {
	st := openStore(t)
	svc, err := auth.NewService(auth.Options{Repo: st, Argon2: auth.TestArgon2Params()})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/auth/", svc.Handler())
	h := http.NewCrossOriginProtection().Handler(mux)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Origin", "https://evil.example")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d, want 403", rec.Code)
	}
}

func TestAuthenticateRepoFailureDoesNotClearAsUnauthorized(t *testing.T) {
	svc, err := auth.NewService(auth.Options{
		Repo:   failingRepo{err: errors.New("db down")},
		Argon2: auth.TestArgon2Params(),
	})
	if err != nil {
		t.Fatal(err)
	}
	h := svc.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/cases", nil)
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: "abc"})
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d, want 500", rec.Code)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.CookieName && c.MaxAge < 0 {
			t.Fatal("must not clear cookie on operational auth failure")
		}
	}
}

type failingRepo struct {
	err error
}

func (f failingRepo) CreateUser(context.Context, auth.User) error { return f.err }
func (f failingRepo) GetUserByUsername(context.Context, string) (auth.User, error) {
	return auth.User{}, f.err
}
func (f failingRepo) GetUserByID(context.Context, string) (auth.User, error) {
	return auth.User{}, f.err
}
func (f failingRepo) CreateSession(context.Context, auth.Session) error { return f.err }
func (f failingRepo) GetSession(context.Context, []byte) (auth.Session, error) {
	return auth.Session{}, f.err
}
func (f failingRepo) DeleteSession(context.Context, []byte) error { return f.err }
func (f failingRepo) DeleteExpiredSessions(context.Context, time.Time) (int64, error) {
	return 0, f.err
}

func openStore(t *testing.T) *store.SQLiteStore {
	t.Helper()
	st, _ := openStorePath(t)
	return st
}

func openStorePath(t *testing.T) (*store.SQLiteStore, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "warden.db")
	st, err := store.Open(path, filepath.Join("..", "..", "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, path
}

func openRawDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func newTestService(t *testing.T) *auth.Service {
	t.Helper()
	svc, err := auth.NewService(auth.Options{
		Repo:   openStore(t),
		Argon2: auth.TestArgon2Params(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}
