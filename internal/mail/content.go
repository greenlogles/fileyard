package mail

import (
	"bytes"
	_ "embed"
	"fmt"
	"html/template"
	"net/url"
	"strings"
)

// Content is what an email says, without how it looks. Each message carries it
// twice, as plain text and as HTML, so the two cannot drift apart.
type Content struct {
	// Paragraphs come first, under the subject, which doubles as the heading.
	Paragraphs []string
	// Code is a one-time code, set apart so it is easy to read and copy.
	Code string
	Rows []Row
	// Action is the one thing to do next. Without a URL it is left out.
	Action Action
	// Note is small print: why this arrived, or what to do if it was unexpected.
	Note string
	// Alert marks a message about something that is failing.
	Alert bool
}

// Row is one labelled detail.
type Row struct{ Label, Value string }

// Action is a link drawn as a button. ShowURL also prints the address, for
// links that must survive a client that does not open buttons.
type Action struct {
	Label, URL string
	ShowURL    bool
}

// Text renders the plain-text part.
func (c Content) Text() string {
	var blocks []string
	blocks = append(blocks, c.Paragraphs...)
	if c.Code != "" {
		blocks = append(blocks, c.Code)
	}
	if len(c.Rows) > 0 {
		lines := make([]string, len(c.Rows))
		for i, r := range c.Rows {
			lines[i] = r.Label + ": " + r.Value
		}
		blocks = append(blocks, strings.Join(lines, "\n"))
	}
	if c.Action.URL != "" {
		blocks = append(blocks, c.Action.Label+":\n"+c.Action.URL)
	}
	if c.Note != "" {
		blocks = append(blocks, c.Note)
	}
	return strings.Join(blocks, "\n\n") + "\n"
}

// logoPNG travels inside the message: a homelab server is often unreachable
// from the reader's mail client, and most clients block remote images anyway.
//
//go:embed logo.png
var logoPNG []byte

const logoCID = "logo@fileyard"

//go:embed layout.html
var layoutHTML string

var layout = template.Must(template.New("layout").Parse(layoutHTML))

func (c Content) html(appName, baseURL, subject string) (string, error) {
	var host string
	if u, err := url.Parse(baseURL); err == nil {
		host = u.Host
	}
	var b bytes.Buffer
	err := layout.Execute(&b, struct {
		Content
		AppName, BaseURL, Host, Subject, LogoCID string
	}{c, appName, baseURL, host, subject, logoCID})
	if err != nil {
		return "", fmt.Errorf("render email: %w", err)
	}
	return b.String(), nil
}
