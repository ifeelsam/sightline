package dev.ifeelsam.sightline.media

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File
import java.nio.ByteBuffer

class FragmentWriterTest {
    private class Box(val type: String, val start: Int, val end: Int)

    private fun boxes(b: ByteArray, from: Int, to: Int): List<Box> = buildList {
        var at = from
        while (at < to) {
            val size = ByteBuffer.wrap(b).getInt(at)
            add(Box(String(b, at + 4, 4), at + 8, at + size))
            at += size
        }
        assertEquals("boxes fill the file", to, at)
    }

    private val sets = "0000000167640028acd940780227e5c0440000000168ebe3cb22c0".chunked(2).map { it.toInt(16).toByte() }.toByteArray()

    /** Start and total length of every track fragment, in ticks. */
    private fun timeline(b: ByteArray): Map<Int, List<Pair<Long, Long>>> {
        val out = HashMap<Int, MutableList<Pair<Long, Long>>>()
        val buf = ByteBuffer.wrap(b)
        for (moof in boxes(b, 0, b.size).filter { it.type == "moof" }) for (traf in boxes(b, moof.start, moof.end).filter { it.type == "traf" }) {
            val parts = boxes(b, traf.start, traf.end).associateBy { it.type }
            val trun = parts.getValue("trun").start
            val total = (0 until buf.getInt(trun + 4)).sumOf { buf.getInt(trun + 12 + it * 12).toLong() }
            out.getOrPut(buf.getInt(parts.getValue("tfhd").start + 4)) { ArrayList() } += buf.getLong(parts.getValue("tfdt").start + 4) to total
        }
        return out
    }

    @Test fun nothingIsLostBetweenFragments() {
        val f = File.createTempFile("rec", ".mp4").apply { deleteOnExit() }
        val w = FragmentWriter(f, Mp4.Track("h264", sets, 640, 360), Mp4.Track("aac", byteArrayOf(0x11, 0x88.toByte()), sampleRate = 48000, channels = 1))
        w.audio(0, ByteArray(5))
        w.video(false, 10_000, byteArrayOf(0, 0, 0, 1, 0x41, 1)) // before the first keyframe: skipped
        var sound = 0
        for (n in 0 until 95) {
            val pts = 1_000_000 + n * 33_333L
            w.video(n % 30 == 0, pts, byteArrayOf(0, 0, 0, 1, if (n % 30 == 0) 0x65 else 0x41, 1, 2))
            while (1_000_000 + sound * 21_333L < pts) w.audio(1_000_000 + sound++ * 21_333L, ByteArray(5))
        }
        assertTrue(w.finish())
        val t = timeline(f.readBytes())
        assertEquals(4, t.getValue(1).size)
        for ((id, parts) in t) {
            assertEquals(0L, parts[0].first)
            parts.zipWithNext { a, b -> assertEquals("track $id has a gap", a.first + a.second, b.first) }
        }
        assertEquals(95 * 3000.0, t.getValue(1).sumOf { it.second }.toDouble(), 100.0)
        assertEquals(sound * 1024.0, t.getValue(2).sumOf { it.second }.toDouble(), 1100.0)
        assertEquals(f.length(), w.bytes)
    }

    @Test fun nothingRecorded() {
        val f = File.createTempFile("rec", ".mp4").apply { deleteOnExit() }
        assertFalse(FragmentWriter(f, Mp4.Track("h264", sets, 640, 360), null).finish())
    }
}
