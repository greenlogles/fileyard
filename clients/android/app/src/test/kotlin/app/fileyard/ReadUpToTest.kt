package app.fileyard

import java.io.ByteArrayInputStream
import java.io.InputStream
import org.junit.Assert.assertArrayEquals
import org.junit.Test

class ReadUpToTest {
    private val data = ByteArray(20_000) { it.toByte() }

    /** A network stream hands over a few bytes at a time. */
    private fun trickle() = object : InputStream() {
        private val inner = ByteArrayInputStream(data)
        override fun read(): Int = inner.read()
        override fun read(b: ByteArray, off: Int, len: Int): Int = inner.read(b, off, minOf(len, 700))
    }

    @Test
    fun `stops at the limit and at the end`() {
        for (limit in listOf(0, 1, 8 * 1024, 10_001, 20_000, 30_000)) {
            assertArrayEquals("limit $limit", data.copyOf(minOf(limit, data.size)), trickle().readUpTo(limit))
        }
    }
}
