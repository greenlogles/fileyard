package space

import (
	"context"
	"errors"
	"testing"
)

// GetGrant is what lets a handler authorize against the grant's own space and
// path instead of trusting a caller-supplied ID. Without it, DELETE
// /api/grants/{id} acted on any ID presented -- and grant IDs are handed to
// grantees by GET /api/shared, so they are not secret.
func TestGetGrantReturnsSpaceAndPathForAuthorization(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	created, err := f.svc.AddGrant(ctx, f.space.ID, "Photos", f.bob.ID, RoleViewer, f.alice.ID)
	if err != nil {
		t.Fatal(err)
	}

	got, err := f.svc.GetGrant(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetGrant: %v", err)
	}
	if got.SpaceID != f.space.ID || got.Path != "Photos" {
		t.Errorf("GetGrant returned space=%q path=%q, want %q/%q",
			got.SpaceID, got.Path, f.space.ID, "Photos")
	}
	if got.UserID != f.bob.ID {
		t.Errorf("GetGrant returned userId %q, want the grantee %q", got.UserID, f.bob.ID)
	}
	if got.CreatedBy != f.alice.ID {
		t.Errorf("GetGrant returned createdBy %q, want the sharer %q", got.CreatedBy, f.alice.ID)
	}

	if _, err := f.svc.GetGrant(ctx, "no-such-grant"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetGrant on an unknown id = %v, want ErrNotFound", err)
	}
}

// The authorization a handler performs with GetGrant: a third party who somehow
// learns a grant ID still cannot revoke it, because they do not manage the
// folder it refers to.
func TestThirdPartyCannotManageAnotherUsersGrant(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	carol, err := f.auth.CreateUser(ctx, "carol@example.com", "password123", "Carol", false)
	if err != nil {
		t.Fatal(err)
	}

	g, err := f.svc.AddGrant(ctx, f.space.ID, "Photos", f.bob.ID, RoleViewer, f.alice.ID)
	if err != nil {
		t.Fatal(err)
	}

	loaded, err := f.svc.GetGrant(ctx, g.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Carol has no relationship to the space at all.
	if _, err := f.svc.Require(ctx, carol.ID, loaded.SpaceID, loaded.Path, RoleManager); !errors.Is(err, ErrForbidden) {
		t.Errorf("an unrelated user passed the manager check: %v", err)
	}
	// Bob holds the grant but only as a viewer, so he cannot manage it either --
	// though a handler lets him drop his own access, which is his to give up.
	if _, err := f.svc.Require(ctx, f.bob.ID, loaded.SpaceID, loaded.Path, RoleManager); !errors.Is(err, ErrForbidden) {
		t.Errorf("a viewer passed the manager check: %v", err)
	}
	// Alice manages the space, so she may revoke.
	if _, err := f.svc.Require(ctx, f.alice.ID, loaded.SpaceID, loaded.Path, RoleManager); err != nil {
		t.Errorf("the sharer cannot manage her own grant: %v", err)
	}
}

func TestListGrantsCreatedBy(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	if _, err := f.svc.AddGrant(ctx, f.space.ID, "Photos", f.bob.ID, RoleViewer, f.alice.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddGrant(ctx, f.space.ID, "Documents", f.bob.ID, RoleEditor, f.alice.ID); err != nil {
		t.Fatal(err)
	}

	// Everything Alice has shared, in one place, across spaces.
	mine, err := f.svc.ListGrantsCreatedBy(ctx, f.alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) != 2 {
		t.Errorf("alice has shared %d folders, want 2", len(mine))
	}
	for _, g := range mine {
		if g.CreatedBy != f.alice.ID {
			t.Errorf("listing included a grant created by %q", g.CreatedBy)
		}
		if g.SpaceName == "" {
			t.Error("grant is missing the space name the UI needs to show context")
		}
	}

	// Bob shared nothing, so his list is empty even though he is a grantee.
	his, err := f.svc.ListGrantsCreatedBy(ctx, f.bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(his) != 0 {
		t.Errorf("bob appears to have shared %d folders, want 0", len(his))
	}
}

// Every grant query must carry both identities. Returning bare IDs is what
// forced the share dialog to render hex prefixes instead of names.
func TestGrantsCarryIdentities(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)

	created, err := f.svc.AddGrant(ctx, f.space.ID, "Photos", f.bob.ID, RoleViewer, f.alice.ID)
	if err != nil {
		t.Fatal(err)
	}

	check := func(label string, g Grant) {
		t.Helper()
		if g.UserEmail != "bob@example.com" {
			t.Errorf("%s: grantee email = %q, want bob@example.com", label, g.UserEmail)
		}
		if g.UserName != "Bob" {
			t.Errorf("%s: grantee name = %q, want Bob", label, g.UserName)
		}
		if g.CreatedByEmail != "alice@example.com" {
			t.Errorf("%s: sharer email = %q, want alice@example.com", label, g.CreatedByEmail)
		}
	}

	one, err := f.svc.GetGrant(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	check("GetGrant", *one)

	forUser, err := f.svc.ListGrantsForUser(ctx, f.bob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(forUser) != 1 {
		t.Fatalf("ListGrantsForUser returned %d grants", len(forUser))
	}
	check("ListGrantsForUser", forUser[0])

	inSpace, err := f.svc.ListGrantsInSpace(ctx, f.space.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(inSpace) != 1 {
		t.Fatalf("ListGrantsInSpace returned %d grants", len(inSpace))
	}
	check("ListGrantsInSpace", inSpace[0])

	byCreator, err := f.svc.ListGrantsCreatedBy(ctx, f.alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(byCreator) != 1 {
		t.Fatalf("ListGrantsCreatedBy returned %d grants", len(byCreator))
	}
	check("ListGrantsCreatedBy", byCreator[0])
}
