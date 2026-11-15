package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/config"
	"github.com/greenlogles/fileyard/internal/dbtest"
	"github.com/greenlogles/fileyard/internal/space"
)

// With personal spaces off, an install that hands each user a named attached
// space must not also give them an empty home space beside it.
func TestCreatePersonalSpaceHonoursConfig(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		want    int
	}{
		{"enabled", true, 1},
		{"disabled", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			d := dbtest.Open(t)
			as := auth.NewService(d)
			spaces := space.NewService(d, filepath.Join(t.TempDir(), "spaces"))
			u, err := as.CreateUser(ctx, "new@example.com", "password123", "New", false)
			if err != nil {
				t.Fatal(err)
			}
			srv := New(Deps{
				Config: config.Config{PersonalSpaces: tc.enabled},
				Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
				Auth:   as,
				Spaces: spaces,
				UI:     http.NotFoundHandler(),
			})
			if err := srv.createPersonalSpace(ctx, u); err != nil {
				t.Fatalf("createPersonalSpace: %v", err)
			}
			list, err := spaces.ListForUser(ctx, u.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(list) != tc.want {
				t.Fatalf("spaces = %d, want %d", len(list), tc.want)
			}
		})
	}
}
