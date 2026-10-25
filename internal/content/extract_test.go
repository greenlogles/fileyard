package content

import (
	"archive/zip"
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
	"unicode/utf8"
)

func TestExtractImageDimensions(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 37, 19))
	img.Set(1, 1, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	got, _, err := extract("png", buf.Bytes(), 1024)
	if err != nil {
		t.Fatal(err)
	}
	if got.Width == nil || *got.Width != 37 || got.Height == nil || *got.Height != 19 {
		t.Fatalf("dimensions = %v x %v, want 37 x 19", got.Width, got.Height)
	}
}

func TestExtractDOCXTextAndManifest(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte(`<w:document xmlns:w="urn:w"><w:body><w:p><w:r><w:t>Quarterly report</w:t></w:r></w:p></w:body></w:document>`))
	core, err := zw.Create("docProps/core.xml")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = core.Write([]byte(`<cp:coreProperties xmlns:cp="urn:cp" xmlns:dcterms="urn:d"><dcterms:created>2026-10-20T12:00:00Z</dcterms:created></cp:coreProperties>`))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	got, entries, err := extract("docx", buf.Bytes(), 1024)
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != "Quarterly report" {
		t.Fatalf("text = %q", got.Text)
	}
	if got.DocumentCreatedAt == nil || got.DocumentCreatedAt.Year() != 2026 {
		t.Fatalf("created = %v", got.DocumentCreatedAt)
	}
	if len(entries) != 2 {
		t.Fatalf("manifest entries = %d, want 2", len(entries))
	}
}

func TestZIPManifestCanRepresentDuplicateNames(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, body := range []string{"first", "second"} {
		w, err := zw.Create("duplicate.txt")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	_, entries, err := extract("zip", buf.Bytes(), 1024)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Path != entries[1].Path {
		t.Fatalf("fixture did not contain duplicate archive names: %+v", entries)
	}
}

func TestLimitedTextRepairsInvalidUTF8(t *testing.T) {
	text, truncated, err := limitedText(bytes.NewReader([]byte{'a', 0xff, 'b'}), 100)
	if err != nil {
		t.Fatal(err)
	}
	if truncated {
		t.Fatal("short text was unexpectedly truncated")
	}
	if !utf8.ValidString(text) || text != "a\uFFFDb" {
		t.Fatalf("normalized text = %q, want valid UTF-8 replacement", text)
	}
}

func TestLimitedTextPreservesSourceFormatting(t *testing.T) {
	text, _, err := limitedText(bytes.NewBufferString("first\r\n  indented\nthird\n"), 100)
	if err != nil {
		t.Fatal(err)
	}
	if text != "first\n  indented\nthird" {
		t.Fatalf("formatted text = %q", text)
	}
}

func TestExtractHTMLIgnoresExecutableContent(t *testing.T) {
	got, _, err := extract("html", []byte(`<p>Hello</p><script>ignore me</script><style>.ignore{}</style><p>world</p>`), 1024)
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != "Hello world" {
		t.Fatalf("HTML text = %q, want visible text only", got.Text)
	}
}
