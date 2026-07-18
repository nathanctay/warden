package auth

import (
	"sync"
	"time"
)

// ThrottleConfig bounds login attempts by username and client address.
type ThrottleConfig struct {
	MaxAttempts int
	Window      time.Duration
	MaxEntries  int
	IdleTTL     time.Duration
	now         func() time.Time
}

func defaultThrottleConfig(now func() time.Time) ThrottleConfig {
	return ThrottleConfig{
		MaxAttempts: 10,
		Window:      time.Minute,
		MaxEntries:  4096,
		IdleTTL:     15 * time.Minute,
		now:         now,
	}
}

type throttleBucket struct {
	failures []time.Time
	inflight int
	lastSeen time.Time
}

type loginThrottle struct {
	mu     sync.Mutex
	byUser map[string]*throttleBucket
	byAddr map[string]*throttleBucket
	cfg    ThrottleConfig
}

func newLoginThrottle(cfg ThrottleConfig) *loginThrottle {
	if cfg.now == nil {
		cfg.now = time.Now
	}
	if cfg.MaxAttempts < 1 {
		cfg.MaxAttempts = 10
	}
	if cfg.Window <= 0 {
		cfg.Window = time.Minute
	}
	if cfg.MaxEntries < 1 {
		cfg.MaxEntries = 4096
	}
	if cfg.IdleTTL <= 0 {
		cfg.IdleTTL = 15 * time.Minute
	}
	return &loginThrottle{
		byUser: make(map[string]*throttleBucket),
		byAddr: make(map[string]*throttleBucket),
		cfg:    cfg,
	}
}

// admit reserves an attempt slot for username and addr. Callers must later
// invoke failure, success, or release exactly once for the same keys.
func (t *loginThrottle) admit(username, addr string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.cfg.now()
	t.expireIdleLocked(now)
	if !t.canAdmitLocked(t.byUser, username, now) {
		return false
	}
	if !t.canAdmitLocked(t.byAddr, addr, now) {
		return false
	}
	t.reserveLocked(t.byUser, username, now)
	t.reserveLocked(t.byAddr, addr, now)
	t.evictIfNeededLocked()
	return true
}

func (t *loginThrottle) release(username, addr string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.unreserveLocked(t.byUser, username)
	t.unreserveLocked(t.byAddr, addr)
}

func (t *loginThrottle) failure(username, addr string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.cfg.now()
	t.unreserveLocked(t.byUser, username)
	t.unreserveLocked(t.byAddr, addr)
	t.recordLocked(t.byUser, username, now)
	t.recordLocked(t.byAddr, addr, now)
	t.expireIdleLocked(now)
	t.evictIfNeededLocked()
}

func (t *loginThrottle) success(username, addr string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.unreserveLocked(t.byUser, username)
	t.unreserveLocked(t.byAddr, addr)
	delete(t.byUser, username)
	now := t.cfg.now()
	if b := t.byAddr[addr]; b != nil {
		b.lastSeen = now
		t.pruneBucket(b, now)
	}
}

func (t *loginThrottle) canAdmitLocked(m map[string]*throttleBucket, key string, now time.Time) bool {
	if key == "" {
		return true
	}
	b := m[key]
	if b == nil {
		return true
	}
	t.pruneBucket(b, now)
	b.lastSeen = now
	return len(b.failures)+b.inflight < t.cfg.MaxAttempts
}

func (t *loginThrottle) reserveLocked(m map[string]*throttleBucket, key string, now time.Time) {
	if key == "" {
		return
	}
	b := m[key]
	if b == nil {
		b = &throttleBucket{}
		m[key] = b
	}
	b.inflight++
	b.lastSeen = now
}

func (t *loginThrottle) unreserveLocked(m map[string]*throttleBucket, key string) {
	if key == "" {
		return
	}
	b := m[key]
	if b == nil || b.inflight == 0 {
		return
	}
	b.inflight--
}

func (t *loginThrottle) recordLocked(m map[string]*throttleBucket, key string, now time.Time) {
	if key == "" {
		return
	}
	b := m[key]
	if b == nil {
		b = &throttleBucket{}
		m[key] = b
	}
	b.failures = append(b.failures, now)
	b.lastSeen = now
	t.pruneBucket(b, now)
}

func (t *loginThrottle) pruneBucket(b *throttleBucket, now time.Time) {
	cut := now.Add(-t.cfg.Window)
	i := 0
	for i < len(b.failures) && b.failures[i].Before(cut) {
		i++
	}
	if i > 0 {
		b.failures = append([]time.Time(nil), b.failures[i:]...)
	}
}

func (t *loginThrottle) expireIdleLocked(now time.Time) {
	cut := now.Add(-t.cfg.IdleTTL)
	for k, b := range t.byUser {
		if b.inflight == 0 && b.lastSeen.Before(cut) {
			delete(t.byUser, k)
		}
	}
	for k, b := range t.byAddr {
		if b.inflight == 0 && b.lastSeen.Before(cut) {
			delete(t.byAddr, k)
		}
	}
}

func (t *loginThrottle) evictIfNeededLocked() {
	for len(t.byUser)+len(t.byAddr) > t.cfg.MaxEntries {
		deleted := false
		if len(t.byUser) >= len(t.byAddr) {
			for k, b := range t.byUser {
				if b.inflight == 0 {
					delete(t.byUser, k)
					deleted = true
					break
				}
			}
		} else {
			for k, b := range t.byAddr {
				if b.inflight == 0 {
					delete(t.byAddr, k)
					deleted = true
					break
				}
			}
		}
		if !deleted {
			return
		}
	}
}
