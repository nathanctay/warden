package scheduler_test

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathanctay/warden/internal/scheduler"
)

func TestArmFire(t *testing.T) {
	var fired atomic.Int32
	now := time.Now()
	s, err := scheduler.New(scheduler.Options{
		Clock: func() time.Time { return now },
		Handler: func(ctx context.Context, tim scheduler.Timer) scheduler.Result {
			fired.Add(1)
			return scheduler.Done()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Arm(scheduler.Timer{
		CaseID: "c1", State: "under_review", CaseVersion: 2,
		EnteredAt: now.Add(-time.Hour), Deadline: now.Add(-time.Second),
		Target: "escalated",
	}); err != nil {
		t.Fatal(err)
	}
	s.Start()
	defer stopSched(t, s)

	waitUntil(t, 2*time.Second, func() bool { return fired.Load() == 1 })
}

func TestCancelBeforeFire(t *testing.T) {
	var fired atomic.Int32
	now := time.Now()
	s, err := scheduler.New(scheduler.Options{
		Clock: func() time.Time { return now },
		Handler: func(ctx context.Context, tim scheduler.Timer) scheduler.Result {
			fired.Add(1)
			return scheduler.Done()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Arm(scheduler.Timer{
		CaseID: "c1", State: "s", CaseVersion: 1,
		EnteredAt: now, Deadline: now.Add(-time.Second), Target: "t",
	}); err != nil {
		t.Fatal(err)
	}
	s.Cancel("c1")
	s.Start()
	defer stopSched(t, s)
	time.Sleep(100 * time.Millisecond)
	if fired.Load() != 0 {
		t.Fatalf("fired=%d", fired.Load())
	}
}

func TestGenerationDiscardAfterReplace(t *testing.T) {
	var mu sync.Mutex
	var versions []int
	started := make(chan struct{})
	release := make(chan struct{})

	s, err := scheduler.New(scheduler.Options{
		QueueSize: 1,
		Workers:   1,
		Handler: func(ctx context.Context, tim scheduler.Timer) scheduler.Result {
			mu.Lock()
			versions = append(versions, tim.CaseVersion)
			mu.Unlock()
			if tim.CaseVersion == 1 {
				close(started)
				<-release
			}
			return scheduler.Done()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := s.Arm(scheduler.Timer{
		CaseID: "c1", State: "s", CaseVersion: 1,
		EnteredAt: now, Deadline: now.Add(-time.Second), Target: "t",
	}); err != nil {
		t.Fatal(err)
	}
	s.Start()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not start")
	}
	// Replace while first handler runs — queued/new work for gen1 must not re-fire.
	if err := s.Arm(scheduler.Timer{
		CaseID: "c1", State: "s", CaseVersion: 2,
		EnteredAt: now, Deadline: now.Add(time.Hour), Target: "t",
	}); err != nil {
		t.Fatal(err)
	}
	close(release)
	stopSched(t, s)

	mu.Lock()
	defer mu.Unlock()
	if len(versions) != 1 || versions[0] != 1 {
		t.Fatalf("versions=%v", versions)
	}
}

func TestRetryUsesNextAttemptAt(t *testing.T) {
	var attempts atomic.Int32
	now := time.Now()
	var mu sync.Mutex
	clockNow := now
	s, err := scheduler.New(scheduler.Options{
		Clock: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return clockNow
		},
		Handler: func(ctx context.Context, tim scheduler.Timer) scheduler.Result {
			n := attempts.Add(1)
			if n < 3 {
				return scheduler.Retry(errors.New("transient"))
			}
			return scheduler.Done()
		},
		MinBackoff: 5 * time.Millisecond,
		MaxBackoff: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Arm(scheduler.Timer{
		CaseID: "c1", State: "s", CaseVersion: 1,
		EnteredAt: now, Deadline: now.Add(-time.Second), Target: "t",
	}); err != nil {
		t.Fatal(err)
	}
	s.Start()
	defer stopSched(t, s)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if attempts.Load() >= 3 {
			return
		}
		mu.Lock()
		clockNow = clockNow.Add(10 * time.Millisecond)
		mu.Unlock()
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("attempts=%d", attempts.Load())
}

func TestQueueSaturationKeepsTimerAndRateLimitsDiagnostic(t *testing.T) {
	now := time.Date(2026, time.July, 17, 12, 0, 0, 0, time.UTC)
	var clockNanos atomic.Int64
	clockNanos.Store(now.UnixNano())
	clock := func() time.Time { return time.Unix(0, clockNanos.Load()) }

	waiter := &controlledWait{
		ch:     make(chan time.Time),
		resets: make(chan time.Duration),
	}
	waitCreated := make(chan struct{})
	blockedStarted := make(chan struct{})
	queuedStarted := make(chan struct{})
	saturatedStarted := make(chan struct{})
	releaseBlocked := make(chan struct{})
	var logs lockedBuffer

	s, err := scheduler.New(scheduler.Options{
		Clock:     clock,
		QueueSize: 1,
		Workers:   1,
		NewWaitTimer: func(time.Duration) scheduler.WaitTimer {
			close(waitCreated)
			return waiter
		},
		Handler: func(_ context.Context, tim scheduler.Timer) scheduler.Result {
			switch tim.CaseID {
			case "blocked":
				close(blockedStarted)
				<-releaseBlocked
			case "queued":
				close(queuedStarted)
			case "saturated":
				close(saturatedStarted)
			}
			return scheduler.Done()
		},
		MinBackoff: time.Second,
		Logger:     log.New(&logs, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Arm(scheduler.Timer{
		CaseID: "blocked", State: "s", CaseVersion: 1,
		EnteredAt: now, Deadline: now.Add(-time.Second), Target: "t",
	}); err != nil {
		t.Fatal(err)
	}
	s.Start()
	awaitSignal(t, waitCreated, "wait timer creation")
	awaitReset(t, waiter)
	fireWait(t, waiter, clock())
	awaitReset(t, waiter)
	awaitSignal(t, blockedStarted, "blocked handler start")

	if err := s.Arm(scheduler.Timer{
		CaseID: "queued", State: "s", CaseVersion: 1,
		EnteredAt: now, Deadline: now.Add(-time.Second), Target: "t",
	}); err != nil {
		t.Fatal(err)
	}
	awaitReset(t, waiter)
	fireWait(t, waiter, clock())
	awaitReset(t, waiter)

	if err := s.Arm(scheduler.Timer{
		CaseID: "saturated", State: "s", CaseVersion: 1,
		EnteredAt: now, Deadline: now.Add(-time.Second), Target: "t",
	}); err != nil {
		t.Fatal(err)
	}
	awaitReset(t, waiter)

	for attempt := 1; attempt <= 10; attempt++ {
		if attempt > 1 {
			clockNanos.Add(int64(time.Second))
		}
		fireWait(t, waiter, clock())
		awaitReset(t, waiter)
		awaitReset(t, waiter)
	}

	close(releaseBlocked)
	awaitSignal(t, queuedStarted, "queued handler start")
	clockNanos.Add(int64(time.Second))
	fireWait(t, waiter, clock())
	awaitReset(t, waiter)
	awaitSignal(t, saturatedStarted, "saturated handler start")
	stopSched(t, s)

	got := logs.String()
	if count := strings.Count(got, "scheduler: worker queue saturated"); count != 5 {
		t.Fatalf("saturation diagnostic count = %d, want 5; logs=%q", count, got)
	}
	for _, want := range []string{
		"capacity=1",
		"case=saturated",
		"deadline_lag=1s",
		"saturation=1",
		"saturation=2",
		"saturation=3",
		"saturation=4",
		"saturation=8",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("saturation logs = %q, want %q", got, want)
		}
	}
	if strings.Contains(got, "deadline_lag=-") {
		t.Fatalf("saturation logs contain negative deadline lag: %q", got)
	}
}

func TestEqualDeadlineOrder(t *testing.T) {
	var mu sync.Mutex
	var order []string
	now := time.Now()
	s, err := scheduler.New(scheduler.Options{
		Clock: func() time.Time { return now },
		Handler: func(ctx context.Context, tim scheduler.Timer) scheduler.Result {
			mu.Lock()
			order = append(order, tim.CaseID)
			mu.Unlock()
			return scheduler.Done()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	deadline := now.Add(-time.Second)
	if err := s.Arm(scheduler.Timer{CaseID: "b", State: "s", CaseVersion: 1, EnteredAt: now, Deadline: deadline, Target: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Arm(scheduler.Timer{CaseID: "a", State: "s", CaseVersion: 1, EnteredAt: now, Deadline: deadline, Target: "t"}); err != nil {
		t.Fatal(err)
	}
	s.Start()
	waitUntil(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(order) == 2
	})
	stopSched(t, s)
	mu.Lock()
	defer mu.Unlock()
	if order[0] != "a" || order[1] != "b" {
		t.Fatalf("order=%v, want a then b", order)
	}
}

func TestStopCancelsHandlerContext(t *testing.T) {
	started := make(chan struct{})
	var sawCancel atomic.Bool
	s, err := scheduler.New(scheduler.Options{
		Handler: func(ctx context.Context, tim scheduler.Timer) scheduler.Result {
			close(started)
			<-ctx.Done()
			sawCancel.Store(true)
			return scheduler.Retry(ctx.Err())
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := s.Arm(scheduler.Timer{
		CaseID: "c1", State: "s", CaseVersion: 1,
		EnteredAt: now, Deadline: now.Add(-time.Second), Target: "t",
	}); err != nil {
		t.Fatal(err)
	}
	s.Start()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("handler not started")
	}
	stopSched(t, s)
	if !sawCancel.Load() {
		t.Fatal("handler context was not canceled")
	}
}

func TestStopIdempotentAfterTimeout(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	s, err := scheduler.New(scheduler.Options{
		Handler: func(ctx context.Context, tim scheduler.Timer) scheduler.Result {
			close(started)
			<-release
			return scheduler.Done()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := s.Arm(scheduler.Timer{
		CaseID: "c1", State: "s", CaseVersion: 1,
		EnteredAt: now, Deadline: now.Add(-time.Second), Target: "t",
	}); err != nil {
		t.Fatal(err)
	}
	s.Start()
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	err = s.Stop(ctx)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first stop: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		done <- s.Stop(ctx)
	}()
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("second stop: %v", err)
	}
}

func TestArmAfterStop(t *testing.T) {
	s, err := scheduler.New(scheduler.Options{
		Handler: func(context.Context, scheduler.Timer) scheduler.Result {
			return scheduler.Done()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	stopSched(t, s)
	err = s.Arm(scheduler.Timer{
		CaseID: "c", State: "s", CaseVersion: 1,
		EnteredAt: time.Now(), Deadline: time.Now(), Target: "t",
	})
	if !errors.Is(err, scheduler.ErrStopped) {
		t.Fatalf("got %v", err)
	}
}

func TestNewDoesNotLeakWorkersWithoutStart(t *testing.T) {
	s, err := scheduler.New(scheduler.Options{
		Handler: func(context.Context, scheduler.Timer) scheduler.Result {
			return scheduler.Done()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Stop without Start must complete immediately.
	stopSched(t, s)
}

func TestRetryAndPermanentDiagnosticsUseInjectedLogger(t *testing.T) {
	t.Run("retry", func(t *testing.T) {
		var logs lockedBuffer
		var attempts atomic.Int32
		s, err := scheduler.New(scheduler.Options{
			Handler: func(context.Context, scheduler.Timer) scheduler.Result {
				if attempts.Add(1) == 1 {
					return scheduler.Retry(errors.New("temporary backend failure"))
				}
				return scheduler.Done()
			},
			MinBackoff: time.Millisecond,
			MaxBackoff: time.Millisecond,
			Logger:     log.New(&logs, "", 0),
		})
		if err != nil {
			t.Fatal(err)
		}
		armDueTimer(t, s, "retry-case")
		s.Start()
		waitUntil(t, 2*time.Second, func() bool { return attempts.Load() >= 2 })
		stopSched(t, s)

		got := logs.String()
		if !strings.Contains(got, "scheduler: retry breach case=retry-case") ||
			!strings.Contains(got, "attempt=1: temporary backend failure") {
			t.Fatalf("retry log = %q, want timer context and cause", got)
		}
	})

	t.Run("permanent", func(t *testing.T) {
		var logs lockedBuffer
		s, err := scheduler.New(scheduler.Options{
			Handler: func(context.Context, scheduler.Timer) scheduler.Result {
				return scheduler.Permanent(errors.New("invalid pinned workflow"))
			},
			Logger: log.New(&logs, "", 0),
		})
		if err != nil {
			t.Fatal(err)
		}
		armDueTimer(t, s, "permanent-case")
		s.Start()
		waitUntil(t, 2*time.Second, func() bool {
			return strings.Contains(logs.String(), "scheduler: permanent breach failure case=permanent-case")
		})
		stopSched(t, s)

		if got := logs.String(); !strings.Contains(got, "invalid pinned workflow") {
			t.Fatalf("permanent log = %q, want cause", got)
		}
	})
}

func TestNilLoggerDoesNotUsePackageGlobalLogger(t *testing.T) {
	var globalLogs bytes.Buffer
	previousOutput := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&globalLogs)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousOutput)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	var attempts atomic.Int32
	s, err := scheduler.New(scheduler.Options{
		Handler: func(context.Context, scheduler.Timer) scheduler.Result {
			if attempts.Add(1) == 1 {
				return scheduler.Retry(errors.New("temporary backend failure"))
			}
			return scheduler.Done()
		},
		MinBackoff: time.Millisecond,
		MaxBackoff: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	armDueTimer(t, s, "nil-logger-case")
	s.Start()
	waitUntil(t, 2*time.Second, func() bool { return attempts.Load() >= 2 })
	stopSched(t, s)

	if got := globalLogs.String(); got != "" {
		t.Fatalf("package-global logger output = %q, want none", got)
	}
}

func armDueTimer(t *testing.T, s *scheduler.Scheduler, caseID string) {
	t.Helper()
	now := time.Now()
	if err := s.Arm(scheduler.Timer{
		CaseID: caseID, State: "under_review", CaseVersion: 2,
		EnteredAt: now.Add(-time.Hour), Deadline: now.Add(-time.Second), Target: "escalated",
	}); err != nil {
		t.Fatal(err)
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func stopSched(t *testing.T, s *scheduler.Scheduler) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.Stop(ctx); err != nil {
		t.Fatalf("stop: %v", err)
	}
}

func waitUntil(t *testing.T, d time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timeout")
}

func TestWaitTimerRetunesAndStops(t *testing.T) {
	now := time.Date(2026, time.July, 17, 12, 0, 0, 0, time.UTC)
	waiter := &controlledWait{
		ch:     make(chan time.Time),
		resets: make(chan time.Duration),
	}
	created := make(chan time.Duration, 1)
	s, err := scheduler.New(scheduler.Options{
		Clock: func() time.Time { return now },
		NewWaitTimer: func(d time.Duration) scheduler.WaitTimer {
			created <- d
			return waiter
		},
		Handler: func(context.Context, scheduler.Timer) scheduler.Result {
			return scheduler.Done()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Arm(scheduler.Timer{
		CaseID: "c1", State: "s", CaseVersion: 1,
		EnteredAt: now, Deadline: now.Add(time.Hour), Target: "t",
	}); err != nil {
		t.Fatal(err)
	}
	s.Start()
	select {
	case d := <-created:
		if d != time.Hour {
			t.Fatalf("initial wait = %v, want %v", d, time.Hour)
		}
	case <-time.After(time.Second):
		t.Fatal("WaitTimer not created")
	}
	if d := awaitReset(t, waiter); d != time.Hour {
		t.Fatalf("active timer reset = %v, want %v", d, time.Hour)
	}

	if err := s.Arm(scheduler.Timer{
		CaseID: "c1", State: "s", CaseVersion: 2,
		EnteredAt: now, Deadline: now.Add(-time.Second), Target: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if d := awaitReset(t, waiter); d != 0 {
		t.Fatalf("earlier re-arm reset = %v, want 0", d)
	}

	if err := s.Arm(scheduler.Timer{
		CaseID: "c1", State: "s", CaseVersion: 3,
		EnteredAt: now, Deadline: now.Add(2 * time.Hour), Target: "t",
	}); err != nil {
		t.Fatal(err)
	}
	if d := awaitReset(t, waiter); d != 2*time.Hour {
		t.Fatalf("later re-arm reset = %v, want %v", d, 2*time.Hour)
	}

	s.Cancel("c1")
	if d := awaitReset(t, waiter); d != time.Hour {
		t.Fatalf("active cancel reset = %v, want %v", d, time.Hour)
	}

	stopSched(t, s)
	if stops := waiter.stops.Load(); stops != 1 {
		t.Fatalf("controlled timer stops = %d, want 1", stops)
	}
}

type controlledWait struct {
	ch     chan time.Time
	resets chan time.Duration
	stops  atomic.Int32
}

func (c *controlledWait) C() <-chan time.Time { return c.ch }
func (c *controlledWait) Stop() bool {
	c.stops.Add(1)
	return true
}
func (c *controlledWait) Reset(d time.Duration) bool {
	c.resets <- d
	return true
}

func fireWait(t *testing.T, waiter *controlledWait, now time.Time) {
	t.Helper()
	select {
	case waiter.ch <- now:
	case <-time.After(time.Second):
		t.Fatal("scheduler did not wait on the controlled timer")
	}
}

func awaitReset(t *testing.T, waiter *controlledWait) time.Duration {
	t.Helper()
	select {
	case d := <-waiter.resets:
		return d
	case <-time.After(time.Second):
		t.Fatal("scheduler did not reset the controlled timer")
		return 0
	}
}

func awaitSignal(t *testing.T, signal <-chan struct{}, name string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for %s", name)
	}
}
