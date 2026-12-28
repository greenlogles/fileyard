package twofa

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/mail"
	"github.com/greenlogles/fileyard/internal/secret"
)

type fakeMailer struct {
	enabled bool
	last    string
}

func (f *fakeMailer) Enabled() bool { return f.enabled }
func (f *fakeMailer) Send(_ context.Context, _, _ string, c mail.Content) error {
	f.last = c.Text()
	return nil
}

func newSvc(t *testing.T, m Mailer) (*Service, *db.DB) {
	t.Helper()
	d := dbtest.Open(t)
	if _, err := d.ExecContext(context.Background(), `
		INSERT INTO users (id, email, email_lower, password_hash, created_at, updated_at)
		VALUES ('u1','a@b.com','a@b.com','x',0,0)`); err != nil {
		t.Fatal(err)
	}
	box, err := secret.Load(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	return NewService(d, box, m, "FileYard"), d
}

func currentCode(t *testing.T, secretVal string) string {
	t.Helper()
	c, err := Code(secretVal, uint64(time.Now().Unix())/30)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTOTPEnrollmentAndLogin(t *testing.T) {
	ctx := context.Background()
	s, d := newSvc(t, &fakeMailer{})

	st, err := s.Status(ctx, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if st.Enabled {
		t.Fatal("2fa reported enabled before setup")
	}

	enr, err := s.BeginEnrollment(ctx, "u1", "a@b.com", MethodTOTP)
	if err != nil {
		t.Fatal(err)
	}
	if enr.Secret == "" || !strings.HasPrefix(enr.URI, "otpauth://") {
		t.Fatalf("enrollment is missing secret or URI: %+v", enr)
	}

	// Beginning enrollment must NOT enable the factor: doing so before the user
	// proves they can generate a code would lock them out of their own account.
	if st, _ := s.Status(ctx, "u1"); st.Enabled {
		t.Error("2fa became active before confirmation")
	}
	if _, required, _ := s.Required(ctx, "u1"); required {
		t.Error("an unconfirmed enrollment is being demanded at login")
	}

	// The stored secret must be ciphertext, not the shared secret.
	var stored string
	d.QueryRowContext(ctx, `SELECT totp_secret FROM user_2fa WHERE user_id='u1'`).Scan(&stored)
	if stored == enr.Secret {
		t.Fatal("the TOTP secret is stored in clear")
	}
	if strings.Contains(stored, enr.Secret) {
		t.Fatal("the stored value contains the raw secret")
	}

	codes, err := s.ConfirmEnrollment(ctx, "u1", currentCode(t, enr.Secret))
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) != recoveryCodeCount {
		t.Errorf("got %d recovery codes, want %d", len(codes), recoveryCodeCount)
	}

	st, _ = s.Status(ctx, "u1")
	if !st.Enabled || st.Method != MethodTOTP || st.RecoveryRemaining != recoveryCodeCount {
		t.Errorf("status after enrollment: %+v", st)
	}

	// Now a login challenge.
	method, required, err := s.Required(ctx, "u1")
	if err != nil || !required || method != MethodTOTP {
		t.Fatalf("Required = %q,%v,%v", method, required, err)
	}
	ch, err := s.StartChallenge(ctx, "u1", "a@b.com", MethodTOTP)
	if err != nil {
		t.Fatal(err)
	}

	// A wrong code fails; the right one passes.
	if _, err := s.VerifyChallenge(ctx, ch.Token, "000001"); !errors.Is(err, ErrBadCode) {
		t.Errorf("wrong code gave %v, want ErrBadCode", err)
	}
	// Advance one step so the confirmation counter is not replayed.
	code, _ := Code(enr.Secret, uint64(time.Now().Unix())/30+1)
	uid, err := s.VerifyChallenge(ctx, ch.Token, code)
	if err != nil {
		t.Fatalf("valid code rejected: %v", err)
	}
	if uid != "u1" {
		t.Errorf("verified as %q", uid)
	}

	// The challenge is consumed.
	if _, err := s.VerifyChallenge(ctx, ch.Token, code); !errors.Is(err, ErrChallengeExpired) {
		t.Errorf("challenge was reusable: %v", err)
	}
}

// A TOTP code is valid for its whole 30-second step, so without replay defence
// anyone who observes one can use it again within that window.
func TestTOTPCodeCannotBeReplayed(t *testing.T) {
	ctx := context.Background()
	s, _ := newSvc(t, &fakeMailer{})

	enr, _ := s.BeginEnrollment(ctx, "u1", "a@b.com", MethodTOTP)
	step := uint64(time.Now().Unix()) / 30
	code, _ := Code(enr.Secret, step+1)
	if _, err := s.ConfirmEnrollment(ctx, "u1", currentCode(t, enr.Secret)); err != nil {
		t.Fatal(err)
	}

	ch1, _ := s.StartChallenge(ctx, "u1", "a@b.com", MethodTOTP)
	if _, err := s.VerifyChallenge(ctx, ch1.Token, code); err != nil {
		t.Fatalf("first use failed: %v", err)
	}

	ch2, _ := s.StartChallenge(ctx, "u1", "a@b.com", MethodTOTP)
	if _, err := s.VerifyChallenge(ctx, ch2.Token, code); !errors.Is(err, ErrCodeReused) {
		t.Errorf("the same code was accepted twice: %v", err)
	}
}

func TestRecoveryCodeWorksOnceAndBypassesMethod(t *testing.T) {
	ctx := context.Background()
	s, _ := newSvc(t, &fakeMailer{})

	enr, _ := s.BeginEnrollment(ctx, "u1", "a@b.com", MethodTOTP)
	codes, err := s.ConfirmEnrollment(ctx, "u1", currentCode(t, enr.Secret))
	if err != nil {
		t.Fatal(err)
	}

	ch, _ := s.StartChallenge(ctx, "u1", "a@b.com", MethodTOTP)
	if _, err := s.VerifyChallenge(ctx, ch.Token, codes[0]); err != nil {
		t.Fatalf("recovery code rejected: %v", err)
	}

	// Single use.
	ch2, _ := s.StartChallenge(ctx, "u1", "a@b.com", MethodTOTP)
	if _, err := s.VerifyChallenge(ctx, ch2.Token, codes[0]); !errors.Is(err, ErrBadCode) {
		t.Errorf("a recovery code worked twice: %v", err)
	}
	// A different code still works.
	ch3, _ := s.StartChallenge(ctx, "u1", "a@b.com", MethodTOTP)
	if _, err := s.VerifyChallenge(ctx, ch3.Token, codes[1]); err != nil {
		t.Errorf("second recovery code rejected: %v", err)
	}

	st, _ := s.Status(ctx, "u1")
	if st.RecoveryRemaining != recoveryCodeCount-2 {
		t.Errorf("%d codes remain, want %d", st.RecoveryRemaining, recoveryCodeCount-2)
	}
}

// A 6-digit code has a million possibilities; an attacker holding the password
// must not be able to simply try them.
func TestChallengeBurnsAfterTooManyAttempts(t *testing.T) {
	ctx := context.Background()
	s, _ := newSvc(t, &fakeMailer{})
	enr, _ := s.BeginEnrollment(ctx, "u1", "a@b.com", MethodTOTP)
	s.ConfirmEnrollment(ctx, "u1", currentCode(t, enr.Secret))

	ch, _ := s.StartChallenge(ctx, "u1", "a@b.com", MethodTOTP)
	for i := 0; i < maxChallengeAttempts; i++ {
		s.VerifyChallenge(ctx, ch.Token, "000000")
	}
	// Even the correct code must now fail: the challenge is gone.
	code, _ := Code(enr.Secret, uint64(time.Now().Unix())/30+1)
	if _, err := s.VerifyChallenge(ctx, ch.Token, code); err == nil {
		t.Error("challenge survived the attempt limit")
	}
}

// The limit has to survive parallel submissions. A read followed by a separate
// increment lets every goroutine observe attempts=0 and verify a guess.
func TestChallengeAttemptLimitIsAtomic(t *testing.T) {
	ctx := context.Background()
	s, _ := newSvc(t, &fakeMailer{})
	enr, _ := s.BeginEnrollment(ctx, "u1", "a@b.com", MethodTOTP)
	s.ConfirmEnrollment(ctx, "u1", currentCode(t, enr.Secret))
	ch, _ := s.StartChallenge(ctx, "u1", "a@b.com", MethodTOTP)

	var checked atomic.Int32
	var wg sync.WaitGroup
	for range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.VerifyChallenge(ctx, ch.Token, "not-a-code")
			if errors.Is(err, ErrBadCode) {
				checked.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := checked.Load(); got > maxChallengeAttempts {
		t.Fatalf("%d guesses were checked against a %d-attempt challenge", got, maxChallengeAttempts)
	}
}

func TestChallengeAttemptsAreBoundedAcrossReplacementChallenges(t *testing.T) {
	ctx := context.Background()
	s, _ := newSvc(t, &fakeMailer{})
	enr, _ := s.BeginEnrollment(ctx, "u1", "a@b.com", MethodTOTP)
	s.ConfirmEnrollment(ctx, "u1", currentCode(t, enr.Secret))

	for i := 0; i < maxAccountChallengeAttempts; i++ {
		ch, err := s.StartChallenge(ctx, "u1", "a@b.com", MethodTOTP)
		if err != nil {
			t.Fatalf("challenge %d was refused early: %v", i, err)
		}
		_, _ = s.VerifyChallenge(ctx, ch.Token, "not-a-code")
	}
	if _, err := s.StartChallenge(ctx, "u1", "a@b.com", MethodTOTP); !errors.Is(err, ErrTooManyAttempts) {
		t.Fatalf("replacement challenge reset the account guess budget: %v", err)
	}
}

func TestEmailChallengeCanOnlySucceedOnceConcurrently(t *testing.T) {
	ctx := context.Background()
	m := &fakeMailer{enabled: true}
	s, _ := newSvc(t, m)
	if _, err := s.BeginEnrollment(ctx, "u1", "a@b.com", MethodEmail); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConfirmEnrollment(ctx, "u1", extractCode(m.last)); err != nil {
		t.Fatal(err)
	}
	ch, err := s.StartChallenge(ctx, "u1", "a@b.com", MethodEmail)
	if err != nil {
		t.Fatal(err)
	}
	code := extractCode(m.last)

	var successes atomic.Int32
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.VerifyChallenge(ctx, ch.Token, code); err == nil {
				successes.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := successes.Load(); got != 1 {
		t.Fatalf("the same email challenge succeeded %d times, want exactly once", got)
	}
}

func TestEmailMethodRequiresSMTP(t *testing.T) {
	ctx := context.Background()
	s, _ := newSvc(t, &fakeMailer{enabled: false})

	if _, err := s.BeginEnrollment(ctx, "u1", "a@b.com", MethodEmail); !errors.Is(err, ErrEmailUnavailable) {
		t.Errorf("email enrollment without SMTP gave %v, want ErrEmailUnavailable", err)
	}
	st, _ := s.Status(ctx, "u1")
	if st.EmailAvailable {
		t.Error("status offers email 2fa with no SMTP configured")
	}
}

func TestEmailEnrollmentAndLogin(t *testing.T) {
	ctx := context.Background()
	m := &fakeMailer{enabled: true}
	s, _ := newSvc(t, m)

	if _, err := s.BeginEnrollment(ctx, "u1", "a@b.com", MethodEmail); err != nil {
		t.Fatal(err)
	}
	code := extractCode(m.last)
	if code == "" {
		t.Fatalf("no code in the email body: %q", m.last)
	}
	if _, err := s.ConfirmEnrollment(ctx, "u1", code); err != nil {
		t.Fatalf("confirm with mailed code: %v", err)
	}

	ch, err := s.StartChallenge(ctx, "u1", "a@b.com", MethodEmail)
	if err != nil {
		t.Fatal(err)
	}
	// The address is masked so a shoulder-surfer does not read it off the page.
	if ch.SentTo == "a@b.com" || !strings.Contains(ch.SentTo, "*") {
		t.Errorf("address was not masked: %q", ch.SentTo)
	}
	if _, err := s.VerifyChallenge(ctx, ch.Token, extractCode(m.last)); err != nil {
		t.Errorf("mailed sign-in code rejected: %v", err)
	}
}

func TestDisableClearsEverything(t *testing.T) {
	ctx := context.Background()
	s, d := newSvc(t, &fakeMailer{})
	enr, _ := s.BeginEnrollment(ctx, "u1", "a@b.com", MethodTOTP)
	s.ConfirmEnrollment(ctx, "u1", currentCode(t, enr.Secret))

	if err := s.Disable(ctx, "u1"); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.Status(ctx, "u1"); st.Enabled {
		t.Error("2fa still enabled after disable")
	}
	var n int
	d.QueryRowContext(ctx, `SELECT count(*) FROM recovery_codes WHERE user_id='u1'`).Scan(&n)
	if n != 0 {
		t.Errorf("%d recovery codes survived disable", n)
	}
}

func extractCode(body string) string {
	for _, f := range strings.Fields(body) {
		f = strings.Trim(f, ".,\n")
		if len(f) == emailCodeDigits {
			allDigits := true
			for _, r := range f {
				if r < '0' || r > '9' {
					allDigits = false
					break
				}
			}
			if allDigits {
				return f
			}
		}
	}
	return ""
}
