package dev.ifeelsam.sightline.link

import org.json.JSONObject
import java.io.BufferedOutputStream
import java.io.FileInputStream
import java.io.IOException
import java.net.InetSocketAddress
import java.net.Socket
import java.nio.ByteBuffer
import java.util.UUID
import java.util.concurrent.TimeUnit
import java.util.concurrent.locks.ReentrantLock
import kotlin.concurrent.thread
import kotlin.concurrent.withLock

/** What the person sees about one way of reaching the hub. */
enum class PathState { OFF, SEARCHING, STANDBY, ACTIVE, NEEDS_PIN, OTHER_HUB }

/**
 * The camera side of the protocol; port of server/internal/camclient. It stays
 * connected over every route at once. The hub picks the primary path; that
 * path's sender thread reads straight from the resume buffer, so publishing
 * never waits for the network and there is no second queue.
 */
class CameraClient(
    private val identity: Identity,
    private val listener: Listener,
    bufferBytes: Int = 8 shl 20,
) {
    class Identity(val deviceId: String, val name: String, val platform: String, val appVersion: String)

    class Hub(val id: String, val name: String, val cameraId: String)

    /** A finished file to copy to the hub. [open] may be called again for another try. */
    class Outgoing(val name: String, val kind: String, val size: Long, val sha256: String, val open: () -> FileInputStream)

    /** Called on network threads. */
    interface Listener {
        /** Runs a hub command and returns null, or a plain-language error. */
        fun onControl(cmd: JSONObject): String?

        fun onPath(kind: String, state: PathState, detail: String)

        /** [token] is set when this hub has just paired us. */
        fun onHub(hub: Hub, path: String, token: String?)

        /** The hub needs a keyframe that is not in the buffer. */
        fun onNeedKeyframe()

        /** A file has reached the hub, or could not be sent ([error]). */
        fun onFile(file: Outgoing, error: String?)
    }

    /** One way to reach the hub, reconnected forever. */
    private inner class Route(val kind: String) {
        var host: String? = null
        var port = 0

        /** Opens the USB cable; used instead of an address. */
        var open: (() -> Link)? = null
        var token: String? = null
        var pin: String? = null
        var changes = 0
        var path: Path? = null
        private var last: Pair<PathState, String>? = null

        fun report(state: PathState, detail: String = "") {
            val now = state to detail
            if (now == last) return
            last = now
            listener.onPath(kind, state, detail)
        }
    }

    private inner class Path(val route: Route, val link: Link) {
        val outbox = ArrayDeque<Message>()
        val header: ByteBuffer = ByteBuffer.allocate(Wire.HEADER + Wire.MEDIA_HEADER)
        var closed = false

        /** When the hub was last heard. A socket has its own time limit, a cable does not. */
        @Volatile var heard = System.nanoTime()

        /** The hub's last word on this path, and the resume_from that came with it. */
        var primary = false
        var resume = 0L

        /** Next media to send, or -1 to work out where to start. */
        var next = -1L
        var upload: Upload? = null

        fun close() = lock.withLock {
            closed = true
            wake.signalAll()
            runCatching { link.close() }
        }
    }

    private class Upload(val file: Outgoing) {
        val size get() = file.size
        val input by lazy(file.open)
        var id = 0
        var tries = 0

        /** Next byte to send; -1 until the hub has accepted the offer. */
        var offset = -1L
        var doneSent = false
    }

    private val lock = ReentrantLock()
    private val wake = lock.newCondition()
    private val buffer = ResumeBuffer(bufferBytes)
    private val configs = arrayOfNulls<MediaUnit>(2)
    private val session = UUID.randomUUID().toString()
    private val usb = Route(Wire.USB)
    private val wifi = Route(Wire.WIFI)
    private val cable = Route(Wire.ACCESSORY)
    private val routes = listOf(cable, usb, wifi)
    private val uploads = ArrayDeque<Upload>()
    private var seq = 0L
    private var fileId = 0
    private var active: Path? = null
    private var hubId: String? = null
    private var caps: String? = null
    private var state: String? = null
    private var stopped = false

    fun start() {
        for (r in routes) thread(name = "path-${r.kind}") { keepConnected(r) }
    }

    fun stop() = lock.withLock {
        stopped = true
        for (r in routes) r.path?.let { it.outbox.clear(); it.outbox += Message(Wire.BYE, """{"reason":"camera stopped"}"""); it.closed = true }
        wake.signalAll()
    }

    /** Where to find the hub over [kind]; null turns the route off. A new token alone does not drop a working path. */
    fun setAddress(kind: String, host: String?, port: Int, token: String?) = lock.withLock {
        val r = routes.first { it.kind == kind }
        val moved = r.host != host || r.port != port
        if (!moved && r.token == token) return
        r.token = token
        if (!moved && r.path != null) return
        change(kind) {
            it.host = host
            it.port = port
        }
    }

    /** Uses the cable [open] returns, or stops using it. */
    fun setCable(token: String?, open: (() -> Link)?) = change(Wire.ACCESSORY) { it.token = token; it.open = open }

    fun setPin(pin: String) = change(Wire.WIFI) { it.pin = pin }

    private inline fun change(kind: String, edit: (Route) -> Unit) = lock.withLock {
        val r = routes.first { it.kind == kind }
        edit(r)
        r.changes++
        r.path?.close()
        wake.signalAll()
    }

    val isStreaming get() = lock.withLock { active != null }

    // ---- what the camera produces ----

    fun publishConfig(track: Int, data: ByteArray, streams: String) = publish(track, Wire.CONFIG, false, 0, data, streams)

    fun publishFrame(track: Int, key: Boolean, pts: Long, data: ByteArray) = publish(track, Wire.FRAME, key, pts, data, null)

    private fun publish(track: Int, kind: Int, key: Boolean, pts: Long, data: ByteArray, streams: String?) {
        val fits = lock.withLock {
            val u = MediaUnit(track, kind, key, seq++, pts, data, streams)
            if (kind == Wire.CONFIG) configs[track] = u
            buffer.add(u).also { wake.signalAll() }
        }
        if (!fits) listener.onNeedKeyframe()
    }

    fun setCaps(json: JSONObject) = lock.withLock {
        caps = JSONObject().put("type", "caps").put("caps", json).toString().also(::tellAll)
    }

    fun setState(json: JSONObject) = lock.withLock {
        state = JSONObject().put("type", "state").put("state", json).toString().also(::tellAll)
    }

    private fun tellAll(event: String) {
        for (r in routes) r.path?.outbox?.addLast(Message(Wire.EVENT, event))
        wake.signalAll()
    }

    /** Copies a finished file to the hub, after everything queued before it. */
    fun sendFile(file: Outgoing) = lock.withLock {
        uploads += Upload(file)
        wake.signalAll()
    }

    // ---- standalone mode ----

    /** The latest caps and state events. */
    fun described() = lock.withLock { caps to state }

    /** Reads the stream for one browser straight from the resume buffer, so a slow one costs no memory. */
    inner class Viewer {
        private val first = ArrayDeque<MediaUnit>()
        private var next = -1L
        private var sentCaps = described().first
        private var sentState = described().second

        /** The next event (String) or media (MediaUnit), or null if there is none for [waitMs]. */
        fun next(waitMs: Long): Any? = lock.withLock {
            var left = TimeUnit.MILLISECONDS.toNanos(waitMs)
            while (true) {
                take()?.let { return it }
                if (left <= 0) return null
                left = wake.awaitNanos(left)
            }
            @Suppress("UNREACHABLE_CODE") null
        }

        private fun take(): Any? {
            if (caps !== sentCaps) return caps.also { sentCaps = it }
            if (state !== sentState) return state.also { sentState = it }
            first.removeFirstOrNull()?.let { return it }
            val key = buffer.newestKey() ?: return null
            if (next < buffer.first || buffer.end - next > BEHIND && key > next) {
                // New, or too slow for this stream: go on from the newest picture.
                if ((configs[Wire.VIDEO] ?: return null).seq > key) return null
                first += configs.filterNotNull().filter { it.seq < key }.sortedBy { it.seq }
                next = key
                return first.removeFirst()
            }
            return buffer[next]?.also { next++ }
        }
    }

    // ---- connections ----

    private fun keepConnected(r: Route) {
        while (true) {
            val open: () -> Link
            val seen: Int
            lock.withLock {
                while (r.host == null && r.open == null && !stopped) {
                    r.report(PathState.OFF)
                    wake.await()
                }
                if (stopped) return
                val host = r.host
                val port = r.port
                open = r.open ?: { dial(host!!, port) }
                seen = r.changes
            }
            val refused = try {
                open().use { connect(r, it) }
                null
            } catch (e: Refused) {
                e.message!!
            } catch (_: IOException) {
                null
            } catch (_: org.json.JSONException) {
                null
            }
            lock.withLock {
                if (stopped) return
                if (refused != null && refused.startsWith(NEEDS_PIN)) {
                    // Retrying cannot help until the person does something.
                    r.token = null
                    r.pin = null
                    r.report(PathState.NEEDS_PIN, refused.removePrefix(NEEDS_PIN).trimStart(':', ' '))
                    while (r.changes == seen && !stopped) wake.await()
                } else {
                    r.report(if (refused == OTHER_HUB) PathState.OTHER_HUB else PathState.SEARCHING, refused ?: "")
                    var left = TimeUnit.MILLISECONDS.toNanos(RETRY_MS)
                    while (r.changes == seen && !stopped && left > 0) left = wake.awaitNanos(left)
                }
            }
        }
    }

    private class Refused(reason: String) : IOException(reason)

    private fun dial(host: String, port: Int): Link {
        val socket = Socket()
        try {
            socket.tcpNoDelay = true
            socket.sendBufferSize = SEND_BUFFER // or an upload queues seconds of data ahead of live frames
            socket.connect(InetSocketAddress(host, port), DEAD_MS)
            socket.soTimeout = DEAD_MS
            return SocketLink(socket)
        } catch (e: IOException) {
            socket.close()
            throw e
        }
    }

    private fun connect(r: Route, link: Link) {
        val path = Path(r, link)
        val out = BufferedOutputStream(link.output, 64 shl 10)
        val input = WireReader(link.input)
        val hello = lock.withLock {
            JSONObject().put("proto", 1).put("device_id", identity.deviceId).put("name", identity.name)
                .put("platform", identity.platform).put("app_version", identity.appVersion).put("session", session)
                .put("path", r.kind).put("path_id", UUID.randomUUID().toString()).put("last_seq", seq)
                .apply { r.token?.let { put("token", it) } ?: r.pin?.let { put("pin", it) } }
        }
        write(path, out, Message(Wire.HELLO, hello.toString()))
        out.flush()
        link.sync(System.nanoTime() + TimeUnit.MILLISECONDS.toNanos(DEAD_MS.toLong()))
        val reply = input.read()
        path.heard = System.nanoTime()
        val json = JSONObject(String(reply.payload))
        if (reply.type == Wire.BYE) throw Refused(json.optString("reason"))
        if (reply.type != Wire.WELCOME) throw IOException("expected WELCOME")

        val token = json.optString("token").ifEmpty { null }
        val hub = Hub(json.optString("hub_id"), json.optString("hub"), json.optString("camera_id"))
        join(path, hub.id)
        try {
            listener.onHub(hub, r.kind, token)
            lock.withLock {
                if (token != null) r.token = token
                r.pin = null
                caps?.let { path.outbox += Message(Wire.EVENT, it) }
                state?.let { path.outbox += Message(Wire.EVENT, it) }
                r.report(PathState.STANDBY)
                if (json.optString("role") == "primary") promote(path, json.optLong("resume_from"))
            }
            thread(name = "send-${r.kind}") { send(path, out) }
            while (true) input.read().let { path.heard = System.nanoTime(); receive(path, it) }
        } finally {
            path.close()
            lock.withLock {
                r.path = null
                release(path)
                if (routes.all { it.path == null }) hubId = null
            }
        }
    }

    /** One hub at a time: the better path wins if two routes lead to different hubs. */
    private fun join(path: Path, hub: String) = lock.withLock {
        if (hubId != null && hubId != hub) {
            val others = routes.mapNotNull { it.path }
            if (others.any { Wire.rank(it.route.kind) >= Wire.rank(path.route.kind) }) throw Refused(OTHER_HUB)
            others.forEach { it.primary = false; it.close() }
        }
        hubId = hub
        path.route.path = path
    }

    private fun receive(p: Path, m: Message) {
        when (m.type) {
            Wire.PING -> lock.withLock { p.outbox += Message(Wire.PONG, m.payload); wake.signalAll() }
            Wire.PONG -> {}
            Wire.CONTROL -> control(p, JSONObject(String(m.payload)))
            Wire.FILE_ACCEPT -> accepted(p, JSONObject(String(m.payload)))
            Wire.FILE_ACK -> acknowledged(p, JSONObject(String(m.payload)))
            Wire.BYE -> {
                val reason = JSONObject(String(m.payload)).optString("reason")
                throw if (reason.startsWith(NEEDS_PIN)) Refused(reason) else IOException(reason)
            }
            else -> throw IOException("unexpected message ${m.type}")
        }
    }

    private fun control(p: Path, cmd: JSONObject) {
        if (cmd.optString("cmd") == "set_role") {
            lock.withLock {
                if (cmd.optString("role") == "primary") promote(p, cmd.optLong("resume_from")) else release(p)
            }
            return
        }
        val error = listener.onControl(cmd)
        val reply = JSONObject().put("type", "reply").put("id", cmd.optLong("id")).put("ok", error == null)
        if (error != null) reply.put("error", error)
        lock.withLock { p.outbox += Message(Wire.EVENT, reply.toString()); wake.signalAll() }
    }

    // ---- roles (called with the lock held) ----

    private fun promote(p: Path, resume: Long) {
        active?.takeIf { it !== p }?.route?.report(PathState.STANDBY)
        p.primary = true
        p.resume = resume
        p.next = -1
        p.upload = null
        active = p
        p.route.report(PathState.ACTIVE)
        wake.signalAll()
    }

    /**
     * Stops using [p]. Paths are read independently, so "Wi-Fi is primary" can
     * arrive after the hub already chose USB. The hub will not promote USB
     * again, so go back to it here; the hub drops duplicate frames.
     */
    private fun release(p: Path) {
        p.primary = false
        if (active !== p) return
        active = null
        if (!p.closed) p.route.report(PathState.STANDBY)
        routes.mapNotNull { it.path }.firstOrNull { it.primary && !it.closed }?.let { promote(it, it.resume) }
    }

    // ---- sending: one thread per path ----

    private fun send(p: Path, out: BufferedOutputStream) {
        var nextPing = System.nanoTime()
        try {
            while (true) {
                var unit: MediaUnit? = null
                var message: Message? = null
                var chunk: Upload? = null
                var finished = false
                lock.withLock {
                    val now = System.nanoTime()
                    if (now - p.heard > DEAD_NS) p.closed = true
                    message = p.outbox.removeFirstOrNull()
                    if (message == null && p.closed) finished = true
                    if (message == null && !finished && now >= nextPing) {
                        nextPing = now + PING_NS
                        message = Message(Wire.PING, ByteBuffer.allocate(16).putLong(0).putLong(now / 1000).array())
                    }
                    if (message == null && !finished && active === p) {
                        unit = nextMedia(p)
                        message = if (unit == null) p.outbox.removeFirstOrNull() else null
                        if (unit == null && message == null) message = nextFileMessage(p)
                        if (unit == null && message == null) chunk = p.upload?.takeIf { it.offset in 0 until it.size }
                    }
                }
                val m = message
                val u = unit
                val c = chunk
                when {
                    m != null -> write(p, out, m)
                    u != null -> write(p, out, u)
                    c != null -> writeChunk(p, out, c)
                    else -> {
                        out.flush() // may block, so not under the lock
                        if (finished) return
                        lock.withLock {
                            if (p.outbox.isEmpty() && !p.closed && !(active === p && hasWork(p))) {
                                wake.awaitNanos(nextPing - System.nanoTime())
                            }
                        }
                    }
                }
            }
        } catch (_: IOException) {
            // The reader notices the closed socket and reconnects.
        } finally {
            p.close()
        }
    }

    private fun hasWork(p: Path) =
        (if (p.next < 0) buffer.newestKey() != null else !buffer.isEmpty && p.next < buffer.end) ||
            (p.upload == null && uploads.isNotEmpty()) || p.upload?.let { it.offset in 0 until it.size || it.offset == it.size && !it.doneSent } == true

    private fun nextMedia(p: Path): MediaUnit? {
        if (buffer.isEmpty) return null
        if (p.next < 0 || p.next < buffer.first) {
            val wanted = if (p.next < 0) p.resume else p.next
            // 0 means the hub has nothing yet: start with the newest picture.
            val start = if (wanted in buffer.first..buffer.end && wanted != 0L) wanted else buffer.newestKey() ?: return null
            if (wanted != 0L && start != wanted) p.outbox += Message(Wire.EVENT, """{"type":"discontinuity"}""")
            val known = configs.filterNotNull().filter { it.seq < start }.sortedBy { it.seq }
            known.lastOrNull()?.let { p.outbox += Message(Wire.EVENT, it.streams!!) }
            known.forEach { p.outbox += media(it) }
            p.next = start
            return null // the outbox goes first
        }
        val u = buffer[p.next] ?: return null
        p.next++
        if (u.kind == Wire.CONFIG) { // rare: goes through the outbox so its description comes first
            p.outbox += Message(Wire.EVENT, u.streams!!)
            p.outbox += media(u)
            return null
        }
        return u
    }

    private fun media(u: MediaUnit) = Message(
        Wire.MEDIA,
        ByteBuffer.allocate(Wire.MEDIA_HEADER + u.data.size).also { putMediaHeader(it, u) }.put(u.data).array(),
    )

    private fun putMediaHeader(b: ByteBuffer, u: MediaUnit) {
        b.put(u.track.toByte()).put(u.kind.toByte()).put(if (u.key) 1 else 0).put(0).putLong(u.seq).putLong(u.pts)
    }

    private fun start(p: Path, type: Int, size: Int) =
        p.header.also { it.clear(); it.put(type.toByte()).put(0).putShort(0).putInt(size) }

    private fun write(p: Path, out: BufferedOutputStream, m: Message) {
        val h = start(p, m.type, m.payload.size)
        out.write(h.array(), 0, h.position())
        out.write(m.payload)
    }

    private fun write(p: Path, out: BufferedOutputStream, u: MediaUnit) {
        val h = start(p, Wire.MEDIA, Wire.MEDIA_HEADER + u.data.size)
        putMediaHeader(h, u)
        out.write(h.array(), 0, h.position())
        out.write(u.data)
    }

    // ---- files: sent on the primary path whenever no media is waiting ----

    private fun nextFileMessage(p: Path): Message? {
        val up = p.upload
        if (up == null) {
            val f = uploads.firstOrNull() ?: return null
            f.id = ++fileId
            f.offset = -1
            f.doneSent = false
            p.upload = f
            return Message(
                Wire.FILE_OFFER,
                JSONObject().put("file_id", f.id).put("name", f.file.name).put("kind", f.file.kind)
                    .put("size", f.size).put("sha256", f.file.sha256).toString(),
            )
        }
        if (up.offset != up.size || up.doneSent) return null
        up.doneSent = true
        return Message(Wire.FILE_DONE, """{"file_id":${up.id}}""")
    }

    private fun writeChunk(p: Path, out: BufferedOutputStream, up: Upload) {
        val at = up.offset
        val data = ByteArray(minOf(CHUNK.toLong(), up.size - at).toInt())
        try {
            val b = ByteBuffer.wrap(data)
            while (b.hasRemaining()) if (up.input.channel.read(b, at + b.position()) < 0) throw IOException("the file got shorter")
        } catch (e: Exception) { // IOException, or SecurityException when the person deleted it
            finish(p, up, "cannot read ${up.file.name}: ${e.message}")
            return
        }
        val h = start(p, Wire.FILE_CHUNK, Wire.CHUNK_HEADER + data.size)
        h.putInt(up.id).putLong(at)
        out.write(h.array(), 0, h.position())
        out.write(data)
        lock.withLock { if (p.upload === up) up.offset = at + data.size }
    }

    private fun accepted(p: Path, m: JSONObject) {
        val up = lock.withLock { p.upload?.takeIf { it.id == m.optInt("file_id") } } ?: return
        if (m.optBoolean("skip")) return finish(p, up, null)
        lock.withLock { up.offset = m.optLong("offset").coerceIn(0, up.size); wake.signalAll() }
    }

    private fun acknowledged(p: Path, m: JSONObject) {
        val up = lock.withLock { p.upload?.takeIf { it.id == m.optInt("file_id") } } ?: return
        when {
            m.optBoolean("ok") -> finish(p, up, null)
            ++up.tries >= 3 -> finish(p, up, m.optString("error"))
            else -> lock.withLock { p.upload = null; wake.signalAll() } // offer it again
        }
    }

    private fun finish(p: Path, up: Upload, error: String?) {
        lock.withLock {
            if (p.upload === up) p.upload = null
            uploads.remove(up)
            wake.signalAll()
        }
        if (up.offset >= 0) runCatching { up.input.close() }
        listener.onFile(up.file, error)
    }

    private companion object {
        const val NEEDS_PIN = "pairing required"
        const val OTHER_HUB = "connected to another hub"
        const val DEAD_MS = 2000
        const val DEAD_NS = DEAD_MS * 1_000_000L
        const val RETRY_MS = 500L
        const val PING_NS = 500_000_000L
        const val CHUNK = 64 shl 10
        const val BEHIND = 160 // frames of video and sound, about two seconds
        const val SEND_BUFFER = 256 shl 10
    }
}
