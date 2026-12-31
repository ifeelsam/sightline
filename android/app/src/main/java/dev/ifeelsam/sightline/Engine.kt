package dev.ifeelsam.sightline

import android.Manifest
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.PackageManager
import android.hardware.usb.UsbManager
import android.net.ConnectivityManager
import android.net.Network
import android.os.BatteryManager
import android.os.Handler
import android.os.HandlerThread
import android.os.PowerManager
import android.os.SystemClock
import android.util.Log
import android.view.OrientationEventListener
import android.view.Surface
import dev.ifeelsam.sightline.link.AccessoryLink
import dev.ifeelsam.sightline.link.CameraClient
import dev.ifeelsam.sightline.link.Discovery
import dev.ifeelsam.sightline.link.Link
import dev.ifeelsam.sightline.link.PathState
import dev.ifeelsam.sightline.link.WebServer
import dev.ifeelsam.sightline.link.Wire
import dev.ifeelsam.sightline.media.AudioEncoder
import dev.ifeelsam.sightline.media.Camera
import dev.ifeelsam.sightline.media.Geometry
import dev.ifeelsam.sightline.media.GlPipe
import dev.ifeelsam.sightline.media.Mp4
import dev.ifeelsam.sightline.media.Recorder
import dev.ifeelsam.sightline.media.VideoEncoder
import dev.ifeelsam.sightline.media.readCaps
import org.json.JSONObject
import java.io.FileInputStream
import java.io.FileOutputStream
import java.io.IOException
import java.net.Inet4Address
import java.net.InetAddress
import java.net.NetworkInterface
import java.time.Instant
import java.util.concurrent.CompletableFuture
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.TimeUnit
import java.util.concurrent.TimeoutException

/**
 * Ties the camera, the encoders and the hub connection together. Lives as long
 * as the service. Hardware is only touched on the engine thread; commands are
 * checked on the caller's thread so the hub gets an answer straight away.
 */
class Engine(private val context: Context, private val onChange: () -> Unit) : CameraClient.Listener {
    class PathStatus(val state: PathState, val detail: String)

    private val store = Store(context)
    private val thread = HandlerThread("engine").apply { start() }
    private val handler = Handler(thread.looper)

    val caps: Caps = readCaps(context).also { check(it.cameras.isNotEmpty()) { "This phone has no camera the app can use" } }

    @Volatile var settings: StreamSettings = StreamSettings.restore(store.settings, caps)
        private set

    val paths = ConcurrentHashMap<String, PathStatus>()
    val found = ConcurrentHashMap<String, Discovery.Hub>()

    @Volatile var hubName: String? = null
        private set

    /** Why there is no picture right now, or null. */
    @Volatile var problem: String? = null
        private set

    private val pipe = GlPipe()
    private var camera: Camera? = null
    private var video: VideoEncoder? = null
    private var audio: AudioEncoder? = null
    @Volatile private var recorder: Recorder? = null
    private var recordingSince: Instant? = null
    private var uploadRecording = false

    /** Set while recording in a bigger size than the stream. */
    private var recordSize: String? = null
    private var openSize = ""
    private var heat = PowerManager.THERMAL_STATUS_NONE
    private var applied = settings
    private var landscape = false
    private var held = 0
    private var stopped = false

    private val client = CameraClient(
        CameraClient.Identity(store.deviceId, store.name, "android", BuildConfig.VERSION_NAME), this,
    )
    val library = Library(context)
    private val outbox = Outbox(library, store, client) { handler.post { sendState() } }
    private val discovery = Discovery(context, handler, ::foundHub)

    private var web: WebServer? = null

    /** Why browsers cannot connect in standalone mode, or null. */
    @Volatile private var webTrouble: String? = null

    private inner class Site : WebServer.Site {
        override val name get() = store.name
        override val version = BuildConfig.VERSION_NAME
        override val cameraId = "phone"
        override fun page(name: String) = try { context.assets.open("ui/$name") } catch (_: IOException) { null }
        override fun control(cmd: JSONObject) = onControl(if (cmd.optString("cmd") in listOf("snapshot", "record_start")) cmd.put("upload", store.paired) else cmd)
        override fun items() = library.list().map { WebServer.Item(it.name, it.size, it.time, it.photo, { library.open(it.uri) }, { library.delete(it.uri) }) }
        override fun allowed(local: InetAddress) = local.isLoopbackAddress || local in localAddresses()
        override fun onTrouble(why: String?) { webTrouble = why; onChange() }
    }

    /** Turns the phone's own web page on or off. Main thread. */
    fun setStandalone(on: Boolean) {
        store.standalone = on
        if (on == (web != null)) return
        web?.stop()
        web = if (on) WebServer(WEB_PORT, store.webPin, store.webSecret, client, Site()).also { it.start() } else null
        webTrouble = null
        onChange()
    }

    /** What to tell people in standalone mode, or null when it is off. */
    fun webNote(): String? {
        if (web == null) return null
        webTrouble?.let { return it }
        val at = localAddresses().ifEmpty { return "Connect to Wi-Fi, or turn on the hotspot, to watch in a browser" }
        return "Watch at " + at.joinToString(" or ") { "http://${it.hostAddress}:$WEB_PORT" } + "\nPIN for the controls: ${store.webPin}"
    }

    /** The phone's addresses on Wi-Fi, hotspot or cable, not on the mobile network or a VPN. */
    private fun localAddresses(): List<InetAddress> = runCatching {
        NetworkInterface.getNetworkInterfaces().toList().filter { n -> n.isUp && !n.isLoopback && NOT_LOCAL.none(n.name::contains) }
            .flatMap { it.inetAddresses.toList() }.filter { it is Inet4Address }
    }.getOrDefault(emptyList())

    private val usb = context.getSystemService(UsbManager::class.java)
    private var cable = false

    private val unplugged = object : BroadcastReceiver() {
        override fun onReceive(c: Context, i: Intent) = useCable(false)
    }

    private fun hubOnCable() = usb?.accessoryList?.firstOrNull { it.manufacturer == "Sightline" && usb.hasPermission(it) }

    /** Connects over the cable if a hub is at its other end. [replugged] means an open connection cannot be the current one. */
    @Synchronized
    fun useCable(replugged: Boolean) {
        val on = hubOnCable() != null
        if (on == cable && !replugged) return
        cable = on
        client.setCable(store.hub?.let { store.token(it.id) }, if (on) ::openCable else null)
    }

    private fun openCable(): Link {
        val fd = try {
            hubOnCable()?.let(usb::openAccessory)
        } catch (e: RuntimeException) { // SecurityException and IllegalArgumentException when just unplugged
            throw IOException(e)
        } ?: throw IOException("no hub on the cable")
        return AccessoryLink(FileInputStream(fd.fileDescriptor), FileOutputStream(fd.fileDescriptor), fd::close)
    }

    /** The better of the two ways to use a cable. */
    val overUsb get() = paths[Wire.ACCESSORY]?.takeIf { it.state == PathState.ACTIVE || it.state == PathState.STANDBY } ?: paths[Wire.USB]

    private val battery = object : BroadcastReceiver() {
        override fun onReceive(c: Context, i: Intent) = sendState(i)
    }
    private var power = Triple(100, false, 0.0)

    private val network = object : ConnectivityManager.NetworkCallback() {
        override fun onAvailable(n: Network) { handler.post { if (!stopped) discovery.restart() } }
    }

    private val tilt = object : OrientationEventListener(context) {
        override fun onOrientationChanged(angle: Int) {
            if (angle == ORIENTATION_UNKNOWN) return // lying flat: keep the last one
            handler.post { turnTo(Geometry.snap(angle, held)) }
        }
    }

    private val thermal = PowerManager.OnThermalStatusChangedListener { status ->
        handler.post { if (!stopped && heat != status) { heat = status; change(null); sendState() } }
    }

    fun start() {
        client.setCaps(caps.json())
        client.start()
        client.setAddress(Wire.USB, "127.0.0.1", Store.DEFAULT_PORT, store.hub?.let { store.token(it.id) })
        store.hub?.let(::useWifi)
        useCable(false)
        context.registerReceiver(battery, IntentFilter(Intent.ACTION_BATTERY_CHANGED), null, handler)
        context.registerReceiver(unplugged, IntentFilter(UsbManager.ACTION_USB_ACCESSORY_DETACHED), null, handler)
        context.getSystemService(ConnectivityManager::class.java).registerDefaultNetworkCallback(network)
        context.getSystemService(PowerManager::class.java).addThermalStatusListener(context.mainExecutor, thermal)
        tilt.enable()
        outbox.start()
        setStandalone(store.standalone)
        handler.post {
            orient()
            startEncoder()
            startCamera()
            startAudio()
        }
    }

    fun stop() {
        tilt.disable()
        context.unregisterReceiver(battery)
        context.unregisterReceiver(unplugged)
        context.getSystemService(ConnectivityManager::class.java).unregisterNetworkCallback(network)
        context.getSystemService(PowerManager::class.java).removeThermalStatusListener(thermal)
        web?.stop()
        client.stop()
        handler.post {
            endRecording()
            outbox.stop()
            stopped = true
            handler.removeCallbacksAndMessages(null)
            discovery.stop()
            camera?.close()
            stopEncoder()
            audio?.release()
            pipe.release()
            thread.quitSafely()
        }
    }

    // ---- settings ----

    override fun onControl(cmd: JSONObject): String? = when (cmd.optString("cmd")) {
        "set" -> set(cmd)
        "keyframe" -> null.also { handler.post { video?.requestKeyframe() } }
        "record_start" -> ask { startRecording(cmd.optString("quality", "high"), cmd.optBoolean("upload", true), it) }
        "record_stop" -> ask { if (recorder == null) it.complete("The phone is not recording") else { endRecording(); it.complete(null) } }
        "snapshot" -> ask { takePhoto(cmd.optBoolean("upload", true), it) }
        else -> "This version of the app cannot do that yet"
    }

    /** Runs [block] on the engine thread and waits for its answer: null, or an error. */
    private fun ask(block: (CompletableFuture<String?>) -> Unit): String? {
        val answer = CompletableFuture<String?>()
        if (!handler.post { if (stopped) answer.complete("The camera is off") else block(answer) }) return "The camera is off"
        return try {
            answer.get(ANSWER_S, TimeUnit.SECONDS)
        } catch (_: TimeoutException) {
            "The phone took too long"
        }
    }

    /** Changes settings; returns a plain-language error or null. */
    @Synchronized
    fun set(cmd: JSONObject): String? {
        val old = settings
        val new = try {
            old.with(cmd, caps)
        } catch (e: BadSetting) {
            return e.message
        } catch (_: org.json.JSONException) {
            return "The app did not understand that setting"
        }
        settings = new.copy(focusPoint = null)
        store.settings = new.json().toString()
        handler.post { if (!stopped) { change(new.focusPoint); sendState() } }
        return null
    }

    /** What to capture now: the settings, or less when the phone is too hot. */
    private fun wanted() = settings.let { if (heat >= PowerManager.THERMAL_STATUS_SEVERE && store.easeWhenHot) it.eased(caps.camera(it.cameraId)!!) else it }

    /** The size the camera delivers. The stream is drawn smaller if a recording needs more. */
    private fun cameraSize(s: StreamSettings) = recordSize?.takeIf { it in caps.camera(s.cameraId)!!.sizes } ?: s.size

    /** Makes the hardware follow the settings, touching only what differs. */
    private fun change(focusAt: Pair<Float, Float>?) {
        val old = applied
        val new = wanted()
        applied = new
        val reopen = new.cameraId != old.cameraId || cameraSize(new) != openSize
        if (reopen) camera?.close().also { camera = null }
        if (new.cameraId != old.cameraId || new.size != old.size || new.fps != old.fps || new.codec != old.codec || new.keyframeInterval != old.keyframeInterval) {
            orient()
            startEncoder()
        } else if (new.bitrate != old.bitrate) {
            video?.setBitrate(new.bitrate)
        }
        if (reopen) startCamera() else camera?.apply(new, focusAt?.let { (x, y) -> Geometry.toSensor(x, y, total()) })
        if (new.audioBitrate != old.audioBitrate) startAudio() else audio?.mic = new.mic
    }

    private fun sendState(i: Intent? = null) {
        if (i != null) {
            power = Triple(
                i.getIntExtra(BatteryManager.EXTRA_LEVEL, 0) * 100 / i.getIntExtra(BatteryManager.EXTRA_SCALE, 100).coerceAtLeast(1),
                i.getIntExtra(BatteryManager.EXTRA_PLUGGED, 0) != 0,
                i.getIntExtra(BatteryManager.EXTRA_TEMPERATURE, 0) / 10.0,
            )
        }
        val r = recorder
        client.setState(
            settings.json().put("battery", power.first).put("charging", power.second).put("temperature", power.third)
                .put("hot", heat >= PowerManager.THERMAL_STATUS_SEVERE).put("uploads", outbox.count)
                .put("recording", if (r == null) JSONObject().put("state", "stopped") else JSONObject().put("state", "recording")
                    .put("since", recordingSince.toString()).put("file", r.file.name).put("bytes", r.bytes)),
        )
        onChange()
    }

    // ---- capture (engine thread) ----

    private fun info() = caps.camera(settings.cameraId)!!

    /** Clockwise degrees from the sensor's picture to the upright one. */
    private fun total() = (info().sensorOrientation + pipe.turn) % 360

    /** Works out the turn; returns true when the picture changes between tall and wide. */
    private fun orient(): Boolean {
        pipe.turn = Geometry.turn(info().facing == "front", held)
        val wide = Geometry.isLandscape(info().sensorOrientation, pipe.turn)
        return (wide != landscape).also { landscape = wide }
    }

    private fun turnTo(angle: Int) {
        if (stopped || angle == held) return
        held = angle
        if (orient()) startEncoder()
    }

    private fun startCamera() {
        if (stopped || camera != null) return
        openSize = cameraSize(applied)
        val s = applied.copy(size = openSize)
        pipe.setCameraSize(s.width, s.height)
        try {
            camera = Camera(context, handler, info(), pipe.input, s, ::cameraLost)
            report(null)
        } catch (e: Exception) { // CameraAccessException, SecurityException, vendor surprises
            cameraLost("Cannot open the camera: ${e.message}")
        }
    }

    private fun cameraLost(why: String) {
        camera = null
        report(why)
        handler.postDelayed(::startCamera, RETRY_MS)
    }

    private fun startEncoder() {
        stopEncoder()
        val s = applied
        val w = if (landscape) s.width else s.height
        val h = if (landscape) s.height else s.width
        try {
            val v = VideoEncoder(s.codec, w, h, s.fps, s.bitrate, s.keyframeInterval, VideoOut(s, w, h))
            video = v
            pipe.setEncoder(v.surface, w, h)
        } catch (e: Exception) { // MediaCodec throws many kinds
            encoderLost("This phone cannot encode ${s.size} at ${s.fps} fps: ${e.message}")
        }
    }

    private fun stopEncoder() {
        pipe.setEncoder(null, 0, 0)
        video?.release()
        video = null
    }

    private fun encoderLost(why: String) {
        Log.w(TAG, why)
        report(why)
        handler.postDelayed({ if (!stopped) { report(null); startEncoder() } }, RETRY_MS)
    }

    private inner class VideoOut(private val s: StreamSettings, private val w: Int, private val h: Int) : VideoEncoder.Output {
        override fun onConfig(data: ByteArray) {
            videoInfo = JSONObject().put("codec", s.codec).put("width", w).put("height", h).put("fps", s.fps).put("bitrate", s.bitrate)
            client.publishConfig(Wire.VIDEO, data, streams())
        }

        override fun onFrame(key: Boolean, ptsUs: Long, data: ByteArray) {
            lastFrame = SystemClock.elapsedRealtime()
            client.publishFrame(Wire.VIDEO, key, ptsUs, data)
        }

        override fun onError(message: String) {
            handler.post { if (!stopped) encoderLost("The video encoder stopped: $message") }
        }
    }

    @Volatile private var videoInfo: JSONObject? = null
    @Volatile private var audioInfo: JSONObject? = null
    @Volatile private var lastFrame = 0L

    val hasPicture get() = SystemClock.elapsedRealtime() - lastFrame < 2000

    private fun streams() = JSONObject().put("type", "streams")
        .put("video", videoInfo ?: JSONObject.NULL).put("audio", audioInfo ?: JSONObject.NULL).toString()

    private fun startAudio() {
        audio?.release()
        audio = null
        audioInfo = null
        if (context.checkSelfPermission(Manifest.permission.RECORD_AUDIO) != PackageManager.PERMISSION_GRANTED) return
        val s = settings
        audioInfo = JSONObject().put("codec", "aac").put("sample_rate", AudioEncoder.RATE).put("channels", 1).put("bitrate", s.audioBitrate)
        audio = AudioEncoder(s.audioBitrate, s.mic, object : AudioEncoder.Output {
            override fun onConfig(asc: ByteArray) {
                sound = Mp4.Track("aac", asc, sampleRate = AudioEncoder.RATE, channels = 1)
                client.publishConfig(Wire.AUDIO, asc, streams())
            }

            override fun onFrame(ptsUs: Long, data: ByteArray) {
                client.publishFrame(Wire.AUDIO, false, ptsUs, data)
                recorder?.audio(ptsUs, data)
            }
        })
    }

    @Volatile private var sound: Mp4.Track? = null

    // ---- recording and photos (engine thread) ----

    val recording get() = recorder != null

    private fun startRecording(quality: String, upload: Boolean, answer: CompletableFuture<String?>) {
        if (recorder != null) return answer.complete("The phone is already recording").let {}
        val part = library.newPart()
        if (part.parentFile!!.usableSpace < 2 * Recorder.SPARE) return answer.complete("The phone is nearly full").let {}
        val s = applied
        val size = if (quality == "max") info().biggest(s.size, s.fps) else s.size
        val long = size.substringBefore('x').toInt()
        val short = size.substringAfter('x').toInt()
        val w = if (landscape) long else short
        val h = if (landscape) short else long
        try {
            val r = Recorder(part, w, h, s.fps, if (quality == "stream") s.bitrate else Recorder.bitrate(w, h, s.fps), sound.takeIf { audio != null }) { why ->
                handler.post {
                    val text = "Recording stopped: $why"
                    report(text)
                    handler.postDelayed({ if (problem == text) report(null) }, NOTICE_MS)
                    endRecording()
                }
            }
            pipe.setRecorder(r.surface, w, h)
            recorder = r
        } catch (e: Exception) { // MediaCodec throws many kinds
            Log.w(TAG, "cannot record", e)
            return answer.complete("This phone cannot record $size while streaming").let {}
        }
        recordingSince = Instant.now()
        uploadRecording = upload
        recordSize = size.takeIf { it != s.size }
        if (recordSize != null) change(null) // reopens the camera in the bigger size
        answer.complete(null)
        recordingTick()
    }

    /** Keeps the size shown in the web page fresh. */
    private fun recordingTick() {
        if (recorder == null || stopped) return
        sendState()
        handler.postDelayed(::recordingTick, 5000)
    }

    private fun endRecording() {
        val r = recorder ?: return
        pipe.setRecorder(null, 0, 0)
        recorder = null
        if (r.stop()) outbox.recorded(r.file, uploadRecording) else r.file.delete()
        if (recordSize != null) {
            recordSize = null
            if (!stopped) change(null)
        }
        sendState()
    }

    /** Waits for a camera that is just being opened again, e.g. in another size. */
    private fun takePhoto(upload: Boolean, answer: CompletableFuture<String?>, tries: Int = 30) {
        val cam = camera
        if (cam?.running != true) {
            if (stopped || tries == 0) answer.complete("The camera is not running")
            else handler.postDelayed({ takePhoto(upload, answer, tries - 1) }, 100)
            return
        }
        cam.photo(total()) { jpeg, why ->
            if (jpeg != null) outbox.photo(jpeg, upload)
            answer.complete(if (jpeg != null) null else why)
        }
    }

    private fun report(why: String?) {
        problem = why
        onChange()
    }

    /** Shows the picture on screen. Blocks until the old surface is no longer used. */
    fun setPreview(surface: Surface?, width: Int, height: Int) = pipe.setPreview(surface, width, height)

    /** Width over height of the picture as people see it. */
    val aspect get() = settings.run { if (landscape) width.toFloat() / height else height.toFloat() / width }

    // ---- hub ----

    /** The hub at the other end of the cable, last time there was one. */
    @Volatile private var cableHub = ""

    /** An address typed by hand has no id until it answers: probably it is the hub on the cable. */
    private fun useWifi(hub: SavedHub) = client.setAddress(Wire.WIFI, hub.host, hub.port, store.token(hub.id.ifEmpty { cableHub }))

    /** Connects over Wi-Fi to this hub from now on. */
    fun choose(hub: SavedHub) {
        store.hub = hub
        useWifi(hub)
        onChange()
    }

    val chosen get() = store.hub

    fun setPin(pin: String) = client.setPin(pin)

    private fun foundHub(h: Discovery.Hub) {
        found[h.id] = h
        val current = store.hub
        // Follow our hub to a new address; take the first one found if there is none yet.
        if (current == null || current.id == h.id) choose(SavedHub(h.id, h.name, h.host, h.port)) else onChange()
    }

    override fun onHub(hub: CameraClient.Hub, path: String, token: String?) {
        hubName = hub.name
        if (token != null) store.setToken(hub.id, token)
        if (path != Wire.WIFI) cableHub = hub.id
        val saved = store.hub
        when {
            // The client already uses the new token on this path.
            path == Wire.WIFI -> if (saved != null) store.hub = saved.copy(id = hub.id, name = hub.name)
            // The cable decides which hub is ours; Wi-Fi then backs it up.
            saved?.id == hub.id -> useWifi(saved)
            else -> found[hub.id]?.let { choose(SavedHub(it.id, it.name, it.host, it.port)) } ?: saved?.let { if (it.id.isEmpty()) useWifi(it) }
        }
        onChange()
    }

    override fun onPath(kind: String, state: PathState, detail: String) {
        paths[kind] = PathStatus(state, detail)
        Log.i(TAG, "$kind: $state $detail")
        onChange()
    }

    override fun onNeedKeyframe() { handler.post { video?.requestKeyframe() } }

    override fun onFile(file: CameraClient.Outgoing, error: String?) = outbox.done(file, error)

    private companion object {
        const val TAG = "Engine"
        const val RETRY_MS = 1000L
        const val ANSWER_S = 6L
        const val NOTICE_MS = 15_000L
        const val WEB_PORT = 7702 // the same as the hub's
        val NOT_LOCAL = listOf("rmnet", "ccmni", "pdp", "tun", "ppp", "dummy")
    }
}
