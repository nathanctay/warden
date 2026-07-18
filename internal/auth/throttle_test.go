package auth

import (
	"testing"
	"time"
)

func TestThrottleAdmitBoundsInFlight(t *testing.T) {
	th := newLoginThrottle(ThrottleConfig{
		MaxAttempts: 3,
		Window:      time.Minute,
		MaxEntries:  64,
		IdleTTL:     time.Minute,
		now:         time.Now,
	})
	if !th.admit("u", "1.2.3.4") || !th.admit("u", "1.2.3.4") || !th.admit("u", "1.2.3.4") {
		t.Fatal("expected first three admits")
	}
	if th.admit("u", "1.2.3.4") {
		t.Fatal("fourth admit should fail while three are in-flight")
	}
	th.mu.Lock()
	got := 0
	if b := th.byUser["u"]; b != nil {
		got = b.inflight
	}
	th.mu.Unlock()
	if got != 3 {
		t.Fatalf("inflight=%d, want 3", got)
	}
	th.release("u", "1.2.3.4")
	if !th.admit("u", "1.2.3.4") {
		t.Fatal("admit after release should succeed")
	}
	th.failure("u", "1.2.3.4")
	th.failure("u", "1.2.3.4")
	th.failure("u", "1.2.3.4")
	if th.admit("u", "1.2.3.4") {
		t.Fatal("admit after max failures should fail")
	}
}
