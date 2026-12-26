// Package config resolves runtime configuration from flags, environment, and an
// optional file, in that order of precedence.
package config

import (
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/apidocs"
)

// AppName is the product name. It is referenced here rather than hardcoded across
// the tree so the name lives in one place.
const AppName = "FileYard"

// Accepted values for Watch. The same spellings as SecureCookies, so a user
// does not have to remember which knob takes which words.
const (
	WatchAuto = "auto"
	WatchOn   = "true"
	WatchOff  = "false"
)

// Accepted values for SecureCookies.
const (
	CookieSecureAuto = "auto"
	CookieSecureOn   = "true"
	CookieSecureOff  = "false"
)

// NormalizeCookieSecure maps the spellings people actually type onto the three
// canonical values, so a config carried over from the old boolean flag still
// parses.
func NormalizeCookieSecure(v string) (string, bool) { return normalizeTristate(v) }

// NormalizeWatch does the same for the watcher setting, which was also a plain
// boolean before it grew an auto mode.
func NormalizeWatch(v string) (string, bool) { return normalizeTristate(v) }

func normalizeTristate(v string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "auto":
		return "auto", true
	case "true", "1", "yes", "on", "always":
		return "true", true
	case "false", "0", "no", "off", "never":
		return "false", true
	}
	return "", false
}

type Config struct {
	// Addr is the listen address, e.g. ":8080".
	Addr string
	// Data is the root directory holding spaces/ and the SQLite database.
	Data string
	// BaseURL is the externally reachable origin, used to build share links and
	// invite links. Empty means derive from the request, which is correct behind
	// a single reverse proxy but wrong behind two.
	BaseURL string

	DBDriver string
	DBDSN    string

	LogLevel string

	// TrustProxy enables reading X-Forwarded-For for rate limiting and audit
	// logs. Off by default: when unset, a client can spoof its own address.
	TrustProxy bool

	// LoginAllowCIDRs are addresses and networks, comma-separated, that the
	// per-address sign-in lockout never applies to. They add to what the admin
	// panel keeps in the database and cannot be removed there.
	LoginAllowCIDRs string
	// LoginAllowPrivate keeps the built-in private and loopback ranges on that
	// list. Turn it off when the server sits behind a proxy that does not pass
	// the client address, where "private" would mean "everyone".
	LoginAllowPrivate bool

	// SecureCookies controls the Secure attribute on session cookies:
	// CookieSecureAuto, CookieSecureOn, or CookieSecureOff.
	//
	// Auto is the default and sets it per request, based on whether that request
	// actually arrived over TLS. Forcing it on unconditionally looks safer but
	// is not: a browser silently discards a Secure cookie received over plain
	// HTTP, so a LAN install at http://192.168.x.x logs in, shows the user's
	// name from the response body, and then 401s on the next request with no
	// indication of why. Chrome hides this during development because
	// http://localhost counts as a trustworthy origin and keeps the cookie.
	//
	// Over plain HTTP the attribute protects nothing anyway -- the whole session
	// is already readable on the wire -- so dropping it costs nothing real.
	SecureCookies string

	// ThumbWorkers bounds the thumbnail pool. Peak allocation is 48-78 MB per
	// PNG decode (see CLAUDE.md, Performance notes), so an unbounded pool will OOM a small box.
	ThumbWorkers int
	// ThumbMaxPixels rejects images above this pixel count before decoding.
	// A 30000x30000 PNG is a ~3.6 GB allocation and a trivial DoS.
	ThumbMaxPixels int

	// TrashRetention is how long soft-deleted files survive before purge.
	TrashRetention time.Duration

	// MaxUploadBytes caps a single uploaded file. 0 means unlimited.
	MaxUploadBytes int64
	// PublicUploadMaxBytes separately caps one anonymous file-drop upload. A
	// public token is intentionally usable without an account, so leaving this
	// unbounded would let one request consume all remaining disk space even when
	// ordinary authenticated uploads are unlimited. 0 disables this extra cap.
	PublicUploadMaxBytes int64

	// ScanOnStart runs a full reconcile at boot. The scan is the correctness
	// guarantee; the fsnotify watcher is only an optimization.
	ScanOnStart bool
	// Watch controls the filesystem watcher: WatchAuto, WatchOn, or WatchOff.
	//
	// Auto disables it on filesystems where inotify cannot see out-of-band
	// changes -- NFS, SMB, FUSE and friends -- because there the watcher would
	// appear to work while silently missing every change made by another
	// machine, which is the case it exists for. Off never watches. On forces it
	// even when detection says otherwise, for a filesystem the heuristic gets
	// wrong.
	Watch string

	// RescanInterval is how often the whole tree is reconciled regardless of
	// the watcher. This is the correctness guarantee, not an optimization, so
	// it is never zero: the watcher can miss events and the scan is what
	// notices. On storage where the watcher is unavailable it is the only
	// mechanism, and a shorter interval trades network and disk load for how
	// stale a listing can be.
	RescanInterval time.Duration
	// UpdateCheck asks GitHub once a day whether a newer version is out.
	UpdateCheck bool

	// HashBackfill enables the background sweep that hashes indexed files which
	// have none -- everything that arrived over rsync, SMB, or a restore, since
	// a scan deliberately never hashes.
	//
	// On by default, because without it a sync client meeting a large
	// out-of-band library forces a read per file one request at a time. Off is
	// a legitimate choice on a box where the disk is precious and no sync
	// client is in use: nothing depends on it having run, and the on-demand
	// path stays correct either way.
	HashBackfill bool
	// HashBackfillPause is how long the sweep waits between batches. This is
	// the whole throttle and a crude one: it bounds how often reads happen, not
	// how much bandwidth they take.
	HashBackfillPause time.Duration
	// HashBackfillMaxSize skips files larger than this. Zero means no limit.
	// Hashing a 50 GB disk image in the background to serve a client that may
	// never ask about it is a poor trade; on-demand hashing still covers it.
	HashBackfillMaxSize int64

	// APIDocs controls who may read the OpenAPI description and the reference
	// page: "auth" (any signed-in user, the default), "admin", or "off".
	//
	// Never public in any mode. A homelab server ends up on the internet, and an
	// unauthenticated spec enumerates every endpoint and request shape -- free
	// reconnaissance. The spec is the more useful half to an attacker, not the
	// rendered page, so both are gated together.
	APIDocs string

	// MCP exposes the optional remote Model Context Protocol endpoint and its
	// embedded OAuth authorization server. It is off by default: enabling it
	// makes BaseURL a security boundary and therefore requires a public HTTPS
	// origin rather than a Host header inferred from each request.
	MCP bool
	// MCPWorkers bounds document/media analysis. Extraction handles input an
	// account can upload, so both concurrency and input size are explicit.
	MCPWorkers int
	// MCPMaxAnalyzeBytes skips content extraction above this size. File metadata
	// and ordinary downloads remain available. Zero means no size cap.
	MCPMaxAnalyzeBytes int64
	// MCPMaxTextBytes caps extracted or AI-created text per file.
	MCPMaxTextBytes int64
	// MCPIndexContent runs the background sweep that reads every file and
	// stores its extracted text, so MCP and the web UI can search inside
	// files. Off by default even with MCP on: on a large space it reads every
	// byte once and stores hundreds of megabytes of text in the database.
	// Without it, search covers names and paths, and MCP still extracts a
	// single file's text on demand.
	MCPIndexContent bool

	// Bootstrap admin, applied only when the user table is empty.
	AdminEmail    string
	AdminPassword string
	// SetupToken authorizes the otherwise-public first-admin endpoint. Empty
	// disables browser setup; operators can instead bootstrap with the admin
	// environment variables above. It is environment-only so it does not appear
	// in process listings.
	SetupToken string

	// SecretKey is a base64 32-byte key used to encrypt the few values that must
	// be stored recoverably (TOTP shared secrets). When empty, a key is created
	// at <data>/secret.key on first run.
	SecretKey string

	// AuditRetention is how long audit entries stay queryable in the database.
	AuditRetention time.Duration
	// AuditArchive appends expiring entries to monthly JSONL files under
	// <data>/audit before removing them, so history is kept indefinitely
	// without keeping the table large.
	AuditArchive bool

	// pinned records which settings the operator set explicitly, by flag or by
	// environment variable, as opposed to taking the default.
	//
	// It exists so the admin panel can tell "nobody chose this" from "the
	// operator chose this in their compose file". A value edited in the UI that
	// silently reverted on the next restart would be worse than not offering the
	// field at all.
	pinned map[string]string

	// Versioning keeps previous copies of a file when it is overwritten through
	// the app. This is the server-wide default; a space can override it.
	Versioning bool
	// VersionKeep is the maximum number of versions per file, 0 for unlimited.
	VersionKeep int
	// VersionRetention discards versions older than this, 0 to never expire by
	// age. Both limits apply: the count bounds a file an editor saves every few
	// minutes, the age bounds one edited once a year.
	VersionRetention time.Duration

	// OIDC is optional single sign-on. Empty issuer disables it entirely, and
	// password sign-in always remains available so a provider outage cannot
	// lock everyone out of their own files.
	OIDCIssuer       string
	OIDCClientID     string
	OIDCClientSecret string
	// OIDCRedirectURL defaults to <base-url>/api/auth/oidc/callback.
	OIDCRedirectURL string
	OIDCName        string
	OIDCScopes      string
	// OIDCAllowSignup creates local accounts for unknown identities. Off by
	// default: an identity provider is usually shared with other applications,
	// and everyone who can log in there should not automatically get storage
	// here.
	OIDCAllowSignup bool
	// OIDCAdminGroups grant admin rights, comma-separated. Empty keeps admin
	// entirely local.
	OIDCAdminGroups string
	OIDCGroupsClaim string

	// Attach lists folders on the host to serve as spaces, in addition to the
	// ones under <data>/spaces (see CLAUDE.md, Discovered spaces). PATH-style list; "dir/*" makes
	// every subfolder a space, and "?readonly=1" / "?thumbs=0" are options.
	// Parsed by space.ParseAttach at startup, so a typo stops the server
	// instead of leaving a backup target writable.
	Attach string
	// Snapshots turns on snapshot history for every local space whose folder
	// is on a dataset with snapshots, created spaces included: "zfs", or ""
	// / "off". Attach entries can still turn it on one at a time.
	Snapshots string
	// Restic is the restic binary that backups run, by name or path.
	Restic string
	// PersonalSpaces gives every new account its own space. Off suits an
	// install where each user is given a named space through Attach, so a
	// second, empty home space would only be clutter. Existing personal spaces
	// are untouched either way.
	PersonalSpaces bool

	// SMTP is optional. When unset, invites are copy-paste links.
	SMTPHost string
	SMTPPort int
	SMTPUser string
	SMTPPass string
	SMTPFrom string
}

func Default() Config {
	return Config{
		Addr:                 ":8080",
		Data:                 "./data",
		DBDriver:             "sqlite",
		LogLevel:             "info",
		SecureCookies:        CookieSecureAuto,
		LoginAllowPrivate:    true,
		ThumbWorkers:         min(runtime.GOMAXPROCS(0), 4),
		ThumbMaxPixels:       100 << 20, // 100 megapixels
		TrashRetention:       30 * 24 * time.Hour,
		PublicUploadMaxBytes: 256 << 20,
		ScanOnStart:          true,
		Watch:                WatchAuto,
		RescanInterval:       24 * time.Hour,
		UpdateCheck:          true,
		APIDocs:              "auth",
		MCP:                  false,
		MCPWorkers:           min(runtime.GOMAXPROCS(0), 2),
		MCPMaxAnalyzeBytes:   64 << 20,
		MCPMaxTextBytes:      1 << 20,
		MCPIndexContent:      false,
		HashBackfill:         true,
		HashBackfillPause:    5 * time.Second,
		HashBackfillMaxSize:  0,
		VersionKeep:          10,
		VersionRetention:     30 * 24 * time.Hour,
		AuditRetention:       90 * 24 * time.Hour,
		AuditArchive:         true,
		SMTPPort:             587,
		PersonalSpaces:       true,
		Restic:               "restic",
	}
}

// Load resolves configuration. Flags win over environment, environment wins over
// defaults. Every flag has a FILEYARD_-prefixed environment equivalent.
func Load(args []string) (Config, error) {
	return LoadWith(args, nil)
}

// LoadWith is Load plus a hook to register extra flags on the same FlagSet.
//
// Subcommands use this so that `fileyard backup --data /srv --out f.db` parses in
// one pass. Giving a subcommand its own FlagSet does not work: Go's flag package
// stops at the first flag it does not recognise, so --data would be rejected
// before the shared loader ever saw it.
func LoadWith(args []string, register func(*flag.FlagSet)) (Config, error) {
	c := Default()

	// Environment first so flags can override it.
	envStr("FILEYARD_ADDR", &c.Addr)
	envStr("FILEYARD_DATA", &c.Data)
	envStr("FILEYARD_BASE_URL", &c.BaseURL)
	envStr("FILEYARD_DB_DRIVER", &c.DBDriver)
	envStr("FILEYARD_DB_DSN", &c.DBDSN)
	envStr("FILEYARD_LOG_LEVEL", &c.LogLevel)
	envStr("FILEYARD_ADMIN_EMAIL", &c.AdminEmail)
	envStr("FILEYARD_ADMIN_PASSWORD", &c.AdminPassword)
	envStr("FILEYARD_SETUP_TOKEN", &c.SetupToken)
	envStr("FILEYARD_SECRET_KEY", &c.SecretKey)
	envStr("FILEYARD_OIDC_ISSUER", &c.OIDCIssuer)
	envStr("FILEYARD_OIDC_CLIENT_ID", &c.OIDCClientID)
	envStr("FILEYARD_OIDC_CLIENT_SECRET", &c.OIDCClientSecret)
	envStr("FILEYARD_OIDC_REDIRECT_URL", &c.OIDCRedirectURL)
	envStr("FILEYARD_OIDC_NAME", &c.OIDCName)
	envStr("FILEYARD_OIDC_SCOPES", &c.OIDCScopes)
	envStr("FILEYARD_OIDC_ADMIN_GROUPS", &c.OIDCAdminGroups)
	envStr("FILEYARD_OIDC_GROUPS_CLAIM", &c.OIDCGroupsClaim)
	envBool("FILEYARD_OIDC_ALLOW_SIGNUP", &c.OIDCAllowSignup)
	envStr("FILEYARD_SMTP_HOST", &c.SMTPHost)
	envStr("FILEYARD_SMTP_USER", &c.SMTPUser)
	envStr("FILEYARD_SMTP_PASS", &c.SMTPPass)
	envStr("FILEYARD_SMTP_FROM", &c.SMTPFrom)
	envBool("FILEYARD_TRUST_PROXY", &c.TrustProxy)
	envStr("FILEYARD_LOGIN_ALLOW_CIDRS", &c.LoginAllowCIDRs)
	envBool("FILEYARD_LOGIN_ALLOW_PRIVATE", &c.LoginAllowPrivate)
	envStr("FILEYARD_SECURE_COOKIES", &c.SecureCookies)
	envBool("FILEYARD_SCAN_ON_START", &c.ScanOnStart)
	envStr("FILEYARD_WATCH", &c.Watch)
	envInt("FILEYARD_THUMB_WORKERS", &c.ThumbWorkers)
	envInt("FILEYARD_THUMB_MAX_PIXELS", &c.ThumbMaxPixels)
	envInt("FILEYARD_SMTP_PORT", &c.SMTPPort)
	envInt64("FILEYARD_MAX_UPLOAD_BYTES", &c.MaxUploadBytes)
	envInt64("FILEYARD_PUBLIC_UPLOAD_MAX_BYTES", &c.PublicUploadMaxBytes)
	envDur("FILEYARD_TRASH_RETENTION", &c.TrashRetention)
	envDur("FILEYARD_RESCAN_INTERVAL", &c.RescanInterval)
	envBool("FILEYARD_UPDATE_CHECK", &c.UpdateCheck)
	envDur("FILEYARD_AUDIT_RETENTION", &c.AuditRetention)
	envBool("FILEYARD_AUDIT_ARCHIVE", &c.AuditArchive)
	envBool("FILEYARD_VERSIONING", &c.Versioning)
	envInt("FILEYARD_VERSION_KEEP", &c.VersionKeep)
	envDur("FILEYARD_VERSION_RETENTION", &c.VersionRetention)
	envBool("FILEYARD_MCP", &c.MCP)
	envStr("FILEYARD_ATTACH", &c.Attach)
	envStr("FILEYARD_SNAPSHOTS", &c.Snapshots)
	envStr("FILEYARD_RESTIC", &c.Restic)
	envBool("FILEYARD_PERSONAL_SPACES", &c.PersonalSpaces)
	envInt("FILEYARD_MCP_WORKERS", &c.MCPWorkers)
	envInt64("FILEYARD_MCP_MAX_ANALYZE_BYTES", &c.MCPMaxAnalyzeBytes)
	envInt64("FILEYARD_MCP_MAX_TEXT_BYTES", &c.MCPMaxTextBytes)
	envBool("FILEYARD_MCP_INDEX_CONTENT", &c.MCPIndexContent)

	fs := flag.NewFlagSet(strings.ToLower(AppName), flag.ContinueOnError)
	fs.StringVar(&c.Addr, "addr", c.Addr, "listen address")
	fs.StringVar(&c.Data, "data", c.Data, "data directory holding spaces/ and the database")
	fs.StringVar(&c.BaseURL, "base-url", c.BaseURL, "external origin for share and invite links")
	fs.StringVar(&c.DBDriver, "db-driver", c.DBDriver, "database driver: sqlite or postgres")
	fs.StringVar(&c.DBDSN, "db-dsn", c.DBDSN, "database DSN (required for postgres)")
	fs.StringVar(&c.LogLevel, "log-level", c.LogLevel, "debug, info, warn, or error")
	fs.BoolVar(&c.TrustProxy, "trust-proxy", c.TrustProxy, "trust X-Forwarded-For (only behind a proxy you control)")
	fs.StringVar(&c.LoginAllowCIDRs, "login-allow-cidrs", c.LoginAllowCIDRs, "comma-separated addresses or networks never locked out for failed sign-ins")
	fs.BoolVar(&c.LoginAllowPrivate, "login-allow-private", c.LoginAllowPrivate, "keep the built-in private and loopback ranges on the never-lock-out list")
	fs.StringVar(&c.SecureCookies, "secure-cookies", c.SecureCookies, "Secure attribute on session cookies: auto, true, or false")
	fs.BoolVar(&c.ScanOnStart, "scan-on-start", c.ScanOnStart, "reconcile the index with disk at boot")
	fs.StringVar(&c.Watch, "watch", c.Watch, "filesystem watcher: auto, true, or false")
	fs.BoolVar(&c.UpdateCheck, "update-check", c.UpdateCheck, "ask GitHub once a day whether a newer version is out")
	fs.DurationVar(&c.RescanInterval, "rescan-interval", c.RescanInterval, "how often to reconcile the index with disk regardless of the watcher")
	fs.StringVar(&c.APIDocs, "api-docs", c.APIDocs, "who may read the API reference: auth, admin, or off")
	fs.BoolVar(&c.HashBackfill, "hash-backfill", c.HashBackfill, "hash indexed files that have no content hash, slowly, in the background")
	fs.DurationVar(&c.HashBackfillPause, "hash-backfill-pause", c.HashBackfillPause, "how long the hash backfill waits between batches")
	fs.Int64Var(&c.HashBackfillMaxSize, "hash-backfill-max-size", c.HashBackfillMaxSize, "skip files larger than this in the background hash sweep, 0 for no limit")
	fs.IntVar(&c.ThumbWorkers, "thumb-workers", c.ThumbWorkers, "concurrent thumbnail workers")
	fs.IntVar(&c.ThumbMaxPixels, "thumb-max-pixels", c.ThumbMaxPixels, "reject images above this pixel count")
	fs.DurationVar(&c.TrashRetention, "trash-retention", c.TrashRetention, "how long trashed files survive")
	fs.DurationVar(&c.AuditRetention, "audit-retention", c.AuditRetention, "how long audit entries stay queryable in the database")
	fs.BoolVar(&c.AuditArchive, "audit-archive", c.AuditArchive, "append expiring audit entries to <data>/audit/*.jsonl before removing them")
	fs.StringVar(&c.OIDCIssuer, "oidc-issuer", c.OIDCIssuer, "OpenID Connect issuer URL, e.g. https://auth.example.com")
	fs.StringVar(&c.OIDCClientID, "oidc-client-id", c.OIDCClientID, "OpenID Connect client id")
	fs.StringVar(&c.OIDCClientSecret, "oidc-client-secret", c.OIDCClientSecret, "OpenID Connect client secret")
	fs.StringVar(&c.OIDCRedirectURL, "oidc-redirect-url", c.OIDCRedirectURL, "callback URL; defaults to <base-url>/api/auth/oidc/callback")
	fs.StringVar(&c.OIDCName, "oidc-name", c.OIDCName, "name shown on the sign-in button")
	fs.StringVar(&c.OIDCScopes, "oidc-scopes", c.OIDCScopes, "space-separated scopes to request")
	fs.StringVar(&c.OIDCAdminGroups, "oidc-admin-groups", c.OIDCAdminGroups, "comma-separated groups granting admin")
	fs.StringVar(&c.OIDCGroupsClaim, "oidc-groups-claim", c.OIDCGroupsClaim, "claim holding group membership")
	fs.BoolVar(&c.OIDCAllowSignup, "oidc-allow-signup", c.OIDCAllowSignup, "create accounts for unknown single sign-on identities")
	fs.BoolVar(&c.Versioning, "versioning", c.Versioning, "keep previous copies of overwritten files (server-wide default)")
	fs.IntVar(&c.VersionKeep, "version-keep", c.VersionKeep, "versions kept per file, 0 for unlimited")
	fs.DurationVar(&c.VersionRetention, "version-retention", c.VersionRetention, "discard versions older than this, 0 to keep by count only")
	fs.Int64Var(&c.MaxUploadBytes, "max-upload-bytes", c.MaxUploadBytes, "per-file upload cap, 0 for unlimited")
	fs.Int64Var(&c.PublicUploadMaxBytes, "public-upload-max-bytes", c.PublicUploadMaxBytes, "per-file anonymous drop-link cap, 0 for no extra limit")
	fs.BoolVar(&c.MCP, "mcp", c.MCP, "expose the OAuth-protected remote MCP endpoint")
	fs.StringVar(&c.Attach, "attach", c.Attach, "host folders to serve as spaces, e.g. /mnt/backups/*?readonly=1:/srv/media")
	fs.StringVar(&c.Snapshots, "snapshots", c.Snapshots, "show filesystem snapshots as history for every space on one: zfs, or off")
	fs.StringVar(&c.Restic, "restic", c.Restic, "restic binary used for backups, by name or path")
	fs.BoolVar(&c.PersonalSpaces, "personal-spaces", c.PersonalSpaces, "create a personal space for every new account")
	fs.IntVar(&c.MCPWorkers, "mcp-workers", c.MCPWorkers, "concurrent MCP metadata and text extraction workers")
	fs.Int64Var(&c.MCPMaxAnalyzeBytes, "mcp-max-analyze-bytes", c.MCPMaxAnalyzeBytes, "largest file analyzed for MCP search, 0 for unlimited")
	fs.Int64Var(&c.MCPMaxTextBytes, "mcp-max-text-bytes", c.MCPMaxTextBytes, "maximum extracted or MCP-created text bytes per file")
	fs.BoolVar(&c.MCPIndexContent, "mcp-index-content", c.MCPIndexContent, "extract and index the text of every file so search matches file contents (requires --mcp)")

	if register != nil {
		register(fs)
	}

	if err := fs.Parse(args); err != nil {
		return c, err
	}

	// Record the provenance of every setting the admin panel can edit. Flags
	// are reported by the FlagSet; the environment has to be probed by name,
	// because reading it above left no trace.
	c.pinned = map[string]string{}
	for name, env := range editableEnv {
		// An empty value counts as unset. Compose files habitually write
		// `FOO: ${FOO:-}`, which exports an empty string; treating that as
		// pinned would lock the field in the admin panel for everyone using the
		// shipped compose file, with no way to tell why.
		if v, ok := os.LookupEnv(env); ok && strings.TrimSpace(v) != "" {
			c.pinned[name] = env
		}
	}
	fs.Visit(func(f *flag.Flag) {
		if _, editable := editableEnv[f.Name]; editable {
			c.pinned[f.Name] = "--" + f.Name
		}
	})

	if err := c.validate(); err != nil {
		return c, err
	}
	return c, nil
}

// editableEnv lists the settings the admin panel may change, mapped to the
// environment variable that pins them. A setting absent here is not editable at
// runtime at all.
var editableEnv = map[string]string{
	"rescan-interval": "FILEYARD_RESCAN_INTERVAL",
	"update-check":    "FILEYARD_UPDATE_CHECK",
	// Stands for the whole provider: an issuer in the environment pins every
	// single sign-on setting, since half a provider from each place would be
	// impossible to reason about.
	"oidc-issuer": "FILEYARD_OIDC_ISSUER",
}

// PinnedBy returns how a setting was fixed at startup ("--rescan-interval" or
// "FILEYARD_RESCAN_INTERVAL"), or "" when it was left at its default and is
// therefore safe to edit at runtime.
func (c Config) PinnedBy(name string) string { return c.pinned[name] }

// MailEnabled reports whether SMTP is configured enough to send anything.
func (c Config) MailEnabled() bool { return c.SMTPHost != "" && c.SMTPFrom != "" }

// Editable reports whether the admin panel may change this setting.
func (c Config) Editable(name string) bool {
	_, ok := editableEnv[name]
	return ok && c.pinned[name] == ""
}

func (c *Config) validate() error {
	c.BaseURL = strings.TrimSuffix(strings.TrimSpace(c.BaseURL), "/")
	if c.BaseURL != "" {
		base, err := url.Parse(c.BaseURL)
		if err != nil || (!strings.EqualFold(base.Scheme, "http") && !strings.EqualFold(base.Scheme, "https")) || base.Host == "" ||
			base.User != nil || (base.Path != "" && base.Path != "/") || base.RawQuery != "" || base.Fragment != "" {
			return fmt.Errorf("base-url must be an http or https origin without credentials, path, query, or fragment")
		}
	}
	if c.Data == "" {
		return fmt.Errorf("data directory must not be empty")
	}
	abs, err := filepath.Abs(c.Data)
	if err != nil {
		return fmt.Errorf("resolve data dir %q: %w", c.Data, err)
	}
	c.Data = abs

	switch c.DBDriver {
	case "sqlite":
		if c.DBDSN == "" {
			c.DBDSN = filepath.Join(c.Data, "fileyard.db")
		}
	case "postgres":
		if c.DBDSN == "" {
			return fmt.Errorf("db-dsn is required when db-driver is postgres")
		}
	default:
		return fmt.Errorf("unknown db-driver %q: want sqlite or postgres", c.DBDriver)
	}

	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("unknown log-level %q", c.LogLevel)
	}

	norm, ok := NormalizeCookieSecure(c.SecureCookies)
	if !ok {
		return fmt.Errorf("unknown secure-cookies %q: want auto, true, or false", c.SecureCookies)
	}
	c.SecureCookies = norm

	watch, ok := NormalizeWatch(c.Watch)
	if !ok {
		return fmt.Errorf("unknown watch %q: want auto, true, or false", c.Watch)
	}
	c.Watch = watch

	if c.VersionKeep < 0 {
		return fmt.Errorf("version-keep cannot be negative, got %d", c.VersionKeep)
	}
	if c.VersionRetention < 0 {
		return fmt.Errorf("version-retention cannot be negative, got %s", c.VersionRetention)
	}

	if c.MailEnabled() && c.BaseURL == "" {
		// Emailed links (password reset, invites) would otherwise be built from
		// the request's Host header. An unauthenticated forgot-password request
		// with a forged Host then mails the victim a valid reset token pointing
		// at the attacker's server. A localhost default is no substitute: it
		// would put a link in the email that works for nobody.
		return fmt.Errorf("FILEYARD_BASE_URL is required when SMTP is configured, " +
			"so emailed reset and invite links cannot be redirected by a forged Host header")
	}

	if c.OIDCIssuer != "" {
		issuer, err := url.Parse(c.OIDCIssuer)
		if err != nil || !strings.EqualFold(issuer.Scheme, "https") || issuer.Host == "" ||
			issuer.User != nil || issuer.RawQuery != "" || issuer.Fragment != "" {
			return fmt.Errorf("oidc-issuer must be an https URL without credentials, query, or fragment")
		}
		if c.OIDCClientID == "" {
			return fmt.Errorf("oidc-client-id is required when oidc-issuer is set")
		}
		if c.OIDCRedirectURL == "" && c.BaseURL == "" {
			// Guessing this from the request Host would mean the redirect URL
			// changes with however the browser reached us, and every provider
			// requires an exact registered match.
			return fmt.Errorf("single sign-on needs base-url or oidc-redirect-url set, " +
				"so the callback address matches what the provider has registered")
		}
	}

	// The periodic scan is the correctness guarantee, so it cannot be turned
	// off by setting it to zero -- that would leave the index permanently stale
	// on any storage the watcher cannot cover.
	if c.RescanInterval < time.Minute {
		return fmt.Errorf("rescan-interval must be at least 1m, got %s", c.RescanInterval)
	}

	switch c.Snapshots {
	case "", "off", "zfs":
	default:
		return fmt.Errorf("unknown snapshots %q: want zfs or off", c.Snapshots)
	}

	if _, ok := apidocs.ParseMode(c.APIDocs); !ok {
		return fmt.Errorf("unknown api-docs %q: want auth, admin, or off", c.APIDocs)
	}
	if c.MCPIndexContent && !c.MCP {
		return fmt.Errorf("mcp-index-content requires mcp to be enabled")
	}
	if c.MCP {
		base, err := url.Parse(c.BaseURL)
		if err != nil || !strings.EqualFold(base.Scheme, "https") || base.Host == "" ||
			base.User != nil || (base.Path != "" && base.Path != "/") || base.RawQuery != "" || base.Fragment != "" {
			return fmt.Errorf("mcp requires base-url to be an https origin without a path, query, or fragment")
		}
		if c.MCPWorkers < 1 {
			return fmt.Errorf("mcp-workers must be at least 1, got %d", c.MCPWorkers)
		}
		if c.MCPMaxAnalyzeBytes < 0 {
			return fmt.Errorf("mcp-max-analyze-bytes cannot be negative, got %d", c.MCPMaxAnalyzeBytes)
		}
		if c.MCPMaxTextBytes < 1 {
			return fmt.Errorf("mcp-max-text-bytes must be positive, got %d", c.MCPMaxTextBytes)
		}
	}

	if c.HashBackfillPause < 0 {
		return fmt.Errorf("hash-backfill-pause cannot be negative, got %s", c.HashBackfillPause)
	}
	if c.HashBackfillMaxSize < 0 {
		return fmt.Errorf("hash-backfill-max-size cannot be negative, got %d", c.HashBackfillMaxSize)
	}

	if c.ThumbWorkers < 1 {
		return fmt.Errorf("thumb-workers must be at least 1, got %d", c.ThumbWorkers)
	}
	if c.ThumbMaxPixels < 1 {
		return fmt.Errorf("thumb-max-pixels must be positive, got %d", c.ThumbMaxPixels)
	}
	if c.TrashRetention < 0 {
		return fmt.Errorf("trash-retention must not be negative")
	}
	if c.MaxUploadBytes < 0 {
		return fmt.Errorf("max-upload-bytes must not be negative")
	}
	if c.PublicUploadMaxBytes < 0 {
		return fmt.Errorf("public-upload-max-bytes must not be negative")
	}
	if (c.AdminEmail == "") != (c.AdminPassword == "") {
		return fmt.Errorf("admin email and password must be set together")
	}
	if c.SetupToken != "" && len(c.SetupToken) < 16 {
		return fmt.Errorf("setup token must be at least 16 characters")
	}
	return nil
}

// CacheDir holds rebuildable caches that cannot live inside a space, such as
// the thumbnails of a read-only discovered space.
func (c Config) CacheDir() string { return filepath.Join(c.Data, "cache") }

// ReceivedDir holds the backups other people store on this server. Outside
// SpacesDir, so no scan, search or space ever sees them.
func (c Config) ReceivedDir() string { return filepath.Join(c.Data, "received") }

// SpacesDir is the root under which every space directory lives.
func (c Config) SpacesDir() string { return filepath.Join(c.Data, "spaces") }

func envStr(key string, dst *string) {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		*dst = v
	}
}

func envBool(key string, dst *bool) {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			*dst = b
		}
	}
}

func envInt(key string, dst *int) {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			*dst = n
		}
	}
}

func envInt64(key string, dst *int64) {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			*dst = n
		}
	}
}

func envDur(key string, dst *time.Duration) {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			*dst = d
		}
	}
}
