package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
)

// TokenBytes is the entropy in a session cookie, invite token, or public share
// link: 128 bits, which is beyond brute force and short enough that a share URL
// still fits on a phone screen.
const TokenBytes = 16

// NewToken returns a URL-safe random token. Used for session cookies, invites,
// and public share links.
func NewToken() (string, error) {
	b := make([]byte, TokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// HashToken returns the value stored in the database.
//
// Tokens are stored hashed for the same reason passwords are: a leaked database
// dump otherwise hands over every live session and every unexpired share link.
// Plain SHA-256 is right here where a password KDF is not -- the input already
// has 128 bits of entropy, so there is nothing to brute force, and a share link
// must verify in microseconds on every request.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// TokenMatches compares a presented token against a stored hash in constant
// time, so an attacker cannot discover a valid prefix by timing responses.
func TokenMatches(presented, storedHash string) bool {
	return subtle.ConstantTimeCompare([]byte(HashToken(presented)), []byte(storedHash)) == 1
}

// NewID returns an opaque identifier for a database row. Random rather than
// sequential: a sequential ID in a URL tells anyone who sees it how many users
// or shares exist, and invites guessing neighbours.
func NewID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand failing means the system entropy source is broken; there
		// is no safe fallback, and continuing would issue predictable IDs.
		panic(fmt.Sprintf("crypto/rand unavailable: %v", err))
	}
	return hex.EncodeToString(b)
}
