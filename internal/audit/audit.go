// Package audit records security-relevant events.
//
// The point is answering "what happened to this account" after the fact: who
// signed in, from where, what was shared with whom, what an admin changed. A
// file server for a household is exactly the setting where that question gets
// asked months later with no other evidence available.
//
// Deliberately not recorded: ordinary file reads and writes. Logging every GET
// would bury the events that matter under noise and grow the table faster than
// the files themselves.
package audit

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
)

type Action string

const (
	ActionLoginSuccess     Action = "login.success"
	ActionLoginFailed      Action = "login.failed"
	ActionLoginBlocked     Action = "login.blocked"
	ActionIPUnblocked      Action = "login.ip_unblocked"
	ActionAllowlistAdded   Action = "login.allowlist_added"
	ActionAllowlistGone    Action = "login.allowlist_removed"
	ActionLogout           Action = "logout"
	ActionTwoFactorPass    Action = "2fa.success"
	ActionTwoFactorFail    Action = "2fa.failed"
	ActionTwoFactorOn      Action = "2fa.enabled"
	ActionTwoFactorOff     Action = "2fa.disabled"
	ActionPasskeyAdded     Action = "passkey.added"
	ActionPasskeyRemoved   Action = "passkey.removed"
	ActionPasswordChange   Action = "password.changed"
	ActionPasswordReset    Action = "password.reset"
	ActionPasswordSetBy    Action = "password.set_by_admin"
	ActionTokenCreated     Action = "apptoken.created"
	ActionTokenRevoked     Action = "apptoken.revoked"
	ActionInviteCreated    Action = "invite.created"
	ActionInviteAccepted   Action = "invite.accepted"
	ActionUserCreated      Action = "user.created"
	ActionUserDisabled     Action = "user.disabled"
	ActionUserEnabled      Action = "user.enabled"
	ActionUserDeleted      Action = "user.deleted"
	ActionAdminGranted     Action = "user.admin_granted"
	ActionAdminRevoked     Action = "user.admin_revoked"
	ActionGrantAdded       Action = "share.grant_added"
	ActionGrantRemoved     Action = "share.grant_removed"
	ActionMemberAdded      Action = "space.member_added"
	ActionMemberRemoved    Action = "space.member_removed"
	ActionLinkCreated      Action = "share.link_created"
	ActionLinkRevoked      Action = "share.link_revoked"
	ActionSpaceCreated     Action = "space.created"
	ActionSpaceDeleted     Action = "space.deleted"
	ActionSpaceAssigned    Action = "space.discovered_assigned"
	ActionSpaceTransferred Action = "space.owner_changed"
	ActionSettingChanged   Action = "settings.changed"
	ActionMCPConnected     Action = "mcp.connected"
	ActionMCPRevoked       Action = "mcp.revoked"
	ActionSSOLinked        Action = "sso.linked"
	ActionSessionRevoked   Action = "session.revoked"
	ActionReauthenticated  Action = "session.reauthenticated"
	ActionContentCleared   Action = "content_index.cleared"
	ActionBackupCreated    Action = "backup.created"
	ActionBackupChanged    Action = "backup.changed"
	ActionBackupDeleted    Action = "backup.deleted"
	ActionBackupSlot       Action = "backup.slot"
	ActionBackupRestored   Action = "backup.restored"
)

// Entry is one recorded event.
type Entry struct {
	ID      int64     `json:"id"`
	At      time.Time `json:"at"`
	UserID  string    `json:"userId,omitempty"`
	Action  Action    `json:"action"`
	SpaceID string    `json:"spaceId,omitempty"`
	Path    string    `json:"path,omitempty"`
	Detail  string    `json:"detail,omitempty"`
	IP      string    `json:"ip,omitempty"`
}

type Logger struct {
	db         *db.DB
	log        *slog.Logger
	archiveDir string
}

func New(database *db.DB, log *slog.Logger) *Logger {
	return &Logger{db: database, log: log}
}

// Record writes an event.
//
// It never returns an error: an audit write failing must not fail the action
// being audited, or a full disk would lock everyone out. A failure is logged so
// it is visible rather than silent.
func (l *Logger) Record(ctx context.Context, e Entry) {
	if l == nil {
		return
	}
	var userID, spaceID any
	if e.UserID != "" {
		userID = e.UserID
	}
	if e.SpaceID != "" {
		spaceID = e.SpaceID
	}

	_, err := l.db.ExecContext(ctx, `
		INSERT INTO audit_log (at, user_id, action, space_id, path, detail, ip)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		db.Now(), userID, string(e.Action), spaceID, e.Path, e.Detail, e.IP)
	if err != nil {
		l.log.Error("could not write audit entry",
			"action", e.Action, "user", e.UserID, "error", err)
	}

	// Also emit to the structured log as it happens. An operator shipping
	// stdout to journald, Loki, or Vector then gets the audit trail in real
	// time with no extra configuration, and a database failure above does not
	// mean the event went unrecorded anywhere.
	l.log.Info("audit",
		"audit", true,
		"action", string(e.Action),
		"user", e.UserID,
		"space", e.SpaceID,
		"path", e.Path,
		"detail", e.Detail,
		"ip", e.IP)
}

// scanEntry reads one row, shared by List and Rotate.
func scanEntry(rows interface{ Scan(...any) error }) (Entry, error) {
	var (
		e       Entry
		at      int64
		userID  sql.NullString
		spaceID sql.NullString
		action  string
	)
	if err := rows.Scan(&e.ID, &at, &userID, &action, &spaceID, &e.Path, &e.Detail, &e.IP); err != nil {
		return Entry{}, fmt.Errorf("scan audit entry: %w", err)
	}
	e.At = db.ToTime(at)
	e.UserID = userID.String
	e.SpaceID = spaceID.String
	e.Action = Action(action)
	return e, nil
}

// Query is a filter over the log.
type Query struct {
	UserID string
	Action Action
	Since  time.Time
	Limit  int
}

// List returns entries newest first. Admin-only at the handler level: the log
// names who did what, which is not something one user should see about another.
func (l *Logger) List(ctx context.Context, q Query) ([]Entry, error) {
	if q.Limit <= 0 || q.Limit > 1000 {
		q.Limit = 200
	}

	sqlText := `SELECT id, at, user_id, action, space_id, path, detail, ip FROM audit_log WHERE 1=1`
	var args []any
	if q.UserID != "" {
		sqlText += ` AND user_id = ?`
		args = append(args, q.UserID)
	}
	if q.Action != "" {
		sqlText += ` AND action = ?`
		args = append(args, string(q.Action))
	}
	if !q.Since.IsZero() {
		sqlText += ` AND at >= ?`
		args = append(args, q.Since.UnixMilli())
	}
	sqlText += ` ORDER BY at DESC, id DESC LIMIT ?`
	args = append(args, q.Limit)

	rows, err := l.db.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, fmt.Errorf("list audit log: %w", err)
	}
	defer rows.Close()

	var out []Entry
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Purge drops entries older than the retention window, so the table does not
// grow without bound on a long-lived install.
func (l *Logger) Purge(ctx context.Context, keep time.Duration) (int, error) {
	res, err := l.db.ExecContext(ctx,
		`DELETE FROM audit_log WHERE at < ?`, db.Now()-keep.Milliseconds())
	if err != nil {
		return 0, fmt.Errorf("purge audit log: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}
