package codes.julian.cantinarr

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import org.unifiedpush.android.connector.data.PushMessage

class UnifiedPushMessageTest {
    @Test
    fun onlySuccessfullyDecryptedMessagesReachTheDecoder() {
        val bytes = """{"kind":"proof"}""".toByteArray()
        assertNull(PushMessage(bytes, false).cleartext())
        assertEquals(bytes.toString(Charsets.UTF_8), PushMessage(bytes, true).cleartext())
    }

    @Test
    fun enforcesCleartextByteLimit() {
        assertNull(PushMessage(byteArrayOf(), true).cleartext())
        assertEquals(3993, PushMessage(ByteArray(3993), true).cleartext()?.length)
        assertNull(PushMessage(ByteArray(3994), true).cleartext())
    }
}
