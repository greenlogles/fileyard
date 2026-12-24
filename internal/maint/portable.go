package maint

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
)

// DumpVersion is bumped when the shape changes incompatibly.
const DumpVersion = 2

// Dump is everything that cannot be recovered from the files on disk.
//
// The file index is deliberately absent: it is rebuildable by a scan, it is by
// far the largest table, and carrying it would make a dump of a large install
// enormous for no benefit. Login throttle counters are absent for the same
// reason in reverse — they are transient and meaningless after a move.
//
// Password hashes and token hashes are included, so a dump is as sensitive as
// the database itself. Treat it accordingly.
type Dump struct {
	Version   int       `json:"version"`
	CreatedAt time.Time `json:"createdAt"`
	Driver    string    `json:"driver"`

	Users          []map[string]any `json:"users"`
	Spaces         []map[string]any `json:"spaces"`
	SpaceMembers   []map[string]any `json:"spaceMembers"`
	Grants         []map[string]any `json:"grants"`
	PublicLinks    []map[string]any `json:"publicLinks"`
	Invites        []map[string]any `json:"invites"`
	AppTokens      []map[string]any `json:"appTokens"`
	Passkeys       []map[string]any `json:"passkeys"`
	Trash          []map[string]any `json:"trash"`
	Notifications  []map[string]any `json:"notifications"`
	MCPClients     []map[string]any `json:"mcpClients"`
	MCPConnections []map[string]any `json:"mcpConnections"`
	MCPGrants      []map[string]any `json:"mcpGrants"`
	MCPTokens      []map[string]any `json:"mcpTokens"`

	// The keys in BackupProfiles are encrypted with the data directory's
	// secret key, which moves with the files.
	BackupProfiles []map[string]any `json:"backupProfiles"`
	SpaceBackups   []map[string]any `json:"spaceBackups"`
	BackupExcluded []map[string]any `json:"backupExcluded"`
	BackupSlots    []map[string]any `json:"backupSlots"`
}

// tableSpec pairs a table with the columns to move. Columns are listed
// explicitly rather than selected with * so a schema change surfaces here as a
// compile-or-query error instead of silently dropping a column from every dump.
type tableSpec struct {
	name    string
	columns []string
	rows    func(*Dump) *[]map[string]any
}

func tableSpecs() []tableSpec {
	return []tableSpec{
		{"users", []string{"id", "email", "email_lower", "display_name", "password_hash", "is_admin", "disabled", "created_at", "updated_at", "quota_bytes", "email_verify_pending"},
			func(d *Dump) *[]map[string]any { return &d.Users }},
		{"spaces", []string{"id", "slug", "name", "owner_id", "is_personal", "created_at", "updated_at", "scanned_at"},
			func(d *Dump) *[]map[string]any { return &d.Spaces }},
		{"space_members", []string{"space_id", "user_id", "role", "created_at"},
			func(d *Dump) *[]map[string]any { return &d.SpaceMembers }},
		{"grants", []string{"id", "space_id", "path", "user_id", "role", "created_by", "created_at"},
			func(d *Dump) *[]map[string]any { return &d.Grants }},
		{"public_links", []string{"id", "token_hash", "space_id", "path", "mode", "password_hash", "expires_at", "max_downloads", "download_count", "created_by", "created_at", "revoked_at"},
			func(d *Dump) *[]map[string]any { return &d.PublicLinks }},
		{"invites", []string{"id", "token_hash", "email", "is_admin", "created_by", "created_at", "expires_at", "accepted_at", "accepted_by"},
			func(d *Dump) *[]map[string]any { return &d.Invites }},
		{"app_tokens", []string{"id", "user_id", "name", "token_hash", "created_at", "last_used_at", "expires_at", "scopes"},
			func(d *Dump) *[]map[string]any { return &d.AppTokens }},
		{"passkeys", []string{"id", "user_id", "credential_id", "public_key", "rp_id", "name", "sign_count", "created_at", "last_used_at"},
			func(d *Dump) *[]map[string]any { return &d.Passkeys }},
		{"trash", []string{"id", "space_id", "orig_path", "name", "size", "is_dir", "deleted_by", "deleted_at", "purge_after"},
			func(d *Dump) *[]map[string]any { return &d.Trash }},
		{"notifications", []string{"id", "user_id", "kind", "actor_id", "actor_name", "space_id", "space_name", "path", "detail", "read_at", "created_at"},
			func(d *Dump) *[]map[string]any { return &d.Notifications }},
		{"mcp_clients", []string{"client_id", "client_name", "redirect_uris", "token_endpoint_auth_method", "metadata_url", "created_at"},
			func(d *Dump) *[]map[string]any { return &d.MCPClients }},
		{"mcp_connections", []string{"id", "user_id", "client_id", "name", "oauth_scope", "created_at", "last_used_at", "revoked_at"},
			func(d *Dump) *[]map[string]any { return &d.MCPConnections }},
		{"mcp_connection_grants", []string{"connection_id", "space_id", "path", "access"},
			func(d *Dump) *[]map[string]any { return &d.MCPGrants }},
		{"mcp_tokens", []string{"id", "token_hash", "connection_id", "kind", "family_id", "scope", "resource", "created_at", "expires_at", "last_used_at", "revoked_at", "replaced_by"},
			func(d *Dump) *[]map[string]any { return &d.MCPTokens }},
		{"backup_profiles", []string{"id", "name", "kind", "endpoint", "region", "bucket", "prefix", "path_style", "username", "secret_enc", "key_enc", "confirmed", "enabled", "include_new", "include_server", "every_hours", "at_minute", "purge", "keep_daily", "keep_weekly", "keep_monthly", "check_percent", "limit_kib", "email_alerts", "created_at", "last_start_at", "last_ok_at", "last_status", "last_error", "last_purge_at", "last_check_at", "last_alert_at", "remote_bytes", "raw_bytes", "snapshots"},
			func(d *Dump) *[]map[string]any { return &d.BackupProfiles }},
		{"space_backups", []string{"space_id", "profile_id", "created_at", "last_ok_at", "last_status", "last_error", "last_files", "hold"},
			func(d *Dump) *[]map[string]any { return &d.SpaceBackups }},
		{"backup_excluded", []string{"space_id", "created_at"},
			func(d *Dump) *[]map[string]any { return &d.BackupExcluded }},
		{"backup_slots", []string{"id", "name", "secret_hash", "limit_bytes", "hold_days", "warn_days", "warned_at", "enabled", "created_at"},
			func(d *Dump) *[]map[string]any { return &d.BackupSlots }},
	}
}

// Export writes a JSON dump of everything not derivable from disk.
func Export(ctx context.Context, d *db.DB, w io.Writer) (*Dump, error) {
	dump := &Dump{
		Version:   DumpVersion,
		CreatedAt: time.Now(),
		Driver:    string(d.Driver()),
	}

	for _, spec := range tableSpecs() {
		rows, err := readTable(ctx, d, spec)
		if err != nil {
			return nil, err
		}
		*spec.rows(dump) = rows
	}

	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(dump); err != nil {
		return nil, fmt.Errorf("write dump: %w", err)
	}
	return dump, nil
}

func readTable(ctx context.Context, d *db.DB, spec tableSpec) ([]map[string]any, error) {
	cols := ""
	for i, c := range spec.columns {
		if i > 0 {
			cols += ", "
		}
		cols += c
	}
	rows, err := d.QueryContext(ctx, "SELECT "+cols+" FROM "+spec.name)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", spec.name, err)
	}
	defer rows.Close()

	var out []map[string]any
	for rows.Next() {
		vals := make([]any, len(spec.columns))
		ptrs := make([]any, len(spec.columns))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, fmt.Errorf("scan %s: %w", spec.name, err)
		}
		rec := make(map[string]any, len(spec.columns))
		for i, c := range spec.columns {
			// []byte would marshal to base64 and come back wrong; every column
			// moved here is text or a number.
			if b, ok := vals[i].([]byte); ok {
				rec[c] = string(b)
			} else {
				rec[c] = vals[i]
			}
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// ImportResult reports what was written.
type ImportResult struct {
	Counts map[string]int
}

// Import loads a dump into an empty database.
//
// This is the SQLite-to-Postgres path: export from one, point FileYard at the
// other, import, then rescan to rebuild the file index from the files that are
// already on disk.
//
// It refuses a database that already has users. Merging two installs would need
// an identity-conflict policy that does not exist, and silently overwriting an
// existing install is the kind of destructive surprise this tool should never
// spring.
func Import(ctx context.Context, d *db.DB, r io.Reader) (*ImportResult, error) {
	var dump Dump
	dec := json.NewDecoder(r)
	if err := dec.Decode(&dump); err != nil {
		return nil, fmt.Errorf("read dump: %w", err)
	}
	switch dump.Version {
	case 1:
		// Version 1 accidentally omitted app-token scopes. Every token issued
		// before scopes existed had the legacy full-access behavior, which is
		// also the schema default, so restore that meaning explicitly.
		for _, token := range dump.AppTokens {
			if _, ok := token["scopes"]; !ok {
				token["scopes"] = "legacy:full"
			}
		}
	case DumpVersion:
	default:
		return nil, fmt.Errorf("dump is version %d, this build understands versions 1 through %d",
			dump.Version, DumpVersion)
	}

	// Dumps from 0.8.0 lack the column; those backups always sent email.
	for _, p := range dump.BackupProfiles {
		if _, ok := p["email_alerts"]; !ok {
			p["email_alerts"] = 1
		}
	}

	// Dumps written before email verification existed lack the column; every
	// account in them was a confirmed one.
	for _, u := range dump.Users {
		if _, ok := u["email_verify_pending"]; !ok {
			u["email_verify_pending"] = 0
		}
	}

	var existing int
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&existing); err != nil {
		return nil, fmt.Errorf("check target database: %w", err)
	}
	if existing > 0 {
		return nil, fmt.Errorf("target database already has %d user(s); import expects an empty install", existing)
	}

	result := &ImportResult{Counts: map[string]int{}}

	// One transaction for the whole import: a partial load would leave grants
	// pointing at users that do not exist.
	err := d.Tx(ctx, func(tx *db.Tx) error {
		// Order matters -- foreign keys. Users before everything, spaces before
		// members and grants.
		for _, spec := range tableSpecs() {
			rows := *spec.rows(&dump)
			if len(rows) == 0 {
				continue
			}
			if err := writeTable(ctx, tx, spec, rows); err != nil {
				return err
			}
			result.Counts[spec.name] = len(rows)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func writeTable(ctx context.Context, tx *db.Tx, spec tableSpec, rows []map[string]any) error {
	cols, placeholders := "", ""
	for i, c := range spec.columns {
		if i > 0 {
			cols += ", "
			placeholders += ", "
		}
		cols += c
		placeholders += "?"
	}
	stmt := "INSERT INTO " + spec.name + " (" + cols + ") VALUES (" + placeholders + ")"

	for _, rec := range rows {
		args := make([]any, len(spec.columns))
		for i, c := range spec.columns {
			args[i] = normalizeJSONValue(rec[c])
		}
		if _, err := tx.ExecContext(ctx, stmt, args...); err != nil {
			return fmt.Errorf("insert into %s: %w", spec.name, err)
		}
	}
	return nil
}

// normalizeJSONValue converts what encoding/json produced back into something a
// driver accepts.
//
// JSON has one number type, so every integer arrives as float64. Passing that
// to a BIGINT column stores it as a float on SQLite and fails outright on
// Postgres, so whole numbers are converted back to int64.
func normalizeJSONValue(v any) any {
	f, ok := v.(float64)
	if !ok {
		return v
	}
	if f == float64(int64(f)) {
		return int64(f)
	}
	return f
}
