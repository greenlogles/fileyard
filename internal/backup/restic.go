package backup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// restic's documented exit codes. 10 to 12 exist since 0.17, which is why that
// is the oldest version accepted.
const (
	exitIncomplete = 3
	exitNoRepo     = 10
	exitLocked     = 11
	exitWrongKey   = 12
)

const minResticMinor = 17

var (
	ErrUnavailable = errors.New("restic is not installed on this server")
	ErrLocked      = errors.New("the backup repository is in use by another program; it will be tried again")
	ErrWrongKey    = errors.New("the destination already holds a backup made with a different key")
	ErrNoRepo      = errors.New("there is no backup repository at the destination")
)

// restic runs the external binary. Every credential travels in the child's
// environment and never in its arguments, which any user on the host can read
// from /proc.
type restic struct {
	bin      string
	cacheDir string
}

// repo is one repository with everything needed to open it.
type repo struct {
	dest  Destination
	key   string
	limit int
	// interactive gives up after a few of restic's own retries. It keeps
	// trying an unreachable server for many minutes, which suits a nightly
	// run and not an admin waiting for the answer to "Test connection".
	interactive bool
	// sent, if set, is told about bytes as they reach the destination.
	sent func(n int64)
}

const interactiveRetries = 3

// resultError is a restic failure with its exit code.
type resultError struct {
	code int
	msg  string
}

func (e *resultError) Error() string { return e.msg }

func exitCode(err error) int {
	var re *resultError
	if errors.As(err, &re) {
		return re.code
	}
	return -1
}

var versionRE = regexp.MustCompile(`^restic (\d+)\.(\d+)(\.\d+)?`)

// version reports the installed version, or why restic cannot be used.
func (r *restic) version(ctx context.Context) (string, error) {
	bin, err := exec.LookPath(r.bin)
	if err != nil {
		return "", ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "version").Output()
	if err != nil {
		return "", fmt.Errorf("%w: it did not start", ErrUnavailable)
	}
	m := versionRE.FindStringSubmatch(string(out))
	if m == nil {
		return "", fmt.Errorf("%w: unrecognised version", ErrUnavailable)
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	if major == 0 && minor < minResticMinor {
		return "", fmt.Errorf("restic %s.%s is too old: 0.%d or newer is needed", m[1], m[2], minResticMinor)
	}
	return strings.TrimPrefix(m[0], "restic "), nil
}

// passthrough is what a child may inherit. The server's own environment holds
// database, mail and sign-on credentials that restic has no use for.
var passthrough = []string{
	"PATH", "HOME", "SSL_CERT_FILE", "SSL_CERT_DIR", "TZ",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
	"SystemRoot", "SYSTEMROOT",
}

func (r *restic) env(rp repo) []string {
	var env []string
	for _, k := range passthrough {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	env = append(env,
		"RESTIC_REPOSITORY="+rp.dest.repository(),
		"RESTIC_PASSWORD="+rp.key,
		"RESTIC_CACHE_DIR="+r.cacheDir,
		"RESTIC_PROGRESS_FPS=1",
		// Pack files are staged here. The system temp directory is often a
		// small tmpfs, or missing on a read-only container root.
		"TMPDIR="+filepath.Join(r.cacheDir, "tmp"),
	)
	switch rp.dest.Kind {
	case KindS3:
		env = append(env,
			"AWS_ACCESS_KEY_ID="+rp.dest.Username,
			"AWS_SECRET_ACCESS_KEY="+rp.dest.Secret)
		if rp.dest.Region != "" {
			env = append(env, "AWS_DEFAULT_REGION="+rp.dest.Region)
		}
	case KindREST, KindFileYard:
		if rp.dest.Username != "" {
			env = append(env,
				"RESTIC_REST_USERNAME="+rp.dest.Username,
				"RESTIC_REST_PASSWORD="+rp.dest.Secret)
		}
	}
	return env
}

// run executes one command, passing each line of standard output to onLine.
func (r *restic) run(ctx context.Context, rp repo, dir string, onLine func([]byte), args ...string) error {
	bin, err := exec.LookPath(r.bin)
	if err != nil {
		return ErrUnavailable
	}
	if err := os.MkdirAll(filepath.Join(r.cacheDir, "tmp"), 0o700); err != nil {
		return fmt.Errorf("create restic cache: %w", err)
	}
	full := []string{"--json"}
	if rp.dest.Kind == KindS3 {
		lookup := "auto"
		if rp.dest.PathStyle {
			lookup = "path"
		}
		full = append(full, "-o", "s3.bucket-lookup="+lookup)
	}
	if rp.limit > 0 {
		full = append(full, "--limit-upload", strconv.Itoa(rp.limit))
	}
	full = append(full, args...)

	outer := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, full...)
	cmd.Dir = dir
	cmd.Env = r.env(rp)
	// Interrupted rather than killed, so restic removes its lock and the next
	// run does not find the repository in use.
	cmd.Cancel = func() error {
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 20 * time.Second

	stderr := &tail{max: 16 << 10}
	cmd.Stderr = stderr
	if rp.interactive {
		cmd.Stderr = io.MultiWriter(stderr, &retryLimit{left: interactiveRetries, stop: cancel})
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("start restic: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start restic: %w", err)
	}
	stopWatch := func() {}
	if rp.sent != nil {
		stopWatch = watchSent(cmd.Process.Pid, rp.sent)
	}
	br := bufio.NewReaderSize(stdout, 64<<10)
	for {
		line, rerr := br.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 && onLine != nil {
			onLine(line)
		}
		if rerr != nil {
			break
		}
	}
	// Before Wait, which frees the process ID for reuse.
	stopWatch()
	err = cmd.Wait()
	if outer.Err() != nil {
		return outer.Err()
	}
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return &resultError{code: -1, msg: rp.redact("the destination could not be reached: " + retryReason(stderr.String()))}
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return fmt.Errorf("run restic: %w", err)
	}
	switch ee.ExitCode() {
	case exitNoRepo:
		return ErrNoRepo
	case exitLocked:
		return ErrLocked
	case exitWrongKey:
		return ErrWrongKey
	}
	return &resultError{code: ee.ExitCode(), msg: rp.redact(explain(rp.dest.Kind, errorText(stderr.String(), args[0])))}
}

// output runs a command whose result is one JSON document.
func (r *restic) output(ctx context.Context, rp repo, dst any, args ...string) error {
	var buf bytes.Buffer
	if err := r.run(ctx, rp, "", func(l []byte) { buf.Write(l); buf.WriteByte('\n') }, args...); err != nil {
		return err
	}
	if err := json.NewDecoder(&buf).Decode(dst); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read restic %s output: %w", args[0], err)
	}
	return nil
}

const retryMark = ", retrying after "

// retryLimit calls stop once restic has announced a number of retries.
type retryLimit struct {
	left int
	stop func()
}

func (l *retryLimit) Write(p []byte) (int, error) {
	if l.left -= bytes.Count(p, []byte(retryMark)); l.left <= 0 {
		l.stop()
	}
	return len(p), nil
}

// retryReason extracts the cause from the last retry announcement, as in
// "Stat(<config/>) returned error, retrying after 1.3s: dial tcp: refused".
func retryReason(stderr string) string {
	i := strings.LastIndex(stderr, retryMark)
	if i < 0 {
		return "no reason given"
	}
	line := strings.SplitN(stderr[i+len(retryMark):], "\n", 2)[0]
	if _, reason, ok := strings.Cut(line, ": "); ok {
		return strings.TrimPrefix(reason, "Stat: ")
	}
	return line
}

// explain adds what to do about answers that a rest server gives as a bare
// status code.
func explain(kind, msg string) string {
	switch {
	case kind == KindFileYard && strings.Contains(msg, "(403)"):
		return "the other FileYard takes no more data: the space for this backup is full, or its disk is. Its owner can raise the limit"
	case strings.Contains(msg, "(401)"):
		return "the destination refused the user name and password or pairing code (" + msg + ")"
	case strings.Contains(msg, "(413)"):
		return "the destination is full; its owner can raise the limit (" + msg + ")"
	}
	return msg
}

// errorText picks the useful message out of standard error. With --json restic
// writes objects there, and an unexpected failure adds a Go stack trace.
func errorText(stderr, command string) string {
	var last string
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		var m struct {
			Message string `json:"message"`
			Error   struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if strings.HasPrefix(line, "{") && json.Unmarshal([]byte(line), &m) == nil {
			if m.Message != "" {
				last = m.Message
			} else if m.Error.Message != "" {
				last = m.Error.Message
			}
			continue
		}
		if strings.HasPrefix(line, "Fatal: ") {
			last = strings.TrimPrefix(line, "Fatal: ")
		}
	}
	if last == "" {
		last = strings.TrimSpace(strings.SplitN(stderr, "\n", 2)[0])
	}
	last = strings.TrimPrefix(strings.SplitN(last, "\n", 2)[0], "Fatal: ")
	if last == "" {
		return "restic " + command + " failed without saying why"
	}
	if len(last) > 500 {
		last = last[:500] + "..."
	}
	return last
}

func (rp repo) redact(s string) string {
	for _, secret := range []string{rp.key, rp.dest.Secret} {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "***")
		}
	}
	return s
}

// tail keeps the start and the end of what is written to it, so a run
// with a hundred thousand unreadable files does not hold them all in memory.
type tail struct {
	max int
	buf []byte
	end []byte
}

func (t *tail) Write(p []byte) (int, error) {
	n := len(p)
	if room := t.max/2 - len(t.buf); room > 0 {
		k := min(room, len(p))
		t.buf = append(t.buf, p[:k]...)
		p = p[k:]
	}
	t.end = append(t.end, p...)
	if over := len(t.end) - t.max/2; over > 0 {
		t.end = append(t.end[:0], t.end[over:]...)
	}
	return n, nil
}

func (t *tail) String() string { return string(t.buf) + string(t.end) }
