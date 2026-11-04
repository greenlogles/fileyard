package thumb

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"strings"
	"testing"
)

// These cover the guards and the selection rule. What they do not cover is
// whether real cameras lay their files out the way this parser expects -- a
// fixture written here agrees with the parser by construction. That is what
// samples_test.go and FILEYARD_TEST_SAMPLES are for.

// tiffBuilder assembles a little-endian TIFF, so a test can place exactly the
// tags it wants to exercise.
type tiffBuilder struct {
	ifds  [][]tiffEntry
	blobs []blob
}

type tiffEntry struct {
	tag   uint16
	value uint32
}

type blob struct {
	offset int
	data   []byte
}

const tiffHeaderLen = 8

// tag adds an entry to the current (last) IFD.
func (b *tiffBuilder) tag(tag uint16, value uint32) *tiffBuilder {
	if len(b.ifds) == 0 {
		b.ifds = append(b.ifds, nil)
	}
	last := len(b.ifds) - 1
	b.ifds[last] = append(b.ifds[last], tiffEntry{tag: tag, value: value})
	return b
}

// nextIFD starts another directory, chained from the current one. Real files
// use the chain for exactly this -- a second image directory holding another
// preview -- and a test with only one IFD cannot express three candidates.
func (b *tiffBuilder) nextIFD() *tiffBuilder {
	b.ifds = append(b.ifds, nil)
	return b
}

// blobAt places raw bytes at a chosen offset, which is how a preview gets to
// sit somewhere an IFD entry can point at.
func (b *tiffBuilder) blobAt(offset int, data []byte) *tiffBuilder {
	b.blobs = append(b.blobs, blob{offset: offset, data: data})
	return b
}

func (b *tiffBuilder) build() []byte {
	offsets := make([]int, len(b.ifds))
	at := tiffHeaderLen
	for i, entries := range b.ifds {
		offsets[i] = at
		at += 2 + len(entries)*12 + 4
	}

	size := at
	for _, bl := range b.blobs {
		if end := bl.offset + len(bl.data); end > size {
			size = end
		}
	}
	out := make([]byte, size)

	copy(out, "II")
	binary.LittleEndian.PutUint16(out[2:], 42)
	binary.LittleEndian.PutUint32(out[4:], uint32(tiffHeaderLen))

	for i, entries := range b.ifds {
		off := offsets[i]
		binary.LittleEndian.PutUint16(out[off:], uint16(len(entries)))
		for j, e := range entries {
			p := off + 2 + j*12
			binary.LittleEndian.PutUint16(out[p:], e.tag)
			binary.LittleEndian.PutUint16(out[p+2:], 4) // LONG
			binary.LittleEndian.PutUint32(out[p+4:], 1)
			binary.LittleEndian.PutUint32(out[p+8:], e.value)
		}
		next := uint32(0)
		if i+1 < len(b.ifds) {
			next = uint32(offsets[i+1])
		}
		binary.LittleEndian.PutUint32(out[off+2+len(entries)*12:], next)
	}

	for _, bl := range b.blobs {
		copy(out[bl.offset:], bl.data)
	}
	return out
}

func jpegBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 128, 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func bytesSource(b []byte) Source {
	return func(offset, length int64) (io.ReadCloser, error) {
		if offset < 0 || offset > int64(len(b)) {
			return nil, io.EOF
		}
		rest := b[offset:]
		if length >= 0 && length < int64(len(rest)) {
			rest = rest[:length]
		}
		return io.NopCloser(bytes.NewReader(rest)), nil
	}
}

func TestSensorDataIsNotMistakenForAPreview(t *testing.T) {
	// A Canon CR2 in miniature: the real preview, and a much larger blob that
	// also opens with an SOI marker but is lossless-JPEG sensor data that
	// image/jpeg cannot read. Taking the biggest match would take the wrong one.
	preview := jpegBytes(t, 800, 600)
	sensor := make([]byte, 2<<20)
	sensor[0], sensor[1], sensor[2] = 0xff, 0xd8, 0xff
	for i := 3; i < len(sensor); i++ {
		sensor[i] = byte(i)
	}

	const previewAt, sensorAt = 4096, 1 << 20
	raw := (&tiffBuilder{}).
		tag(tagStripOffsets, sensorAt).
		tag(tagStripByteCounts, uint32(len(sensor))).
		tag(tagJPEGOffset, previewAt).
		tag(tagJPEGLength, uint32(len(preview))).
		blobAt(previewAt, preview).
		blobAt(sensorAt, sensor).
		build()

	got, err := rawPreview(bytesSource(raw), int64(len(raw)), int(SizeSmall), 100<<20)
	if err != nil {
		t.Fatalf("no preview found: %v", err)
	}
	if !bytes.Equal(got, preview) {
		t.Fatalf("picked %d bytes, want the %d-byte preview", len(got), len(preview))
	}
}

func TestSensorDataAloneIsReportedAsNoPreview(t *testing.T) {
	// The case the decode proof exists for, as opposed to the selection rule:
	// a file whose only JPEG-looking payload is sensor data. Believing it would
	// mean pulling megabytes off disk to hand image/jpeg something it cannot
	// read -- on every request, since nothing is cached when generation fails.
	sensor := make([]byte, 4<<20)
	sensor[0], sensor[1], sensor[2] = 0xff, 0xd8, 0xff
	for i := 3; i < len(sensor); i++ {
		sensor[i] = byte(i)
	}
	const sensorAt = 1 << 20
	raw := (&tiffBuilder{}).
		tag(tagStripOffsets, sensorAt).
		tag(tagStripByteCounts, uint32(len(sensor))).
		blobAt(sensorAt, sensor).
		build()

	var read int64
	counting := func(offset, length int64) (io.ReadCloser, error) {
		rc, err := bytesSource(raw)(offset, length)
		if err != nil {
			return nil, err
		}
		return &countingReader{ReadCloser: rc, n: &read}, nil
	}

	if _, err := rawPreview(counting, int64(len(raw)), int(SizeSmall), 100<<20); !errors.Is(err, errNoPreview) {
		t.Fatalf("got %v, want errNoPreview", err)
	}
	if limit := int64(headSize + candidateHeader + 4096); read > limit {
		t.Errorf("read %d bytes proving a non-preview; expected under %d", read, limit)
	}
}

func TestSmallestSufficientPreviewIsChosen(t *testing.T) {
	// A Nikon NEF carries both. Decoding the 4928x3280 to make a 320px
	// thumbnail is nine times the work for the same picture.
	small := jpegBytes(t, 160, 120)
	medium := jpegBytes(t, 1632, 1080)
	large := jpegBytes(t, 3000, 2000)

	const smallAt, mediumAt, largeAt = 4096, 1 << 16, 1 << 18
	raw := (&tiffBuilder{}).
		tag(tagJPEGOffset, smallAt).
		tag(tagJPEGLength, uint32(len(small))).
		tag(tagStripOffsets, mediumAt).
		tag(tagStripByteCounts, uint32(len(medium))).
		nextIFD().
		tag(tagStripOffsets, largeAt).
		tag(tagStripByteCounts, uint32(len(large))).
		blobAt(smallAt, small).
		blobAt(mediumAt, medium).
		blobAt(largeAt, large).
		build()

	got, err := rawPreview(bytesSource(raw), int64(len(raw)), int(SizeSmall), 100<<20)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(got, large) {
		t.Fatal("chose the 3000x2000 preview; the 1632x1080 one already covers a 320px thumbnail")
	}
	if !bytes.Equal(got, medium) {
		t.Fatalf("chose a %d-byte preview, want the %d-byte 1632x1080 one", len(got), len(medium))
	}
}

func TestFallsBackToTheLargestWhenNothingIsBigEnough(t *testing.T) {
	// Some bodies embed only a 160x120 thumbnail. A small thumbnail beats a 415.
	tiny := jpegBytes(t, 160, 120)
	const at = 4096
	raw := (&tiffBuilder{}).
		tag(tagJPEGOffset, at).
		tag(tagJPEGLength, uint32(len(tiny))).
		blobAt(at, tiny).
		build()

	got, err := rawPreview(bytesSource(raw), int64(len(raw)), int(SizeSmall), 100<<20)
	if err != nil {
		t.Fatalf("no preview found: %v", err)
	}
	if !bytes.Equal(got, tiny) {
		t.Fatal("did not fall back to the only preview present")
	}
}

func TestPreviewLargerThanTheGuardIsRefused(t *testing.T) {
	valid := jpegBytes(t, 800, 600)
	const at = 4096
	raw := (&tiffBuilder{}).
		tag(tagJPEGOffset, at).
		tag(tagJPEGLength, maxPreviewBytes+1).
		blobAt(at, valid).
		build()

	if _, err := rawPreview(bytesSource(raw), int64(len(raw)), int(SizeSmall), 100<<20); !errors.Is(err, errNoPreview) {
		t.Fatalf("got %v, want errNoPreview", err)
	}
}

func TestPreviewOverThePixelLimitIsRefused(t *testing.T) {
	// The pixel-bomb guard applies to the preview too: it is attacker-supplied
	// like everything else in the file.
	big := jpegBytes(t, 2000, 2000)
	const at = 4096
	raw := (&tiffBuilder{}).
		tag(tagJPEGOffset, at).
		tag(tagJPEGLength, uint32(len(big))).
		blobAt(at, big).
		build()

	if _, err := rawPreview(bytesSource(raw), int64(len(raw)), int(SizeSmall), 1000); !errors.Is(err, errNoPreview) {
		t.Fatalf("got %v, want errNoPreview", err)
	}
}

func TestAnIFDPointingAtItselfTerminates(t *testing.T) {
	// A malformed or hostile file must not be able to spin here. The test
	// passing at all is the assertion; without the visited set it hangs.
	raw := (&tiffBuilder{}).tag(tagJPEGOffset, 0).build()
	binary.LittleEndian.PutUint32(raw[len(raw)-4:], tiffHeaderLen) // next IFD = this IFD

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = rawPreview(bytesSource(raw), int64(len(raw)), int(SizeSmall), 100<<20)
	}()
	<-done
}

func TestAPlainJPEGHasNoEmbeddedPreview(t *testing.T) {
	// It must report "nothing here" rather than an error, because the caller
	// distinguishes the two: one falls through to the ordinary decoder, the
	// other fails the request.
	if _, err := rawPreview(bytesSource(jpegBytes(t, 64, 64)), 0, int(SizeSmall), 100<<20); !errors.Is(err, errNoPreview) {
		t.Fatalf("got %v, want errNoPreview", err)
	}
}

func TestFujiHeaderNamesItsJPEGDirectly(t *testing.T) {
	preview := jpegBytes(t, 1000, 800)
	const at = 4096
	raf := make([]byte, at+len(preview))
	copy(raf, "FUJIFILMCCD-RAW ")
	binary.BigEndian.PutUint32(raf[84:], at)
	binary.BigEndian.PutUint32(raf[88:], uint32(len(preview)))
	copy(raf[at:], preview)

	got, err := rawPreview(bytesSource(raf), int64(len(raf)), int(SizeSmall), 100<<20)
	if err != nil {
		t.Fatalf("no preview found: %v", err)
	}
	if !bytes.Equal(got, preview) {
		t.Fatal("did not read the JPEG the RAF header points at")
	}
}

func TestOnlyTheHeadIsReadForStructure(t *testing.T) {
	// The point of the ranged source: a 40 MB RAW must not be pulled into
	// memory to find a 300 KB preview.
	preview := jpegBytes(t, 1600, 1200)
	const at = 8 << 20
	raw := (&tiffBuilder{}).
		tag(tagJPEGOffset, at).
		tag(tagJPEGLength, uint32(len(preview))).
		blobAt(at, preview).
		blobAt(20<<20, []byte{1}). // pad the file out to 20 MB
		build()

	var read int64
	counting := func(offset, length int64) (io.ReadCloser, error) {
		rc, err := bytesSource(raw)(offset, length)
		if err != nil {
			return nil, err
		}
		return &countingReader{ReadCloser: rc, n: &read}, nil
	}

	if _, err := rawPreview(counting, int64(len(raw)), int(SizeSmall), 100<<20); err != nil {
		t.Fatal(err)
	}
	// The head, one candidate probe, and the preview itself.
	if limit := int64(headSize + candidateHeader + len(preview) + 4096); read > limit {
		t.Errorf("read %d bytes of a %d-byte file; expected under %d", read, len(raw), limit)
	}
	t.Logf("read %d KB of a %d KB file", read/1024, len(raw)/1024)
}

type countingReader struct {
	io.ReadCloser
	n *int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	*c.n += int64(n)
	return n, err
}

func TestHEICIsRegisteredAsAFormat(t *testing.T) {
	// There is no committed HEIC fixture -- nothing here can encode one, and
	// shipping someone else's photograph to test with is not worth it. So this
	// asserts the next best thing: that an HEIC header reaches the HEIC decoder
	// rather than falling through as an unknown format.
	//
	// Without it, a dependency bump or a dropped import would turn every HEIC
	// thumbnail back into a 415 and no test would notice. Real decoding is
	// covered by samples_test.go against FILEYARD_TEST_SAMPLES.
	header := make([]byte, 32)
	copy(header[4:], "ftypheic")

	_, format, err := image.DecodeConfig(bytes.NewReader(header))
	if err == nil {
		t.Fatal("32 bytes of header should not decode as a whole image")
	}
	if errors.Is(err, image.ErrFormat) {
		t.Fatal("HEIC is not registered: the header was not recognised at all")
	}
	if format != "" && !strings.HasPrefix(format, "heic") {
		t.Fatalf("HEIC header claimed by %q", format)
	}
}
