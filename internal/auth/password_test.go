package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestArgon2HashVerifyRoundTrip(t *testing.T) {
	h, err := newPasswordHasher(TestArgon2Params(), 1)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := h.hash(context.Background(), "hunter2-not-real")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(encoded, "$argon2id$") {
		t.Fatalf("encoded=%q", encoded)
	}
	if err := h.verify(context.Background(), encoded, "hunter2-not-real"); err != nil {
		t.Fatal(err)
	}
	if err := h.verify(context.Background(), encoded, "wrong-pass"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("got %v, want ErrInvalidCredentials", err)
	}
}

func TestDecodePHCRejectsOverCapMemory(t *testing.T) {
	raw := "$argon2id$v=19$m=9999999,t=1,p=1$AAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	_, _, _, err := decodePHC(raw)
	if err == nil {
		t.Fatal("expected error for oversized memory")
	}
}

func TestVerifyMalformedStoredHash(t *testing.T) {
	h, err := newPasswordHasher(TestArgon2Params(), 1)
	if err != nil {
		t.Fatal(err)
	}
	err = h.verify(context.Background(), "not-a-phc", "password1")
	if !errors.Is(err, ErrStoredHash) {
		t.Fatalf("got %v, want ErrStoredHash", err)
	}
}

func TestDeriveRespectsCanceledContext(t *testing.T) {
	h, err := newPasswordHasher(TestArgon2Params(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	// Occupy the single semaphore slot.
	h.sem <- struct{}{}
	cancel()
	_, err = h.derive(ctx, "password1", make([]byte, 16), h.params)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
	<-h.sem
}
