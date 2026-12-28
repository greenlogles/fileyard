// Package notify records in-app notifications and, when configured, mirrors
// them to email.
//
// Two rules shape everything here:
//
//   - Notifying must never break the thing that triggered it. A share that
//     succeeded must not report failure because a notification row could not be
//     written or an SMTP server was unreachable.
//   - One action produces one notification. Sharing a folder of 50 files
//     notifies about the folder, not about 50 files.
package notify

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/mail"
)

type Kind string

const (
	KindShareGrant     Kind = "share_grant"      // someone shared a folder with you
	KindShareSpace     Kind = "share_space"      // someone added you to a space
	KindDropUpload     Kind = "drop_upload"      // someone uploaded via your file-drop link
	KindInviteAccepted Kind = "invite_accepted"  // someone you invited signed up
	KindSpaceOwner     Kind = "space_owner"      // someone made you a space's owner
	KindBackupFailed   Kind = "backup_failed"    // a scheduled backup did not complete (admins)
	KindBackupSilent   Kind = "backup_silent"    // a backup stored here stopped arriving (admins)
	KindDiskLow        Kind = "disk_low"         // a disk is running out of space (admins)
	KindUpdate         Kind = "update_available" // a newer FileYard is out (admins)
	KindRestoreDone    Kind = "restore_done"     // a restore you started has ended
)

type Notification struct {
	ID        string     `json:"id"`
	Kind      Kind       `json:"kind"`
	ActorName string     `json:"actorName"`
	SpaceID   string     `json:"spaceId,omitempty"`
	SpaceName string     `json:"spaceName,omitempty"`
	Path      string     `json:"path,omitempty"`
	Detail    string     `json:"detail,omitempty"`
	ReadAt    *time.Time `json:"readAt,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
}

// ErrMailNotConfigured is returned when an email is requested on an install
// with no SMTP configured, which is the common homelab case and not a fault.
var ErrMailNotConfigured = errors.New("email is not configured on this server")

// appName is used in outgoing mail. Kept here rather than importing config to
// avoid a cycle; config.AppName is the source of truth.
const appName = "FileYard"

// Mailer delivers a notification by email. Implementations must be safe to call
// from a goroutine and must not block for long.
type Mailer interface {
	// Send delivers to one address. An error is logged by the caller and
	// otherwise ignored: email is an enhancement, never a precondition.
	Send(ctx context.Context, to, subject string, c mail.Content) error
	// Enabled reports whether a real transport is configured.
	Enabled() bool
}

type Service struct {
	db     *db.DB
	log    *slog.Logger
	mailer Mailer
	// baseURL is used to build links in emails. Empty means links are omitted
	// rather than rendered as a broken relative path.
	baseURL string
}

func NewService(database *db.DB, mailer Mailer, baseURL string, log *slog.Logger) *Service {
	return &Service{db: database, log: log, mailer: mailer, baseURL: baseURL}
}

// Event describes something worth telling a user about.
type Event struct {
	UserID    string // recipient
	Kind      Kind
	ActorID   string
	ActorName string
	SpaceID   string
	SpaceName string
	Path      string
	Detail    string
	// Email, when set, is the recipient's address for the optional email copy.
	Email string
}

// Notify records the notification and, if a mailer is configured, sends an
// email copy in the background.
//
// Errors are logged, never returned: every caller is in the middle of an action
// that has already succeeded, and failing it because of a notification would be
// the wrong trade.
func (s *Service) Notify(ctx context.Context, e Event) {
	if e.UserID == "" {
		return
	}
	// Never notify someone about their own action. Sharing a folder with
	// yourself, or accepting your own invite, should be silent.
	if e.ActorID != "" && e.ActorID == e.UserID {
		return
	}

	var actorID any
	if e.ActorID != "" {
		actorID = e.ActorID
	}
	var spaceID any
	if e.SpaceID != "" {
		spaceID = e.SpaceID
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO notifications
			(id, user_id, kind, actor_id, actor_name, space_id, space_name, path, detail, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		auth.NewID(), e.UserID, string(e.Kind), actorID, e.ActorName,
		spaceID, e.SpaceName, e.Path, e.Detail, db.Now())
	if err != nil {
		s.log.Error("could not record notification",
			"kind", e.Kind, "user", e.UserID, "error", err)
	}

	if s.mailer != nil && s.mailer.Enabled() && e.Email != "" {
		go s.email(e)
	}
}

// email sends the copy on its own goroutine with an independent timeout, so a
// slow or dead SMTP server cannot hold up a request.
func (s *Service) email(e Event) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	subject, c := render(e, s.baseURL)
	if err := s.mailer.Send(ctx, e.Email, subject, c); err != nil {
		// The in-app notification already landed, so the user is not left
		// unaware. Homelab outbound mail fails often enough that this must not
		// be alarming.
		s.log.Warn("could not send notification email",
			"to", e.Email, "kind", e.Kind, "error", err)
	}
}

func render(e Event, baseURL string) (subject string, c mail.Content) {
	who := e.ActorName
	if who == "" {
		who = "Someone"
	}
	where := e.Path
	if where == "" {
		where = e.SpaceName
	}
	const adminNote = "You get this because you are an administrator of this server."

	switch e.Kind {
	case KindShareGrant:
		subject = fmt.Sprintf("%s shared \"%s\" with you", who, where)
		c.Paragraphs = []string{who + " shared a folder with you."}
		c.Rows = rows("Folder", where, "Space", e.SpaceName, "Your access", e.Detail)
	case KindShareSpace:
		subject = fmt.Sprintf("%s added you to \"%s\"", who, e.SpaceName)
		c.Paragraphs = []string{who + " gave you access to a space."}
		c.Rows = rows("Space", e.SpaceName, "Your access", e.Detail)
	case KindSpaceOwner:
		subject = fmt.Sprintf("%s made you the owner of \"%s\"", who, e.SpaceName)
		c.Paragraphs = []string{"The files in this space now count towards your storage, " +
			"and you are the one who can delete it."}
		c.Rows = rows("Space", e.SpaceName)
	case KindDropUpload:
		subject = fmt.Sprintf("New upload to \"%s\"", where)
		c.Paragraphs = []string{"Someone uploaded a file through your file-drop link."}
		c.Rows = rows("File", e.Detail, "Folder", where)
	case KindInviteAccepted:
		subject = fmt.Sprintf("%s accepted your invitation", who)
		c.Paragraphs = []string{who + " has created an account."}
	case KindRestoreDone:
		subject = "Your restore has ended"
		c.Paragraphs = []string{e.Detail}
	case KindBackupFailed:
		subject = "A " + appName + " backup did not complete"
		c.Paragraphs = []string{e.Detail,
			"It is retried on its schedule. You are told again in a week if it still fails."}
		c.Alert, c.Note = true, adminNote
	case KindBackupSilent:
		subject = "A backup stored on your " + appName + " has gone quiet"
		c.Paragraphs = []string{e.Detail,
			"Their server may be off, or unable to reach this one, and may not be able to tell its owner."}
		c.Alert, c.Note = true, adminNote
	case KindUpdate:
		subject = "A new " + appName + " version is out"
		c.Paragraphs = []string{e.Detail}
		c.Note = adminNote
	case KindDiskLow:
		subject = "Your " + appName + " server is running out of disk space"
		c.Paragraphs = []string{e.Detail}
		c.Alert, c.Note = true, adminNote
	default:
		subject = "Notification from " + appName
		c.Paragraphs = []string{e.Detail}
	}

	c.Action = mail.Action{Label: "Open " + appName, URL: baseURL}
	return subject, c
}

// rows pairs labels with values and drops the empty ones: not every caller
// knows, say, the space's name.
func rows(pairs ...string) []mail.Row {
	var out []mail.Row
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] != "" {
			out = append(out, mail.Row{Label: pairs[i], Value: pairs[i+1]})
		}
	}
	return out
}

const expiryFormat = "2 January 2006 at 15:04 MST"

// inviteContent is shared by the two emails that end in a new account.
func inviteContent(intro, url string, expires time.Time) mail.Content {
	return mail.Content{
		Paragraphs: []string{intro},
		Rows:       rows("Link expires", expires.Format(expiryFormat), "Can be used", "Once"),
		Action:     mail.Action{Label: "Create your account", URL: url, ShowURL: true},
		Note:       "If you were not expecting this, you can ignore it. The link does nothing until it is opened.",
	}
}

// List returns a user's notifications, newest first.
func (s *Service) List(ctx context.Context, userID string, limit int) ([]Notification, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, kind, actor_name, coalesce(space_id, ''), space_name, path, detail, read_at, created_at
		FROM notifications WHERE user_id = ?
		ORDER BY created_at DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("list notifications: %w", err)
	}
	defer rows.Close()

	var out []Notification
	for rows.Next() {
		var (
			n         Notification
			kind      string
			readAt    sql.NullInt64
			createdAt int64
		)
		if err := rows.Scan(&n.ID, &kind, &n.ActorName, &n.SpaceID, &n.SpaceName,
			&n.Path, &n.Detail, &readAt, &createdAt); err != nil {
			return nil, fmt.Errorf("scan notification: %w", err)
		}
		n.Kind = Kind(kind)
		n.CreatedAt = db.ToTime(createdAt)
		if readAt.Valid {
			t := db.ToTime(readAt.Int64)
			n.ReadAt = &t
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// UnreadCount powers the badge. Polled far more often than List is called,
// which is why it is a single indexed count rather than a filter over the list.
func (s *Service) UnreadCount(ctx context.Context, userID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM notifications WHERE user_id = ? AND read_at IS NULL`, userID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count unread notifications: %w", err)
	}
	return n, nil
}

// MarkRead marks one notification read, or all of them when id is empty.
func (s *Service) MarkRead(ctx context.Context, userID, id string) error {
	// Scoped to user_id in both branches: without it, a caller could mark
	// someone else's notifications read by guessing an ID.
	if id == "" {
		_, err := s.db.ExecContext(ctx,
			`UPDATE notifications SET read_at = ? WHERE user_id = ? AND read_at IS NULL`,
			db.Now(), userID)
		if err != nil {
			return fmt.Errorf("mark all read: %w", err)
		}
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE notifications SET read_at = ? WHERE id = ? AND user_id = ? AND read_at IS NULL`,
		db.Now(), id, userID)
	if err != nil {
		return fmt.Errorf("mark read: %w", err)
	}
	return nil
}

// PurgeOld trims read notifications past a retention window so the table does
// not grow without bound on a long-lived install.
func (s *Service) PurgeOld(ctx context.Context, keep time.Duration) (int, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM notifications WHERE read_at IS NOT NULL AND created_at < ?`,
		db.Now()-keep.Milliseconds())
	if err != nil {
		return 0, fmt.Errorf("purge notifications: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// SendInvite emails an invitation link.
//
// Unlike the notification copies above, this has no in-app fallback: the
// recipient has no account yet, so if the mail does not arrive there is nothing
// for them to see. The caller therefore gets the error and shows the admin the
// link to send by hand, rather than this failing silently.
func (s *Service) SendInvite(ctx context.Context, to, inviterName, url string, expires time.Time) error {
	if !s.mailer.Enabled() {
		return ErrMailNotConfigured
	}

	who := inviterName
	if who == "" {
		who = "An administrator"
	}
	subject := who + " invited you to " + appName
	c := inviteContent(who+" has invited you to "+appName+", a private file server.", url, expires)

	if err := s.mailer.Send(ctx, to, subject, c); err != nil {
		return fmt.Errorf("send invite email: %w", err)
	}
	return nil
}

// SendTest delivers a one-off message so an admin can prove SMTP actually
// works end to end -- that the configured host accepts the credentials and
// delivers, not just that the flags parsed. Deliberately not wired to any
// other action: it exists only for the admin panel's "send a test email"
// button.
func (s *Service) SendTest(ctx context.Context, to string) error {
	if !s.mailer.Enabled() {
		return ErrMailNotConfigured
	}
	subject := "Test email from " + appName
	c := mail.Content{Paragraphs: []string{
		"This is a test message from your " + appName + " server.",
		"If you received this, outgoing email is configured correctly.",
	}}
	if err := s.mailer.Send(ctx, to, subject, c); err != nil {
		return fmt.Errorf("send test email: %w", err)
	}
	return nil
}

// MailEnabled reports whether outgoing email is configured, so the UI can say
// plainly that a feature depending on it is unavailable.
func (s *Service) MailEnabled() bool {
	return s != nil && s.mailer != nil && s.mailer.Enabled()
}

// SendShareInvite emails someone with no account yet an invitation that also
// carries what was shared with them; the access is granted when they sign up.
func (s *Service) SendShareInvite(ctx context.Context, to, inviterName, what, url string, expires time.Time) error {
	if !s.MailEnabled() {
		return ErrMailNotConfigured
	}
	who := inviterName
	if who == "" {
		who = "Someone"
	}
	subject := who + " shared " + what + " with you on " + appName
	c := inviteContent(who+" shared "+what+" with you on "+appName+
		", a private file server. Create an account to get access.", url, expires)
	if err := s.mailer.Send(ctx, to, subject, c); err != nil {
		return fmt.Errorf("send share invite email: %w", err)
	}
	return nil
}

// SendPasswordReset emails a reset link. Called in the background by the
// handler, which answers the request identically whether or not this runs.
func (s *Service) SendPasswordReset(ctx context.Context, to, url string, expires time.Time) error {
	if !s.MailEnabled() {
		return ErrMailNotConfigured
	}
	subject := "Reset your " + appName + " password"
	c := mail.Content{
		Paragraphs: []string{"Someone asked to reset the password for this account."},
		Rows:       rows("Link expires", expires.Format(expiryFormat), "Can be used", "Once"),
		Action:     mail.Action{Label: "Choose a new password", URL: url, ShowURL: true},
		Note:       "If this was not you, ignore this message. Your password has not changed.",
	}
	if err := s.mailer.Send(ctx, to, subject, c); err != nil {
		return fmt.Errorf("send password reset email: %w", err)
	}
	return nil
}

// SendEmailVerification emails the link that activates an account created
// through an open invite, proving the address belongs to whoever signed up.
func (s *Service) SendEmailVerification(ctx context.Context, to, url string, expires time.Time) error {
	if !s.MailEnabled() {
		return ErrMailNotConfigured
	}
	subject := "Confirm your email for " + appName
	c := mail.Content{
		Paragraphs: []string{"An account was created with this address. Confirm it to finish signing up."},
		Rows:       rows("Link expires", expires.Format(expiryFormat)),
		Action:     mail.Action{Label: "Confirm your email", URL: url, ShowURL: true},
		Note:       "If this was not you, ignore this message. The account will be removed when the link expires.",
	}
	if err := s.mailer.Send(ctx, to, subject, c); err != nil {
		return fmt.Errorf("send verification email: %w", err)
	}
	return nil
}
