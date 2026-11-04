package twofa

import (
	"strings"
	"testing"
	"time"
)

// RFC 6238 publishes test vectors for the reference secret "12345678901234567890".
// Matching them is the only real proof this is TOTP and not merely
// self-consistent.
func TestRFC6238Vectors(t *testing.T) {
	// The RFC's ASCII secret, base32-encoded as authenticator apps expect.
	secret := base32NoPad.EncodeToString([]byte("12345678901234567890"))

	// time -> expected SHA-1, 8-digit code from RFC 6238 Appendix B. This
	// implementation emits 6 digits, so compare the last six.
	vectors := []struct {
		unix int64
		want string // 8-digit RFC value
	}{
		{59, "94287082"},
		{1111111109, "07081804"},
		{1111111111, "14050471"},
		{1234567890, "89005924"},
		{2000000000, "69279037"},
		{20000000000, "65353130"},
	}

	for _, v := range vectors {
		counter := uint64(v.unix) / 30
		got, err := Code(secret, counter)
		if err != nil {
			t.Fatalf("t=%d: %v", v.unix, err)
		}
		want := v.want[len(v.want)-Digits:]
		if got != want {
			t.Errorf("t=%d: code = %s, want %s (from RFC 6238 %s)", v.unix, got, want, v.want)
		}
	}
}

func TestValidateAcceptsCurrentAndAdjacentSteps(t *testing.T) {
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)

	current := uint64(now.Unix()) / 30
	for _, delta := range []int64{-1, 0, 1} {
		code, err := Code(secret, uint64(int64(current)+delta))
		if err != nil {
			t.Fatal(err)
		}
		counter, ok := Validate(secret, code, now)
		if !ok {
			t.Errorf("code from step %+d was rejected", delta)
			continue
		}
		if counter != uint64(int64(current)+delta) {
			t.Errorf("step %+d matched counter %d, want %d", delta, counter, uint64(int64(current)+delta))
		}
	}

	// Two steps away is outside the window; a wider window weakens the factor.
	far, _ := Code(secret, current+2)
	if _, ok := Validate(secret, far, now); ok {
		t.Error("a code two steps old was accepted; the window is too wide")
	}
}

func TestValidateRejectsGarbage(t *testing.T) {
	secret, _ := GenerateSecret()
	now := time.Now()
	for _, code := range []string{"", "12345", "1234567", "abcdef", "  ", "000000"} {
		if _, ok := Validate(secret, code, now); ok {
			// 000000 could legitimately be valid once in a million; the odds of
			// that here are negligible and a failure is worth investigating.
			t.Errorf("Validate accepted %q", code)
		}
	}
}

// The counter is returned so callers can refuse a replay. A code stays valid
// for its whole step, so without that check it works twice.
func TestValidateReturnsCounterForReplayDefence(t *testing.T) {
	secret, _ := GenerateSecret()
	now := time.Unix(1700000000, 0)
	code, _ := Code(secret, uint64(now.Unix())/30)

	first, ok := Validate(secret, code, now)
	if !ok {
		t.Fatal("valid code rejected")
	}
	second, ok := Validate(secret, code, now)
	if !ok {
		t.Fatal("same code rejected on the second call")
	}
	if first != second {
		t.Fatal("counter differed between calls")
	}
	// The service layer is what must reject second <= lastUsed; this test
	// records that the information needed to do so is available.
}

func TestSecretNormalization(t *testing.T) {
	secret, _ := GenerateSecret()
	now := time.Now()
	code, _ := Code(secret, uint64(now.Unix())/30)

	// A user pasting from an app may include spaces, lowercase, or padding.
	variants := []string{
		secret,
		strings.ToLower(secret),
		FormatSecret(secret),
		secret + "===",
	}
	for _, v := range variants {
		if _, ok := Validate(v, code, now); !ok {
			t.Errorf("secret variant %q was not accepted", v)
		}
	}
}

func TestProvisioningURI(t *testing.T) {
	uri := ProvisioningURI("FileYard", "alice@example.com", "ABCD1234")
	for _, want := range []string{
		"otpauth://totp/", "secret=ABCD1234", "issuer=FileYard",
		"digits=6", "period=30", "algorithm=SHA1",
	} {
		if !strings.Contains(uri, want) {
			t.Errorf("provisioning URI is missing %q:\n%s", want, uri)
		}
	}
}

func TestNumericCode(t *testing.T) {
	seen := map[string]int{}
	for i := 0; i < 500; i++ {
		c, err := NumericCode(6)
		if err != nil {
			t.Fatal(err)
		}
		if len(c) != 6 {
			t.Fatalf("code %q is not 6 digits", c)
		}
		for _, r := range c {
			if r < '0' || r > '9' {
				t.Fatalf("code %q contains a non-digit", c)
			}
		}
		seen[c]++
	}
	// Not a randomness test, just a guard against a constant.
	if len(seen) < 400 {
		t.Errorf("only %d distinct codes in 500 draws; generation looks non-random", len(seen))
	}
	if _, err := NumericCode(0); err == nil {
		t.Error("NumericCode(0) should fail")
	}
}
