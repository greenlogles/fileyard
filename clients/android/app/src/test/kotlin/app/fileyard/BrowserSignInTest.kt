package app.fileyard

import app.fileyard.net.BrowserSignIn
import app.fileyard.net.BrowserSignIn.Result
import okhttp3.HttpUrl.Companion.toHttpUrl
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class BrowserSignInTest {
    // The pair from RFC 7636, appendix B.
    private val signIn = BrowserSignIn("http://192.168.1.10:8080/", "st", "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk")

    @Test
    fun `the authorize address carries the challenge and never the verifier`() {
        val raw = signIn.authorizeUrl("Pixel 8")
        val url = raw.toHttpUrl()
        assertEquals("/oauth/desktop/authorize", url.encodedPath)
        assertEquals("E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM", url.queryParameter("code_challenge"))
        assertEquals("app.fileyard:/oauth", url.queryParameter("redirect_uri"))
        assertEquals("Pixel 8", url.queryParameter("device"))
        assertTrue(!raw.contains(signIn.verifier))
    }

    @Test
    fun `only the answer to this sign-in is accepted`() {
        assertEquals(Result.Code("c+1"), signIn.read("app.fileyard:/oauth?code=c%2B1&state=st"))
        assertEquals(Result.Refused, signIn.read("app.fileyard:/oauth?error=access_denied&state=st"))
        assertEquals(Result.Foreign, signIn.read("app.fileyard:/oauth?code=c&state=other"))
        assertEquals(Result.Foreign, signIn.read("app.fileyard:/oauth?code=c"))
        assertEquals(Result.Foreign, signIn.read("app.fileyard:/other?code=c&state=st"))
        assertEquals(Result.Foreign, signIn.read("https://example.com/?code=c&state=st"))
    }

    @Test
    fun `a sign-in survives the app being stopped`() {
        assertEquals(signIn, BrowserSignIn.fromJson(signIn.toJson()))
        assertNull(BrowserSignIn.fromJson(""))
    }

    @Test
    fun `each sign-in has its own secrets`() {
        val a = BrowserSignIn.start("http://x")
        val b = BrowserSignIn.start("http://x")
        assertTrue(a.state != b.state && a.verifier != b.verifier && a.verifier.length >= 43)
    }
}
