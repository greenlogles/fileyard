package xyz.lagoland.dormer.sync

import android.content.Context
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import xyz.lagoland.dormer.Prefs
import xyz.lagoland.dormer.net.ApiException
import xyz.lagoland.dormer.net.DormerClient
import java.util.concurrent.TimeUnit

class SyncWorker(context: Context, params: WorkerParameters) : CoroutineWorker(context, params) {
    override suspend fun doWork(): Result = withContext(Dispatchers.IO) {
        val prefs = Prefs(applicationContext)
        if (!prefs.signedIn) return@withContext Result.success()
        val store = SyncStore(applicationContext)
        try {
            val runner = SyncRunner(applicationContext, DormerClient(prefs.serverUrl, prefs.token), store)
            for (mount in store.mounts().filter { it.enabled }) runner.run(mount)
            Result.success()
        } catch (e: ApiException) {
            if (e.isUnauthorized || e.isForbidden) Result.failure() else Result.retry()
        } catch (_: Exception) {
            Result.retry()
        } finally { store.close() }
    }

    companion object {
        private const val PERIODIC = "folder-sync-periodic"
        private const val NOW = "folder-sync-now"
        private val constraints = Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build()

        fun schedule(context: Context) {
            WorkManager.getInstance(context).enqueueUniquePeriodicWork(
                PERIODIC, ExistingPeriodicWorkPolicy.UPDATE,
                PeriodicWorkRequestBuilder<SyncWorker>(15, TimeUnit.MINUTES).setConstraints(constraints).build(),
            )
        }
        fun runNow(context: Context) {
            WorkManager.getInstance(context).enqueueUniqueWork(
                NOW, ExistingWorkPolicy.KEEP,
                OneTimeWorkRequestBuilder<SyncWorker>().setConstraints(constraints).build(),
            )
        }
    }
}
