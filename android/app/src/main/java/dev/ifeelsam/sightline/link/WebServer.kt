package dev.ifeelsam.sightline.link

import dev.ifeelsam.sightline.media.Mp4
import org.json.JSONArray
import org.json.JSONException
import org.json.JSONObject
import java.io.BufferedInputStream
import java.io.BufferedOutputStream
import java.io.ByteArrayOutputStream
import java.io.DataInputStream
import java.io.FileInputStream
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.net.InetSocketAddress
import java.net.ServerSocket
import java.net.Socket
import java.net.URLDecoder
import java.nio.ByteBuffer
import java.security.MessageDigest
import java.time.Instant
import java.util.Base64
import java.util.concurrent.RejectedExecutionException
import java.util.concurrent.SynchronousQueue
import java.util.concurrent.ThreadPoolExecutor
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import javax.crypto.Mac
import javax.crypto.spec.SecretKeySpec
import kotlin.concurrent.thread

/**
 * Standalone mode: the hub's web page and the part of its API that makes sense
 * on a phone (see server/internal/web), so a browser needs no hub. As on the
 * hub, watching is open to the network and changing anything needs the PIN.
 */
class WebServer(private val port: Int, private val pin: String, secret: ByteArray, private val client: CameraClient, private val site: Site) {
    class Item(val name: String, val size: Long, val time: Long, val photo: Boolean, val open: () -> FileInputStream, val delete: () -> Boolean)

    interface Site {
        val name: String
        val version: String
        val cameraId: String

        /** A file of the web page, or null. */
        fun page(name: String): InputStream?
        fun control(cmd: JSONObject): String?
        fun items(): List<Item>

        /** Whether to answer a connection that came in on this address of the phone. */
        fun allowed(local: java.net.InetAddress): Boolean

        /** Why browsers cannot connect, or null. */
        fun onTrouble(why: String?)
    }

    private val lock = PinLock(pin, secret)
    private val viewers = AtomicInteger()
    private val workers = ThreadPoolExecutor(0, MAX_CONNECTIONS, 10, TimeUnit.SECONDS, SynchronousQueue()) { Thread(it, "web") }
    private val open = HashSet<Socket>()
    private var listener: ServerSocket? = null
    private var stopped = false

    fun start() { thread(name = "web-accept") { listen() } }

    fun stop() = synchronized(open) {
        stopped = true
        runCatching { listener?.close() }
        open.forEach { runCatching { it.close() } }
        workers.shutdown()
    }

    /** For tests, which ask for port 0. */
    val boundPort get() = synchronized(open) { listener?.localPort ?: 0 }

    private fun listen() {
        while (true) {
            try {
                val l = ServerSocket()
                synchronized(open) { if (stopped) return l.close(); listener = l }
                l.reuseAddress = true
                l.bind(InetSocketAddress(port))
                site.onTrouble(null)
                while (true) admit(l.accept())
            } catch (e: IOException) {
                if (synchronized(open) { runCatching { listener?.close() }; stopped }) return
                site.onTrouble("Browsers cannot connect: port $port is used by another app")
                Thread.sleep(RETRY_MS)
            }
        }
    }

    private fun admit(s: Socket) {
        synchronized(open) { if (stopped || !site.allowed(s.localAddress)) return s.close(); open += s }
        try {
            workers.execute {
                try {
                    s.use(::serve)
                } catch (_: IOException) { // the browser went away
                } finally {
                    synchronized(open) { open -= s }
                }
            }
        } catch (_: RejectedExecutionException) {
            synchronized(open) { open -= s }
            s.close()
        }
    }

    // ---- HTTP: one request per connection ----

    private class Request(val method: String, val path: String, val query: String, val headers: Map<String, String>, val body: ByteArray, val from: String)

    private class Failure(val code: Int, message: String) : Exception(message)

    private fun serve(s: Socket) {
        s.soTimeout = REQUEST_MS
        s.tcpNoDelay = true
        val input = BufferedInputStream(s.getInputStream())
        val out = BufferedOutputStream(s.getOutputStream(), 64 shl 10)
        try {
            val r = read(input, s) ?: return
            if (r.path.startsWith("/ws/stream/")) watch(r, s, input, out) else answer(r, out)
        } catch (e: Failure) {
            json(out, e.code, JSONObject().put("error", e.message))
        } catch (_: JSONException) {
            json(out, 400, JSONObject().put("error", "The app did not understand that"))
        }
    }

    private fun read(input: InputStream, s: Socket): Request? {
        val head = ByteArrayOutputStream()
        fun line(): String {
            head.reset()
            while (true) {
                val b = input.read()
                if (b < 0) throw IOException("closed")
                if (b == '\n'.code) return head.toString("ISO-8859-1").trimEnd('\r')
                if (head.size() >= MAX_LINE) throw Failure(431, "request too large")
                head.write(b)
            }
        }
        val first = line().split(' ')
        if (first.size != 3) return null
        val headers = HashMap<String, String>()
        while (true) {
            val h = line()
            if (h.isEmpty()) break
            if (headers.size >= 100) throw Failure(431, "request too large")
            headers[h.substringBefore(':').trim().lowercase()] = h.substringAfter(':', "").trim()
        }
        val size = headers["content-length"]?.let { it.toIntOrNull() ?: throw Failure(400, "bad request") } ?: 0
        if (size !in 0..MAX_BODY) throw Failure(413, "request too large")
        val body = ByteArray(size).also { DataInputStream(input).readFully(it) }
        val path = try {
            URLDecoder.decode(first[1].substringBefore('?').replace("+", "%2B"), "UTF-8")
        } catch (_: IllegalArgumentException) {
            throw Failure(400, "bad request")
        }
        return Request(first[0], path, first[1].substringAfter('?', ""), headers, body, s.inetAddress.hostAddress ?: "")
    }

    private fun authed(r: Request) = lock.valid(r.headers["cookie"].orEmpty().split(';').map(String::trim).firstOrNull { it.startsWith("$COOKIE=") }?.substringAfter('=').orEmpty())

    private fun needPin(r: Request) { if (!authed(r)) throw Failure(401, "enter the PIN to change settings") }

    private fun answer(r: Request, out: OutputStream) {
        val ok = JSONObject().put("ok", true)
        val parts = r.path.trim('/').split('/')
        val route = r.method + " " + r.path
        when {
            route == "GET /api/info" -> json(out, 200, JSONObject().put("name", site.name).put("version", site.version)
                .put("authed", authed(r)).put("pin_required", true).put("rtsp_port", 0).put("standalone", true))
            route == "GET /api/cameras" -> json(out, 200, JSONArray().put(camera()))
            route == "POST /api/login" -> {
                lock.check(r.from, JSONObject(String(r.body)).optString("pin"))?.let { (code, why) -> throw Failure(code, why) }
                json(out, 200, ok, "Set-Cookie: $COOKIE=${lock.issue()}; Path=/; Max-Age=${PinLock.DAYS * 86400}; HttpOnly; SameSite=Strict")
            }
            route == "POST /api/logout" -> json(out, 200, ok, "Set-Cookie: $COOKIE=; Path=/; Max-Age=0")
            route == "GET /api/pairings" -> { needPin(r); json(out, 200, JSONArray()) }
            r.method == "POST" && parts.size == 4 && r.path.startsWith("/api/cameras/") -> {
                needPin(r)
                if (!known(parts[2])) throw Failure(404, "no such camera")
                command(parts[3], r)
                json(out, 200, ok)
            }
            route == "GET /api/recordings" -> json(out, 200, JSONArray(site.items().map {
                JSONObject().put("camera", site.name).put("name", it.name).put("path", it.name).put("kind", if (it.photo) "snapshot" else "recording")
                    .put("source", "phone").put("size", it.size).put("time", Instant.ofEpochMilli(it.time).toString())
            }))
            r.method == "DELETE" && r.path.startsWith("/api/recordings/") -> {
                needPin(r)
                if (!item(r.path.removePrefix("/api/recordings/")).delete()) throw Failure(404, "no such file")
                json(out, 200, ok)
            }
            r.method == "GET" && r.path.startsWith("/files/") -> file(r, item(r.path.removePrefix("/files/")), out)
            r.method == "GET" -> page(if (r.path == "/" || r.path.startsWith("/view/")) "index.html" else r.path.drop(1), out)
            else -> throw Failure(404, "not found")
        }
    }

    private fun known(id: String) = id == site.cameraId || id == "default"

    private fun item(name: String) = site.items().firstOrNull { it.name == name } ?: throw Failure(404, "no such file")

    private fun command(what: String, r: Request) {
        val body = if (r.body.isEmpty()) JSONObject() else JSONObject(String(r.body))
        val cmd = when (what) {
            "control" -> body
            "snapshot" -> JSONObject().put("cmd", "snapshot")
            "record" -> when {
                body.optString("where") != "phone" -> throw Failure(409, "There is no homelab here. Record on the phone instead")
                body.optString("action") == "start" -> JSONObject().put("cmd", "record_start").put("quality", body.optString("quality", "high"))
                else -> JSONObject().put("cmd", "record_stop")
            }
            else -> throw Failure(404, "not found")
        }
        site.control(cmd)?.let { throw Failure(502, it) }
    }

    private fun camera(): JSONObject {
        fun part(event: String?, key: String) = event?.let { JSONObject(it).opt(key) } ?: JSONObject.NULL
        val (caps, state) = client.described()
        return JSONObject().put("id", site.cameraId).put("name", site.name).put("platform", "android").put("online", true).put("path", "wifi")
            .put("caps", part(caps, "caps")).put("state", part(state, "state")).put("viewers", viewers.get()).put("controllable", true)
    }

    private fun page(name: String, out: OutputStream) {
        val type = TYPES[name.substringAfterLast('.')]
        val data = (if (type != null && '/' !in name) site.page(name) else null)?.use { it.readBytes() } ?: throw Failure(404, "not found")
        head(out, 200, type!!, data.size.toLong(), "Cache-Control: no-cache")
        out.write(data)
        out.flush()
    }

    private fun file(r: Request, f: Item, out: OutputStream) = try {
        f.open().use { input ->
            val size = input.channel.size()
            val range = r.headers["range"]
            val (from, to) = range(range, size) ?: throw Failure(416, "no such part")
            val extra = arrayListOf("Accept-Ranges: bytes")
            if (range != null) extra += "Content-Range: bytes $from-$to/$size"
            if (r.query.split('&').contains("download=1")) extra += "Content-Disposition: attachment; filename=\"${f.name}\""
            head(out, if (range != null) 206 else 200, if (f.photo) "image/jpeg" else "video/mp4", to - from + 1, *extra.toTypedArray())
            input.channel.position(from)
            val b = ByteArray(64 shl 10)
            var left = to - from + 1
            while (left > 0) {
                val n = input.read(b, 0, minOf(left, b.size.toLong()).toInt())
                if (n < 0) throw IOException("the file got shorter")
                out.write(b, 0, n)
                left -= n
            }
            out.flush()
        }
    } catch (_: java.io.FileNotFoundException) {
        throw Failure(404, "no such file")
    }

    private fun json(out: OutputStream, code: Int, body: Any, vararg extra: String) {
        val b = body.toString().toByteArray()
        head(out, code, "application/json", b.size.toLong(), *extra)
        out.write(b)
        out.flush()
    }

    private fun head(out: OutputStream, code: Int, type: String, size: Long, vararg extra: String) {
        val lines = listOf("HTTP/1.1 $code ${if (code < 400) "OK" else "Error"}", "Content-Type: $type", "Content-Length: $size", "Connection: close",
            "X-Content-Type-Options: nosniff", "Referrer-Policy: no-referrer") + extra
        out.write(lines.joinToString("\r\n", postfix = "\r\n\r\n").toByteArray(Charsets.ISO_8859_1))
    }

    // ---- the live stream, same messages as the hub ----

    private fun watch(r: Request, s: Socket, input: InputStream, out: OutputStream) {
        val key = r.headers["sec-websocket-key"]
        if (key == null || !r.headers["upgrade"].equals("websocket", ignoreCase = true)) throw Failure(400, "websocket expected")
        // Other web sites must not be able to look through a visitor's browser.
        val origin = r.headers["origin"]
        if (origin != null && !origin.substringAfter("://").equals(r.headers["host"], ignoreCase = true)) throw Failure(403, "not allowed from another web site")
        if (!known(r.path.removePrefix("/ws/stream/"))) throw Failure(404, "no such camera")
        try {
            if (viewers.incrementAndGet() > MAX_VIEWERS) throw Failure(503, "too many people are watching")
            val accept = Base64.getEncoder().encodeToString(MessageDigest.getInstance("SHA-1").digest((key + WS_ID).toByteArray()))
            out.write("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: $accept\r\n\r\n".toByteArray())
            s.soTimeout = DEAD_MS // browsers answer our pings
            val ws = Ws(out)
            thread(name = "web-read") {
                try {
                    ws.readUntilClosed(DataInputStream(input))
                } catch (_: IOException) {
                } finally {
                    runCatching { s.close() }
                }
            }
            stream(ws)
        } finally {
            viewers.decrementAndGet()
        }
    }

    private fun stream(ws: Ws) {
        val viewer = client.Viewer()
        ws.text(JSONObject().put("type", "camera").put("camera", camera()).toString())
        var video: MediaUnit? = null
        var audio: MediaUnit? = null
        var ready = false
        var sound = false
        val header = ByteBuffer.allocate(10)
        var frames = 0
        var bytes = 0L
        var since = System.nanoTime()
        while (true) {
            val now = System.nanoTime()
            if (now - since >= STATS_NS) {
                val seconds = (now - since) / 1e9
                ws.text(JSONObject().put("type", "stats").put("fps", Math.round(frames / seconds)).put("kbps", Math.round(bytes * 8 / 1000 / seconds))
                    .put("online", true).put("path", "wifi").put("viewers", viewers.get()).toString())
                ws.ping()
                frames = 0
                bytes = 0
                since = now
            }
            val m = viewer.next(500) ?: continue
            if (m is String) {
                ws.text(m)
                continue
            }
            val u = m as MediaUnit
            if (u.kind == Wire.CONFIG) {
                if (u.track == Wire.VIDEO) {
                    video = u
                    ready = false
                } else {
                    if (audio == null || !audio.data.contentEquals(u.data)) ready = false
                    audio = u
                }
                continue
            }
            if (!ready) {
                if (u.track != Wire.VIDEO || !u.key || video == null) continue
                val start = start(video, audio)
                sound = start.has("audio")
                ws.text(start.toString())
                ready = true
            }
            if (u.track == Wire.AUDIO && !sound) continue
            header.clear()
            header.put(u.track.toByte()).put(if (u.key) 1 else 0).putLong(u.pts)
            // Every keyframe carries its parameter sets, as WebCodecs wants.
            if (u.track == Wire.VIDEO && u.key) ws.binary(header.array(), video!!.data, u.data) else ws.binary(header.array(), u.data)
            if (u.track == Wire.VIDEO) frames++
            bytes += u.data.size
        }
    }

    private fun start(video: MediaUnit, audio: MediaUnit?): JSONObject {
        fun base64(b: ByteArray) = Base64.getEncoder().encodeToString(b)
        val v = JSONObject(video.streams!!).getJSONObject("video")
        val track = Mp4.Track(v.getString("codec"), video.data, v.getInt("width"), v.getInt("height"))
        val init = JSONObject().put("type", "init").put("video", JSONObject().put("codec", Mp4.codecString(track))
            .put("width", track.width).put("height", track.height).put("fps", v.getInt("fps")).put("mp4", base64(Mp4.init(listOf(track)))))
        val a = audio?.let { JSONObject(it.streams!!).optJSONObject("audio") } ?: return init
        val sound = Mp4.Track("aac", audio.data, sampleRate = a.getInt("sample_rate"), channels = a.getInt("channels"))
        return init.put("audio", JSONObject().put("codec", Mp4.codecString(sound)).put("sample_rate", sound.sampleRate)
            .put("channels", sound.channels).put("config", base64(audio.data)).put("mp4", base64(Mp4.init(listOf(sound)))))
    }

    /** The server's half of RFC 6455. */
    private class Ws(private val out: OutputStream) {
        fun text(s: String) = write(1, s.toByteArray())
        fun binary(vararg parts: ByteArray) = write(2, *parts)
        fun ping() = write(9)

        @Synchronized
        private fun write(op: Int, vararg parts: ByteArray) {
            val n = parts.sumOf { it.size }
            out.write(0x80 or op)
            when {
                n < 126 -> out.write(n)
                n < 1 shl 16 -> { out.write(126); out.write(n shr 8); out.write(n) }
                else -> { out.write(127); out.write(ByteBuffer.allocate(8).putLong(n.toLong()).array()) }
            }
            parts.forEach(out::write)
            out.flush()
        }

        fun readUntilClosed(input: DataInputStream) {
            while (true) {
                val op = input.readUnsignedByte() and 0xf
                val b = input.readUnsignedByte()
                val n = when (val short = b and 0x7f) {
                    126 -> input.readUnsignedShort()
                    127 -> throw IOException("too large")
                    else -> short
                }
                val mask = ByteArray(4).also { if (b and 0x80 != 0) input.readFully(it) }
                val data = ByteArray(n).also(input::readFully)
                for (i in data.indices) data[i] = (data[i].toInt() xor mask[i % 4].toInt()).toByte()
                when (op) {
                    8 -> return write(8, data)
                    9 -> write(10, data)
                }
            }
        }
    }

    companion object {
        private const val COOKIE = "sightline_session"
        private const val WS_ID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
        private const val MAX_CONNECTIONS = 40
        private const val MAX_VIEWERS = 8
        private const val MAX_LINE = 8 shl 10
        private const val MAX_BODY = 64 shl 10
        private const val REQUEST_MS = 10_000
        private const val DEAD_MS = 10_000
        private const val RETRY_MS = 3000L
        private const val STATS_NS = 2_000_000_000L
        private val TYPES = mapOf("html" to "text/html; charset=utf-8", "css" to "text/css; charset=utf-8", "js" to "text/javascript; charset=utf-8")

        /** First and last byte of a Range header, everything without one, null if impossible. */
        fun range(header: String?, size: Long): Pair<Long, Long>? {
            if (header == null) return 0L to size - 1
            val m = Regex("bytes=(\\d{0,18})-(\\d{0,18})").matchEntire(header) ?: return null
            val a = m.groupValues[1].toLongOrNull()
            val b = m.groupValues[2].toLongOrNull()
            val from = a ?: (size - (b ?: return null)).coerceAtLeast(0)
            val to = if (a == null) size - 1 else minOf(b ?: (size - 1), size - 1)
            return if (from <= to) from to to else null
        }
    }
}

/** Checks the PIN, slows down guessing, and remembers browsers with a signed cookie. Same rules as the hub. */
class PinLock(private val pin: String, private val secret: ByteArray, private val now: () -> Long = System::currentTimeMillis) {
    private val wrong = HashMap<String, List<Long>>()

    /** Null when right, otherwise the HTTP status and the reason. */
    @Synchronized
    fun check(from: String, given: String): Pair<Int, String>? {
        val recent = wrong[from].orEmpty().filter { now() - it < WINDOW_MS }
        if (recent.size >= MAX_WRONG) return 429 to "too many wrong PINs; wait a few minutes"
        if (MessageDigest.isEqual(given.toByteArray(), pin.toByteArray())) return null.also { wrong -= from }
        if (wrong.size > 1000) wrong.clear()
        wrong[from] = recent + now()
        return 401 to "wrong PIN"
    }

    fun issue() = sign(now() / 1000 + DAYS * 86400)

    fun valid(cookie: String): Boolean {
        val until = cookie.substringBefore('.').toLongOrNull() ?: return false
        return now() / 1000 <= until && MessageDigest.isEqual(cookie.toByteArray(), sign(until).toByteArray())
    }

    private fun sign(until: Long): String {
        val mac = Mac.getInstance("HmacSHA256").apply { init(SecretKeySpec(secret, "HmacSHA256")) }
        return "$until." + mac.doFinal("v1|$until|$pin".toByteArray()).joinToString("") { "%02x".format(it) }
    }

    companion object {
        const val DAYS = 30L
        private const val MAX_WRONG = 5
        private const val WINDOW_MS = 5 * 60_000L
    }
}
