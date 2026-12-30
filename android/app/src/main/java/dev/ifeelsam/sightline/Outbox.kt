package dev.ifeelsam.sightline

import android.net.Uri
import android.util.Log
import dev.ifeelsam.sightline.link.CameraClient
import org.json.JSONArray
import org.json.JSONObject
import java.security.MessageDigest
import java.util.concurrent.Executors

/**
 * Finishes recordings and copies them to the hub. The list of files still to
 * send survives restarts. All work happens on one background thread, one file
 * after the other.
 */
class Outbox(private val library: Library, private val store: Store, private val client: CameraClient, private val onChange: () -> Unit) {
    private val worker = Executors.newSingleThreadExecutor { Thread(it, "files").apply { priority = Thread.MIN_PRIORITY } }

    /** Uri to name, size, kind and checksum. Guarded by this. */
    private val waiting = LinkedHashMap<String, JSONObject>()

    val count get() = synchronized(this) { waiting.size }

    fun start() = worker.execute {
        val saved = runCatching { JSONArray(store.outbox ?: "[]") }.getOrDefault(JSONArray())
        for (i in 0 until saved.length()) saved.getJSONObject(i).let { synchronized(this) { waiting[it.getString("uri")] = it }; send(it) }
        for (part in library.unfinished()) finish(part, upload = store.paired)
        onChange()
    }

    /** Puts a stopped recording in the gallery and sends it if asked. */
    fun recorded(part: java.io.File, upload: Boolean) = worker.execute { finish(part, upload) }

    fun photo(jpeg: ByteArray, upload: Boolean) = worker.execute {
        try {
            library.savePhoto(jpeg).let { if (upload) add(it) }
        } catch (e: Exception) { // storage throws many kinds
            Log.e(TAG, "cannot save the photo", e)
        }
    }

    private fun finish(part: java.io.File, upload: Boolean) {
        try {
            library.publish(part).let { if (upload) add(it) }
        } catch (e: Exception) {
            Log.e(TAG, "cannot finish ${part.name}; will try again at the next start", e)
        }
    }

    private fun add(item: Library.Item) {
        val digest = MessageDigest.getInstance("SHA-256")
        library.open(item.uri).use { input ->
            val b = ByteArray(1 shl 20)
            while (true) { val n = input.read(b); if (n < 0) break; digest.update(b, 0, n) }
        }
        val entry = JSONObject().put("uri", item.uri.toString()).put("name", item.name).put("size", item.size)
            .put("kind", if (item.photo) "snapshot" else "recording").put("sha256", digest.digest().joinToString("") { "%02x".format(it) })
        synchronized(this) { waiting[item.uri.toString()] = entry; save() }
        send(entry)
        onChange()
    }

    private fun send(e: JSONObject) {
        val uri = Uri.parse(e.getString("uri"))
        client.sendFile(CameraClient.Outgoing(e.getString("name"), e.getString("kind"), e.getLong("size"), e.getString("sha256")) { library.open(uri) })
    }

    /** The hub has the file, or it cannot be sent. */
    fun done(file: CameraClient.Outgoing, error: String?) {
        val uri = synchronized(this) { waiting.entries.firstOrNull { it.value.getString("name") == file.name }?.key } ?: return
        if (error != null) {
            Log.w(TAG, "${file.name} not sent: $error")
            // Still on the phone: keep it on the list for the next start. Deleted by the person: forget it.
            if (runCatching { library.open(Uri.parse(uri)).close() }.isSuccess) return
        } else if (!store.keepAfterUpload) {
            library.delete(Uri.parse(uri))
        }
        synchronized(this) { waiting.remove(uri); save() }
        onChange()
    }

    private fun save() { store.outbox = JSONArray(waiting.values).toString() }

    /** Lets what is running finish; an interrupted file is picked up at the next start. */
    fun stop() = worker.shutdown()

    private companion object {
        const val TAG = "Outbox"
    }
}
