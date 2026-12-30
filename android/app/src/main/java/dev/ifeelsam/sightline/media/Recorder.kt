package dev.ifeelsam.sightline.media

import java.io.File
import java.io.IOException

/**
 * Records on the phone with an encoder of its own, so neither the network nor
 * changes to the live stream affect it. Give [surface] to the picture source
 * and stop drawing to it before [stop].
 */
class Recorder(
    val file: File,
    private val width: Int,
    private val height: Int,
    fps: Int,
    bitrate: Int,
    private val audio: Mp4.Track?,
    private val onBroken: (String) -> Unit,
) : VideoEncoder.Output {
    @Volatile private var writer: FragmentWriter? = null
    @Volatile private var broken = false
    private val encoder = VideoEncoder(CODEC, width, height, fps, bitrate, 1, this)
    val surface get() = encoder.surface
    val bytes get() = writer?.bytes ?: 0

    override fun onConfig(data: ByteArray) = guard {
        if (writer == null) writer = FragmentWriter(file, Mp4.Track(CODEC, data, width, height), audio)
    }

    override fun onFrame(key: Boolean, ptsUs: Long, data: ByteArray) = guard {
        writer?.video(key, ptsUs, data)
        // Finishing makes a second copy for a moment, so stop while one still fits.
        if (key && file.usableSpace < bytes + SPARE) throw IOException("the phone is nearly full")
    }

    override fun onError(message: String) = fail(message)

    /** Live sound, already encoded. Never blocks on the disk. */
    fun audio(ptsUs: Long, data: ByteArray) { writer?.audio(ptsUs, data) }

    private inline fun guard(block: () -> Unit) {
        if (broken) return
        try {
            block()
        } catch (e: IOException) {
            fail(e.message ?: "cannot write to the phone's storage")
        } catch (e: IllegalArgumentException) {
            fail(e.message ?: "the encoder sent something unexpected")
        }
    }

    private fun fail(why: String) {
        if (broken) return
        broken = true
        onBroken(why)
    }

    /** Returns false if there is nothing worth keeping. May take a moment. */
    fun stop(): Boolean {
        encoder.release()
        return try {
            writer?.finish() == true
        } catch (_: IOException) {
            bytes > 0 // disk full: what is there still plays
        }
    }

    companion object {
        /** Plays and uploads everywhere; H.265 does not. */
        const val CODEC = "h264"
        const val SPARE = 300L shl 20

        /** About half a bit per pixel: visually lossless for normal scenes. */
        fun bitrate(width: Int, height: Int, fps: Int): Int =
            (width.toLong() * height * fps / 2).coerceIn(10_000_000L, minOf(100_000_000L, VideoEncoder.limits().bitrateRange.upper.toLong())).toInt()
    }
}
