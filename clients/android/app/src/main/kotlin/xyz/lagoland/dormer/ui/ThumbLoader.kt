package xyz.lagoland.dormer.ui

import android.graphics.BitmapFactory
import android.util.LruCache
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asImageBitmap
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import xyz.lagoland.dormer.net.DormerClient

/**
 * Thumbnails, cached in memory.
 *
 * Hand-rolled rather than an image-loading library, for two reasons: every
 * request needs the app token attached, which means configuring any library's
 * HTTP client anyway, and a 415 here is not an error but the documented answer
 * for HEIC and camera RAW -- a library would render a broken-image placeholder
 * for the most common format a modern phone produces.
 *
 * A null result is cached as a miss and not retried, so scrolling past a
 * folder of HEIC does not re-ask the server for each one on every pass.
 */
class ThumbLoader(private val client: DormerClient) {
    private val cache = LruCache<String, ImageBitmap>(SIZE_ENTRIES)
    private val absent = mutableSetOf<String>()

    suspend fun load(spaceId: String, path: String, px: Int): ImageBitmap? {
        val key = "$spaceId:$path:$px"
        cache.get(key)?.let { return it }
        synchronized(absent) { if (key in absent) return null }

        return withContext(Dispatchers.IO) {
            val bytes = try {
                client.thumbnail(spaceId, path, px)
            } catch (e: Exception) {
                null
            }
            if (bytes == null) {
                synchronized(absent) { absent += key }
                return@withContext null
            }
            val bmp = BitmapFactory.decodeByteArray(bytes, 0, bytes.size)
            if (bmp == null) {
                synchronized(absent) { absent += key }
                null
            } else {
                val image = bmp.asImageBitmap()
                cache.put(key, image)
                image
            }
        }
    }

    private companion object {
        /** Roughly 12 MB of 256px JPEG decoded to ARGB_8888. */
        const val SIZE_ENTRIES = 48
    }
}
