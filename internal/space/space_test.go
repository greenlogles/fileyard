package space

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/dbtest"
)

type fixture struct {
	svc   *Service
	auth  *auth.Service
	alice *auth.User
	bob   *auth.User
	space *Space
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()

	d := dbtest.Open(t)

	as := auth.NewService(d)
	alice, err := as.CreateUser(ctx, "alice@example.com", "password123", "Alice", false)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := as.CreateUser(ctx, "bob@example.com", "password123", "Bob", false)
	if err != nil {
		t.Fatal(err)
	}

	svc := NewService(d, filepath.Join(dir, "spaces"))
	sp, err := svc.Create(ctx, "Alice Files", alice.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{svc: svc, auth: as, alice: alice, bob: bob, space: sp}
}

func TestRoleSatisfies(t *testing.T) {
	tests := []struct {
		have, need Role
		want       bool
	}{
		{RoleManager, RoleViewer, true},
		{RoleManager, RoleEditor, true},
		{RoleManager, RoleManager, true},
		{RoleEditor, RoleViewer, true},
		{RoleEditor, RoleEditor, true},
		{RoleEditor, RoleManager, false},
		{RoleViewer, RoleViewer, true},
		{RoleViewer, RoleEditor, false},
		{RoleViewer, RoleManager, false},
		{Role("bogus"), RoleViewer, false},
		{Role(""), RoleViewer, false},
	}
	for _, tt := range tests {
		if got := tt.have.Satisfies(tt.need); got != tt.want {
			t.Errorf("%q.Satisfies(%q) = %v, want %v", tt.have, tt.need, got, tt.want)
		}
	}
}

func TestCreateMakesOwnerAManager(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	role, err := f.svc.Resolve(ctx, f.alice.ID, f.space.ID, "")
	if err != nil {
		t.Fatalf("owner cannot resolve their own space: %v", err)
	}
	if role != RoleManager {
		t.Errorf("owner role = %q, want manager", role)
	}

	// The directory must exist on disk, since a row without one breaks listings.
	if _, err := f.svc.Backend(ctx, f.space.ID); err != nil {
		t.Errorf("space backend unavailable: %v", err)
	}
}

func TestNonMemberIsForbidden(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	for _, p := range []string{"", "Photos", "Photos/2026/img.jpg"} {
		if _, err := f.svc.Resolve(ctx, f.bob.ID, f.space.ID, p); !errors.Is(err, ErrForbidden) {
			t.Errorf("non-member at %q = %v, want ErrForbidden", p, err)
		}
	}
}

// Being a server admin is not the same as being entitled to read everyone's
// files. Admin rights are checked in the handlers for admin endpoints only.
func TestAdminGetsNoImplicitFileAccess(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	admin, err := f.auth.CreateUser(ctx, "root@example.com", "password123", "Root", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Resolve(ctx, admin.ID, f.space.ID, "Photos"); !errors.Is(err, ErrForbidden) {
		t.Errorf("admin resolved into another user's space: %v", err)
	}
}

func TestGrantAppliesToSubtree(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	if _, err := f.svc.AddGrant(ctx, f.space.ID, "Photos", f.bob.ID, RoleViewer, f.alice.ID); err != nil {
		t.Fatal(err)
	}

	// The grant covers the folder and everything beneath it.
	for _, p := range []string{"Photos", "Photos/2026", "Photos/2026/img.jpg"} {
		role, err := f.svc.Resolve(ctx, f.bob.ID, f.space.ID, p)
		if err != nil {
			t.Errorf("granted path %q = %v, want access", p, err)
			continue
		}
		if role != RoleViewer {
			t.Errorf("role at %q = %q, want viewer", p, role)
		}
	}

	// It must not leak sideways or upward.
	for _, p := range []string{"", "Documents", "Documents/tax.pdf"} {
		if _, err := f.svc.Resolve(ctx, f.bob.ID, f.space.ID, p); !errors.Is(err, ErrForbidden) {
			t.Errorf("ungranted path %q = %v, want ErrForbidden", p, err)
		}
	}

	// A prefix that is not a path boundary must not match: "PhotosPrivate"
	// starts with "Photos" as a string but is a different folder.
	if _, err := f.svc.Resolve(ctx, f.bob.ID, f.space.ID, "PhotosPrivate/secret.jpg"); !errors.Is(err, ErrForbidden) {
		t.Error("a grant on \"Photos\" leaked into \"PhotosPrivate\"")
	}
}

// The most specific grant wins, so a manager can share a subfolder more widely
// or more narrowly than its parent.
func TestMostSpecificGrantWins(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	if _, err := f.svc.AddGrant(ctx, f.space.ID, "Photos", f.bob.ID, RoleViewer, f.alice.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddGrant(ctx, f.space.ID, "Photos/Shared", f.bob.ID, RoleEditor, f.alice.ID); err != nil {
		t.Fatal(err)
	}

	tests := map[string]Role{
		"Photos":                    RoleViewer,
		"Photos/2026":               RoleViewer,
		"Photos/Shared":             RoleEditor,
		"Photos/Shared/album/x.jpg": RoleEditor,
	}
	for p, want := range tests {
		got, err := f.svc.Resolve(ctx, f.bob.ID, f.space.ID, p)
		if err != nil {
			t.Errorf("resolve %q: %v", p, err)
			continue
		}
		if got != want {
			t.Errorf("role at %q = %q, want %q", p, got, want)
		}
	}
}

func TestMembershipOverridesGrants(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	if _, err := f.svc.AddGrant(ctx, f.space.ID, "Photos", f.bob.ID, RoleViewer, f.alice.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.AddMember(ctx, f.space.ID, f.bob.ID, RoleEditor); err != nil {
		t.Fatal(err)
	}

	// Whole-space membership applies everywhere, including inside the folder
	// that carries a narrower grant.
	for _, p := range []string{"", "Documents", "Photos", "Photos/2026/x.jpg"} {
		role, err := f.svc.Resolve(ctx, f.bob.ID, f.space.ID, p)
		if err != nil {
			t.Errorf("member at %q: %v", p, err)
			continue
		}
		if role != RoleEditor {
			t.Errorf("role at %q = %q, want editor from membership", p, role)
		}
	}
}

func TestRequireChecksLevel(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	if _, err := f.svc.AddGrant(ctx, f.space.ID, "Photos", f.bob.ID, RoleViewer, f.alice.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.Require(ctx, f.bob.ID, f.space.ID, "Photos", RoleViewer); err != nil {
		t.Errorf("viewer denied read access: %v", err)
	}
	if _, err := f.svc.Require(ctx, f.bob.ID, f.space.ID, "Photos", RoleEditor); !errors.Is(err, ErrForbidden) {
		t.Errorf("viewer allowed write access: %v", err)
	}
	if _, err := f.svc.Require(ctx, f.bob.ID, f.space.ID, "Photos", RoleManager); !errors.Is(err, ErrForbidden) {
		t.Errorf("viewer allowed manage access: %v", err)
	}
}

// A traversal in the path argument must be rejected before any grant lookup,
// or "Photos/../Documents" would resolve against the Photos grant.
func TestResolveRejectsTraversal(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	if _, err := f.svc.AddGrant(ctx, f.space.ID, "Photos", f.bob.ID, RoleViewer, f.alice.ID); err != nil {
		t.Fatal(err)
	}
	// This normalizes to "Documents", which bob has no grant on.
	if _, err := f.svc.Resolve(ctx, f.bob.ID, f.space.ID, "Photos/../Documents"); !errors.Is(err, ErrForbidden) {
		t.Errorf("traversal resolved to %v, want ErrForbidden", err)
	}
	if _, err := f.svc.Resolve(ctx, f.bob.ID, f.space.ID, "../../etc/passwd"); err == nil {
		t.Error("escaping traversal was accepted")
	}
}

func TestRemoveGrantRevokesAccess(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	g, err := f.svc.AddGrant(ctx, f.space.ID, "Photos", f.bob.ID, RoleViewer, f.alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Resolve(ctx, f.bob.ID, f.space.ID, "Photos"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.RemoveGrant(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Resolve(ctx, f.bob.ID, f.space.ID, "Photos"); !errors.Is(err, ErrForbidden) {
		t.Errorf("access survived grant removal: %v", err)
	}
}

func TestOwnerCannotBeRemovedFromOwnSpace(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	if err := f.svc.RemoveMember(ctx, f.space.ID, f.alice.ID); !errors.Is(err, ErrOwnerRemoval) {
		t.Errorf("removing the owner gave %v, want ErrOwnerRemoval", err)
	}
	if _, err := f.svc.Resolve(ctx, f.alice.ID, f.space.ID, ""); err != nil {
		t.Errorf("owner lost access: %v", err)
	}
}

func TestSlugsAreUniqueAndReadable(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	a, err := f.svc.Create(ctx, "Family Photos", f.alice.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if a.Slug != "family-photos" {
		t.Errorf("slug = %q, want a readable %q", a.Slug, "family-photos")
	}

	// Two spaces may share a name; the directories must not collide.
	b, err := f.svc.Create(ctx, "Family Photos", f.bob.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if b.Slug == a.Slug {
		t.Errorf("two spaces got the same slug %q", a.Slug)
	}
	if len(b.Slug) <= len("family-photos") {
		t.Errorf("collision slug %q should carry a disambiguating suffix", b.Slug)
	}
}

func TestCreateWithExactSlug(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	sp, err := f.svc.CreateWith(ctx, "Wife's Files", f.alice.ID, false, CreateOptions{Slug: "wife", Exact: true})
	if err != nil {
		t.Fatal(err)
	}
	if sp.Slug != "wife" || sp.Name != "Wife's Files" {
		t.Errorf("got slug %q name %q, want slug %q and the name untouched", sp.Slug, sp.Name, "wife")
	}
	if _, err := os.Stat(filepath.Join(f.svc.rootDir, "wife")); err != nil {
		t.Errorf("directory for the chosen slug was not created: %v", err)
	}

	if _, err := f.svc.CreateWith(ctx, "Other", f.bob.ID, false, CreateOptions{Slug: "wife", Exact: true}); !errors.Is(err, ErrSlugTaken) {
		t.Errorf("taken slug: err = %v, want ErrSlugTaken, never a silent suffix", err)
	}
}

func TestCreateWithExactSlugRejectsInvalid(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	for _, slug := range []string{"Wife", "a_b", "a b", "a--b", "-a", "a-", "a/b", "..", ".yf", "café", strings.Repeat("a", maxSlug+1)} {
		if _, err := f.svc.CreateWith(ctx, "X", f.alice.ID, false, CreateOptions{Slug: slug, Exact: true}); !errors.Is(err, ErrInvalidSlug) {
			t.Errorf("slug %q: err = %v, want ErrInvalidSlug", slug, err)
		}
	}
}

func TestCreateWithPreferredSlug(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	tests := []struct {
		name, pref string
		wantPrefix string
	}{
		{"Alex's Files", "Alex", "alex"},
		{"Alex's Files", "Alex", "alex-"}, // second Alex: suffixed, not refused
		{"Имя's Files", "Имя", "s-files"}, // nothing usable in the preference: fall back to the name
		{"Plain", "", "plain"},
	}
	for _, tt := range tests {
		sp, err := f.svc.CreateWith(ctx, tt.name, f.alice.ID, true, CreateOptions{Slug: tt.pref})
		if err != nil {
			t.Fatalf("%q/%q: %v", tt.name, tt.pref, err)
		}
		if !strings.HasPrefix(sp.Slug, tt.wantPrefix) {
			t.Errorf("%q/%q: slug = %q, want prefix %q", tt.name, tt.pref, sp.Slug, tt.wantPrefix)
		}
	}
}

func TestSlugify(t *testing.T) {
	tests := map[string]string{
		"Family Photos": "family-photos",
		"  Trim  Me  ":  "trim-me",
		"UPPER":         "upper",
		"weird!!!chars": "weird-chars",
		"...":           "",
		"café":          "caf",
		"a/b\\c":        "a-b-c",
	}
	for in, want := range tests {
		if got := slugify(in); got != want {
			t.Errorf("slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestListForUserIncludesRole(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	if err := f.svc.AddMember(ctx, f.space.ID, f.bob.ID, RoleViewer); err != nil {
		t.Fatal(err)
	}

	spaces, err := f.svc.ListForUser(ctx, f.bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(spaces) != 1 {
		t.Fatalf("bob sees %d spaces, want 1", len(spaces))
	}
	if spaces[0].Role != RoleViewer {
		t.Errorf("attached role = %q, want viewer", spaces[0].Role)
	}

	// Alice must not see spaces she is not a member of, and vice versa.
	other, _ := f.svc.Create(ctx, "Bob Private", f.bob.ID, true)
	aliceSpaces, _ := f.svc.ListForUser(ctx, f.alice.ID)
	for _, sp := range aliceSpaces {
		if sp.ID == other.ID {
			t.Error("alice can see a space she is not a member of")
		}
	}
}

// "Shared with me" lists folder grants but not spaces the user already has full
// membership in, which would otherwise appear twice in the UI.
func TestListGrantsForUserExcludesMemberships(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	if _, err := f.svc.AddGrant(ctx, f.space.ID, "Photos", f.bob.ID, RoleViewer, f.alice.ID); err != nil {
		t.Fatal(err)
	}
	grants, err := f.svc.ListGrantsForUser(ctx, f.bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 1 {
		t.Fatalf("bob has %d visible grants, want 1", len(grants))
	}
	if grants[0].SpaceName != "Alice Files" {
		t.Errorf("grant space name = %q, want the space's display name", grants[0].SpaceName)
	}

	if err := f.svc.AddMember(ctx, f.space.ID, f.bob.ID, RoleEditor); err != nil {
		t.Fatal(err)
	}
	grants, _ = f.svc.ListGrantsForUser(ctx, f.bob.ID)
	if len(grants) != 0 {
		t.Errorf("a full member still sees %d redundant grants", len(grants))
	}
}

func TestVersioningSupportedOnLocalStorage(t *testing.T) {
	f := newFixture(t)
	ok, reason := f.svc.VersioningSupported(context.Background(), f.space.ID)
	if !ok {
		t.Fatalf("local storage must support history, got refusal: %s", reason)
	}
	if reason != "" {
		t.Errorf("a supported capability carries no reason, got %q", reason)
	}
}

// A space whose storage cannot be opened must not report history as available:
// the preference would read back as "on" while nothing was ever captured.
func TestVersioningSupportedFailsClosed(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	ok, reason := f.svc.VersioningSupported(ctx, "no-such-space")
	if ok {
		t.Fatal("history was reported available for a space with no storage")
	}
	if reason == "" {
		t.Error("the refusal must explain itself")
	}
	if f.svc.Versioning(ctx, "no-such-space", true) {
		t.Error("the server default overrode a backend that cannot keep history")
	}
}

// AddMember is an upsert, so without a guard "adding" the owner with a lower
// role demotes them below the level needed to manage their own space.
func TestOwnerCannotBeDemoted(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	for _, role := range []Role{RoleViewer, RoleEditor} {
		if err := f.svc.AddMember(ctx, f.space.ID, f.alice.ID, role); !errors.Is(err, ErrOwnerRoleChange) {
			t.Errorf("demoting owner to %s gave %v, want ErrOwnerRoleChange", role, err)
		}
	}
	if role, err := f.svc.Resolve(ctx, f.alice.ID, f.space.ID, ""); err != nil || role != RoleManager {
		t.Errorf("owner role = %q, %v; want manager", role, err)
	}
	if err := f.svc.AddMember(ctx, f.space.ID, f.bob.ID, RoleViewer); err != nil {
		t.Errorf("adding a non-owner member: %v", err)
	}
}

// A grant is the creator's authority passed on. When the creator loses it,
// everyone they shared with must lose it too -- including through a chain of
// re-shares -- and the grant must also drop out of ListGrantsForUser, which
// search and MCP use to decide what a user can see.
func TestGrantLapsesWithCreatorAuthority(t *testing.T) {
	cases := []struct {
		name   string
		revoke func(ctx context.Context, f *fixture, carol *auth.User) error
	}{
		{"creator removed", func(ctx context.Context, f *fixture, carol *auth.User) error {
			return f.svc.RemoveMember(ctx, f.space.ID, f.bob.ID)
		}},
		{"creator demoted", func(ctx context.Context, f *fixture, carol *auth.User) error {
			return f.svc.AddMember(ctx, f.space.ID, f.bob.ID, RoleEditor)
		}},
		{"creator disabled", func(ctx context.Context, f *fixture, carol *auth.User) error {
			return f.auth.SetDisabled(ctx, f.bob.ID, true)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			f := newFixture(t)
			carol, err := f.auth.CreateUser(ctx, "carol@example.com", "password123", "Carol", false)
			if err != nil {
				t.Fatal(err)
			}
			dave, err := f.auth.CreateUser(ctx, "dave@example.com", "password123", "Dave", false)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.svc.AddMember(ctx, f.space.ID, f.bob.ID, RoleManager); err != nil {
				t.Fatal(err)
			}
			// bob -> carol (manager on Photos) -> dave (viewer on Photos/2026)
			if _, err := f.svc.AddGrant(ctx, f.space.ID, "Photos", carol.ID, RoleManager, f.bob.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := f.svc.AddGrant(ctx, f.space.ID, "Photos/2026", dave.ID, RoleViewer, carol.ID); err != nil {
				t.Fatal(err)
			}
			for _, u := range []*auth.User{carol, dave} {
				if _, err := f.svc.Resolve(ctx, u.ID, f.space.ID, "Photos/2026"); err != nil {
					t.Fatalf("%s before revocation: %v", u.Email, err)
				}
			}

			if err := c.revoke(ctx, f, carol); err != nil {
				t.Fatal(err)
			}
			for _, u := range []*auth.User{carol, dave} {
				if _, err := f.svc.Resolve(ctx, u.ID, f.space.ID, "Photos/2026"); !errors.Is(err, ErrForbidden) {
					t.Errorf("%s kept access after %s: %v", u.Email, c.name, err)
				}
				gs, err := f.svc.ListGrantsForUser(ctx, u.ID)
				if err != nil {
					t.Fatal(err)
				}
				if len(gs) != 0 {
					t.Errorf("%s still lists %d grants after %s", u.Email, len(gs), c.name)
				}
			}
		})
	}
}

// Two grantees vouching for each other must not keep a dead chain alive.
func TestGrantCycleDoesNotVouchForItself(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	carol, err := f.auth.CreateUser(ctx, "carol@example.com", "password123", "Carol", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddGrant(ctx, f.space.ID, "Photos", f.bob.ID, RoleManager, carol.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddGrant(ctx, f.space.ID, "Photos", carol.ID, RoleManager, f.bob.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Resolve(ctx, f.bob.ID, f.space.ID, "Photos"); !errors.Is(err, ErrForbidden) {
		t.Errorf("cyclic grants granted access: %v", err)
	}
}

func TestTransferOwnership(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	shared, err := f.svc.Create(ctx, "Family", f.alice.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.AddMember(ctx, shared.ID, f.bob.ID, RoleViewer); err != nil {
		t.Fatal(err)
	}

	if err := f.svc.TransferOwnership(ctx, shared.ID, f.bob.ID); err != nil {
		t.Fatal(err)
	}
	got, err := f.svc.Get(ctx, shared.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.OwnerID != f.bob.ID {
		t.Fatalf("owner = %s, want bob", got.OwnerID)
	}
	roles := map[string]Role{}
	members, err := f.svc.ListMembers(ctx, shared.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		roles[m.UserID] = m.Role
		if m.IsOwner != (m.UserID == f.bob.ID) {
			t.Errorf("%s: isOwner = %v", m.Email, m.IsOwner)
		}
	}
	// The new owner is promoted; the previous one keeps managing.
	if roles[f.bob.ID] != RoleManager || roles[f.alice.ID] != RoleManager {
		t.Errorf("roles after transfer = %v, want both manager", roles)
	}
	// The ownership rules now protect bob, and no longer alice.
	if err := f.svc.RemoveMember(ctx, shared.ID, f.bob.ID); !errors.Is(err, ErrOwnerRemoval) {
		t.Errorf("removing the new owner: err = %v, want ErrOwnerRemoval", err)
	}
	if err := f.svc.RemoveMember(ctx, shared.ID, f.alice.ID); err != nil {
		t.Errorf("removing the previous owner: %v", err)
	}
	// Transferring to the current owner changes nothing and is not an error.
	if err := f.svc.TransferOwnership(ctx, shared.ID, f.bob.ID); err != nil {
		t.Errorf("transfer to current owner: %v", err)
	}
}

func TestTransferOwnershipRefusals(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	shared, err := f.svc.Create(ctx, "Family", f.alice.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	carol, err := f.auth.CreateUser(ctx, "carol@example.com", "password123", "Carol", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.auth.SetDisabled(ctx, carol.ID, true); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		spaceID string
		to      string
		want    error
	}{
		{"personal space", f.space.ID, f.bob.ID, ErrPersonalTransfer},
		{"disabled account", shared.ID, carol.ID, ErrTransferTarget},
		{"no such account", shared.ID, "nobody", ErrTransferTarget},
		{"no such space", "nospace", f.bob.ID, ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := f.svc.TransferOwnership(ctx, tt.spaceID, tt.to); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
	got, err := f.svc.Get(ctx, shared.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.OwnerID != f.alice.ID {
		t.Errorf("a refused transfer changed the owner to %s", got.OwnerID)
	}
}
