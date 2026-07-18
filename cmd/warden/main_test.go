package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathanctay/warden/internal/auth"
	"github.com/nathanctay/warden/internal/store"
)

var _ func(context.Context, []string, *log.Logger) error = run

const runCleanupTimeout = 12 * time.Second

func TestIsLoopbackHost(t *testing.T) {
	tests := []struct {
		host string
		want bool
	}{
		{host: "127.0.0.1", want: true},
		{host: "127.0.0.2", want: true},
		{host: "::1", want: true},
		{host: "localhost", want: true},
		{host: "", want: false}, // ":8080" → all interfaces
		{host: "0.0.0.0", want: false},
		{host: "192.168.1.1", want: false},
	}
	for _, tt := range tests {
		if got := isLoopbackHost(tt.host); got != tt.want {
			t.Fatalf("host %q: got %v want %v", tt.host, got, tt.want)
		}
	}
}

func TestCheckListenAddrAllowsLoopback(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:8080", "[::1]:8080", "localhost:8080"} {
		if err := checkListenAddr(addr); err != nil {
			t.Fatalf("loopback %q rejected: %v", addr, err)
		}
	}
}

func TestCheckListenAddrRejectsNonLoopback(t *testing.T) {
	for _, addr := range []string{":8080", "0.0.0.0:8080", "[::]:8080", "192.0.2.1:8080"} {
		if err := checkListenAddr(addr); err == nil {
			t.Fatalf("non-loopback address %q accepted", addr)
		}
	}
}

func TestRunReportsBindFailure(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	var logs bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	state := startRun(ctx, runArgs(t, ln.Addr().String()), log.New(&logs, "", 0))
	registerRunCleanup(t, cancel, state)
	err, ok := state.wait(2 * time.Second)
	if !ok {
		t.Fatal("run() did not report bind failure within 2s")
	}
	if err == nil || !strings.Contains(err.Error(), "listen") {
		t.Fatalf("run() error = %v, want bind failure", err)
	}
	assertTeardownOrder(t, logs.String())
}

func TestRunCancellationGracefullyShutsDownBeforeStoreClose(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var logs synchronizedBuffer
	args := runArgs(t, "127.0.0.1:0")
	state := startRun(ctx, args, log.New(&logs, "", 0))
	registerRunCleanup(t, cancel, state)

	address := waitForListenAddress(t, &logs, state)
	client := &http.Client{Timeout: 2 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	waitForHTTPStatus(t, client, "http://"+address+"/cases?limit=1", http.StatusUnauthorized)

	cancel()
	err, ok := state.wait(runCleanupTimeout)
	if !ok {
		t.Fatalf("run() did not complete graceful shutdown within %v", runCleanupTimeout)
	}
	if err != nil {
		t.Fatalf("run() after cancellation = %v", err)
	}

	assertTeardownOrder(t, logs.String())
}

func TestServeLoginAndAuthedCases(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var logs synchronizedBuffer
	dbPath := filepath.Join(t.TempDir(), "warden.db")
	migrations := filepath.Join("..", "..", "migrations")
	seedUser(t, dbPath, migrations, "jane", "jane", []string{"applicant"}, "correct-horse")

	args := []string{
		"serve",
		"--workflows", filepath.Join("..", "..", "workflows"),
		"--migrations", migrations,
		"--db", dbPath,
		"--addr", "127.0.0.1:0",
	}
	state := startRun(ctx, args, log.New(&logs, "", 0))
	registerRunCleanup(t, cancel, state)
	address := waitForListenAddress(t, &logs, state)
	base := "http://" + address

	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	t.Cleanup(client.CloseIdleConnections)

	jar := &cookieJar{m: map[string][]*http.Cookie{}}
	client.Jar = jar

	resp, err := client.Post(base+"/auth/login", "application/json", strings.NewReader(
		`{"username":"jane","password":"correct-horse"}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login status=%d", resp.StatusCode)
	}
	if len(jar.cookies(base)) == 0 {
		t.Fatal("expected session cookie")
	}

	resp, err = client.Get(base + "/cases?limit=1")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authed list status=%d", resp.StatusCode)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control=%q", resp.Header.Get("Cache-Control"))
	}
}

func TestUserAdd(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "warden.db")
	pwFile := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(pwFile, []byte("s3cret-password\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	err := run(context.Background(), []string{
		"user", "add",
		"--username", "tom",
		"--subject", "tom",
		"--roles", "staff",
		"--db", dbPath,
		"--migrations", filepath.Join("..", "..", "migrations"),
		"--password-file", pwFile,
	}, log.New(&logs, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), `created user "tom"`) {
		t.Fatalf("logs=%q", logs.String())
	}
}

func assertTeardownOrder(t *testing.T, got string) {
	t.Helper()
	schedulerResult := strings.Index(got, "warden: scheduler stop result: <nil>")
	storeResult := strings.Index(got, "warden: store close result: <nil>")
	if schedulerResult < 0 || storeResult < 0 {
		t.Fatalf("teardown logs missing: %q", got)
	}
	if schedulerResult >= storeResult {
		t.Fatalf("teardown order = %q, want scheduler before store", got)
	}
}

func TestRuntimeFilesAreIgnoredButEnvExampleIsIncludable(t *testing.T) {
	ignored := []string{
		".env", ".env.local", "config/.env.production",
		"warden.db", "warden.sqlite", "warden.sqlite3",
		"runtime/warden.db-wal", "runtime/warden.sqlite-shm", "runtime/warden.sqlite3-journal",
	}
	for _, path := range ignored {
		if !gitIgnored(t, path) {
			t.Errorf("%q is not ignored", path)
		}
	}
	if gitIgnored(t, ".env.example") {
		t.Fatal(".env.example must remain includable")
	}
}

func seedUser(t *testing.T, dbPath, migrations, username, subject string, roles []string, password string) {
	t.Helper()
	st, err := store.Open(dbPath, migrations)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc, err := auth.NewService(auth.Options{Repo: st, Argon2: auth.TestArgon2Params()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateUser(context.Background(), username, password, subject, roles); err != nil {
		t.Fatal(err)
	}
}

func runArgs(t *testing.T, addr string) []string {
	t.Helper()
	return []string{
		"--workflows", filepath.Join("..", "..", "workflows"),
		"--migrations", filepath.Join("..", "..", "migrations"),
		"--db", filepath.Join(t.TempDir(), "warden.db"),
		"--addr", addr,
	}
}

type synchronizedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

type runState struct {
	done chan struct{}
	mu   sync.Mutex
	err  error
}

func startRun(ctx context.Context, args []string, logger *log.Logger) *runState {
	state := &runState{done: make(chan struct{})}
	go func() {
		err := run(ctx, args, logger)
		state.mu.Lock()
		state.err = err
		state.mu.Unlock()
		close(state.done)
	}()
	return state
}

func registerRunCleanup(t *testing.T, cancel context.CancelFunc, state *runState) {
	t.Helper()
	t.Cleanup(func() {
		cancel()
		if _, ok := state.wait(runCleanupTimeout); !ok {
			t.Errorf("run() cleanup exceeded %v", runCleanupTimeout)
		}
	})
}

func (s *runState) wait(timeout time.Duration) (error, bool) {
	select {
	case <-s.done:
		return s.result(), true
	case <-time.After(timeout):
		return nil, false
	}
}

func (s *runState) result() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (b *synchronizedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *synchronizedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func waitForListenAddress(t *testing.T, logs *synchronizedBuffer, state *runState) string {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	const marker = "warden listening on "
	for time.Now().Before(deadline) {
		select {
		case <-state.done:
			t.Fatalf("run() exited before listening: %v", state.result())
		default:
		}
		got := logs.String()
		if start := strings.Index(got, marker); start >= 0 {
			rest := got[start+len(marker):]
			if address, _, ok := strings.Cut(rest, " "); ok {
				return address
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("listen log not observed: %q", logs.String())
	return ""
}

func waitForHTTPStatus(t *testing.T, client *http.Client, endpoint string, want int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		resp, err := client.Get(endpoint)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == want {
				return
			}
			lastErr = fmt.Errorf("status %d", resp.StatusCode)
		} else {
			lastErr = err
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("GET %s did not return %d: %v", endpoint, want, lastErr)
}

func gitIgnored(t *testing.T, path string) bool {
	t.Helper()
	cmd := exec.Command("git", "check-ignore", "--no-index", "-q", "--", path)
	cmd.Dir = filepath.Join("..", "..")
	err := cmd.Run()
	if err == nil {
		return true
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false
	}
	t.Fatalf("git check-ignore %q: %v", path, err)
	return false
}

// cookieJar is a minimal http.CookieJar for tests.
type cookieJar struct {
	mu sync.Mutex
	m  map[string][]*http.Cookie
}

func (j *cookieJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.m[u.Host] = append([]*http.Cookie(nil), cookies...)
}

func (j *cookieJar) Cookies(u *url.URL) []*http.Cookie {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]*http.Cookie(nil), j.m[u.Host]...)
}

func (j *cookieJar) cookies(base string) []*http.Cookie {
	j.mu.Lock()
	defer j.mu.Unlock()
	host := strings.TrimPrefix(base, "http://")
	host = strings.TrimPrefix(host, "https://")
	return j.m[host]
}
