package dev.ifeelsam.sightline

import android.content.ContentUris
import android.content.ContentValues
import android.content.Context
import android.media.MediaCodec
import android.media.MediaExtractor
import android.media.MediaFormat
import android.media.MediaMuxer
import android.net.Uri
import android.os.ParcelFileDescriptor
import android.provider.MediaStore
import android.util.Log
import java.io.File
import java.io.FileInputStream
import java.io.FileNotFoundException
import java.io.IOException
import java.nio.ByteBuffer
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

/**
 * Recordings and photos made by this app. Finished files go to the gallery
 * (Movies/Sightline and Pictures/Sightline), where they outlive the app.
 */
class Library(context: Context) {
    class Item(val uri: Uri, val name: String, val size: Long, val time: Long, val photo: Boolean)

    private val resolver = context.contentResolver

    /** Unfinished recordings. Anything here at startup was cut short by a crash. */
    private val parts = File(context.getExternalFilesDir(null) ?: context.filesDir, "recording").apply { mkdirs() }

    fun newPart() = File(parts, stamp("yyyy-MM-dd_HHmmss") + ".mp4")

    fun unfinished(): List<File> = parts.listFiles().orEmpty().filter { it.isFile }.sorted()

    private fun stamp(pattern: String) = SimpleDateFormat(pattern, Locale.US).format(Date())

    /** Turns an unfinished recording into a normal MP4 in the gallery. The part is only deleted once that worked. */
    fun publish(part: File): Item {
        val item = create(part.name, photo = false) { fd -> remux(part, fd) }
        part.delete()
        return item
    }

    fun savePhoto(jpeg: ByteArray): Item = create(stamp("yyyy-MM-dd_HHmmss_SSS") + ".jpg", photo = true) { fd ->
        ParcelFileDescriptor.AutoCloseOutputStream(fd.dup()).use { it.write(jpeg) }
    }

    private fun create(name: String, photo: Boolean, write: (ParcelFileDescriptor) -> Unit): Item {
        val uri = resolver.insert(
            collection(photo),
            ContentValues().apply {
                put(MediaStore.MediaColumns.DISPLAY_NAME, name)
                put(MediaStore.MediaColumns.MIME_TYPE, if (photo) "image/jpeg" else "video/mp4")
                put(MediaStore.MediaColumns.RELATIVE_PATH, folder(photo))
                put(MediaStore.MediaColumns.IS_PENDING, 1)
            },
            null,
        ) ?: throw IOException("the gallery refused a new file")
        try {
            resolver.openFileDescriptor(uri, "rw")!!.use(write)
            resolver.update(uri, ContentValues().apply { put(MediaStore.MediaColumns.IS_PENDING, 0) }, null, null)
            return query(uri).first()
        } catch (e: Exception) {
            resolver.delete(uri, null, null)
            throw e
        }
    }

    /** Copies the samples into a file with a normal index, which every player and upload site accepts. */
    private fun remux(part: File, to: ParcelFileDescriptor) {
        val source = MediaExtractor()
        val muxer = MediaMuxer(to.fileDescriptor, MediaMuxer.OutputFormat.MUXER_OUTPUT_MPEG_4)
        try {
            source.setDataSource(part.path)
            if (source.trackCount == 0) throw IOException("${part.name} has no video")
            val tracks = IntArray(source.trackCount) { i ->
                val format = source.getTrackFormat(i)
                Log.i(TAG, "${part.name}: ${format.getString(MediaFormat.KEY_MIME)}")
                source.selectTrack(i)
                muxer.addTrack(format)
            }
            muxer.start()
            var buffer = ByteBuffer.allocateDirect(1 shl 20)
            val info = MediaCodec.BufferInfo()
            while (source.sampleTrackIndex >= 0) {
                if (source.sampleSize > buffer.capacity()) buffer = ByteBuffer.allocateDirect(source.sampleSize.toInt() * 2)
                val size = source.readSampleData(buffer, 0)
                val key = source.sampleFlags and MediaExtractor.SAMPLE_FLAG_SYNC != 0
                info.set(0, size, source.sampleTime, if (key) MediaCodec.BUFFER_FLAG_KEY_FRAME else 0)
                muxer.writeSampleData(tracks[source.sampleTrackIndex], buffer, info)
                source.advance()
            }
            muxer.stop()
        } catch (e: IllegalStateException) {
            throw IOException("cannot finish ${part.name}", e)
        } finally {
            source.release()
            runCatching { muxer.release() }
        }
    }

    fun list(): List<Item> = (query(collection(false)) + query(collection(true))).sortedByDescending { it.time }

    fun find(name: String) = list().firstOrNull { it.name == name }

    fun open(uri: Uri): FileInputStream =
        ParcelFileDescriptor.AutoCloseInputStream(resolver.openFileDescriptor(uri, "r") ?: throw FileNotFoundException(uri.toString()))

    fun delete(uri: Uri) = resolver.delete(uri, null, null) > 0

    private fun query(from: Uri): List<Item> {
        val columns = arrayOf(
            MediaStore.MediaColumns._ID, MediaStore.MediaColumns.DISPLAY_NAME, MediaStore.MediaColumns.SIZE,
            MediaStore.MediaColumns.DATE_ADDED, MediaStore.MediaColumns.MIME_TYPE,
        )
        // Without storage permission this only returns the app's own files.
        return resolver.query(from, columns, "${MediaStore.MediaColumns.RELATIVE_PATH} IN (?, ?)", arrayOf(folder(false), folder(true)), null)?.use { c ->
            buildList {
                while (c.moveToNext()) {
                    val photo = c.getString(4).startsWith("image/")
                    add(Item(ContentUris.withAppendedId(collection(photo), c.getLong(0)), c.getString(1), c.getLong(2), c.getLong(3) * 1000, photo))
                }
            }
        }.orEmpty()
    }

    private fun folder(photo: Boolean) = if (photo) "Pictures/Sightline/" else "Movies/Sightline/"

    private fun collection(photo: Boolean): Uri = MediaStore.VOLUME_EXTERNAL_PRIMARY.let {
        if (photo) MediaStore.Images.Media.getContentUri(it) else MediaStore.Video.Media.getContentUri(it)
    }

    private companion object {
        const val TAG = "Library"
    }
}
