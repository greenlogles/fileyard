package notify

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/mail"
)

type fakeMailer struct {
	mu      sync.Mutex
	sent    []string
	enabled bool
	err     error
}

func (f *fakeMailer) Enabled() bool { return f.enabled }
func (f *fakeMailer) Send(_ context.Context, to, subject string, _ mail.Content) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, to+"|"+subject)
	return f.err
}
func (f *fakeMailer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

func TestSendTestRefusesWhenMailIsNotConfigured(t *testing.T) {
	svc, _ := newTest(t, &fakeMailer{enabled: false})
	if err := svc.SendTest(context.Background(), "someone@example.com"); err != ErrMailNotConfigured {
		t.Fatalf("SendTest with mail disabled = %v, want ErrMailNotConfigured", err)
	}
}

func TestSendTestDeliversWhenEnabled(t *testing.T) {
	mailer := &fakeMailer{enabled: true}
	svc, _ := newTest(t, mailer)
	if err := svc.SendTest(context.Background(), "someone@example.com"); err != nil {
		t.Fatalf("SendTest: %v", err)
	}
	if mailer.count() != 1 {
		t.Fatalf("mailer received %d messages, want 1", mailer.count())
	}
}

func newTest(t *testing.T, mailer Mailer) (*Service, *db.DB) {
	t.Helper()
	ctx := context.Background()
	d := dbtest.Open(t)

	for _, id := range []string{"u1", "u2"} {
		if _, err := d.ExecContext(ctx, `
			INSERT INTO users (id, email, email_lower, password_hash, created_at, updated_at)
			VALUES (?, ?, ?, 'x', 0, 0)`, id, id+"@example.com", id+"@example.com"); err != nil {
			t.Fatal(err)
		}
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return NewService(d, mailer, "https://files.example.com", log), d
}

func TestNotifyRecordsAndCounts(t *testing.T) {
	ctx := context.Background()
	s, _ := newTest(t, &fakeMailer{})

	s.Notify(ctx, Event{
		UserID: "u1", Kind: KindShareGrant, ActorID: "u2", ActorName: "Bob",
		SpaceID: "", SpaceName: "Bob's Files", Path: "Taxes", Detail: "viewer",
	})

	items, err := s.List(ctx, "u1", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("got %d notifications, want 1", len(items))
	}
	if items[0].Kind != KindShareGrant || items[0].ActorName != "Bob" || items[0].Path != "Taxes" {
		t.Errorf("notification did not round-trip: %+v", items[0])
	}
	if items[0].ReadAt != nil {
		t.Error("a new notification should be unread")
	}

	n, err := s.UnreadCount(ctx, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("unread count = %d, want 1", n)
	}
	// The other user must see nothing.
	if n, _ := s.UnreadCount(ctx, "u2"); n != 0 {
		t.Errorf("unrelated user has %d notifications, want 0", n)
	}
}

// Acting on your own behalf should be silent -- sharing a folder with yourself
// or accepting your own invite must not generate a notification.
func TestNoSelfNotification(t *testing.T) {
	ctx := context.Background()
	s, _ := newTest(t, &fakeMailer{})

	s.Notify(ctx, Event{UserID: "u1", Kind: KindShareGrant, ActorID: "u1", ActorName: "Me"})

	if n, _ := s.UnreadCount(ctx, "u1"); n != 0 {
		t.Errorf("self-triggered notification was recorded (%d), want 0", n)
	}
}

func TestMarkRead(t *testing.T) {
	ctx := context.Background()
	s, _ := newTest(t, &fakeMailer{})

	for i := 0; i < 3; i++ {
		s.Notify(ctx, Event{UserID: "u1", Kind: KindShareGrant, ActorID: "u2", ActorName: "Bob"})
	}
	items, _ := s.List(ctx, "u1", 50)
	if len(items) != 3 {
		t.Fatalf("got %d notifications, want 3", len(items))
	}

	if err := s.MarkRead(ctx, "u1", items[0].ID); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.UnreadCount(ctx, "u1"); n != 2 {
		t.Errorf("after marking one read, unread = %d, want 2", n)
	}

	if err := s.MarkRead(ctx, "u1", ""); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.UnreadCount(ctx, "u1"); n != 0 {
		t.Errorf("after marking all read, unread = %d, want 0", n)
	}
}

// MarkRead is scoped to the caller. Without that scope, knowing an ID would let
// one user mark another's notifications read.
func TestMarkReadIsScopedToOwner(t *testing.T) {
	ctx := context.Background()
	s, _ := newTest(t, &fakeMailer{})

	s.Notify(ctx, Event{UserID: "u1", Kind: KindShareGrant, ActorID: "u2", ActorName: "Bob"})
	items, _ := s.List(ctx, "u1", 50)

	// u2 tries to mark u1's notification read.
	if err := s.MarkRead(ctx, "u2", items[0].ID); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.UnreadCount(ctx, "u1"); n != 1 {
		t.Error("another user marked this notification read")
	}
}

func TestEmailSentWhenEnabled(t *testing.T) {
	ctx := context.Background()
	m := &fakeMailer{enabled: true}
	s, _ := newTest(t, m)

	s.Notify(ctx, Event{
		UserID: "u1", Kind: KindShareGrant, ActorID: "u2", ActorName: "Bob",
		SpaceName: "Bob's Files", Path: "Taxes", Detail: "viewer",
		Email: "u1@example.com",
	})

	// Email goes out on its own goroutine so the request is not held up.
	deadline := time.Now().Add(2 * time.Second)
	for m.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if m.count() != 1 {
		t.Fatalf("sent %d emails, want 1", m.count())
	}
	if got := m.sent[0]; got != "u1@example.com|Bob shared \"Taxes\" with you" {
		t.Errorf("email = %q", got)
	}
}

func TestNoEmailWhenDisabled(t *testing.T) {
	ctx := context.Background()
	m := &fakeMailer{enabled: false}
	s, _ := newTest(t, m)

	s.Notify(ctx, Event{
		UserID: "u1", Kind: KindShareGrant, ActorID: "u2",
		ActorName: "Bob", Email: "u1@example.com",
	})
	time.Sleep(100 * time.Millisecond)

	if m.count() != 0 {
		t.Errorf("sent %d emails with SMTP disabled, want 0", m.count())
	}
	// The in-app notification must land regardless, so the user is not left
	// unaware just because mail is off.
	if n, _ := s.UnreadCount(ctx, "u1"); n != 1 {
		t.Errorf("in-app notification missing when email is disabled (unread=%d)", n)
	}
}

// A failing mail server must not lose the in-app notification or panic.
func TestEmailFailureIsNonFatal(t *testing.T) {
	ctx := context.Background()
	m := &fakeMailer{enabled: true, err: context.DeadlineExceeded}
	s, _ := newTest(t, m)

	s.Notify(ctx, Event{
		UserID: "u1", Kind: KindShareSpace, ActorID: "u2",
		ActorName: "Bob", SpaceName: "Photos", Detail: "editor",
		Email: "u1@example.com",
	})
	time.Sleep(150 * time.Millisecond)

	if n, _ := s.UnreadCount(ctx, "u1"); n != 1 {
		t.Error("a failing mailer lost the in-app notification")
	}
}

func TestRenderCoversEveryKind(t *testing.T) {
	kinds := []Kind{KindShareGrant, KindShareSpace, KindDropUpload, KindInviteAccepted, KindSpaceOwner,
		KindBackupFailed, KindBackupSilent, KindDiskLow, KindUpdate, KindRestoreDone}
	for _, k := range kinds {
		subject, c := render(Event{
			Kind: k, ActorName: "Alice", SpaceName: "Photos",
			Path: "Holiday", Detail: "editor",
		}, "https://files.example.com")
		body := c.Text()
		if subject == "" || len(c.Paragraphs) == 0 {
			t.Errorf("kind %q rendered an empty subject or body", k)
		}
		if !contains(body, "https://files.example.com") {
			t.Errorf("kind %q omitted the link to the app", k)
		}
	}

	// With no base URL configured, no broken relative link is emitted.
	_, c := render(Event{Kind: KindShareGrant, ActorName: "A", Path: "x"}, "")
	if contains(c.Text(), "Open FileYard") {
		t.Error("a link was rendered with no base URL configured")
	}
}

func TestPurgeOldKeepsUnread(t *testing.T) {
	ctx := context.Background()
	s, d := newTest(t, &fakeMailer{})

	s.Notify(ctx, Event{UserID: "u1", Kind: KindShareGrant, ActorID: "u2", ActorName: "Bob"})
	s.Notify(ctx, Event{UserID: "u1", Kind: KindShareGrant, ActorID: "u2", ActorName: "Bob"})
	items, _ := s.List(ctx, "u1", 50)

	// Age both, but mark only one read.
	old := db.Now() - (100 * 24 * time.Hour).Milliseconds()
	if _, err := d.ExecContext(ctx, `UPDATE notifications SET created_at = ?`, old); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkRead(ctx, "u1", items[0].ID); err != nil {
		t.Fatal(err)
	}

	n, err := s.PurgeOld(ctx, 90*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("purged %d, want 1 (only the read one)", n)
	}
	// An unread notification is never purged, however old: it has not been seen.
	if left, _ := s.UnreadCount(ctx, "u1"); left != 1 {
		t.Errorf("unread survivors = %d, want 1", left)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
