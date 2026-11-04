package content

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/xml"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eyevinn/mp4ff/mp4"
	ebml "github.com/at-wat/ebml-go"
	"github.com/at-wat/ebml-go/webm"
	"github.com/greenlogles/fileyard/internal/files"
	pdf "github.com/ledongthuc/pdf"
	"github.com/rwcarlsen/goexif/exif"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
	"golang.org/x/net/html"
)

type extracted struct {
	MIMEType          string
	Width             *int64
	Height            *int64
	DurationMS        *int64
	VideoCodec        string
	AudioCodec        string
	CapturedAt        *time.Time
	DocumentCreatedAt *time.Time
	Text              string
	TextTruncated     bool
	Error             string
}

func readBounded(r io.Reader, max int64) ([]byte, error) {
	if max <= 0 || max == int64(^uint64(0)>>1) {
		return io.ReadAll(r)
	}
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("analysis input exceeds %d bytes", max)
	}
	return b, nil
}

func extract(ext string, data []byte, maxText int64) (out extracted, entries []ArchiveEntry, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("extract metadata: %v", p)
		}
	}()
	ext = strings.ToLower(ext)
	out.MIMEType = http.DetectContentType(first(data, 512))

	switch ext {
	case "jpg", "jpeg", "png", "gif", "webp", "bmp", "tif", "tiff":
		cfg, _, e := image.DecodeConfig(bytes.NewReader(data))
		if e == nil {
			w, h := int64(cfg.Width), int64(cfg.Height)
			out.Width, out.Height = &w, &h
		}
		if x, e := exif.Decode(bytes.NewReader(data)); e == nil {
			if t, e := x.DateTime(); e == nil {
				utc := t.UTC()
				out.CapturedAt = &utc
			}
		}
	case "mp4", "m4v", "mov", "m4a":
		extractMP4(data, &out)
	case "webm", "mkv":
		extractMatroska(data, &out)
	case "pdf":
		r, e := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
		if e != nil {
			return out, nil, e
		}
		plain, e := r.GetPlainText()
		if e != nil {
			return out, nil, e
		}
		out.Text, out.TextTruncated, e = limitedText(plain, maxText)
		if created := r.Trailer().Key("Info").Key("CreationDate").Text(); created != "" {
			out.DocumentCreatedAt = parsePDFDate(created)
		}
		return out, nil, e
	case "docx", "xlsx", "pptx", "odt", "ods", "epub":
		out.Text, out.TextTruncated, out.DocumentCreatedAt, entries, err = extractZIPDocument(ext, data, maxText)
		return out, entries, err
	case "zip":
		entries, err = zipManifest(data)
		return out, entries, err
	case "tar", "tgz", "gz":
		entries, err = tarManifest(ext, data)
		return out, entries, err
	case "html", "htm", "xhtml":
		out.Text, out.TextTruncated, err = extractHTML(bytes.NewReader(data), maxText)
		return out, nil, err
	}

	if isPlainText(ext, data) {
		out.Text, out.TextTruncated, err = limitedText(bytes.NewReader(data), maxText)
	}
	return out, entries, err
}

func first(b []byte, n int) []byte {
	if len(b) < n {
		return b
	}
	return b[:n]
}

func isPlainText(ext string, data []byte) bool {
	if files.IsText(ext) {
		return true
	}
	return utf8.Valid(data) && strings.HasPrefix(http.DetectContentType(first(data, 512)), "text/")
}

func limitedText(r io.Reader, max int64) (string, bool, error) {
	if max < 1 {
		max = 1 << 20
	}
	limit := max
	if max < int64(^uint64(0)>>1) {
		limit++
	}
	b, err := io.ReadAll(io.LimitReader(r, limit))
	if err != nil {
		return "", false, err
	}
	truncated := int64(len(b)) > max
	if truncated {
		b = b[:max]
		for len(b) > 0 && !utf8.Valid(b) {
			b = b[:len(b)-1]
		}
	}
	return normalizeText(string(b)), truncated, nil
}

func extractHTML(r io.Reader, max int64) (string, bool, error) {
	z := html.NewTokenizer(r)
	var b strings.Builder
	skipDepth := 0
	for {
		switch z.Next() {
		case html.ErrorToken:
			if err := z.Err(); err != nil && err != io.EOF {
				return "", false, err
			}
			return limitedText(strings.NewReader(cleanText(b.String())), max)
		case html.StartTagToken:
			name, _ := z.TagName()
			if nameIsExcludedHTML(name) {
				skipDepth++
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			if nameIsExcludedHTML(name) && skipDepth > 0 {
				skipDepth--
			}
		case html.TextToken:
			if skipDepth != 0 {
				continue
			}
			b.Write(z.Text())
			b.WriteByte(' ')
		}
	}
}

func nameIsExcludedHTML(name []byte) bool {
	return bytes.EqualFold(name, []byte("script")) || bytes.EqualFold(name, []byte("style")) || bytes.EqualFold(name, []byte("noscript"))
}

func extractZIPDocument(ext string, data []byte, maxText int64) (string, bool, *time.Time, []ArchiveEntry, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", false, nil, nil, err
	}
	manifest := make([]ArchiveEntry, 0, min(len(zr.File), 10000))
	var b strings.Builder
	var created *time.Time
	var xmlBytes int64
	// A small compressed Office document can claim terabytes of expanded XML.
	// Bound aggregate decompression separately from the input-file cap.
	xmlBudget := maxText
	if xmlBudget > 8<<20 {
		xmlBudget = 64 << 20
	} else {
		xmlBudget *= 8
	}
	if xmlBudget < 16<<20 {
		xmlBudget = 16 << 20
	}
	if xmlBudget > 64<<20 {
		xmlBudget = 64 << 20
	}
	for i, f := range zr.File {
		if i >= 10000 {
			break
		}
		t := f.Modified.UTC()
		manifest = append(manifest, ArchiveEntry{Path: f.Name, Size: int64(f.UncompressedSize64), IsDir: f.FileInfo().IsDir(), ModifiedAt: &t})
		name := filepath.ToSlash(f.Name)
		if name == "docProps/core.xml" || name == "meta.xml" {
			rc, e := f.Open()
			if e == nil {
				created = xmlCreatedTime(io.LimitReader(rc, 1<<20))
				rc.Close()
			}
		}
		if !documentXML(ext, name) || f.FileInfo().IsDir() || f.UncompressedSize64 > 16<<20 {
			continue
		}
		remaining := xmlBudget - xmlBytes
		if remaining <= 0 {
			continue
		}
		partLimit := min(int64(16<<20), remaining)
		if f.UncompressedSize64 > uint64(partLimit) {
			continue
		}
		rc, e := f.Open()
		if e != nil {
			continue
		}
		// ZIP size fields are attacker-controlled. Count bytes actually produced
		// by the decompressor so forged headers cannot bypass the aggregate cap.
		part, readErr := io.ReadAll(io.LimitReader(rc, partLimit+1))
		rc.Close()
		xmlBytes += int64(len(part))
		if readErr != nil || int64(len(part)) > partLimit {
			continue
		}
		text, e := xmlText(bytes.NewReader(part))
		if e == nil {
			b.WriteString(text)
			b.WriteByte(' ')
		}
	}
	text, truncated, err := limitedText(strings.NewReader(b.String()), maxText)
	return text, truncated, created, manifest, err
}

func documentXML(ext, name string) bool {
	switch ext {
	case "docx":
		return strings.HasPrefix(name, "word/") && strings.HasSuffix(name, ".xml")
	case "xlsx":
		return (strings.HasPrefix(name, "xl/worksheets/") || name == "xl/sharedStrings.xml") && strings.HasSuffix(name, ".xml")
	case "pptx":
		return strings.HasPrefix(name, "ppt/slides/slide") && strings.HasSuffix(name, ".xml")
	case "odt", "ods":
		return name == "content.xml"
	case "epub":
		lower := strings.ToLower(name)
		return strings.HasSuffix(lower, ".xhtml") || strings.HasSuffix(lower, ".html") || strings.HasSuffix(lower, ".htm")
	}
	return false
}

func xmlText(r io.Reader) (string, error) {
	d := xml.NewDecoder(r)
	var b strings.Builder
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if text, ok := tok.(xml.CharData); ok {
			b.Write(text)
			b.WriteByte(' ')
		}
	}
	return cleanText(b.String()), nil
}

func xmlCreatedTime(r io.Reader) *time.Time {
	d := xml.NewDecoder(r)
	for {
		tok, err := d.Token()
		if err != nil {
			return nil
		}
		start, ok := tok.(xml.StartElement)
		if !ok || (start.Name.Local != "created" && start.Name.Local != "creation-date") {
			continue
		}
		var text string
		if d.DecodeElement(&text, &start) == nil {
			return parseTime(strings.TrimSpace(text))
		}
	}
}

func zipManifest(data []byte) ([]ArchiveEntry, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	limit := min(len(zr.File), 10000)
	out := make([]ArchiveEntry, 0, limit)
	for _, f := range zr.File[:limit] {
		t := f.Modified.UTC()
		out = append(out, ArchiveEntry{Path: f.Name, Size: int64(f.UncompressedSize64), IsDir: f.FileInfo().IsDir(), ModifiedAt: &t})
	}
	return out, nil
}

func tarManifest(ext string, data []byte) ([]ArchiveEntry, error) {
	var r io.Reader = bytes.NewReader(data)
	if ext == "tgz" || ext == "gz" {
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		r = io.LimitReader(gz, 256<<20)
	}
	tr := tar.NewReader(r)
	var out []ArchiveEntry
	for len(out) < 10000 {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		var modified *time.Time
		if !h.ModTime.IsZero() {
			t := h.ModTime.UTC()
			modified = &t
		}
		out = append(out, ArchiveEntry{Path: h.Name, Size: h.Size, IsDir: h.FileInfo().IsDir(), ModifiedAt: modified})
	}
	return out, nil
}

func extractMP4(data []byte, out *extracted) {
	f, err := mp4.DecodeFile(bytes.NewReader(data), mp4.WithDecodeMode(mp4.DecModeLazyMdat))
	if err != nil || f.Moov == nil {
		return
	}
	if f.Moov.Mvhd != nil && f.Moov.Mvhd.Timescale > 0 {
		d := int64(f.Moov.Mvhd.Duration * 1000 / uint64(f.Moov.Mvhd.Timescale))
		out.DurationMS = &d
		if f.Moov.Mvhd.CreationTime > uint64(mp4.EpochDiffS) {
			t := time.Unix(int64(f.Moov.Mvhd.CreationTime)-mp4.EpochDiffS, 0).UTC()
			out.CapturedAt = &t
		}
	}
	for _, trak := range f.Moov.Traks {
		if trak == nil || trak.Tkhd == nil || trak.Mdia == nil || trak.Mdia.Minf == nil || trak.Mdia.Minf.Stbl == nil || trak.Mdia.Minf.Stbl.Stsd == nil {
			continue
		}
		stsd := trak.Mdia.Minf.Stbl.Stsd
		for _, child := range stsd.Children {
			switch child.(type) {
			case *mp4.VisualSampleEntryBox:
				w, h := int64(uint32(trak.Tkhd.Width)>>16), int64(uint32(trak.Tkhd.Height)>>16)
				out.Width, out.Height, out.VideoCodec = &w, &h, child.Type()
			case *mp4.AudioSampleEntryBox:
				out.AudioCodec = child.Type()
			}
		}
	}
}

func extractMatroska(data []byte, out *extracted) {
	var doc struct {
		Header  webm.EBMLHeader `ebml:"EBML"`
		Segment struct {
			Info   webm.Info   `ebml:"Info"`
			Tracks webm.Tracks `ebml:"Tracks"`
		} `ebml:"Segment"`
	}
	if err := ebml.Unmarshal(bytes.NewReader(data), &doc); err != nil {
		return
	}
	scale := doc.Segment.Info.TimecodeScale
	if scale == 0 {
		scale = 1_000_000
	}
	if doc.Segment.Info.Duration > 0 {
		d := int64(doc.Segment.Info.Duration * float64(scale) / 1_000_000)
		out.DurationMS = &d
	}
	if !doc.Segment.Info.DateUTC.IsZero() {
		t := doc.Segment.Info.DateUTC.UTC()
		out.CapturedAt = &t
	}
	for _, track := range doc.Segment.Tracks.TrackEntry {
		if track.Video != nil {
			w, h := int64(track.Video.PixelWidth), int64(track.Video.PixelHeight)
			out.Width, out.Height, out.VideoCodec = &w, &h, track.CodecID
		}
		if track.Audio != nil {
			out.AudioCodec = track.CodecID
		}
	}
}

func parsePDFDate(raw string) *time.Time {
	raw = strings.TrimPrefix(raw, "D:")
	if len(raw) >= 14 {
		if t, err := time.Parse("20060102150405", raw[:14]); err == nil {
			u := t.UTC()
			return &u
		}
	}
	return parseTime(raw)
}

func parseTime(raw string) *time.Time {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, raw); err == nil {
			u := t.UTC()
			return &u
		}
	}
	return nil
}
