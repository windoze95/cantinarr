package codes.julian.cantinarr

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import androidx.core.app.NotificationManagerCompat
import org.json.JSONObject
import org.unifiedpush.android.connector.FailedReason
import org.unifiedpush.android.connector.PushService
import org.unifiedpush.android.connector.UnifiedPush
import org.unifiedpush.android.connector.data.PushEndpoint
import org.unifiedpush.android.connector.data.PushMessage

// A connector callback is not evidence of successful Web Push decryption.
// Check the connector's result and the record limit before decoding any JSON.
internal fun PushMessage.cleartext(): String? =
    if (decrypted && content.size in 1..3993) content.toString(Charsets.UTF_8) else null

private fun retireSubscriptions(context: Context, matches: (JSONObject) -> Boolean): List<String> {
    val retired = synchronized(PushState) {
        val slots = PushState.access(context) { state ->
            listOf("candidate", "active").filter { slot ->
                state.optJSONObject(slot)?.let(matches) == true
            }
        }
        if (slots.isEmpty()) return emptyList()
        PushState.access(context, true) { state ->
            if ("active" in slots) {
                state.remove("taps")
                state.remove("pendingTap")
                NotificationManagerCompat.from(context).cancelAll()
            }
            slots.mapNotNull { PushState.retire(state, it)?.getString("id") }
        }
    }
    PushSyncWorker.schedule(context)
    AndroidDelivery.changed()
    return retired
}

// An uninstalled distributor cannot send its final connector callback.
// Android delivers this protected broadcast even without a Flutter activity.
class RemovedDistributorReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action != Intent.ACTION_PACKAGE_FULLY_REMOVED) return
        val removed = intent.data?.schemeSpecificPart ?: return
        for (id in retireSubscriptions(context) { it.optString("distributor") == removed }) {
            UnifiedPush.unregister(context, instance = id)
        }
    }
}

class UnifiedPushService : PushService() {
    override fun onNewEndpoint(endpoint: PushEndpoint, instance: String) {
        val keys = endpoint.pubKeySet
        if (keys == null || endpoint.url.length > 1000) {
            onUnregistered(instance)
            return
        }
        val subscription = JSONObject().put("endpoint", endpoint.url)
            .put("p256dh", keys.pubKey).put("auth", keys.auth)
        runCatching {
            PushState.access(this, true) { state ->
                val b = PushState.binding(state, instance) ?: return@access
                if (b.optJSONObject("subscription")?.toString() != subscription.toString()) {
                    b.put("subscription", subscription).put("sequence", b.optLong("sequence") + 1)
                        .put("status", "verifying")
                    b.remove("nonce")
                }
            }
            PushSyncWorker.schedule(this)
            AndroidDelivery.changed()
        }
    }

    override fun onMessage(message: PushMessage, instance: String) {
        val text = message.cleartext() ?: return
        runCatching {
            val payload = JSONObject(text)
            if (payload.optString("binding") != instance || payload.optLong("expires") <= System.currentTimeMillis() / 1000) return
            when (payload.optString("kind")) {
                "proof" -> {
                    val nonce = payload.getString("nonce")
                    if (nonce.length !in 1..128) return
                    PushState.access(this, true) { state ->
                        val b = PushState.binding(state, instance) ?: return@access
                        if (b.optLong("sequence") == payload.optLong("sequence")) b.put("nonce", nonce)
                    }
                    PushSyncWorker.schedule(this)
                }
                "notification" -> {
                    val data = payload.getJSONObject("data")
                    PushAlerts.show(this, "unifiedpush", instance, payload.optString("collapse"),
                        data.keys().asSequence().associateWith { data.getString(it) })
                }
            }
        }
    }

    private fun unavailable(instance: String) {
        runCatching {
            PushState.access(this, true) { state -> PushState.binding(state, instance)?.put("status", "unavailable") }
            AndroidDelivery.changed()
        }
    }
    override fun onRegistrationFailed(reason: FailedReason, instance: String) = unavailable(instance)
    override fun onTempUnavailable(instance: String) = unavailable(instance)
    override fun onUnregistered(instance: String) {
        runCatching {
            retireSubscriptions(this) { it.optString("id") == instance }
        }
    }
}
