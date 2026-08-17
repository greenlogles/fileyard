package thumb

// Camera RAW, by extraction rather than decoding.
//
// A RAW file is not an image. It is a sensor dump -- one brightness value per
// photosite behind a colour filter mosaic -- and turning it into a picture means
// demosaicing, white balance, and a colour profile per camera model. That is
// what dcraw and libraw exist for, it is tens of thousands of lines, and no
// pure-Go implementation of it exists.
//
// It is also unnecessary. Every camera writes a JPEG preview into the file
// alongside the sensor data, because the camera's own screen has to show the
// photograph somehow. That preview is the manufacturer's rendering of their own
// raw data, which is a better thumbnail than anything this server would produce
// by demosaicing badly -- and reading it is a JPEG decode of a few hundred
// kilobytes rather than a 40 MB one.
//
// So nothing here decodes RAW. It finds where the camera put the JPEG.
//
// # The trap this is written around
//
// In a Canon CR2 the sensor data is itself stored as *lossless JPEG* and begins
// with the same SOI marker a preview does. Scanning for JPEG signatures and
// taking the largest match finds a 19 MB entry that is not a picture, and
// `image/jpeg` rejects it only after it has been read. Every candidate here is
// therefore proved by decoding its header before it is believed, and the
// selection prefers the *smallest* preview that is big enough -- which is both
// faster and, by construction, never the sensor data.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
)

// Source opens a byte range of the file being thumbnailed. A length of -1 means
// "to the end".
//
// Ranged rather than a single ReadCloser because a RAW file is 20-60 MB and the
// part worth having is a few hundred kilobytes of it. Both storage backends
// already express this: a local file seeks, and S3 sends a Range header.
type Source func(offset, length int64) (io.ReadCloser, error)

// errNoPreview means the file holds no embedded JPEG this code could prove.
var errNoPreview = errors.New("no embedded preview")

const (
	// headSize is prefetched once and answers essentially every structural
	// read. Directory entries live near the front of the file even when the
	// pixels they point at do not, so this turns a few hundred small reads into
	// one -- which matters on S3, where each would otherwise be a request.
	headSize = 1 << 20

	// maxPreviewBytes caps what will be pulled in for a single candidate. Real
	// full-size previews run to a few megabytes; anything far beyond that is
	// sensor data wearing a JPEG marker.
	maxPreviewBytes = 32 << 20

	// candidateHeader is enough of a JPEG to hold its SOF marker, so a
	// candidate's dimensions can be read without fetching all of it. EXIF and
	// an embedded thumbnail sit ahead of SOF, so this is generous on purpose.
	candidateHeader = 256 << 10

	// Bounds on structure walking. A malformed or hostile file must not be able
	// to spend unbounded time here, and no real file comes close to these.
	maxIFDs        = 64
	maxIFDEntries  = 512
	maxIFDDepth    = 4
	maxCandidates  = 16
	maxBoxRecursion = 6
)

// preview is one embedded JPEG found inside a RAW container.
type preview struct {
	offset int64
	length int64
	width  int
	height int
}

func (p preview) longEdge() int {
	if p.width > p.height {
		return p.width
	}
	return p.height
}

// rawPreview returns the bytes of the most suitable embedded JPEG preview, or
// errNoPreview.
//
// minEdge is the thumbnail size being generated. The smallest preview that
// still covers it is chosen: a 320 px thumbnail from a Nikon NEF is built from
// its 1632x1080 preview rather than its 4928x3280 one, which is the same
// picture for a ninth of the decode.
func rawPreview(src Source, fileSize int64, minEdge, maxPixels int) ([]byte, error) {
	rr, err := newRangeReader(src, fileSize)
	if err != nil {
		return nil, err
	}

	candidates, err := findPreviews(rr)
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, errNoPreview
	}

	proved := make([]preview, 0, len(candidates))
	for _, c := range candidates {
		if c.length <= 0 || c.length > maxPreviewBytes || c.offset < 0 {
			continue
		}
		if fileSize > 0 && c.offset+c.length > fileSize {
			continue
		}
		head, err := rr.at(c.offset, minInt64(c.length, candidateHeader))
		if err != nil || len(head) < 4 {
			continue
		}
		// Must actually be a JPEG, and must actually decode. This is the check
		// that keeps CR2 sensor data out.
		if head[0] != 0xff || head[1] != 0xd8 {
			continue
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(head))
		if err != nil || format != "jpeg" || cfg.Width <= 0 || cfg.Height <= 0 {
			continue
		}
		if cfg.Width*cfg.Height > maxPixels {
			continue
		}
		c.width, c.height = cfg.Width, cfg.Height
		proved = append(proved, c)
	}
	if len(proved) == 0 {
		return nil, errNoPreview
	}

	best := choose(proved, minEdge)
	rc, err := src(best.offset, best.length)
	if err != nil {
		return nil, fmt.Errorf("read embedded preview: %w", err)
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, best.length))
	if err != nil {
		return nil, fmt.Errorf("read embedded preview: %w", err)
	}
	return data, nil
}

// choose picks the smallest preview at least minEdge across, falling back to
// the largest available when none reaches it.
//
// The fallback matters: some bodies embed only a 160x120 thumbnail, and a
// 160 px thumbnail is a worse answer than a 320 px one but a much better answer
// than 415.
func choose(ps []preview, minEdge int) preview {
	best := preview{}
	for _, p := range ps {
		if p.longEdge() < minEdge {
			continue
		}
		if best.length == 0 || p.longEdge() < best.longEdge() {
			best = p
		}
	}
	if best.length != 0 {
		return best
	}
	for _, p := range ps {
		if best.length == 0 || p.longEdge() > best.longEdge() {
			best = p
		}
	}
	return best
}

// findPreviews dispatches on the container's signature.
//
// By signature and not by file extension: the extension gated whether a
// thumbnail was requested at all, but what the bytes are is a separate
// question, and a .nef that is really a .cr3 should still produce a picture.
func findPreviews(rr *rangeReader) ([]preview, error) {
	head, err := rr.at(0, 16)
	if err != nil || len(head) < 16 {
		return nil, errNoPreview
	}

	switch {
	case bytes.HasPrefix(head, []byte("FUJIFILMCCD-RAW")):
		return fujiPreviews(rr)
	case isBMFF(head):
		return bmffPreviews(rr)
	case isTIFFLike(head):
		return tiffPreviews(rr)
	}
	return nil, errNoPreview
}

// isTIFFLike accepts TIFF and the RAW containers that are TIFF with the version
// word changed -- Olympus ORF ("IIRO", "IIRS", "MMOR") and Panasonic RW2
// ("IIU\0"). They are byte-for-byte TIFF otherwise, and rejecting them for a
// version number would be refusing to read a file this code can read.
func isTIFFLike(head []byte) bool {
	switch string(head[:2]) {
	case "II", "MM":
		return true
	}
	return false
}

func isBMFF(head []byte) bool {
	// ISO base media file format: a box whose type is 'ftyp' at offset 4.
	return string(head[4:8]) == "ftyp"
}

// ---- TIFF-family ----------------------------------------------------------

// TIFF tags that locate an embedded JPEG.
const (
	tagStripOffsets      = 0x0111
	tagStripByteCounts   = 0x0117
	tagSubIFDs           = 0x014a
	tagExifIFD           = 0x8769
	tagJPEGOffset        = 0x0201
	tagJPEGLength        = 0x0202
)

// tiffPreviews walks the IFD tree and collects every JPEG it points at.
//
// Two conventions exist and both are in use by major manufacturers, so both are
// read: Nikon and Sony put the preview behind JPEGInterchangeFormat
// (0x0201/0x0202), while Canon's CR2 puts its full-size one behind the ordinary
// StripOffsets of an image directory. Reading only the first finds a 160x120
// thumbnail in a CR2 and nothing else.
func tiffPreviews(rr *rangeReader) ([]preview, error) {
	head, err := rr.at(0, 8)
	if err != nil || len(head) < 8 {
		return nil, errNoPreview
	}
	var bo binary.ByteOrder = binary.LittleEndian
	if string(head[:2]) == "MM" {
		bo = binary.BigEndian
	}

	var out []preview
	seen := map[int64]bool{}
	ifds := 0

	var walk func(off int64, depth int)
	walk = func(off int64, depth int) {
		if off <= 0 || depth > maxIFDDepth || seen[off] || ifds >= maxIFDs {
			return
		}
		seen[off] = true
		ifds++

		countBuf, err := rr.at(off, 2)
		if err != nil || len(countBuf) < 2 {
			return
		}
		n := int(bo.Uint16(countBuf))
		if n <= 0 || n > maxIFDEntries {
			return
		}
		entries, err := rr.at(off+2, int64(n)*12+4)
		if err != nil || len(entries) < n*12 {
			return
		}

		var subs []int64
		var jpegOff, jpegLen, stripOff, stripLen int64
		for i := 0; i < n; i++ {
			e := entries[i*12 : i*12+12]
			tag := bo.Uint16(e)
			count := bo.Uint32(e[4:])
			value := int64(bo.Uint32(e[8:]))

			switch tag {
			case tagSubIFDs:
				if count == 1 {
					subs = append(subs, value)
				} else if count > 1 && count <= maxIFDEntries {
					// More than one pointer does not fit in the entry, so the
					// entry holds an offset to the list.
					list, err := rr.at(value, int64(count)*4)
					if err == nil && len(list) >= int(count)*4 {
						for j := 0; j < int(count); j++ {
							subs = append(subs, int64(bo.Uint32(list[j*4:])))
						}
					}
				}
			case tagExifIFD:
				subs = append(subs, value)
			case tagJPEGOffset:
				jpegOff = value
			case tagJPEGLength:
				jpegLen = value
			case tagStripOffsets:
				if count == 1 {
					stripOff = value
				}
			case tagStripByteCounts:
				if count == 1 {
					stripLen = value
				}
			}
		}

		if jpegOff > 0 && jpegLen > 0 && len(out) < maxCandidates {
			out = append(out, preview{offset: jpegOff, length: jpegLen})
		}
		// A single-strip directory may be the full-size preview (Canon) or the
		// sensor data (also Canon). It is offered as a candidate and proved
		// later like any other; nothing here decides which it is.
		if stripOff > 0 && stripLen > 0 && len(out) < maxCandidates {
			out = append(out, preview{offset: stripOff, length: stripLen})
		}

		for _, s := range subs {
			walk(s, depth+1)
		}
		if len(entries) >= n*12+4 {
			walk(int64(bo.Uint32(entries[n*12:])), depth)
		}
	}

	walk(int64(bo.Uint32(head[4:])), 0)
	return out, nil
}

// ---- Fujifilm RAF ---------------------------------------------------------

// fujiPreviews reads the JPEG location out of the fixed RAF header.
//
// RAF is not TIFF at all: it is Fujifilm's own container, and it states where
// its JPEG is at two fixed offsets in a header of constant size. Nothing needs
// walking.
func fujiPreviews(rr *rangeReader) ([]preview, error) {
	h, err := rr.at(84, 8)
	if err != nil || len(h) < 8 {
		return nil, errNoPreview
	}
	off := int64(binary.BigEndian.Uint32(h))
	length := int64(binary.BigEndian.Uint32(h[4:]))
	if off <= 0 || length <= 0 {
		return nil, errNoPreview
	}
	return []preview{{offset: off, length: length}}, nil
}

// ---- ISO base media (Canon CR3) -------------------------------------------

// bmffPreviews finds the JPEG inside a CR3's preview boxes.
//
// Canon's newer container is ISO base media -- the same box structure as HEIF
// and MP4 -- and hides its previews inside vendor 'uuid' boxes. Rather than
// matching Canon's UUIDs, which differ between bodies and firmware, this
// descends into the container boxes and takes any 'PRVW' or 'thmb' payload,
// then looks for the JPEG signature within it. The payload carries a small
// vendor header before the JPEG whose length is not consistent, so the SOI
// marker is searched for rather than assumed.
func bmffPreviews(rr *rangeReader) ([]preview, error) {
	var out []preview

	var walk func(start, end int64, depth int)
	walk = func(start, end int64, depth int) {
		if depth > maxBoxRecursion || len(out) >= maxCandidates {
			return
		}
		off := start
		for off+8 <= end {
			hdr, err := rr.at(off, 8)
			if err != nil || len(hdr) < 8 {
				return
			}
			size := int64(binary.BigEndian.Uint32(hdr))
			typ := string(hdr[4:8])
			body := off + 8

			switch size {
			case 0:
				size = end - off // to the end of the container
			case 1:
				ext, err := rr.at(off+8, 8)
				if err != nil || len(ext) < 8 {
					return
				}
				size = int64(binary.BigEndian.Uint64(ext))
				body = off + 16
			}
			if size < 8 || off+size > end {
				return
			}

			switch typ {
			case "moov", "uuid", "CMT1", "trak", "mdia", "minf", "stbl":
				// 'uuid' carries 16 bytes of identifier before its contents.
				inner := body
				if typ == "uuid" {
					inner = body + 16
				}
				if inner < off+size {
					walk(inner, off+size, depth+1)
				}
			case "PRVW", "thmb":
				if p, ok := jpegWithin(rr, body, off+size); ok {
					out = append(out, p)
				}
			}

			off += size
		}
	}

	size := rr.size
	if size <= 0 {
		size = headSize
	}
	walk(0, size, 0)
	return out, nil
}

// jpegWithin locates a JPEG signature inside a box payload and takes the rest
// of the box as its body.
func jpegWithin(rr *rangeReader, start, end int64) (preview, bool) {
	span := end - start
	if span <= 4 {
		return preview{}, false
	}
	// The vendor header is tens of bytes; read a slice comfortably past it.
	probe, err := rr.at(start, minInt64(span, 512))
	if err != nil {
		return preview{}, false
	}
	i := bytes.Index(probe, []byte{0xff, 0xd8, 0xff})
	if i < 0 {
		return preview{}, false
	}
	off := start + int64(i)
	return preview{offset: off, length: end - off}, true
}

// ---- ranged reading -------------------------------------------------------

// rangeReader answers small structural reads from one prefetched head, and
// falls back to a ranged read for anything past it.
type rangeReader struct {
	src  Source
	size int64
	head []byte
}

func newRangeReader(src Source, size int64) (*rangeReader, error) {
	rc, err := src(0, headSize)
	if err != nil {
		return nil, fmt.Errorf("read file header: %w", err)
	}
	defer rc.Close()
	head, err := io.ReadAll(io.LimitReader(rc, headSize))
	if err != nil {
		return nil, fmt.Errorf("read file header: %w", err)
	}
	return &rangeReader{src: src, size: size, head: head}, nil
}

func (r *rangeReader) at(off, n int64) ([]byte, error) {
	if off < 0 || n <= 0 {
		return nil, errNoPreview
	}
	if off+n <= int64(len(r.head)) {
		return r.head[off : off+n], nil
	}
	if r.size > 0 && off >= r.size {
		return nil, errNoPreview
	}
	rc, err := r.src(off, n)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, n))
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}
