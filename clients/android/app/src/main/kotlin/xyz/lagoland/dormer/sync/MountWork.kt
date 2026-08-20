package xyz.lagoland.dormer.sync

import java.util.concurrent.CancellationException

enum class MountFailureAction { CONTINUE, RETRY, STOP }

data class MountBatchOutcome(
    val completed: Int,
    val failed: Int,
    val retry: Boolean,
    val stopped: Boolean,
)

/** Runs mounts independently while still allowing account-wide failures to stop the batch. */
fun <T> runMountBatch(
    mounts: List<T>,
    run: (T) -> Unit,
    onStart: (T, Int, Int) -> Unit = { _, _, _ -> },
    onFailure: (T, Exception) -> MountFailureAction,
): MountBatchOutcome {
    var completed = 0
    var failed = 0
    var retry = false
    for ((index, mount) in mounts.withIndex()) {
        onStart(mount, index, mounts.size)
        try {
            run(mount)
            completed++
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            failed++
            when (onFailure(mount, e)) {
                MountFailureAction.CONTINUE -> Unit
                MountFailureAction.RETRY -> retry = true
                MountFailureAction.STOP -> return MountBatchOutcome(completed, failed, retry, stopped = true)
            }
        }
    }
    return MountBatchOutcome(completed, failed, retry, stopped = false)
}
