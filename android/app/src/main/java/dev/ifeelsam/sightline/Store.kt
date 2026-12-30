package dev.ifeelsam.sightline

import android.content.Context
import android.os.Build
import android.provider.Settings
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import android.util.Log
import java.security.GeneralSecurityException
import java.security.KeyStore
import java.security.SecureRandom
import java.util.UUID
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

/** The hub to use over Wi-Fi. [id] is empty until an address typed by hand has answered. */
data class SavedHub(val id: String, val name: String, val host: String, val port: Int)

/** What the app remembers. Pairing tokens are encrypted with a key that never leaves the phone. */
class Store(context: Context) {
    private val prefs = context.getSharedPreferences("sightline", Context.MODE_PRIVATE)

    val deviceId: String = prefs.getString("device_id", null) ?: UUID.randomUUID().toString().also { put("device_id", it) }

    var name: String
        get() = prefs.getString("name", null) ?: fallbackName
        set(v) = put("name", v)

    private val fallbackName = Settings.Global.getString(context.contentResolver, Settings.Global.DEVICE_NAME) ?: Build.MODEL

    var settings: String?
        get() = prefs.getString("settings", null)
        set(v) = put("settings", v)

    /** Files still to be copied to the hub, see Outbox. */
    var outbox: String?
        get() = prefs.getString("outbox", null)
        set(v) = put("outbox", v)

    var keepAfterUpload: Boolean
        get() = prefs.getBoolean("keep_after_upload", true)
        set(v) = prefs.edit().putBoolean("keep_after_upload", v).apply()

    /** Lower the quality of the stream when the phone gets hot. */
    var easeWhenHot: Boolean
        get() = prefs.getBoolean("ease_when_hot", false)
        set(v) = prefs.edit().putBoolean("ease_when_hot", v).apply()

    /** Serve the web page from the phone itself. */
    var standalone: Boolean
        get() = prefs.getBoolean("standalone", false)
        set(v) = prefs.edit().putBoolean("standalone", v).apply()

    /** Unlocks the controls in standalone mode. */
    val webPin: String get() = prefs.getString("web_pin", null) ?: "%06d".format(SecureRandom().nextInt(1_000_000)).also { put("web_pin", it) }

    /** Signs the cookies of browsers that know the PIN. */
    val webSecret: ByteArray
        get() = Base64.decode(
            prefs.getString("web_secret", null)
                ?: Base64.encodeToString(ByteArray(32).also(SecureRandom()::nextBytes), Base64.NO_WRAP).also { put("web_secret", it) },
            Base64.NO_WRAP,
        )

    var hub: SavedHub?
        get() = prefs.getString("hub_host", null)?.let {
            SavedHub(prefs.getString("hub_id", "")!!, prefs.getString("hub_name", "")!!, it, prefs.getInt("hub_port", DEFAULT_PORT))
        }
        set(v) = prefs.edit().putString("hub_id", v?.id).putString("hub_name", v?.name).putString("hub_host", v?.host)
            .putInt("hub_port", v?.port ?: DEFAULT_PORT).apply()

    /** Whether some hub, over USB or Wi-Fi, has this phone as its camera. */
    val paired get() = prefs.all.keys.any { it.startsWith("token.") }

    fun token(hubId: String): String? {
        val saved = prefs.getString("token.$hubId", null) ?: return null
        return try {
            val b = Base64.decode(saved, Base64.NO_WRAP)
            val c = Cipher.getInstance(AES)
            c.init(Cipher.DECRYPT_MODE, key(), GCMParameterSpec(128, b, 0, IV))
            String(c.doFinal(b, IV, b.size - IV))
        } catch (e: GeneralSecurityException) {
            Log.w("Store", "cannot read the saved pairing; pair again", e) // e.g. restored onto another phone
            null
        }
    }

    fun setToken(hubId: String, token: String) {
        val c = Cipher.getInstance(AES)
        c.init(Cipher.ENCRYPT_MODE, key())
        put("token.$hubId", Base64.encodeToString(c.iv + c.doFinal(token.toByteArray()), Base64.NO_WRAP))
    }

    private fun key(): SecretKey {
        val store = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
        (store.getKey(KEY, null) as SecretKey?)?.let { return it }
        return KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore").run {
            init(
                KeyGenParameterSpec.Builder(KEY, KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
                    .setBlockModes(KeyProperties.BLOCK_MODE_GCM).setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE).build(),
            )
            generateKey()
        }
    }

    private fun put(key: String, value: String?) = prefs.edit().putString(key, value).apply()

    companion object {
        const val DEFAULT_PORT = 7701
        private const val KEY = "pairing"
        private const val AES = "AES/GCM/NoPadding"
        private const val IV = 12
    }
}
