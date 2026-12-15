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
		// systemd unit carrying FILEYARD_SECURE_COOKIES=true must not fail to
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

func TestPublicDropUploadsAreBoundedByDefault(t *testing.T) {
	if got := Default().PublicUploadMaxBytes; got <= 0 {
		t.Fatalf("Default().PublicUploadMaxBytes = %d, want a positive limit", got)
	}
	if _, err := Load([]string{"--public-upload-max-bytes", "-1"}); err == nil {
		t.Fatal("Load accepted a negative public-upload-max-bytes value")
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

func TestRescanIntervalPinning(t *testing.T) {
	tests := []struct {
		name     string
		env      string
		envSet   bool
		args     []string
		editable bool
		pinnedBy string
	}{
		{name: "default is editable", editable: true},
		{
			name: "environment pins it",
			env:  "45m", envSet: true,
			editable: false, pinnedBy: "FILEYARD_RESCAN_INTERVAL",
		},
		{
			name:     "flag pins it",
			args:     []string{"--rescan-interval", "2h"},
			editable: false, pinnedBy: "--rescan-interval",
		},
		{
			// Compose files write `FOO: ${FOO:-}`, which exports an empty
			// string. Treating that as pinned would lock the admin field for
			// everyone using the shipped compose file.
			name: "empty environment value does not pin",
			env:  "", envSet: true,
			editable: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.envSet {
				t.Setenv("FILEYARD_RESCAN_INTERVAL", tt.env)
			}
			c, err := Load(tt.args)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := c.Editable("rescan-interval"); got != tt.editable {
				t.Errorf("Editable = %v, want %v", got, tt.editable)
			}
			if got := c.PinnedBy("rescan-interval"); got != tt.pinnedBy {
				t.Errorf("PinnedBy = %q, want %q", got, tt.pinnedBy)
			}
		})
	}
}

func TestUnknownSettingIsNeverEditable(t *testing.T) {
	c, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Editable("db-dsn") {
		t.Error("a setting that is not in editableEnv must never be editable")
	}
}

func TestRescanIntervalFloor(t *testing.T) {
	if _, err := Load([]string{"--rescan-interval", "10s"}); err == nil {
		t.Fatal("Load accepted a rescan interval below the 1m floor")
	}
}

func TestMCPRequiresHTTPSBaseURL(t *testing.T) {
	for _, args := range [][]string{
		{"--mcp"},
		{"--mcp", "--base-url", "http://files.example.test"},
		{"--mcp", "--base-url", "https://"},
		{"--mcp", "--base-url", "https://files.example.test/unserved-prefix"},
	} {
		if _, err := Load(args); err == nil {
			t.Fatalf("Load(%q) enabled MCP without an HTTPS base URL", args)
		}
	}

	c, err := Load([]string{"--mcp", "--base-url", "https://files.example.test/"})
	if err != nil {
		t.Fatalf("Load with HTTPS base URL: %v", err)
	}
	if c.BaseURL != "https://files.example.test" {
		t.Fatalf("BaseURL = %q, want trailing slash removed", c.BaseURL)
	}
}

// Content indexing is the most expensive thing MCP can do, so it is a separate
// opt-in -- and one that would silently do nothing without MCP, so that is
// refused rather than accepted.
func TestMCPIndexContent(t *testing.T) {
	c, err := Load([]string{"--mcp", "--base-url", "https://files.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	if c.MCPIndexContent {
		t.Error("enabling MCP turned content indexing on; it must stay off by default")
	}
	if _, err := Load([]string{"--mcp-index-content"}); err == nil {
		t.Error("Load accepted --mcp-index-content without --mcp")
	}
	c, err = Load([]string{"--mcp", "--base-url", "https://files.example.test", "--mcp-index-content"})
	if err != nil || !c.MCPIndexContent {
		t.Errorf("Load with both flags = %v, MCPIndexContent=%v; want it on", err, c.MCPIndexContent)
	}
}

func TestBaseURLMustBeAnOrigin(t *testing.T) {
	for _, value := range []string{
		"files.example.test",
		"javascript:alert(1)",
		"https://user:pass@files.example.test",
		"https://files.example.test/prefix",
		"https://files.example.test/?secret=value",
		"https://files.example.test/#fragment",
	} {
		if _, err := Load([]string{"--base-url", value}); err == nil {
			t.Errorf("Load accepted base-url %q", value)
		}
	}

	for _, value := range []string{"http://192.168.1.10:8080", "https://files.example.test/"} {
		if _, err := Load([]string{"--base-url", value}); err != nil {
			t.Errorf("Load rejected base-url %q: %v", value, err)
		}
	}
}

func TestMCPExtractionLimits(t *testing.T) {
	tests := [][]string{
		{"--mcp", "--base-url", "https://files.example.test", "--mcp-workers", "0"},
		{"--mcp", "--base-url", "https://files.example.test", "--mcp-max-analyze-bytes", "-1"},
		{"--mcp", "--base-url", "https://files.example.test", "--mcp-max-text-bytes", "0"},
	}
	for _, args := range tests {
		if _, err := Load(args); err == nil {
			t.Errorf("Load(%q) accepted an unsafe MCP extraction limit", args)
		}
	}
}

func TestLoginAllowSettings(t *testing.T) {
	tests := []struct {
		name        string
		cidrsEnv    string
		privateEnv  string
		args        []string
		wantCIDRs   string
		wantPrivate bool
	}{
		{name: "defaults keep the private ranges", wantPrivate: true},
		{name: "environment", cidrsEnv: "203.0.113.0/24,198.51.100.7", privateEnv: "false", wantCIDRs: "203.0.113.0/24,198.51.100.7"},
		// Compose files write `FOO: ${FOO:-}`; an empty value must mean unset,
		// and must not switch the private ranges off.
		{name: "empty environment is unset", cidrsEnv: "", privateEnv: "", wantPrivate: true},
		{name: "flags", args: []string{"--login-allow-cidrs", "203.0.113.7", "--login-allow-private=false"}, wantCIDRs: "203.0.113.7"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("FILEYARD_LOGIN_ALLOW_CIDRS", tt.cidrsEnv)
			t.Setenv("FILEYARD_LOGIN_ALLOW_PRIVATE", tt.privateEnv)
			c, err := Load(tt.args)
			if err != nil {
				t.Fatal(err)
			}
			if c.LoginAllowCIDRs != tt.wantCIDRs || c.LoginAllowPrivate != tt.wantPrivate {
				t.Errorf("got %q / %v, want %q / %v", c.LoginAllowCIDRs, c.LoginAllowPrivate, tt.wantCIDRs, tt.wantPrivate)
			}
		})
	}
}

func TestMailRequiresBaseURL(t *testing.T) {
	t.Setenv("FILEYARD_SMTP_HOST", "smtp.example.test")
	t.Setenv("FILEYARD_SMTP_FROM", "files@example.test")
	if _, err := Load(nil); err == nil {
		t.Fatal("Load enabled SMTP without a base URL; reset links would follow the Host header")
	}
	if _, err := Load([]string{"--base-url", "https://files.example.test"}); err != nil {
		t.Fatalf("Load with SMTP and base URL: %v", err)
	}
}

func TestPersonalSpacesDefaultOn(t *testing.T) {
	c, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !c.PersonalSpaces {
		t.Error("personal spaces must be on by default")
	}
	t.Setenv("FILEYARD_PERSONAL_SPACES", "false")
	if c, err = Load(nil); err != nil {
		t.Fatal(err)
	}
	if c.PersonalSpaces {
		t.Error("FILEYARD_PERSONAL_SPACES=false did not turn personal spaces off")
	}
}

func TestSnapshotsSource(t *testing.T) {
	for _, v := range []string{"zfs", "off", ""} {
		if _, err := Load([]string{"--data", t.TempDir(), "--snapshots", v}); err != nil {
			t.Errorf("--snapshots %q refused: %v", v, err)
		}
	}
	// A typo must stop startup rather than quietly leave history off.
	if _, err := Load([]string{"--data", t.TempDir(), "--snapshots", "zsf"}); err == nil {
		t.Error("an unknown snapshots value was accepted")
	}
}
