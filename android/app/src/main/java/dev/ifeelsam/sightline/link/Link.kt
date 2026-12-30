package dev.ifeelsam.sightline.link

import java.io.Closeable
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import java.net.Socket

/** An open connection to a hub: a socket, or the USB cable itself. */
interface Link : Closeable {
    val input: InputStream
    val output: OutputStream

    /** Runs before the first message is read, for links that can hold leftovers. */
    fun sync(deadline: Long) = Unit
}

class SocketLink(private val socket: Socket) : Link {
    override val input: InputStream = socket.getInputStream()
    override val output: OutputStream = socket.getOutputStream()
    override fun close() = socket.close()
}

/**
 * The cable in accessory mode (see server/internal/aoa). One read returns one
 * USB transfer and needs room for a whole one. There is no "connect": both
 * sides skip what an earlier connection left behind.
 */
class AccessoryLink(from: InputStream, to: OutputStream, private val onClose: () -> Unit) : Link {
    private val transfers = Transfers(from)
    override val input: InputStream = transfers

    override val output = object : OutputStream() {
        override fun write(b: Int) = write(byteArrayOf(b.toByte()))

        /** The end of a transfer is a packet that is not full, so never send only full ones. */
        override fun write(b: ByteArray, off: Int, len: Int) {
            var at = off
            val end = off + len
            while (at < end) {
                var n = minOf(TRANSFER, end - at)
                if (n % PACKET == 0) n--
                to.write(b, at, n)
                at += n
            }
        }
    }

    override fun sync(deadline: Long) = transfers.skipToAnswer(deadline)

    override fun close() = onClose()

    private class Transfers(private val from: InputStream) : InputStream() {
        private val buf = ByteArray(TRANSFER)
        private var pos = 0
        private var end = 0

        private fun fill() {
            end = 0
            pos = 0
            end = from.read(buf)
            if (end < 0) throw IOException("unplugged")
        }

        override fun read(): Int {
            while (pos == end) fill()
            return buf[pos++].toInt() and 0xff
        }

        override fun read(b: ByteArray, off: Int, len: Int): Int {
            if (len == 0) return 0
            while (pos == end) fill()
            val n = minOf(len, end - pos)
            buf.copyInto(b, off, pos, pos + n)
            pos += n
            return n
        }

        fun skipToAnswer(deadline: Long) {
            while (true) {
                fill()
                val type = if (end > Wire.HEADER && buf[Wire.HEADER] == '{'.code.toByte()) buf[0].toInt() else -1
                if (type == Wire.WELCOME || type == Wire.BYE) return
                // The hub sends something twice a second, so this is noticed.
                if (System.nanoTime() > deadline) throw IOException("no answer from the hub")
            }
        }
    }

    private companion object {
        const val TRANSFER = 16 shl 10 // what Android's driver takes at once
        const val PACKET = 512 // USB 2; a full USB 3 packet is a multiple
    }
}
