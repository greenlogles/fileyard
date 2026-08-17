package xyz.lagoland.dormer

import android.content.ContentValues
import android.content.Context
import android.net.Uri
import android.os.Environment
import android.provider.MediaStore
import java.io.IOException
import java.io.InputStream

/** A file saved into Downloads: its display name and the content URI to open it by. */
data class SavedDownload(val name: String, val uri: Uri)

/**
 * Saves a downloaded file into the device's Downloads collection.
 *
 * Through MediaStore rather than a path: under scoped storage the app cannot
 * write to the public Downloads directory directly, and the copy has to be
 * visible to other apps or "download" has not really happened.
 *
 * IS_PENDING is held until the bytes are all there. Without it a file manager
 * can see and open a half-written file, which is the same partial-read hazard
 * the server avoids by writing to a temp name and renaming.
 */
object Downloads {

    fun save(context: Context, name: String, mimeType: String, body: InputStream): SavedDownload {
        val resolver = context.contentResolver
        val values = ContentValues().apply {
            put(MediaStore.MediaColumns.DISPLAY_NAME, name)
            if (mimeType.isNotEmpty()) put(MediaStore.MediaColumns.MIME_TYPE, mimeType)
            put(MediaStore.MediaColumns.RELATIVE_PATH, Environment.DIRECTORY_DOWNLOADS)
            put(MediaStore.MediaColumns.IS_PENDING, 1)
        }

        val collection = MediaStore.Downloads.getContentUri(MediaStore.VOLUME_EXTERNAL_PRIMARY)
        val uri = resolver.insert(collection, values)
            ?: throw IOException("could not create a file in Downloads")

        try {
            resolver.openOutputStream(uri)?.use { out ->
                body.copyTo(out, DEFAULT_BUFFER_SIZE)
            } ?: throw IOException("could not open $name for writing")
        } catch (e: Exception) {
            // Leaving a pending row behind would be an entry no app can open
            // and the user cannot delete.
            resolver.delete(uri, null, null)
            throw e
        }

        resolver.update(uri, ContentValues().apply { put(MediaStore.MediaColumns.IS_PENDING, 0) }, null, null)
        return SavedDownload(name, uri)
    }
}
