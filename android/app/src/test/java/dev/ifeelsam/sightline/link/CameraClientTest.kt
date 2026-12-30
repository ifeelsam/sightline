package dev.ifeelsam.sightline.link

import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.DataInputStream
import java.io.DataOutputStream
import java.io.File
import java.net.InetAddress
import java.net.ServerSocket
import java.net.Socket
import java.net.SocketTimeoutException
import java.nio.ByteBuffer
import java.util.concurrent.CopyOnWriteArrayList

const val STREAMS = """{"type":"streams","video":{"codec":"h264","width":640,"height":360,"fps":30,"bitrate":1000000},"audio":null}"""

open class TestListener : CameraClient.Listener {
    val paths = CopyOnWriteArrayList<String>()
    val files = CopyOnWriteArrayList<Pair<String, String?>>()
    @Volatile var token: String? = null
    override fun onControl(cmd: JSONObject): String? = if (cmd.getString("cmd") == "set") null else "no"
    override fun onPath(kind: String, state: PathState, detail: String) { paths += "$kind $state $detail".trim() }
    override fun onHub(hub: CameraClient.Hub, path: String, token: String?) { token?.let { this.token = it } }
    override fun onNeedKeyframe() {}
    override fun onFile(file: CameraClient.Outgoing, error: String?) { files += file.name to error }
}

fun outgoing(f: File, sha256: String = "") = CameraClient.Outgoing(f.name, "recording", f.length(), sha256, f::inputStream)

fun waitFor(what: String, seconds: Int = 5, ok: () -> Boolean) {
    val end = System.nanoTime() + seconds * 1_000_000_000L
    while (!ok()) {
        if (System.nanoTime() > end) throw AssertionError("timed out waiting for $what")
        Thread.sleep(5)
    }
}

/** The hub's end of one path, driven by the test. */
private class HubEnd(private val socket: Socket) {
    private val input = DataInputStream(socket.getInputStream().buffered())
    private val out = DataOutputStream(socket.getOutputStream())
    val hello: JSONObject

    init {
        socket.soTimeout = 3000
        hello = JSONObject(String(next(Wire.HELLO)))
    }

    fun send(type: Int, json: String) = synchronized(out) {
        val b = json.toByteArray()
        out.writeByte(type); out.writeByte(0); out.writeShort(0); out.writeInt(b.size); out.write(b); out.flush()
    }

    fun welcome(role: String, resume: Long = 0, hub: String = "h1", token: String = "") =
        send(Wire.WELCOME, """{"proto":1,"hub":"Home","hub_id":"$hub","camera_id":"c","role":"$role","resume_from":$resume,"token":"$token"}""")

    fun role(role: String, resume: Long = 0) = send(Wire.CONTROL, """{"id":0,"cmd":"set_role","role":"$role","resume_from":$resume}""")

    /** Payload of the next message of one of [types]; answers nothing, skips pings. */
    fun next(vararg types: Int): ByteArray = any(*types).second

    fun any(vararg types: Int): Pair<Int, ByteArray> {
        while (true) {
            val t = input.readUnsignedByte()
            input.skipBytes(3)
            val p = ByteArray(input.readInt()).also(input::readFully)
            if (t in types) return t to p
        }
    }

    fun mediaSeq(): Long = ByteBuffer.wrap(next(Wire.MEDIA)).getLong(4)

    fun quiet(type: Int, ms: Int): Boolean {
        socket.soTimeout = ms
        val end = System.nanoTime() + ms * 1_000_000L
        try {
            while (System.nanoTime() < end) if (input.readUnsignedByte().also { input.skipBytes(3); input.skipBytes(input.readInt()) } == type) return false
        } catch (_: SocketTimeoutException) {
        } finally {
            socket.soTimeout = 3000
        }
        return true
    }

    fun close() = socket.close()
}

class CameraClientTest {
    private val usb = ServerSocket(0, 5, InetAddress.getLoopbackAddress())
    private val wifi = ServerSocket(0, 5, InetAddress.getLoopbackAddress())
    private val listener = TestListener()
    private val client = client(8 shl 20)

    private fun client(buffer: Int) =
        CameraClient(CameraClient.Identity("dev", "Phone", "android", "1"), listener, buffer).also { it.start() }

    private fun accept(s: ServerSocket): HubEnd { s.soTimeout = 3000; return HubEnd(s.accept()) }
    private fun CameraClient.usb() = setAddress(Wire.USB, "127.0.0.1", usb.localPort, null)
    private fun CameraClient.wifi(token: String? = "t") = setAddress(Wire.WIFI, "127.0.0.1", wifi.localPort, token)
    private fun CameraClient.frames(n: Int, size: Int = 100) = repeat(n) { publishFrame(Wire.VIDEO, it % 10 == 0, it * 1000L, ByteArray(size)) }

    @After fun tearDown() { client.stop(); usb.close(); wifi.close() }

    @Test fun describesTheStreamBeforeTheFirstKeyframe() {
        client.usb()
        val h = accept(usb)
        h.welcome("primary")
        client.publishConfig(Wire.VIDEO, byteArrayOf(1, 2), STREAMS)
        client.frames(3)
        assertEquals("streams", JSONObject(String(h.next(Wire.EVENT, Wire.MEDIA))).getString("type"))
        val config = h.next(Wire.MEDIA)
        assertEquals(Wire.CONFIG, config[1].toInt())
        assertEquals(2, config.size - Wire.MEDIA_HEADER)
        val key = h.next(Wire.MEDIA)
        assertEquals(listOf(Wire.FRAME, 1), listOf(key[1].toInt(), key[2].toInt()))
        assertEquals(2L, h.mediaSeq())
        // A new codec mid-stream: again described before its config.
        client.publishConfig(Wire.VIDEO, byteArrayOf(3), STREAMS.replace("h264", "h265"))
        assertEquals(3L, h.mediaSeq())
        assertTrue(String(h.next(Wire.EVENT)).contains("h265"))
        assertEquals(4L, h.mediaSeq())
    }

    @Test fun switchingPathsLosesNothing() {
        client.usb()
        val a = accept(usb).also { it.welcome("primary") }
        client.wifi()
        val b = accept(wifi).also { it.welcome("standby") }
        client.publishConfig(Wire.VIDEO, byteArrayOf(1), STREAMS)
        client.frames(50)
        while (a.mediaSeq() < 20) Unit
        assertTrue("standby is silent", b.quiet(Wire.MEDIA, 300))
        a.close()
        b.role("primary", 21)
        assertEquals("configs first", 0L, b.mediaSeq())
        for (s in 21L..50L) assertEquals(s, b.mediaSeq())
        client.frames(1)
        assertEquals(51L, b.mediaSeq())
    }

    @Test fun returnsToThePathTheHubStillCallsPrimary() {
        client.publishConfig(Wire.VIDEO, byteArrayOf(1), STREAMS)
        client.usb()
        val a = accept(usb).also { it.welcome("primary") }
        waitFor("USB") { "usb-adb ACTIVE" in listener.paths }
        client.wifi()
        val b = accept(wifi).also { it.welcome("primary") }
        waitFor("Wi-Fi") { "wifi ACTIVE" in listener.paths }
        client.frames(5)
        b.role("standby")
        assertEquals(0L, a.mediaSeq())
        for (s in 1L..5L) assertEquals(s, a.mediaSeq())
    }

    @Test fun sayingSoWhenTheBufferNoLongerHasWhatTheHubNeeds() {
        val small = client(2000)
        small.publishConfig(Wire.VIDEO, byteArrayOf(1), STREAMS)
        small.frames(100) // seq 1..100, keeps about 20
        small.usb()
        val h = accept(usb).also { it.welcome("primary", 5) }
        assertEquals("discontinuity", JSONObject(String(h.next(Wire.EVENT))).getString("type"))
        assertEquals(0L, h.mediaSeq())
        assertEquals("newest keyframe", 91L, h.mediaSeq())
        small.stop()
    }

    @Test fun asksForThePinOnceInsteadOfHammeringTheHub() {
        client.wifi(token = "old")
        accept(wifi).let { assertEquals("old", it.hello.getString("token")); it.send(Wire.BYE, """{"reason":"pairing required: enter the hub PIN in the app"}""") }
        waitFor("PIN request") { listener.paths.last() == "wifi NEEDS_PIN enter the hub PIN in the app" }
        wifi.soTimeout = 1200
        assertNull("retried without a PIN", runCatching { wifi.accept() }.getOrNull())
        client.setPin("4321")
        val h = accept(wifi)
        assertEquals("4321", h.hello.getString("pin"))
        assertFalse(h.hello.has("token"))
        h.welcome("primary", token = "new")
        waitFor("token") { listener.token == "new" }
        h.close()
        assertEquals("new", accept(wifi).hello.getString("token"))
    }

    @Test fun staysWithOneHub() {
        client.wifi()
        val b = accept(wifi).also { it.welcome("primary", hub = "other") }
        waitFor("Wi-Fi") { "wifi ACTIVE" in listener.paths }
        client.usb()
        accept(usb).welcome("primary", hub = "mine")
        waitFor("USB") { "usb-adb ACTIVE" in listener.paths }
        accept(wifi).welcome("primary", hub = "other")
        waitFor("Wi-Fi refused") { listener.paths.last() == "wifi OTHER_HUB connected to another hub" }
        b.close()
    }

    @Test fun answersCommands() {
        client.usb()
        val h = accept(usb).also { it.welcome("primary") }
        client.setState(JSONObject().put("zoom", 2))
        assertEquals("state", JSONObject(String(h.next(Wire.EVENT))).getString("type"))
        h.send(Wire.CONTROL, """{"id":7,"cmd":"set","zoom":2}""")
        JSONObject(String(h.next(Wire.EVENT))).let { assertEquals(7, it.getInt("id")); assertTrue(it.getBoolean("ok")) }
        h.send(Wire.CONTROL, """{"id":8,"cmd":"dance"}""")
        JSONObject(String(h.next(Wire.EVENT))).let { assertFalse(it.getBoolean("ok")); assertEquals("no", it.getString("error")) }
    }

    @Test fun uploadsResumeAfterAPathSwitch() {
        val f = File.createTempFile("rec", ".mp4").apply { deleteOnExit(); writeBytes(ByteArray(200_000) { it.toByte() }) }
        client.usb()
        val a = accept(usb).also { it.welcome("primary") }
        client.wifi()
        val b = accept(wifi).also { it.welcome("standby") }
        client.sendFile(outgoing(f))
        val offer = JSONObject(String(a.next(Wire.FILE_OFFER)))
        assertEquals(200_000, offer.getInt("size"))
        a.send(Wire.FILE_ACCEPT, """{"file_id":${offer.getInt("file_id")},"offset":0}""")
        a.next(Wire.FILE_CHUNK)
        a.close()
        b.role("primary")
        val again = JSONObject(String(b.next(Wire.FILE_OFFER))).getInt("file_id")
        b.send(Wire.FILE_ACCEPT, """{"file_id":$again,"offset":65536}""")
        var at = 65536
        while (true) {
            val (type, p) = b.any(Wire.FILE_CHUNK, Wire.FILE_DONE)
            if (type == Wire.FILE_DONE) break
            assertEquals(at.toLong(), ByteBuffer.wrap(p).getLong(4))
            assertEquals(at.toByte(), p[Wire.CHUNK_HEADER])
            at += p.size - Wire.CHUNK_HEADER
        }
        assertEquals(200_000, at)
        b.send(Wire.FILE_ACK, """{"file_id":$again,"ok":true}""")
        waitFor("done") { listener.files == listOf(f.name to null) }
    }
}
