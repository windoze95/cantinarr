package codes.julian.cantinarr

import android.os.Handler
import android.os.Looper
import com.google.firebase.messaging.FirebaseMessagingService
import com.google.firebase.messaging.FirebaseMessaging
import com.google.firebase.messaging.RemoteMessage

class PushMessagingService : FirebaseMessagingService() {
    override fun onNewToken(token: String) {
        // Do not submit a late Firebase callback to the session on screen.
        // The current owner re-reads the token only if Firebase is selected.
        val binding = runCatching { PushState.access(this) { state ->
            if (state.optString("choice") != "android" || !state.optBoolean("allowed",true)) return@access null
            (state.optJSONObject("candidate") ?: state.optJSONObject("active"))
                ?.takeIf { it.optString("transport") == "android" && it.has("maintenance") }?.getString("id")
        } }.getOrNull()
        if (binding == null) {
            Handler(Looper.getMainLooper()).post {
                val legacy = PushState.access(this) { state ->
                    state.optJSONObject("active")?.optString("id") == "legacy" &&
                        state.optString("choice") == "android" && state.optBoolean("allowed", true)
                }
                if (legacy) PushBridge.channel?.invokeMethod("onFirebaseTokenChanged", null)
            }
            return
        }
        FirebaseMessaging.getInstance().token.addOnSuccessListener { current ->
            if (current != token) return@addOnSuccessListener
            PushState.access(this, true) { state ->
                val b = PushState.binding(state, binding) ?: return@access
                if (state.optString("choice") == "android" && b.optString("token") != current) {
                    b.put("token", current).put("sequence", b.optLong("sequence", 1) + 1)
                        .put("status", "verifying")
                }
            }
            PushSyncWorker.schedule(this)
        }
    }

    override fun onMessageReceived(message: RemoteMessage) {
        val id = message.data["push_binding"] ?: "legacy"
        runCatching { PushAlerts.show(this, "android", id, message.collapseKey, message.data) }
    }
}
