package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Argon2Params controls Argon2id hashing. Production defaults follow OWASP-ish
// interactive guidance; tests inject cheap parameters.
type Argon2Params struct {
	Memory      uint32 // KiB
	Iterations  uint32
	Parallelism uint8
	SaltLength  uint32
	KeyLength   uint32
}

func DefaultArgon2Params() Argon2Params {
	// OWASP interactive baseline-ish: ~19 MiB, t=2, p=1.
	return Argon2Params{
		Memory:      19 * 1024,
		Iterations:  2,
		Parallelism: 1,
		SaltLength:  16,
		KeyLength:   32,
	}
}

func TestArgon2Params() Argon2Params {
	return Argon2Params{
		Memory:      8 * 1024, // 8 MiB — still valid Argon2, cheap enough for tests
		Iterations:  1,
		Parallelism: 1,
		SaltLength:  16,
		KeyLength:   32,
	}
}

const (
	maxArgonMemoryKiB = 256 * 1024 // 256 MiB hard cap before allocate
	maxArgonIter      = 10
	maxArgonParallel  = 8
	maxArgonSaltLen   = 64
	maxArgonKeyLen    = 64
	minArgonMemory    = 8 * 1024
	minArgonIter      = 1
	minArgonParallel  = 1
	minArgonSaltLen   = 8
	minArgonKeyLen    = 16
)

type passwordHasher struct {
	params Argon2Params
	sem    chan struct{}
}

func newPasswordHasher(params Argon2Params, maxConcurrent int) (*passwordHasher, error) {
	if err := validateArgon2Params(params); err != nil {
		return nil, err
	}
	if maxConcurrent < 1 {
		maxConcurrent = 1
	}
	return &passwordHasher{
		params: params,
		sem:    make(chan struct{}, maxConcurrent),
	}, nil
}

func validateArgon2Params(p Argon2Params) error {
	if p.Memory < minArgonMemory || p.Memory > maxArgonMemoryKiB {
		return fmt.Errorf("%w: argon2 memory out of range", ErrInvalid)
	}
	if p.Iterations < minArgonIter || p.Iterations > maxArgonIter {
		return fmt.Errorf("%w: argon2 iterations out of range", ErrInvalid)
	}
	if p.Parallelism < minArgonParallel || p.Parallelism > maxArgonParallel {
		return fmt.Errorf("%w: argon2 parallelism out of range", ErrInvalid)
	}
	if p.SaltLength < minArgonSaltLen || p.SaltLength > maxArgonSaltLen {
		return fmt.Errorf("%w: argon2 salt length out of range", ErrInvalid)
	}
	if p.KeyLength < minArgonKeyLen || p.KeyLength > maxArgonKeyLen {
		return fmt.Errorf("%w: argon2 key length out of range", ErrInvalid)
	}
	return nil
}

func (h *passwordHasher) hash(ctx context.Context, password string) (string, error) {
	if len(password) < MinPasswordLen || len(password) > MaxPasswordLen {
		return "", fmt.Errorf("%w: password length", ErrInvalid)
	}
	salt := make([]byte, h.params.SaltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: salt: %w", err)
	}
	key, err := h.derive(ctx, password, salt, h.params)
	if err != nil {
		return "", err
	}
	return encodePHC(h.params, salt, key), nil
}

func (h *passwordHasher) verify(ctx context.Context, encoded, password string) error {
	if len(password) == 0 || len(password) > MaxPasswordLen {
		return ErrInvalidCredentials
	}
	params, salt, want, err := decodePHC(encoded)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrStoredHash, err)
	}
	got, err := h.derive(ctx, password, salt, params)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return ErrInvalidCredentials
	}
	return nil
}

func (h *passwordHasher) derive(ctx context.Context, password string, salt []byte, params Argon2Params) ([]byte, error) {
	if err := validateArgon2Params(params); err != nil {
		return nil, err
	}
	select {
	case h.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-h.sem }()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return argon2.IDKey([]byte(password), salt, params.Iterations, params.Memory, params.Parallelism, params.KeyLength), nil
}

// burn performs an Argon2id derivation with this hasher's parameters so missing
// users incur work comparable to a password verify.
func (h *passwordHasher) burn(ctx context.Context, password string) {
	if len(password) > MaxPasswordLen {
		password = password[:MaxPasswordLen]
	}
	salt := make([]byte, h.params.SaltLength)
	_, _ = h.derive(ctx, password, salt, h.params)
}

func encodePHC(p Argon2Params, salt, key []byte) string {
	return fmt.Sprintf(
		"$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		p.Memory,
		p.Iterations,
		p.Parallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	)
}

func decodePHC(encoded string) (Argon2Params, []byte, []byte, error) {
	parts := strings.Split(encoded, "$")
	// "", "argon2id", "v=19", "m=...,t=...,p=...", salt, hash
	if len(parts) != 6 || parts[1] != "argon2id" {
		return Argon2Params{}, nil, nil, fmt.Errorf("%w: phc format", ErrInvalid)
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return Argon2Params{}, nil, nil, fmt.Errorf("%w: phc version", ErrInvalid)
	}
	var p Argon2Params
	for _, kv := range strings.Split(parts[3], ",") {
		name, val, ok := strings.Cut(kv, "=")
		if !ok {
			return Argon2Params{}, nil, nil, fmt.Errorf("%w: phc params", ErrInvalid)
		}
		n, err := strconv.ParseUint(val, 10, 32)
		if err != nil {
			return Argon2Params{}, nil, nil, fmt.Errorf("%w: phc params", ErrInvalid)
		}
		switch name {
		case "m":
			p.Memory = uint32(n)
		case "t":
			p.Iterations = uint32(n)
		case "p":
			if n > 255 {
				return Argon2Params{}, nil, nil, fmt.Errorf("%w: phc params", ErrInvalid)
			}
			p.Parallelism = uint8(n)
		default:
			return Argon2Params{}, nil, nil, fmt.Errorf("%w: phc params", ErrInvalid)
		}
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return Argon2Params{}, nil, nil, fmt.Errorf("%w: phc salt", ErrInvalid)
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return Argon2Params{}, nil, nil, fmt.Errorf("%w: phc hash", ErrInvalid)
	}
	p.SaltLength = uint32(len(salt))
	p.KeyLength = uint32(len(key))
	if err := validateArgon2Params(p); err != nil {
		return Argon2Params{}, nil, nil, err
	}
	return p, salt, key, nil
}
