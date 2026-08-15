// Package twofa implements the second authentication factor: time-based codes
// from an authenticator app (RFC 6238) or one-time codes sent by email.
//
// TOTP is implemented here rather than pulled in as a dependency: the algorithm
// is HMAC-SHA1 plus a truncation, both in the standard library, and the whole
// thing is shorter than the vendoring it would replace.
package twofa

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	// Step is the TOTP time step. 30 seconds is what every authenticator app
	// assumes; it is not really configurable in practice.
	Step = 30 * time.Second
	// Digits in a generated code.
	Digits = 6
	// Skew is how many steps either side of now are accepted, to tolerate a
	// phone whose clock drifts. One step means a code is valid for at most 90
	// seconds — wider windows meaningfully weaken the factor.
	Skew = 1
	// secretLen is 20 bytes, the RFC 4226 recommendation and what every app
	// handles without complaint.
	secretLen = 20
)

// base32NoPad is the encoding authenticator apps expect: uppercase base32 with
// no padding.
var base32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)

// GenerateSecret returns a new base32 shared secret.
func GenerateSecret() (string, error) {
	buf := make([]byte, secretLen)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate totp secret: %w", err)
	}
	return base32NoPad.EncodeToString(buf), nil
}

// ProvisioningURI builds the otpauth:// URI an authenticator app consumes,
// whether scanned as a QR code or pasted by hand.
func ProvisioningURI(issuer, account, secret string) string {
	// The label is "Issuer:account" and the issuer is repeated as a parameter;
	// apps disagree about which they read, so both are set.
	label := url.PathEscape(issuer + ":" + account)
	q := url.Values{}
	q.Set("secret", secret)
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", fmt.Sprint(Digits))
	q.Set("period", fmt.Sprint(int(Step.Seconds())))
	return "otpauth://totp/" + label + "?" + q.Encode()
}

// Code computes the TOTP code for a counter value.
func Code(secret string, counter uint64) (string, error) {
	key, err := base32NoPad.DecodeString(normalizeSecret(secret))
	if err != nil {
		return "", fmt.Errorf("decode totp secret: %w", err)
	}

	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], counter)

	mac := hmac.New(sha1.New, key)
	mac.Write(buf[:])
	sum := mac.Sum(nil)

	// Dynamic truncation, RFC 4226 section 5.3: the low nibble of the last byte
	// selects a 4-byte window, whose top bit is masked off to keep it positive.
	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff

	mod := uint32(1)
	for i := 0; i < Digits; i++ {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", Digits, value%mod), nil
}

// Validate reports whether code is currently valid, and returns the counter it
// matched so the caller can reject a replay.
//
// A TOTP code stays valid for the whole step, so without recording the matched
// counter the same code can be used twice — by the user and by anyone who
// shoulder-surfed it. Callers must persist the counter and refuse anything not
// strictly greater.
func Validate(secret, code string, now time.Time) (counter uint64, ok bool) {
	code = strings.TrimSpace(code)
	if len(code) != Digits {
		return 0, false
	}

	current := uint64(now.Unix()) / uint64(Step.Seconds())
	for delta := -Skew; delta <= Skew; delta++ {
		c := current
		if delta < 0 {
			d := uint64(-delta)
			if c < d {
				continue
			}
			c -= d
		} else {
			c += uint64(delta)
		}

		want, err := Code(secret, c)
		if err != nil {
			return 0, false
		}
		// Constant-time: a byte-wise comparison would leak how many leading
		// digits were right, which is enough to walk a code out one digit at a
		// time.
		if subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			return c, true
		}
	}
	return 0, false
}

// normalizeSecret accepts what a user might paste: lowercase, spaced in groups
// of four, or padded.
func normalizeSecret(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, " ", "")
	s = strings.TrimRight(s, "=")
	return s
}

// FormatSecret groups the secret in fours, which is how authenticator apps show
// it and how a person can retype it without losing their place.
func FormatSecret(secret string) string {
	var b strings.Builder
	for i, r := range secret {
		if i > 0 && i%4 == 0 {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// NumericCode returns a random n-digit code, for the email method.
//
// Generated from crypto/rand rather than math/rand: a predictable code is the
// same as no second factor at all.
func NumericCode(n int) (string, error) {
	if n <= 0 || n > 9 {
		return "", fmt.Errorf("code length %d is out of range", n)
	}
	max := uint32(1)
	for i := 0; i < n; i++ {
		max *= 10
	}
	var buf [4]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("generate code: %w", err)
	}
	// Modulo bias across a 32-bit range into at most 10^9 is negligible, and
	// the alternative (rejection sampling) buys nothing measurable here.
	v := binary.BigEndian.Uint32(buf[:]) % max
	return fmt.Sprintf("%0*d", n, v), nil
}
