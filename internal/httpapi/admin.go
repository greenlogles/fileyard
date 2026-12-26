package httpapi

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/greenlogles/fileyard/internal/audit"
	"github.com/greenlogles/fileyard/internal/auth"
	"github.com/greenlogles/fileyard/internal/config"
	"github.com/greenlogles/fileyard/internal/index"
	"github.com/greenlogles/fileyard/internal/notify"
	"github.com/greenlogles/fileyard/internal/selfcheck"
	"github.com/greenlogles/fileyard/internal/settings"
	"github.com/greenlogles/fileyard/internal/space"
	"github.com/greenlogles/fileyard/internal/storage"
)

// adminUserDTO adds quota and current usage to the ordinary user DTO. Kept
// separate from userDTO rather than adding the fields there, because userDTO
// also rides on login and /api/me responses and there is no reason for those
// to compute a usage query on every session check.
type adminUserDTO struct {
	userDTO
	QuotaBytes int64 `json:"quotaBytes"`
	UsageBytes int64 `json:"usageBytes"`
}

func (s *Server) handleAdminListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.auth.ListUsers(r.Context())
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	out := make([]adminUserDTO, 0, len(users))
	for _, u := range users {
		dto := adminUserDTO{userDTO: toUserDTO(&u), QuotaBytes: u.QuotaBytes}
		if s.quota != nil {
			if used, err := s.quota.Usage(r.Context(), u.ID); err == nil {
				dto.UsageBytes = used
			}
			// A usage query failing is logged nowhere and shown as 0 rather
			// than failing the whole list: one user's row should not take
			// down the admin panel for every account on the server.
		}
		out = append(out, dto)
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out})
}

// handleAdminSetQuota caps a user's storage. 0 clears the cap.
func (s *Server) handleAdminSetQuota(w http.ResponseWriter, r *http.Request) {
	var req struct {
		QuotaBytes int64 `json:"quotaBytes"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := s.auth.SetQuota(r.Context(), r.PathValue("userId"), req.QuotaBytes); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAdminSetDisabled(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Disabled bool `json:"disabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	target := r.PathValue("userId")

	// Locking yourself out is not something to discover after the fact.
	if u := userFrom(r.Context()); u.ID == target && req.Disabled {
		writeErr(w, http.StatusConflict, "you cannot disable your own account")
		return
	}
	if err := s.auth.SetDisabled(r.Context(), target, req.Disabled); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	action := audit.ActionUserEnabled
	if req.Disabled {
		action = audit.ActionUserDisabled
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: userFrom(r.Context()).ID, Action: action, Detail: s.emailOf(r.Context(), target), IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAdminSetAdmin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IsAdmin bool `json:"isAdmin"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	target := r.PathValue("userId")
	if u := userFrom(r.Context()); u.ID == target && !req.IsAdmin {
		writeErr(w, http.StatusConflict, "you cannot remove your own admin rights")
		return
	}
	if err := s.auth.SetAdmin(r.Context(), target, req.IsAdmin); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	action := audit.ActionAdminRevoked
	if req.IsAdmin {
		action = audit.ActionAdminGranted
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: userFrom(r.Context()).ID, Action: action, Detail: s.emailOf(r.Context(), target), IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleAdminUserSpaces lists what deleting an account would take away.
func (s *Server) handleAdminUserSpaces(w http.ResponseWriter, r *http.Request) {
	owned, err := s.spaces.ListOwned(r.Context(), r.PathValue("userId"))
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	type item struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Personal bool   `json:"isPersonal"`
		Folder   string `json:"folder"`
		Others   int    `json:"others"`
	}
	out := make([]item, 0, len(owned))
	for _, sp := range owned {
		out = append(out, item{sp.ID, sp.Name, sp.IsPersonal, s.spaces.Folder(r.Context(), sp.ID), sp.Others})
	}
	writeJSON(w, http.StatusOK, map[string]any{"spaces": out})
}

// handleAdminDeleteUser refuses while other people use a space the account
// owns, unless the request names that space in "drop": they would lose it
// with no warning, and a client that only sends the DELETE cannot have asked.
func (s *Server) handleAdminDeleteUser(w http.ResponseWriter, r *http.Request) {
	target := r.PathValue("userId")
	if u := userFrom(r.Context()); u.ID == target {
		writeErr(w, http.StatusConflict, "you cannot delete your own account")
		return
	}
	owned, err := s.spaces.ListOwned(r.Context(), target)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	var used []string
	for _, sp := range owned {
		if sp.Others > 0 && !slices.Contains(r.URL.Query()["drop"], sp.ID) {
			used = append(used, sp.Name)
		}
	}
	if len(used) > 0 {
		writeErr(w, http.StatusConflict, "other people use spaces this account owns: "+strings.Join(used, ", ")+
			". Give each one a new owner, or confirm that they lose access")
		return
	}
	email := s.emailOf(r.Context(), target)
	// Not left to the cascade, which would leave an S3 space's marker in its
	// bucket and refuse the location to every later space.
	for _, sp := range owned {
		if err := s.spaces.Delete(r.Context(), sp.ID); err != nil && !errors.Is(err, space.ErrNotFound) {
			s.writeServiceErr(w, r, err)
			return
		}
	}
	if err := s.auth.DeleteUser(r.Context(), target); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: userFrom(r.Context()).ID, Action: audit.ActionUserDeleted, Detail: email, IP: s.clientIP(r),
	})
	// Their spaces cascade out of the database, but the files stay on disk, in
	// keeping with never destroying data as a side effect of a row deletion.
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAdminListInvites(w http.ResponseWriter, r *http.Request) {
	invites, err := s.auth.ListInvites(r.Context())
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"invites": invites})
}

// handleAdminTestEmail proves the SMTP configuration actually delivers,
// rather than an admin finding out only when the first real invite goes
// nowhere. Distinct from creating an invite: it sends nothing an end user
// would see and works even when there is no one yet to invite.
func (s *Server) handleAdminTestEmail(w http.ResponseWriter, r *http.Request) {
	var req struct {
		To string `json:"to"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.To = strings.TrimSpace(req.To)
	if req.To == "" {
		writeErr(w, http.StatusBadRequest, "an address is required")
		return
	}
	if err := s.notify.SendTest(r.Context(), req.To); err != nil {
		if errors.Is(err, notify.ErrMailNotConfigured) {
			writeErr(w, http.StatusConflict, "SMTP is not configured")
			return
		}
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAdminCreateInvite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email   string `json:"email"`
		IsAdmin bool   `json:"isAdmin"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	u := userFrom(r.Context())

	inv, err := s.auth.CreateInvite(r.Context(), u.ID, req.Email, req.IsAdmin)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	url := s.inviteURL(r, inv.Token)

	// Try to mail it, and tell the admin what happened either way. The link is
	// still returned: mail is best-effort on a homelab, and an admin who
	// believes it was sent when it was not would leave someone waiting for an
	// email that never arrives.
	emailed := false
	note := "Copy this link now. It cannot be shown again."
	if req.Email != "" {
		// The person's own name, not displayNameFor -- that builds a space name
		// ("Alice's Files") and reads as nonsense in a sentence about who sent
		// the invitation.
		err := s.notify.SendInvite(r.Context(), req.Email, personName(u), url, inv.ExpiresAt)
		switch {
		case err == nil:
			emailed = true
			note = "Sent to " + req.Email + ". Copy the link anyway -- it cannot be shown again."
		case errors.Is(err, notify.ErrMailNotConfigured):
			note = "SMTP is not configured, so send this link yourself. It cannot be shown again."
		default:
			s.log.Warn("could not send invite email", "to", req.Email, "error", err)
			note = "The email could not be sent (" + err.Error() + "), so send this link yourself."
		}
	}

	// The URL is returned exactly once. Only the hash is stored, so an admin
	// who loses this must issue a new invite -- which is the correct tradeoff
	// for a token that grants account creation.
	writeJSON(w, http.StatusCreated, map[string]any{
		"invite":  inv,
		"url":     url,
		"emailed": emailed,
		"note":    note,
	})
}

func (s *Server) handleAdminRevokeInvite(w http.ResponseWriter, r *http.Request) {
	if err := s.auth.RevokeInvite(r.Context(), r.PathValue("inviteId")); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAdminBlockedIPs(w http.ResponseWriter, r *http.Request) {
	ips, err := s.auth.ListBlockedIPs(r.Context())
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ips": ips})
}

func (s *Server) handleAdminUnblockIP(w http.ResponseWriter, r *http.Request) {
	admin := userFrom(r.Context())
	ip := r.PathValue("ip")
	if err := s.auth.UnblockIP(r.Context(), ip); err != nil {
		if errors.Is(err, auth.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "that address is not blocked")
			return
		}
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: admin.ID, Action: audit.ActionIPUnblocked, IP: s.clientIP(r), Detail: ip,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAdminListAllowlist(w http.ResponseWriter, r *http.Request) {
	entries, err := s.auth.ListAllowlist(r.Context())
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Server) handleAdminAddAllowlist(w http.ResponseWriter, r *http.Request) {
	admin := userFrom(r.Context())
	var req struct {
		CIDR string `json:"cidr"`
		Note string `json:"note"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	cidr, err := s.auth.AddAllowlist(r.Context(), req.CIDR, req.Note)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: admin.ID, Action: audit.ActionAllowlistAdded, IP: s.clientIP(r), Detail: cidr,
	})
	writeJSON(w, http.StatusCreated, map[string]string{"cidr": cidr})
}

// The network is a query parameter, not a path segment: it contains a slash.
func (s *Server) handleAdminRemoveAllowlist(w http.ResponseWriter, r *http.Request) {
	admin := userFrom(r.Context())
	cidr := r.URL.Query().Get("cidr")
	if err := s.auth.RemoveAllowlist(r.Context(), cidr); err != nil {
		if errors.Is(err, auth.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "that network is not on the list")
			return
		}
		if errors.Is(err, auth.ErrAllowlistPinned) {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: admin.ID, Action: audit.ActionAllowlistGone, IP: s.clientIP(r), Detail: cidr,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAdminStats(w http.ResponseWriter, r *http.Request) {
	users, err := s.auth.ListUsers(r.Context())
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	spaces, err := s.spaces.ListAll(r.Context())
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	usage, err := s.idx.UsageBySpace(r.Context())
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	type spaceStat struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Slug      string `json:"slug"`
		OwnerID   string `json:"ownerId"`
		Personal  bool   `json:"isPersonal"`
		Bytes     int64  `json:"bytes"`
		ScannedAt any    `json:"scannedAt"`
		Origin    string `json:"origin"`
		Folder    string `json:"folder"`
		ReadOnly  string `json:"readOnly,omitempty"`
	}
	stats := make([]spaceStat, 0, len(spaces))
	var total int64
	var localLive int64
	for _, sp := range spaces {
		b := usage[sp.ID]
		total += b
		if backend, backendErr := s.spaces.Backend(r.Context(), sp.ID); backendErr == nil {
			if _, local := backend.(storage.LocalTree); local {
				localLive += b
			}
		}
		stats = append(stats, spaceStat{
			ID: sp.ID, Name: sp.Name, Slug: sp.Slug,
			OwnerID: sp.OwnerID, Personal: sp.IsPersonal, Bytes: b, ScannedAt: sp.ScannedAt,
			Origin: sp.Origin, Folder: s.spaces.Folder(r.Context(), sp.ID), ReadOnly: sp.ReadOnly,
		})
	}

	// The watcher's state is operational information an admin cannot get any
	// other way: when it is off, a change made outside the app can take a whole
	// rescan interval to appear, and that is worth saying plainly rather than
	// leaving someone to wonder why a file "has not shown up yet".
	watcher := index.Status{Reason: "the filesystem watcher is not configured"}
	if s.watcher != nil {
		watcher = s.watcher.Status()
	}

	var freeBytes, diskBytes int64
	lowDisks := []selfcheck.DiskState{}
	if s.selfcheck != nil {
		freeBytes, diskBytes, _ = s.selfcheck.Capacity()
		disks, err := s.selfcheck.Disks(r.Context())
		if err != nil {
			s.log.Warn("could not check every disk for free space", "error", err)
		}
		for _, d := range disks {
			if d.Text != "" {
				lowDisks = append(lowDisks, d)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"appName":        config.AppName,
		"userCount":      len(users),
		"spaceCount":     len(spaces),
		"totalBytes":     total,
		"localLiveBytes": localLive,
		"diskFreeBytes":  freeBytes,
		"diskTotalBytes": diskBytes,
		"lowDisks":       lowDisks,
		"spaces":         stats,
		"watcher":        watcher,
		"watchMode":      s.cfg.Watch,
		"rescanInterval": s.cfg.RescanInterval.String(),
	})
}

// handleAdminDiskUsage is apart from the stats call because it walks the disk:
// nothing else on the admin page may wait for it.
func (s *Server) handleAdminDiskUsage(w http.ResponseWriter, r *http.Request) {
	if s.selfcheck == nil {
		writeErr(w, http.StatusNotFound, "disk usage is not available")
		return
	}
	usage, err := s.selfcheck.MeasuredUsage(r.Context(), r.URL.Query().Get("refresh") == "1")
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, usage)
}

func (s *Server) handleAdminScanAll(w http.ResponseWriter, r *http.Request) {
	// Discovery first, as in the periodic rescan: a folder added on the host
	// should not wait for the next periodic rescan for its first appearance.
	if _, err := s.spaces.Discover(r.Context()); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	results, err := s.idx.ScanAll(r.Context())
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// handleAdminScanStatus is polled by the admin panel while it is open, so it
// stays cheap: in-memory state only, no disk measurement like the stats call.
func (s *Server) handleAdminScanStatus(w http.ResponseWriter, r *http.Request) {
	running, lastFull := s.idx.Progress()
	if running == nil {
		running = []index.ScanProgress{}
	}
	var last *time.Time
	if !lastFull.IsZero() {
		last = &lastFull
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"running":        running,
		"lastFullScanAt": last,
	})
}

func (s *Server) handleAdminContentIndex(w http.ResponseWriter, r *http.Request) {
	if s.content == nil {
		http.NotFound(w, r)
		return
	}
	st, err := s.content.Stats(r.Context())
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleAdminClearContentIndex(w http.ResponseWriter, r *http.Request) {
	if s.content == nil {
		http.NotFound(w, r)
		return
	}
	removed, err := s.content.Clear(r.Context())
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: userFrom(r.Context()).ID, Action: audit.ActionContentCleared,
		Detail: fmt.Sprintf("%d files", removed), IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusOK, map[string]int64{"removed": removed})
}

func (s *Server) inviteURL(r *http.Request, token string) string {
	return s.siteURL(r, "/invite/"+token)
}

// siteURL builds an absolute link to this server for use in an email.
func (s *Server) siteURL(r *http.Request, path string) string {
	base := s.cfg.BaseURL
	if base == "" {
		scheme := "http"
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			scheme = "https"
		}
		base = scheme + "://" + r.Host
	}
	return base + path
}

// handleAdminCreateUser adds an account directly, for an admin setting up
// household members who will never see an invite email.
//
// The password is chosen by the admin and must be changed by the user; there is
// no way to avoid the admin knowing it briefly, which is why an invite link
// remains the better path where it is practical.
func (s *Server) handleAdminCreateUser(w http.ResponseWriter, r *http.Request) {
	admin := userFrom(r.Context())
	var req struct {
		Email       string `json:"email"`
		Password    string `json:"password"`
		DisplayName string `json:"displayName"`
		IsAdmin     bool   `json:"isAdmin"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}

	user, err := s.auth.CreateUser(r.Context(), req.Email, req.Password, req.DisplayName, req.IsAdmin)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	// Every account needs somewhere to put files, exactly as with an invite.
	if err := s.createPersonalSpace(r.Context(), user); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	// The admin chose this password and knows it, so the person must replace it.
	if err := s.auth.MarkMustChangePassword(r.Context(), user.ID); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	user.MustChangePassword = true

	s.audit.Record(r.Context(), audit.Entry{
		UserID: admin.ID, Action: audit.ActionUserCreated,
		Detail: user.Email, IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusCreated, toUserDTO(user))
}

func (s *Server) handleAdminAuditLog(w http.ResponseWriter, r *http.Request) {
	q := audit.Query{
		UserID: r.URL.Query().Get("user"),
		Action: audit.Action(r.URL.Query().Get("action")),
	}
	q.Limit, _ = strconv.Atoi(r.URL.Query().Get("limit"))

	entries, err := s.audit.List(r.Context(), q)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Server) handleAdminAuditArchives(w http.ResponseWriter, r *http.Request) {
	files, err := s.audit.Archives()
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"archives":  files,
		"retention": s.cfg.AuditRetention.String(),
		"enabled":   s.cfg.AuditArchive,
	})
}

func (s *Server) handleAdminAuditArchiveDownload(w http.ResponseWriter, r *http.Request) {
	f, err := s.audit.OpenArchive(r.PathValue("name"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "no such archive")
		return
	}
	defer f.Close()

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", contentDisposition(r.PathValue("name"), false))
	io.Copy(w, f)
}

// settingDTO describes one runtime setting to the admin panel, including
// whether it can be changed here at all.
//
// The panel needs the distinction: a field it renders as editable when the
// value is actually pinned in a compose file would accept an edit, appear to
// save it, and then revert at the next restart.
type settingDTO struct {
	Key      string `json:"key"`
	Value    string `json:"value"`
	Editable bool   `json:"editable"`
	// PinnedBy names the flag or environment variable holding this setting
	// fixed, and is empty when the setting is editable.
	PinnedBy string `json:"pinnedBy,omitempty"`
	Min      string `json:"min,omitempty"`
	Max      string `json:"max,omitempty"`
}

func (s *Server) handleAdminGetSettings(w http.ResponseWriter, r *http.Request) {
	editable := s.cfg.Editable(settings.KeyRescanInterval)
	effective := s.cfg.RescanInterval
	if s.settings != nil {
		effective = s.settings.RescanInterval(r.Context(), s.cfg.RescanInterval, editable)
	}

	checkEditable := s.cfg.Editable(settings.KeyUpdateCheck)
	check := s.cfg.UpdateCheck
	if s.settings != nil {
		check = s.settings.UpdateCheck(r.Context(), s.cfg.UpdateCheck, checkEditable)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"settings": []settingDTO{{
			Key:      settings.KeyRescanInterval,
			Value:    effective.String(),
			Editable: editable,
			PinnedBy: s.cfg.PinnedBy(settings.KeyRescanInterval),
			Min:      settings.MinRescanInterval.String(),
			Max:      settings.MaxRescanInterval.String(),
		}, {
			Key:      settings.KeyUpdateCheck,
			Value:    strconv.FormatBool(check),
			Editable: checkEditable,
			PinnedBy: s.cfg.PinnedBy(settings.KeyUpdateCheck),
		}},
	})
}

func (s *Server) handleAdminUpdateSetting(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	key := r.PathValue("key")

	var req struct {
		Value string `json:"value"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if !s.cfg.Editable(key) {
		if pinned := s.cfg.PinnedBy(key); pinned != "" {
			// Refuse rather than accept-and-ignore: an edit that appears to
			// succeed and then reverts on restart is worse than a clear no.
			writeErr(w, http.StatusConflict,
				"this setting is fixed by "+pinned+" and must be changed there")
			return
		}
		writeErr(w, http.StatusBadRequest, "that setting cannot be changed here")
		return
	}

	switch key {
	case settings.KeyRescanInterval:
		if _, err := settings.ValidateRescanInterval(req.Value); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	case settings.KeyUpdateCheck:
		if req.Value != "true" && req.Value != "false" {
			writeErr(w, http.StatusBadRequest, "the value must be true or false")
			return
		}
	default:
		writeErr(w, http.StatusBadRequest, "unknown setting")
		return
	}

	if err := s.settings.Set(r.Context(), key, req.Value, u.ID); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	s.audit.Record(r.Context(), audit.Entry{
		UserID: u.ID, Action: audit.ActionSettingChanged,
		Detail: key + " = " + req.Value, IP: s.clientIP(r),
	})
	if key == settings.KeyUpdateCheck && s.updates != nil {
		s.updates.Wake()
	}
	writeJSON(w, http.StatusOK, map[string]any{"key": key, "value": req.Value})
}

func (s *Server) handleAdminUpdates(w http.ResponseWriter, r *http.Request) {
	if s.updates == nil {
		writeErr(w, http.StatusNotFound, "the update check is not available")
		return
	}
	writeJSON(w, http.StatusOK, s.updates.Status(r.Context()))
}

// handleAdminResetTwoFactor clears another user's second factor.
//
// Without this, losing both the authenticator and the recovery codes locks an
// account permanently: everything else about 2FA is deliberately unrecoverable,
// so recovery has to come from outside the user's own credentials.
//
// It does not weaken the model meaningfully -- an admin can already reset that
// user's password -- but it is exactly the action an attacker with a hijacked
// admin session would take, so it is audited against both accounts.
func (s *Server) handleAdminResetTwoFactor(w http.ResponseWriter, r *http.Request) {
	admin := userFrom(r.Context())
	targetID := r.PathValue("userId")

	target, err := s.auth.GetUser(r.Context(), targetID)
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	if err := s.twofa.Disable(r.Context(), targetID); err != nil {
		s.writeServiceErr(w, r, err)
		return
	}

	s.audit.Record(r.Context(), audit.Entry{
		UserID: admin.ID, Action: audit.ActionTwoFactorOff,
		Detail: "reset by admin for " + target.Email, IP: s.clientIP(r),
	})
	// A second entry against the affected account, so "what happened to my
	// login" is answerable by filtering on that user alone.
	s.audit.Record(r.Context(), audit.Entry{
		UserID: targetID, Action: audit.ActionTwoFactorOff,
		Detail: "reset by admin " + admin.Email, IP: s.clientIP(r),
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleAdminSelfCheck verifies the server can reach and write its own files.
//
// Deliberately admin-only and on demand rather than periodic: it walks every
// space, which is real work on a large library, and the answer only changes
// when someone changes ownership on the host.
func (s *Server) handleAdminSelfCheck(w http.ResponseWriter, r *http.Request) {
	if s.selfcheck == nil {
		writeErr(w, http.StatusNotFound, "the storage check is not available")
		return
	}
	writeJSON(w, http.StatusOK, s.selfcheck.Run(r.Context()))
}

// handleAdminDiscovery reports FILEYARD_ATTACH: what each entry found, the
// folders waiting for an owner, and the spaces whose folder is missing.
func (s *Server) handleAdminDiscovery(w http.ResponseWriter, r *http.Request) {
	st, err := s.spaces.Discovery(r.Context())
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// handleAdminAssignDiscovered gives pending folders an owner. Discovery itself
// never grants anyone access: an admin is not implicitly entitled to read a
// folder because the server can see it.
func (s *Server) handleAdminAssignDiscovered(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paths   []string `json:"paths"`
		OwnerID string   `json:"ownerId"`
	}
	if err := decodeJSON(r, &req); err != nil || len(req.Paths) == 0 || req.OwnerID == "" {
		writeErr(w, http.StatusBadRequest, "paths and ownerId are required")
		return
	}
	owner, err := s.auth.GetUser(r.Context(), req.OwnerID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "no such user")
		return
	}
	created, err := s.spaces.Assign(r.Context(), req.Paths, owner.ID)
	admin := userFrom(r.Context())
	for _, sp := range created {
		s.audit.Record(r.Context(), audit.Entry{
			UserID: admin.ID, Action: audit.ActionSpaceAssigned, IP: s.clientIP(r),
			Detail: sp.Name + " -> " + owner.Email,
		})
	}
	if err != nil {
		s.writeServiceErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"spaces": created})
}
