package app.fileyard

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Assume.assumeTrue
import org.junit.Test
import app.fileyard.net.ApiException
import app.fileyard.net.BrowserSignIn
import app.fileyard.net.FileYardClient
import app.fileyard.net.Uploader
import app.fileyard.download.Fetch
import java.io.File
import java.nio.file.Files
import java.io.ByteArrayInputStream
import java.io.IOException
import java.security.MessageDigest
import kotlin.random.Random

class ProtocolTest : ServerTest() {

    @Test
    fun `the minted token is enough to use the API`() {
        client.forgetSession()
        assertTrue("token should be a fyd_ credential", client.token!!.startsWith("fyd_"))
        assertTrue("spaces should be visible with the token alone", client.spaces().isNotEmpty())
    }

    @Test
    fun `the token cannot mint another token`() {
        // The reason the sign-in screen trades a password for a token and then
        // forgets the session: what the phone carries afterwards cannot manage
        // the account it belongs to. If this ever passes, the app is shipping a
        // credential that can lock the user out.
        client.forgetSession()
        try {
            client.createToken("should not work")
            fail("an app token was allowed to create another token")
        } catch (e: ApiException) {
            assertEquals(403, e.status)
        }
    }

    @Test
    fun `the server offers browser sign-in and burns a wrong code`() {
        val c = FileYardClient(client.base.toString())
        assertTrue(c.supportsBrowserSignIn())
        try {
            c.redeem(BrowserSignIn.start(c.base.toString()), "fyd_dc_wrong")
            fail("a made-up code was accepted")
        } catch (e: ApiException) {
            assertEquals(400, e.status)
        }
    }

    @Test
    fun `a file survives a round trip`() {
        val dir = scratch("roundtrip")
        val bytes = Random(1).nextBytes(10 * 1024 * 1024)
        val path = "$dir/big.bin"

        Uploader(client, chunkSize = 1024 * 1024)
            .upload(spaceId, path, bytes.size.toLong()) { ByteArrayInputStream(bytes) }

        val entry = client.listAll(spaceId, dir).single()
        assertEquals("big.bin", entry.name)
        assertEquals(bytes.size.toLong(), entry.size)
        assertEquals(sha256(bytes), sha256(client.open(spaceId, path).use { it.bytes() }))
    }

    @Test
    fun `an interrupted upload resumes from the server's offset`() {
        val dir = scratch("resume")
        val bytes = Random(2).nextBytes(3 * 1024 * 1024)
        val path = "$dir/resumed.bin"

        // Fail the first attempt partway through, exactly as a lost connection
        // would, and keep the session id the way the queue does.
        var session: String? = null
        try {
            Uploader(client, chunkSize = 512 * 1024).upload(
                spaceId, path, bytes.size.toLong(),
                onSession = { session = it },
                onProgress = { sent, _ -> if (sent >= 1024 * 1024) throw IOException("connection lost") },
            ) { ByteArrayInputStream(bytes) }
            fail("the injected failure did not fire")
        } catch (e: IOException) {
            assertEquals("connection lost", e.message)
        }
        assertNotNull("no session id was reported before bytes were sent", session)

        val sentOnResume = mutableListOf<Long>()
        Uploader(client, chunkSize = 512 * 1024).upload(
            spaceId, path, bytes.size.toLong(),
            resumeId = session,
            onProgress = { sent, _ -> sentOnResume += sent },
        ) { ByteArrayInputStream(bytes) }

        // It resumed rather than starting again: the first progress report is
        // already past zero.
        assertTrue("resumed from ${sentOnResume.first()}", sentOnResume.first() >= 1024 * 1024)
        assertEquals(sha256(bytes), sha256(client.open(spaceId, path).use { it.bytes() }))
    }

    @Test
    fun `a session the server has forgotten starts over instead of failing`() {
        val dir = scratch("stale")
        val bytes = Random(3).nextBytes(64 * 1024)
        val path = "$dir/stale.bin"

        Uploader(client).upload(
            spaceId, path, bytes.size.toLong(),
            resumeId = "0000000000000000000000000000000000000000",
        ) { ByteArrayInputStream(bytes) }

        assertEquals(sha256(bytes), sha256(client.open(spaceId, path).use { it.bytes() }))
    }

    @Test
    fun `a file that ends early is abandoned, not published`() {
        val dir = scratch("truncated")
        val declared = 1024 * 1024L
        val actual = ByteArray(4096)
        val path = "$dir/short.bin"

        try {
            Uploader(client, chunkSize = 2048).upload(spaceId, path, declared) {
                ByteArrayInputStream(actual)
            }
            fail("a truncated file was published")
        } catch (e: IOException) {
            assertTrue(e.message!!.contains("ended at"))
        }

        // Nothing under a name claiming to be the original.
        assertTrue("the directory should be empty", client.listAll(spaceId, dir).isEmpty())
    }

    @Test
    fun `creating a folder that exists is not an error`() {
        val dir = scratch("folder")
        client.createFolder(spaceId, dir)
        client.createFolder(spaceId, "$dir/sub")
        client.createFolder(spaceId, "$dir/sub")
        assertEquals(1, client.listAll(spaceId, dir).size)
    }

    @Test
    fun `move delete and share link use the file operations API`() {
        val dir = scratch("operations")
        val original = "$dir/original.txt"
        Uploader(client).upload(spaceId, original, 2) { ByteArrayInputStream("ok".toByteArray()) }

        val renamed = "$dir/renamed.txt"
        assertEquals(renamed, client.move(spaceId, original, renamed).path)
        assertEquals(listOf("renamed.txt"), client.listAll(spaceId, dir).map { it.name })

        val url = client.createShareLink(spaceId, renamed)
        assertTrue("share URL was empty", url.isNotBlank())

        client.delete(spaceId, renamed)
        assertTrue("deleted file remains in its folder", client.listAll(spaceId, dir).isEmpty())
    }

    @Test
    fun `a stale conditional delete cannot erase a newer edit`() {
        val dir = scratch("conditional-delete")
        val path = "$dir/note.md"
        client.write(spaceId, path, 3, open = { ByteArrayInputStream("old".toByteArray()) })
        val stale = client.listAll(spaceId, dir).single().etag
        client.write(spaceId, path, 3, ifMatch = stale, open = { ByteArrayInputStream("new".toByteArray()) })

        try {
            client.delete(spaceId, path, stale)
            fail("a stale conditional delete succeeded")
        } catch (e: ApiException) {
            assertEquals(412, e.status)
            assertEquals("new", client.open(spaceId, path).use { it.string() })
        }
    }

    @Test
    fun `paging returns every entry once`() {
        val dir = scratch("paging")
        repeat(5) { client.createFolder(spaceId, "$dir/f$it") }

        val seen = mutableListOf<String>()
        var cursor = ""
        var pages = 0
        while (true) {
            val page = client.list(spaceId, dir, cursor, limit = 2)
            seen += page.entries.map { it.name }
            pages++
            if (page.nextCursor.isEmpty()) break
            cursor = page.nextCursor
        }

        assertTrue("expected more than one page, got $pages", pages > 1)
        assertEquals(listOf("f0", "f1", "f2", "f3", "f4"), seen.sorted())
        assertEquals(seen.size, seen.toSet().size)
    }

    @Test
    fun `change journal pages preserve identity across a rename`() {
        val dir = scratch("journal")
        val cursor = client.changes(spaceId).cursor
        val original = "$dir/old.md"
        val renamed = "$dir/new.md"
        val bytes = "journal".toByteArray()
        client.write(spaceId, original, bytes.size.toLong()) { ByteArrayInputStream(bytes) }
        client.move(spaceId, original, renamed)

        val changes = mutableListOf<app.fileyard.net.Change>()
        var since = cursor
        do {
            val page = client.changes(spaceId, since, limit = 1)
            changes += page.changes
            since = page.cursor
        } while (page.more)

        val create = changes.first { it.kind == "create" && it.path == original }
        val move = changes.first { it.kind == "rename" && it.path == renamed }
        assertEquals(original, move.oldPath)
        assertTrue("create had no stable identity", create.fileId.isNotEmpty())
        assertEquals(create.fileId, move.fileId)
    }

    @Test
    fun `no thumbnail is a null, not a failure`() {
        val dir = scratch("thumb")
        val text = "not an image".toByteArray()
        Uploader(client).upload(spaceId, "$dir/notes.txt", text.size.toLong()) {
            ByteArrayInputStream(text)
        }
        assertNull(client.thumbnail(spaceId, "$dir/notes.txt", 256))
    }

    @Test
    fun `a typed address needs no scheme`() {
        assertEquals("http://192.168.1.10:8080/", FileYardClient.normalize("192.168.1.10:8080").toString())
        assertEquals("https://files.example.com/", FileYardClient.normalize("https://files.example.com/").toString())
        // A stated https is never downgraded.
        assertTrue(FileYardClient.normalize("https://x.example.com").isHttps)
    }

    @Test
    fun `an interrupted download resumes instead of starting over`() {
        val dir = scratch("dl-resume")
        val bytes = Random(7).nextBytes(3 * 1024 * 1024)
        val path = "$dir/resumed.bin"
        Uploader(client).upload(spaceId, path, bytes.size.toLong()) { ByteArrayInputStream(bytes) }

        val part = File(Files.createTempDirectory("fetch").toFile(), "x.part")
        val fetch = Fetch(client)
        fetch.file(spaceId, path, part, stopped = { part.length() >= 1024 * 1024 }) { _, _ -> }
        val kept = part.length()
        assertTrue("first attempt should stop part-way, got $kept", kept in 1024 * 1024 until bytes.size)

        var firstReport = -1L
        fetch.file(spaceId, path, part, stopped = { false }) { received, _ -> if (firstReport < 0) firstReport = received }
        assertEquals("the second attempt should continue from the kept bytes", kept, firstReport)
        assertEquals(sha256(bytes), sha256(part.readBytes()))
    }

    @Test
    fun `a partial download of a file that changed starts over`() {
        // If-Range is the guard: resuming against the new version would glue
        // the old head to the new tail and save it without complaint.
        val dir = scratch("dl-changed")
        val path = "$dir/changed.bin"
        val old = Random(8).nextBytes(2 * 1024 * 1024)
        Uploader(client).upload(spaceId, path, old.size.toLong()) { ByteArrayInputStream(old) }

        val part = File(Files.createTempDirectory("fetch").toFile(), "x.part")
        val fetch = Fetch(client)
        fetch.file(spaceId, path, part, stopped = { part.length() >= 512 * 1024 }) { _, _ -> }

        client.delete(spaceId, path)
        val new = Random(9).nextBytes(old.size + 4096)
        Uploader(client).upload(spaceId, path, new.size.toLong()) { ByteArrayInputStream(new) }

        fetch.file(spaceId, path, part, stopped = { false }) { _, _ -> }
        assertEquals(sha256(new), sha256(part.readBytes()))
    }

    @Test
    fun `a zip download streams an archive`() {
        val dir = scratch("dl-zip")
        for (n in listOf("a.txt", "b.txt")) {
            val b = "hello $n".toByteArray()
            Uploader(client).upload(spaceId, "$dir/$n", b.size.toLong()) { ByteArrayInputStream(b) }
        }
        val part = File(Files.createTempDirectory("fetch").toFile(), "x.part")
        Fetch(client).zip(spaceId, listOf("$dir/a.txt", "$dir/b.txt"), part, stopped = { false }) { _, _ -> }
        val head = part.readBytes().take(2).map { it.toInt().toChar() }.joinToString("")
        assertEquals("PK", head)
    }

    @Test
    fun `a space without snapshot history answers 404, not an empty list`() {
        val plain = client.spaces().firstOrNull { !it.snapshots }
        assumeTrue("every visible space has snapshots", plain != null)
        try {
            client.snapshots(plain!!.id)
            fail("snapshots of a space without them were listed")
        } catch (e: ApiException) {
            assertEquals(404, e.status)
        }
    }

    /**
     * Runs only against a server with a space attached with snapshots=1 that
     * holds at least one snapshot with a file at its root -- which a test
     * server cannot fake, so it is checked by hand against a real dataset.
     */
    @Test
    fun `a file downloads as it was in a snapshot`() {
        val space = client.spaces().firstOrNull { it.snapshots }
        assumeTrue("no space with snapshot history", space != null)
        val snaps = client.snapshots(space!!.id)
        assumeTrue("the dataset has no snapshots", snaps.isNotEmpty())
        val newest = snaps.first()
        val file = client.listSnapshot(space.id, newest.name, "").firstOrNull { !it.isDir }
        assumeTrue("no file at the root of the newest snapshot", file != null)

        val part = File(Files.createTempDirectory("fetch").toFile(), "s.part")
        Fetch(client).file(space.id, file!!.path, part, stopped = { false }, snapshot = newest.name) { _, _ -> }
        assertEquals(file.size, part.length())

        // A name that is not a snapshot is refused, slash and all, never read as a path.
        try {
            client.listSnapshot(space.id, "../${newest.name}", "")
            fail("a made-up snapshot name was listed")
        } catch (e: ApiException) {
            assertEquals(404, e.status)
        }
    }

    private fun sha256(b: ByteArray): String =
        MessageDigest.getInstance("SHA-256").digest(b).joinToString("") { "%02x".format(it) }
}
