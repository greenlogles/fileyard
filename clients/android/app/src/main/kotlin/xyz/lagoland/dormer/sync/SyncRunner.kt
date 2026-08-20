package xyz.lagoland.dormer.sync

import android.content.Context
import android.net.Uri
import xyz.lagoland.dormer.Notifications
import xyz.lagoland.dormer.net.ApiException
import xyz.lagoland.dormer.net.DormerClient
import xyz.lagoland.dormer.net.Entry
import java.security.MessageDigest

data class SyncOutcome(val transferred: Int, val conflicts: Int)

/**
 * One conservative reconciliation. Both snapshots are taken before any write;
 * a path changed on both sides is frozen and presented to the user.
 */
class SyncRunner(
    private val context: Context,
    private val client: DormerClient,
    private val store: SyncStore,
) {
    fun run(mount: SyncMount): SyncOutcome {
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
                        if (r != null && r.etag == old.remoteETag) client.delete(mount.spaceId, remotePath(mount, path))
                        store.untrack(mount.id, path)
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
        store.setLastRun(mount.id, "Last sync: ${java.text.DateFormat.getDateTimeInstance().format(java.util.Date())}")
        return SyncOutcome(transferred, conflicts)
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
