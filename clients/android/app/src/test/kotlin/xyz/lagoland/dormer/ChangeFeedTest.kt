package xyz.lagoland.dormer

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import xyz.lagoland.dormer.net.ChangeFeed

class ChangeFeedTest {
    @Test
    fun decodesEveryFieldNeededToApplyARename() {
        val feed = ChangeFeed.from(JSONObject("""{
          "changes": [{
            "seq": 42,
            "fileId": "file-1",
            "path": "Notes/new.md",
            "oldPath": "Notes/old.md",
            "kind": "rename",
            "isDir": false,
            "size": 123,
            "modTime": "2026-08-20T12:00:00Z",
            "etag": "123:456"
          }],
          "cursor": 42,
          "more": true,
          "resyncRequired": false
        }"""))

        assertEquals(42, feed.cursor)
        assertTrue(feed.more)
        assertFalse(feed.resyncRequired)
        val change = feed.changes.single()
        assertEquals(42, change.seq)
        assertEquals("file-1", change.fileId)
        assertEquals("Notes/new.md", change.path)
        assertEquals("Notes/old.md", change.oldPath)
        assertEquals("rename", change.kind)
        assertEquals(123, change.size)
        assertEquals("123:456", change.etag)
    }

    @Test
    fun decodesARequiredResyncWithoutInventingChanges() {
        val feed = ChangeFeed.from(JSONObject("""{
          "changes": [], "cursor": 7, "more": false, "resyncRequired": true
        }"""))

        assertTrue(feed.resyncRequired)
        assertEquals(7, feed.cursor)
        assertTrue(feed.changes.isEmpty())
    }
}
