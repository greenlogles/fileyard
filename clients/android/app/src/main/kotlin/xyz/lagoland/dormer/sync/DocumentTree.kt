package xyz.lagoland.dormer.sync

import android.content.ContentResolver
import android.net.Uri
import android.provider.DocumentsContract
import android.webkit.MimeTypeMap
import java.io.FileNotFoundException
import java.io.InputStream

data class LocalDocument(val path: String, val uri: Uri, val name: String, val size: Long, val modified: Long, val isDir: Boolean) {
    val tag: String get() = if (isDir) "dir" else "$size:$modified"
}

/** A virtual path view over a user-granted Storage Access Framework tree. */
class DocumentTree(private val resolver: ContentResolver, private val tree: Uri) {
    private val rootId = DocumentsContract.getTreeDocumentId(tree)
    private val root = DocumentsContract.buildDocumentUriUsingTree(tree, rootId)

    fun scan(): Map<String, LocalDocument> = buildMap { walk(root, "", this) }

    private fun walk(parent: Uri, prefix: String, out: MutableMap<String, LocalDocument>) {
        val parentId = DocumentsContract.getDocumentId(parent)
        val children = DocumentsContract.buildChildDocumentsUriUsingTree(tree, parentId)
        resolver.query(children, PROJECTION, null, null, null)?.use { c ->
            val idCol = c.getColumnIndexOrThrow(DocumentsContract.Document.COLUMN_DOCUMENT_ID)
            val nameCol = c.getColumnIndexOrThrow(DocumentsContract.Document.COLUMN_DISPLAY_NAME)
            val mimeCol = c.getColumnIndexOrThrow(DocumentsContract.Document.COLUMN_MIME_TYPE)
            val sizeCol = c.getColumnIndexOrThrow(DocumentsContract.Document.COLUMN_SIZE)
            val timeCol = c.getColumnIndexOrThrow(DocumentsContract.Document.COLUMN_LAST_MODIFIED)
            while (c.moveToNext()) {
                val name = c.getString(nameCol) ?: continue
                if (name == "." || name == ".." || name.indexOf('/') >= 0) continue
                val path = if (prefix.isEmpty()) name else "$prefix/$name"
                val uri = DocumentsContract.buildDocumentUriUsingTree(tree, c.getString(idCol))
                val dir = c.getString(mimeCol) == DocumentsContract.Document.MIME_TYPE_DIR
                val doc = LocalDocument(path, uri, name, if (c.isNull(sizeCol)) 0 else c.getLong(sizeCol), if (c.isNull(timeCol)) 0 else c.getLong(timeCol), dir)
                out[path] = doc
                if (dir) walk(uri, path, out)
            }
        } ?: throw FileNotFoundException("the selected folder is no longer available")
    }

    fun open(doc: LocalDocument): InputStream = resolver.openInputStream(doc.uri)
        ?: throw FileNotFoundException("cannot read ${doc.path}")

    fun write(path: String, input: InputStream): LocalDocument {
        val parent = ensureDirectory(path.substringBeforeLast('/', ""))
        val name = path.substringAfterLast('/')
        val mime = MimeTypeMap.getSingleton().getMimeTypeFromExtension(name.substringAfterLast('.', "")) ?: "application/octet-stream"
        val stagedName = ".dormer-${System.nanoTime()}-$name"
        val created = DocumentsContract.createDocument(resolver, parent, mime, stagedName)
            ?: throw FileNotFoundException("cannot create $path")
        try {
            resolver.openOutputStream(created, "w")?.use { output -> input.copyTo(output) }
                ?: throw FileNotFoundException("cannot write $path")
            find(parent, name)?.let { DocumentsContract.deleteDocument(resolver, it) }
            DocumentsContract.renameDocument(resolver, created, name)
                ?: throw FileNotFoundException("cannot publish $path")
        } catch (e: Exception) {
            runCatching { DocumentsContract.deleteDocument(resolver, created) }
            throw e
        }
        return scan()[path] ?: throw FileNotFoundException("$path was written but cannot be found")
    }

    fun mkdir(path: String): LocalDocument {
        ensureDirectory(path)
        return scan()[path] ?: throw FileNotFoundException("cannot find $path")
    }

    fun delete(doc: LocalDocument) {
        if (!DocumentsContract.deleteDocument(resolver, doc.uri)) throw FileNotFoundException("cannot delete ${doc.path}")
    }

    fun rename(doc: LocalDocument, newPath: String): LocalDocument {
        val oldParent = doc.path.substringBeforeLast('/', "")
        val newParent = newPath.substringBeforeLast('/', "")
        if (oldParent != newParent) {
            // SAF move support is provider-dependent. Copying files is the portable
            // answer; directories are deliberately refused rather than half-moved.
            if (doc.isDir) throw IllegalArgumentException("moving folders is not supported by this storage provider")
            val written = open(doc).use { write(newPath, it) }
            delete(doc)
            return written
        }
        val renamed = DocumentsContract.renameDocument(resolver, doc.uri, newPath.substringAfterLast('/'))
            ?: throw FileNotFoundException("cannot rename ${doc.path}")
        return scan()[newPath] ?: LocalDocument(newPath, renamed, newPath.substringAfterLast('/'), doc.size, doc.modified, doc.isDir)
    }

    private fun ensureDirectory(path: String): Uri {
        var current = root
        if (path.isEmpty()) return current
        for (part in path.split('/')) {
            current = find(current, part) ?: DocumentsContract.createDocument(
                resolver, current, DocumentsContract.Document.MIME_TYPE_DIR, part
            ) ?: throw FileNotFoundException("cannot create folder $path")
        }
        return current
    }

    private fun find(parent: Uri, name: String): Uri? {
        val children = DocumentsContract.buildChildDocumentsUriUsingTree(tree, DocumentsContract.getDocumentId(parent))
        resolver.query(children, arrayOf(DocumentsContract.Document.COLUMN_DOCUMENT_ID, DocumentsContract.Document.COLUMN_DISPLAY_NAME), null, null, null)?.use { c ->
            while (c.moveToNext()) if (c.getString(1) == name) return DocumentsContract.buildDocumentUriUsingTree(tree, c.getString(0))
        }
        return null
    }

    companion object {
        private val PROJECTION = arrayOf(
            DocumentsContract.Document.COLUMN_DOCUMENT_ID,
            DocumentsContract.Document.COLUMN_DISPLAY_NAME,
            DocumentsContract.Document.COLUMN_MIME_TYPE,
            DocumentsContract.Document.COLUMN_SIZE,
            DocumentsContract.Document.COLUMN_LAST_MODIFIED,
        )
    }
}
