package app.fileyard.backup

import app.fileyard.net.ApiException
import app.fileyard.net.Entry
import app.fileyard.net.FileYardClient

/** What the server's folders hold, listed once each and kept current by the caller. */
class RemoteFolders(private val client: FileYardClient, private val spaceId: String) {
    private val listed = mutableMapOf<String, MutableMap<String, Long>>()
    private val created = mutableSetOf<String>()

    /**
     * Name to size, with [FOLDER] for a folder. Empty when the folder does not
     * exist, which is found out from its parent: looking for a file under every
     * layout asks about many folders that were never made.
     */
    fun contents(folder: String): MutableMap<String, Long> = listed.getOrPut(folder) {
        if (folder.isNotEmpty() && contents(folder.substringBeforeLast('/', ""))[folder.substringAfterLast('/')] != FOLDER) {
            return@getOrPut mutableMapOf()
        }
        list(folder)
    }

    fun sizeOf(path: String): Long? = contents(Naming.folderOf(path))[path.substringAfterLast('/')]

    fun create(folder: String) {
        if (!created.add(folder)) return
        client.createFolder(spaceId, folder)
        // Another device may have made it, and filled it, since its parent was listed.
        listed[folder] = list(folder)
        var child = folder
        while (child.isNotEmpty()) {
            val parent = child.substringBeforeLast('/', "")
            contents(parent)[child.substringAfterLast('/')] = FOLDER
            child = parent
        }
    }

    /**
     * Removes [folder] and then its parents, up to but not including [root], as
     * long as each is empty. Conditional on the folder being unchanged since
     * before it was seen empty, so a file arriving meanwhile is not taken along.
     */
    fun removeEmpty(folder: String, root: String) {
        var path = folder
        while (path.startsWith("$root/")) {
            val parent = path.substringBeforeLast('/')
            try {
                val entry: Entry = client.listAll(spaceId, parent).firstOrNull { it.path == path && it.isDir } ?: return
                if (client.listAll(spaceId, path).isNotEmpty()) return
                client.delete(spaceId, path, ifMatch = entry.etag)
            } catch (e: ApiException) {
                if (e.isUnauthorized) throw e
                return
            }
            listed.remove(path)
            created.remove(path)
            listed[parent]?.remove(path.substringAfterLast('/'))
            path = parent
        }
    }

    private fun list(folder: String): MutableMap<String, Long> =
        client.listAll(spaceId, folder).associate { it.name to if (it.isDir) FOLDER else it.size }.toMutableMap()

    companion object {
        const val FOLDER = -1L
    }
}
