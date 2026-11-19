package files

import "testing"

func TestInlineContentTypeIsAnAllowlist(t *testing.T) {
	cases := []struct {
		ext    string
		wantCT string
		wantOK bool
	}{
		{"jpg", "image/jpeg", true},
		{"mp4", "video/mp4", true},
		{"mp3", "audio/mpeg", true},
		{"pdf", "application/pdf", true},
		{"txt", "text/plain; charset=utf-8", true},
		// Script-capable formats must never keep their real type inline: from
		// the app's origin they satisfy script-src 'self'.
		{"html", "text/plain; charset=utf-8", true},
		{"xhtml", "text/plain; charset=utf-8", true},
		{"js", "text/plain; charset=utf-8", true},
		{"css", "text/plain; charset=utf-8", true},
		{"xml", "text/plain; charset=utf-8", true},
		// Kept as an image so <img> draws it; safe only with NeedsSandbox.
		{"svg", "image/svg+xml", true},
		// Not on the list at all: download only.
		{"zip", "", false},
		{"docx", "", false},
		{"shtml", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		ct, ok := InlineContentType(c.ext)
		if ct != c.wantCT || ok != c.wantOK {
			t.Errorf("InlineContentType(%q) = (%q, %v), want (%q, %v)", c.ext, ct, ok, c.wantCT, c.wantOK)
		}
	}
}

// Every inline type that can carry script is either neutralized to text/plain
// or sandboxed. A new image type with script must not slip between the two.
func TestScriptCapableInlineTypesAreSandboxed(t *testing.T) {
	for ext := range browserNativeImage {
		ct, ok := InlineContentType(ext)
		if ok && ct == "image/svg+xml" && !NeedsSandbox(ext) {
			t.Errorf("%s is served inline as %s without the sandbox policy", ext, ct)
		}
	}
	if !NeedsSandbox("svg") {
		t.Error("svg must be sandboxed")
	}
}
