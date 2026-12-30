package dev.ifeelsam.sightline

import android.annotation.SuppressLint
import android.app.PendingIntent
import android.content.Intent
import android.os.Build
import android.service.quicksettings.Tile
import android.service.quicksettings.TileService

/** Quick Settings switch. Starting goes through the app, because Android only lets a visible app take the camera. */
class CameraTile : TileService() {
    override fun onStartListening() {
        qsTile?.apply {
            val e = CameraService.engine
            state = if (e != null) Tile.STATE_ACTIVE else Tile.STATE_INACTIVE
            subtitle = if (e != null) "On" else "Off"
            updateTile()
        }
    }

    @SuppressLint("StartActivityAndCollapseDeprecated")
    @Suppress("DEPRECATION")
    override fun onClick() {
        if (CameraService.engine != null) return CameraService.stop(this)
        val i = Intent(this, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        if (Build.VERSION.SDK_INT >= 34) startActivityAndCollapse(PendingIntent.getActivity(this, 2, i, PendingIntent.FLAG_IMMUTABLE))
        else startActivityAndCollapse(i)
    }
}
