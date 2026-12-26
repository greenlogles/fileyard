// Package content maintains the rebuildable metadata and full-text index used
// by MCP. It never runs on the filesystem scanner's hot path: a bounded worker
// pool fills this cache after the scanner has recorded cheap size/mtime data.
package content

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/files"
	"github.com/greenlogles/fileyard/internal/index"
)

type Config struct {
	Workers      int
	MaxFileBytes int64
	MaxTextBytes int64
	// IndexContent enables the background sweep and lets search match
	// extracted text. Off, Ensure still analyzes one file on demand, but
	// nothing reads the whole tree and search covers names and paths only.
	IndexContent bool
	// HasRoom pauses the sweep while the disk is nearly full: the extracted
	// text goes into the database. Nil means always.
	HasRoom func() bool
}

type Service struct {
	db          *db.DB
	files       *files.Service
	idx         *index.Scanner
	log         *slog.Logger
	cfg         Config
	analysisKey string
	sem         chan struct{}
}

// Bump this when extraction behavior changes in a way that should rebuild
// cached text or metadata for unchanged files. Limits are part of the key too,
// so increasing them takes effect without requiring users to touch each file.
const extractorVersion = 1

func New(database *db.DB, fileSvc *files.Service, idx *index.Scanner, cfg Config, log *slog.Logger) *Service {
	if cfg.Workers < 1 {
		cfg.Workers = 1
	}
	if cfg.MaxTextBytes < 1 {
		cfg.MaxTextBytes = 1 << 20
	}
	if log == nil {
		log = slog.Default()
	}
	key := fmt.Sprintf("v%d:file=%d:text=%d", extractorVersion, cfg.MaxFileBytes, cfg.MaxTextBytes)
	return &Service{db: database, files: fileSvc, idx: idx, cfg: cfg, log: log,
		analysisKey: key, sem: make(chan struct{}, cfg.Workers)}
}

// IndexesContent reports whether search matches extracted file text.
func (s *Service) IndexesContent() bool { return s != nil && s.cfg.IndexContent }

type Analysis struct {
	FileID            string     `json:"fileId"`
	SpaceID           string     `json:"spaceId"`
	Path              string     `json:"path"`
	Name              string     `json:"name"`
	Extension         string     `json:"extension,omitempty"`
	Size              int64      `json:"size"`
	ModifiedAt        time.Time  `json:"modifiedAt"`
	FirstIndexedAt    time.Time  `json:"firstIndexedAt"`
	ETag              string     `json:"etag"`
	MIMEType          string     `json:"mimeType,omitempty"`
	Width             *int64     `json:"width,omitempty"`
	Height            *int64     `json:"height,omitempty"`
	DurationMS        *int64     `json:"durationMs,omitempty"`
	VideoCodec        string     `json:"videoCodec,omitempty"`
	AudioCodec        string     `json:"audioCodec,omitempty"`
	CapturedAt        *time.Time `json:"capturedAt,omitempty"`
	DocumentCreatedAt *time.Time `json:"documentCreatedAt,omitempty"`
	AnalyzedAt        *time.Time `json:"analyzedAt,omitempty"`
	TextAvailable     bool       `json:"textAvailable"`
	TextTruncated     bool       `json:"textTruncated,omitempty"`
	AnalysisError     string     `json:"analysisError,omitempty"`
	AnalysisPending   bool       `json:"analysisPending,omitempty"`
	Text              string     `json:"-"`
}

type ArchiveEntry struct {
	Path       string     `json:"path"`
	Size       int64      `json:"size"`
	IsDir      bool       `json:"isDir"`
	ModifiedAt *time.Time `json:"modifiedAt,omitempty"`
}

type pendingFile struct {
	ID      string
	SpaceID string
	Path    string
	ETag    string
	Ext     string
	Size    int64
}

// Run continually fills missing or stale cache rows. A batch is allowed to
// finish before the next query so the same leading rows cannot be enqueued
// repeatedly while workers are still reading them.
func (s *Service) Run(ctx context.Context) {
	if !s.cfg.IndexContent {
		return
	}
	for {
		var (
			batch []pendingFile
			err   error
		)
		if s.cfg.HasRoom == nil || s.cfg.HasRoom() {
			batch, err = s.pending(ctx, 100)
		}
		if err != nil {
			s.log.Warn("could not list files pending MCP analysis", "error", err)
		} else if len(batch) > 0 {
			var wg sync.WaitGroup
			for _, f := range batch {
				f := f
				wg.Add(1)
				go func() {
					defer wg.Done()
					if err := s.analyze(ctx, f); err != nil && !errors.Is(err, context.Canceled) {
						s.log.Debug("MCP file analysis failed", "space", f.SpaceID, "path", f.Path, "error", err)
					}
				}()
			}
			wg.Wait()
			if len(batch) == 100 {
				continue
			}
		}

		timer := time.NewTimer(time.Minute)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (s *Service) pending(ctx context.Context, limit int) ([]pendingFile, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.id, f.space_id, f.path, f.etag, f.ext, f.size
		FROM files f
		LEFT JOIN file_analysis a ON a.file_id = f.id AND a.etag = f.etag AND a.analysis_key = ?
		WHERE f.is_dir = 0 AND a.file_id IS NULL
		ORDER BY f.indexed_at, f.id LIMIT ?`, s.analysisKey, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pendingFile
	for rows.Next() {
		var f pendingFile
		if err := rows.Scan(&f.ID, &f.SpaceID, &f.Path, &f.ETag, &f.Ext, &f.Size); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Ensure returns fresh metadata, doing a bounded on-demand analysis when the
// background sweep has not reached the file yet. This is still outside the
// scanner and shares the same concurrency limit as background work.
func (s *Service) Ensure(ctx context.Context, spaceID, filePath string) (*Analysis, error) {
	// Disk/object storage remains authoritative. Validate the indexed row before
	// returning cached text so an out-of-band delete or replacement cannot be
	// served from the rebuildable analysis database until the next periodic scan.
	live, err := s.files.Stat(ctx, spaceID, filePath)
	if err != nil {
		return nil, err
	}
	e, err := s.idx.Get(ctx, spaceID, live.Path)
	if errors.Is(err, index.ErrNotFound) || (err == nil && (e.ETag != live.ETag || e.IsDir != live.IsDir)) {
		parent := path.Dir(live.Path)
		if parent == "." {
			parent = ""
		}
		if err := s.idx.Upsert(ctx, index.Entry{
			SpaceID: spaceID, Path: live.Path, Parent: parent, Name: live.Name, Ext: live.Ext,
			Size: live.Size, ModTime: live.ModTime, IsDir: live.IsDir, ETag: live.ETag,
		}); err != nil {
			return nil, err
		}
		e, err = s.idx.Get(ctx, spaceID, live.Path)
	}
	if err != nil {
		return nil, err
	}
	if e.IsDir {
		return s.get(ctx, e, true)
	}
	a, err := s.get(ctx, e, false)
	if err == nil && !a.AnalysisPending {
		return a, nil
	}
	if err := s.analyze(ctx, pendingFile{ID: e.ID, SpaceID: e.SpaceID, Path: e.Path, ETag: e.ETag, Ext: e.Ext, Size: e.Size}); err != nil {
		return nil, err
	}
	return s.get(ctx, e, false)
}

func (s *Service) get(ctx context.Context, e *index.Entry, directory bool) (*Analysis, error) {
	var first int64
	if err := s.db.QueryRowContext(ctx, `SELECT first_indexed_at FROM files WHERE id = ?`, e.ID).Scan(&first); err != nil {
		return nil, err
	}
	a := &Analysis{
		FileID: e.ID, SpaceID: e.SpaceID, Path: e.Path, Name: e.Name, Extension: e.Ext,
		Size: e.Size, ModifiedAt: e.ModTime, FirstIndexedAt: db.ToTime(first), ETag: e.ETag,
	}
	if directory {
		return a, nil
	}
	var (
		width, height, duration, captured, created, analyzed sql.NullInt64
		truncated                                            int
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT mime_type, width, height, duration_ms, video_codec, audio_codec,
		       captured_at, document_created_at, text, text_truncated, analyzed_at, error
		FROM file_analysis WHERE file_id = ? AND etag = ? AND analysis_key = ?`, e.ID, e.ETag, s.analysisKey).
		Scan(&a.MIMEType, &width, &height, &duration, &a.VideoCodec, &a.AudioCodec,
			&captured, &created, &a.Text, &truncated, &analyzed, &a.AnalysisError)
	if errors.Is(err, sql.ErrNoRows) {
		a.AnalysisPending = true
		return a, nil
	}
	if err != nil {
		return nil, err
	}
	a.Width, a.Height, a.DurationMS = nullableInt(width), nullableInt(height), nullableInt(duration)
	a.CapturedAt, a.DocumentCreatedAt, a.AnalyzedAt = nullableTime(captured), nullableTime(created), nullableTime(analyzed)
	a.TextAvailable = a.Text != ""
	a.TextTruncated = truncated == 1
	return a, nil
}

func nullableInt(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

func nullableTime(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := db.ToTime(v.Int64)
	return &t
}

func (s *Service) analyze(ctx context.Context, f pendingFile) error {
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-ctx.Done():
		return ctx.Err()
	}

	result := extracted{MIMEType: files.MimeType(f.Ext)}
	var entries []ArchiveEntry
	var extractErr error
	if s.cfg.MaxFileBytes > 0 && f.Size > s.cfg.MaxFileBytes {
		extractErr = fmt.Errorf("analysis skipped: file is larger than %d bytes", s.cfg.MaxFileBytes)
	} else {
		rc, _, err := s.files.Open(ctx, f.SpaceID, f.Path, 0, -1)
		if err != nil {
			// Persist a bounded diagnostic instead of leaving an unreadable file
			// at the head of every pending batch forever. A changed etag naturally
			// makes it eligible again.
			extractErr = fmt.Errorf("open for analysis: %w", err)
		} else {
			data, readErr := readBounded(rc, s.cfg.MaxFileBytes)
			closeErr := rc.Close()
			if readErr != nil {
				extractErr = readErr
			} else if closeErr != nil {
				extractErr = closeErr
			} else {
				result, entries, extractErr = extract(f.Ext, data, s.cfg.MaxTextBytes)
				// Content sniffing sees every ZIP-based document as application/zip.
				// Prefer FileYard's explicit type for known extensions while retaining
				// the sniffed value for unknown files.
				if declared := files.MimeType(f.Ext); declared != "application/octet-stream" {
					result.MIMEType = declared
				}
			}
		}
	}
	if extractErr != nil {
		result.Error = boundedUTF8(extractErr.Error(), 500)
	}
	result.VideoCodec = boundedUTF8(result.VideoCodec, 128)
	result.AudioCodec = boundedUTF8(result.AudioCodec, 128)

	now := db.Now()
	return s.db.Tx(ctx, func(tx *db.Tx) error {
		var width, height, duration, captured, created any
		if result.Width != nil {
			width = *result.Width
		}
		if result.Height != nil {
			height = *result.Height
		}
		if result.DurationMS != nil {
			duration = *result.DurationMS
		}
		if result.CapturedAt != nil {
			captured = result.CapturedAt.UnixMilli()
		}
		if result.DocumentCreatedAt != nil {
			created = result.DocumentCreatedAt.UnixMilli()
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO file_analysis
			(file_id, etag, analysis_key, mime_type, width, height, duration_ms, video_codec, audio_codec,
			 captured_at, document_created_at, text, text_truncated, analyzed_at, error)
			SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
			WHERE EXISTS (SELECT 1 FROM files WHERE id = ? AND etag = ?)
			ON CONFLICT (file_id) DO UPDATE SET
			 etag = excluded.etag, analysis_key = excluded.analysis_key,
			 mime_type = excluded.mime_type, width = excluded.width,
			 height = excluded.height, duration_ms = excluded.duration_ms,
			 video_codec = excluded.video_codec, audio_codec = excluded.audio_codec,
			 captured_at = excluded.captured_at, document_created_at = excluded.document_created_at,
			 text = excluded.text, text_truncated = excluded.text_truncated,
			 analyzed_at = excluded.analyzed_at, error = excluded.error`,
			f.ID, f.ETag, s.analysisKey, result.MIMEType, width, height, duration, result.VideoCodec, result.AudioCodec,
			captured, created, result.Text, boolInt(result.TextTruncated), now, result.Error, f.ID, f.ETag)
		if err != nil {
			return fmt.Errorf("store analysis: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil // the file changed while its old bytes were being read
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM file_archive_entries WHERE file_id = ?`, f.ID); err != nil {
			return err
		}
		for _, entry := range entries {
			entry.Path = boundedUTF8(entry.Path, 4096)
			var modified any
			if entry.ModifiedAt != nil {
				modified = entry.ModifiedAt.UnixMilli()
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO file_archive_entries (file_id, etag, entry_path, size, is_dir, modified_at)
				VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT (file_id, etag, entry_path) DO UPDATE SET
				 size = excluded.size, is_dir = excluded.is_dir, modified_at = excluded.modified_at`,
				f.ID, f.ETag, entry.Path, entry.Size, boolInt(entry.IsDir), modified); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) ArchiveEntries(ctx context.Context, spaceID, filePath string) ([]ArchiveEntry, error) {
	a, err := s.Ensure(ctx, spaceID, filePath)
	if err != nil {
		return nil, err
	}
	if a.AnalysisError != "" {
		return nil, fmt.Errorf("archive inspection unavailable: %s", a.AnalysisError)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT entry_path, size, is_dir, modified_at FROM file_archive_entries
		WHERE file_id = ? AND etag = ? ORDER BY entry_path`, a.FileID, a.ETag)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ArchiveEntry
	for rows.Next() {
		var e ArchiveEntry
		var isDir int
		var modified sql.NullInt64
		if err := rows.Scan(&e.Path, &e.Size, &isDir, &modified); err != nil {
			return nil, err
		}
		e.IsDir = isDir == 1
		e.ModifiedAt = nullableTime(modified)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Service) Text(ctx context.Context, spaceID, filePath string) (*Analysis, error) {
	a, err := s.Ensure(ctx, spaceID, filePath)
	if err != nil {
		return nil, err
	}
	if a.Text == "" && a.AnalysisError != "" {
		return nil, fmt.Errorf("text extraction unavailable: %s", a.AnalysisError)
	}
	if a.Text == "" {
		return nil, fmt.Errorf("no readable text was found in this file")
	}
	return a, nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func cleanText(s string) string {
	return strings.TrimSpace(strings.Join(strings.Fields(strings.ReplaceAll(s, "\x00", " ")), " "))
}

func normalizeText(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = strings.ReplaceAll(s, "\x00", " ")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(s)
}

func boundedUTF8(s string, maxRunes int) string {
	runes := []rune(strings.ToValidUTF8(s, "\uFFFD"))
	if len(runes) > maxRunes {
		runes = append(runes[:maxRunes-1], '\u2026')
	}
	return string(runes)
}
