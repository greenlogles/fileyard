package xyz.lagoland.dormer.sync

import android.content.Context
import android.net.Uri
import xyz.lagoland.dormer.Notifications
import xyz.lagoland.dormer.net.ApiException
import xyz.lagoland.dormer.net.DormerClient
import xyz.lagoland.dormer.net.Entry
import java.security.MessageDigest
import java.util.concurrent.CancellationException

/**
 * One conservative reconciliation. Both snapshots are taken before any write;
 * a path changed on both sides is frozen and presented to the user.
 */
class SyncRunner(
    private val context: Context,
    private val client: DormerClient,
    private val store: SyncStore,
    private val stopped: () -> Boolean = { false },
    private val onPath: (String) -> Unit = {},
) {
    fun run(mount: SyncMount): SyncOutcome {
        ensureRunning()
        var current = store.mount(mount.id) ?: mount
        if (current.cursor == null) {
            // Read the cursor before walking. A server write during the walk is
            // then replayed from the journal rather than disappearing between
            // "snapshot complete" and "from now".
            val beforeWalk = client.changes(current.spaceId).cursor
            val initial = fullReconcile(current)
            store.setCursor(current.id, beforeWalk)
            current = store.mount(current.id) ?: current.copy(cursor = beforeWalk)
            val pulled = pullJournal(current)
            val pushed = pushLocal(store.mount(current.id) ?: current)
            finish(current)
            return initial + pulled + pushed
        }

        val pulled = pullJournal(current)
        if (pulled == null) {
            // The retained journal no longer covers our cursor. Reset only
            // after taking a new pre-walk cursor, for the same race above.
            val beforeWalk = client.changes(current.spaceId).cursor
            val reconciled = fullReconcile(current)
            store.setCursor(current.id, beforeWalk)
            current = store.mount(current.id) ?: current.copy(cursor = beforeWalk)
            val caughtUp = pullJournal(current) ?: SyncOutcome(0, 0)
            val pushed = pushLocal(store.mount(current.id) ?: current)
            finish(current)
            return reconciled + caughtUp + pushed
        }
        val pushed = pushLocal(store.mount(current.id) ?: current)
        finish(current)
        return pulled + pushed
    }

    private operator fun SyncOutcome.plus(other: SyncOutcome?) = SyncOutcome(
        transferred + (other?.transferred ?: 0), conflicts + (other?.conflicts ?: 0)
    )

    private fun finish(mount: SyncMount) {
        store.succeed(mount.id, "Last sync: ${java.text.DateFormat.getDateTimeInstance().format(java.util.Date())}")
    }

    private fun fullReconcile(mount: SyncMount): SyncOutcome {
        val tree = DocumentTree(context.contentResolver, Uri.parse(mount.treeUri))
        ensureRemoteRoot(mount)
        val local = tree.scan()
        val remote = remoteTree(mount)
        val tracked = store.tracked(mount.id)
        val blocked = store.conflicts(mount.id).map { it.path }.toMutableSet()
        var transferred = 0
        var conflicts = 0

        val paths = (local.keys + remote.keys + tracked.keys).distinct()
            .sortedWith(compareBy<String>({ it.count { ch -> ch == '/' } }, { it }))
        for (path in paths) {
            ensureRunning()
            onPath(path)
            if (path in blocked || blocked.any { path.startsWith("$it/") }) continue
            val l = local[path]
            val r = remote[path]
            val old = tracked[path]
            val localChanged = old != null && l?.tag != old.localTag
            val remoteChanged = old != null && r?.etag != old.remoteETag

            if (old == null) {
                when {
                    l == null && r != null -> { pull(tree, mount, path, r); transferred++ }
                    l != null && r == null -> { push(tree, mount, l, ""); transferred++ }
                    l != null && r != null && l.isDir && r.isDir -> track(mount, tree, path, r)
                    l != null && r != null && !l.isDir && !r.isDir -> {
                        if (localHash(tree, l) == client.hash(mount.spaceId, remotePath(mount, path))) {
                            track(mount, tree, path, r)
                        } else {
                            conflict(mount, path, ConflictKind.BOTH_EXIST, l.tag, r.etag); blocked += path; conflicts++
                        }
                    }
                    else -> { conflict(mount, path, ConflictKind.BOTH_EXIST, l?.tag.orEmpty(), r?.etag.orEmpty()); blocked += path; conflicts++ }
                }
                continue
            }

            when {
                !localChanged && !remoteChanged -> Unit
                localChanged && remoteChanged -> {
                    val kind = when { l == null -> ConflictKind.LOCAL_DELETED; r == null -> ConflictKind.REMOTE_DELETED; else -> ConflictKind.BOTH_CHANGED }
                    conflict(mount, path, kind, l?.tag.orEmpty(), r?.etag.orEmpty()); blocked += path; conflicts++
                }
                localChanged -> {
                    if (l == null) {
                        // Re-read happened at the start of this pass. Deletion is
                        // intentionally sent only when the remote validator is still
                        // the baseline observed in that same snapshot.
                        if (r != null && r.etag == old.remoteETag) {
                            try {
                                client.delete(mount.spaceId, remotePath(mount, path), old.remoteETag)
                                store.untrack(mount.id, path)
                            } catch (e: ApiException) {
                                if (!e.isPreconditionFailed) throw e
                                conflict(mount, path, ConflictKind.LOCAL_DELETED, "", e.response?.optJSONObject("current")?.optString("etag").orEmpty())
                                blocked += path; conflicts++
                            }
                        }
                    } else {
                        try {
                            push(tree, mount, l, old.remoteETag); transferred++
                        } catch (e: ApiException) {
                            if (!e.isPreconditionFailed) throw e
                            val current = e.response?.optJSONObject("current")
                            conflict(mount, path, ConflictKind.BOTH_CHANGED, l.tag, current?.optString("etag").orEmpty())
                            blocked += path; conflicts++
                        }
                    }
                }
                remoteChanged -> {
                    if (r == null) { l?.let(tree::delete); store.untrack(mount.id, path) }
                    else { pull(tree, mount, path, r); transferred++ }
                }
            }
        }
        return SyncOutcome(transferred, conflicts)
    }

    /** Returns null when the server says the retained journal cannot cover us. */
    private fun pullJournal(mount: SyncMount): SyncOutcome? {
        val cursor = mount.cursor ?: return SyncOutcome(0, 0)
        val result = JournalPull(
            fetch = { client.changes(mount.spaceId, it) },
            apply = { applyRemoteChange(mount, it) },
            saveCursor = { store.setCursor(mount.id, it) },
        ).run(cursor)
        return if (result.resyncRequired) null else result.outcome
    }

    private fun applyRemoteChange(mount: SyncMount, change: xyz.lagoland.dormer.net.Change): SyncOutcome {
        ensureRunning()
        val tree = DocumentTree(context.contentResolver, Uri.parse(mount.treeUri))
        val tracked = store.tracked(mount.id)
        val blocked = store.conflicts(mount.id).map { it.path }.toSet()
        val newPath = relativeMountPath(mount.remoteRoot, change.path)
        val oldPath = relativeMountPath(mount.remoteRoot, change.oldPath)

        if (change.kind == "rename") {
            return applyRemoteRename(mount, tree, change, oldPath, newPath, tracked, blocked)
        }
        val path = newPath ?: return SyncOutcome(0, 0)
        onPath(path)
        if (path in blocked || blocked.any { path.startsWith("$it/") }) return SyncOutcome(0, 0)
        val local = tree.scan()[path]
        val old = tracked[path]

        if (change.kind == "delete") {
            if (old == null) return SyncOutcome(0, 0)
            if (local == null) {
                store.untrackTree(mount.id, path)
                return SyncOutcome(0, 0)
            }
            if (local.tag != old.localTag) {
                conflict(mount, path, ConflictKind.REMOTE_DELETED, local.tag, "")
                return SyncOutcome(0, 1)
            }
            tree.delete(local)
            store.untrackTree(mount.id, path)
            return SyncOutcome(1, 0)
        }

        if (old != null && local != null && local.tag == old.localTag && change.etag == old.remoteETag) {
            // Usually our own write returning through the journal. Record the
            // stable identity without downloading bytes we already have.
            store.track(mount.id, old.copy(fileId = change.fileId))
            return SyncOutcome(0, 0)
        }

        if (old != null && local?.tag != old.localTag) {
            conflict(mount, path, if (local == null) ConflictKind.LOCAL_DELETED else ConflictKind.BOTH_CHANGED, local?.tag.orEmpty(), change.etag)
            return SyncOutcome(0, 1)
        }
        pullChange(tree, mount, path, change)
        return SyncOutcome(1, 0)
    }

    private fun applyRemoteRename(
        mount: SyncMount,
        tree: DocumentTree,
        change: xyz.lagoland.dormer.net.Change,
        oldPath: String?,
        newPath: String?,
        tracked: Map<String, TrackedFile>,
        blocked: Set<String>,
    ): SyncOutcome {
        // A rename crossing the mounted prefix is a create or delete from this
        // mount's point of view.
        if (oldPath == null && newPath == null) return SyncOutcome(0, 0)
        if (oldPath == null) return applyRemoteChange(mount, change.copy(kind = "create", oldPath = ""))
        if (newPath == null) return applyRemoteChange(mount, change.copy(kind = "delete", path = change.oldPath, oldPath = ""))
        if (oldPath in blocked || blocked.any { oldPath.startsWith("$it/") }) return SyncOutcome(0, 0)

        val snapshot = tree.scan()
        val local = snapshot[oldPath]
        val old = tracked[oldPath]
        val alreadyMoved = snapshot[newPath]
        val alreadyTracked = tracked[newPath]
        if (local == null && alreadyMoved != null && alreadyTracked != null && alreadyMoved.tag == alreadyTracked.localTag) {
            // A parent-directory rename already moved this descendant. The
            // server journals every descendant separately; consume its stable
            // identity without downloading it again.
            store.track(mount.id, alreadyTracked.copy(remoteETag = change.etag, fileId = change.fileId))
            return SyncOutcome(0, 0)
        }
        if (old == null || local == null) {
            pullChange(tree, mount, newPath, change)
            store.untrackTree(mount.id, oldPath)
            return SyncOutcome(1, 0)
        }
        if (local.tag != old.localTag) {
            // Keep the edited old-name copy in place and bring down the renamed
            // server copy. This is an explicit delete-vs-edit conflict, not a
            // guessed move that could discard the local edit.
            conflict(mount, oldPath, ConflictKind.REMOTE_DELETED, local.tag, "")
            pullChange(tree, mount, newPath, change)
            return SyncOutcome(1, 1)
        }
        return try {
            val renamed = tree.rename(local, newPath)
            val movedSnapshot = tree.scan()
            val affected = tracked.values.filter { it.path == oldPath || it.path.startsWith("$oldPath/") }
            store.untrackTree(mount.id, oldPath)
            for (item in affected) {
                val suffix = item.path.removePrefix(oldPath)
                val movedPath = newPath + suffix
                val moved = movedSnapshot[movedPath] ?: continue
                store.track(mount.id, item.copy(
                    path = movedPath, localTag = moved.tag,
                    remoteETag = if (item.path == oldPath) change.etag else item.remoteETag,
                    fileId = if (item.path == oldPath) change.fileId else item.fileId,
                ))
            }
            if (affected.none { it.path == oldPath }) {
                store.track(mount.id, TrackedFile(newPath, renamed.tag, change.etag, change.isDir, change.fileId))
            }
            SyncOutcome(1, 0)
        } catch (_: Exception) {
            // Some SAF providers cannot move a directory across parents. Freeze
            // it for review instead of deleting and reconstructing a tree.
            conflict(mount, oldPath, ConflictKind.BOTH_CHANGED, local.tag, change.etag)
            SyncOutcome(0, 1)
        }
    }

    private fun pullChange(tree: DocumentTree, mount: SyncMount, path: String, change: xyz.lagoland.dormer.net.Change) {
        val local = if (change.isDir) tree.mkdir(path) else client.open(mount.spaceId, change.path).use { body -> tree.write(path, body.byteStream()) }
        store.track(mount.id, TrackedFile(path, local.tag, change.etag, change.isDir, change.fileId))
    }

    private fun pushLocal(mount: SyncMount): SyncOutcome {
        val tree = DocumentTree(context.contentResolver, Uri.parse(mount.treeUri))
        val local = tree.scan()
        val tracked = store.tracked(mount.id)
        val blocked = store.conflicts(mount.id).map { it.path }.toSet()
        var transferred = 0
        var conflicts = 0
        val paths = (local.keys + tracked.keys).distinct()
            .sortedWith(compareBy<String>({ it.count { ch -> ch == '/' } }, { it }))
        for (path in paths) {
            ensureRunning()
            onPath(path)
            if (path in blocked || blocked.any { path.startsWith("$it/") }) continue
            val doc = local[path]
            val old = tracked[path]
            if (old == null && doc != null) {
                val remote = remoteEntry(mount, path)
                if (remote == null) {
                    push(tree, mount, doc, ""); transferred++
                } else if (doc.isDir && remote.isDir) {
                    store.track(mount.id, TrackedFile(path, doc.tag, remote.etag, true))
                } else if (!doc.isDir && !remote.isDir && localHash(tree, doc) == client.hash(mount.spaceId, remote.path)) {
                    store.track(mount.id, TrackedFile(path, doc.tag, remote.etag, false))
                } else {
                    conflict(mount, path, ConflictKind.BOTH_EXIST, doc.tag, remote.etag); conflicts++
                }
                continue
            }
            if (old == null) continue
            if (doc == null) {
                try {
                    client.delete(mount.spaceId, remotePath(mount, path), old.remoteETag)
                    store.untrackTree(mount.id, path)
                    transferred++
                } catch (e: ApiException) {
                    if (!e.isPreconditionFailed) throw e
                    conflict(mount, path, ConflictKind.LOCAL_DELETED, "", e.response?.optJSONObject("current")?.optString("etag").orEmpty())
                    conflicts++
                }
            } else if (doc.tag != old.localTag) {
                try {
                    push(tree, mount, doc, old.remoteETag); transferred++
                } catch (e: ApiException) {
                    if (!e.isPreconditionFailed) throw e
                    conflict(mount, path, ConflictKind.BOTH_CHANGED, doc.tag, e.response?.optJSONObject("current")?.optString("etag").orEmpty())
                    conflicts++
                }
            }
        }
        return SyncOutcome(transferred, conflicts)
    }

    private fun remoteEntry(mount: SyncMount, relative: String): Entry? {
        val remote = remotePath(mount, relative)
        val parent = remote.substringBeforeLast('/', "")
        return client.listAll(mount.spaceId, parent).firstOrNull { it.path == remote }
    }

    private fun ensureRunning() {
        if (stopped()) throw CancellationException("folder sync cancelled")
    }

    fun resolve(conflictId: Long, choice: Resolution, renamedPath: String = "") {
        val c = store.conflict(conflictId) ?: return
        val mount = store.mount(c.mountId) ?: return
        val tree = DocumentTree(context.contentResolver, Uri.parse(mount.treeUri))
        val local = tree.scan()[c.path]
        val remote = remoteTree(mount)[c.path]
        when (choice) {
            Resolution.KEEP_LOCAL -> {
                if (local == null) {
                    remote?.let { client.delete(mount.spaceId, it.path) }
                    store.untrack(mount.id, c.path)
                } else {
                    if (local.isDir && remote != null && !remote.isDir) client.delete(mount.spaceId, remote.path)
                    push(tree, mount, local, "")
                }
            }
            Resolution.KEEP_REMOTE -> {
                if (remote == null) {
                    local?.let(tree::delete)
                    store.untrack(mount.id, c.path)
                } else pull(tree, mount, c.path, remote)
            }
            Resolution.KEEP_BOTH -> {
                require(local != null && !local.isDir && remote != null && !remote.isDir) { "keep both requires two files" }
                val fork = client.write(mount.spaceId, remotePath(mount, c.path), local.size, fork = true, open = { tree.open(local) })
                pull(tree, mount, c.path, remote)
                val forkLocal = relativePath(mount, fork.path)
                pull(tree, mount, forkLocal, fork)
            }
            Resolution.RENAME_LOCAL -> {
                val target = validateRename(c.path, renamedPath)
                require(local != null && remote != null) { "both entries must still exist" }
                val renamed = tree.rename(local, target)
                push(tree, mount, renamed, "")
                pull(tree, mount, c.path, remote)
            }
            Resolution.RENAME_REMOTE -> {
                val target = validateRename(c.path, renamedPath)
                require(local != null && remote != null) { "both entries must still exist" }
                val moved = client.move(mount.spaceId, remotePath(mount, c.path), remotePath(mount, target))
                track(mount, tree, target, moved)
                push(tree, mount, local, "")
                pull(tree, mount, target, moved)
            }
            Resolution.SKIP -> return
        }
        store.resolveConflict(conflictId)
    }

    private fun push(tree: DocumentTree, mount: SyncMount, local: LocalDocument, ifMatch: String) {
        val remote = remotePath(mount, local.path)
        val entry = if (local.isDir) {
            client.createFolder(mount.spaceId, remote)
            val parent = remote.substringBeforeLast('/', "")
            client.listAll(mount.spaceId, parent).firstOrNull { it.path == remote }
                ?: Entry(remote, local.name, 0, "", true, "", "", "", false)
        } else client.write(mount.spaceId, remote, local.size, ifMatch = ifMatch, open = { tree.open(local) })
        val current = tree.scan()[local.path] ?: local
        store.track(mount.id, TrackedFile(local.path, current.tag, entry.etag, local.isDir))
    }

    private fun pull(tree: DocumentTree, mount: SyncMount, path: String, remote: Entry) {
        val local = if (remote.isDir) tree.mkdir(path) else client.open(mount.spaceId, remote.path).use { body -> tree.write(path, body.byteStream()) }
        store.track(mount.id, TrackedFile(path, local.tag, remote.etag, remote.isDir))
    }

    private fun track(mount: SyncMount, tree: DocumentTree, path: String, remote: Entry) {
        tree.scan()[path]?.let { store.track(mount.id, TrackedFile(path, it.tag, remote.etag, remote.isDir)) }
    }

    private fun conflict(mount: SyncMount, path: String, kind: ConflictKind, local: String, remote: String) {
        val id = store.addConflict(mount.id, path, kind, local, remote)
        Notifications.notifySyncConflict(context, id, mount.name, path)
    }

    private fun remoteTree(mount: SyncMount): Map<String, Entry> = buildMap {
        fun walk(relative: String) {
            val dir = remotePath(mount, relative)
            for (entry in client.listAll(mount.spaceId, dir)) {
                val path = relativePath(mount, entry.path)
                put(path, entry)
                if (entry.isDir) walk(path)
            }
        }
        walk("")
    }

    private fun ensureRemoteRoot(mount: SyncMount) {
        var path = ""
        for (part in mount.remoteRoot.split('/').filter(String::isNotEmpty)) {
            path = if (path.isEmpty()) part else "$path/$part"
            client.createFolder(mount.spaceId, path)
        }
    }

    private fun localHash(tree: DocumentTree, doc: LocalDocument): String = tree.open(doc).use { input ->
        val digest = MessageDigest.getInstance("SHA-256")
        val buffer = ByteArray(128 * 1024)
        while (true) { val n = input.read(buffer); if (n < 0) break; digest.update(buffer, 0, n) }
        digest.digest().joinToString("") { "%02x".format(it) }
    }

    private fun remotePath(mount: SyncMount, path: String): String = listOf(mount.remoteRoot, path).filter { it.isNotEmpty() }.joinToString("/")
    private fun relativePath(mount: SyncMount, path: String): String = if (mount.remoteRoot.isEmpty()) path else path.removePrefix(mount.remoteRoot).trimStart('/')
    private fun validateRename(old: String, requested: String): String {
        val clean = requested.trim().trim('/')
        require(clean.isNotEmpty() && clean != old && clean.split('/').none { it == "." || it == ".." || it.isEmpty() }) { "enter a different relative path" }
        return clean
    }
}

enum class Resolution { KEEP_BOTH, KEEP_LOCAL, KEEP_REMOTE, RENAME_LOCAL, RENAME_REMOTE, SKIP }
