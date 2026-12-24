package webauthn

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"sync"
	"time"
)

// ChallengeTTL covers finding the phone and scanning a code with it.
const ChallengeTTL = 5 * time.Minute

const (
	challengeNonce = 16
	challengeBody  = challengeNonce + 8
)

// Challenges issues challenges and accepts each one once.
//
// Anyone can ask for a sign-in challenge, so an issued one costs no memory: it
// carries its own expiry and a MAC. Only challenges that were answered with a
// valid signature are remembered, and only until they expire.
type Challenges struct {
	key [32]byte
	now func() time.Time

	mu   sync.Mutex
	used map[string]time.Time
}

func NewChallenges() *Challenges {
	c := &Challenges{now: time.Now, used: map[string]time.Time{}}
	if _, err := rand.Read(c.key[:]); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	return c
}

// Issue returns a challenge good for one purpose and one subject. The subject
// is the account it was issued to, or empty for a sign-in, where nobody is
// known yet.
func (c *Challenges) Issue(purpose, subject string) string {
	b := make([]byte, challengeBody, challengeBody+sha256.Size)
	if _, err := rand.Read(b[:challengeNonce]); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	binary.BigEndian.PutUint64(b[challengeNonce:], uint64(c.now().Add(ChallengeTTL).UnixMilli()))
	return base64.RawURLEncoding.EncodeToString(append(b, c.mac(b, purpose, subject)...))
}

// Valid reports whether a challenge was issued here for this purpose and
// subject and has not expired. It does not use the challenge up.
func (c *Challenges) Valid(challenge, purpose, subject string) bool {
	b, err := base64.RawURLEncoding.DecodeString(challenge)
	if err != nil || len(b) != challengeBody+sha256.Size {
		return false
	}
	if !hmac.Equal(b[challengeBody:], c.mac(b[:challengeBody], purpose, subject)) {
		return false
	}
	return c.now().Before(expiry(b))
}

// Use spends a challenge that Valid accepted and whose response verified. It
// is false the second time, so a captured response cannot be replayed.
func (c *Challenges) Use(challenge string) bool {
	b, err := base64.RawURLEncoding.DecodeString(challenge)
	if err != nil || len(b) < challengeBody {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	for k, exp := range c.used {
		if !now.Before(exp) {
			delete(c.used, k)
		}
	}
	// Keyed by the decoded bytes: base64 has more than one spelling for some.
	k := string(b)
	if _, seen := c.used[k]; seen {
		return false
	}
	c.used[k] = expiry(b)
	return true
}

func expiry(b []byte) time.Time {
	return time.UnixMilli(int64(binary.BigEndian.Uint64(b[challengeNonce:challengeBody])))
}

func (c *Challenges) mac(body []byte, purpose, subject string) []byte {
	m := hmac.New(sha256.New, c.key[:])
	m.Write(body)
	m.Write([]byte(purpose + "\x00" + subject))
	return m.Sum(nil)
}
