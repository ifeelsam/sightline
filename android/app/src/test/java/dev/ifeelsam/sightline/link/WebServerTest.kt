package dev.ifeelsam.sightline.link

import org.json.JSONArray
import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import java.io.DataInputStream
import java.io.File
import java.net.InetAddress
import java.net.Socket

class WebServerTest {
    private val file = File.createTempFile("sightline", ".mp4").apply { writeBytes(ByteArray(1000) { it.toByte() }) }
    private val done = ArrayList<String>()
    private val client = CameraClient(CameraClient.Identity("d", "Phone", "android", "1"), TestListener())
    private var letIn = true
    private val site = object : WebServer.Site {
        override val name = "Phone"
        override val version = "1"
        override val cameraId = "phone"
        override fun page(name: String) = if (name == "index.html") "<html>".byteInputStream() else null
        override fun control(cmd: JSONObject) = if (cmd.getString("cmd") == "bad") "No such thing" else null.also { done += cmd.getString("cmd") }
        override fun items() = listOf(WebServer.Item("a.mp4", file.length(), 0, false, file::inputStream, file::delete))
        override fun allowed(local: InetAddress) = letIn
        override fun onTrouble(why: String?) = Unit
    }
    private val web = WebServer(0, "123456", ByteArray(32), client, site)

    @Before fun start() { web.start(); waitFor("the server") { web.boundPort > 0 } }

    @After fun stop() { web.stop(); file.delete() }

    private class Answer(val code: Int, val head: String, val body: ByteArray) {
        val json get() = JSONObject(String(body))
    }

    private fun ask(line: String, body: String = "", vararg headers: String): Answer = Socket("127.0.0.1", web.boundPort).use { s ->
        s.soTimeout = 3000
        val text = (listOf("$line HTTP/1.1", "Host: phone", "Content-Length: ${body.length}") + headers).joinToString("\r\n") + "\r\n\r\n" + body
        s.getOutputStream().write(text.toByteArray())
        val all = s.getInputStream().readBytes()
        val head = String(all, Charsets.ISO_8859_1).substringBefore("\r\n\r\n")
        Answer(head.split(' ')[1].toInt(), head, all.copyOfRange(head.length + 4, all.size))
    }

    private fun login() = Regex("sightline_session=[^;]+").find(ask("POST /api/login", """{"pin":"123456"}""").head)!!.value

    @Test fun changingAnythingNeedsThePin() {
        for (line in listOf("POST /api/cameras/phone/control", "POST /api/cameras/phone/record", "POST /api/cameras/phone/snapshot", "DELETE /api/recordings/a.mp4", "GET /api/pairings")) {
            assertEquals(line, 401, ask(line, """{"cmd":"set"}""").code)
            assertEquals(line, 401, ask(line, """{"cmd":"set"}""", "Cookie: sightline_session=99999999999.00").code)
        }
        assertTrue(done.isEmpty() && file.exists())
        val cookie = "Cookie: x=1; ${login()}"
        assertTrue(ask("GET /api/info", "", cookie).json.getBoolean("authed"))
        assertEquals(200, ask("POST /api/cameras/phone/control", """{"cmd":"set"}""", cookie).code)
        assertEquals("No such thing", ask("POST /api/cameras/phone/control", """{"cmd":"bad"}""", cookie).json.getString("error"))
        assertEquals(200, ask("POST /api/cameras/phone/record", """{"action":"start","where":"phone"}""", cookie).code)
        assertEquals(409, ask("POST /api/cameras/phone/record", """{"action":"start","where":"hub"}""", cookie).code)
        assertEquals(400, ask("POST /api/cameras/phone/control", "nonsense", cookie).code)
        assertEquals(listOf("set", "record_start"), done)
        assertEquals(200, ask("DELETE /api/recordings/a.mp4", "", cookie).code)
        assertFalse(file.exists())
    }

    @Test fun guessingThePinIsStopped() {
        repeat(5) { assertEquals(401, ask("POST /api/login", """{"pin":"000000"}""").code) }
        assertEquals(429, ask("POST /api/login", """{"pin":"123456"}""").code)
        var now = 1_000_000L
        val lock = PinLock("1", ByteArray(8)) { now }
        repeat(6) { lock.check("a", "2") }
        assertNull(lock.check("b", "1"))
        assertEquals(429, lock.check("a", "1")!!.first)
        now += 5 * 60_000
        assertNull(lock.check("a", "1"))
        val cookie = lock.issue()
        assertTrue(lock.valid(cookie))
        assertFalse(PinLock("2", ByteArray(8)) { now }.valid(cookie))
        now += 31L * 86400_000
        assertFalse(lock.valid(cookie))
    }

    @Test fun pagesAndFiles() {
        assertEquals("<html>", String(ask("GET /view/phone?clean=1").body))
        for (bad in listOf("/../secret.js", "/%2e%2e/a.js", "/missing.js", "/files/b.mp4", "/files/..%2fa.mp4", "/%zz")) assertTrue(bad, ask("GET $bad").code in listOf(400, 404))
        assertEquals("a.mp4", JSONArray(String(ask("GET /api/recordings").body)).getJSONObject(0).getString("path"))
        assertArrayEquals(file.readBytes(), ask("GET /files/a.mp4?download=1").body)
        val part = ask("GET /files/a.mp4", "", "Range: bytes=10-19")
        assertEquals(206, part.code)
        assertTrue("Content-Range: bytes 10-19/1000" in part.head)
        assertArrayEquals(file.readBytes().copyOfRange(10, 20), part.body)
        assertEquals(990L to 999L, WebServer.range("bytes=-10", 1000))
        assertEquals(5L to 999L, WebServer.range("bytes=5-", 1000))
        assertNull(WebServer.range("bytes=1000-", 1000))
        assertNull(WebServer.range("bytes=-", 1000))
        letIn = false
        assertTrue(runCatching { ask("GET /") }.isFailure)
    }

    private inner class Browser(vararg headers: String) {
        val socket = Socket("127.0.0.1", web.boundPort).apply { soTimeout = 3000 }
        val input = DataInputStream(socket.getInputStream().buffered())
        val head: String

        init {
            val lines = listOf("GET /ws/stream/phone HTTP/1.1", "Host: phone:7702", "Upgrade: websocket", "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==") + headers
            socket.getOutputStream().write((lines.joinToString("\r\n") + "\r\n\r\n").toByteArray())
            head = generateSequence { @Suppress("DEPRECATION") input.readLine() }.takeWhile { it.isNotEmpty() }.joinToString("\n")
        }

        /** The next message that is not a ping or statistics: JSON type, or the binary data. */
        fun next(): Any {
            while (true) {
                val op = input.readUnsignedByte() and 0xf
                val n = when (val short = input.readUnsignedByte()) { 126 -> input.readUnsignedShort(); 127 -> input.readLong().toInt(); else -> short }
                val data = ByteArray(n).also(input::readFully)
                if (op == 2) return data
                if (op == 1) JSONObject(String(data)).let { if (it.getString("type") != "stats") return it }
            }
        }
    }

    private val config = byteArrayOf(0, 0, 0, 1, 0x67, 0x64, 0, 0x28, 0xac.toByte(), 0xd9.toByte(), 0x40, 0x78, 0x02, 0x27, 0xe5.toByte(), 0xc0.toByte(), 0x44, 0, 0, 3, 0, 4, 0, 0, 3, 0, 0xf0.toByte(), 0x3c, 0x60, 0xc6.toByte(), 0x58, 0, 0, 0, 1, 0x68, 0xeb.toByte(), 0xe3.toByte(), 0xcb.toByte(), 0x22, 0xc0.toByte())

    private fun frame(key: Boolean, pts: Long, size: Int = 100) = client.publishFrame(Wire.VIDEO, key, pts, ByteArray(size) { 7 })

    @Test fun aBrowserSeesTheStream() {
        client.setState(JSONObject().put("zoom", 1))
        client.publishConfig(Wire.VIDEO, config, STREAMS)
        frame(true, 1)
        frame(false, 2)
        val b = Browser("Origin: http://phone:7702")
        assertTrue(b.head, "Sec-WebSocket-Accept: s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" in b.head)
        val camera = (b.next() as JSONObject).getJSONObject("camera")
        assertEquals(1, camera.getJSONObject("state").getInt("zoom"))
        val init = b.next() as JSONObject
        assertEquals("avc1.640028", init.getJSONObject("video").getString("codec"))
        assertFalse(init.has("audio"))
        assertArrayEquals(byteArrayOf(0, 1, 0, 0, 0, 0, 0, 0, 0, 1) + config + ByteArray(100) { 7 }, b.next() as ByteArray)
        assertEquals(110, (b.next() as ByteArray).size)
        client.setState(JSONObject().put("zoom", 2))
        assertEquals("state", (b.next() as JSONObject).getString("type"))
        client.publishConfig(Wire.VIDEO, config, STREAMS) // the encoder restarted
        frame(true, 3)
        assertEquals("init", (b.next() as JSONObject).getString("type"))
        b.socket.close()
        waitFor("the viewer to go") { frame(false, 4); JSONArray(String(ask("GET /api/cameras").body)).getJSONObject(0).getInt("viewers") == 0 }
    }

    @Test fun otherWebSitesCannotWatch() {
        assertTrue("403" in Browser("Origin: http://evil.example").head)
        assertTrue("101" in Browser().head)
    }

    @Test fun aSlowViewerSkipsToTheNewestPicture() {
        client.publishConfig(Wire.VIDEO, config, STREAMS)
        val v = client.Viewer()
        frame(true, 0)
        assertEquals(Wire.CONFIG, (v.next(0) as MediaUnit).kind)
        assertEquals(0L, (v.next(0) as MediaUnit).pts)
        assertNull(v.next(0))
        for (i in 1L..400) frame(i % 50 == 0L, i)
        assertEquals(Wire.CONFIG, (v.next(0) as MediaUnit).kind)
        assertEquals(400L, (v.next(0) as MediaUnit).pts)
        assertNull(v.next(0))
    }
}
