package app.fileyard

import app.fileyard.backup.Misplaced
import app.fileyard.backup.Naming
import app.fileyard.backup.Rearranger
import app.fileyard.backup.RemoteFolders
import app.fileyard.net.Uploader
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import java.io.ByteArrayInputStream

class RearrangerTest : ServerTest() {
    private val records = mutableMapOf<String, String>()

    private fun put(path: String, content: String) {
        client.createFolder(spaceId, Naming.folderOf(path))
        val bytes = content.toByteArray()
        Uploader(client).upload(spaceId, path, bytes.size.toLong()) { ByteArrayInputStream(bytes) }
    }

    private fun read(path: String) = client.open(spaceId, path).use { it.bytes() }
    private fun names(path: String) = client.listAll(spaceId, path).map { it.name }.sorted()

    private fun rearrange(vararg files: Misplaced, stopped: () -> Boolean = { false }) =
        Rearranger(client, spaceId, RemoteFolders(client, spaceId)) { old, new -> records[old] = new }
            .run(files.toList(), stopped = stopped)

    @Test
    fun `files move, and only folders left empty go`() {
        val dir = scratch("move")
        put("$dir/2026/08/a.jpg", "a")
        put("$dir/2026/09/b.jpg", "bb")
        put("$dir/2026/09/someone else's.jpg", "x")

        val outcome = rearrange(
            Misplaced("$dir/2026/08/a.jpg", 1, "$dir/Download/2026", "a.jpg"),
            Misplaced("$dir/2026/09/b.jpg", 2, "$dir/Pictures/Telegram/2026", "b.jpg"),
        )

        assertEquals(Rearranger.Outcome(2, 0, 0, true), outcome)
        assertArrayEquals("a".toByteArray(), read("$dir/Download/2026/a.jpg"))
        assertArrayEquals("bb".toByteArray(), read("$dir/Pictures/Telegram/2026/b.jpg"))
        assertEquals("$dir/Download/2026/a.jpg", records["$dir/2026/08/a.jpg"])
        assertEquals(listOf("09"), names("$dir/2026"))
        assertEquals(listOf("someone else's.jpg"), names("$dir/2026/09"))
    }

    @Test
    fun `the top folder stays when everything leaves it`() {
        val dir = scratch("top")
        put("$dir/2026/08/a.jpg", "a")
        val other = scratch("other")
        rearrange(Misplaced("$dir/2026/08/a.jpg", 1, "$other/2026", "a.jpg"))
        assertEquals(emptyList<String>(), names(dir))
    }

    @Test
    fun `nothing is overwritten, not even by a file of the same size`() {
        val dir = scratch("clash")
        put("$dir/old/a.jpg", "11")
        put("$dir/old2/a.jpg", "22")
        put("$dir/new/a.jpg", "33")

        rearrange(Misplaced("$dir/old/a.jpg", 2, "$dir/new", "a.jpg"), Misplaced("$dir/old2/a.jpg", 2, "$dir/new", "a.jpg"))

        assertEquals(listOf("a (2).jpg", "a (3).jpg", "a.jpg"), names("$dir/new"))
        assertArrayEquals("33".toByteArray(), read("$dir/new/a.jpg"))
        assertArrayEquals("11".toByteArray(), read("$dir/new/a (2).jpg"))
        assertArrayEquals("22".toByteArray(), read("$dir/new/a (3).jpg"))
    }

    @Test
    fun `a number from an old clash is dropped, so a reinstall finds the file`() {
        val dir = scratch("number")
        put("$dir/old/a (2).jpg", "2")
        rearrange(Misplaced("$dir/old/a (2).jpg", 1, "$dir/new", "a.jpg"))
        assertEquals(listOf("a.jpg"), names("$dir/new"))
    }

    @Test
    fun `a file that is gone or changed is left alone, and a lost answer is recovered`() {
        val dir = scratch("gone")
        put("$dir/old/changed.jpg", "longer than it was")
        put("$dir/new/moved.jpg", "m")

        val outcome = rearrange(
            Misplaced("$dir/old/gone.jpg", 1, "$dir/new", "gone.jpg"),
            Misplaced("$dir/old/changed.jpg", 1, "$dir/new", "changed.jpg"),
            Misplaced("$dir/old/moved.jpg", 1, "$dir/new", "moved.jpg"),
        )

        assertEquals(Rearranger.Outcome(1, 2, 0, true), outcome)
        assertEquals("", records["$dir/old/gone.jpg"])
        assertEquals("$dir/new/moved.jpg", records["$dir/old/moved.jpg"])
        assertEquals(listOf("changed.jpg"), names("$dir/old"))
    }

    @Test
    fun `an interrupted run says so and leaves the rest in place`() {
        val dir = scratch("stop")
        put("$dir/old/a.jpg", "a")
        put("$dir/old/b.jpg", "b")
        var asked = 0

        val outcome = rearrange(
            Misplaced("$dir/old/a.jpg", 1, "$dir/new", "a.jpg"),
            Misplaced("$dir/old/b.jpg", 1, "$dir/new", "b.jpg"),
        ) { asked++ == 1 }

        assertEquals(Rearranger.Outcome(1, 0, 0, false), outcome)
        assertEquals(listOf("b.jpg"), names("$dir/old"))
        assertNull(records["$dir/old/b.jpg"])
    }

    @Test
    fun `folders that do not exist are empty, and one made since is seen`() {
        val dir = scratch("lookup")
        val remote = RemoteFolders(client, spaceId)
        assertEquals(emptyMap<String, Long>(), remote.contents("$dir/a/b/c"))
        put("$dir/a/b/c/x.jpg", "xyz")
        remote.create("$dir/a/b/c")
        assertEquals(3L, remote.sizeOf("$dir/a/b/c/x.jpg"))
    }
}
