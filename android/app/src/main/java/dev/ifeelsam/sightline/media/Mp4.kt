package dev.ifeelsam.sightline.media

import java.io.ByteArrayOutputStream

/**
 * Fragmented MP4, playable even if the app dies halfway. Same bytes as
 * server/internal/mp4 and h26x; Mp4Test checks that against shared data.
 */
object Mp4 {
    /** [config] is Annex-B parameter sets for video, the AudioSpecificConfig for AAC. */
    class Track(val codec: String, val config: ByteArray, val width: Int = 0, val height: Int = 0, val sampleRate: Int = 0, val channels: Int = 0) {
        val video get() = codec != "aac"
        val timescale get() = if (video) 90_000 else sampleRate
    }

    /** [data] is in MP4 form: see [lengthPrefixed]. */
    class Sample(val data: ByteArray, val duration: Int, val key: Boolean)

    private class Sets(var vps: ByteArray? = null, var sps: ByteArray? = null, var pps: ByteArray? = null)

    // ---- NAL units ----

    /** Zeros before a start code belong to it, not to the unit. */
    private fun trim(b: ByteArray, from: Int, to: Int): Int {
        var e = to
        while (e > from && b[e - 1] == 0.toByte()) e--
        return e
    }

    /** Calls [each] with the start and end of every NAL unit in an Annex-B buffer. */
    private inline fun split(b: ByteArray, each: (Int, Int) -> Unit) {
        var start = -1
        var i = 0
        while (i + 2 < b.size) {
            if (b[i + 2] > 1 || b[i + 2] < 0) { i += 3; continue } // no start code can include this byte
            if (b[i] == 0.toByte() && b[i + 1] == 0.toByte() && b[i + 2] == 1.toByte()) {
                if (start >= 0) trim(b, start, i).let { if (it > start) each(start, it) }
                i += 3
                start = i
            } else {
                i++
            }
        }
        if (start < 0) start = 0
        trim(b, start, b.size).let { if (it > start) each(start, it) }
    }

    private fun type(codec: String, first: Byte) = if (codec == "h265") first.toInt() shr 1 and 0x3f else first.toInt() and 0x1f

    private fun sets(t: Track) = Sets().also { p ->
        split(t.config) { from, to ->
            val n = t.config.copyOfRange(from, to)
            when (type(t.codec, n[0])) {
                if (t.codec == "h265") 32 else -1 -> p.vps = n
                if (t.codec == "h265") 33 else 7 -> p.sps = n
                if (t.codec == "h265") 34 else 8 -> p.pps = n
            }
        }
    }

    /** An Annex-B frame as MP4 stores it: 4-byte lengths, no access unit delimiters. */
    fun lengthPrefixed(codec: String, frame: ByteArray): ByteArray {
        val aud = if (codec == "h265") 35 else 9
        var size = 0
        split(frame) { from, to -> if (type(codec, frame[from]) != aud) size += 4 + to - from }
        val out = java.nio.ByteBuffer.allocate(size)
        split(frame) { from, to -> if (type(codec, frame[from]) != aud) out.putInt(to - from).put(frame, from, to - from) }
        return out.array()
    }

    /** Profile, tier and level bytes of an H.265 SPS, without emulation prevention. */
    private fun profile(sps: ByteArray): IntArray {
        val out = ArrayList<Int>(16)
        var zeros = 0
        for (x in sps) {
            val b = x.toInt() and 0xff
            if (zeros >= 2 && b == 3) { zeros = 0; continue }
            zeros = if (b == 0) zeros + 1 else 0
            out += b
            if (out.size == 15) return out.toIntArray()
        }
        throw IllegalArgumentException("H.265 SPS too short")
    }

    /** Codec string for browsers (WebCodecs and MSE). */
    fun codecString(t: Track): String {
        if (!t.video) return "mp4a.40.${(t.config[0].toInt() and 0xff) shr 3}"
        val sps = requireNotNull(sets(t).sps) { "no SPS" }
        if (t.codec == "h264") return "avc1.%02x%02x%02x".format(sps[1], sps[2], sps[3])
        val p = profile(sps)
        val compat = Integer.reverse((p[4] shl 24) or (p[5] shl 16) or (p[6] shl 8) or p[7])
        val space = listOf("", "A", "B", "C")[p[3] shr 6]
        return "hvc1.$space${p[3] and 0x1f}.%X.${if (p[3] and 0x20 != 0) "H" else "L"}${p[14]}".format(compat) +
            p.slice(8..13).dropLastWhile { it == 0 }.joinToString("") { ".%X".format(it) }
    }

    // ---- boxes ----

    private class Boxes : ByteArrayOutputStream() {
        fun u8(vararg v: Int) = v.forEach(::write)
        fun u16(v: Int) = u8(v shr 8, v)
        fun u32(v: Int) { u16(v ushr 16); u16(v) }
        fun u64(v: Long) { u32((v ushr 32).toInt()); u32(v.toInt()) }
        fun raw(b: ByteArray) = write(b, 0, b.size)
        fun text(s: String) = raw(s.toByteArray(Charsets.ISO_8859_1))
        fun zero(n: Int) = repeat(n) { write(0) }
        fun patch(at: Int, v: Int) { for (i in 0..3) buf[at + i] = (v ushr (24 - 8 * i)).toByte() }

        inline fun box(type: String, body: () -> Unit) {
            val at = count
            u32(0)
            text(type)
            body()
            patch(at, count - at)
        }

        inline fun full(type: String, version: Int, flags: Int, body: () -> Unit) = box(type) { u32(version shl 24 or flags); body() }
        val here get() = count
    }

    private val MATRIX = intArrayOf(0x10000, 0, 0, 0, 0x10000, 0, 0, 0, 0x40000000)

    /** The start of a file: which tracks there are. */
    fun init(tracks: List<Track>): ByteArray = Boxes().run {
        box("ftyp") { text("isom"); u32(0x200); text("isomiso2iso6avc1mp41") }
        box("moov") {
            full("mvhd", 1, 0) {
                u64(0); u64(0); u32(1000); u64(0); u32(0x10000); u16(0x100); zero(10)
                MATRIX.forEach(::u32); zero(24); u32(tracks.size + 1)
            }
            tracks.forEachIndexed { i, t -> trak(i + 1, t) }
            box("mvex") { for (i in tracks.indices) full("trex", 0, 0) { u32(i + 1); u32(1); u32(0); u32(0); u32(0) } }
        }
        toByteArray()
    }

    private fun Boxes.trak(id: Int, t: Track) = box("trak") {
        full("tkhd", 1, 3) {
            u64(0); u64(0); u32(id); u32(0); u64(0); zero(12)
            u16(if (t.video) 0 else 0x100); u16(0)
            MATRIX.forEach(::u32); u32(t.width shl 16); u32(t.height shl 16)
        }
        box("mdia") {
            full("mdhd", 1, 0) { u64(0); u64(0); u32(t.timescale); u64(0); u16(0x55c4); u16(0) }
            full("hdlr", 0, 0) { u32(0); text(if (t.video) "vide" else "soun"); zero(12); text("sightline\u0000") }
            box("minf") {
                if (t.video) full("vmhd", 0, 1) { zero(8) } else full("smhd", 0, 0) { zero(4) }
                box("dinf") { full("dref", 0, 0) { u32(1); full("url ", 0, 1) {} } }
                box("stbl") {
                    full("stsd", 0, 0) { u32(1); if (t.video) videoEntry(t) else audioEntry(t) }
                    full("stts", 0, 0) { u32(0) }
                    full("stsc", 0, 0) { u32(0) }
                    full("stsz", 0, 0) { u32(0); u32(0) }
                    full("co64", 0, 0) { u32(0) }
                }
            }
        }
    }

    private fun Boxes.videoEntry(t: Track) {
        val p = sets(t)
        val sps = requireNotNull(p.sps) { "no SPS" }
        val pps = requireNotNull(p.pps) { "no PPS" }
        box(if (t.codec == "h265") "hvc1" else "avc1") {
            zero(6); u16(1); zero(16); u16(t.width); u16(t.height); u32(0x480000); u32(0x480000); u32(0); u16(1); zero(32); u16(0x18); u16(0xffff)
            if (t.codec == "h265") box("hvcC") {
                val q = profile(sps)
                u8(1); for (i in 3..14) u8(q[i])
                u8(0xf0, 0, 0xfc, 0xfd, 0xf8, 0xf8, 0, 0)
                u8((((q[2] shr 1 and 7) + 1) and 7 shl 3) or (q[2] and 1 shl 2) or 3, 3)
                for ((type, n) in listOf(32 to requireNotNull(p.vps) { "no VPS" }, 33 to sps, 34 to pps)) { u8(0x80 or type, 0, 1); u16(n.size); raw(n) }
            } else box("avcC") {
                u8(1); write(sps, 1, 3); u8(0xff, 0xe1); u16(sps.size); raw(sps); u8(1); u16(pps.size); raw(pps)
                if (sps[1].toInt() and 0xff in listOf(100, 110, 122, 144)) u8(0xfd, 0xf8, 0xf8, 0)
            }
        }
    }

    private fun Boxes.audioEntry(t: Track) = box("mp4a") {
        zero(6); u16(1); zero(8); u16(t.channels); u16(16); zero(4); u32(t.sampleRate shl 16)
        full("esds", 0, 0) {
            fun tag(id: Int, size: Int) = u8(id, 0x80, 0x80, 0x80, size)
            val asc = t.config.size
            tag(3, 3 + 5 + 13 + 5 + asc + 5 + 1); u8(0, 2, 0)
            tag(4, 13 + 5 + asc); u8(0x40, 0x15); zero(11)
            tag(5, asc); raw(t.config)
            tag(6, 1); u8(2)
        }
    }

    /**
     * Header of one fragment; the data of all samples must follow it, track by
     * track. times[i] is when track i's first sample starts, in its timescale.
     */
    fun fragment(number: Int, samples: List<List<Sample>>, times: LongArray): ByteArray = Boxes().run {
        val offsets = IntArray(samples.size)
        box("moof") {
            full("mfhd", 0, 0) { u32(number) }
            samples.forEachIndexed { i, list ->
                if (list.isEmpty()) return@forEachIndexed
                box("traf") {
                    full("tfhd", 0, 0x020000) { u32(i + 1) }
                    full("tfdt", 1, 0) { u64(times[i]) }
                    full("trun", 0, 0x701) {
                        u32(list.size)
                        offsets[i] = here
                        u32(0)
                        for (s in list) { u32(s.duration); u32(s.data.size); u32(if (s.key) 0x02000000 else 0x01010000) }
                    }
                }
            }
        }
        var at = here + 8
        samples.forEachIndexed { i, list -> if (list.isNotEmpty()) patch(offsets[i], at); at += list.sumOf { it.data.size } }
        u32(at - here)
        text("mdat")
        toByteArray()
    }
}
