package secret

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoundTripAndKeyPersistence(t *testing.T) {
	dir := t.TempDir()
	box, err := Load(dir, "")
	if err != nil {
		t.Fatal(err)
	}

	const plain = "JBSWY3DPEHPK3PXP"
	enc, err := box.Encrypt(plain)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(enc, plain) {
		t.Fatal("ciphertext contains the plaintext")
	}

	got, err := box.Decrypt(enc)
	if err != nil || got != plain {
		t.Fatalf("round trip failed: %q %v", got, err)
	}

	// The key file must persist, or every stored secret becomes undecryptable
	// on the next restart.
	fi, err := os.Stat(filepath.Join(dir, KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("key file mode is %v, want 0600", fi.Mode().Perm())
	}

	reopened, err := Load(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := reopened.Decrypt(enc); err != nil || got != plain {
		t.Errorf("a restart could not decrypt existing data: %q %v", got, err)
	}
}

func TestNonceIsPerMessage(t *testing.T) {
	box, _ := Load(t.TempDir(), "")
	a, _ := box.Encrypt("same")
	b, _ := box.Encrypt("same")
	if a == b {
		t.Error("identical plaintexts produced identical ciphertexts; the nonce is not per-message")
	}
}

// GCM authenticates, so tampering must fail rather than return garbage.
func TestTamperingIsDetected(t *testing.T) {
	box, _ := Load(t.TempDir(), "")
	enc, _ := box.Encrypt("secret value")

	flipped := []byte(enc)
	flipped[len(flipped)-1] ^= 0x01
	if _, err := box.Decrypt(string(flipped)); err == nil {
		t.Error("a tampered ciphertext decrypted successfully")
	}

	for _, bad := range []string{"", "not base64!!", "AAAA"} {
		if _, err := box.Decrypt(bad); err == nil {
			t.Errorf("Decrypt accepted %q", bad)
		}
	}
}

func TestKeyFromEnvironmentWins(t *testing.T) {
	dir := t.TempDir()
	// A key supplied by the operator, so the secret can live in a systemd
	// credential rather than on disk.
	key := strings.TrimSpace(`AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=`)
	box, err := Load(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, KeyFile)); !os.IsNotExist(err) {
		t.Error("a key file was written even though one was supplied")
	}
	enc, _ := box.Encrypt("x")
	if got, _ := box.Decrypt(enc); got != "x" {
		t.Error("supplied key does not round trip")
	}

	if _, err := Load(dir, "too-short"); err == nil {
		t.Error("a malformed key was accepted")
	}
}
