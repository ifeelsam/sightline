package dev.ifeelsam.sightline.link

import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assume.assumeTrue
import org.junit.Test
import java.io.File
import java.net.ServerSocket
import java.net.Socket
import java.net.URI
import java.security.MessageDigest
import java.util.concurrent.CopyOnWriteArrayList
import kotlin.concurrent.thread

/** The app's protocol client against the real hub. Run with scripts/interop.sh. */
class HubInteropTest {
    private val api = "http://127.0.0.1:30080"

    /** A cable: a TCP relay that can be pulled. */
    private class Cable(private val to: Int) {
        private val server = ServerSocket(0)
        private val open = CopyOnWriteArrayList<Socket>()
        @Volatile var plugged = true
        val port get() = server.localPort

        init {
            thread(isDaemon = true) {
                while (true) {
                    val a = server.accept()
                    if (!plugged) { a.close(); continue }
                    val b = Socket("127.0.0.1", to)
                    open += listOf(a, b)
                    for ((x, y) in listOf(a to b, b to a)) thread(isDaemon = true) {
                        runCatching { x.getInputStream().copyTo(y.getOutputStream()) }
                        a.close(); b.close()
                    }
                }
            }
        }

        fun pull() { plugged = false; open.forEach { it.close() }; open.clear() }
    }

    private fun camera(): JSONObject? =
        JSONArray(URI("$api/api/cameras").toURL().readText()).let { if (it.length() > 0) it.getJSONObject(0) else null }

    private fun paths(): String = camera()?.optJSONArray("paths")?.let { a ->
        (0 until a.length()).map { a.getJSONObject(it) }.sortedBy { it.getString("kind") }
            .joinToString { it.getString("kind") + if (it.getBoolean("primary")) "*" else "" }
    } ?: ""

    private fun post(path: String, body: String): String = (URI(api + path).toURL().openConnection() as java.net.HttpURLConnection).run {
        requestMethod = "POST"
        doOutput = true
        outputStream.write(body.toByteArray())
        (if (responseCode < 400) inputStream else errorStream).readBytes().decodeToString()
    }

    @Test fun streamsSwitchesPathsAndUploads() {
        val recordings = System.getenv("SIGHTLINE_INTEROP_RECORDINGS")
        assumeTrue("needs a running hub", recordings != null)
        val listener = TestListener()
        val c = CameraClient(CameraClient.Identity("interop", "Interop", "android", "1"), listener)
        val usb = Cable(30701)
        c.setCaps(JSONObject().put("cameras", JSONArray()))
        c.setState(JSONObject().put("zoom", 1))
        c.start()
        c.setAddress(Wire.USB, "127.0.0.1", usb.port, null)
        waitFor("pairing over USB") { listener.token != null }
        c.setAddress(Wire.WIFI, "127.0.0.1", 30701, listener.token)
        waitFor("both paths") { paths() == "usb-adb*, wifi" }

        c.publishConfig(Wire.VIDEO, byteArrayOf(0, 0, 0, 1, 0x67, 0x64, 0, 0x28, 0xac.toByte(), 0, 0, 0, 1, 0x68, 0xee.toByte()), STREAMS)
        var run = true
        val camera = thread {
            var n = 0L
            while (run) {
                c.publishFrame(Wire.VIDEO, n % 30 == 0L, n * 10_000, ByteArray(20_000) { 1 }.also { it[2] = 0; it[0] = 0; it[1] = 0; it[3] = 1; it[4] = if (n % 30 == 0L) 0x65 else 0x41 })
                n++
                Thread.sleep(10)
            }
        }
        waitFor("video") { camera()!!.getDouble("fps") > 50 }
        val gen = camera()!!.getJSONObject("streams").getInt("gen")
        assertEquals(true, JSONObject(post("/api/cameras/default/control", """{"cmd":"set","zoom":2}""")).getBoolean("ok"))

        val file = File.createTempFile("interop", ".mp4").apply { deleteOnExit(); writeBytes(ByteArray(40_000_000) { (it * 31 shr 3).toByte() }) }
        val sha = MessageDigest.getInstance("SHA-256").digest(file.readBytes()).joinToString("") { "%02x".format(it) }
        c.sendFile(file, "recording", sha)
        val folder = File(recordings!!, camera()!!.getString("id"))
        waitFor("part of the upload") { File(folder, file.name + ".part").length() > 1_000_000 }
        usb.pull()
        waitFor("Wi-Fi to take over") { paths() == "wifi*" }
        waitFor("upload", 20) { listener.files.isNotEmpty() }
        assertEquals(null, listener.files.single().second)
        assertArrayEquals(file.readBytes(), File(folder, file.name).readBytes())

        usb.plugged = true
        waitFor("back to USB") { paths() == "usb-adb*, wifi" }
        waitFor("video") { camera()!!.getDouble("fps") > 50 }
        assertEquals("no gap in the stream", gen, camera()!!.getJSONObject("streams").getInt("gen"))
        run = false
        camera.join()
        c.stop()
        waitFor("goodbye") { !camera()!!.getBoolean("online") }
    }
}
