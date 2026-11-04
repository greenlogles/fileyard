package mail

import (
	"context"
	"strings"
	"testing"
)

func TestDisabledWhenUnconfigured(t *testing.T) {
	cases := []Config{
		{},
		{Host: "smtp.example.com"},     // no From
		{From: "fileyard@example.com"}, // no Host
	}
	for _, c := range cases {
		if New(c).Enabled() {
			t.Errorf("Enabled() true for incomplete config %+v", c)
		}
	}
	if !New(Config{Host: "smtp.example.com", From: "a@b.com"}).Enabled() {
		t.Error("Enabled() false for a complete config")
	}
	if (Disabled{}).Enabled() {
		t.Error("Disabled reports itself enabled")
	}
	if err := (Disabled{}).Send(context.Background(), "a@b.com", "s", "b"); err == nil {
		t.Error("Disabled.Send should return an error")
	}
}

// A display name or subject carrying CR/LF would otherwise inject extra headers
// or a second message body into the SMTP stream.
func TestHeaderInjectionIsRejected(t *testing.T) {
	s := New(Config{Host: "smtp.example.com", Port: 587, From: "fileyard@example.com"})
	ctx := context.Background()

	bad := []string{
		"victim@example.com\r\nBcc: everyone@example.com",
		"victim@example.com\nSubject: spoofed",
	}
	for _, to := range bad {
		if err := s.Send(ctx, to, "subject", "body"); err == nil {
			t.Errorf("accepted a recipient containing a line break: %q", to)
		} else if !strings.Contains(err.Error(), "line break") {
			t.Errorf("rejected for the wrong reason: %v", err)
		}
	}
	if err := s.Send(ctx, "ok@example.com", "hi\r\nX-Evil: yes", "body"); err == nil {
		t.Error("accepted a subject containing a line break")
	}
}

// A body line of a single "." ends the DATA section early and truncates the
// message unless it is dot-stuffed.
func TestBodyIsDotStuffed(t *testing.T) {
	msg := string(buildMessage("from@example.com", "to@example.com", "Subject",
		"first line\n.\nlast line"))

	if !strings.Contains(msg, "\r\n..\r\n") {
		t.Errorf("a lone dot line was not stuffed:\n%s", msg)
	}
	if !strings.Contains(msg, "last line") {
		t.Error("content after the dot line was lost")
	}
	for _, want := range []string{
		"From: from@example.com", "To: to@example.com", "Subject: Subject",
		"Content-Type: text/plain; charset=utf-8",
		"Auto-Submitted: auto-generated",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message is missing %q", want)
		}
	}
	// Headers must be separated from the body by a blank line.
	if !strings.Contains(msg, "\r\n\r\nfirst line") {
		t.Error("no blank line between headers and body")
	}
}
