package scheduler

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"sync"
	"time"
)

var (
	ErrInvalid = errors.New("scheduler: invalid argument")
	ErrStopped = errors.New("scheduler: stopped")
)

// Outcome is the handler result classification.
type Outcome int

const (
	// OutcomeDone: success or stale (missing/mismatch/conflict) — remove timer.
	OutcomeDone Outcome = iota
	// OutcomeRetry: operational failure — requeue with backoff on NextAttemptAt.
	OutcomeRetry
	// OutcomePermanent: config/programming failure — remove and log.
	OutcomePermanent
)

// Result carries an Outcome and optional cause for logging.
type Result struct {
	Outcome Outcome
	Err     error
}

func Done() Result { return Result{Outcome: OutcomeDone} }

func Retry(err error) Result { return Result{Outcome: OutcomeRetry, Err: err} }

func Permanent(err error) Result { return Result{Outcome: OutcomePermanent, Err: err} }

// Timer is a version-fenced permission to attempt an SLA breach transition.
type Timer struct {
	CaseID      string
	State       string
	CaseVersion int
	EnteredAt   time.Time
	Deadline    time.Time
	Target      string

	generation    uint64
	nextAttemptAt time.Time
	attempt       int
	saturations   int
	index         int // heap index; -1 when not in heap
}

// Handler runs off the dispatcher loop. It must be safe for concurrent calls
// up to the worker pool size. ctx is canceled when the scheduler stops. A Handler
// must not synchronously call Scheduler.Stop, because Stop waits for all in-flight
// handlers, including its caller. A Handler may initiate Stop from another goroutine.
type Handler func(ctx context.Context, t Timer) Result

// WaitTimer is a cancelable sleeper (typically *time.Timer).
type WaitTimer interface {
	C() <-chan time.Time
	Stop() bool
	Reset(d time.Duration) bool
}

// NewWaitTimer constructs a WaitTimer for duration d.
type NewWaitTimer func(d time.Duration) WaitTimer

type stdWaitTimer struct {
	t *time.Timer
}

func (w *stdWaitTimer) C() <-chan time.Time { return w.t.C }
func (w *stdWaitTimer) Stop() bool          { return w.t.Stop() }
func (w *stdWaitTimer) Reset(d time.Duration) bool {
	if !w.t.Stop() {
		select {
		case <-w.t.C:
		default:
		}
	}
	return w.t.Reset(d)
}

func defaultNewWaitTimer(d time.Duration) WaitTimer {
	return &stdWaitTimer{t: time.NewTimer(d)}
}

// Clock provides the current time (injectable for tests).
type Clock func() time.Time

type Options struct {
	Handler      Handler
	Clock        Clock
	NewWaitTimer NewWaitTimer
	QueueSize    int           // worker queue capacity; default 16
	Workers      int           // default 1
	MinBackoff   time.Duration // default 100ms
	MaxBackoff   time.Duration // default 30s
	Logger       *log.Logger
}

// Scheduler is a single-dispatcher, bounded-worker SLA timer runtime.
type Scheduler struct {
	handler    Handler
	clock      Clock
	newWait    NewWaitTimer
	minBackoff time.Duration
	maxBackoff time.Duration
	log        *log.Logger
	queueSize  int
	workers    int

	mu        sync.Mutex
	timers    map[string]*Timer // caseID → active timer
	heap      timerHeap
	wake      chan struct{}
	jobs      chan job
	running   bool
	stopping  bool
	stopped   bool // Arm rejected once stop begins
	gen       uint64
	runCtx    context.Context
	runCancel context.CancelFunc
	stopCh    chan struct{}

	wg       sync.WaitGroup
	workerWg sync.WaitGroup

	stopOnce sync.Once
	stopDone chan struct{}
}

type job struct {
	timer Timer
}

func New(opts Options) (*Scheduler, error) {
	if opts.Handler == nil {
		return nil, fmt.Errorf("%w: handler required", ErrInvalid)
	}
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.NewWaitTimer == nil {
		opts.NewWaitTimer = defaultNewWaitTimer
	}
	if opts.QueueSize < 0 || opts.Workers < 0 || opts.MinBackoff < 0 || opts.MaxBackoff < 0 {
		return nil, fmt.Errorf("%w: queue size, workers, and backoffs must be >= 0", ErrInvalid)
	}
	if opts.QueueSize == 0 {
		opts.QueueSize = 16
	}
	if opts.Workers == 0 {
		opts.Workers = 1
	}
	if opts.MinBackoff == 0 {
		opts.MinBackoff = 100 * time.Millisecond
	}
	if opts.MaxBackoff == 0 {
		opts.MaxBackoff = 30 * time.Second
	}
	if opts.MinBackoff > opts.MaxBackoff {
		return nil, fmt.Errorf("%w: MinBackoff must be <= MaxBackoff", ErrInvalid)
	}
	if opts.Logger == nil {
		opts.Logger = log.New(io.Discard, "", 0)
	}
	return &Scheduler{
		handler:    opts.Handler,
		clock:      opts.Clock,
		newWait:    opts.NewWaitTimer,
		minBackoff: opts.MinBackoff,
		maxBackoff: opts.MaxBackoff,
		log:        opts.Logger,
		queueSize:  opts.QueueSize,
		workers:    opts.Workers,
		timers:     make(map[string]*Timer),
		wake:       make(chan struct{}, 1),
		stopCh:     make(chan struct{}),
		stopDone:   make(chan struct{}),
	}, nil
}

// Arm replaces any existing timer for the case. Allowed before Start; rejected after Stop begins.
func (s *Scheduler) Arm(t Timer) error {
	if t.CaseID == "" || t.State == "" || t.Target == "" || t.CaseVersion < 1 {
		return fmt.Errorf("%w: incomplete timer", ErrInvalid)
	}
	if t.Deadline.IsZero() {
		return fmt.Errorf("%w: deadline required", ErrInvalid)
	}

	now := s.clock()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return ErrStopped
	}

	s.gen++
	gen := s.gen
	next := t.Deadline
	if next.Before(now) {
		next = now
	}
	item := &Timer{
		CaseID:        t.CaseID,
		State:         t.State,
		CaseVersion:   t.CaseVersion,
		EnteredAt:     t.EnteredAt,
		Deadline:      t.Deadline,
		Target:        t.Target,
		generation:    gen,
		nextAttemptAt: next,
		attempt:       0,
		index:         -1,
	}
	if old, ok := s.timers[t.CaseID]; ok {
		old.generation = 0 // invalidate queued work
		s.removeFromHeapLocked(old)
	}
	s.timers[t.CaseID] = item
	heap.Push(&s.heap, item)
	s.signalWakeLocked()
	return nil
}

// Cancel removes the timer for caseID. No-op if absent or after Stop begins.
func (s *Scheduler) Cancel(caseID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	old, ok := s.timers[caseID]
	if !ok {
		return
	}
	old.generation = 0
	s.removeFromHeapLocked(old)
	delete(s.timers, caseID)
	s.signalWakeLocked()
}

// Start begins dispatching and workers. Idempotent. Safe after failed engine/rebuild
// because New does not start goroutines.
func (s *Scheduler) Start() {
	s.mu.Lock()
	if s.stopped || s.running {
		s.mu.Unlock()
		return
	}
	s.running = true
	s.runCtx, s.runCancel = context.WithCancel(context.Background())
	s.jobs = make(chan job, s.queueSize)
	for i := 0; i < s.workers; i++ {
		s.workerWg.Add(1)
		go s.worker()
	}
	s.wg.Add(1)
	s.mu.Unlock()
	go s.loop()
}

// Stop cancels the run context, stops dispatching, discards queued work, and waits
// for in-flight handlers (bounded by ctx). Idempotent: every caller waits on the
// same completion signal (or their own context). A Handler must not call Stop
// synchronously; it may initiate Stop from another goroutine.
func (s *Scheduler) Stop(ctx context.Context) error {
	s.stopOnce.Do(func() {
		s.mu.Lock()
		s.stopped = true
		s.stopping = true
		running := s.running
		cancel := s.runCancel
		s.mu.Unlock()

		if cancel != nil {
			cancel()
		}
		if running {
			close(s.stopCh)
		}

		go func() {
			defer close(s.stopDone)
			if !running {
				return
			}
			s.wg.Wait()
			close(s.jobs)
			s.workerWg.Wait()
		}()
	})

	select {
	case <-s.stopDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Scheduler) signalWakeLocked() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Scheduler) removeFromHeapLocked(t *Timer) {
	if t == nil || t.index < 0 {
		return
	}
	heap.Remove(&s.heap, t.index)
}

func (s *Scheduler) loop() {
	defer s.wg.Done()
	var wt WaitTimer
	defer func() {
		if wt != nil {
			wt.Stop()
		}
	}()

	for {
		s.mu.Lock()
		if s.stopped {
			s.running = false
			s.mu.Unlock()
			return
		}
		var nextAttempt time.Time
		hasNext := false
		if len(s.heap) > 0 {
			nextAttempt = s.heap[0].nextAttemptAt
			hasNext = true
		}
		s.mu.Unlock()

		wait := time.Hour
		if hasNext {
			wait = nextAttempt.Sub(s.clock())
			if wait < 0 {
				wait = 0
			}
		}

		if wt == nil {
			wt = s.newWait(wait)
		} else {
			wt.Reset(wait)
		}

		select {
		case <-s.stopCh:
			return
		case <-s.wake:
			continue
		case <-wt.C():
			s.dispatchDue()
		}
	}
}

func (s *Scheduler) dispatchDue() {
	now := s.clock()
	for {
		s.mu.Lock()
		if s.stopped || len(s.heap) == 0 {
			s.mu.Unlock()
			return
		}
		top := s.heap[0]
		if top.nextAttemptAt.After(now) {
			s.mu.Unlock()
			return
		}
		heap.Pop(&s.heap)
		jobTimer := *top
		s.mu.Unlock()

		select {
		case s.jobs <- job{timer: jobTimer}:
		default:
			// Queue full: keep tracked, retry soon without dropping.
			retryAt := s.clock().Add(s.minBackoff)
			deadlineLag := now.Sub(jobTimer.Deadline)
			if deadlineLag < 0 {
				deadlineLag = 0
			}
			var saturation int
			shouldLog := false
			s.mu.Lock()
			cur, ok := s.timers[jobTimer.CaseID]
			if ok && cur.generation == jobTimer.generation {
				cur.saturations++
				saturation = cur.saturations
				shouldLog = shouldLogRetry(saturation)
				cur.nextAttemptAt = retryAt
				heap.Push(&s.heap, cur)
				s.signalWakeLocked()
			}
			s.mu.Unlock()
			if shouldLog {
				s.log.Printf("scheduler: worker queue saturated capacity=%d case=%s deadline_lag=%s saturation=%d",
					cap(s.jobs), jobTimer.CaseID, deadlineLag, saturation)
			}
			return
		}
	}
}

func (s *Scheduler) worker() {
	defer s.workerWg.Done()
	for {
		select {
		case <-s.runCtx.Done():
			return
		case j, ok := <-s.jobs:
			if !ok {
				return
			}
			s.mu.Lock()
			if s.stopping {
				s.mu.Unlock()
				continue
			}
			cur, ok := s.timers[j.timer.CaseID]
			if !ok || cur.generation != j.timer.generation {
				s.mu.Unlock()
				continue
			}
			t := *cur
			runCtx := s.runCtx
			s.mu.Unlock()

			result := s.handler(runCtx, t)

			var logFn func()
			s.mu.Lock()
			cur, ok = s.timers[t.CaseID]
			if !ok || cur.generation != t.generation || s.stopping {
				s.mu.Unlock()
				continue
			}
			switch result.Outcome {
			case OutcomeDone:
				delete(s.timers, t.CaseID)
			case OutcomePermanent:
				caseID, state, target, version, cause := t.CaseID, t.State, t.Target, t.CaseVersion, result.Err
				delete(s.timers, t.CaseID)
				logFn = func() {
					s.log.Printf("scheduler: permanent breach failure case=%s state=%s target=%s version=%d: %v",
						caseID, state, target, version, cause)
				}
			case OutcomeRetry:
				cur.attempt++
				attempt := cur.attempt
				caseID, state, target, version, cause := t.CaseID, t.State, t.Target, t.CaseVersion, result.Err
				shouldLog := shouldLogRetry(attempt)
				backoff := s.backoff(attempt)
				s.mu.Unlock()
				nextAt := s.clock().Add(backoff)
				s.mu.Lock()
				cur, ok = s.timers[t.CaseID]
				if !ok || cur.generation != t.generation || s.stopping {
					break
				}
				cur.nextAttemptAt = nextAt
				heap.Push(&s.heap, cur)
				s.signalWakeLocked()
				if shouldLog {
					logFn = func() {
						s.log.Printf("scheduler: retry breach case=%s state=%s target=%s version=%d attempt=%d: %v",
							caseID, state, target, version, attempt, cause)
					}
				}
			default:
				caseID, outcome, cause := t.CaseID, result.Outcome, result.Err
				delete(s.timers, t.CaseID)
				logFn = func() {
					s.log.Printf("scheduler: unknown outcome %d case=%s: %v", outcome, caseID, cause)
				}
			}
			s.mu.Unlock()
			if logFn != nil {
				logFn()
			}
		}
	}
}

func shouldLogRetry(attempt int) bool {
	if attempt <= 3 {
		return true
	}
	// Powers of two thereafter.
	return attempt&(attempt-1) == 0
}

func (s *Scheduler) backoff(attempt int) time.Duration {
	d := s.minBackoff
	for i := 1; i < attempt; i++ {
		if d >= s.maxBackoff/2 {
			return s.maxBackoff
		}
		d *= 2
	}
	if d > s.maxBackoff {
		return s.maxBackoff
	}
	return d
}

// timerHeap orders by nextAttemptAt, then CaseID, then Target.
type timerHeap []*Timer

func (h timerHeap) Len() int { return len(h) }
func (h timerHeap) Less(i, j int) bool {
	if !h[i].nextAttemptAt.Equal(h[j].nextAttemptAt) {
		return h[i].nextAttemptAt.Before(h[j].nextAttemptAt)
	}
	if h[i].CaseID != h[j].CaseID {
		return h[i].CaseID < h[j].CaseID
	}
	return h[i].Target < h[j].Target
}
func (h timerHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index = i
	h[j].index = j
}
func (h *timerHeap) Push(x any) {
	t := x.(*Timer)
	t.index = len(*h)
	*h = append(*h, t)
}
func (h *timerHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	old[n-1] = nil
	*h = old[:n-1]
	item.index = -1
	return item
}
