package codes.julian.cantinarr

import android.app.Activity
import android.content.Context
import android.os.Handler
import android.os.Looper
import androidx.core.app.NotificationManagerCompat
import com.google.android.gms.common.ConnectionResult
import com.google.android.gms.common.GoogleApiAvailabilityLight
import com.google.android.gms.tasks.Task
import com.google.android.gms.tasks.Tasks
import com.google.firebase.messaging.FirebaseMessaging
import io.flutter.plugin.common.MethodCall
import io.flutter.plugin.common.MethodChannel
import org.json.JSONObject
import org.unifiedpush.android.connector.UnifiedPush

internal object AndroidDelivery {
    private var resetting: Task<Void>? = null

    // Old servers cannot stamp a binding on Firebase messages. Never reuse
    // their token under a new owner, including after an offline sign-out.
    @Synchronized
    private fun resetFirebase(context: Context): Task<Void> {
        resetting?.takeUnless { it.isComplete }?.let { return it }
        val marker = PushState.access(context) { it.optString("resetFirebase") }
        if (marker.isEmpty()) return Tasks.forResult(null)
        val firebase = FirebaseMessaging.getInstance()
        firebase.isAutoInitEnabled = false
        return firebase.deleteToken().onSuccessTask {
            PushState.access(context, true) { state ->
                if (state.optString("resetFirebase") == marker) state.remove("resetFirebase")
            }
            Tasks.forResult<Void>(null)
        }.also { resetting = it }
    }

    fun firebaseToken(context: Context, owner: String, result: MethodChannel.Result) {
        resetFirebase(context).onSuccessTask {
            val ready = PushState.access(context) { state ->
                state.optString("owner") == owner && owner.isNotEmpty() &&
                    !state.has("resetFirebase") && state.optBoolean("allowed", true)
            }
            check(ready)
            FirebaseMessaging.getInstance().apply { isAutoInitEnabled = true }.token
        }.addOnSuccessListener { result.success(it) }.addOnFailureListener { result.success(null) }
    }

    fun changed() {
        Handler(Looper.getMainLooper()).post { PushBridge.channel?.invokeMethod("onDeliveryChanged", null) }
    }

    private fun release(context: Context, old: JSONObject?) {
        if (old?.optString("transport") == "unifiedpush") {
            UnifiedPush.unregister(context, instance = old.getString("id"))
        }
    }

    fun clear(context: Context, off: Boolean, owner: String, keepChoice: Boolean = false) {
        val removed = PushState.access(context, true) { state ->
            val old = listOf(PushState.retire(state, "candidate"), PushState.retire(state, "active"))
            if (old.any { it?.optString("transport") == "android" }) {
                state.put("resetFirebase", PushState.random(16))
            }
            state.remove("taps")
            state.remove("pendingTap")
            if (!off || owner.isNotEmpty()) state.put("owner", owner)
            if (!keepChoice) state.put("choice", if (off) "off" else "")
            old
        }
        NotificationManagerCompat.from(context).cancelAll()
        removed.forEach { release(context, it) }
        if (removed.any { it?.optString("transport") == "android" }) {
            resetFirebase(context)
        }
        PushSyncWorker.schedule(context)
    }

    fun promote(context: Context, id: String) {
        val old = PushState.access(context, true) { state ->
            val candidate = state.optJSONObject("candidate")
            if (candidate?.optString("id") != id) return@access null
            val old = PushState.retire(state, "active")
            state.remove("candidate")
            state.put("active", candidate.put("status", "active"))
            if (old?.optString("transport") == "android" && candidate.optString("transport") == "unifiedpush") {
                state.put("resetFirebase", PushState.random(16))
            }
            old
        }
        release(context, old)
        if (old?.optString("transport") == "android" &&
            PushState.access(context) { it.optJSONObject("active")?.optString("transport") } == "unifiedpush") {
            resetFirebase(context)
        }
        changed()
    }

    fun handle(activity: Activity, call: MethodCall, result: MethodChannel.Result) {
        try {
            val owner = call.argument<String>("owner").orEmpty()
            when (call.method) {
                "deliveryStatus" -> result.success(PushState.access(activity) { state ->
                    val active = state.optJSONObject("active")
                    val pending = state.optJSONObject("candidate")
                    mapOf("choice" to state.optString("choice"), "active" to active?.optString("id"),
                        "pending" to pending?.optString("id"), "state" to (pending ?: active)?.optString("status"),
                        "google" to (GoogleApiAvailabilityLight.getInstance().isGooglePlayServicesAvailable(activity) == ConnectionResult.SUCCESS),
                        "distributors" to UnifiedPush.getDistributors(activity).size)
                })
                "deliveryOwner" -> {
                    val previous = PushState.access(activity) { it.optString("owner") }
                    if (previous != owner) clear(activity, false, owner)
                    result.success(null)
                }
                "deliveryAllowed" -> {
                    val allowed = call.argument<Boolean>("allowed") == true
                    val pause = PushState.access(activity, true) { state ->
                        require(state.optString("owner") == owner)
                        state.put("allowed", allowed)
                        if (!allowed) {
                            state.remove("taps")
                            state.remove("pendingTap")
                            NotificationManagerCompat.from(activity).cancelAll()
                        }
                        call.argument<Boolean>("accountEnabled") == false &&
                            (state.has("active") || state.has("candidate"))
                    }
                    if (pause) clear(activity, false, owner, keepChoice = true)
                    result.success(null)
                }
                "clearDelivery" -> {
                    val previousOwner = PushState.access(activity) { it.optString("owner") }
                    clear(activity, call.argument<Boolean>("off") == true, owner)
                    result.success(previousOwner)
                }
                "prepareDelivery" -> {
                    val transport = call.argument<String>("transport")!!
                    val server = call.argument<String>("server")!!
                    require(owner.isNotEmpty() && (transport == "android" || transport == "unifiedpush"))
                    val token = call.argument<String>("token").orEmpty()
                    var previous: JSONObject? = null
                    val b = PushState.access(activity, true) { state ->
                        require(state.optString("owner") == owner)
                        state.put("choice", transport)
                        val pending = state.optJSONObject("candidate")
                        if (pending?.optString("transport") == transport && pending.optString("token") == token) return@access pending
                        previous = PushState.retire(state, "candidate")
                        JSONObject().put("id", PushState.random(16)).put("maintenance", PushState.random(32))
                            .put("retirement", PushState.random(32)).put("server", server)
                            .put("transport", transport).put("token", token)
                            .put("status", if (transport == "unifiedpush") "waiting" else "verifying")
                            .also { state.put("candidate", it) }
                    }
                    release(activity, previous)
                    if (previous != null) PushSyncWorker.schedule(activity)
                    result.success(mapOf("binding" to b.getString("id"), "maintenance" to b.getString("maintenance"),
                        "retirement" to b.getString("retirement")))
                }
                "startDistributor" -> {
                    val id = call.argument<String>("binding")!!
                    val vapid = call.argument<String>("vapid")!!
                    fun register(selected: Boolean) {
                        try {
                            val matches = PushState.access(activity) {
                                it.optString("owner") == owner && PushState.binding(it, id) != null
                            }
                            if (selected && matches) {
                                val distributor = UnifiedPush.getSavedDistributor(activity)
                                require(!distributor.isNullOrEmpty())
                                PushState.access(activity, true) { state ->
                                    PushState.binding(state, id)?.put("distributor", distributor)
                                }
                                UnifiedPush.register(activity, instance = id, vapid = vapid)
                            }
                            result.success(selected && matches)
                        } catch (_: Exception) { result.error("distributor_unavailable", null, null) }
                    }
                    if (call.argument<Boolean>("pick") == true) UnifiedPush.tryPickDistributor(activity, ::register)
                    else register(UnifiedPush.getAckDistributor(activity) != null)
                }
                "activateDelivery" -> { promote(activity, call.argument<String>("binding")!!); PushSyncWorker.schedule(activity); result.success(null) }
                "retryDelivery" -> { PushSyncWorker.schedule(activity); result.success(null) }
                "legacyDelivery" -> {
                    PushState.access(activity, true) { state ->
                        require(state.optString("owner") == owner && state.optString("choice") != "off")
                        state.put("choice", "android")
                        state.put("active", JSONObject().put("id", "legacy").put("transport", "android").put("status", "active"))
                    }
                    result.success(null)
                }
                "sameFirebaseToken" -> result.success(PushState.access(activity) {
                    it.optJSONObject("active")?.optString("token") == call.argument<String>("token") && it.optString("owner") == owner
                })
                else -> result.notImplemented()
            }
        } catch (_: Exception) {
            result.error("push_state_unavailable", null, null)
        }
    }
}
