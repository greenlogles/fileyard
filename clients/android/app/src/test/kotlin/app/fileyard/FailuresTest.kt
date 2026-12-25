package app.fileyard

import app.fileyard.backup.Failures
import app.fileyard.backup.Failures.Verdict
import app.fileyard.net.ApiException
import app.fileyard.net.ConnectionException
import app.fileyard.net.FileYardClient
import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Test
import java.io.IOException
import java.net.ServerSocket

class FailuresTest {
    private val offline = ConnectionException(IOException("timeout"))

    @Test
    fun `only the photo's own failures count against it`() {
        val failures = Failures { true }
        assertEquals(Verdict.COUNT, failures.judge(ApiException(413, "file is too large")))
        assertEquals(Verdict.COUNT, failures.judge(ApiException(400, "name too long")))
        assertEquals(Verdict.COUNT, failures.judge(IOException("a.jpg ended at 5 of 9 bytes")))
        for (status in listOf(403, 404, 429)) assertEquals(Verdict.TRY_LATER, failures.judge(ApiException(status, "")))
        failures.succeeded()
        for (status in listOf(500, 502, 507)) assertEquals(Verdict.TRY_LATER, failures.judge(ApiException(status, "")))
        assertEquals(Verdict.TRY_LATER, failures.judge(offline))
    }

    @Test
    fun `a space that does not answer ends the run`() {
        assertEquals(Verdict.STOP, Failures { false }.judge(offline))
        assertEquals(Verdict.STOP, Failures { false }.judge(ApiException(404, "not found")))
    }

    @Test
    fun `a server that keeps failing ends the run, and a success starts the count over`() {
        val failures = Failures { true }
        val full = ApiException(507, "quota exceeded")
        repeat(Failures.MAX_IN_A_ROW - 1) { assertEquals(Verdict.TRY_LATER, failures.judge(full)) }
        failures.succeeded()
        repeat(Failures.MAX_IN_A_ROW - 1) { assertEquals(Verdict.TRY_LATER, failures.judge(full)) }
        assertEquals(Verdict.STOP, failures.judge(full))
    }

    @Test
    fun `an unreachable server is told apart from an unreadable file`() {
        val port = ServerSocket(0).use { it.localPort }
        assertThrows(ConnectionException::class.java) { FileYardClient("http://127.0.0.1:$port", "t").spaces() }
    }
}
