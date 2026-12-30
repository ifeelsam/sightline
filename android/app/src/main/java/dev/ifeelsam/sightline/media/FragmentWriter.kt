package dev.ifeelsam.sightline.media

import java.io.File
import java.io.FileOutputStream
import java.io.IOException

/**
 * Writes a recording as fragmented MP4, about one second per fragment, so a
 * crash costs at most the last second. Video calls come from one thread and do
 * the writing; audio only queues, so a slow disk never holds up the live sound.
 */
class FragmentWriter(private val file: File, private val video: Mp4.Track, private val audio: Mp4.Track?) {
    private class Frame(val pts: Long, val key: Boolean, val data: ByteArray)

    private val out = FileOutputStream(file)
    private val pictures = ArrayList<Frame>()
    private val sounds = ArrayList<Frame>()
    private var number = 0
    private var start = -1L

    /** Bytes on disk so far. */
    @Volatile var bytes = 0L
        private set

    init {
        write(Mp4.init(listOfNotNull(video, audio)))
    }

    /** [frame] is Annex-B. The recording starts at the first keyframe. */
    fun video(key: Boolean, pts: Long, frame: ByteArray) {
        if (start < 0) {
            if (!key) return
            synchronized(sounds) { start = pts }
        }
        val f = Frame(pts, key, Mp4.lengthPrefixed(video.codec, frame))
        if (pictures.isNotEmpty() && (key || pts - pictures[0].pts > MAX_FRAGMENT_US)) flush(f)
        pictures += f
    }

    fun audio(pts: Long, frame: ByteArray) = synchronized(sounds) {
        if (audio != null && start in 0..pts) sounds += Frame(pts, true, frame)
    }

    /** Writes everything queued. [next] is the frame that follows, or null at the end. */
    private fun flush(next: Frame?) {
        val sound = synchronized(sounds) {
            // Each length comes from the frame after it, so keep the newest back.
            val n = if (next == null) sounds.size else sounds.size - 1
            if (n <= 0) emptyList() else sounds.subList(0, minOf(n + 1, sounds.size)).toList().also { sounds.subList(0, n).clear() }
        }
        val tracks = arrayListOf(samples(pictures, next, video.timescale, last = 0))
        val times = arrayListOf(ticks(pictures[0].pts, video.timescale))
        if (audio != null) {
            val held = if (next == null) null else sound.lastOrNull()
            tracks += samples(if (held == null) sound else sound.dropLast(1), held, audio.timescale, last = AAC_FRAME)
            times += if (sound.isEmpty()) 0 else ticks(sound[0].pts, audio.timescale)
        }
        pictures.clear()
        write(Mp4.fragment(++number, tracks, times.toLongArray()))
        for (t in tracks) for (s in t) write(s.data)
    }

    private fun samples(frames: List<Frame>, next: Frame?, scale: Int, last: Int): List<Mp4.Sample> = frames.mapIndexed { i, f ->
        val after = frames.getOrNull(i + 1) ?: next
        val length = when {
            after != null -> ticks(after.pts, scale) - ticks(f.pts, scale)
            last > 0 -> last.toLong()
            i > 0 -> ticks(f.pts, scale) - ticks(frames[i - 1].pts, scale)
            else -> scale / 30L
        }
        Mp4.Sample(f.data, length.coerceIn(1, Int.MAX_VALUE.toLong()).toInt(), f.key)
    }

    private fun ticks(pts: Long, scale: Int) = (pts - start) * scale / 1_000_000

    private fun write(b: ByteArray) {
        out.write(b)
        bytes += b.size
    }

    /** Returns false if nothing was recorded. */
    @Throws(IOException::class)
    fun finish(): Boolean = out.use {
        if (pictures.isNotEmpty()) flush(null)
        it.fd.sync()
        number > 0
    }

    private companion object {
        const val MAX_FRAGMENT_US = 2_000_000L
        const val AAC_FRAME = 1024
    }
}
