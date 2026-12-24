package app.fileyard.ui

import android.app.Activity
import android.content.Intent
import android.os.Bundle

/**
 * Receives the browser's return from a sign-in and hands it to [MainActivity].
 *
 * Separate from it so that CLEAR_TOP also closes the browser tab, which sits
 * above MainActivity in the same task.
 */
class AuthRedirectActivity : Activity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        startActivity(
            Intent(this, MainActivity::class.java)
                .setData(intent?.data)
                .addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP)
        )
        finish()
    }
}
