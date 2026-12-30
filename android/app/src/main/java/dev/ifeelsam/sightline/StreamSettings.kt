package dev.ifeelsam.sightline

import org.json.JSONArray
import org.json.JSONObject

/** One camera of the phone and what it can do (the "caps" event, docs/PROTOCOL.md). */
data class CameraInfo(
    val id: String,
    val facing: String,
    val name: String,
    /** Size to the highest frame rate it supports, biggest first. */
    val sizes: Map<String, Int>,
    val fps: List<Int>,
    val zoom: ClosedFloatingPointRange<Float>,
    val torch: Boolean,
    val focusModes: List<String>,
    val minFocusDistance: Float,
    val ev: ClosedFloatingPointRange<Float>,
    val evStep: Float,
    val awbLock: Boolean,
    val stabilization: Boolean,
    val sensorOrientation: Int,
) {
    /** The biggest size that keeps the shape of [size] and can do [fps]. */
    fun biggest(size: String, fps: Int): String {
        fun shape(s: String) = s.substringBefore('x').toFloat() / s.substringAfter('x').toInt()
        return sizes.entries.firstOrNull { it.value >= fps && kotlin.math.abs(shape(it.key) - shape(size)) < 0.01f }?.key ?: size
    }

    fun json(): JSONObject = JSONObject()
        .put("id", id).put("facing", facing).put("name", name)
        .put("sizes", JSONArray(sizes.keys)).put("fps", JSONArray(fps))
        .put("zoom", JSONArray(listOf(zoom.start.toDouble(), zoom.endInclusive.toDouble())))
        .put("torch", torch).put("focus_modes", JSONArray(focusModes)).put("min_focus_distance", minFocusDistance.toDouble())
        .put("ev", JSONArray(listOf(ev.start.toDouble(), ev.endInclusive.toDouble()))).put("ev_step", evStep.toDouble())
        .put("awb_lock", awbLock)
        .put("stabilization", JSONArray(if (stabilization) listOf("off", "on") else listOf("off")))
}

class Caps(val cameras: List<CameraInfo>, val codecs: List<String>, val maxBitrate: Int, val audio: Boolean) {
    fun camera(id: String) = cameras.firstOrNull { it.id == id }

    fun json(): JSONObject = JSONObject()
        .put("cameras", JSONArray(cameras.map { it.json() })).put("codecs", JSONArray(codecs))
        .put("max_bitrate", maxBitrate).put("audio", audio)
        .put("record", true).put("snapshot", true)
}

class BadSetting(message: String) : Exception(message)

/** Everything the hub or the person can change. Immutable; [with] checks each change. */
data class StreamSettings(
    val cameraId: String,
    val size: String = "1920x1080",
    val fps: Int = 30,
    val codec: String = "h264",
    val bitrate: Int = 12_000_000,
    val keyframeInterval: Int = 1,
    val zoom: Float = 1f,
    val torch: Boolean = false,
    val focusMode: String = "continuous",
    val focusDistance: Float = 0f,
    /** Where to focus in the picture, 0..1 from the top left. Not kept. */
    val focusPoint: Pair<Float, Float>? = null,
    val ev: Float = 0f,
    val aeLock: Boolean = false,
    val awbLock: Boolean = false,
    val stabilization: Boolean = false,
    val mic: Boolean = true,
    val audioBitrate: Int = 128_000,
) {
    val width get() = size.substringBefore('x').toInt()
    val height get() = size.substringAfter('x').toInt()

    /** Applies a `set` command. Throws [BadSetting] with a message for the person. */
    fun with(cmd: JSONObject, caps: Caps): StreamSettings {
        var s = copy(focusPoint = null)
        if (cmd.has("camera_id")) {
            val id = cmd.getString("camera_id")
            caps.camera(id) ?: throw BadSetting("This phone has no camera $id")
            if (id != cameraId) s = s.copy(cameraId = id).fit(caps)
        }
        val cam = caps.camera(s.cameraId)!!
        for (key in cmd.keys()) {
            s = when (key) {
                "cmd", "id", "camera_id" -> s
                "size" -> s.copy(size = cmd.getString(key).also { if (it !in cam.sizes) throw BadSetting("This camera cannot record $it") })
                "fps" -> s.copy(fps = cmd.getInt(key).also { if (it !in cam.fps) throw BadSetting("This camera cannot do $it fps") })
                "codec" -> s.copy(codec = cmd.getString(key).also { if (it !in caps.codecs) throw BadSetting("This phone cannot encode $it") })
                "bitrate" -> s.copy(bitrate = cmd.getInt(key).coerceIn(500_000, caps.maxBitrate))
                "keyframe_interval" -> s.copy(keyframeInterval = cmd.getInt(key).coerceIn(1, 10))
                "zoom" -> s.copy(zoom = cmd.getDouble(key).toFloat().coerceIn(cam.zoom))
                "torch" -> s.copy(torch = cmd.getBoolean(key).also { if (it && !cam.torch) throw BadSetting("This camera has no light") })
                "focus" -> s.focus(cmd.getJSONObject(key), cam)
                "exposure" -> cmd.getJSONObject(key).let {
                    s.copy(ev = it.optDouble("ev", s.ev.toDouble()).toFloat().coerceIn(cam.ev), aeLock = it.optBoolean("lock", s.aeLock))
                }
                "awb_lock" -> s.copy(awbLock = cmd.getBoolean(key) && cam.awbLock)
                "stabilization" -> s.copy(stabilization = cmd.getString(key) != "off" && cam.stabilization)
                "mic" -> s.copy(mic = cmd.getBoolean(key))
                "audio_bitrate" -> s.copy(audioBitrate = cmd.getInt(key).coerceIn(32_000, 320_000))
                else -> throw BadSetting("The app cannot change $key")
            }
        }
        val max = cam.sizes.getValue(s.size)
        if (s.fps > max) throw BadSetting("This camera does ${s.size} at up to $max fps")
        return s
    }

    private fun focus(f: JSONObject, cam: CameraInfo): StreamSettings {
        val mode = f.optString("mode", focusMode)
        if (mode !in cam.focusModes) throw BadSetting("This camera cannot focus that way")
        val point = f.optJSONArray("point")?.let { it.getDouble(0).toFloat().coerceIn(0f, 1f) to it.getDouble(1).toFloat().coerceIn(0f, 1f) }
        return copy(
            focusMode = mode, focusPoint = point,
            focusDistance = f.optDouble("distance", focusDistance.toDouble()).toFloat().coerceIn(0f, cam.minFocusDistance),
        )
    }

    /** The closest settings this phone supports: after a camera change or an old save. */
    fun fit(caps: Caps): StreamSettings {
        val cam = caps.camera(cameraId) ?: caps.cameras.first()
        val size = if (size in cam.sizes) size else cam.sizes.keys.minBy { kotlin.math.abs(it.substringBefore('x').toInt() * it.substringAfter('x').toInt() - width * height) }
        val rates = cam.fps.filter { it <= cam.sizes.getValue(size) }.ifEmpty { cam.fps }
        return copy(
            cameraId = cam.id, size = size, fps = rates.minBy { kotlin.math.abs(it - fps) },
            codec = if (codec in caps.codecs) codec else caps.codecs.first(), bitrate = bitrate.coerceAtMost(caps.maxBitrate),
            zoom = 1f.coerceIn(cam.zoom), torch = false, focusMode = cam.focusModes.first(), focusPoint = null, focusDistance = 0f,
            ev = 0f, aeLock = false, awbLock = false, stabilization = stabilization && cam.stabilization,
        )
    }

    /** What to actually capture when the phone is too hot: about half the work. */
    fun eased(cam: CameraInfo) = copy(bitrate = bitrate / 2, fps = cam.fps.filter { it <= 30 }.maxOrNull()?.coerceAtMost(fps) ?: fps)

    fun json(): JSONObject = JSONObject()
        .put("camera_id", cameraId).put("size", size).put("fps", fps).put("codec", codec).put("bitrate", bitrate)
        .put("keyframe_interval", keyframeInterval).put("zoom", zoom.toDouble()).put("torch", torch)
        .put("focus", JSONObject().put("mode", focusMode).put("distance", focusDistance.toDouble()))
        .put("exposure", JSONObject().put("ev", ev.toDouble()).put("lock", aeLock))
        .put("awb_lock", awbLock).put("stabilization", if (stabilization) "on" else "off")
        .put("mic", mic).put("audio_bitrate", audioBitrate)

    companion object {
        /** Settings from the last run; the light and locks start off. */
        fun restore(saved: String?, caps: Caps): StreamSettings {
            val first = StreamSettings((caps.cameras.firstOrNull { it.facing == "back" } ?: caps.cameras.first()).id)
            val j = saved?.let { runCatching { JSONObject(it) }.getOrNull() } ?: return first.fit(caps)
            return StreamSettings(
                cameraId = j.optString("camera_id", first.cameraId), size = j.optString("size", first.size), fps = j.optInt("fps", first.fps),
                codec = j.optString("codec", first.codec), bitrate = j.optInt("bitrate", first.bitrate),
                keyframeInterval = j.optInt("keyframe_interval", first.keyframeInterval),
                stabilization = j.optString("stabilization") == "on", mic = j.optBoolean("mic", true),
                audioBitrate = j.optInt("audio_bitrate", first.audioBitrate),
            ).fit(caps)
        }
    }
}
