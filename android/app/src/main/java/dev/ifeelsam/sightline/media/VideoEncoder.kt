package dev.ifeelsam.sightline.media

import android.media.MediaCodec
import android.media.MediaCodecInfo
import android.media.MediaCodecInfo.CodecCapabilities
import android.media.MediaCodecInfo.EncoderCapabilities
import android.media.MediaCodecList
import android.media.MediaFormat
import android.os.Bundle
import android.os.Handler
import android.os.HandlerThread
import android.util.Log
import android.view.Surface

/** Hardware H.264/H.265 from a surface. Output is Annex-B, as the hub expects. */
class VideoEncoder(
    codec: String,
    width: Int,
    height: Int,
    fps: Int,
    bitrate: Int,
    keyframeInterval: Int,
    private val out: Output,
) {
    interface Output {
        fun onConfig(data: ByteArray)
        fun onFrame(key: Boolean, ptsUs: Long, data: ByteArray)
        fun onError(message: String)
    }

    private val thread = HandlerThread("video-encoder").apply { start() }
    private val encoder: MediaCodec
    val surface: Surface

    @Volatile private var stopped = false

    init {
        val mime = MIME.getValue(codec)
        val format = MediaFormat.createVideoFormat(mime, width, height).apply {
            setInteger(MediaFormat.KEY_COLOR_FORMAT, CodecCapabilities.COLOR_FormatSurface)
            setInteger(MediaFormat.KEY_BIT_RATE, bitrate)
            setInteger(MediaFormat.KEY_FRAME_RATE, fps)
            setInteger(MediaFormat.KEY_I_FRAME_INTERVAL, keyframeInterval)
            setInteger(MediaFormat.KEY_PRIORITY, 0) // real time
            setInteger(MediaFormat.KEY_LATENCY, 1)
            setInteger(MediaFormat.KEY_MAX_B_FRAMES, 0)
            setInteger(MediaFormat.KEY_COLOR_STANDARD, MediaFormat.COLOR_STANDARD_BT709)
            setInteger(MediaFormat.KEY_COLOR_RANGE, MediaFormat.COLOR_RANGE_LIMITED)
            setInteger(MediaFormat.KEY_COLOR_TRANSFER, MediaFormat.COLOR_TRANSFER_SDR_VIDEO)
        }
        encoder = MediaCodec.createByCodecName(find(mime).name)
        try {
            val caps = encoder.codecInfo.getCapabilitiesForType(mime)
            if (caps.encoderCapabilities?.isBitrateModeSupported(EncoderCapabilities.BITRATE_MODE_CBR) == true) {
                format.setInteger(MediaFormat.KEY_BITRATE_MODE, EncoderCapabilities.BITRATE_MODE_CBR)
            }
            encoder.setCallback(Callbacks(), Handler(thread.looper))
            encoder.configure(format, null, null, MediaCodec.CONFIGURE_FLAG_ENCODE)
            surface = encoder.createInputSurface()
            encoder.start()
        } catch (e: Exception) {
            encoder.release()
            thread.quitSafely()
            throw e
        }
    }

    private inner class Callbacks : MediaCodec.Callback() {
        override fun onInputBufferAvailable(codec: MediaCodec, index: Int) = Unit

        override fun onOutputFormatChanged(codec: MediaCodec, format: MediaFormat) {
            // csd-0 and csd-1 are the parameter sets, already in Annex-B.
            val parts = listOf("csd-0", "csd-1").mapNotNull { format.getByteBuffer(it) }
            val data = ByteArray(parts.sumOf { it.remaining() })
            var at = 0
            for (p in parts) at += p.remaining().also { p.duplicate().get(data, at, it) }
            if (!stopped) out.onConfig(data)
        }

        override fun onOutputBufferAvailable(codec: MediaCodec, index: Int, info: MediaCodec.BufferInfo) {
            if (stopped) return
            try {
                if (info.size > 0 && info.flags and MediaCodec.BUFFER_FLAG_CODEC_CONFIG == 0) {
                    val buffer = codec.getOutputBuffer(index) ?: return
                    buffer.position(info.offset)
                    // The one copy per frame: the resume buffer has to own it.
                    val data = ByteArray(info.size).also { buffer.get(it) }
                    out.onFrame(info.flags and MediaCodec.BUFFER_FLAG_KEY_FRAME != 0, info.presentationTimeUs, data)
                }
                codec.releaseOutputBuffer(index, false)
            } catch (e: IllegalStateException) {
                if (!stopped) Log.w("VideoEncoder", e)
            }
        }

        override fun onError(codec: MediaCodec, e: MediaCodec.CodecException) {
            if (!stopped) out.onError(e.diagnosticInfo)
        }
    }

    fun setBitrate(bps: Int) = set(MediaCodec.PARAMETER_KEY_VIDEO_BITRATE, bps)

    fun requestKeyframe() = set(MediaCodec.PARAMETER_KEY_REQUEST_SYNC_FRAME, 0)

    private fun set(key: String, value: Int) {
        runCatching { encoder.setParameters(Bundle().apply { putInt(key, value) }) }
    }

    /** Stop drawing to [surface] first. */
    fun release() {
        stopped = true
        runCatching { encoder.stop() }
        encoder.release()
        surface.release()
        thread.quitSafely()
        if (Thread.currentThread() !== thread) thread.join(1000) // no more output after this
    }

    companion object {
        private val MIME = mapOf("h264" to MediaFormat.MIMETYPE_VIDEO_AVC, "h265" to MediaFormat.MIMETYPE_VIDEO_HEVC)

        /** Best encoder for a type: hardware if there is one. */
        private fun find(mime: String): MediaCodecInfo = encoders(mime).let { all -> all.firstOrNull { it.isHardwareAccelerated } ?: all.first() }

        private fun encoders(mime: String) = MediaCodecList(MediaCodecList.REGULAR_CODECS).codecInfos.filter { i ->
            i.isEncoder && !i.isAlias && i.supportedTypes.any { it.equals(mime, true) }
        }

        /** Codecs worth offering: H.264 always, H.265 only in hardware. */
        fun codecs(): List<String> = MIME.filter { (name, mime) -> encoders(mime).any { it.isHardwareAccelerated || name == "h264" } }.keys.toList()

        /** Limits of the H.264 encoder, which every phone has. */
        fun limits(): MediaCodecInfo.VideoCapabilities = find(MediaFormat.MIMETYPE_VIDEO_AVC).getCapabilitiesForType(MediaFormat.MIMETYPE_VIDEO_AVC).videoCapabilities!!
    }
}
