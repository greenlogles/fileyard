package mail

import (
	"context"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"net"
	netmail "net/mail"
	"net/textproto"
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
	if err := (Disabled{}).Send(context.Background(), "a@b.com", "s", Content{}); err == nil {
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
		if err := s.Send(ctx, to, "subject", Content{}); err == nil {
			t.Errorf("accepted a recipient containing a line break: %q", to)
		} else if !strings.Contains(err.Error(), "line break") {
			t.Errorf("rejected for the wrong reason: %v", err)
		}
	}
	if err := s.Send(ctx, "ok@example.com", "hi\r\nX-Evil: yes", Content{}); err == nil {
		t.Error("accepted a subject containing a line break")
	}
}

// The message is read back from a real SMTP conversation, because dot-stuffing
// happens in the client: a body line of "." must neither end the message early
// nor reach the reader doubled.
func TestMessageSurvivesSMTP(t *testing.T) {
	host, port, got := fakeSMTP(t)
	s := New(Config{Host: host, Port: port, From: "from@example.com",
		AppName: "FileYard", BaseURL: "https://files.example.com"})
	// Long enough to be folded over several lines.
	subject := `Олександра shared "Фотографії з відпустки 2026" with you on FileYard`
	c := Content{
		Paragraphs: []string{"first line\n.\n..two\nlast line"},
		Rows:       []Row{{"Space", `<script>alert(1)</script> Žofie`}},
		Action:     Action{Label: "Open", URL: "https://files.example.com/x?a=1&b=2", ShowURL: true},
		Alert:      true,
	}
	if err := s.Send(context.Background(), "to@example.com", subject, c); err != nil {
		t.Fatal(err)
	}

	raw := <-got
	if header, _, _ := strings.Cut(raw, "\n\n"); strings.ContainsFunc(header, func(r rune) bool { return r > 127 }) {
		t.Errorf("headers are not plain ASCII:\n%s", header)
	}
	msg, err := netmail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{
		"From": "from@example.com", "To": "to@example.com",
		"Auto-Submitted": "auto-generated",
	} {
		if g := msg.Header.Get(k); g != want {
			t.Errorf("%s = %q, want %q", k, g, want)
		}
	}
	if g, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject")); err != nil || g != subject {
		t.Errorf("Subject = %q (%v), want %q", g, err, subject)
	}
	parts := map[string]string{}
	readParts(t, msg.Header.Get("Content-Type"), msg.Body, parts)

	if text := strings.ReplaceAll(parts["text/plain"], "\r\n", "\n"); text != c.Text() {
		t.Errorf("plain text = %q, want %q", text, c.Text())
	}
	html := parts["text/html"]
	for _, want := range []string{
		"files.example.com</a>", "Needs attention", "&lt;script&gt;", "Žofie",
		`href="https://files.example.com/x?a=1&amp;b=2"`, `src="cid:` + logoCID + `"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("html is missing %q", want)
		}
	}
	if strings.Contains(html, "<script") {
		t.Error("a value was not escaped")
	}
	if !strings.HasPrefix(parts["image/png"], "\x89PNG") {
		t.Error("the logo is not a PNG")
	}
}

func TestHTMLWithoutBaseURL(t *testing.T) {
	html, err := Content{Paragraphs: []string{"hello"}}.html("FileYard", "", "Subject")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(html, "href=") {
		t.Error("a link was rendered with no address to point it at")
	}
}

func readParts(t *testing.T, contentType string, r io.Reader, out map[string]string) {
	t.Helper()
	mt, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(mt, "multipart/") {
		b, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		out[mt] = string(b)
		return
	}
	mr := multipart.NewReader(r, params["boundary"])
	for {
		// NextPart decodes quoted-printable by itself, but not base64.
		p, err := mr.NextPart()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		var body io.Reader = p
		if p.Header.Get("Content-Transfer-Encoding") == "base64" {
			body = base64.NewDecoder(base64.StdEncoding, p)
		}
		readParts(t, p.Header.Get("Content-Type"), body, out)
	}
}

// fakeSMTP accepts one message and delivers it as a receiving server would
// store it, with dot-stuffing undone.
func fakeSMTP(t *testing.T) (string, int, <-chan string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	got := make(chan string, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		c := textproto.NewConn(conn)
		c.PrintfLine("220 ready")
		for {
			line, err := c.ReadLine()
			if err != nil {
				return
			}
			switch {
			case line == "DATA":
				c.PrintfLine("354 go on")
				b, err := c.ReadDotBytes()
				if err != nil {
					return
				}
				got <- string(b)
				c.PrintfLine("250 ok")
			case line == "QUIT":
				c.PrintfLine("221 bye")
				return
			default:
				c.PrintfLine("250 ok")
			}
		}
	}()
	addr := l.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port, got
}
