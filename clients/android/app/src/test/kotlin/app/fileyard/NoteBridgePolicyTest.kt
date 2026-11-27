package app.fileyard

import app.fileyard.notes.NoteBridgePolicy
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class NoteBridgePolicyTest {
    private val space = "abc123"

    @Test
    fun allowsWhatTheEditorNeeds() {
        val ok = listOf(
            "GET" to "/api/spaces/abc123/file",
            "GET" to "/api/spaces/abc123/files",
            "GET" to "/api/spaces/abc123/thumb",
            "GET" to "/api/search",
            "PUT" to "/api/spaces/abc123/file",
            "POST" to "/api/spaces/abc123/folder",
            "POST" to "/api/spaces/abc123/uploads",
            "PATCH" to "/api/uploads/u_1-x",
            "POST" to "/api/uploads/u_1-x/complete",
        )
        for ((m, p) in ok) assertTrue("$m $p", NoteBridgePolicy.allowed(m, p, space))
    }

    @Test
    fun refusesEverythingElse() {
        val refused = listOf(
            "PUT" to "/api/spaces/other/file",           // another space
            "GET" to "/api/spaces/other/files",
            "DELETE" to "/api/spaces/abc123/file",       // the editor never deletes
            "POST" to "/api/me/tokens",                  // account management
            "GET" to "/api/admin/users",
            "POST" to "/api/spaces/abc123/shares",
            "PUT" to "/api/spaces/abc123/../other/file", // traversal
            "PUT" to "/api/spaces/abc123%2F..%2Fx/file", // encoded traversal
            "PUT" to "/api/spaces//abc123/file",
            "PATCH" to "/api/uploads/../me",
            "GET" to "api/search",
            "GET" to "https://evil.example/api/search",
        )
        for ((m, p) in refused) assertFalse("$m $p", NoteBridgePolicy.allowed(m, p, space))
    }

    @Test
    fun forwardsOnlyConditionalAndUploadHeaders() {
        val got = NoteBridgePolicy.forwardable(mapOf(
            "If-Match" to "\"e\"", "if-none-match" to "*", "Content-Type" to "text/markdown",
            "Upload-Offset" to "0", "Cookie" to "x", "Authorization" to "Bearer stolen", "X-CSRF-Token" to "t",
        ))
        assertEquals(setOf("If-Match", "if-none-match", "Content-Type", "Upload-Offset"), got.keys)
    }

    @Test
    fun externalLinksAreWebOrMailOnly() {
        assertTrue(NoteBridgePolicy.isExternalLink("https://example.com"))
        assertTrue(NoteBridgePolicy.isExternalLink("mailto:a@b.c"))
        assertFalse(NoteBridgePolicy.isExternalLink("javascript:alert(1)"))
        assertFalse(NoteBridgePolicy.isExternalLink("intent://x#Intent;end"))
        assertFalse(NoteBridgePolicy.isExternalLink("file:///data/data/app.fileyard/x"))
    }
}
