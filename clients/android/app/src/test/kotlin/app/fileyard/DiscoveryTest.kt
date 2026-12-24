package app.fileyard

import app.fileyard.net.DiscoveryRecord
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import java.io.ByteArrayOutputStream

class DiscoveryTest {
    @Test
    fun `network domains split on spaces and commas`() {
        assertEquals(listOf("lan", "example.com"), DiscoveryRecord.searchDomains("lan example.com. LAN"))
        assertEquals(listOf("example.com", "home.arpa"), DiscoveryRecord.searchDomains("example.com,home.arpa"))
        assertEquals(emptyList<String>(), DiscoveryRecord.searchDomains(null))
        assertEquals(emptyList<String>(), DiscoveryRecord.searchDomains(" bad_name -x "))
    }

    @Test
    fun `only a bare domain or an email is looked up`() {
        assertEquals("example.com", DiscoveryRecord.typedDomain(" Example.com "))
        assertEquals("example.com", DiscoveryRecord.typedDomain("me@example.com"))
        for (s in listOf(
            "", "nas", "https://example.com", "example.com:8080", "example.com/files",
            "192.168.1.10", "192.168.1.10:8080", "[fe80::1]", "me@", "a..b",
        )) assertNull(s, DiscoveryRecord.typedDomain(s))
    }

    @Test
    fun `an address must be a plain web address`() {
        assertEquals("https://files.example.com", DiscoveryRecord.address("url=https://files.example.com/"))
        assertEquals("http://192.168.1.10:8080", DiscoveryRecord.address("url=http://192.168.1.10:8080"))
        for (s in listOf(
            "v=spf1 -all", "https://files.example.com", "url=files.example.com", "url=ftp://files.example.com",
            "url=javascript:alert(1)", "url=https://files.example.com@evil.example", "url=https://a.example/?x=1",
            "url=https://a.example/#x", "url=",
        )) assertNull(s, DiscoveryRecord.address(s))
    }

    @Test
    fun `reads text records past other records and joins their parts`() {
        val answer = message(
            record(5, byteArrayOf(0xc0.toByte(), 12)),
            record(16, strings("v=spf1 -all")),
            record(16, strings("url=https://", "files.example.com")),
        )
        assertEquals(listOf("v=spf1 -all", "url=https://files.example.com"), DiscoveryRecord.texts(answer))
    }

    @Test
    fun `a malformed answer never throws`() {
        val answer = message(record(16, strings("url=https://files.example.com")))
        for (n in answer.indices) DiscoveryRecord.texts(answer.copyOf(n))
        assertEquals(emptyList<String>(), DiscoveryRecord.texts(answer.copyOf(answer.size - 1)))
        // A string that claims to run past its record.
        assertEquals(emptyList<String>(), DiscoveryRecord.texts(message(record(16, byteArrayOf(50, 'u'.code.toByte())))))
    }

    private fun strings(vararg parts: String) =
        parts.fold(ByteArray(0)) { all, p -> all + p.length.toByte() + p.toByteArray() }

    private fun record(type: Int, data: ByteArray) =
        byteArrayOf(0xc0.toByte(), 12, 0, type.toByte(), 0, 1, 0, 0, 0, 60, 0, data.size.toByte()) + data

    private fun message(vararg records: ByteArray): ByteArray {
        val out = ByteArrayOutputStream()
        out.write(byteArrayOf(0, 1, 0x81.toByte(), 0x80.toByte(), 0, 1, 0, records.size.toByte(), 0, 0, 0, 0))
        out.write(strings("_fileyard", "example", "com") + 0 + byteArrayOf(0, 16, 0, 1))
        records.forEach(out::write)
        return out.toByteArray()
    }
}
