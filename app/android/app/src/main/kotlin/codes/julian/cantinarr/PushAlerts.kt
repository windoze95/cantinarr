package codes.julian.cantinarr

import android.annotation.SuppressLint
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.os.Build
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import org.json.JSONObject
import java.util.UUID

internal object PushAlerts {
    private const val ACTION = "codes.julian.cantinarr.PUSH."

    fun ensureChannel(context: Context) {
        if (Build.VERSION.SDK_INT >= 26) {
            context.getSystemService(NotificationManager::class.java).createNotificationChannel(
                NotificationChannel(PushBridge.CHANNEL_ID, "Alerts", NotificationManager.IMPORTANCE_HIGH))
        }
    }

    @SuppressLint("MissingPermission") // areNotificationsEnabled includes the runtime permission.
    fun show(context: Context, transport: String, binding: String, collapse: String?, data: Map<String, String>) {
        val title = data[PushBridge.KEY_TITLE].orEmpty()
        val body = data[PushBridge.KEY_BODY].orEmpty()
        if (title.isEmpty() && body.isEmpty()) return
        val manager = NotificationManagerCompat.from(context)
        if (!manager.areNotificationsEnabled()) return
        ensureChannel(context)
        synchronized(PushState) {
            val id = UUID.randomUUID().toString()
            val tag = PushState.access(context, true) { state ->
                val active = state.optJSONObject("active")
                if (!state.optBoolean("allowed",true) || state.optString("owner").isEmpty() || active?.optString("id") != binding ||
                    active.optString("transport") != transport || active.optString("status") != "active") return@access null
                val tag = if (collapse.isNullOrEmpty()) id else "$binding:$collapse"
                val taps = state.optJSONObject("taps") ?: JSONObject().also { state.put("taps", it) }
                taps.keys().asSequence().toList().filter { taps.optJSONObject(it)?.optString("tag") == tag }
                    .forEach(taps::remove)
                if (taps.length() >= 128) taps.remove(taps.keys().next())
                val routing = JSONObject(data.filterKeys { it != PushBridge.KEY_TITLE && it != PushBridge.KEY_BODY })
                taps.put(id, JSONObject().put("owner", state.getString("owner")).put("binding", binding)
                    .put("tag", tag).put("data", routing))
                tag
            } ?: return
            // Intent identity includes the action. Extras, timestamps and
            // String.hashCode cannot distinguish two same-type notifications.
            val intent = Intent(context, MainActivity::class.java).setAction(ACTION + id)
                .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP)
            val content = PendingIntent.getActivity(context, 0, intent, PendingIntent.FLAG_IMMUTABLE)
            val alert = NotificationCompat.Builder(context, PushBridge.CHANNEL_ID)
                .setSmallIcon(R.drawable.ic_stat_notify).setContentTitle(title).setContentText(body)
                .setStyle(NotificationCompat.BigTextStyle().bigText(body)).setAutoCancel(true)
                .setPriority(NotificationCompat.PRIORITY_HIGH).setContentIntent(content).build()
            manager.notify(tag, 0, alert)
        }
    }

    /** The exported activity accepts only an opaque handle minted when an
     * alert was posted. Neither route nor identity comes from intent extras. */
    fun capture(context: Context, intent: Intent): Boolean {
        val action = intent.action ?: return false
        if (!action.startsWith(ACTION) || intent.flags and Intent.FLAG_ACTIVITY_LAUNCHED_FROM_HISTORY != 0) return false
        intent.action = null
        val id = action.removePrefix(ACTION)
        return PushState.access(context, true) { state ->
            val tap = state.optJSONObject("taps")?.remove(id) as? JSONObject ?: return@access false
            if (tap.optString("owner") != state.optString("owner") ||
                tap.optString("binding") != state.optJSONObject("active")?.optString("id")) return@access false
            state.put("pendingTap", tap.put("handle",id))
            true
        }
    }

    fun pending(context: Context,owner: String): Map<String,String>? = PushState.access(context) { state ->
        val tap = state.optJSONObject("pendingTap") ?: return@access null
        if (tap.optString("owner") != owner || state.optString("owner") != owner) return@access null
        mapOf("handle" to tap.getString("handle"), "binding" to tap.getString("binding"))
    }

    fun take(context: Context, owner: String,handle: String): Map<String,String>? = PushState.access(context, true) { state ->
        if(state.optJSONObject("pendingTap")?.optString("handle") != handle) return@access null
        val tap = state.remove("pendingTap") as? JSONObject ?: return@access null
        if (tap.optString("owner") != owner || state.optString("owner") != owner ||
            tap.optString("binding") != state.optJSONObject("active")?.optString("id")) return@access null
        val data = tap.getJSONObject("data")
        data.keys().asSequence().associateWith { data.getString(it) }
    }
}
