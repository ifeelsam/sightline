package dev.ifeelsam.sightline.link

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayOutputStream
import java.io.IOException
import java.io.InputStream
import java.nio.ByteBuffer

class AccessoryLinkTest {
    /** Like Android's driver: each read returns one transfer, and what does not fit is lost. */
    private class Cable(vararg transfers: ByteArray) : InputStream() {
        private val left = ArrayDeque(transfers.toList())
        override fun read() = throw AssertionError("one byte at a time loses data")
        override fun read(b: ByteArray, off: Int, len: Int): Int {
            val t = left.removeFirstOrNull() ?: return -1
            assertTrue("room for a whole transfer", len >= 16384)
            t.copyInto(b, off)
            return t.size
        }
    }

    private fun message(type: Int, body: ByteArray) = ByteBuffer.allocate(8 + body.size).put(type.toByte()).put(0).putShort(0).putInt(body.size).put(body).array()

    private val soon get() = System.nanoTime() + 1_000_000_000

    @Test fun skipsLeftoversAndJoinsTransfers() {
        val big = message(Wire.CONTROL, ByteArray(40000) { it.toByte() })
        val link = AccessoryLink(
            Cable("end of an old message".toByteArray(), message(Wire.PING, ByteArray(16)), message(Wire.WELCOME, "{}".toByteArray()) + message(Wire.PING, ByteArray(16)),
                big.copyOfRange(0, 16384), ByteArray(0), big.copyOfRange(16384, 32768), big.copyOfRange(32768, big.size)),
            ByteArrayOutputStream(), {},
        )
        link.sync(soon)
        val r = WireReader(link.input)
        assertEquals(Wire.WELCOME, r.read().type)
        assertEquals(Wire.PING, r.read().type)
        assertArrayEquals(big.copyOfRange(8, big.size), r.read().payload)
        assertThrows(IOException::class.java) { r.read() } // unplugged
    }

    @Test fun givesUpWithoutAnAnswer() {
        val link = AccessoryLink(Cable(message(Wire.PING, ByteArray(16)), message(Wire.PING, ByteArray(16))), ByteArrayOutputStream(), {})
        assertThrows(IOException::class.java) { link.sync(System.nanoTime() - 1) }
    }

    @Test fun neverSendsOnlyFullPackets() {
        val sizes = ArrayList<Int>()
        val all = ByteArrayOutputStream()
        val to = object : java.io.OutputStream() {
            override fun write(b: Int) = throw AssertionError()
            override fun write(b: ByteArray, off: Int, len: Int) { sizes += len; all.write(b, off, len) }
        }
        val data = ByteArray(65536) { (it * 7).toByte() }
        AccessoryLink(Cable(), to) {}.output.write(data)
        assertArrayEquals(data, all.toByteArray())
        assertTrue("$sizes", sizes.all { it % 512 != 0 && it <= 16384 })
    }
}
