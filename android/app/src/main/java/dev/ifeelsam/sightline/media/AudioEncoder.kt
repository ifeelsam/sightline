package dev.ifeelsam.sightline.media

import android.annotation.SuppressLint
import android.media.AudioFormat
import android.media.AudioRecord
import android.media.MediaCodec
import android.media.MediaCodecInfo
import android.media.MediaFormat
import android.media.MediaRecorder
import android.os.Process
import android.util.Log
import kotlin.concurrent.thread

/**
 * Microphone to AAC-LC, 48 kHz mono. While [mic] is off the microphone is
 * released and silence is sent instead, so the stream (and any recording of it)
 * keeps its audio track.
 */
class AudioEncoder(private val bitrate: Int, @Volatile var mic: Boolean, private val out: Output) {
    interface Output {
        fun onConfig(asc: ByteArray)
        fun onFrame(ptsUs: Long, data: ByteArray)
    }

    @Volatile private var running = true
    private val worker = thread(name = "audio-encoder") { work() }

    private fun work() {
        Process.setThreadPriority(Process.THREAD_PRIORITY_URGENT_AUDIO)
        val codec = MediaCodec.createEncoderByType(MediaFormat.MIMETYPE_AUDIO_AAC)
        var record: AudioRecord? = null
        try {
            codec.configure(
                MediaFormat.createAudioFormat(MediaFormat.MIMETYPE_AUDIO_AAC, RATE, 1).apply {
                    setInteger(MediaFormat.KEY_AAC_PROFILE, MediaCodecInfo.CodecProfileLevel.AACObjectLC)
                    setInteger(MediaFormat.KEY_BIT_RATE, bitrate)
                    setInteger(MediaFormat.KEY_MAX_INPUT_SIZE, FRAME_BYTES)
                },
                null, null, MediaCodec.CONFIGURE_FLAG_ENCODE,
            )
            codec.start()
            val pcm = ByteArray(FRAME_BYTES)
            val info = MediaCodec.BufferInfo()
            var pts = System.nanoTime() / 1000
            while (running) {
                if (mic != (record != null)) {
                    record?.release()
                    record = if (mic) open() else null
                    if (mic && record == null) Thread.sleep(200) // in use elsewhere: silence, and try again
                }
                val got = record?.read(pcm, 0, pcm.size) ?: 0
                if (got < pcm.size) {
                    if (got < 0) { record?.release(); record = null }
                    pcm.fill(0)
                    val ahead = pts + FRAME_US - System.nanoTime() / 1000
                    if (ahead > 0) Thread.sleep(ahead / 1000)
                }
                // Count samples for even timestamps; follow the clock if they drift apart.
                val now = System.nanoTime() / 1000 - FRAME_US
                pts = if (kotlin.math.abs(now - pts - FRAME_US) > MAX_DRIFT_US) maxOf(now, pts + 1) else pts + FRAME_US
                val i = codec.dequeueInputBuffer(20_000)
                if (i >= 0) {
                    codec.getInputBuffer(i)!!.put(pcm)
                    codec.queueInputBuffer(i, 0, pcm.size, pts, 0)
                }
                drain(codec, info)
            }
        } catch (e: IllegalStateException) {
            Log.e("AudioEncoder", "audio stopped", e)
        } finally {
            record?.release()
            codec.release()
        }
    }

    private fun drain(codec: MediaCodec, info: MediaCodec.BufferInfo) {
        while (true) {
            val i = codec.dequeueOutputBuffer(info, 0)
            if (i == MediaCodec.INFO_OUTPUT_FORMAT_CHANGED) {
                val csd = codec.outputFormat.getByteBuffer("csd-0") ?: continue
                out.onConfig(ByteArray(csd.remaining()).also { csd.duplicate().get(it) })
            } else if (i >= 0) {
                if (info.size > 0 && info.flags and MediaCodec.BUFFER_FLAG_CODEC_CONFIG == 0) {
                    val b = codec.getOutputBuffer(i)!!
                    b.position(info.offset)
                    out.onFrame(info.presentationTimeUs, ByteArray(info.size).also { b.get(it) })
                }
                codec.releaseOutputBuffer(i, false)
            } else {
                return
            }
        }
    }

    @SuppressLint("MissingPermission") // only created once the permission is there
    private fun open(): AudioRecord? {
        val min = AudioRecord.getMinBufferSize(RATE, AudioFormat.CHANNEL_IN_MONO, AudioFormat.ENCODING_PCM_16BIT)
        val r = AudioRecord(MediaRecorder.AudioSource.CAMCORDER, RATE, AudioFormat.CHANNEL_IN_MONO, AudioFormat.ENCODING_PCM_16BIT, maxOf(min, 4 * FRAME_BYTES))
        if (r.state != AudioRecord.STATE_INITIALIZED) {
            r.release()
            return null
        }
        r.startRecording()
        return r
    }

    fun release() {
        running = false
        worker.join(500)
    }

    companion object {
        const val RATE = 48_000
        private const val FRAME_BYTES = 2048
        private const val FRAME_US = 1024 * 1_000_000L / RATE
        private const val MAX_DRIFT_US = 60_000
    }
}
