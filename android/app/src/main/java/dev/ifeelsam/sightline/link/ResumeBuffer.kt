package dev.ifeelsam.sightline.link

/**
 * One encoded frame or codec config. [streams] (configs only) is the "streams"
 * event that describes the stream from here on.
 */
class MediaUnit(
    val track: Int,
    val kind: Int,
    val key: Boolean,
    val seq: Long,
    val pts: Long,
    val data: ByteArray,
    val streams: String? = null,
)

/**
 * The most recent media, so a path switch can resend what was in flight. It
 * always starts at a video keyframe and has no gaps in [MediaUnit.seq]. Not
 * thread-safe: CameraClient guards it.
 */
class ResumeBuffer(private val limit: Int) {
    private val units = ArrayDeque<MediaUnit>()
    var bytes = 0
        private set

    val isEmpty get() = units.isEmpty()
    val first get() = units.first().seq
    val end get() = units.last().seq + 1

    /** Returns false when even one group of pictures is far too big and had to go. */
    fun add(u: MediaUnit): Boolean {
        val key = isKey(u)
        if (units.isEmpty() && !key) return true
        if (key) trim()
        units.addLast(u)
        bytes += u.data.size
        if (bytes <= 2 * limit) return true
        units.clear()
        bytes = 0
        return false
    }

    /** Drops whole groups of pictures from the front while over the limit. */
    private fun trim() {
        while (bytes > limit) {
            do bytes -= units.removeFirst().data.size while (units.isNotEmpty() && !isKey(units.first()))
        }
    }

    operator fun get(seq: Long): MediaUnit? =
        if (units.isEmpty() || seq < first || seq >= end) null else units[(seq - first).toInt()]

    fun newestKey(): Long? = units.lastOrNull(::isKey)?.seq

    private fun isKey(u: MediaUnit) = u.track == Wire.VIDEO && u.kind == Wire.FRAME && u.key
}
