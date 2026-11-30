package codes.julian.cantinarr

import android.content.Context
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.os.Build
import androidx.work.Constraints
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.Worker
import androidx.work.WorkerParameters
import org.json.JSONObject
import java.net.URL
import java.util.concurrent.TimeUnit
import javax.net.ssl.HttpsURLConnection

/** Network-constrained, persisted registration work. No Flutter engine or
 * user JWT is needed; the grants in this file apply to one binding only. */
class PushSyncWorker(context: Context, params: WorkerParameters) : Worker(context, params) {
    override fun doWork(): Result = try {
        if (sync()) Result.success() else Result.retry()
    } catch (_: Exception) {
        Result.retry()
    }

    private fun request(server: String, path: String, method: String, key: String, body: JSONObject): Int {
        val connection = URL(server.trimEnd('/') + "/api/devices/push-registration/" + path).openConnection() as HttpsURLConnection
        try {
            connection.instanceFollowRedirects = false
            connection.requestMethod = method
            connection.connectTimeout = 8000
            connection.readTimeout = 12000
            connection.doOutput = true
            connection.setRequestProperty("Authorization", "Push $key")
            connection.setRequestProperty("Content-Type", "application/json")
            connection.outputStream.use { it.write(body.toString().toByteArray(Charsets.UTF_8)) }
            return connection.responseCode
        } finally { connection.disconnect() }
    }

    private fun sync(): Boolean {
        val state = PushState.access(applicationContext) { it }
        var complete = true
        val cleanup = state.optJSONObject("cleanup") ?: JSONObject()
        for (id in cleanup.keys()) {
            val item = cleanup.getJSONObject(id)
            val done = item.getLong("until") < System.currentTimeMillis() || runCatching {
                request(item.getString("server"), "binding", "DELETE", item.getString("key"),
                    JSONObject().put("binding", id)) == 204
            }.getOrDefault(false)
            if (done) PushState.access(applicationContext, true) { it.optJSONObject("cleanup")?.remove(id) }
            else complete = false
        }
        for (slot in listOf("active", "candidate")) {
            if (isStopped) return false
            val b = state.optJSONObject(slot) ?: continue
            if (!b.has("maintenance") || !state.optBoolean("allowed", true)) continue
            val firebase = b.optString("transport") == "android"
            if (!firebase && !b.has("subscription")) continue
            val id = b.getString("id")
            val sub = if (firebase) JSONObject().put("token", b.getString("token")) else b.getJSONObject("subscription")
            val sequence = b.optLong("sequence", 1)
            val nonce = b.optString("nonce")
            val confirm = nonce.isNotEmpty()
            val body = if (confirm) JSONObject().put("nonce", nonce) else JSONObject(sub.toString()).put("sequence", sequence)
            val code = request(b.getString("server"), if (confirm) "confirm" else "subscription",
                if (confirm) "POST" else "PUT", b.getString("maintenance"), body.put("binding", id))
            var activate = false
            PushState.access(applicationContext, true) { current ->
                val live = PushState.binding(current, id) ?: return@access
                if (live.optLong("sequence", 1) != sequence || live.optString("nonce") != nonce) return@access
                when (code) {
                    204 -> { live.remove("nonce"); live.put("status", "active"); activate = true }
                    202 -> { live.put("status", "verifying"); complete = false }
                    409 -> { live.remove("nonce"); live.put("status", "verifying"); complete = false }
                    403, 422 -> { live.put("status", "unavailable"); live.remove("nonce") }
                    else -> {
                        if (live.optString("status") != "active") live.put("status", "retrying")
                        complete = false
                    }
                }
            }
            if (activate) AndroidDelivery.promote(applicationContext, id)
            AndroidDelivery.changed()
        }
        return complete
    }

    companion object {
        private const val IMMEDIATE = "push-registration-sync"
        private const val RENEW = "push-registration-renew"
        fun schedule(context: Context) {
            val scheduler = WorkManager.getInstance(context)
            val needed = PushState.access(context) { state ->
                listOf("active", "candidate").any { state.optJSONObject(it)?.has("maintenance") == true } ||
                    (state.optJSONObject("cleanup")?.length() ?: 0) > 0
            }
            if (!needed) {
                scheduler.cancelUniqueWork(IMMEDIATE)
                scheduler.cancelUniqueWork(RENEW)
                return
            }
            val constraints = Constraints.Builder().apply {
                if (Build.VERSION.SDK_INT >= 28) {
                    // An isolated LAN or VPN can reach the server without
                    // passing Android's public internet validation.
                    val network = NetworkRequest.Builder().clearCapabilities()
                        .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET).build()
                    setRequiredNetworkRequest(network, NetworkType.CONNECTED)
                } else {
                    setRequiredNetworkType(NetworkType.CONNECTED)
                }
            }.build()
            scheduler.enqueueUniqueWork(IMMEDIATE, ExistingWorkPolicy.REPLACE,
                OneTimeWorkRequestBuilder<PushSyncWorker>().setConstraints(constraints).build())
            scheduler.enqueueUniquePeriodicWork(RENEW, ExistingPeriodicWorkPolicy.KEEP,
                PeriodicWorkRequestBuilder<PushSyncWorker>(1, TimeUnit.DAYS)
                    .setInitialDelay(1, TimeUnit.DAYS).setConstraints(constraints).build())
        }
    }
}
