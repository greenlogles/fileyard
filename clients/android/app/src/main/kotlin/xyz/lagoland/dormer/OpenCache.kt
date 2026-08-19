package xyz.lagoland.dormer

import android.content.Context
import android.net.Uri
import androidx.core.content.FileProvider
import java.io.File
import java.io.IOException
import java.io.InputStream
import java.security.MessageDigest

/**
 * Stores a remotely opened file in the app cache and exposes it through a
 * short-lived FileProvider URI. This is distinct from [Downloads]: opening a
 * file must not silently leave a user-visible copy in Downloads.
 */
object OpenCache {
    fun save(context: Context, spaceId: String, path: String, etag: String, name: String, body: InputStream): Uri {
        val dir = File(context.cacheDir, "opened").apply { mkdirs() }
        if (!dir.isDirectory) throw IOException("could not create the open-file cache")
        val key = sha256("$spaceId\u0000$path\u0000$etag")
        val safeName = name.replace(Regex("[^A-Za-z0-9._ -]"), "_").ifEmpty { "file" }
        val target = File(dir, "$key-$safeName")
        val staged = File(dir, "$key.tmp")
        try {
            staged.outputStream().use { out -> body.copyTo(out, DEFAULT_BUFFER_SIZE) }
            if (target.exists() && !target.delete()) throw IOException("could not replace cached $name")
            if (!staged.renameTo(target)) throw IOException("could not finish preparing $name")
        } finally {
            staged.delete()
        }
        return FileProvider.getUriForFile(context, "${context.packageName}.files", target)
    }

    private fun sha256(value: String): String = MessageDigest.getInstance("SHA-256")
        .digest(value.toByteArray())
        .joinToString("") { "%02x".format(it) }
}
