package dev.ifeelsam.sightline.link

import android.content.Context
import android.net.nsd.NsdManager
import android.net.nsd.NsdServiceInfo
import android.os.Handler
import android.util.Log
import java.net.Inet4Address

/** Finds hubs on the network (`_sightline._tcp`). Callbacks and state live on [handler]'s thread. */
class Discovery(context: Context, private val handler: Handler, private val onFound: (Hub) -> Unit) {
    data class Hub(val id: String, val name: String, val host: String, val port: Int)

    private val nsd = context.getSystemService(NsdManager::class.java)
    private val waiting = ArrayDeque<NsdServiceInfo>()
    private var resolving = false
    private var stopped = false
    private var listening: NsdManager.DiscoveryListener? = null

    fun start() {
        val l = object : NsdManager.DiscoveryListener {
            override fun onServiceFound(s: NsdServiceInfo) { handler.post { waiting += s; resolveNext() } }
            override fun onServiceLost(s: NsdServiceInfo) = Unit // the address may still work; the client keeps trying it
            override fun onDiscoveryStarted(type: String) = Unit
            override fun onDiscoveryStopped(type: String) = Unit
            override fun onStopDiscoveryFailed(type: String, error: Int) = Unit
            override fun onStartDiscoveryFailed(type: String, error: Int) {
                Log.w(TAG, "discovery failed: $error")
                handler.post { listening = null }
            }
        }
        listening = l
        nsd.discoverServices(TYPE, NsdManager.PROTOCOL_DNS_SD, l)
    }

    /** Looks again from scratch, which also notices a hub whose address changed. */
    fun restart() {
        stop()
        stopped = false
        start()
    }

    fun stop() {
        stopped = true
        waiting.clear()
        listening?.let { runCatching { nsd.stopServiceDiscovery(it) } }
        listening = null
    }

    /** Android before 14 resolves only one service at a time. */
    @Suppress("DEPRECATION")
    private fun resolveNext() {
        if (resolving || stopped) return
        val next = waiting.removeFirstOrNull() ?: return
        resolving = true
        nsd.resolveService(next, object : NsdManager.ResolveListener {
            override fun onServiceResolved(s: NsdServiceInfo) = finish {
                val id = s.attributes["id"]?.decodeToString() ?: return@finish
                val name = s.attributes["name"]?.decodeToString() ?: s.serviceName
                val address = s.host as? Inet4Address ?: return@finish // the hub advertises IPv4
                onFound(Hub(id, name, address.hostAddress!!, s.port))
            }

            override fun onResolveFailed(s: NsdServiceInfo, error: Int) = finish { Log.w(TAG, "cannot resolve ${s.serviceName}: $error") }
        })
    }

    private fun finish(then: () -> Unit) {
        handler.post {
            resolving = false
            if (!stopped) then()
            resolveNext()
        }
    }

    private companion object {
        const val TAG = "Discovery"
        const val TYPE = "_sightline._tcp"
    }
}
