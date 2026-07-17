package scheduler_test

import (
	"context"
	"errors"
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
	_ = s.Arm(scheduler.Timer{
		CaseID: "c1", State: "s", CaseVersion: 1,
		EnteredAt: now, Deadline: now.Add(-time.Second), Target: "t",
	})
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
	_ = s.Arm(scheduler.Timer{
		CaseID: "c1", State: "s", CaseVersion: 1,
		EnteredAt: now, Deadline: now.Add(-time.Second), Target: "t",
	})
	s.Start()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not start")
	}
	// Replace while first handler runs — queued/new work for gen1 must not re-fire.
	_ = s.Arm(scheduler.Timer{
		CaseID: "c1", State: "s", CaseVersion: 2,
		EnteredAt: now, Deadline: now.Add(time.Hour), Target: "t",
	})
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
	_ = s.Arm(scheduler.Timer{
		CaseID: "c1", State: "s", CaseVersion: 1,
		EnteredAt: now, Deadline: now.Add(-time.Second), Target: "t",
	})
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

func TestQueueFullKeepsTimers(t *testing.T) {
	var fired atomic.Int32
	block := make(chan struct{})
	release := make(chan struct{})
	s, err := scheduler.New(scheduler.Options{
		QueueSize: 1,
		Workers:   1,
		Handler: func(ctx context.Context, tim scheduler.Timer) scheduler.Result {
			if fired.Add(1) == 1 {
				close(block)
				<-release
			}
			return scheduler.Done()
		},
		MinBackoff: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i := 1; i <= 3; i++ {
		id := string(rune('a' + i - 1))
		_ = s.Arm(scheduler.Timer{
			CaseID: id, State: "s", CaseVersion: 1,
			EnteredAt: now, Deadline: now.Add(-time.Second), Target: "t",
		})
	}
	s.Start()
	select {
	case <-block:
	case <-time.After(2 * time.Second):
		t.Fatal("blocked")
	}
	close(release)
	waitUntil(t, 2*time.Second, func() bool { return fired.Load() == 3 })
	stopSched(t, s)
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
	_ = s.Arm(scheduler.Timer{CaseID: "b", State: "s", CaseVersion: 1, EnteredAt: now, Deadline: deadline, Target: "t"})
	_ = s.Arm(scheduler.Timer{CaseID: "a", State: "s", CaseVersion: 1, EnteredAt: now, Deadline: deadline, Target: "t"})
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
	_ = s.Arm(scheduler.Timer{
		CaseID: "c1", State: "s", CaseVersion: 1,
		EnteredAt: now, Deadline: now.Add(-time.Second), Target: "t",
	})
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
	_ = s.Arm(scheduler.Timer{
		CaseID: "c1", State: "s", CaseVersion: 1,
		EnteredAt: now, Deadline: now.Add(-time.Second), Target: "t",
	})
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
