package dev.ifeelsam.sightline

import android.Manifest
import android.annotation.SuppressLint
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.content.pm.ServiceInfo
import android.graphics.drawable.Icon
import android.net.wifi.WifiManager
import android.os.Build
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.PowerManager
import android.service.quicksettings.TileService
import android.content.ComponentName
import android.util.Log
import dev.ifeelsam.sightline.link.PathState
import dev.ifeelsam.sightline.link.Wire

/** Keeps the camera streaming with the app in the background or the screen off. */
class CameraService : Service() {
    private val main = Handler(Looper.getMainLooper())
    private var wake: PowerManager.WakeLock? = null
    private var wifi: WifiManager.WifiLock? = null
    private var shown = ""

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, id: Int): Int {
        if (intent?.action == STOP) {
            stopSelf()
            return START_NOT_STICKY
        }
        if (engine != null) return START_STICKY
        val nm = getSystemService(NotificationManager::class.java)
        nm.createNotificationChannel(NotificationChannel(CHANNEL, "Camera", NotificationManager.IMPORTANCE_LOW))
        try {
            val mic = checkSelfPermission(Manifest.permission.RECORD_AUDIO) == PackageManager.PERMISSION_GRANTED
            val type = ServiceInfo.FOREGROUND_SERVICE_TYPE_CAMERA or if (mic) ServiceInfo.FOREGROUND_SERVICE_TYPE_MICROPHONE else 0
            if (Build.VERSION.SDK_INT >= 30) startForeground(NOTE, notification("Starting"), type) else startForeground(NOTE, notification("Starting"))
            engine = Engine(this, ::changed).also { it.start() }
            hold()
        } catch (e: Exception) {
            // Android does not let an app in the background take the camera, for
            // example when it restarts this service. One tap fixes it.
            Log.e("CameraService", "cannot start", e)
            nm.notify(NOTE + 1, builder("The camera is off. Tap to start it again.").setAutoCancel(true).build())
            stopSelf()
            return START_NOT_STICKY
        }
        nm.cancel(NOTE + 1)
        changed()
        return START_STICKY
    }

    @SuppressLint("WakelockTimeout") // held exactly as long as the camera runs
    private fun hold() {
        wake = getSystemService(PowerManager::class.java).newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "sightline:camera").apply { acquire() }
        @Suppress("DEPRECATION") // the replacement only works with the screen on
        wifi = getSystemService(WifiManager::class.java).createWifiLock(WifiManager.WIFI_MODE_FULL_HIGH_PERF, "sightline:camera").apply { acquire() }
    }

    override fun onDestroy() {
        engine?.stop()
        engine = null
        wake?.release()
        wifi?.release()
        changed()
    }

    /** Something people can see has changed. Any thread. */
    private fun changed() {
        main.post {
            onChange?.invoke()
            val e = engine
            val text = e?.let(::summary) ?: ""
            if (text == shown) return@post
            shown = text
            TileService.requestListeningState(this, ComponentName(this, CameraTile::class.java))
            if (e != null) getSystemService(NotificationManager::class.java).notify(NOTE, notification(text))
        }
    }

    private fun builder(text: String) = Notification.Builder(this, CHANNEL)
        .setSmallIcon(R.drawable.ic_camera).setContentTitle("Sightline").setContentText(text)
        .setContentIntent(PendingIntent.getActivity(this, 0, Intent(this, MainActivity::class.java), PendingIntent.FLAG_IMMUTABLE))

    private fun notification(text: String): Notification {
        val stop = PendingIntent.getService(this, 1, Intent(this, CameraService::class.java).setAction(STOP), PendingIntent.FLAG_IMMUTABLE)
        return builder(text).setOngoing(true).setOnlyAlertOnce(true)
            .addAction(Notification.Action.Builder(Icon.createWithResource(this, R.drawable.ic_camera), "Stop camera", stop).build())
            .apply { if (Build.VERSION.SDK_INT >= 31) setForegroundServiceBehavior(Notification.FOREGROUND_SERVICE_IMMEDIATE) }
            .build()
    }

    companion object {
        private const val CHANNEL = "camera"
        private const val NOTE = 1
        private const val STOP = "stop"

        /** The running camera, or null. Same process, so no binding needed. */
        @Volatile var engine: Engine? = null
            private set

        /** Called on the main thread; set while the app is on screen. */
        var onChange: (() -> Unit)? = null

        fun start(c: Context) { c.startForegroundService(Intent(c, CameraService::class.java)) }
        fun stop(c: Context) { c.stopService(Intent(c, CameraService::class.java)) }

        /** One line for the notification, the tile and the screen. */
        fun summary(e: Engine): String {
            e.problem?.let { return it }
            val usb = e.overUsb?.state
            fun state(kind: String) = e.paths[kind]?.state
            val hub = e.hubName ?: "the hub"
            return when {
                usb == PathState.ACTIVE -> "Streaming to $hub over USB" + if (state(Wire.WIFI) == PathState.STANDBY) ", Wi-Fi ready" else ""
                state(Wire.WIFI) == PathState.ACTIVE -> "Streaming to $hub over Wi-Fi" + if (usb == PathState.STANDBY) ", USB ready" else ""
                state(Wire.WIFI) == PathState.NEEDS_PIN -> "Enter the hub PIN to connect"
                else -> e.webNote()?.substringBefore('\n') ?: "Looking for the hub"
            }
        }
    }
}
