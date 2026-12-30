package dev.ifeelsam.sightline.link

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class ResumeBufferTest {
    private var seq = 0L
    private fun unit(key: Boolean, size: Int = 10, track: Int = Wire.VIDEO) =
        MediaUnit(track, Wire.FRAME, key, seq++, 0, ByteArray(size))

    @Test fun startsAtAKeyframeAndDropsWholeGroups() {
        val b = ResumeBuffer(100)
        b.add(unit(false))
        b.add(unit(true, track = Wire.AUDIO))
        assertTrue(b.isEmpty)
        repeat(30) { b.add(unit(it % 5 == 0)) }
        assertEquals("first is a keyframe", 0L, (b.first - 2) % 5)
        assertEquals(seq, b.end)
        assertTrue("bounded: ${b.bytes}", b.bytes <= 150)
        assertEquals(27L, b.newestKey())
        for (s in b.first until b.end) assertEquals(s, b[s]!!.seq)
        assertNull(b[b.first - 1])
        assertNull(b[b.end])
    }

    @Test fun oneEndlessGroupCannotGrowForever() {
        val b = ResumeBuffer(100)
        assertTrue(b.add(unit(true)))
        assertFalse((0..30).all { b.add(unit(false)) })
        assertTrue(b.bytes <= 200)
    }
}
