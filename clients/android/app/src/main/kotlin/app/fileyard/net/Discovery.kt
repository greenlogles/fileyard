package app.fileyard.net

import android.annotation.SuppressLint
import android.content.Context
import android.net.ConnectivityManager
import android.net.DnsResolver
import android.net.Network
import android.os.CancellationSignal
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.asExecutor
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.withTimeoutOrNull
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import kotlin.coroutines.resume

/** A server address published in the DNS of [domain]. */
data class FoundServer(val url: String, val domain: String)

/**
 * Finds the server through a DNS record its owner adds:
 *
 *     _fileyard.example.com.  TXT  "url=https://files.example.com"
 *
 * The domain is the one the network hands out, or one the user typed.
 *
 * What this returns is a suggestion and must be shown as one. Whoever runs the
 * network answers the query, so a stranger's Wi-Fi can name a stranger's server.
 */
class Discovery(context: Context) {
    private val connectivity = context.getSystemService(ConnectivityManager::class.java)

    suspend fun onThisNetwork(): FoundServer? {
        for ((domain, network) in networkDomains()) {
            // A VPN may forbid using the network beneath it directly.
            val found = lookup(domain, network) ?: lookup(domain, null)
            if (found != null) return found
        }
        return null
    }

    suspend fun forDomain(domain: String): FoundServer? = lookup(domain, null)

    /** The network in use first, then the rest: with a VPN on, only the Wi-Fi beneath it knows the home domain. */
    @Suppress("DEPRECATION")
    private fun networkDomains(): Map<String, Network> {
        val found = LinkedHashMap<String, Network>()
        for (network in listOfNotNull(connectivity.activeNetwork) + connectivity.allNetworks) {
            for (domain in DiscoveryRecord.searchDomains(connectivity.getLinkProperties(network)?.domains)) {
                found.putIfAbsent(domain, network)
            }
        }
        return found
    }

    private suspend fun lookup(domain: String, network: Network?): FoundServer? {
        val answer = withTimeoutOrNull(TIMEOUT_MS) { query("${DiscoveryRecord.LABEL}.$domain", network) } ?: return null
        val url = DiscoveryRecord.texts(answer).firstNotNullOfOrNull(DiscoveryRecord::address) ?: return null
        return FoundServer(url, domain)
    }

    // The platform names constants for A and AAAA only, but passes any type through.
    @SuppressLint("WrongConstant")
    private suspend fun query(name: String, network: Network?): ByteArray? = suspendCancellableCoroutine { cont ->
        val cancel = CancellationSignal()
        cont.invokeOnCancellation { cancel.cancel() }
        DnsResolver.getInstance().rawQuery(
            network, name, DnsResolver.CLASS_IN, DiscoveryRecord.TYPE_TXT, DnsResolver.FLAG_EMPTY,
            Dispatchers.IO.asExecutor(), cancel,
            object : DnsResolver.Callback<ByteArray> {
                override fun onAnswer(answer: ByteArray, rcode: Int) = cont.resume(answer.takeIf { rcode == 0 })
                override fun onError(error: DnsResolver.DnsException) = cont.resume(null)
            },
        )
    }

    private companion object {
        const val TIMEOUT_MS = 3_000L
    }
}

/** The parts of [Discovery] that need no Android. */
object DiscoveryRecord {
    const val LABEL = "_fileyard"
    const val TYPE_TXT = 16

    private val HOST_LABEL = Regex("[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?")

    /** Android joins the network's domains with spaces or commas, depending on where they came from. */
    fun searchDomains(raw: String?): List<String> =
        raw.orEmpty().split(' ', ',').mapNotNull(::hostname).distinct()

    /**
     * The domain to look up for what was typed as a server address: a bare
     * domain, or the one in an email address. Null for anything that already
     * says where the server is, such as a URL, a port or an IP address.
     */
    fun typedDomain(input: String): String? {
        val host = hostname(input.trim().substringAfterLast('@')) ?: return null
        val last = host.substringAfterLast('.', "")
        return host.takeIf { last.isNotEmpty() && !last.all(Char::isDigit) }
    }

    private fun hostname(s: String): String? {
        val host = s.trim().trimEnd('.').lowercase()
        return host.takeIf { it.length in 1..240 && it.split('.').all(HOST_LABEL::matches) }
    }

    /** The server address in one TXT record, or null when it holds something else. */
    fun address(text: String): String? {
        if (!text.startsWith("url=")) return null
        val raw = text.removePrefix("url=").trim()
        if (!raw.startsWith("https://") && !raw.startsWith("http://")) return null
        val url = raw.toHttpUrlOrNull() ?: return null
        // "https://files.example.com@evil.example" reads as the wrong server.
        if (url.username.isNotEmpty() || url.password.isNotEmpty()) return null
        if (url.query != null || url.fragment != null) return null
        return url.toString().trimEnd('/')
    }

    /** Every TXT record in a DNS answer. A malformed answer yields what was readable before the fault. */
    fun texts(answer: ByteArray): List<String> {
        val out = mutableListOf<String>()
        try {
            val questions = u16(answer, 4)
            val records = u16(answer, 6)
            var at = 12
            repeat(questions) { at = skipName(answer, at) + 4 }
            repeat(records) {
                at = skipName(answer, at)
                val type = u16(answer, at)
                val length = u16(answer, at + 8)
                val data = at + 10
                if (type == TYPE_TXT) out += text(answer.copyOfRange(data, data + length), answer.size - data)
                at = data + length
            }
        } catch (_: IndexOutOfBoundsException) {
        }
        return out
    }

    /** One record is a run of length-prefixed strings, which belong together. */
    private fun text(data: ByteArray, available: Int): String {
        if (data.size > available) throw IndexOutOfBoundsException()
        val joined = java.io.ByteArrayOutputStream()
        var at = 0
        while (at < data.size) {
            val length = data[at].toInt() and 0xff
            if (at + 1 + length > data.size) throw IndexOutOfBoundsException()
            joined.write(data, at + 1, length)
            at += 1 + length
        }
        return joined.toString("UTF-8")
    }

    private fun skipName(b: ByteArray, start: Int): Int {
        var at = start
        while (true) {
            val length = b[at].toInt() and 0xff
            // A compression pointer ends the name, so it is never followed and cannot loop.
            if (length and 0xc0 == 0xc0) return at + 2
            if (length == 0) return at + 1
            at += 1 + length
        }
    }

    private fun u16(b: ByteArray, at: Int): Int =
        ((b[at].toInt() and 0xff) shl 8) or (b[at + 1].toInt() and 0xff)
}
