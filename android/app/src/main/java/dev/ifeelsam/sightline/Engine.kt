package dev.ifeelsam.sightline

import android.Manifest
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.PackageManager
import android.net.ConnectivityManager
import android.net.Network
import android.os.BatteryManager
import android.os.Handler
import android.os.HandlerThread
import android.os.SystemClock
import android.util.Log
import android.view.OrientationEventListener
import android.view.Surface
import dev.ifeelsam.sightline.link.CameraClient
import dev.ifeelsam.sightline.link.Discovery
import dev.ifeelsam.sightline.link.PathState
import dev.ifeelsam.sightline.link.Wire
import dev.ifeelsam.sightline.media.AudioEncoder
import dev.ifeelsam.sightline.media.Camera
import dev.ifeelsam.sightline.media.Geometry
import dev.ifeelsam.sightline.media.GlPipe
import dev.ifeelsam.sightline.media.VideoEncoder
import dev.ifeelsam.sightline.media.readCaps
import org.json.JSONObject
import java.io.File
import java.util.concurrent.ConcurrentHashMap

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
    private var landscape = false
    private var held = 0
    private var stopped = false

    private val client = CameraClient(
        CameraClient.Identity(store.deviceId, store.name, "android", BuildConfig.VERSION_NAME), this,
    )
    private val discovery = Discovery(context, handler, ::foundHub)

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

    fun start() {
        client.setCaps(caps.json())
        client.start()
        client.setAddress(Wire.USB, "127.0.0.1", Store.DEFAULT_PORT, store.hub?.let { store.token(it.id) })
        store.hub?.let(::useWifi)
        context.registerReceiver(battery, IntentFilter(Intent.ACTION_BATTERY_CHANGED), null, handler)
        context.getSystemService(ConnectivityManager::class.java).registerDefaultNetworkCallback(network)
        tilt.enable()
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
        context.getSystemService(ConnectivityManager::class.java).unregisterNetworkCallback(network)
        client.stop()
        handler.post {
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
        else -> "This version of the app cannot do that yet"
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
        handler.post { if (!stopped) change(old, new) }
        return null
    }

    private fun change(old: StreamSettings, new: StreamSettings) {
        val reopen = new.cameraId != old.cameraId || new.size != old.size
        if (reopen || new.fps != old.fps || new.codec != old.codec || new.keyframeInterval != old.keyframeInterval) {
            if (reopen) camera?.close().also { camera = null }
            orient()
            startEncoder()
        } else if (new.bitrate != old.bitrate) {
            video?.setBitrate(new.bitrate)
        }
        if (reopen) startCamera() else camera?.apply(new, new.focusPoint?.let { (x, y) -> Geometry.toSensor(x, y, total()) })
        if (new.audioBitrate != old.audioBitrate) startAudio() else audio?.mic = new.mic
        sendState()
    }

    private fun sendState(i: Intent? = null) {
        if (i != null) {
            power = Triple(
                i.getIntExtra(BatteryManager.EXTRA_LEVEL, 0) * 100 / i.getIntExtra(BatteryManager.EXTRA_SCALE, 100).coerceAtLeast(1),
                i.getIntExtra(BatteryManager.EXTRA_PLUGGED, 0) != 0,
                i.getIntExtra(BatteryManager.EXTRA_TEMPERATURE, 0) / 10.0,
            )
        }
        client.setState(
            settings.json().put("battery", power.first).put("charging", power.second).put("temperature", power.third)
                .put("recording", JSONObject().put("state", "idle")),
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
        val s = settings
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
        val s = settings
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
            override fun onConfig(asc: ByteArray) = client.publishConfig(Wire.AUDIO, asc, streams())
            override fun onFrame(ptsUs: Long, data: ByteArray) = client.publishFrame(Wire.AUDIO, false, ptsUs, data)
        })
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

    private fun useWifi(hub: SavedHub) = client.setAddress(Wire.WIFI, hub.host, hub.port, store.token(hub.id))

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
        val saved = store.hub
        when {
            // The client already uses the new token on this path.
            path == Wire.WIFI -> if (saved != null) store.hub = saved.copy(id = hub.id, name = hub.name)
            // The cable decides which hub is ours; Wi-Fi then backs it up.
            saved?.id == hub.id -> useWifi(saved)
            else -> found[hub.id]?.let { choose(SavedHub(it.id, it.name, it.host, it.port)) }
        }
        onChange()
    }

    override fun onPath(kind: String, state: PathState, detail: String) {
        paths[kind] = PathStatus(state, detail)
        Log.i(TAG, "$kind: $state $detail")
        onChange()
    }

    override fun onNeedKeyframe() { handler.post { video?.requestKeyframe() } }

    override fun onFile(file: File, error: String?) = Unit // phase 3

    private companion object {
        const val TAG = "Engine"
        const val RETRY_MS = 1000L
    }
}
