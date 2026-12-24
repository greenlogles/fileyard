package webauthn

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestNewRelyingParty(t *testing.T) {
	tests := []struct {
		origin, id, want string
		err              error
	}{
		{"https://files.example.com", "files.example.com", "https://files.example.com", nil},
		{"https://Files.Example.com:443", "files.example.com", "https://files.example.com", nil},
		{"https://files.example.com:8443", "files.example.com", "https://files.example.com:8443", nil},
		{"http://localhost:8080", "localhost", "http://localhost:8080", nil},
		{"http://files.example.com", "", "", ErrNeedsHTTPS},
		{"http://notlocalhost", "", "", ErrNeedsHTTPS},
		{"https://192.168.1.10", "", "", ErrNeedsDomain},
		{"https://[::1]:8443", "", "", ErrNeedsDomain},
		{"", "", "", ErrNeedsDomain},
	}
	for _, tt := range tests {
		rp, err := NewRelyingParty(tt.origin)
		if !errors.Is(err, tt.err) || rp.ID != tt.id || rp.Origin != tt.want {
			t.Errorf("%q = %+v, %v", tt.origin, rp, err)
		}
	}
}

type signer interface {
	crypto.Signer
}

func sign(t *testing.T, k signer, authData, clientData []byte) []byte {
	t.Helper()
	cd := sha256.Sum256(clientData)
	msg := append(append([]byte{}, authData...), cd[:]...)
	var opts crypto.SignerOpts = crypto.SHA256
	if _, ok := k.(ed25519.PrivateKey); ok {
		opts = crypto.Hash(0)
	} else {
		d := sha256.Sum256(msg)
		msg = d[:]
	}
	sig, err := k.Sign(rand.Reader, msg, opts)
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

func spki(t *testing.T, k signer) []byte {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(k.Public())
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func authData(rpID string, flags byte, count uint32, credID []byte) []byte {
	h := sha256.Sum256([]byte(rpID))
	b := append(h[:], flags)
	b = binary.BigEndian.AppendUint32(b, count)
	if credID != nil {
		b = append(b, make([]byte, 16)...)
		b = binary.BigEndian.AppendUint16(b, uint16(len(credID)))
		b = append(b, credID...)
	}
	return b
}

func clientData(typ, challenge, origin string, cross bool) []byte {
	return fmt.Appendf(nil, `{"type":%q,"challenge":%q,"origin":%q,"crossOrigin":%t}`, typ, challenge, origin, cross)
}

func TestAssert(t *testing.T) {
	const origin, id = "https://files.example.com", "files.example.com"
	rp, _ := NewRelyingParty(origin)
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	_, ed, _ := ed25519.GenerateKey(rand.Reader)
	rs, _ := rsa.GenerateKey(rand.Reader, 2048)

	good := clientData("webauthn.get", "c", origin, false)
	tests := []struct {
		name   string
		key    signer
		signed signer
		ad     []byte
		cd     []byte
		ok     bool
	}{
		{"ES256", ec, ec, authData(id, 0x05, 7, nil), good, true},
		{"EdDSA", ed, ed, authData(id, 0x05, 7, nil), good, true},
		{"RS256", rs, rs, authData(id, 0x05, 7, nil), good, true},
		{"another key", ec, other, authData(id, 0x05, 7, nil), good, false},
		{"unsupported curve", p384, p384, authData(id, 0x05, 7, nil), good, false},
		{"another site's passkey", ec, ec, authData("evil.example", 0x05, 7, nil), good, false},
		{"no PIN or biometric", ec, ec, authData(id, 0x01, 7, nil), good, false},
		{"nobody present", ec, ec, authData(id, 0x04, 7, nil), good, false},
		{"truncated", ec, ec, authData(id, 0x05, 7, nil)[:36], good, false},
		{"another origin", ec, ec, authData(id, 0x05, 7, nil), clientData("webauthn.get", "c", "https://evil.example", false), false},
		{"another port", ec, ec, authData(id, 0x05, 7, nil), clientData("webauthn.get", "c", origin+":8443", false), false},
		{"another challenge", ec, ec, authData(id, 0x05, 7, nil), clientData("webauthn.get", "d", origin, false), false},
		{"a registration", ec, ec, authData(id, 0x05, 7, nil), clientData("webauthn.create", "c", origin, false), false},
		{"in a frame", ec, ec, authData(id, 0x05, 7, nil), clientData("webauthn.get", "c", origin, true), false},
		{"not json", ec, ec, authData(id, 0x05, 7, nil), []byte("x"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n, err := rp.Assert("c", tt.cd, tt.ad, sign(t, tt.signed, tt.ad, tt.cd), spki(t, tt.key))
			if tt.ok && (err != nil || n != 7) {
				t.Fatalf("= %d, %v", n, err)
			}
			if !tt.ok && !errors.Is(err, ErrVerification) {
				t.Fatalf("accepted: %d, %v", n, err)
			}
		})
	}
	if _, err := rp.Assert("", clientData("webauthn.get", "", origin, false), authData(id, 5, 0, nil), nil, spki(t, ec)); err == nil {
		t.Fatal("an empty challenge was accepted")
	}
}

func TestRegister(t *testing.T) {
	const origin, id = "https://files.example.com", "files.example.com"
	rp, _ := NewRelyingParty(origin)
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	weak, _ := rsa.GenerateKey(rand.Reader, 1024)
	cd := clientData("webauthn.create", "c", origin, false)
	full := authData(id, 0x45, 3, []byte("credential"))

	c, err := rp.Register("c", cd, full, spki(t, ec))
	if err != nil || string(c.ID) != "credential" || c.SignCount != 3 {
		t.Fatalf("= %+v, %v", c, err)
	}
	lying := append([]byte{}, full...)
	binary.BigEndian.PutUint16(lying[53:55], 900)
	bad := map[string]func() (*Credential, error){
		"length past the end": func() (*Credential, error) { return rp.Register("c", cd, lying, spki(t, ec)) },
		"empty id": func() (*Credential, error) {
			return rp.Register("c", cd, authData(id, 0x45, 3, []byte{}), spki(t, ec))
		},
		"no credential": func() (*Credential, error) { return rp.Register("c", cd, authData(id, 0x05, 3, nil), spki(t, ec)) },
		"flag only":     func() (*Credential, error) { return rp.Register("c", cd, authData(id, 0x45, 3, nil), spki(t, ec)) },
		"garbage key":   func() (*Credential, error) { return rp.Register("c", cd, full, []byte("x")) },
		"short RSA key": func() (*Credential, error) { return rp.Register("c", cd, full, spki(t, weak)) },
		"an assertion": func() (*Credential, error) {
			return rp.Register("c", clientData("webauthn.get", "c", origin, false), full, spki(t, ec))
		},
		"user not asked": func() (*Credential, error) {
			return rp.Register("c", cd, authData(id, 0x41, 3, []byte("x")), spki(t, ec))
		},
	}
	for name, f := range bad {
		if _, err := f(); !errors.Is(err, ErrVerification) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestChallenges(t *testing.T) {
	c := NewChallenges()
	now := time.Now()
	c.now = func() time.Time { return now }
	ch := c.Issue("add", "alice")
	if !c.Valid(ch, "add", "alice") {
		t.Fatal("own challenge refused")
	}
	if c.Valid(ch, "add", "bob") || c.Valid(ch, "login", "alice") || c.Valid("", "add", "alice") || c.Valid("AAAA", "add", "alice") {
		t.Fatal("a challenge worked for another account or purpose")
	}
	if NewChallenges().Valid(ch, "add", "alice") {
		t.Fatal("another server's challenge accepted")
	}
	if !c.Use(ch) || c.Use(ch) {
		t.Fatal("a challenge must work exactly once")
	}
	now = now.Add(ChallengeTTL)
	if c.Valid(ch, "add", "alice") {
		t.Fatal("expired challenge accepted")
	}
	c.Use(c.Issue("add", "alice"))
	if len(c.used) != 1 {
		t.Fatalf("%d used challenges kept, want only the live one", len(c.used))
	}
}
