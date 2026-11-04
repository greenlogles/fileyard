// Package mail sends outbound email over SMTP, or does nothing at all when SMTP
// is not configured — which is the common case for a homelab.
//
// Nothing in FileYard depends on email working. Invites are copy-paste links and
// notifications land in the UI regardless; mail is strictly an enhancement.
package mail

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"strings"
	"time"
)

// Config mirrors the SMTP settings in internal/config.
type Config struct {
	Host string
	Port int
	User string
	Pass string
	From string
}

// Sender is the SMTP implementation.
type Sender struct {
	cfg Config
}

func New(cfg Config) *Sender { return &Sender{cfg: cfg} }

// Enabled reports whether enough is configured to attempt delivery.
func (s *Sender) Enabled() bool {
	return s != nil && s.cfg.Host != "" && s.cfg.From != ""
}

func (s *Sender) Send(ctx context.Context, to, subject, body string) error {
	if !s.Enabled() {
		return errors.New("smtp is not configured")
	}
	if err := validateHeader(to); err != nil {
		return fmt.Errorf("recipient: %w", err)
	}
	if err := validateHeader(subject); err != nil {
		return fmt.Errorf("subject: %w", err)
	}

	msg := buildMessage(s.cfg.From, to, subject, body)
	addr := net.JoinHostPort(s.cfg.Host, fmt.Sprint(s.cfg.Port))

	// Dial with the context's deadline rather than smtp.SendMail, which offers
	// no timeout at all and will hang a goroutine on an unreachable host.
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(30 * time.Second)
	}
	conn, err := (&net.Dialer{Deadline: deadline}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("dial smtp %s: %w", addr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(deadline)

	// Port 465 is implicit TLS; everything else starts plaintext and upgrades
	// with STARTTLS if the server offers it.
	if s.cfg.Port == 465 {
		conn = tls.Client(conn, &tls.Config{ServerName: s.cfg.Host})
	}

	client, err := smtp.NewClient(conn, s.cfg.Host)
	if err != nil {
		return fmt.Errorf("smtp handshake: %w", err)
	}
	defer client.Close()

	if s.cfg.Port != 465 {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(&tls.Config{ServerName: s.cfg.Host}); err != nil {
				return fmt.Errorf("starttls: %w", err)
			}
		}
	}

	if s.cfg.User != "" {
		// PlainAuth refuses to send credentials over an unencrypted link unless
		// the host is localhost, which is the behaviour we want: a misconfigured
		// server should fail rather than leak a password in the clear.
		auth := smtp.PlainAuth("", s.cfg.User, s.cfg.Pass, s.cfg.Host)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("smtp auth: %w", err)
		}
	}

	if err := client.Mail(s.cfg.From); err != nil {
		return fmt.Errorf("smtp MAIL FROM: %w", err)
	}
	if err := client.Rcpt(to); err != nil {
		return fmt.Errorf("smtp RCPT TO: %w", err)
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("smtp DATA: %w", err)
	}
	if _, err := w.Write(msg); err != nil {
		w.Close()
		return fmt.Errorf("write message: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("finish message: %w", err)
	}
	return client.Quit()
}

// validateHeader rejects CR and LF, which would otherwise let a crafted display
// name or subject inject extra headers or a second message body.
func validateHeader(v string) error {
	if strings.ContainsAny(v, "\r\n") {
		return errors.New("contains a line break")
	}
	if v == "" {
		return errors.New("is empty")
	}
	return nil
}

func buildMessage(from, to, subject, body string) []byte {
	var b strings.Builder
	b.WriteString("From: " + from + "\r\n")
	b.WriteString("To: " + to + "\r\n")
	b.WriteString("Subject: " + subject + "\r\n")
	b.WriteString("Date: " + time.Now().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	b.WriteString("Auto-Submitted: auto-generated\r\n")
	b.WriteString("\r\n")
	// Dot-stuffing: a line consisting of a single "." would end the DATA
	// section early and truncate the message.
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, ".") {
			line = "." + line
		}
		b.WriteString(line + "\r\n")
	}
	return []byte(b.String())
}

// Disabled is a Sender that reports itself unavailable, used when no SMTP host
// is configured so callers need no nil checks.
type Disabled struct{}

func (Disabled) Enabled() bool { return false }
func (Disabled) Send(context.Context, string, string, string) error {
	return errors.New("smtp is not configured")
}
