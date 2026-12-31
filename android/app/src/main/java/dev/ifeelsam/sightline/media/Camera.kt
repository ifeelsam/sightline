package dev.ifeelsam.sightline.media

import android.annotation.SuppressLint
import android.content.Context
import android.graphics.ImageFormat
import android.graphics.Rect
import android.graphics.SurfaceTexture
import android.hardware.camera2.CameraAccessException
import android.hardware.camera2.CameraCaptureSession
import android.hardware.camera2.CameraCharacteristics
import android.hardware.camera2.CameraDevice
import android.hardware.camera2.CameraManager
import android.hardware.camera2.CaptureFailure
import android.hardware.camera2.CaptureRequest
import android.hardware.camera2.CaptureRequest.Builder
import android.hardware.camera2.params.MeteringRectangle
import android.hardware.camera2.params.OutputConfiguration
import android.hardware.camera2.params.SessionConfiguration
import android.media.ImageReader
import android.os.Build
import android.os.Handler
import android.util.Log
import android.util.Range
import android.util.Size
import android.view.Surface
import dev.ifeelsam.sightline.CameraInfo
import dev.ifeelsam.sightline.Caps
import dev.ifeelsam.sightline.StreamSettings

/** What this phone's cameras and encoders can do. */
fun readCaps(context: Context): Caps {
    val manager = context.getSystemService(CameraManager::class.java)
    val encoder = VideoEncoder.limits()
    val seen = HashMap<String, Int>()
    val cameras = manager.cameraIdList.mapNotNull { id ->
        val c = manager.getCameraCharacteristics(id)
        val map = c[CameraCharacteristics.SCALER_STREAM_CONFIGURATION_MAP] ?: return@mapNotNull null
        val ranges = c[CameraCharacteristics.CONTROL_AE_AVAILABLE_TARGET_FPS_RANGES].orEmpty()
        val fixed = ranges.filter { it.lower == it.upper }.map { it.upper }
        // Emulators and a few old phones only offer variable rates.
        val rates = (fixed.ifEmpty { ranges.map { it.upper } }).filter { it in listOf(24, 25, 30, 60) }.distinct().sorted().ifEmpty { listOf(30) }
        val sizes = map.getOutputSizes(SurfaceTexture::class.java).orEmpty()
            .filter { it in SIZES }.sortedByDescending { it.width * it.height }
            .mapNotNull { s ->
                val frame = map.getOutputMinFrameDuration(SurfaceTexture::class.java, s)
                val max = rates.filter { r ->
                    (frame == 0L || 1e9 / frame > r - 1) && encoder.areSizeAndRateSupported(s.width, s.height, r.toDouble()) &&
                        encoder.isSizeSupported(s.height, s.width)
                }.maxOrNull()
                max?.let { "${s.width}x${s.height}" to it }
            }.toMap()
        if (sizes.isEmpty()) return@mapNotNull null

        val facing = when (c[CameraCharacteristics.LENS_FACING]) {
            CameraCharacteristics.LENS_FACING_FRONT -> "front"
            CameraCharacteristics.LENS_FACING_BACK -> "back"
            else -> "external"
        }
        val nth = seen.merge(facing, 1, Int::plus)!!
        val af = c[CameraCharacteristics.CONTROL_AF_AVAILABLE_MODES]?.toList().orEmpty()
        val near = c[CameraCharacteristics.LENS_INFO_MINIMUM_FOCUS_DISTANCE] ?: 0f
        val step = c[CameraCharacteristics.CONTROL_AE_COMPENSATION_STEP]?.toFloat() ?: 0f
        val ev = c[CameraCharacteristics.CONTROL_AE_COMPENSATION_RANGE] ?: Range(0, 0)
        CameraInfo(
            id = id, facing = facing, name = facing.replaceFirstChar(Char::uppercase) + if (nth > 1) " $nth" else "",
            sizes = sizes, fps = rates.filter { it <= sizes.values.max() }, zoom = zoomRange(c),
            torch = c[CameraCharacteristics.FLASH_INFO_AVAILABLE] == true,
            focusModes = buildList {
                if (CaptureRequest.CONTROL_AF_MODE_CONTINUOUS_VIDEO in af) add("continuous")
                if (CaptureRequest.CONTROL_AF_MODE_AUTO in af) { add("auto"); add("locked") }
                if (near > 0 && CaptureRequest.CONTROL_AF_MODE_OFF in af) add("manual")
                if (isEmpty()) add("fixed")
            },
            minFocusDistance = near, ev = ev.lower * step..ev.upper * step, evStep = step,
            awbLock = c[CameraCharacteristics.CONTROL_AWB_LOCK_AVAILABLE] == true,
            stabilization = CaptureRequest.CONTROL_VIDEO_STABILIZATION_MODE_ON in
                c[CameraCharacteristics.CONTROL_AVAILABLE_VIDEO_STABILIZATION_MODES]?.toList().orEmpty(),
            sensorOrientation = c[CameraCharacteristics.SENSOR_ORIENTATION] ?: 0,
        )
    }
    return Caps(cameras, VideoEncoder.codecs(), minOf(encoder.bitrateRange.upper, 60_000_000), audio = true)
}

private val SIZES = listOf(Size(3840, 2160), Size(2560, 1440), Size(1920, 1080), Size(1280, 720), Size(960, 540), Size(640, 480), Size(640, 360))

private fun zoomRange(c: CameraCharacteristics): ClosedFloatingPointRange<Float> {
    if (Build.VERSION.SDK_INT >= 30) c[CameraCharacteristics.CONTROL_ZOOM_RATIO_RANGE]?.let { return it.lower..it.upper }
    return 1f..(c[CameraCharacteristics.SCALER_AVAILABLE_MAX_DIGITAL_ZOOM] ?: 1f)
}

/**
 * One open camera feeding one surface. Everything runs on [handler]'s thread.
 * After [onLost] (another app took the camera, or it broke) make a new one.
 */
@SuppressLint("MissingPermission") // the service only starts once it is granted
class Camera(
    context: Context,
    private val handler: Handler,
    private val info: CameraInfo,
    private val target: Surface,
    private var settings: StreamSettings,
    private val onLost: (String) -> Unit,
) {
    private val manager = context.getSystemService(CameraManager::class.java)
    private val traits = manager.getCameraCharacteristics(info.id)
    private var device: CameraDevice? = null
    private var session: CameraCaptureSession? = null
    private var closed = false

    /** Full-size photos, next to the video. Null if the camera cannot do both. */
    private var photos: ImageReader? = traits[CameraCharacteristics.SCALER_STREAM_CONFIGURATION_MAP]!!.getOutputSizes(ImageFormat.JPEG)
        ?.maxByOrNull { it.width.toLong() * it.height }?.let { ImageReader.newInstance(it.width, it.height, ImageFormat.JPEG, 2) }

    /** The last tapped point on the sensor; kept while the focus mode is auto or locked. */
    private var point: Pair<Float, Float>? = null

    init {
        manager.openCamera(info.id, object : CameraDevice.StateCallback() {
            override fun onOpened(camera: CameraDevice) {
                if (closed) return camera.close()
                device = camera
                attempt { startSession(camera) }
            }

            override fun onDisconnected(camera: CameraDevice) {
                camera.close()
                lost("Another app is using the camera")
            }

            override fun onError(camera: CameraDevice, error: Int) {
                camera.close()
                lost(if (error == ERROR_CAMERA_IN_USE || error == ERROR_MAX_CAMERAS_IN_USE) "Another app is using the camera" else "The camera stopped working (error $error)")
            }
        }, handler)
    }

    private fun startSession(camera: CameraDevice): Unit = camera.createCaptureSession(
        SessionConfiguration(SessionConfiguration.SESSION_REGULAR, listOfNotNull(target, photos?.surface).map(::OutputConfiguration), { handler.post(it) }, object : CameraCaptureSession.StateCallback() {
            override fun onConfigured(s: CameraCaptureSession) {
                if (closed) return
                session = s
                attempt { s.setRepeatingRequest(request(camera).build(), null, handler) }
            }

            override fun onConfigureFailed(s: CameraCaptureSession) {
                if (closed) return
                if (photos == null) return lost("The camera does not accept ${settings.size} at ${settings.fps} fps")
                Log.w("Camera", "no photos at ${settings.size}")
                photos?.close()
                photos = null
                attempt { startSession(camera) }
            }
        }).apply { sessionParameters = request(camera).build() },
    )

    /** Applies everything that does not need a new session. [focusAt] is a tapped point on the sensor. */
    fun apply(s: StreamSettings, focusAt: Pair<Float, Float>?) {
        settings = s
        if (s.focusMode != "auto" && s.focusMode != "locked") point = null else if (focusAt != null) point = focusAt
        val camera = device ?: return
        val open = session ?: return
        attempt {
            open.setRepeatingRequest(request(camera).build(), null, handler)
            if (focusAt != null) {
                // Drop the old lock, then scan once at the new point and hold it.
                for (trigger in listOf(CaptureRequest.CONTROL_AF_TRIGGER_CANCEL, CaptureRequest.CONTROL_AF_TRIGGER_START)) {
                    open.capture(request(camera).apply { set(CaptureRequest.CONTROL_AF_TRIGGER, trigger) }.build(), null, handler)
                }
            }
        }
    }

    /** False while the camera is still opening. */
    val running get() = session != null

    /** Takes a photo turned by [rotation] without stopping the video. [done] gets the JPEG, or null and the reason. */
    fun photo(rotation: Int, done: (ByteArray?, String) -> Unit) {
        val camera = device
        val open = session
        val reader = photos
        if (camera == null || open == null) return done(null, "The camera is not running")
        if (reader == null) return done(null, "This camera cannot take photos at ${settings.size}. Try a smaller size")
        var answered = false
        fun answer(jpeg: ByteArray?, why: String) {
            if (answered) return
            answered = true
            reader.setOnImageAvailableListener(null, null)
            done(jpeg, why)
        }
        reader.setOnImageAvailableListener({ r ->
            r.acquireNextImage()?.use { image -> answer(image.planes[0].buffer.let { b -> ByteArray(b.remaining()).also(b::get) }, "") }
        }, handler)
        try {
            val r = request(camera, CameraDevice.TEMPLATE_VIDEO_SNAPSHOT).apply {
                addTarget(reader.surface)
                set(CaptureRequest.JPEG_ORIENTATION, rotation)
                set(CaptureRequest.JPEG_QUALITY, 95.toByte())
            }.build()
            open.capture(r, object : CameraCaptureSession.CaptureCallback() {
                override fun onCaptureFailed(s: CameraCaptureSession, q: CaptureRequest, f: CaptureFailure) = answer(null, "The camera could not take the photo")
            }, handler)
        } catch (e: Exception) { // CameraAccessException, IllegalStateException
            answer(null, "The camera could not take the photo: ${e.message}")
        }
    }

    private fun request(camera: CameraDevice, template: Int = CameraDevice.TEMPLATE_RECORD): Builder = camera.createCaptureRequest(template).apply {
        val s = settings
        addTarget(target)
        set(CaptureRequest.CONTROL_AE_TARGET_FPS_RANGE, fpsRange(s.fps))
        set(CaptureRequest.CONTROL_AE_LOCK, s.aeLock)
        if (info.evStep > 0) set(CaptureRequest.CONTROL_AE_EXPOSURE_COMPENSATION, Math.round(s.ev / info.evStep))
        if (info.awbLock) set(CaptureRequest.CONTROL_AWB_LOCK, s.awbLock)
        if (info.torch) set(CaptureRequest.FLASH_MODE, if (s.torch) CaptureRequest.FLASH_MODE_TORCH else CaptureRequest.FLASH_MODE_OFF)
        set(
            CaptureRequest.CONTROL_VIDEO_STABILIZATION_MODE,
            if (s.stabilization) CaptureRequest.CONTROL_VIDEO_STABILIZATION_MODE_ON else CaptureRequest.CONTROL_VIDEO_STABILIZATION_MODE_OFF,
        )
        when (s.focusMode) {
            "continuous" -> set(CaptureRequest.CONTROL_AF_MODE, CaptureRequest.CONTROL_AF_MODE_CONTINUOUS_VIDEO)
            // Without a trigger this mode leaves the lens where it is.
            "auto", "locked" -> set(CaptureRequest.CONTROL_AF_MODE, CaptureRequest.CONTROL_AF_MODE_AUTO)
            "manual" -> {
                set(CaptureRequest.CONTROL_AF_MODE, CaptureRequest.CONTROL_AF_MODE_OFF)
                set(CaptureRequest.LENS_FOCUS_DISTANCE, s.focusDistance)
            }
        }
        val active = traits[CameraCharacteristics.SENSOR_INFO_ACTIVE_ARRAY_SIZE]!!
        val crop = if (Build.VERSION.SDK_INT >= 30) {
            set(CaptureRequest.CONTROL_ZOOM_RATIO, s.zoom) // regions below are then relative to the zoomed picture
            Rect(0, 0, active.width(), active.height())
        } else {
            val w = (active.width() / s.zoom).toInt()
            val h = (active.height() / s.zoom).toInt()
            Rect(0, 0, w, h).apply { offset((active.width() - w) / 2, (active.height() - h) / 2) }
                .also { set(CaptureRequest.SCALER_CROP_REGION, it) }
        }
        point?.let { (x, y) ->
            val area = arrayOf(MeteringRectangle(spot(crop, x, y), MeteringRectangle.METERING_WEIGHT_MAX))
            if ((traits[CameraCharacteristics.CONTROL_MAX_REGIONS_AF] ?: 0) > 0) set(CaptureRequest.CONTROL_AF_REGIONS, area)
            if ((traits[CameraCharacteristics.CONTROL_MAX_REGIONS_AE] ?: 0) > 0) set(CaptureRequest.CONTROL_AE_REGIONS, area)
        }
    }

    /** A small square around a point of the picture, which is a centred crop of [area]. */
    private fun spot(area: Rect, x: Float, y: Float): Rect {
        val picture = Rect(area)
        val high = area.width() * settings.height / settings.width
        if (high <= area.height()) picture.inset(0, (area.height() - high) / 2)
        else picture.inset((area.width() - area.height() * settings.width / settings.height) / 2, 0)
        val half = picture.width() / 20
        val cx = (picture.left + x * picture.width()).toInt().coerceIn(picture.left + half, picture.right - half)
        val cy = (picture.top + y * picture.height()).toInt().coerceIn(picture.top + half, picture.bottom - half)
        return Rect(cx - half, cy - half, cx + half, cy + half)
    }

    private fun fpsRange(fps: Int): Range<Int> {
        val all = traits[CameraCharacteristics.CONTROL_AE_AVAILABLE_TARGET_FPS_RANGES].orEmpty()
        return all.firstOrNull { it.lower == fps && it.upper == fps } ?: all.filter { it.upper == fps }.maxByOrNull { it.lower } ?: Range(fps, fps)
    }

    private inline fun attempt(block: () -> Unit) {
        try {
            block()
        } catch (e: CameraAccessException) {
            lost("The camera stopped: ${e.message}")
        } catch (e: IllegalStateException) {
            lost("The camera stopped: ${e.message}")
        } catch (e: IllegalArgumentException) {
            lost("The camera refused these settings: ${e.message}")
        }
    }

    private fun lost(why: String) {
        if (closed) return
        Log.w("Camera", why)
        close()
        onLost(why)
    }

    fun close() {
        closed = true
        session = null
        runCatching { device?.close() }
        device = null
        photos?.close()
        photos = null
    }
}
