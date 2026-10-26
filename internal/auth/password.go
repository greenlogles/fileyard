// Package auth handles credentials, sessions, and invites.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Argon2 deliberately consumes memory. Bound concurrent work so a burst of
// otherwise valid login or public-share password checks cannot multiply that
// cost until a small homelab server is killed by the OOM manager.
var passwordWorkers = make(chan struct{}, max(1, min(runtime.GOMAXPROCS(0), 2)))

func acquirePasswordWorker(ctx context.Context) (func(), error) {
	select {
	case passwordWorkers <- struct{}{}:
		return func() { <-passwordWorkers }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

var (
	ErrInvalidHash    = errors.New("password hash is malformed")
	ErrWrongAlgorithm = errors.New("password hash uses an unsupported algorithm")
	ErrVersion        = errors.New("password hash uses an unsupported argon2 version")
)

// Params are the argon2id cost parameters. The defaults follow the OWASP
// recommendation of 19 MiB and 2 iterations, which is a deliberate compromise:
// a homelab box may be a small NUC, and a login that takes a second on the
// server also lets an attacker tie up a request goroutine cheaply.
type Params struct {
	Memory      uint32 // KiB
	Iterations  uint32
	Parallelism uint8
	SaltLength  uint32
	KeyLength   uint32
}

func DefaultParams() Params {
	p := Params{
		Memory:      19 * 1024,
		Iterations:  2,
		Parallelism: 1,
		SaltLength:  16,
		KeyLength:   32,
	}
	if n := runtime.GOMAXPROCS(0); n > 1 {
		// Parallelism above 4 gives little benefit and multiplies the memory a
		// concurrent login storm can pin.
		p.Parallelism = uint8(min(n, 4))
	}
	return p
}

// HashPassword returns a PHC-format string: $argon2id$v=19$m=...,t=...,p=...$salt$hash
// The parameters travel with the hash so they can be raised later without
// invalidating existing passwords.
func HashPassword(password string, p Params) (string, error) {
	return HashPasswordContext(context.Background(), password, p)
}

// HashPasswordContext is HashPassword with cancellable admission to the
// bounded Argon2 worker pool.
func HashPasswordContext(ctx context.Context, password string, p Params) (string, error) {
	if password == "" {
		return "", errors.New("password must not be empty")
	}
	release, err := acquirePasswordWorker(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	salt := make([]byte, p.SaltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, p.Iterations, p.Memory, p.Parallelism, p.KeyLength)

	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, p.Memory, p.Iterations, p.Parallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

// VerifyPassword reports whether password matches encoded. The comparison is
// constant-time: a byte-wise early exit leaks the hash prefix to an attacker who
// can time responses.
func VerifyPassword(password, encoded string) (bool, error) {
	return VerifyPasswordContext(context.Background(), password, encoded)
}

// VerifyPasswordContext is VerifyPassword with cancellable admission to the
// bounded Argon2 worker pool.
func VerifyPasswordContext(ctx context.Context, password, encoded string) (bool, error) {
	p, salt, want, err := decodeHash(encoded)
	if err != nil {
		return false, err
	}
	release, err := acquirePasswordWorker(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	got := argon2.IDKey([]byte(password), salt, p.Iterations, p.Memory, p.Parallelism, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// NeedsRehash reports whether a stored hash was made with weaker parameters than
// the current defaults, so it can be upgraded transparently on next login.
func NeedsRehash(encoded string, current Params) bool {
	p, _, _, err := decodeHash(encoded)
	if err != nil {
		return true // unparseable means replace it
	}
	return p.Memory < current.Memory ||
		p.Iterations < current.Iterations ||
		p.Parallelism < current.Parallelism
}

func decodeHash(encoded string) (Params, []byte, []byte, error) {
	parts := strings.Split(encoded, "$")
	// "", "argon2id", "v=19", "m=..,t=..,p=..", salt, hash
	if len(parts) != 6 {
		return Params{}, nil, nil, ErrInvalidHash
	}
	if parts[1] != "argon2id" {
		return Params{}, nil, nil, fmt.Errorf("%w: %q", ErrWrongAlgorithm, parts[1])
	}

	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil {
		return Params{}, nil, nil, ErrInvalidHash
	}
	if version != argon2.Version {
		return Params{}, nil, nil, fmt.Errorf("%w: %d", ErrVersion, version)
	}

	var p Params
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.Memory, &p.Iterations, &p.Parallelism); err != nil {
		return Params{}, nil, nil, ErrInvalidHash
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return Params{}, nil, nil, ErrInvalidHash
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return Params{}, nil, nil, ErrInvalidHash
	}
	p.SaltLength = uint32(len(salt))
	p.KeyLength = uint32(len(key))
	return p, salt, key, nil
}
