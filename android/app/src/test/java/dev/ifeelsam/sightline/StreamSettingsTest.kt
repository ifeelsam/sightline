package dev.ifeelsam.sightline

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test

class StreamSettingsTest {
    private fun cam(id: String, facing: String, sizes: Map<String, Int>, torch: Boolean, focus: List<String>) = CameraInfo(
        id, facing, facing, sizes, listOf(30, 60), 1f..8f, torch, focus, 10f, -2f..2f, 1 / 3f, true, false, 90,
    )
    private val caps = Caps(
        listOf(
            cam("1", "front", mapOf("1280x720" to 30), false, listOf("fixed")),
            cam("0", "back", mapOf("3840x2160" to 30, "1920x1080" to 60), true, listOf("continuous", "auto", "manual")),
        ),
        listOf("h264"), 40_000_000, true,
    )
    private val start = StreamSettings.restore(null, caps)
    private fun StreamSettings.set(json: String) = with(JSONObject(json), caps)

    @Test fun startsWithTheBackCamera() = assertEquals("0", start.cameraId)

    @Test fun keepsValuesInRange() {
        val s = start.set("""{"cmd":"set","id":3,"zoom":99,"bitrate":1,"exposure":{"ev":-9},"focus":{"mode":"auto","point":[0.25,2]}}""")
        assertEquals(8f, s.zoom)
        assertEquals(500_000, s.bitrate)
        assertEquals(-2f, s.ev)
        assertEquals(.25f to 1f, s.focusPoint)
        assertNull("a tap is not repeated", s.set("""{"zoom":2}""").focusPoint)
    }

    @Test fun refusesWhatTheCameraCannotDo() {
        for (bad in listOf("""{"size":"1x1"}""", """{"fps":31}""", """{"codec":"h265"}""", """{"size":"3840x2160","fps":60}""", """{"focus":{"mode":"locked"}}""", """{"camera_id":"9"}""", """{"dance":1}""")) {
            assertThrows(bad, BadSetting::class.java) { start.set(bad) }
        }
        assertEquals(60, start.set("""{"fps":60}""").fps)
    }

    @Test fun changingCameraFindsTheClosestFit() {
        val s = start.set("""{"torch":true,"fps":60,"zoom":3}""").set("""{"camera_id":"1"}""")
        assertEquals(listOf("1280x720", 30, 1f, "fixed"), listOf(s.size, s.fps, s.zoom, s.focusMode))
        assertFalse(s.torch)
    }

    @Test fun survivesARestart() {
        val s = start.set("""{"fps":60,"bitrate":20000000,"mic":false,"torch":true,"exposure":{"lock":true}}""")
        val again = StreamSettings.restore(s.json().toString(), caps)
        assertEquals(listOf(60, 20_000_000, false), listOf(again.fps, again.bitrate, again.mic))
        assertFalse("the light starts off", again.torch || again.aeLock)
        assertTrue(StreamSettings.restore("nonsense", caps) == start)
    }
}
