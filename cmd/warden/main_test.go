package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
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
		if err := checkListenAddr(addr, false, nil); err != nil {
			t.Fatalf("loopback %q rejected: %v", addr, err)
		}
	}
}

func TestCheckListenAddrRejectsAllInterfaceAddresses(t *testing.T) {
	for _, addr := range []string{":8080", "0.0.0.0:8080", "[::]:8080"} {
		if err := checkListenAddr(addr, false, nil); err == nil {
			t.Fatalf("all-interface address %q accepted without override", addr)
		}
	}
}

func TestCheckListenAddrAllowsExplicitRemoteOverride(t *testing.T) {
	for _, addr := range []string{":8080", "0.0.0.0:8080", "192.0.2.1:8080"} {
		if err := checkListenAddr(addr, true, nil); err != nil {
			t.Fatalf("remote override rejected %q: %v", addr, err)
		}
	}
}

func TestRemoteListenWarningUsesInjectedLogger(t *testing.T) {
	var logs bytes.Buffer
	logger := log.New(&logs, "", 0)
	if err := checkListenAddr(":8080", true, logger); err != nil {
		t.Fatal(err)
	}
	if got := logs.String(); !strings.Contains(got, "WARNING: listening on non-loopback address :8080") {
		t.Fatalf("warning log = %q", got)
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
	waitForHTTPStatus(t, client, "http://"+address+"/cases?limit=1", http.StatusOK)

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
	deadline := time.Now().Add(5 * time.Second)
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
	deadline := time.Now().Add(5 * time.Second)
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
