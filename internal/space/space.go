// Package space manages storage roots and who may do what inside them.
//
// A space is the one concept that is not a folder: an owner, a member list, and
// a directory on disk. Personal spaces and shared folders are the same thing
// with different membership, so there is a single code path.
package space

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/db"
	"github.com/greenlogles/fileyard/internal/secret"
	"github.com/greenlogles/fileyard/internal/storage"
	"github.com/greenlogles/fileyard/internal/vfs"
)

var (
	ErrNotFound     = errors.New("space not found")
	ErrForbidden    = errors.New("insufficient permission")
	ErrSlugTaken    = errors.New("a space with that name already exists")
	ErrInvalidName  = errors.New("space name is not valid")
	ErrInvalidSlug  = errors.New("folder name is not valid")
	ErrNotMember    = errors.New("user is not a member of this space")
	ErrOwnerRemoval = errors.New("the owner cannot be removed from their own space")
	// ErrOwnerRoleChange refuses demoting the owner below manager.
	ErrOwnerRoleChange = errors.New("the owner's role in their own space cannot be changed")
	// ErrPersonalTransfer refuses giving away a personal space: it is where an
	// account's own files live, and its owner would be left with none.
	ErrPersonalTransfer = errors.New("a personal space cannot change owner")
	// ErrTransferTarget refuses a new owner who is missing or disabled.
	ErrTransferTarget = errors.New("the new owner must be an active account")
	// ErrReadOnly refuses a write to a read-only space. It is returned joined
	// with ErrForbidden, so every caller that handles one handles the other.
	ErrReadOnly = errors.New("this space is read-only")
)

// Role is a capability level. There are deliberately only three, with no
// inheritance overrides and no deny rules.
type Role string

const (
	RoleViewer  Role = "viewer"  // read and download
	RoleEditor  Role = "editor"  // plus write and delete
	RoleManager Role = "manager" // plus manage members and share links
)

// rank orders roles so a comparison decides whether one satisfies another.
var rank = map[Role]int{RoleViewer: 1, RoleEditor: 2, RoleManager: 3}

func (r Role) Valid() bool { return rank[r] > 0 }

// Satisfies reports whether r grants at least the capability of need.
func (r Role) Satisfies(need Role) bool { return rank[r] >= rank[need] }

type Space struct {
	ID         string     `json:"id"`
	Slug       string     `json:"slug"`
	Name       string     `json:"name"`
	OwnerID    string     `json:"ownerId"`
	IsPersonal bool       `json:"isPersonal"`
	CreatedAt  time.Time  `json:"createdAt"`
	ScannedAt  *time.Time `json:"scannedAt,omitempty"`
	// Origin is "created" (a folder under <data>/spaces) or "discovered" (a
	// folder found from FILEYARD_ATTACH).
	Origin string `json:"origin"`
	// ReadOnly says why writes are refused, or is empty: "server" for an
	// attach entry with readonly=1, "mount" for a folder on a read-only mount,
	// "permission" for a folder the server's user cannot write.
	ReadOnly string `json:"readOnly,omitempty"`
	// NoThumbs is set for spaces whose attach entry turned thumbnails off.
	NoThumbs bool `json:"noThumbs,omitempty"`
	// Snapshots is set for spaces whose attach entry turned on ZFS snapshot
	// history, and with FILEYARD_SNAPSHOTS=zfs for any local space found on a
	// dataset with snapshots. Whether they can be read is decided per request.
	Snapshots bool `json:"snapshots,omitempty"`
	// Role is the requesting user's effective role, filled by ListForUser and
	// Get. Empty when resolved without a user (admin listings, scans).
	Role Role `json:"role,omitempty"`
}

// Member is a user with whole-space access.
type Member struct {
	UserID      string    `json:"userId"`
	Email       string    `json:"email"`
	DisplayName string    `json:"displayName"`
	Role        Role      `json:"role"`
	IsOwner     bool      `json:"isOwner"`
	CreatedAt   time.Time `json:"createdAt"`
}

// Grant is a share of one folder inside a space with one user.
//
// The grantee's and sharer's identities travel with it because every view that
// shows a grant needs to name a person. Returning only opaque IDs forced the UI
// to render hex prefixes, which is unusable for deciding who to revoke.
type Grant struct {
	ID             string    `json:"id"`
	SpaceID        string    `json:"spaceId"`
	SpaceName      string    `json:"spaceName"`
	Path           string    `json:"path"`
	UserID         string    `json:"userId"`
	UserEmail      string    `json:"userEmail"`
	UserName       string    `json:"userName"`
	Role           Role      `json:"role"`
	CreatedBy      string    `json:"createdBy"`
	CreatedByEmail string    `json:"createdByEmail"`
	CreatedByName  string    `json:"createdByName"`
	CreatedAt      time.Time `json:"createdAt"`
}

type Service struct {
	db       *db.DB
	rootDir  string
	backends map[string]storage.Backend
	mu       sync.RWMutex

	// secrets and scratchDir are set by WithObjectStorage and are nil/empty on
	// an install that has never configured an S3 space.
	secrets    *secret.Box
	scratchDir string

	// disc is nil unless FILEYARD_ATTACH is set. attached holds what the last
	// discovery pass learnt about each discovered space; it is guarded by mu.
	disc     *discovery
	attached map[string]attachState
	discMu   sync.Mutex

	// s3CreateMu serializes S3 space creation across its overlap checks.
	s3CreateMu sync.Mutex

	// zfsAll is FILEYARD_SNAPSHOTS=zfs. zfsSeen caches, per created space,
	// whether its folder is on a dataset with snapshots; guarded by zfsMu.
	zfsAll  bool
	zfsMu   sync.Mutex
	zfsSeen map[string]zfsProbe

	// onCreate runs inside the transaction that creates a space.
	onCreate func(ctx context.Context, tx *db.Tx, spaceID string) error
}

// OnCreate registers work that must happen together with creating any space,
// discovered ones included. The caller owns the tables it touches.
func (s *Service) OnCreate(fn func(ctx context.Context, tx *db.Tx, spaceID string) error) {
	s.onCreate = fn
}

func (s *Service) created(ctx context.Context, tx *db.Tx, spaceID string) error {
	if s.onCreate == nil {
		return nil
	}
	return s.onCreate(ctx, tx, spaceID)
}

func NewService(database *db.DB, spacesDir string) *Service {
	return &Service{
		db:       database,
		rootDir:  spacesDir,
		backends: map[string]storage.Backend{},
	}
}

// ---------------------------------------------------------------- lifecycle

// Create makes a space and its directory. The directory name is a readable slug
// rather than the opaque ID: the browsable-disk promise is worthless if /data is
// full of UUIDs.
func (s *Service) Create(ctx context.Context, name, ownerID string, isPersonal bool) (*Space, error) {
	return s.CreateWith(ctx, name, ownerID, isPersonal, CreateOptions{})
}

// CreateOptions chooses the directory name instead of deriving it from the
// space name. The zero value is the old behaviour.
type CreateOptions struct {
	// Slug is the wanted directory name. Empty derives it from the name.
	Slug string
	// Exact makes Slug binding: an invalid or taken one is refused. Without it
	// Slug is only a preference, normalised and suffixed on collision, which is
	// what an automatic caller such as signup needs -- two people called Alex
	// must both get an account.
	Exact bool
}

// CreateWith is Create with control over the directory name.
func (s *Service) CreateWith(ctx context.Context, name, ownerID string, isPersonal bool, opt CreateOptions) (*Space, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 128 {
		return nil, fmt.Errorf("%w: must be 1-128 characters", ErrInvalidName)
	}

	slug, err := s.resolveSlug(ctx, name, opt)
	if err != nil {
		return nil, err
	}

	now := db.Now()
	sp := &Space{
		ID:         auth.NewID(),
		Slug:       slug,
		Name:       name,
		OwnerID:    ownerID,
		IsPersonal: isPersonal,
		CreatedAt:  db.ToTime(now),
		Role:       RoleManager,
	}

	// Create the directory before the row. A directory with no row is invisible
	// and harmless; a row with no directory breaks every listing for that space.
	if _, err := storage.NewLocal(path.Join(s.rootDir, slug)); err != nil {
		return nil, fmt.Errorf("create space directory: %w", err)
	}

	err = s.db.Tx(ctx, func(tx *db.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO spaces (id, slug, name, owner_id, is_personal, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			sp.ID, slug, name, ownerID, boolInt(isPersonal), now, now); err != nil {
			return fmt.Errorf("insert space: %w", err)
		}
		// The owner is a member too, so membership queries need no special case
		// for ownership.
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO space_members (space_id, user_id, role, created_at)
			VALUES (?, ?, ?, ?)`, sp.ID, ownerID, string(RoleManager), now); err != nil {
			return err
		}
		return s.created(ctx, tx, sp.ID)
	})
	if err != nil {
		return nil, err
	}
	return sp, nil
}

func (s *Service) resolveSlug(ctx context.Context, name string, opt CreateOptions) (string, error) {
	want := strings.TrimSpace(opt.Slug)
	switch {
	case want == "":
		return s.uniqueSlug(ctx, name)
	case opt.Exact:
		if err := ValidateSlug(want); err != nil {
			return "", err
		}
		var exists int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM spaces WHERE slug = ?`, want).Scan(&exists); err != nil {
			return "", fmt.Errorf("check slug: %w", err)
		}
		if exists > 0 {
			return "", fmt.Errorf("%w: the folder %q is already used by another space", ErrSlugTaken, want)
		}
		return want, nil
	}
	if base := slugify(want); base != "" {
		return s.uniqueSlug(ctx, base)
	}
	return s.uniqueSlug(ctx, name)
}

// ValidateSlug reports whether s is acceptable as a directory name exactly as
// typed. It is the same alphabet slugify produces, so a chosen name and a
// derived one are indistinguishable on disk.
func ValidateSlug(s string) error {
	if len(s) > maxSlug || !slugPattern.MatchString(s) {
		return fmt.Errorf("%w: use lowercase letters, digits and single hyphens, up to %d characters", ErrInvalidSlug, maxSlug)
	}
	return nil
}

// uniqueSlug derives a directory name from the space name, appending a short
// suffix on collision. Two users may both call a space "Photos".
func (s *Service) uniqueSlug(ctx context.Context, name string) (string, error) {
	base := slugify(name)
	if base == "" {
		base = "space"
	}
	candidate := base
	for attempt := 0; attempt < 20; attempt++ {
		var exists int
		err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM spaces WHERE slug = ?`, candidate).Scan(&exists)
		if err != nil {
			return "", fmt.Errorf("check slug: %w", err)
		}
		if exists == 0 {
			return candidate, nil
		}
		candidate = base + "-" + auth.NewID()[:4]
	}
	return "", ErrSlugTaken
}

const maxSlug = 48

var (
	nonSlug     = regexp.MustCompile(`[^a-z0-9]+`)
	slugPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
)

func slugify(s string) string {
	s = strings.ToLower(s)
	s = nonSlug.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > maxSlug {
		s = strings.Trim(s[:maxSlug], "-")
	}
	return s
}

// Backend returns the storage rooted at a space, caching one per space so the
// symlink-resolved root is computed once rather than per request.
func (s *Service) Backend(ctx context.Context, spaceID string) (storage.Backend, error) {
	s.mu.RLock()
	b, ok := s.backends[spaceID]
	s.mu.RUnlock()
	if ok {
		return b, nil
	}

	row, err := s.storageFor(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	b, err = s.buildBackend(ctx, spaceID, row)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	s.backends[spaceID] = b
	s.mu.Unlock()
	return b, nil
}

func (s *Service) Get(ctx context.Context, spaceID string) (*Space, error) {
	sp, err := scanSpace(s.db.QueryRowContext(ctx, selectSpace+` WHERE id = ?`, spaceID))
	if err != nil {
		return nil, err
	}
	if !s.decorate(sp) {
		return nil, ErrNotFound
	}
	return sp, nil
}

// Rename changes the display name only. The on-disk slug stays put: renaming the
// directory would break any external rsync or backup script pointed at it, and
// the slug is not user-visible in the UI.
func (s *Service) Rename(ctx context.Context, spaceID, name string) error {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 128 {
		return fmt.Errorf("%w: must be 1-128 characters", ErrInvalidName)
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE spaces SET name = ?, updated_at = ? WHERE id = ?`, name, db.Now(), spaceID)
	if err != nil {
		return fmt.Errorf("rename space: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Delete removes the space row and its index. The directory on disk is left
// alone on purpose: deleting a user's files as a side effect of removing a
// database row is not recoverable, and the mirrored layout means the data is
// still perfectly usable where it sits.
func (s *Service) Delete(ctx context.Context, spaceID string) error {
	// An S3 space's marker would otherwise refuse a new space at the same
	// location forever. Best effort: the objects themselves stay, as on disk.
	if r, err := s.storageFor(ctx, spaceID); err == nil && r.kind == BackendS3 {
		if b, err := s.Backend(ctx, spaceID); err == nil {
			if sc, ok := b.(storage.SidecarStore); ok {
				_ = sc.SidecarRemoveAll(ctx, spaceMarkerRel)
			}
		}
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM spaces WHERE id = ?`, spaceID)
	if err != nil {
		return fmt.Errorf("delete space: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	s.mu.Lock()
	delete(s.backends, spaceID)
	delete(s.attached, spaceID)
	s.mu.Unlock()
	return nil
}

func (s *Service) MarkScanned(ctx context.Context, spaceID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE spaces SET scanned_at = ? WHERE id = ?`, db.Now(), spaceID)
	return err
}

// ListAll returns every space, for admin views and the scanner.
func (s *Service) ListAll(ctx context.Context) ([]Space, error) {
	rows, err := s.db.QueryContext(ctx, selectSpace+` ORDER BY created_at`)
	if err != nil {
		return nil, fmt.Errorf("list spaces: %w", err)
	}
	defer rows.Close()
	all, err := scanSpaces(rows)
	if err != nil {
		return nil, err
	}
	return s.visible(all), nil
}

// ---------------------------------------------------------------- access

// ListForUser returns spaces the user can reach through membership, with the
// effective role attached.
func (s *Service) ListForUser(ctx context.Context, userID string) ([]Space, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT sp.id, sp.slug, sp.name, sp.owner_id, sp.is_personal, sp.created_at, sp.scanned_at, sp.origin, m.role
		FROM spaces sp
		JOIN space_members m ON m.space_id = sp.id AND m.user_id = ?
		ORDER BY sp.is_personal DESC, sp.name`, userID)
	if err != nil {
		return nil, fmt.Errorf("list spaces for user: %w", err)
	}
	defer rows.Close()

	var out []Space
	for rows.Next() {
		sp, err := scanSpaceWithRole(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *sp)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return s.visible(out), nil
}

// Resolve determines a user's effective role at a specific path.
//
// Whole-space membership wins if present. Otherwise the most specific matching
// folder grant applies: a grant on "Photos" covers "Photos/2026/img.jpg", and a
// more deeply nested grant overrides a shallower one. Admins are not implicitly
// granted access to other people's files -- being able to administer the server
// is not the same as being entitled to read everyone's documents.
func (s *Service) Resolve(ctx context.Context, userID, spaceID, filePath string) (Role, error) {
	clean, err := vfs.CleanPath(filePath)
	if err != nil {
		return "", err
	}
	return s.resolve(ctx, userID, spaceID, clean, 0)
}

// maxGrantChain bounds how far grant creators are followed back toward a
// member. Real chains are one or two links; hitting the cap (including a
// cycle of grants vouching for each other) denies rather than allows.
const maxGrantChain = 8

type grantCandidate struct {
	path, role, createdBy string
	creatorDisabled       bool
}

func (s *Service) resolve(ctx context.Context, userID, spaceID, clean string, depth int) (Role, error) {
	var role string
	err := s.db.QueryRowContext(ctx,
		`SELECT role FROM space_members WHERE space_id = ? AND user_id = ?`, spaceID, userID).Scan(&role)
	if err == nil {
		return Role(role), nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("check membership: %w", err)
	}
	if depth >= maxGrantChain {
		return "", ErrForbidden
	}

	// Build the ancestor chain: "" (whole space), "a", "a/b", ... so one query
	// can find every grant that could cover this path.
	ancestors := []string{""}
	if clean != "" {
		parts := strings.Split(clean, "/")
		for i := range parts {
			ancestors = append(ancestors, strings.Join(parts[:i+1], "/"))
		}
	}

	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ancestors)), ",")
	args := make([]any, 0, len(ancestors)+2)
	args = append(args, spaceID, userID)
	for _, a := range ancestors {
		args = append(args, a)
	}

	// Longest path first: the most specific grant is the effective one.
	rows, err := s.db.QueryContext(ctx, `
		SELECT g.path, g.role, g.created_by, u.disabled FROM grants g
		JOIN users u ON u.id = g.created_by
		WHERE g.space_id = ? AND g.user_id = ? AND g.path IN (`+placeholders+`)
		ORDER BY length(g.path) DESC`, args...)
	if err != nil {
		return "", fmt.Errorf("check grants: %w", err)
	}
	// Collected before validating: validation queries recursively, and holding
	// this cursor open across that would pin a pooled connection per level.
	var candidates []grantCandidate
	for rows.Next() {
		var c grantCandidate
		var disabled int
		if err := rows.Scan(&c.path, &c.role, &c.createdBy, &disabled); err != nil {
			rows.Close()
			return "", fmt.Errorf("scan grant: %w", err)
		}
		c.creatorDisabled = disabled == 1
		candidates = append(candidates, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("check grants: %w", err)
	}

	for _, c := range candidates {
		ok, err := s.grantVouched(ctx, c, userID, spaceID, depth)
		if err != nil {
			return "", err
		}
		if ok {
			return Role(c.role), nil
		}
	}
	return "", ErrForbidden
}

// grantVouched reports whether a grant's creator still has the authority it
// took to create it: an enabled account that manages the granted path now.
// Without this a share outlives the sharer -- remove a manager from a space and
// everyone they shared folders with keeps access.
func (s *Service) grantVouched(ctx context.Context, c grantCandidate, grantee, spaceID string, depth int) (bool, error) {
	if c.creatorDisabled || c.createdBy == grantee {
		return false, nil
	}
	role, err := s.resolve(ctx, c.createdBy, spaceID, c.path, depth+1)
	if errors.Is(err, ErrForbidden) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return role.Satisfies(RoleManager), nil
}

// Require resolves the user's role and checks it meets need, returning
// ErrForbidden otherwise. Handlers call this on every request rather than
// trusting the previous page's state (CLAUDE.md).
func (s *Service) Require(ctx context.Context, userID, spaceID, filePath string, need Role) (Role, error) {
	role, err := s.Resolve(ctx, userID, spaceID, filePath)
	if err != nil {
		return "", err
	}
	if !role.Satisfies(need) {
		return role, fmt.Errorf("%w: %s required, have %s", ErrForbidden, need, role)
	}
	// Editor is what every write asks for, so this one check covers HTTP,
	// WebDAV, MCP and uploads. It is not a cap on the role: a manager of a
	// read-only space still manages members and share links, which change
	// nothing on disk.
	if need == RoleEditor && s.ReadOnly(spaceID) != "" {
		return role, fmt.Errorf("%w: %w", ErrForbidden, ErrReadOnly)
	}
	return role, nil
}

// ---------------------------------------------------------------- members

func (s *Service) AddMember(ctx context.Context, spaceID, userID string, role Role) error {
	if !role.Valid() {
		return fmt.Errorf("%w: unknown role %q", ErrForbidden, role)
	}
	// The insert below is an upsert, so "adding" the owner with a lower role
	// would demote them -- a manager could lock the owner out of managing their
	// own space, which RemoveMember already refuses for the same reason.
	var ownerID string
	err := s.db.QueryRowContext(ctx, `SELECT owner_id FROM spaces WHERE id = ?`, spaceID).Scan(&ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("look up space: %w", err)
	}
	if ownerID == userID && role != RoleManager {
		return ErrOwnerRoleChange
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO space_members (space_id, user_id, role, created_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (space_id, user_id) DO UPDATE SET role = excluded.role`,
		spaceID, userID, string(role), db.Now())
	if err != nil {
		return fmt.Errorf("add member: %w", err)
	}
	return nil
}

func (s *Service) RemoveMember(ctx context.Context, spaceID, userID string) error {
	var ownerID string
	err := s.db.QueryRowContext(ctx, `SELECT owner_id FROM spaces WHERE id = ?`, spaceID).Scan(&ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("look up space: %w", err)
	}
	// Removing the owner would leave a space nobody can manage.
	if ownerID == userID {
		return ErrOwnerRemoval
	}

	res, err := s.db.ExecContext(ctx,
		`DELETE FROM space_members WHERE space_id = ? AND user_id = ?`, spaceID, userID)
	if err != nil {
		return fmt.Errorf("remove member: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotMember
	}
	return nil
}

// TransferOwnership makes toUserID the space's owner. The new owner becomes a
// manager if they were not one already, and the previous owner stays a
// manager: the transfer moves the responsibilities that come with ownership
// (the space's bytes count against the owner's quota, and only the owner may
// delete the space) without locking anyone out. The new owner can remove the
// previous one afterwards like any other member.
//
// Who may ask for a transfer is the caller's decision, not this method's.
func (s *Service) TransferOwnership(ctx context.Context, spaceID, toUserID string) error {
	return s.db.Tx(ctx, func(tx *db.Tx) error {
		var ownerID string
		var personal int
		err := tx.QueryRowContext(ctx,
			`SELECT owner_id, is_personal FROM spaces WHERE id = ?`, spaceID).Scan(&ownerID, &personal)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("look up space: %w", err)
		}
		if personal == 1 {
			return ErrPersonalTransfer
		}
		var disabled int
		err = tx.QueryRowContext(ctx, `SELECT disabled FROM users WHERE id = ?`, toUserID).Scan(&disabled)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && disabled == 1) {
			return ErrTransferTarget
		}
		if err != nil {
			return fmt.Errorf("look up new owner: %w", err)
		}
		if ownerID == toUserID {
			return nil
		}
		now := db.Now()
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO space_members (space_id, user_id, role, created_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT (space_id, user_id) DO UPDATE SET role = excluded.role`,
			spaceID, toUserID, string(RoleManager), now); err != nil {
			return fmt.Errorf("make new owner a manager: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE spaces SET owner_id = ?, updated_at = ? WHERE id = ?`, toUserID, now, spaceID); err != nil {
			return fmt.Errorf("transfer space: %w", err)
		}
		return nil
	})
}

// OwnedSpace is a space that goes away with its owner's account.
type OwnedSpace struct {
	Space
	// Others counts the people besides the owner who can open it or a folder
	// in it.
	Others int `json:"others"`
}

// ListOwned returns every space a user owns, hidden ones included: deleting
// the account removes those too.
func (s *Service) ListOwned(ctx context.Context, userID string) ([]OwnedSpace, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, slug, name, owner_id, is_personal, created_at, scanned_at, origin
		FROM spaces WHERE owner_id = ? ORDER BY is_personal DESC, name`, userID)
	if err != nil {
		return nil, fmt.Errorf("list owned spaces: %w", err)
	}
	defer rows.Close()
	var out []OwnedSpace
	for rows.Next() {
		sp, err := scanSpace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, OwnedSpace{Space: *sp})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list owned spaces: %w", err)
	}
	for i := range out {
		if err := s.db.QueryRowContext(ctx, `
			SELECT count(*) FROM (
				SELECT user_id FROM space_members WHERE space_id = ?
				UNION SELECT user_id FROM grants WHERE space_id = ?
			) AS people WHERE user_id <> ?`,
			out[i].ID, out[i].ID, userID).Scan(&out[i].Others); err != nil {
			return nil, fmt.Errorf("count people in space: %w", err)
		}
	}
	return out, nil
}

func (s *Service) ListMembers(ctx context.Context, spaceID string) ([]Member, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.user_id, u.email, u.display_name, m.role, m.created_at,
		       CASE WHEN sp.owner_id = m.user_id THEN 1 ELSE 0 END AS is_owner
		FROM space_members m
		JOIN users u ON u.id = m.user_id
		JOIN spaces sp ON sp.id = m.space_id
		WHERE m.space_id = ?
		ORDER BY is_owner DESC, u.email`, spaceID)
	if err != nil {
		return nil, fmt.Errorf("list members: %w", err)
	}
	defer rows.Close()

	var out []Member
	for rows.Next() {
		var (
			m         Member
			role      string
			createdAt int64
			isOwner   int
		)
		if err := rows.Scan(&m.UserID, &m.Email, &m.DisplayName, &role, &createdAt, &isOwner); err != nil {
			return nil, fmt.Errorf("scan member: %w", err)
		}
		m.Role = Role(role)
		m.CreatedAt = db.ToTime(createdAt)
		m.IsOwner = isOwner == 1
		out = append(out, m)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------- grants

// AddGrant shares one folder inside a space with one user. Stored as a row, not
// a filesystem symlink, so /data stays a clean mirror of the virtual tree.
func (s *Service) AddGrant(ctx context.Context, spaceID, filePath, userID string, role Role, createdBy string) (*Grant, error) {
	if !role.Valid() {
		return nil, fmt.Errorf("%w: unknown role %q", ErrForbidden, role)
	}
	clean, err := vfs.CleanPath(filePath)
	if err != nil {
		return nil, err
	}

	now := db.Now()
	g := &Grant{
		ID:        auth.NewID(),
		SpaceID:   spaceID,
		Path:      clean,
		UserID:    userID,
		Role:      role,
		CreatedBy: createdBy,
		CreatedAt: db.ToTime(now),
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO grants (id, space_id, path, user_id, role, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (space_id, path, user_id) DO UPDATE SET role = excluded.role`,
		g.ID, spaceID, clean, userID, string(role), createdBy, now)
	if err != nil {
		return nil, fmt.Errorf("add grant: %w", err)
	}
	return g, nil
}

// GetGrant loads one grant so a caller can authorize against the space and path
// it refers to before acting on it.
func (s *Service) GetGrant(ctx context.Context, grantID string) (*Grant, error) {
	var (
		g         Grant
		role      string
		createdAt int64
	)
	err := s.db.QueryRowContext(ctx, selectGrant+` WHERE g.id = ?`, grantID).
		Scan(&g.ID, &g.SpaceID, &g.SpaceName, &g.Path,
			&g.UserID, &g.UserEmail, &g.UserName, &role,
			&g.CreatedBy, &g.CreatedByEmail, &g.CreatedByName, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("look up grant: %w", err)
	}
	g.Role = Role(role)
	g.CreatedAt = db.ToTime(createdAt)
	return &g, nil
}

// ListGrantsCreatedBy returns every folder share a user has handed out, across
// all spaces, for a single "things I've shared" view.
func (s *Service) ListGrantsCreatedBy(ctx context.Context, userID string) ([]Grant, error) {
	rows, err := s.db.QueryContext(ctx,
		selectGrant+` WHERE g.created_by = ? ORDER BY sp.name, g.path`, userID)
	if err != nil {
		return nil, fmt.Errorf("list grants created by user: %w", err)
	}
	defer rows.Close()
	return scanGrants(rows)
}

func (s *Service) RemoveGrant(ctx context.Context, grantID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM grants WHERE id = ?`, grantID)
	if err != nil {
		return fmt.Errorf("remove grant: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListGrantsForUser powers the "Shared with me" view: folders another user has
// shared, excluding spaces the user is already a full member of.
func (s *Service) ListGrantsForUser(ctx context.Context, userID string) ([]Grant, error) {
	rows, err := s.db.QueryContext(ctx, selectGrant+`
		WHERE g.user_id = ?
		  AND NOT EXISTS (SELECT 1 FROM space_members m WHERE m.space_id = g.space_id AND m.user_id = g.user_id)
		ORDER BY sp.name, g.path`, userID)
	if err != nil {
		return nil, fmt.Errorf("list grants for user: %w", err)
	}
	all, err := scanGrants(rows)
	rows.Close()
	if err != nil {
		return nil, err
	}
	// Only grants that still confer access. Search and MCP build their scope
	// from this list, so a grant whose creator lost authority must not appear
	// here any more than it may pass Resolve.
	live := all[:0]
	for _, g := range all {
		var disabled int
		if err := s.db.QueryRowContext(ctx,
			`SELECT disabled FROM users WHERE id = ?`, g.CreatedBy).Scan(&disabled); err != nil {
			return nil, fmt.Errorf("check grant creator: %w", err)
		}
		ok, err := s.grantVouched(ctx, grantCandidate{
			path: g.Path, role: string(g.Role), createdBy: g.CreatedBy, creatorDisabled: disabled == 1,
		}, userID, g.SpaceID, 0)
		if err != nil {
			return nil, err
		}
		if ok {
			live = append(live, g)
		}
	}
	return live, nil
}

// ListGrantsInSpace lists shares inside a space, for its manage-sharing panel.
func (s *Service) ListGrantsInSpace(ctx context.Context, spaceID string) ([]Grant, error) {
	rows, err := s.db.QueryContext(ctx,
		selectGrant+` WHERE g.space_id = ? ORDER BY g.path`, spaceID)
	if err != nil {
		return nil, fmt.Errorf("list grants in space: %w", err)
	}
	defer rows.Close()
	return scanGrants(rows)
}

// ---------------------------------------------------------------- scanning helpers

const selectSpace = `SELECT id, slug, name, owner_id, is_personal, created_at, scanned_at, origin FROM spaces`

// selectGrant joins both identities so no grant query can forget one and leave
// the UI with a bare ID to render.
const selectGrant = `
	SELECT g.id, g.space_id, sp.name, g.path,
	       g.user_id, u.email, u.display_name,
	       g.role,
	       g.created_by, c.email, c.display_name,
	       g.created_at
	FROM grants g
	JOIN spaces sp ON sp.id = g.space_id
	JOIN users u   ON u.id  = g.user_id
	JOIN users c   ON c.id  = g.created_by`

type rowScanner interface{ Scan(dest ...any) error }

func scanSpace(row rowScanner) (*Space, error) {
	var (
		sp         Space
		isPersonal int
		createdAt  int64
		scannedAt  sql.NullInt64
	)
	err := row.Scan(&sp.ID, &sp.Slug, &sp.Name, &sp.OwnerID, &isPersonal, &createdAt, &scannedAt, &sp.Origin)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("scan space: %w", err)
	}
	sp.IsPersonal = isPersonal == 1
	sp.CreatedAt = db.ToTime(createdAt)
	if scannedAt.Valid {
		t := db.ToTime(scannedAt.Int64)
		sp.ScannedAt = &t
	}
	return &sp, nil
}

func scanSpaceWithRole(row rowScanner) (*Space, error) {
	var (
		sp         Space
		isPersonal int
		createdAt  int64
		scannedAt  sql.NullInt64
		role       string
	)
	err := row.Scan(&sp.ID, &sp.Slug, &sp.Name, &sp.OwnerID, &isPersonal, &createdAt, &scannedAt, &sp.Origin, &role)
	if err != nil {
		return nil, fmt.Errorf("scan space: %w", err)
	}
	sp.IsPersonal = isPersonal == 1
	sp.CreatedAt = db.ToTime(createdAt)
	sp.Role = Role(role)
	if scannedAt.Valid {
		t := db.ToTime(scannedAt.Int64)
		sp.ScannedAt = &t
	}
	return &sp, nil
}

func scanSpaces(rows *sql.Rows) ([]Space, error) {
	var out []Space
	for rows.Next() {
		sp, err := scanSpace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *sp)
	}
	return out, rows.Err()
}

func scanGrants(rows *sql.Rows) ([]Grant, error) {
	var out []Grant
	for rows.Next() {
		var (
			g         Grant
			role      string
			createdAt int64
		)
		if err := rows.Scan(&g.ID, &g.SpaceID, &g.SpaceName, &g.Path,
			&g.UserID, &g.UserEmail, &g.UserName, &role,
			&g.CreatedBy, &g.CreatedByEmail, &g.CreatedByName, &createdAt); err != nil {
			return nil, fmt.Errorf("scan grant: %w", err)
		}
		g.Role = Role(role)
		g.CreatedAt = db.ToTime(createdAt)
		out = append(out, g)
	}
	return out, rows.Err()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Versioning reports whether a space keeps previous copies of overwritten
// files, resolving the per-space override against the server default.
//
// A NULL column means the space never expressed a preference and follows the
// server, which is why this is not a plain boolean: an admin who changes the
// default must move every space that never chose, and only NULL records that.
func (s *Service) Versioning(ctx context.Context, spaceID string, serverDefault bool) bool {
	// Storage support outranks any preference. Resolving it here rather than at
	// each caller keeps the answer the UI shows and the answer the upload path
	// acts on from drifting apart.
	if ok, _ := s.VersioningSupported(ctx, spaceID); !ok {
		return false
	}

	var pref sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		`SELECT versioning FROM spaces WHERE id = ?`, spaceID).Scan(&pref)
	if err != nil || !pref.Valid {
		return serverDefault
	}
	return pref.Int64 == 1
}

// VersioningSupported reports whether this space's storage can keep history at
// all, and when it cannot, what the operator should do instead.
//
// This is deliberately separate from the preference. A setting that appears to
// save and then does nothing is the failure mode the pinned-configuration rule
// in CLAUDE.md exists to prevent, and an unsupported backend is the same
// problem arriving from the other direction.
func (s *Service) VersioningSupported(ctx context.Context, spaceID string) (bool, string) {
	b, err := s.Backend(ctx, spaceID)
	if err != nil {
		return false, "This space's storage could not be opened, so history cannot be kept."
	}
	if b.Capabilities().Has(storage.CapVersioning) {
		return true, ""
	}
	return false, b.Unsupported(storage.CapVersioning)
}

// SetVersioning records a space's preference. A nil pref clears the override
// and returns the space to following the server default.
func (s *Service) SetVersioning(ctx context.Context, spaceID string, pref *bool) error {
	var v any
	if pref != nil {
		v = boolToInt(*pref)
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE spaces SET versioning = ? WHERE id = ?`, v, spaceID)
	if err != nil {
		return fmt.Errorf("set versioning for %s: %w", spaceID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// VersioningPref returns the space's explicit choice, or nil when it follows
// the server default.
func (s *Service) VersioningPref(ctx context.Context, spaceID string) (*bool, error) {
	var pref sql.NullInt64
	if err := s.db.QueryRowContext(ctx,
		`SELECT versioning FROM spaces WHERE id = ?`, spaceID).Scan(&pref); err != nil {
		return nil, ErrNotFound
	}
	if !pref.Valid {
		return nil, nil
	}
	v := pref.Int64 == 1
	return &v, nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
