package config

import "testing"

func TestNormalizeCookieSecure(t *testing.T) {
	tests := []struct {
		in    string
		want  string
		valid bool
	}{
		{"", CookieSecureAuto, true},
		{"auto", CookieSecureAuto, true},
		{"AUTO", CookieSecureAuto, true},
		{" auto ", CookieSecureAuto, true},
		// The old boolean spellings still parse: an existing compose file or
		// systemd unit carrying DORMER_SECURE_COOKIES=true must not fail to
		// start after the flag became tri-state.
		{"true", CookieSecureOn, true},
		{"1", CookieSecureOn, true},
		{"on", CookieSecureOn, true},
		{"yes", CookieSecureOn, true},
		{"false", CookieSecureOff, true},
		{"0", CookieSecureOff, true},
		{"off", CookieSecureOff, true},
		{"maybe", "", false},
	}

	for _, tt := range tests {
		got, ok := NormalizeCookieSecure(tt.in)
		if ok != tt.valid {
			t.Errorf("NormalizeCookieSecure(%q) valid = %v, want %v", tt.in, ok, tt.valid)
			continue
		}
		if ok && got != tt.want {
			t.Errorf("NormalizeCookieSecure(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// The default must be auto, not on. Forcing Secure unconditionally makes a
// browser discard the session cookie over plain HTTP, which reads to the user
// as "logged in, then immediately not signed in" on any LAN install.
func TestDefaultCookieSecureIsAuto(t *testing.T) {
	if got := Default().SecureCookies; got != CookieSecureAuto {
		t.Fatalf("Default().SecureCookies = %q, want %q", got, CookieSecureAuto)
	}
}

func TestLoadRejectsUnknownCookieSecure(t *testing.T) {
	if _, err := Load([]string{"--secure-cookies", "sometimes"}); err == nil {
		t.Fatal("Load accepted an unknown secure-cookies value")
	}
}

func TestLoadNormalizesCookieSecure(t *testing.T) {
	c, err := Load([]string{"--secure-cookies", "TRUE"})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.SecureCookies != CookieSecureOn {
		t.Fatalf("SecureCookies = %q, want %q", c.SecureCookies, CookieSecureOn)
	}
}
