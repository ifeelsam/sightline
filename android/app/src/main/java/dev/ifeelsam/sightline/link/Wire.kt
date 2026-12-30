package dev.ifeelsam.sightline.link

import java.io.DataInputStream
import java.io.IOException
import java.io.InputStream

/** Sightline Wire Protocol framing (docs/PROTOCOL.md, server/internal/wire). */
object Wire {
    const val HELLO = 0x01
    const val WELCOME = 0x02
    const val CONTROL = 0x03
    const val EVENT = 0x04
    const val MEDIA = 0x10
    const val PING = 0x20
    const val PONG = 0x21
    const val FILE_OFFER = 0x30
    const val FILE_ACCEPT = 0x31
    const val FILE_CHUNK = 0x32
    const val FILE_DONE = 0x33
    const val FILE_ACK = 0x34
    const val BYE = 0x7f

    const val VIDEO = 0
    const val AUDIO = 1
    const val CONFIG = 0
    const val FRAME = 1

    const val HEADER = 8
    const val MEDIA_HEADER = 20
    const val CHUNK_HEADER = 12

    /** The hub only sends small JSON, so a phone never needs to accept more. */
    const val MAX_INCOMING = 1 shl 20

    const val ACCESSORY = "usb-aoa"
    const val USB = "usb-adb"
    const val WIFI = "wifi"

    fun rank(path: String) = when (path) {
        ACCESSORY -> 3
        USB -> 2
        WIFI -> 1
        else -> 0
    }
}

class Message(val type: Int, val payload: ByteArray = EMPTY) {
    constructor(type: Int, json: String) : this(type, json.toByteArray())

    companion object {
        private val EMPTY = ByteArray(0)
    }
}

class WireReader(stream: InputStream) {
    private val input = DataInputStream(stream.buffered())

    fun read(): Message {
        val type = input.readUnsignedByte()
        input.skipBytes(3)
        val size = input.readInt()
        if (size !in 0..Wire.MAX_INCOMING) throw IOException("bad message size $size")
        return Message(type, ByteArray(size).also(input::readFully))
    }
}
