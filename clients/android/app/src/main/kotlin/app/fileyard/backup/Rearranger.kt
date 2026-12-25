package app.fileyard.backup

import app.fileyard.net.ApiException
import app.fileyard.net.FileYardClient

/** Where an item on the phone belongs on the server. */
data class Placement(val mediaId: Long, val size: Long, val folder: String, val name: String)

/**
 * A file on the server, and the folder its item on the phone now belongs in.
 *
 * [name] is the phone's: a number the file got from a clash in the old folder
 * would hide it from a later install, which looks for it under its own name.
 */
data class Misplaced(val path: String, val size: Long, val folder: String, val name: String)

/**
 * The files the queue recorded in another folder than they belong in.
 *
 * Only items still on the phone can be placed: the queue has neither the date
 * nor the phone folder of the others. Two items may share one file, from a time
 * when both landed in the same folder; it stays if either belongs there.
 */
fun misplaced(items: List<Placement>, recorded: Map<Long, Recorded>): List<Misplaced> =
    items.mapNotNull { item ->
        recorded[item.mediaId]?.takeIf { it.size == item.size && it.path.isNotEmpty() }
            ?.let { Misplaced(it.path, item.size, item.folder, item.name) }
    }.groupBy { it.path }.values
        .filter { same -> same.none { it.folder == Naming.folderOf(it.path) } }
        .map { it.first() }

/** Moves files already on the server into the folders the current layout gives them. */
class Rearranger(
    private val client: FileYardClient,
    private val spaceId: String,
    private val remote: RemoteFolders,
    /** Records a file's new path; empty when it is no longer where it was put. */
    private val record: (old: String, new: String) -> Unit,
) {
    data class Outcome(val moved: Int, val missing: Int, val failed: Int, val finished: Boolean)

    /** Folders left empty go too, except the top one, which someone chose. */
    fun run(files: List<Misplaced>, onProgress: (Int) -> Unit = {}, stopped: () -> Boolean = { false }): Outcome {
        var moved = 0
        var missing = 0
        var failed = 0
        val left = mutableSetOf<String>()

        fun outcome(finished: Boolean) = Outcome(moved, missing, failed, finished).also {
            for (folder in left) remote.removeEmpty(folder, folder.substringBefore('/'))
        }

        for ((index, file) in files.withIndex()) {
            if (stopped()) return outcome(finished = false)
            onProgress(index)
            if (remote.sizeOf(file.path) != file.size) {
                // Deleted, changed or moved there by someone. The exception is a
                // move of ours whose answer was lost.
                val there = "${file.folder}/${file.name}"
                if (remote.sizeOf(there) == file.size) {
                    record(file.path, there)
                    moved++
                } else {
                    record(file.path, "")
                    missing++
                }
                continue
            }
            try {
                remote.create(file.folder)
                val target = remote.contents(file.folder)
                val free = Naming.freeName(file.name, target)
                client.move(spaceId, file.path, "${file.folder}/$free")
                record(file.path, "${file.folder}/$free")
                target[free] = file.size
                remote.contents(Naming.folderOf(file.path)).remove(file.path.substringAfterLast('/'))
                left += Naming.folderOf(file.path)
                moved++
            } catch (e: ApiException) {
                if (e.isUnauthorized) throw e
                failed++
            }
        }
        return outcome(finished = true)
    }
}
