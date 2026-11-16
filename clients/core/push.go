package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/greenlogles/fileyard/clients/vfs"
)

// The upload direction.
//
// Pull runs first in every cycle and push second. That ordering is the cheap
// half of conflict avoidance: by the time a local edit is offered to the
// server, everything the server knew a moment ago has already been applied
// locally, so the common "both sides touched it" case is a real conflict rather
// than an artefact of looking at stale state.
//
// The expensive half is the server's, and this file leans on it entirely. Every
// overwrite carries If-Match, so a write that would clobber someone is refused
// and answered with what the server holds. Nothing here decides a winner:
//
//   - Identical content on both sides is settled with no transfer at all. The
//     412 carries the server's content hash, so the comparison costs one local
//     read and no round trip.
//   - Genuinely divergent content is forked -- the user's copy is written
//     beside the server's under a name the server chooses -- and the server's
//     copy is then downloaded over the local file. Both versions survive under
//     names a human can tell apart, which is the whole point.
//
// What is deliberately absent: merging, last-writer-wins, and any silent
// resolution. The failure mode of the automatic approaches is that the user is
// never told, and finds out months later that a file is missing.

func (e *Engine) pushOnce(ctx context.Context) error {
	tree, ok := e.volume.(vfs.LocalTree)
	if !ok {
		// A placeholder backend reports local edits on its channel instead.
		return nil
	}

	changes, err := tree.ScanLocal(ctx)
	if err != nil {
		return fmt.Errorf("scan %s: %w", e.mount.LocalPath, err)
	}
	if len(changes) == 0 {
		return nil
	}
	e.log.Info("carrying local changes to the server",
		"mount", e.mount.ID, "changes", len(changes))

	p := &push{engine: e, tree: tree, listings: map[string]map[string]Entry{}}

	// One file that cannot be uploaded must not hold up the rest of them. The
	// failures are collected and returned together, so the UI shows that
	// something is wrong while the other files still move -- and because
	// nothing is marked synced on failure, each one is retried next cycle.
	var failed []error
	for i, ch := range changes {
		if err := ctx.Err(); err != nil {
			return err
		}
		e.reportProgress(Progress{Phase: "syncing", ItemsDone: i,
			Total: len(changes), Current: ch.Path})
		err := p.apply(ctx, ch)
		switch {
		case err == nil:
		case IsUnauthorized(err):
			// Not a per-file problem. Stop immediately rather than walking the
			// whole tree producing the same rejection.
			return err
		default:
			failed = append(failed, fmt.Errorf("%s %q: %w", changeName(ch.Kind), ch.Path, err))
		}
		e.reportProgress(Progress{Phase: "syncing", ItemsDone: i + 1,
			Total: len(changes), Current: ch.Path})
	}
	return errors.Join(failed...)
}

// push is one upload cycle. It caches directory listings, because resolving
// whether the server already holds a newly-seen local file is a per-directory
// question and a first run asks it for every file in the tree.
//
// tree is only the "act on it" half (vfs.LocalEditApplier): push.apply itself
// never scans, so it works identically whether the changes it is given came
// from ScanLocal (a LocalTree) or from Volume.LocalChanges (a placeholder
// backend) -- see drainLocalChanges in engine.go for the second case.
type push struct {
	engine   *Engine
	tree     vfs.LocalEditApplier
	listings map[string]map[string]Entry
}

func (p *push) apply(ctx context.Context, ch vfs.LocalChange) error {
	remote := p.engine.mount.Remote(ch.Path)
	switch ch.Kind {
	case vfs.LocalCreate:
		if ch.IsDir {
			return p.createDir(ctx, ch, remote)
		}
		return p.create(ctx, ch, remote)
	case vfs.LocalModify:
		return p.modify(ctx, ch, remote)
	case vfs.LocalDelete:
		return p.remove(ctx, ch, remote)
	case vfs.LocalRename:
		return p.rename(ctx, ch, remote)
	default:
		return fmt.Errorf("unknown local change kind %d", ch.Kind)
	}
}

func (p *push) createDir(ctx context.Context, ch vfs.LocalChange, remote string) error {
	entry, err := p.engine.client.Mkdir(ctx, p.engine.mount.SpaceID, remote)
	if err != nil {
		if !IsAlreadyExists(err) {
			return err
		}
		// The folder is already there, which is the ordinary case when two
		// machines create the same tree. Nothing to do but record it.
		return p.tree.MarkSynced(ctx, vfs.Item{Path: ch.Path, IsDir: true})
	}
	return p.tree.MarkSynced(ctx, p.item(ch.Path, entry))
}

// create uploads a file the client has not seen before.
//
// The server may already hold that path -- another machine created it, or this
// folder is being re-attached to a space it was synced with before. So the
// remote entry is resolved first, and an unconditional write only happens when
// there is genuinely nothing to overwrite.
func (p *push) create(ctx context.Context, ch vfs.LocalChange, remote string) error {
	existing, err := p.remoteEntry(ctx, remote)
	if err != nil {
		return err
	}
	if existing == nil {
		entry, err := p.upload(ctx, ch.Path, remote, WriteOptions{})
		if err != nil {
			return err
		}
		return p.tree.MarkSynced(ctx, p.item(ch.Path, entry))
	}

	// Both sides have this path. Before treating that as a conflict, check
	// whether it is one: re-attaching a folder to the space it came from
	// produces a tree of files that are identical on both sides, and forking
	// every one of them would be a disaster dressed up as caution.
	local, err := p.hashLocal(ctx, ch.Path)
	if err != nil {
		return err
	}
	remoteHash, err := p.engine.client.Hash(ctx, p.engine.mount.SpaceID, remote)
	if err != nil {
		return fmt.Errorf("read the server's hash: %w", err)
	}
	if local == remoteHash {
		p.engine.log.Debug("adopting an identical file", "path", ch.Path)
		return p.tree.MarkSynced(ctx, p.item(ch.Path, existing))
	}
	return p.fork(ctx, ch.Path, remote, existing)
}

// modify uploads an edit to a file the client already tracks.
func (p *push) modify(ctx context.Context, ch vfs.LocalChange, remote string) error {
	if ch.ETag == "" {
		// Nothing to make the write conditional on. Resolve it the same way a
		// newly-seen file is resolved rather than overwriting blind.
		return p.create(ctx, vfs.LocalChange{Kind: vfs.LocalCreate, Path: ch.Path}, remote)
	}

	entry, err := p.upload(ctx, ch.Path, remote, WriteOptions{IfMatch: ch.ETag})
	if err == nil {
		return p.tree.MarkSynced(ctx, p.item(ch.Path, entry))
	}
	conflict, isConflict := AsConflict(err)
	if !isConflict {
		return err
	}

	// The server's copy is gone: someone deleted it while this machine was
	// editing. The user's file is restored rather than dropped -- their edit is
	// the thing that would be lost forever, while the delete is recoverable
	// from the server's trash by whoever made it.
	if conflict.Deleted || conflict.Current == nil {
		p.engine.log.Warn("restoring a file the server no longer has",
			"path", ch.Path, "mount", p.engine.mount.ID)
		restored, err := p.upload(ctx, ch.Path, remote, WriteOptions{})
		if err != nil {
			return err
		}
		return p.tree.MarkSynced(ctx, p.item(ch.Path, restored))
	}

	// Both sides changed, but to the same bytes -- two machines that ran the
	// same edit, or a file rewritten with identical content. There is nothing
	// to resolve; adopt the server's validator and stop.
	if conflict.CurrentHash != "" {
		local, err := p.hashLocal(ctx, ch.Path)
		if err != nil {
			return err
		}
		if local == conflict.CurrentHash {
			return p.tree.MarkSynced(ctx, p.item(ch.Path, conflict.Current))
		}
	}
	return p.fork(ctx, ch.Path, remote, conflict.Current)
}

// fork keeps both versions: the local copy goes to the server under a
// conflicted-copy name it chooses, and the server's copy is then written over
// the local file.
//
// Downloading the server's copy afterwards is what makes the outcome the same
// on every machine. The forked file arrives here through the journal on the
// next pull, so both versions end up side by side everywhere, under names that
// say which is which.
func (p *push) fork(ctx context.Context, local, remote string, server *Entry) error {
	forked, err := p.upload(ctx, local, remote, WriteOptions{Fork: true})
	if err != nil {
		return fmt.Errorf("keep a copy of the local version: %w", err)
	}
	p.engine.log.Warn("both copies of a file changed; kept both",
		"path", local, "conflicted copy", forked.Path)
	p.engine.reportIssue(Issue{Kind: "conflict", Path: forked.Path, Message: fmt.Sprintf(
		"%s changed both here and on the server. This computer's version was kept as %s; compare them and delete the one you do not need.",
		local, forked.Path)})

	if server == nil {
		return nil
	}
	// Overwrite rather than UpdatePlaceholder: the local file still holds the
	// user's version, so an ordinary download would refuse it. It is safe now,
	// and only now, because that version is on the server as the forked copy.
	if err := p.tree.Overwrite(ctx, p.item(local, server)); err != nil {
		return fmt.Errorf("download the server's version of %q: %w", local, err)
	}
	return nil
}

func (p *push) remove(ctx context.Context, ch vfs.LocalChange, remote string) error {
	err := p.engine.client.Delete(ctx, p.engine.mount.SpaceID, remote, ch.ETag)
	if err != nil && !IsNotFound(err) {
		return err
	}
	// The server moves it to the trash rather than destroying it, which is what
	// makes this safe to act on at all: the scan cannot tell a deliberate
	// delete from a folder that went missing, and one of those is recoverable
	// only because of that.
	return p.tree.Forget(ctx, ch.Path)
}

// rename is for backends the OS tells about moves. The scanning backend never
// produces one -- see the diskfs package comment for why it refuses to guess.
func (p *push) rename(ctx context.Context, ch vfs.LocalChange, remote string) error {
	if ch.OldPath == "" {
		return errors.New("a rename with no previous path")
	}
	entry, err := p.engine.client.Move(ctx, p.engine.mount.SpaceID,
		p.engine.mount.Remote(ch.OldPath), remote)
	if err != nil {
		return err
	}
	if err := p.tree.Forget(ctx, ch.OldPath); err != nil {
		return err
	}
	return p.tree.MarkSynced(ctx, p.item(ch.Path, entry))
}

func (p *push) upload(ctx context.Context, local, remote string, opts WriteOptions) (*Entry, error) {
	p.engine.log.Debug("uploading file", "mount", p.engine.mount.ID,
		"localPath", local, "remotePath", remote, "conflictFork", opts.Fork)
	rc, err := p.tree.OpenLocal(ctx, local)
	if err != nil {
		return nil, fmt.Errorf("read the local file: %w", err)
	}
	defer rc.Close()
	entry, err := p.engine.client.Write(ctx, p.engine.mount.SpaceID, remote, rc, opts)
	if err != nil {
		p.engine.log.Debug("upload failed", "mount", p.engine.mount.ID,
			"localPath", local, "remotePath", remote, "error", err)
		return nil, err
	}
	p.engine.log.Debug("uploaded file", "mount", p.engine.mount.ID,
		"localPath", local, "remotePath", entry.Path, "size", entry.Size)
	return entry, nil
}

func (p *push) hashLocal(ctx context.Context, local string) (string, error) {
	return hashLocal(ctx, p.tree, local)
}

func hashLocal(ctx context.Context, tree vfs.LocalEditApplier, local string) (string, error) {
	rc, err := tree.OpenLocal(ctx, local)
	if err != nil {
		return "", fmt.Errorf("read the local file: %w", err)
	}
	defer rc.Close()
	h := sha256.New()
	if _, err := io.Copy(h, rc); err != nil {
		return "", fmt.Errorf("hash the local file: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// resolveLocalEdit settles a file that changed on the server and on this
// machine, discovered while pulling rather than while pushing.
//
// The pull direction finds these first, because it runs first, and it is the
// direction where getting it wrong is invisible: the download overwrites the
// user's edit and nothing anywhere records that there was one. So the local
// version goes up as a conflicted copy before the server's version comes down,
// and both survive under names a human can tell apart.
//
// The identical-content check in the middle is what keeps that from producing
// junk: two machines that saved the same bytes have nothing to resolve, and
// forking them would leave the user with duplicates of files they never
// touched twice.
func (e *Engine) resolveLocalEdit(ctx context.Context, item vfs.Item) error {
	tree, ok := e.volume.(vfs.LocalEditApplier)
	if !ok {
		// A backend with neither a scan nor a LocalChanges subscription has no
		// way to act on this at all.
		return fmt.Errorf("%w: %s", vfs.ErrLocallyModified, item.Path)
	}
	remote := e.mount.Remote(item.Path)

	local, err := hashLocal(ctx, tree, item.Path)
	if err != nil {
		return err
	}
	serverHash, err := e.client.Hash(ctx, e.mount.SpaceID, remote)
	if err != nil && !IsNotFound(err) {
		return fmt.Errorf("read the server's hash for %q: %w", item.Path, err)
	}
	if local == serverHash && serverHash != "" {
		// The same bytes on both sides. Nothing to download and nothing to
		// resolve; just record that they agree.
		return tree.MarkSynced(ctx, item)
	}

	rc, err := tree.OpenLocal(ctx, item.Path)
	if err != nil {
		return fmt.Errorf("read the local file: %w", err)
	}
	forked, err := e.client.Write(ctx, e.mount.SpaceID, remote, rc, WriteOptions{Fork: true})
	rc.Close()
	if err != nil {
		return fmt.Errorf("keep a copy of the local version of %q: %w", item.Path, err)
	}
	e.log.Warn("this computer and the server both changed a file; kept both",
		"path", item.Path, "conflicted copy", forked.Path)
	e.reportIssue(Issue{Kind: "conflict", Path: forked.Path, Message: fmt.Sprintf(
		"%s changed both here and on the server. This computer's version was kept as %s; compare them and delete the one you do not need.",
		item.Path, forked.Path)})

	return tree.Overwrite(ctx, item)
}

// remoteEntry reports what the server holds at a path, or nil for nothing.
//
// Answered from a listing of the parent directory rather than per file: a first
// upload of a folder of a thousand files would otherwise be a thousand extra
// requests, and the listing is one call that answers all of them.
func (p *push) remoteEntry(ctx context.Context, remote string) (*Entry, error) {
	dir, name := path.Split(remote)
	dir = strings.TrimSuffix(dir, "/")

	entries, ok := p.listings[dir]
	if !ok {
		entries = map[string]Entry{}
		cursor := ""
		for {
			page, err := p.engine.client.List(ctx, p.engine.mount.SpaceID, dir, cursor, 0)
			if err != nil {
				if IsNotFound(err) {
					// The parent does not exist on the server, so neither does
					// anything in it.
					break
				}
				return nil, fmt.Errorf("list %q: %w", dir, err)
			}
			for _, entry := range page.Entries {
				entries[path.Base(entry.Path)] = entry
			}
			if page.NextCursor == "" {
				break
			}
			cursor = page.NextCursor
		}
		p.listings[dir] = entries
	}

	entry, found := entries[name]
	if !found {
		return nil, nil
	}
	return &entry, nil
}

// item converts a server entry into what the volume tracks, translating the
// server's path back into a mount-relative one.
func (p *push) item(local string, e *Entry) vfs.Item {
	if e == nil {
		return vfs.Item{Path: local}
	}
	return vfs.Item{
		Path:    local,
		Size:    e.Size,
		ModTime: e.ModTime,
		IsDir:   e.IsDir,
		ETag:    e.ETag,
	}
}

func changeName(k vfs.LocalChangeKind) string {
	switch k {
	case vfs.LocalCreate:
		return "upload"
	case vfs.LocalModify:
		return "update"
	case vfs.LocalDelete:
		return "delete"
	case vfs.LocalRename:
		return "move"
	}
	return "apply"
}
