// Package webauthn verifies passkeys: the two WebAuthn ceremonies this server
// uses, and nothing else of the specification.
//
// # Why there is no CBOR parser here
//
// Browsers hand the page the authenticator data and the public key (as an
// ordinary SubjectPublicKeyInfo) beside the CBOR attestation object. This
// server asks for no attestation, so the CBOR would prove nothing those two do
// not: either way the key is whatever the signed-in page says it is. That keeps
// this package stdlib-only and leaves no parser for a hostile client to feed.
//
// If attestation is ever checked, the key must come from the attestation
// object instead.
package webauthn

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

var (
	ErrNeedsHTTPS  = errors.New("passkeys need an https address")
	ErrNeedsDomain = errors.New("passkeys need a domain name and do not work on an IP address")
	// ErrVerification covers everything a genuine browser on the right address
	// never sends.
	ErrVerification = errors.New("the passkey response is not valid")
)

// Algorithms are the COSE identifiers offered to authenticators, preferred
// first: ES256, EdDSA, RS256.
var Algorithms = []int{-7, -8, -257}

const (
	flagUserPresent  = 0x01
	flagUserVerified = 0x04
	flagCredential   = 0x40

	// A credential ID is at most this long by the specification.
	maxCredentialID = 1023
	minRSABits      = 2048
)

// RelyingParty is the address a passkey belongs to. Browsers refuse to use a
// passkey anywhere else, which is what makes one resistant to phishing.
type RelyingParty struct {
	ID     string
	Origin string
}

// NewRelyingParty derives the relying party from this server's own origin, or
// explains why browsers would not allow passkeys there.
func NewRelyingParty(origin string) (RelyingParty, error) {
	u, err := url.Parse(strings.ToLower(origin))
	if err != nil || u.Hostname() == "" {
		return RelyingParty{}, fmt.Errorf("parse origin %q: %w", origin, ErrNeedsDomain)
	}
	host := u.Hostname()
	if net.ParseIP(host) != nil {
		return RelyingParty{}, ErrNeedsDomain
	}
	local := host == "localhost" || strings.HasSuffix(host, ".localhost")
	if u.Scheme != "https" && !local {
		return RelyingParty{}, ErrNeedsHTTPS
	}
	port := u.Port()
	if (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		port = ""
	}
	o := u.Scheme + "://" + host
	if port != "" {
		o += ":" + port
	}
	return RelyingParty{ID: host, Origin: o}, nil
}

// Credential is what a registration yields.
type Credential struct {
	ID []byte
	// PublicKey is a DER SubjectPublicKeyInfo.
	PublicKey []byte
	SignCount uint32
}

// Challenge reads the challenge a response claims to answer. It proves nothing
// until Register or Assert accepts the same clientData.
func Challenge(clientData []byte) string {
	var c collected
	if json.Unmarshal(clientData, &c) != nil {
		return ""
	}
	return c.Challenge
}

type collected struct {
	Type        string `json:"type"`
	Challenge   string `json:"challenge"`
	Origin      string `json:"origin"`
	CrossOrigin bool   `json:"crossOrigin"`
}

func (rp RelyingParty) checkClientData(raw []byte, typ, challenge string) error {
	var c collected
	if err := json.Unmarshal(raw, &c); err != nil {
		return fmt.Errorf("%w: client data: %v", ErrVerification, err)
	}
	switch {
	case c.Type != typ:
		return fmt.Errorf("%w: type is %q, not %q", ErrVerification, c.Type, typ)
	case challenge == "" || c.Challenge != challenge:
		return fmt.Errorf("%w: another challenge was signed", ErrVerification)
	case c.Origin != rp.Origin:
		return fmt.Errorf("%w: made on %q, not %q", ErrVerification, c.Origin, rp.Origin)
	case c.CrossOrigin:
		return fmt.Errorf("%w: made inside another site", ErrVerification)
	}
	return nil
}

// checkAuthData verifies the fixed part of the authenticator data and returns
// its flags and signature counter.
func (rp RelyingParty) checkAuthData(b []byte) (flags byte, count uint32, err error) {
	if len(b) < 37 {
		return 0, 0, fmt.Errorf("%w: authenticator data is too short", ErrVerification)
	}
	want := sha256.Sum256([]byte(rp.ID))
	if !bytes.Equal(b[:32], want[:]) {
		return 0, 0, fmt.Errorf("%w: made for another site", ErrVerification)
	}
	flags = b[32]
	// Without user verification this is only something the person has. It
	// replaces a password and a second factor, so it must also be a PIN or a
	// biometric.
	if flags&flagUserPresent == 0 || flags&flagUserVerified == 0 {
		return 0, 0, fmt.Errorf("%w: the device did not verify the user", ErrVerification)
	}
	return flags, binary.BigEndian.Uint32(b[33:37]), nil
}

// Register checks a navigator.credentials.create() response.
func (rp RelyingParty) Register(challenge string, clientData, authData, publicKey []byte) (*Credential, error) {
	if err := rp.checkClientData(clientData, "webauthn.create", challenge); err != nil {
		return nil, err
	}
	flags, count, err := rp.checkAuthData(authData)
	if err != nil {
		return nil, err
	}
	// 37 fixed bytes, a 16-byte authenticator model, a 2-byte length, the ID.
	if flags&flagCredential == 0 || len(authData) < 55 {
		return nil, fmt.Errorf("%w: no credential in the response", ErrVerification)
	}
	n := int(binary.BigEndian.Uint16(authData[53:55]))
	if n == 0 || n > maxCredentialID || len(authData) < 55+n {
		return nil, fmt.Errorf("%w: credential ID of %d bytes", ErrVerification, n)
	}
	if _, err := parseKey(publicKey); err != nil {
		return nil, err
	}
	return &Credential{
		ID:        bytes.Clone(authData[55 : 55+n]),
		PublicKey: bytes.Clone(publicKey),
		SignCount: count,
	}, nil
}

// Assert checks a navigator.credentials.get() response against a stored key
// and returns the authenticator's signature counter.
func (rp RelyingParty) Assert(challenge string, clientData, authData, signature, publicKey []byte) (uint32, error) {
	if err := rp.checkClientData(clientData, "webauthn.get", challenge); err != nil {
		return 0, err
	}
	_, count, err := rp.checkAuthData(authData)
	if err != nil {
		return 0, err
	}
	key, err := parseKey(publicKey)
	if err != nil {
		return 0, err
	}
	cd := sha256.Sum256(clientData)
	signed := append(bytes.Clone(authData), cd[:]...)
	digest := sha256.Sum256(signed)

	ok := false
	switch k := key.(type) {
	case *ecdsa.PublicKey:
		ok = ecdsa.VerifyASN1(k, digest[:], signature)
	case ed25519.PublicKey:
		ok = ed25519.Verify(k, signed, signature)
	case *rsa.PublicKey:
		ok = rsa.VerifyPKCS1v15(k, crypto.SHA256, digest[:], signature) == nil
	}
	if !ok {
		return 0, fmt.Errorf("%w: bad signature", ErrVerification)
	}
	return count, nil
}

// parseKey accepts exactly the kinds of key named in Algorithms.
func parseKey(der []byte) (crypto.PublicKey, error) {
	key, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, fmt.Errorf("%w: public key: %v", ErrVerification, err)
	}
	switch k := key.(type) {
	case *ecdsa.PublicKey:
		if k.Curve == elliptic.P256() {
			return k, nil
		}
	case ed25519.PublicKey:
		return k, nil
	case *rsa.PublicKey:
		if k.N.BitLen() >= minRSABits {
			return k, nil
		}
	}
	return nil, fmt.Errorf("%w: unsupported key type", ErrVerification)
}
