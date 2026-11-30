package codes.julian.cantinarr

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.AtomicFile
import org.json.JSONObject
import java.io.File
import java.security.KeyStore
import java.security.SecureRandom
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

/** Native services run before Flutter. This file is atomic, Keystore-sealed
 * and excluded from backups; it never contains a Cantinarr login credential. */
internal object PushState {
    private const val ALIAS = "cantinarr.push.registrations.v1"
    private fun key(): SecretKey {
        val keys = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
        (keys.getKey(ALIAS, null) as? SecretKey)?.let { return it }
        return KeyGenerator.getInstance("AES", "AndroidKeyStore").run {
            init(KeyGenParameterSpec.Builder(ALIAS, KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE).build())
            generateKey()
        }
    }

    @Synchronized
    fun <T> access(context: Context, write: Boolean = false, action: (JSONObject) -> T): T {
        val file = AtomicFile(File(context.noBackupFilesDir, "push-state.v1"))
        val state = if (!file.baseFile.exists()) JSONObject() else {
            val bytes = file.readFully()
            require(bytes.size > 12)
            val cipher = Cipher.getInstance("AES/GCM/NoPadding")
            cipher.init(Cipher.DECRYPT_MODE, key(), GCMParameterSpec(128, bytes.copyOfRange(0, 12)))
            JSONObject(cipher.doFinal(bytes, 12, bytes.size - 12).toString(Charsets.UTF_8))
        }
        val result = action(state)
        if (write) {
            val cipher = Cipher.getInstance("AES/GCM/NoPadding")
            cipher.init(Cipher.ENCRYPT_MODE, key())
            val bytes = cipher.doFinal(state.toString().toByteArray(Charsets.UTF_8))
            val stream = file.startWrite()
            try {
                stream.write(cipher.iv)
                stream.write(bytes)
                file.finishWrite(stream)
            } catch (e: Exception) {
                file.failWrite(stream)
                throw e
            }
        }
        return result
    }

    fun random(bytes: Int): String = ByteArray(bytes).also { SecureRandom().nextBytes(it) }
        .joinToString("") { "%02x".format(it) }

    fun binding(state: JSONObject, id: String): JSONObject? =
        listOf("active", "candidate").mapNotNull { state.optJSONObject(it) }
            .firstOrNull { id.isNotEmpty() && it.optString("id") == id }

    fun retire(state: JSONObject, slot: String): JSONObject? {
        val binding = state.remove(slot) as? JSONObject ?: return null
        if (binding.has("retirement")) {
            val queue = state.optJSONObject("cleanup") ?: JSONObject().also { state.put("cleanup", it) }
            queue.put(binding.getString("id"), JSONObject()
                .put("server", binding.getString("server"))
                .put("key", binding.getString("retirement"))
                .put("until", System.currentTimeMillis() + 30L * 86400000))
        }
        return binding
    }
}
