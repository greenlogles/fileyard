package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/audit"
	"github.com/greenlogles/fileyard/internal/auth"

	"github.com/greenlogles/fileyard/internal/notify"
	"github.com/greenlogles/fileyard/internal/share"
	"github.com/greenlogles/fileyard/internal/space"
)

func (s *Server) handleListSpaces(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	spaces, err := s.spaces.ListForUser(r.Context(), u.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"spaces": spaces})
}

func (s *Server) handleCreateSpace(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
		// Slug is the optional directory name under spaces/. Absent, it is
		// derived from the name as before.
		Slug string `json:"slug,omitempty"`
		// Storage is optional; omitting it makes an ordinary local space, which
		// is what nearly every space should be.
		Storage *space.StorageConfig `json:"storage,omitempty"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	u := userFrom(r.Context())

	// Only an admin may point a space at external storage: it means entering
	// credentials the server will hold and use, which is not an ordinary
	// member's decision to make.
	if req.Storage != nil && req.Storage.Kind == space.BackendS3 && !u.IsAdmin {
		writeErr(w, http.StatusForbidden, "only an administrator can create a space on object storage")
		return
	}

	var (
		sp  *space.Space
		err error
		opt = space.CreateOptions{Slug: req.Slug, Exact: true}
	)
	if req.Storage != nil && req.Storage.Kind == space.BackendS3 {
		sp, err = s.spaces.CreateWithStorage(r.Context(), req.Name, u.ID, false, opt, *req.Storage)
	} else {
		sp, err = s.spaces.CreateWith(r.Context(), req.Name, u.ID, false, opt)
	}
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	// Watch it now rather than at the next restart, or files dropped into a
	// brand-new space over rsync would not appear until the periodic rescan.
	if s.watcher != nil {
		s.watcher.AddSpace(r.Context(), sp.ID)
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionSpaceCreated, SpaceID: sp.ID, Detail: sp.Name, IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusCreated, sp)
}

func (s *Server) handleRenameSpace(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")
	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, "", space.RoleManager); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if err := s.spaces.Rename(r.Context(), spaceID, req.Name); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	sp, err := s.spaces.Get(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, sp)
}

func (s *Server) handleDeleteSpace(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")

	sp, err := s.spaces.Get(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	// Only the owner may remove a space, not merely a manager: a manager was
	// invited to help run it, not to dispose of it.
	if sp.OwnerID != u.ID {
		writeErr(w, http.StatusForbidden, "only the owner can delete a space")
		return
	}
	// A personal space may go too: an account given named attached spaces has
	// no use for it, and one with no spaces at all is already a supported
	// state (--personal-spaces=false). The files stay on disk either way.
	if err := s.spaces.Delete(r.Context(), spaceID); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionSpaceDeleted, SpaceID: spaceID, Detail: sp.Name, IP: s.clientIP(r),
	})
	// The files stay on disk by design; tell the client so the UI can say so.
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted": true,
		"note":    "The space was removed from FileYard. Its files remain on disk at " + sp.Slug + ".",
	})
}

func (s *Server) handleScanSpace(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")
	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, "", space.RoleManager); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	res, err := s.idx.ScanSpace(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListMembers(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")
	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, "", space.RoleViewer); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	members, err := s.spaces.ListMembers(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": members})
}

// userSuggestionDTO is deliberately narrower than userDTO: a space manager
// picking a recipient needs a name and an address, not admin or account state.
type userSuggestionDTO struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"displayName"`
}

// handleMemberCandidates suggests accounts to share with. It requires manager
// rights on the space (and on ?path= for a folder share) so the directory is
// visible only to someone who could share with those people anyway. Living
// under /members keeps it closed to app tokens through tokenScopeFor.
func (s *Server) handleMemberCandidates(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")
	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, r.URL.Query().Get("path"), space.RoleManager); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	users, err := s.auth.SearchUsers(r.Context(), r.URL.Query().Get("q"), 20)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	out := make([]userSuggestionDTO, 0, len(users))
	for _, c := range users {
		if c.ID == u.ID {
			continue
		}
		out = append(out, userSuggestionDTO{ID: c.ID, Email: c.Email, DisplayName: c.DisplayName})
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out})
}

func (s *Server) handleAddMember(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string     `json:"email"`
		Role  space.Role `json:"role"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")
	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, "", space.RoleManager); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	target, err := s.auth.GetUserByEmail(r.Context(), req.Email)
	if errors.Is(err, auth.ErrNotFound) {
		s.inviteForShare(w, r, u, req.Email, spaceID, "", req.Role)
		return
	}
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if err := s.spaces.AddMember(r.Context(), spaceID, target.ID, req.Role); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionMemberAdded, SpaceID: spaceID,
		Detail: target.Email + " as " + string(req.Role), IP: s.clientIP(r),
	})

	sp, _ := s.spaces.Get(r.Context(), spaceID)
	spaceName := spaceID
	if sp != nil {
		spaceName = sp.Name
	}
	s.notify.Notify(r.Context(), notify.Event{
		UserID: target.ID, Kind: notify.KindShareSpace,
		ActorID: u.ID, ActorName: displayOf(u),
		SpaceID: spaceID, SpaceName: spaceName,
		Detail: string(req.Role), Email: target.Email,
	})

	writeJSON(w, http.StatusCreated, map[string]any{"userId": target.ID, "role": req.Role})
}

func (s *Server) handleRemoveMember(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")
	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, "", space.RoleManager); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	targetID := r.PathValue("userId")
	target := s.emailOf(r.Context(), targetID)
	if err := s.spaces.RemoveMember(r.Context(), spaceID, targetID); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionMemberRemoved, SpaceID: spaceID, Detail: target, IP: s.clientIP(r),
	})
	w.WriteHeader(http.StatusNoContent)
}

// handleTransferSpace changes a space's owner. The owner may hand it to
// someone already in it; an admin may hand it to any active account, which is
// how a shared space is rescued before its owner's account is deleted (that
// deletion cascades the owner's spaces out of the database).
func (s *Server) handleTransferSpace(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UserID string `json:"userId"`
	}
	if err := decodeJSON(r, &req); err != nil || req.UserID == "" {
		writeErr(w, http.StatusBadRequest, "userId is required")
		return
	}
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")

	sp, err := s.spaces.Get(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if !u.IsAdmin {
		// Outsiders get the same refusal as on every other per-space route.
		if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, "", space.RoleViewer); err != nil {
			s.writeServiceErr(w, r, err)
			return
		}
		// Only the owner, for the same reason only the owner may delete: a
		// manager was invited to help run the space, not to give it away.
		if sp.OwnerID != u.ID {
			writeErr(w, http.StatusForbidden, "only the owner can transfer a space")
			return
		}
		// The space's bytes move onto the new owner's quota, so it goes only
		// to someone who has already been given access, not to any address.
		members, err := s.spaces.ListMembers(r.Context(), spaceID)
		if err != nil {
			s.writeServiceErr(w, r, err)
			return
		}
		if !slices.ContainsFunc(members, func(m space.Member) bool { return m.UserID == req.UserID }) {
			writeErr(w, http.StatusConflict, "add them to the space before making them its owner")
			return
		}
	}
	if err := s.spaces.TransferOwnership(r.Context(), spaceID, req.UserID); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if sp.OwnerID == req.UserID {
		writeJSON(w, http.StatusOK, map[string]any{"ownerId": req.UserID})
		return
	}
	from, to := s.emailOf(r.Context(), sp.OwnerID), s.emailOf(r.Context(), req.UserID)
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionSpaceTransferred, SpaceID: spaceID,
		Detail: sp.Name + ": " + from + " -> " + to, IP: s.clientIP(r),
	})
	if req.UserID != u.ID {
		s.notify.Notify(r.Context(), notify.Event{
			UserID: req.UserID, Kind: notify.KindSpaceOwner,
			ActorID: u.ID, ActorName: displayOf(u),
			SpaceID: spaceID, SpaceName: sp.Name, Email: to,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ownerId": req.UserID})
}

// ---------------------------------------------------------------- grants

func (s *Server) handleSharedWithMe(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	grants, err := s.spaces.ListGrantsForUser(r.Context(), u.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": grants})
}

func (s *Server) handleListGrants(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")
	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, "", space.RoleManager); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	grants, err := s.spaces.ListGrantsInSpace(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": grants})
}

func (s *Server) handleAddGrant(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path  string     `json:"path"`
		Email string     `json:"email"`
		Role  space.Role `json:"role"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")

	// Sharing a folder requires managing that folder, not just editing it:
	// otherwise an editor could widen access beyond what they were given.
	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, req.Path, space.RoleManager); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	target, err := s.auth.GetUserByEmail(r.Context(), req.Email)
	if errors.Is(err, auth.ErrNotFound) {
		s.inviteForShare(w, r, u, req.Email, spaceID, req.Path, req.Role)
		return
	}
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if target.ID == u.ID {
		writeErr(w, http.StatusBadRequest, "you already have access to this folder")
		return
	}

	g, err := s.spaces.AddGrant(r.Context(), spaceID, req.Path, target.ID, req.Role, u.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionGrantAdded, SpaceID: g.SpaceID, Path: g.Path,
		Detail: target.Email + " as " + string(g.Role), IP: s.clientIP(r),
	})

	// One notification for the share itself. Sharing a folder of 50 files must
	// not produce 50 notifications, which is why this fires here and never on
	// the files underneath.
	s.notify.Notify(r.Context(), notify.Event{
		UserID: target.ID, Kind: notify.KindShareGrant,
		ActorID: u.ID, ActorName: displayOf(u),
		SpaceID: g.SpaceID, SpaceName: g.SpaceName, Path: g.Path,
		Detail: string(g.Role), Email: target.Email,
	})

	writeJSON(w, http.StatusCreated, g)
}

func (s *Server) handleRemoveGrant(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())

	// Load the grant first and authorize against what it actually points at.
	// Acting on a caller-supplied ID without this check lets any signed-in user
	// revoke anyone's share -- and grant IDs are handed to grantees by
	// GET /api/shared, so they are not secret.
	g, err := s.spaces.GetGrant(r.Context(), r.PathValue("grantId"))
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	// Managing the folder allows revoking. A grantee may also drop their own
	// access -- "leave this share" is their decision to make.
	if g.UserID != u.ID {
		if _, err := s.spaces.Require(r.Context(), u.ID, g.SpaceID, g.Path, space.RoleManager); err != nil {
			s.writeServiceErr(w, r, err)
			return
		}
	}

	if err := s.spaces.RemoveGrant(r.Context(), g.ID); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionGrantRemoved, SpaceID: g.SpaceID, Path: g.Path,
		Detail: s.emailOf(r.Context(), g.UserID), IP: s.clientIP(r),
	})
	w.WriteHeader(http.StatusNoContent)
}

// handleMySharedGrants lists every folder this user has shared with someone,
// across all spaces, so revoking does not require hunting through each space.
func (s *Server) handleMySharedGrants(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	grants, err := s.spaces.ListGrantsCreatedBy(r.Context(), u.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": grants})
}

// handleMySharedLinks lists every public link this user created. Tokens are
// never included -- they exist in plaintext only at creation.
func (s *Server) handleMySharedLinks(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	links, err := s.links.ListForUser(r.Context(), u.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"links": links})
}

// ---------------------------------------------------------------- links

func (s *Server) handleListLinks(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")
	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, "", space.RoleManager); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	links, err := s.links.ListForSpace(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"links": links})
}

func (s *Server) handleCreateLink(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path         string     `json:"path"`
		Mode         share.Mode `json:"mode"`
		Password     string     `json:"password"`
		ExpiresAt    *time.Time `json:"expiresAt"`
		MaxDownloads *int       `json:"maxDownloads"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	u := userFrom(r.Context())
	spaceID := r.PathValue("id")

	// Publishing to the world requires managing the folder. A drop link also
	// writes into it, so both modes demand the same level.
	if _, err := s.spaces.Require(r.Context(), u.ID, spaceID, req.Path, space.RoleManager); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	link, err := s.links.Create(r.Context(), spaceID, req.Path, u.ID, share.Options{
		Mode:         req.Mode,
		Password:     req.Password,
		ExpiresAt:    req.ExpiresAt,
		MaxDownloads: req.MaxDownloads,
	})
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionLinkCreated, SpaceID: spaceID, Path: link.Path,
		Detail: linkDetail(link), IP: s.clientIP(r),
	})

	// The token is returned exactly once, here. It is stored hashed and cannot
	// be shown again.
	writeJSON(w, http.StatusCreated, map[string]any{
		"link": link,
		"url":  s.publicURL(r, link.Token),
	})
}

func (s *Server) handleDeleteLink(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())

	// Same reasoning as handleRemoveGrant: authorize against the link's own
	// space and path rather than trusting the ID in the URL.
	l, err := s.links.Get(r.Context(), r.PathValue("linkId"))
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if l.CreatedBy != u.ID {
		if _, err := s.spaces.Require(r.Context(), u.ID, l.SpaceID, l.Path, space.RoleManager); err != nil {
			s.writeServiceErr(w, r, err)
			return
		}
	}

	if err := s.links.Delete(r.Context(), l.ID); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionLinkRevoked, SpaceID: l.SpaceID, Path: l.Path,
		Detail: string(l.Mode), IP: s.clientIP(r),
	})
	w.WriteHeader(http.StatusNoContent)
}

// publicURL builds the shareable address. BaseURL is preferred because deriving
// the origin from the request is wrong behind two proxies.
func (s *Server) publicURL(r *http.Request, token string) string {
	base := s.cfg.BaseURL
	if base == "" {
		scheme := "http"
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			scheme = "https"
		}
		base = scheme + "://" + r.Host
	}
	return base + "/s/" + token
}

// ---------------------------------------------------------------- notifications

func (s *Server) handleListNotifications(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := s.notify.List(r.Context(), u.ID, limit)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	unread, err := s.notify.UnreadCount(r.Context(), u.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notifications": items, "unread": unread})
}

// handleUnreadCount is the endpoint the badge polls, kept separate from the list
// so a background poll is one indexed count rather than fifty rows of JSON.
func (s *Server) handleUnreadCount(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	n, err := s.notify.UnreadCount(r.Context(), u.ID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"unread": n})
}

func (s *Server) handleMarkRead(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	var req struct {
		ID string `json:"id"` // empty marks everything read
	}
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}

	if err := s.notify.MarkRead(r.Context(), u.ID, req.ID); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// displayOf names a user for a notification, preferring their display name and
// falling back to the email so a notification never says "Someone".
// emailOf names a user in an audit entry. The ID stands in when the account
// cannot be read, so the entry is still written.
func (s *Server) emailOf(ctx context.Context, userID string) string {
	if u, err := s.auth.GetUser(ctx, userID); err == nil {
		return u.Email
	}
	return userID
}

// linkDetail records a link's limits, which are what make it safe or not to
// have published; the token itself is never logged.
func linkDetail(l *share.Link) string {
	parts := []string{string(l.Mode)}
	if l.HasPassword {
		parts = append(parts, "password")
	}
	if l.ExpiresAt != nil {
		parts = append(parts, "expires "+l.ExpiresAt.UTC().Format(time.RFC3339))
	}
	if l.MaxDownloads != nil {
		parts = append(parts, fmt.Sprintf("max %d downloads", *l.MaxDownloads))
	}
	return strings.Join(parts, ", ")
}

func displayOf(u *auth.User) string {
	if u.DisplayName != "" {
		return u.DisplayName
	}
	return u.Email
}

// handleSpaceStorage reports where a space keeps its bytes, so the settings
// panel can say "this space is on S3" instead of leaving it a mystery. The
// secret key is never returned.
func (s *Server) handleSpaceStorage(w http.ResponseWriter, r *http.Request) {
	spaceID := r.PathValue("id")
	role, err := s.spaces.Require(r.Context(), userFrom(r.Context()).ID, spaceID, "", space.RoleViewer)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	cfg, err := s.spaces.StorageOf(r.Context(), spaceID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	// Every member may know which kind of storage holds the files. The bucket,
	// endpoint and access key ID are infrastructure detail for whoever runs the
	// space, not for everyone it is shared with.
	if !role.Satisfies(space.RoleManager) {
		cfg.S3 = space.S3Settings{}
	}
	writeJSON(w, http.StatusOK, cfg)
}

// handleTestStorage proves a bucket configuration before a space is created
// with it, so the operator finds out while the form is still open rather than
// when the first upload fails.
func (s *Server) handleTestStorage(w http.ResponseWriter, r *http.Request) {
	var req space.S3Settings
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := s.spaces.TestS3(r.Context(), req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "The bucket is reachable and this key can list, write, and delete.",
	})
}
