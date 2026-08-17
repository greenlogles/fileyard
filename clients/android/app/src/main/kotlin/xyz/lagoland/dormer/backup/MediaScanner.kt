package xyz.lagoland.dormer.backup

import android.content.ContentUris
import android.content.Context
import android.net.Uri
import android.provider.MediaStore

/** One photo or video on the device. */
data class MediaItem(
    val id: Long,
    val uri: Uri,
    val name: String,
    val size: Long,
    /** When the picture was taken, in epoch millis. Falls back to file mtime. */
    val takenAt: Long,
    val mimeType: String,
    val isVideo: Boolean,
)

/**
 * Enumerates the camera roll.
 *
 * # Every row, every run
 *
 * There is no watermark. Keeping "the newest thing I have seen" and asking only
 * for rows past it is the obvious design and it loses files: media arrives with
 * an older timestamp than one already seen (a photo restored from a backup, a
 * download, a file copied off a camera), and anything behind the watermark is
 * never looked at again. A cursor over 30,000 rows of ids and sizes costs
 * milliseconds; the queue then answers what has already been sent. The cheap
 * thing is not worth a silently missing photo.
 */
class MediaScanner(context: Context) {
    private val resolver = context.applicationContext.contentResolver

    fun scan(includeVideo: Boolean): List<MediaItem> {
        val out = mutableListOf<MediaItem>()
        out += query(
            MediaStore.Images.Media.EXTERNAL_CONTENT_URI,
            MediaStore.Images.Media.DATE_TAKEN,
            isVideo = false,
        )
        if (includeVideo) {
            out += query(
                MediaStore.Video.Media.EXTERNAL_CONTENT_URI,
                MediaStore.Video.Media.DATE_TAKEN,
                isVideo = true,
            )
        }
        // Oldest first, so an interrupted first backup makes visible progress
        // through the user's history rather than repeatedly re-attempting the
        // newest and largest video.
        return out.sortedBy { it.takenAt }
    }

    private fun query(collection: Uri, takenColumn: String, isVideo: Boolean): List<MediaItem> {
        val columns = arrayOf(
            MediaStore.MediaColumns._ID,
            MediaStore.MediaColumns.DISPLAY_NAME,
            MediaStore.MediaColumns.SIZE,
            MediaStore.MediaColumns.MIME_TYPE,
            MediaStore.MediaColumns.DATE_MODIFIED,
            takenColumn,
        )
        val out = mutableListOf<MediaItem>()
        resolver.query(collection, columns, null, null, null)?.use { c ->
            val idIdx = c.getColumnIndexOrThrow(MediaStore.MediaColumns._ID)
            val nameIdx = c.getColumnIndexOrThrow(MediaStore.MediaColumns.DISPLAY_NAME)
            val sizeIdx = c.getColumnIndexOrThrow(MediaStore.MediaColumns.SIZE)
            val mimeIdx = c.getColumnIndexOrThrow(MediaStore.MediaColumns.MIME_TYPE)
            val modIdx = c.getColumnIndexOrThrow(MediaStore.MediaColumns.DATE_MODIFIED)
            val takenIdx = c.getColumnIndex(takenColumn)

            while (c.moveToNext()) {
                val id = c.getLong(idIdx)
                val size = c.getLong(sizeIdx)
                // A zero-size row is media the provider knows about but has no
                // bytes for yet -- a photo mid-write, or a cloud item not
                // downloaded. Uploading it would publish an empty file under
                // the right name, which is worse than waiting for the next run.
                if (size <= 0) continue

                val taken = if (takenIdx >= 0 && !c.isNull(takenIdx)) {
                    c.getLong(takenIdx)
                } else {
                    // DATE_MODIFIED is seconds; DATE_TAKEN is milliseconds.
                    c.getLong(modIdx) * 1000
                }

                out += MediaItem(
                    id = id,
                    uri = ContentUris.withAppendedId(collection, id),
                    name = c.getString(nameIdx) ?: "$id",
                    size = size,
                    takenAt = taken,
                    mimeType = c.getString(mimeIdx).orEmpty(),
                    isVideo = isVideo,
                )
            }
        }
        return out
    }
}
