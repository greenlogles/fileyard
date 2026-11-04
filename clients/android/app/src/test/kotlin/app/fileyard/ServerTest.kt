package app.fileyard

import org.junit.After
import org.junit.Assume.assumeTrue
import org.junit.Before
import app.fileyard.net.FileYardClient
import app.fileyard.net.SignIn

/**
 * Base for tests that talk to a real FileYard server.
 *
 * There is no fake server here on purpose. The protocol details worth testing
 * are the ones a hand-written fake gets wrong in the same way the client does:
 * that the upload offset is authoritative, that a 409 on a folder means it
 * already exists, that `spaces` is an object and not an array. A fake that
 * agrees with the client's misunderstanding proves nothing.
 *
 * Configure with, in the repository root:
 *
 *     go build -o /tmp/fileyard ./cmd/fileyard && /tmp/fileyard --data /tmp/dd --addr 127.0.0.1:8099
 *
 * then set FILEYARD_TEST_URL, FILEYARD_TEST_EMAIL and FILEYARD_TEST_PASSWORD.
 * Without them these tests skip rather than fail, so a checkout with no server
 * still passes.
 */
abstract class ServerTest {
    protected lateinit var client: FileYardClient
    protected lateinit var spaceId: String

    @Before
    fun connect() {
        val url = System.getenv("FILEYARD_TEST_URL")
        assumeTrue("FILEYARD_TEST_URL is not set", !url.isNullOrEmpty())

        val email = System.getenv("FILEYARD_TEST_EMAIL") ?: "test@example.com"
        val password = System.getenv("FILEYARD_TEST_PASSWORD") ?: "correct horse battery staple"

        client = FileYardClient(url!!)
        when (val r = client.signIn(email, password)) {
            is SignIn.Complete -> {}
            is SignIn.TwoFactorRequired ->
                throw IllegalStateException("the test account has 2FA enabled; use one that does not")
        }
        client.createToken("android test ${System.nanoTime()}")
        client.forgetSession()

        spaceId = client.spaces().firstOrNull()?.id
            ?: throw IllegalStateException("the test account can see no spaces")
    }

    private val scratches = mutableListOf<String>()

    /** A directory under the space root, unique per test run. */
    protected fun scratch(name: String): String {
        val dir = "android-test-$name-${System.nanoTime()}"
        client.createFolder(spaceId, dir)
        scratches += dir
        return dir
    }

    /**
     * Removes what the test created.
     *
     * These run against a server someone actually uses, and a suite that leaves
     * a dozen directories in the root of a personal space every time is one
     * nobody runs twice. Deletion is to the trash, so a mistake here is
     * recoverable.
     */
    @After
    fun cleanUp() {
        if (!::client.isInitialized) return
        for (dir in scratches) {
            try {
                client.delete(spaceId, dir)
            } catch (e: Exception) {
                println("could not clean up $dir: ${e.message}")
            }
        }
        scratches.clear()
    }
}
