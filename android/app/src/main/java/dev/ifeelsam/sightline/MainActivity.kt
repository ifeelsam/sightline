package dev.ifeelsam.sightline

import android.Manifest
import android.annotation.SuppressLint
import android.app.Activity
import android.app.AlertDialog
import android.app.PendingIntent
import android.content.Intent
import android.content.pm.PackageManager
import android.hardware.usb.UsbManager
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.provider.Settings
import android.text.InputType
import android.view.MotionEvent
import android.view.SurfaceHolder
import android.view.SurfaceView
import android.view.View
import android.view.WindowInsets
import android.widget.ArrayAdapter
import android.widget.Button
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.Spinner
import android.widget.Switch
import android.widget.TextView
import android.widget.Toast
import dev.ifeelsam.sightline.link.PathState
import dev.ifeelsam.sightline.link.Wire
import org.json.JSONArray
import org.json.JSONObject

/** The one screen: the picture, how the phone is connected, and a few settings. */
class MainActivity : Activity(), SurfaceHolder.Callback {
    private lateinit var preview: SurfaceView
    private var surface: SurfaceHolder? = null
    private var shownOn: Engine? = null
    private var askedPin = false
    private var askedCable = false
    private val main = Handler(Looper.getMainLooper())
    private val tick = object : Runnable {
        override fun run() { show(); main.postDelayed(this, 1000) }
    }

    override fun onCreate(state: Bundle?) {
        super.onCreate(state)
        setContentView(R.layout.main)
        preview = findViewById(R.id.preview)
        preview.holder.addCallback(this)
        preview.setOnTouchListener(::focusOn)
        findViewById<View>(R.id.panel).setOnApplyWindowInsetsListener { v, insets ->
            if (Build.VERSION.SDK_INT >= 30) {
                val i = insets.getInsets(WindowInsets.Type.systemBars() or WindowInsets.Type.displayCutout())
                val p = dp(16)
                v.setPadding(p + i.left, p, p + i.right, p + i.bottom)
            }
            insets
        }
        findViewById<View>(R.id.hub).setOnClickListener { pickHub() }
        findViewById<View>(R.id.settings).setOnClickListener { openSettings() }
        findViewById<View>(R.id.power).setOnClickListener { if (CameraService.engine != null) CameraService.stop(this) else startCamera() }
        if (state == null) startCamera()
    }

    override fun onNewIntent(intent: Intent?) {
        super.onNewIntent(intent)
        val e = CameraService.engine
        when {
            e == null -> startCamera() // from the tile, the notification or a cable
            intent?.action == UsbManager.ACTION_USB_ACCESSORY_ATTACHED -> e.useCable(true)
            else -> e.useCable(false) // perhaps just allowed
        }
    }

    override fun onStart() {
        super.onStart()
        allowCable()
        CameraService.onChange = ::show
        main.post(tick)
    }

    override fun onStop() {
        CameraService.onChange = null
        main.removeCallbacks(tick)
        super.onStop()
    }

    // ---- permissions ----

    /** Android asks this itself when the cable goes in, but people may have dismissed it. */
    private fun allowCable() {
        val usb = getSystemService(UsbManager::class.java) ?: return
        val hub = usb.accessoryList?.firstOrNull { it.manufacturer == "Sightline" && !usb.hasPermission(it) } ?: return
        if (askedCable) return
        askedCable = true
        usb.requestPermission(hub, PendingIntent.getActivity(this, 2, Intent(this, MainActivity::class.java), PendingIntent.FLAG_MUTABLE))
    }

    private fun granted(p: String) = checkSelfPermission(p) == PackageManager.PERMISSION_GRANTED

    private fun startCamera() {
        val wanted = buildList {
            add(Manifest.permission.CAMERA)
            add(Manifest.permission.RECORD_AUDIO)
            if (Build.VERSION.SDK_INT >= 33) add(Manifest.permission.POST_NOTIFICATIONS)
            if (Build.VERSION.SDK_INT >= 37) add(Manifest.permission.ACCESS_LOCAL_NETWORK) // to reach the hub over Wi-Fi
        }.filterNot(::granted)
        // Without the others it still works: no sound, no notification, or USB only.
        if (wanted.isEmpty()) CameraService.start(this) else requestPermissions(wanted.toTypedArray(), 1)
    }

    override fun onRequestPermissionsResult(code: Int, permissions: Array<String>, results: IntArray) {
        if (permissions.isEmpty()) return // interrupted; asked again next time
        if (granted(Manifest.permission.CAMERA)) return CameraService.start(this)
        AlertDialog.Builder(this).setTitle("Sightline needs the camera")
            .setMessage("Allow the camera in the app's settings, then come back and press Start.")
            .setPositiveButton("Open settings") { _, _ ->
                startActivity(Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.fromParts("package", packageName, null)))
            }.setNegativeButton("Not now", null).show()
    }

    // ---- picture ----

    override fun surfaceCreated(h: SurfaceHolder) = Unit

    override fun surfaceChanged(h: SurfaceHolder, format: Int, w: Int, height: Int) {
        surface = h
        shownOn = null
        attach()
    }

    override fun surfaceDestroyed(h: SurfaceHolder) {
        surface = null
        shownOn?.setPreview(null, 0, 0)
        shownOn = null
    }

    private fun attach() {
        val e = CameraService.engine
        val s = surface
        if (e == null || s == null || e === shownOn) return
        shownOn = e
        e.setPreview(s.surface, s.surfaceFrame.width(), s.surfaceFrame.height())
    }

    @SuppressLint("ClickableViewAccessibility") // focusing on a spot has no keyboard equivalent
    private fun focusOn(v: View, ev: MotionEvent): Boolean {
        val e = CameraService.engine ?: return false
        if (ev.action != MotionEvent.ACTION_UP) return true
        if ("auto" !in e.caps.camera(e.settings.cameraId)!!.focusModes) return true
        // The picture sits centred in the view, with black bars around it.
        val w = minOf(v.width.toFloat(), v.height * e.aspect)
        val h = w / e.aspect
        val x = (ev.x - (v.width - w) / 2) / w
        val y = (ev.y - (v.height - h) / 2) / h
        if (x !in 0f..1f || y !in 0f..1f) return true
        apply(JSONObject().put("focus", JSONObject().put("mode", "auto").put("point", JSONArray(listOf(x.toDouble(), y.toDouble())))))
        return true
    }

    // ---- status ----

    private fun show() {
        attach()
        val e = CameraService.engine
        findViewById<TextView>(R.id.status).text = if (e == null) "The camera is off" else CameraService.summary(e)
        findViewById<TextView>(R.id.usb).text = "USB: " + path(e, Wire.USB, e?.overUsb)
        findViewById<TextView>(R.id.wifi).text = "Wi-Fi: " + path(e, Wire.WIFI, e?.paths?.get(Wire.WIFI))
        findViewById<TextView>(R.id.web).run { text = e?.webNote(); visibility = if (text.isEmpty()) View.GONE else View.VISIBLE }
        findViewById<Button>(R.id.power).text = if (e == null) "Start" else "Stop"
        findViewById<View>(R.id.hub).isEnabled = e != null
        findViewById<View>(R.id.settings).isEnabled = e != null
        val needs = e?.paths?.get(Wire.WIFI)?.state == PathState.NEEDS_PIN
        // Over USB the hub pairs the phone by itself, so do not bother anyone then.
        if (needs && !askedPin && e?.overUsb?.state != PathState.ACTIVE) askPin()
        if (!needs) askedPin = false
    }

    private fun path(e: Engine?, kind: String, p: Engine.PathStatus?): String {
        if (e == null || p == null) return "off"
        return when (p.state) {
            PathState.OFF -> if (kind == Wire.WIFI) "looking for a hub on this network" else "off"
            PathState.SEARCHING -> if (kind == Wire.USB) "not connected" else "trying ${e.chosen?.host ?: "the hub"}"
            PathState.STANDBY -> "ready to take over"
            PathState.ACTIVE -> "streaming"
            PathState.NEEDS_PIN -> "needs the hub PIN"
            PathState.OTHER_HUB -> "leads to another hub"
        }
    }

    // ---- dialogs ----

    private fun askPin() {
        val e = CameraService.engine ?: return
        askedPin = true
        val input = EditText(this).apply {
            inputType = InputType.TYPE_CLASS_NUMBER or InputType.TYPE_NUMBER_VARIATION_PASSWORD
            hint = "PIN"
        }
        AlertDialog.Builder(this).setTitle("Pair with ${e.chosen?.name?.ifEmpty { null } ?: "the hub"}")
            .setMessage(e.paths[Wire.WIFI]?.detail?.replaceFirstChar(Char::uppercase)?.plus(". The PIN is in the hub's settings file; plugging in USB pairs without it."))
            .setView(padded(input))
            .setPositiveButton("Pair") { _, _ -> askedPin = false; e.setPin(input.text.toString().trim()) }
            .setNegativeButton("Not now", null).show()
    }

    private fun pickHub() {
        val e = CameraService.engine ?: return
        if (e.paths[Wire.WIFI]?.state == PathState.NEEDS_PIN) return askPin()
        val hubs = e.found.values.sortedBy { it.name }
        val current = e.chosen
        val labels = hubs.map { it.name + " (${it.host})" + if (it.id == current?.id) " ✓" else "" } + "Type an address…"
        AlertDialog.Builder(this).setTitle(if (hubs.isEmpty()) "No hubs found on this network" else "Hub")
            .setItems(labels.toTypedArray()) { _, i ->
                val h = hubs.getOrNull(i)
                if (h == null) typeAddress(e) else e.choose(SavedHub(h.id, h.name, h.host, h.port))
            }.show()
    }

    private fun typeAddress(e: Engine) {
        val input = EditText(this).apply {
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_URI
            hint = "192.168.1.10"
            setText(e.chosen?.host.orEmpty())
        }
        AlertDialog.Builder(this).setTitle("Hub address").setView(padded(input))
            .setPositiveButton("Connect") { _, _ ->
                val text = input.text.toString().trim().removePrefix("http://").trimEnd('/')
                val port = text.substringAfter(':', "").toIntOrNull() ?: Store.DEFAULT_PORT
                val host = text.substringBefore(':')
                if (host.isEmpty() || port !in 1..65535) toast("That is not an address") else e.choose(SavedHub("", "", host, port))
            }.setNegativeButton("Cancel", null).show()
    }

    private fun openSettings() {
        val e = CameraService.engine ?: return
        val s = e.settings
        val cam = e.caps.camera(s.cameraId)!!
        val list = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        val picks = ArrayList<() -> Unit>()
        val cmd = JSONObject()

        fun <T> pick(label: String, key: String, options: List<Pair<T, String>>, now: T) {
            val spinner = Spinner(this).apply {
                adapter = ArrayAdapter(context, android.R.layout.simple_spinner_dropdown_item, options.map { it.second })
                setSelection(options.indexOfFirst { it.first == now }.coerceAtLeast(0))
                contentDescription = label
            }
            list.addView(TextView(this).apply { text = label })
            list.addView(spinner)
            picks += { options[spinner.selectedItemPosition].first.let { if (it != now) cmd.put(key, it) } }
        }

        fun toggle(label: String, key: String, now: Boolean, value: (Boolean) -> Any = { it }) {
            val v = Switch(this).apply { text = label; isChecked = now; minHeight = dp(48) }
            list.addView(v)
            picks += { if (v.isChecked != now) cmd.put(key, value(v.isChecked)) }
        }

        pick("Camera", "camera_id", e.caps.cameras.map { it.id to it.name }, s.cameraId)
        pick("Size", "size", cam.sizes.keys.map { it to it.replace("x", " × ") }, s.size)
        pick("Frames per second", "fps", cam.fps.map { it to "$it" }, s.fps)
        pick("Format", "codec", e.caps.codecs.map { it to if (it == "h265") "H.265 (smaller, fewer players)" else "H.264 (plays everywhere)" }, s.codec)
        pick("Quality", "bitrate", (listOf(4, 8, 12, 20, 40).map { it * 1_000_000 }.filter { it <= e.caps.maxBitrate } + s.bitrate).distinct().sorted().map { it to "%.0f Mbit/s".format(it / 1e6) }, s.bitrate)
        toggle("Microphone", "mic", s.mic)
        if (cam.torch) toggle("Light", "torch", s.torch)
        if (cam.stabilization) toggle("Stabilization", "stabilization", s.stabilization) { if (it) "on" else "off" }
        val store = Store(this)
        val keep = Switch(this).apply { text = "Keep recordings on the phone after copying them to the hub"; isChecked = store.keepAfterUpload; minHeight = dp(48) }
        val ease = Switch(this).apply { text = "Lower the quality when the phone gets hot"; isChecked = store.easeWhenHot; minHeight = dp(48) }
        val web = Switch(this).apply { text = "Watch in a browser without a hub. Anyone on the same network can then see the picture and your recordings; the controls need a PIN."; isChecked = store.standalone; minHeight = dp(48) }
        list.addView(web)
        picks += { e.setStandalone(web.isChecked) }
        list.addView(keep)
        list.addView(ease)
        picks += { store.keepAfterUpload = keep.isChecked; store.easeWhenHot = ease.isChecked }
        list.addView(TextView(this).apply { text = "Version ${BuildConfig.VERSION_NAME}. More controls are in the hub's web page." })

        AlertDialog.Builder(this).setTitle("Settings").setView(ScrollView(this).apply { addView(padded(list)) })
            .setPositiveButton("Save") { _, _ -> picks.forEach { it() }; if (cmd.length() > 0) apply(cmd) }
            .setNegativeButton("Cancel", null).show()
    }

    private fun apply(cmd: JSONObject) { CameraService.engine?.set(cmd)?.let(::toast) }

    private fun toast(text: String) = Toast.makeText(this, text, Toast.LENGTH_LONG).show()

    private fun dp(n: Int) = (n * resources.displayMetrics.density).toInt()

    private fun padded(v: View) = LinearLayout(this).apply {
        orientation = LinearLayout.VERTICAL
        setPadding(dp(24), dp(8), dp(24), dp(8))
        addView(v)
    }
}
