package dev.ifeelsam.sightline.media

import android.graphics.SurfaceTexture
import android.opengl.EGL14
import android.opengl.EGLConfig
import android.opengl.EGLExt
import android.opengl.EGLSurface
import android.opengl.GLES11Ext
import android.opengl.GLES20
import android.opengl.Matrix
import android.os.Handler
import android.os.HandlerThread
import android.os.SystemClock
import android.util.Log
import android.view.Surface
import java.nio.ByteBuffer
import java.nio.ByteOrder
import java.util.concurrent.FutureTask

/**
 * Draws camera frames, upright, into the encoder and the on-screen preview.
 * Going through the GPU is what makes rotation work (raw video has no rotation
 * tag), and lets the preview or the encoder change without restarting the camera.
 */
class GlPipe {
    private class Target(val surface: EGLSurface, val width: Int, val height: Int)

    private val thread = HandlerThread("gl").apply { start() }
    private val handler = Handler(thread.looper)
    private val display = EGL14.eglGetDisplay(EGL14.EGL_DEFAULT_DISPLAY)
    private val context: android.opengl.EGLContext
    private val config: EGLConfig
    private val idle: EGLSurface
    private var program = 0
    private var uPos = 0
    private var uTex = 0
    private lateinit var texture: SurfaceTexture
    private var encoder: Target? = null
    private var recorder: Target? = null
    private var preview: Target? = null
    private var cameraWidth = 0
    private var cameraHeight = 0
    private var clockOffset: Long? = null

    /** A field, because OpenGL keeps only a raw pointer to it. */
    private val quad = ByteBuffer.allocateDirect(32).order(ByteOrder.nativeOrder()).asFloatBuffer()
    private val st = FloatArray(16)
    private val tex = FloatArray(16)
    private val pos = FloatArray(16)

    /** Clockwise turn that makes the picture upright; see [Geometry.turn]. */
    @Volatile var turn = 0

    /** The camera draws into this. */
    lateinit var input: Surface
        private set

    init {
        EGL14.eglInitialize(display, IntArray(1), 0, IntArray(1), 0)
        val configs = arrayOfNulls<EGLConfig>(1)
        EGL14.eglChooseConfig(
            display,
            intArrayOf(
                EGL14.EGL_RED_SIZE, 8, EGL14.EGL_GREEN_SIZE, 8, EGL14.EGL_BLUE_SIZE, 8,
                EGL14.EGL_RENDERABLE_TYPE, EGL14.EGL_OPENGL_ES2_BIT, EGL14.EGL_SURFACE_TYPE, EGL14.EGL_WINDOW_BIT or EGL14.EGL_PBUFFER_BIT,
                EGLExt.EGL_RECORDABLE_ANDROID, 1, EGL14.EGL_NONE,
            ),
            0, configs, 0, 1, IntArray(1), 0,
        )
        config = checkNotNull(configs[0]) { "no usable EGL config" }
        context = EGL14.eglCreateContext(display, config, EGL14.EGL_NO_CONTEXT, intArrayOf(EGL14.EGL_CONTEXT_CLIENT_VERSION, 2, EGL14.EGL_NONE), 0)
        idle = EGL14.eglCreatePbufferSurface(display, config, intArrayOf(EGL14.EGL_WIDTH, 1, EGL14.EGL_HEIGHT, 1, EGL14.EGL_NONE), 0)
        onGl(::setUp)
    }

    /** Runs on the GL thread and waits. Does nothing after [release]. */
    private fun onGl(block: () -> Unit) {
        val task = FutureTask(block, Unit)
        if (handler.post(task)) task.get()
    }

    private fun setUp() {
        EGL14.eglMakeCurrent(display, idle, idle, context)
        program = GLES20.glCreateProgram()
        for ((type, source) in listOf(GLES20.GL_VERTEX_SHADER to VERTEX, GLES20.GL_FRAGMENT_SHADER to FRAGMENT)) {
            val s = GLES20.glCreateShader(type)
            GLES20.glShaderSource(s, source)
            GLES20.glCompileShader(s)
            GLES20.glAttachShader(program, s)
        }
        GLES20.glLinkProgram(program)
        GLES20.glUseProgram(program)
        uPos = GLES20.glGetUniformLocation(program, "pos")
        uTex = GLES20.glGetUniformLocation(program, "tex")
        quad.put(floatArrayOf(0f, 0f, 1f, 0f, 0f, 1f, 1f, 1f)).position(0)
        val a = GLES20.glGetAttribLocation(program, "p")
        GLES20.glEnableVertexAttribArray(a)
        GLES20.glVertexAttribPointer(a, 2, GLES20.GL_FLOAT, false, 0, quad)
        val ids = IntArray(1)
        GLES20.glGenTextures(1, ids, 0)
        GLES20.glBindTexture(GLES11Ext.GL_TEXTURE_EXTERNAL_OES, ids[0])
        for (f in listOf(GLES20.GL_TEXTURE_MIN_FILTER, GLES20.GL_TEXTURE_MAG_FILTER)) {
            GLES20.glTexParameteri(GLES11Ext.GL_TEXTURE_EXTERNAL_OES, f, GLES20.GL_LINEAR)
        }
        for (w in listOf(GLES20.GL_TEXTURE_WRAP_S, GLES20.GL_TEXTURE_WRAP_T)) {
            GLES20.glTexParameteri(GLES11Ext.GL_TEXTURE_EXTERNAL_OES, w, GLES20.GL_CLAMP_TO_EDGE)
        }
        texture = SurfaceTexture(ids[0])
        texture.setOnFrameAvailableListener({ draw() }, handler)
        input = Surface(texture)
    }

    /** Call before (re)configuring the camera. */
    fun setCameraSize(width: Int, height: Int) = onGl {
        cameraWidth = width
        cameraHeight = height
        clockOffset = null
        texture.setDefaultBufferSize(width, height)
    }

    fun setEncoder(surface: Surface?, width: Int, height: Int) = onGl { encoder = swap(encoder, surface, width, height) }

    /** A second encoder, for recording on the phone in better quality than the stream. */
    fun setRecorder(surface: Surface?, width: Int, height: Int) = onGl { recorder = swap(recorder, surface, width, height) }

    fun setPreview(surface: Surface?, width: Int, height: Int) = onGl { preview = swap(preview, surface, width, height) }

    private fun swap(old: Target?, surface: Surface?, width: Int, height: Int): Target? {
        EGL14.eglMakeCurrent(display, idle, idle, context)
        old?.let { EGL14.eglDestroySurface(display, it.surface) }
        if (surface == null || !surface.isValid) return null
        val s = EGL14.eglCreateWindowSurface(display, config, surface, intArrayOf(EGL14.EGL_NONE), 0)
        if (s == null || s == EGL14.EGL_NO_SURFACE) {
            Log.w(TAG, "cannot draw to surface: ${EGL14.eglGetError()}")
            return null
        }
        return Target(s, width, height)
    }

    private fun draw() {
        texture.updateTexImage()
        texture.getTransformMatrix(st)
        // Texture transforms normally flip top and bottom (negative determinant).
        // Without that flip the picture is mirrored, as Android does for selfie
        // previews; viewers want it the right way round.
        val mirrored = st[0] * st[5] - st[1] * st[4] > 0
        val turned = turn
        Matrix.translateM(tex, 0, st, 0, .5f, .5f, 0f)
        if (mirrored) Matrix.scaleM(tex, 0, -1f, 1f, 1f)
        Matrix.rotateM(tex, 0, turned.toFloat(), 0f, 0f, 1f)
        Matrix.translateM(tex, 0, -.5f, -.5f, 0f)

        // The camera's picture is upright for a phone held upright when st swaps the axes.
        val sideways = (kotlin.math.abs(st[0]) < .5f) != (turned % 180 != 0)
        val aspect = if (sideways) cameraHeight.toFloat() / cameraWidth else cameraWidth.toFloat() / cameraHeight

        val time = captureTime(texture.timestamp)
        encoder?.let { if (!encode(it, aspect, time)) encoder = swap(it, null, 0, 0) }
        recorder?.let { if (!encode(it, aspect, time)) recorder = swap(it, null, 0, 0) }
        preview?.let {
            render(it, aspect)
            EGL14.eglSwapInterval(display, 0) // never let the screen slow down the stream
            if (!EGL14.eglSwapBuffers(display, it.surface)) preview = swap(it, null, 0, 0)
        }
    }

    private fun encode(t: Target, aspect: Float, time: Long): Boolean {
        render(t, aspect)
        EGLExt.eglPresentationTimeANDROID(display, t.surface, time)
        return EGL14.eglSwapBuffers(display, t.surface)
    }

    /** Fits the picture into the target, with black bars if the shapes differ. */
    private fun render(t: Target, aspect: Float) {
        EGL14.eglMakeCurrent(display, t.surface, t.surface, context)
        GLES20.glViewport(0, 0, t.width, t.height)
        GLES20.glClear(GLES20.GL_COLOR_BUFFER_BIT)
        val shape = aspect * t.height / t.width
        Matrix.setIdentityM(pos, 0)
        Matrix.scaleM(pos, 0, minOf(1f, shape), minOf(1f, 1 / shape), 1f)
        GLES20.glUniformMatrix4fv(uPos, 1, false, pos, 0)
        GLES20.glUniformMatrix4fv(uTex, 1, false, tex, 0)
        GLES20.glDrawArrays(GLES20.GL_TRIANGLE_STRIP, 0, 4)
    }

    /** Camera timestamps use one of two clocks, depending on the phone; audio uses nanoTime. */
    private fun captureTime(timestamp: Long): Long {
        val offset = clockOffset ?: run {
            val mono = System.nanoTime()
            val boot = SystemClock.elapsedRealtimeNanos()
            when {
                kotlin.math.abs(timestamp - mono) < SANE_NS -> 0L
                kotlin.math.abs(timestamp - boot) < SANE_NS -> mono - boot
                else -> mono - timestamp
            }.also { clockOffset = it }
        }
        return timestamp + offset
    }

    fun release() {
        onGl {
            encoder = swap(encoder, null, 0, 0)
            recorder = swap(recorder, null, 0, 0)
            preview = swap(preview, null, 0, 0)
            input.release()
            texture.release()
            EGL14.eglMakeCurrent(display, EGL14.EGL_NO_SURFACE, EGL14.EGL_NO_SURFACE, EGL14.EGL_NO_CONTEXT)
            EGL14.eglDestroySurface(display, idle)
            EGL14.eglDestroyContext(display, context)
        }
        thread.quitSafely()
    }

    private companion object {
        const val TAG = "GlPipe"
        const val SANE_NS = 1_000_000_000L
        const val VERTEX = """
            attribute vec2 p; uniform mat4 pos; uniform mat4 tex; varying vec2 uv;
            void main() { gl_Position = pos * vec4(p * 2.0 - 1.0, 0.0, 1.0); uv = (tex * vec4(p, 0.0, 1.0)).xy; }"""
        const val FRAGMENT = """
            #extension GL_OES_EGL_image_external : require
            precision mediump float; varying vec2 uv; uniform samplerExternalOES s;
            void main() { gl_FragColor = texture2D(s, uv); }"""
    }
}
