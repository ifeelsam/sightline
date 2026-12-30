package dev.ifeelsam.sightline.media

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Test
import java.io.File

/** The app and the hub must write the same MP4; see server/internal/mp4/golden_test.go. */
class Mp4Test {
    private val golden = JSONObject(File("../../server/internal/mp4/testdata/golden.json").readText())
    private fun hex(b: ByteArray) = b.joinToString("") { "%02x".format(it) }
    private fun bytes(s: String) = s.chunked(2).map { it.toInt(16).toByte() }.toByteArray()
    private fun track(codec: String, config: String) =
        if (codec == "aac") Mp4.Track(codec, bytes(config), sampleRate = 48000, channels = 1) else Mp4.Track(codec, bytes(config), 1920, 1080)

    @Test fun sameHeadersAsTheHub() {
        val list = golden.getJSONArray("tracks")
        val tracks = (0 until list.length()).map { i ->
            val g = list.getJSONObject(i)
            track(g.getString("codec"), g.getString("config")).also {
                assertEquals(g.getString("string"), Mp4.codecString(it))
                assertEquals(g.getString("init"), hex(Mp4.init(listOf(it))))
            }
        }
        assertEquals(golden.getString("init"), hex(Mp4.init(listOf(tracks.first(), tracks.last()))))
    }

    @Test fun sameFragmentsAsTheHub() {
        val samples = listOf(
            listOf(Mp4.Sample(byteArrayOf(1, 2, 3), 3000, true), Mp4.Sample(byteArrayOf(4), 3003, false)),
            listOf(Mp4.Sample(byteArrayOf(5, 6), 1024, true)),
        )
        val out = Mp4.fragment(7, samples, longArrayOf(90000, 48000)) + samples.flatten().map { it.data }.reduce(ByteArray::plus)
        assertEquals(golden.getString("fragment"), hex(out))
        val au = golden.getJSONObject("access_unit")
        assertEquals(au.getString("mp4"), hex(Mp4.lengthPrefixed("h264", bytes(au.getString("annexb")))))
    }
}
