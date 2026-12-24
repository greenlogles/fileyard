package httpapi

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/internal/db"
)

// softKey is a software authenticator bound to one site.
type softKey struct {
	key    *ecdsa.PrivateKey
	id     []byte
	host   string
	origin string
	count  uint32
}

func newSoftKey(t *testing.T, host string) *softKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 16)
	rand.Read(id)
	return &softKey{key: k, id: id, host: host, origin: "https://" + host}
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (k *softKey) authData(flags byte) []byte {
	h := sha256.Sum256([]byte(k.host))
	return binary.BigEndian.AppendUint32(append(h[:], flags), k.count)
}

func (k *softKey) client(typ, challenge string) []byte {
	return fmt.Appendf(nil, `{"type":%q,"challenge":%q,"origin":%q}`, typ, challenge, k.origin)
}

func (k *softKey) register(challenge string) string {
	ad := append(k.authData(0x45), make([]byte, 16)...)
	ad = append(binary.BigEndian.AppendUint16(ad, uint16(len(k.id))), k.id...)
	pub, _ := x509.MarshalPKIXPublicKey(k.key.Public())
	b, _ := json.Marshal(map[string]string{"name": "Test phone", "publicKey": b64(pub),
		"authenticatorData": b64(ad), "clientDataJSON": b64(k.client("webauthn.create", challenge))})
	return string(b)
}

func (k *softKey) assert(challenge string) string {
	ad, cd := k.authData(0x05), k.client("webauthn.get", challenge)
	h := sha256.Sum256(cd)
	d := sha256.Sum256(append(append([]byte{}, ad...), h[:]...))
	sig, _ := ecdsa.SignASN1(rand.Reader, k.key, d[:])
	b, _ := json.Marshal(passkeyResponse{CredentialID: b64(k.id), ClientDataJSON: b64(cd),
		AuthenticatorData: b64(ad), Signature: b64(sig)})
	return string(b)
}

const pkHost = "files.example.com"

// at sends a request as the browser on https://files.example.com would.
func (f *stepUpFixture) at(method, path, body string, signedIn bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://"+pkHost+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if signedIn {
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: f.session})
		r.Header.Set(csrfHeader, f.csrf)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

func (f *stepUpFixture) passkeyChallenge(t *testing.T, path string, signedIn bool) string {
	t.Helper()
	w := f.at(http.MethodPost, path, "{}", signedIn)
	var resp struct{ Challenge, RPID string }
	if json.Unmarshal(w.Body.Bytes(), &resp); w.Code != 200 || resp.Challenge == "" || resp.RPID != pkHost {
		t.Fatalf("%s = %d %s", path, w.Code, w.Body)
	}
	return resp.Challenge
}

func (f *stepUpFixture) addPasskey(t *testing.T, k *softKey) string {
	t.Helper()
	w := f.at(http.MethodPost, "/api/me/passkeys", k.register(f.passkeyChallenge(t, "/api/me/passkeys/begin", true)), true)
	var resp struct{ ID string }
	if json.Unmarshal(w.Body.Bytes(), &resp); w.Code != http.StatusCreated {
		t.Fatalf("add = %d %s", w.Code, w.Body)
	}
	return resp.ID
}

func (f *stepUpFixture) passkeyLogin(t *testing.T, k *softKey) *httptest.ResponseRecorder {
	t.Helper()
	return f.at(http.MethodPost, "/api/auth/passkey", k.assert(f.passkeyChallenge(t, "/api/auth/passkey/begin", false)), false)
}

// A passkey is a whole sign-in: no password, and no code even with an
// authenticator app enrolled.
func TestPasskeySignsIn(t *testing.T) {
	f := newStepUpFixture(t, true)
	k := newSoftKey(t, pkHost)
	f.addPasskey(t, k)

	body := k.assert(f.passkeyChallenge(t, "/api/auth/passkey/begin", false))
	w := f.at(http.MethodPost, "/api/auth/passkey", body, false)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "admin@example.com") ||
		!strings.Contains(strings.Join(w.Header().Values("Set-Cookie"), " "), sessionCookie+"=") {
		t.Fatalf("sign-in = %d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "offerPasskey") {
		t.Error("offered a passkey to someone who has one")
	}
	if w := f.at(http.MethodPost, "/api/auth/passkey", body, false); w.Code != http.StatusUnauthorized {
		t.Fatalf("a replayed response = %d %s", w.Code, w.Body)
	}

	stranger := newSoftKey(t, pkHost)
	if w := f.passkeyLogin(t, stranger); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "unknownPasskey") {
		t.Fatalf("unknown passkey = %d %s", w.Code, w.Body)
	}
	stranger.id = k.id
	if w := f.passkeyLogin(t, stranger); w.Code != http.StatusUnauthorized {
		t.Fatalf("someone else's key under a known ID = %d %s", w.Code, w.Body)
	}
	phished := *k
	phished.origin = "https://files.example.com.evil.example"
	if w := f.passkeyLogin(t, &phished); w.Code != http.StatusUnauthorized {
		t.Fatalf("response made on another site = %d %s", w.Code, w.Body)
	}
	// A challenge given to a signed-in account is not one for signing in.
	if w := f.at(http.MethodPost, "/api/auth/passkey", k.assert(f.passkeyChallenge(t, "/api/me/reauth/passkey/begin", true)), false); w.Code != http.StatusUnauthorized {
		t.Fatalf("reauth challenge used to sign in = %d %s", w.Code, w.Body)
	}

	if _, err := f.db.ExecContext(context.Background(), `UPDATE users SET disabled = 1`); err != nil {
		t.Fatal(err)
	}
	if w := f.passkeyLogin(t, k); w.Code != http.StatusForbidden {
		t.Fatalf("disabled account = %d %s", w.Code, w.Body)
	}
}

func TestPasskeyCounterMustAdvance(t *testing.T) {
	f := newStepUpFixture(t, false)
	k := newSoftKey(t, pkHost)
	k.count = 5
	f.addPasskey(t, k)
	k.count = 6
	if w := f.passkeyLogin(t, k); w.Code != http.StatusOK {
		t.Fatalf("counting key = %d %s", w.Code, w.Body)
	}
	for _, n := range []uint32{6, 3, 0} {
		k.count = n
		if w := f.passkeyLogin(t, k); w.Code != http.StatusUnauthorized {
			t.Fatalf("counter %d after 6 = %d %s", n, w.Code, w.Body)
		}
	}
}

// A passkey outlives the session that adds it, so a borrowed cookie must not
// be enough, and neither is it enough to remove one.
func TestPasskeyChangesNeedARecentSignIn(t *testing.T) {
	f := newStepUpFixture(t, false)
	k := newSoftKey(t, pkHost)
	id := f.addPasskey(t, k)
	stale := func() {
		if _, err := f.db.ExecContext(context.Background(), `UPDATE sessions SET reauth_at = 0`); err != nil {
			t.Fatal(err)
		}
	}
	stale()
	for _, c := range [][2]string{{"POST", "/api/me/passkeys/begin"}, {"POST", "/api/me/passkeys"}, {"DELETE", "/api/me/passkeys/" + id}} {
		if w := f.at(c[0], c[1], "{}", true); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "reauthRequired") {
			t.Fatalf("%v on an old session = %d %s", c, w.Code, w.Body)
		}
	}
	// The passkey itself is proof enough to go on.
	w := f.at(http.MethodPost, "/api/me/reauth/passkey", k.assert(f.passkeyChallenge(t, "/api/me/reauth/passkey/begin", true)), true)
	if w.Code != http.StatusOK {
		t.Fatalf("confirm with a passkey = %d %s", w.Code, w.Body)
	}
	if w := f.at(http.MethodDelete, "/api/me/passkeys/"+id, "", true); w.Code != http.StatusNoContent {
		t.Fatalf("remove = %d %s", w.Code, w.Body)
	}
	if w := f.passkeyLogin(t, k); w.Code != http.StatusUnauthorized {
		t.Fatalf("a removed passkey = %d %s", w.Code, w.Body)
	}
}

// Someone else's passkey must neither confirm this session nor be removable.
func TestPasskeysAreSeparatePerAccount(t *testing.T) {
	ctx := context.Background()
	f := newStepUpFixture(t, false)
	mine := newSoftKey(t, pkHost)
	id := f.addPasskey(t, mine)

	bob, err := f.auth.CreateUser(ctx, "bob@example.com", "password123", "Bob", false)
	if err != nil {
		t.Fatal(err)
	}
	tok, sess, err := f.auth.CreateSession(ctx, bob.ID, "test", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	adminChallenge := f.passkeyChallenge(t, "/api/me/passkeys/begin", true)
	f.session, f.csrf = tok, sess.CSRFToken
	if w := f.at(http.MethodPost, "/api/me/reauth/passkey", mine.assert(f.passkeyChallenge(t, "/api/me/reauth/passkey/begin", true)), true); w.Code != http.StatusForbidden {
		t.Fatalf("confirmed bob with the admin's passkey: %d %s", w.Code, w.Body)
	}
	if w := f.at(http.MethodDelete, "/api/me/passkeys/"+id, "", true); w.Code != http.StatusNotFound {
		t.Fatalf("bob removed the admin's passkey: %d %s", w.Code, w.Body)
	}
	if w := f.at(http.MethodPost, "/api/me/passkeys", newSoftKey(t, pkHost).register(adminChallenge), true); w.Code != http.StatusBadRequest {
		t.Fatalf("the admin's challenge added a passkey to bob: %d %s", w.Code, w.Body)
	}
	// The same credential cannot belong to two accounts.
	if w := f.at(http.MethodPost, "/api/me/passkeys", mine.register(f.passkeyChallenge(t, "/api/me/passkeys/begin", true)), true); w.Code != http.StatusConflict {
		t.Fatalf("duplicate credential = %d %s", w.Code, w.Body)
	}
}

func TestPasskeyIsOfferedOnce(t *testing.T) {
	f := newStepUpFixture(t, false)
	login := func() bool {
		t.Helper()
		w := f.at(http.MethodPost, "/api/auth/login", `{"email":"admin@example.com","password":"password123"}`, false)
		if w.Code != http.StatusOK {
			t.Fatalf("login = %d %s", w.Code, w.Body)
		}
		return strings.Contains(w.Body.String(), `"offerPasskey":{"available":true`)
	}
	if !login() {
		t.Fatal("no offer at the first sign-in")
	}
	k := newSoftKey(t, pkHost)
	id := f.addPasskey(t, k)
	if login() {
		t.Fatal("offered to someone who has one")
	}
	f.at(http.MethodDelete, "/api/me/passkeys/"+id, "", true)
	if w := f.at(http.MethodPost, "/api/me/passkeys/decline", "", true); w.Code != http.StatusNoContent {
		t.Fatalf("decline = %d %s", w.Code, w.Body)
	}
	if login() {
		t.Fatal("offered again after not now")
	}
}

// A new password retires every other way in, including a passkey an intruder
// may have added.
func TestPasswordChangeRemovesPasskeys(t *testing.T) {
	ctx := context.Background()
	f := newStepUpFixture(t, false)
	k := newSoftKey(t, pkHost)
	f.addPasskey(t, k)
	if w := f.at(http.MethodPost, "/api/me/password", `{"current":"password123","new":"password456"}`, true); w.Code != http.StatusOK {
		t.Fatalf("change = %d %s", w.Code, w.Body)
	}
	if w := f.passkeyLogin(t, k); w.Code != http.StatusUnauthorized {
		t.Fatalf("passkey after a password change = %d %s", w.Code, w.Body)
	}

	for name, reset := range map[string]func() error{
		"admin": func() error { return f.auth.SetTemporaryPassword(ctx, f.user.ID, "password789") },
		"email": func() error {
			_, tok, err := f.auth.RequestPasswordReset(ctx, f.user.Email)
			if err == nil {
				_, err = f.auth.ResetPassword(ctx, tok, "password000")
			}
			return err
		},
	} {
		if _, err := f.db.ExecContext(ctx, `INSERT INTO passkeys (id, user_id, credential_id, public_key, rp_id, name, created_at)
			VALUES (?, ?, ?, '', 'x', 'x', ?)`, name, f.user.ID, name, db.Now()); err != nil {
			t.Fatal(err)
		}
		if err := reset(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if left, err := f.auth.ListPasskeys(ctx, f.user.ID); err != nil || len(left) != 0 {
			t.Fatalf("%s reset left %d passkeys, %v", name, len(left), err)
		}
	}
}

func TestPasskeysNeedARealAddress(t *testing.T) {
	f := newStepUpFixture(t, false)
	for url, want := range map[string]string{
		"http://files.example.com": "need an https address",
		"https://192.168.1.10":     "need a domain name",
	} {
		r := httptest.NewRequest(http.MethodPost, url+"/api/auth/passkey/begin", strings.NewReader("{}"))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		if w.Code != http.StatusPreconditionFailed || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s = %d %s", url, w.Code, w.Body)
		}
	}
}
