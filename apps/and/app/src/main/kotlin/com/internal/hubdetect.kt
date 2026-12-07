package com.hck.kite.internal

import android.content.Context
import android.net.nsd.NsdManager
import android.net.nsd.NsdServiceInfo
import android.net.wifi.WifiManager
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.withTimeoutOrNull
import kotlin.coroutines.resume

data class DiscoveredAndroidHub(
    val instanceName: String,
    val wsUrl: String,
    val httpBaseUrl: String,
    val fingerprint: String?,
)


suspend fun discoverHubOnce(
    context: Context,
    serviceType: String = "_airbridge._tcp.",
    timeoutMs: Long = 3000L,
): DiscoveredAndroidHub? {
    val wifiManager = context.applicationContext.getSystemService(Context.WIFI_SERVICE) as WifiManager
    val multicastLock = wifiManager.createMulticastLock("airbridge-mdns").apply {
        setReferenceCounted(false)
        acquire()
    }
    val nsdManager = context.getSystemService(Context.NSD_SERVICE) as NsdManager

    try {
        return withTimeoutOrNull(timeoutMs) {
            suspendCancellableCoroutine { cont ->
                val listener = object : NsdManager.DiscoveryListener {
                    override fun onStartDiscoveryFailed(serviceType: String, errorCode: Int) {
                        if (cont.isActive) cont.resume(null)
                    }
                    override fun onStopDiscoveryFailed(serviceType: String, errorCode: Int) {}
                    override fun onDiscoveryStarted(serviceType: String) {}
                    override fun onDiscoveryStopped(serviceType: String) {}
                    override fun onServiceLost(serviceInfo: NsdServiceInfo) {}

                    override fun onServiceFound(serviceInfo: NsdServiceInfo) {
                        @Suppress("DEPRECATION")
                        nsdManager.resolveService(serviceInfo, object : NsdManager.ResolveListener {
                            override fun onResolveFailed(info: NsdServiceInfo, errorCode: Int) {}
                            override fun onServiceResolved(resolved: NsdServiceInfo) {
                                @Suppress("DEPRECATION")
                                val host = resolved.host?.hostAddress ?: return
                                val port = resolved.port
                                val wsPath = resolved.attributes["ws"]?.decodeToString() ?: "/ws"
                                val fp = resolved.attributes["fp"]?.decodeToString()
                                val formattedHost = if (host.contains(':')) "[$host]" else host

                                if (cont.isActive) {
                                    cont.resume(
                                        DiscoveredAndroidHub(
                                            instanceName = resolved.serviceName,
                                            wsUrl = "ws://$formattedHost:$port$wsPath",
                                            httpBaseUrl = "http://$formattedHost:$port",
                                            fingerprint = fp,
                                        )
                                    )
                                }
                            }
                        })
                    }
                }

                nsdManager.discoverServices(serviceType, NsdManager.PROTOCOL_DNS_SD, listener)
                cont.invokeOnCancellation {
                    runCatching { nsdManager.stopServiceDiscovery(listener) }
                }
            }
        }
    } finally {
        if (multicastLock.isHeld) multicastLock.release()
    }
}

fun detectTailscaleLocalIp(): String? =
    runCatching {
        java.net.NetworkInterface.getNetworkInterfaces()?.toList().orEmpty()
            .asSequence()
            .filter { it.isUp && !it.isLoopback }
            .flatMap { it.inetAddresses.toList().asSequence() }
            .filterIsInstance<java.net.Inet4Address>()
            .mapNotNull { it.hostAddress }
            .firstOrNull { ip ->
                val parts = ip.split('.').mapNotNull(String::toIntOrNull)
                parts.size == 4 && parts[0] == 100 && parts[1] in 64..127
            }
    }.getOrNull()

suspend fun discoverAllHubs(
    context: Context,
    serviceType: String = "_airbridge._tcp.",
    timeoutMs: Long = 2500L,
): List<DiscoveredAndroidHub> {
    val wifiManager = context.applicationContext.getSystemService(Context.WIFI_SERVICE) as WifiManager
    val multicastLock = wifiManager.createMulticastLock("airbridge-mdns-scan").apply {
        setReferenceCounted(false)
        acquire()
    }
    val nsdManager = context.getSystemService(Context.NSD_SERVICE) as NsdManager
    val found = java.util.Collections.synchronizedMap(LinkedHashMap<String, DiscoveredAndroidHub>())

    try {
        val listener = object : NsdManager.DiscoveryListener {
            override fun onStartDiscoveryFailed(serviceType: String, errorCode: Int) {}
            override fun onStopDiscoveryFailed(serviceType: String, errorCode: Int) {}
            override fun onDiscoveryStarted(serviceType: String) {}
            override fun onDiscoveryStopped(serviceType: String) {}
            override fun onServiceLost(serviceInfo: NsdServiceInfo) {}

            override fun onServiceFound(serviceInfo: NsdServiceInfo) {
                @Suppress("DEPRECATION")
                nsdManager.resolveService(serviceInfo, object : NsdManager.ResolveListener {
                    override fun onResolveFailed(info: NsdServiceInfo, errorCode: Int) {}
                    override fun onServiceResolved(resolved: NsdServiceInfo) {
                        @Suppress("DEPRECATION")
                        val host = resolved.host?.hostAddress ?: return
                        val port = resolved.port
                        val wsPath = resolved.attributes["ws"]?.decodeToString() ?: "/ws"
                        val fp = resolved.attributes["fp"]?.decodeToString()
                        val formattedHost = if (host.contains(':')) "[$host]" else host
                        val base = "http://$formattedHost:$port"
                        found[base] = DiscoveredAndroidHub(
                            instanceName = resolved.serviceName,
                            wsUrl = "ws://$formattedHost:$port$wsPath",
                            httpBaseUrl = base,
                            fingerprint = fp,
                        )
                    }
                })
            }
        }

        runCatching { nsdManager.discoverServices(serviceType, NsdManager.PROTOCOL_DNS_SD, listener) }
        kotlinx.coroutines.delay(timeoutMs)
        runCatching { nsdManager.stopServiceDiscovery(listener) }
        return found.values.toList()
    } finally {
        if (multicastLock.isHeld) multicastLock.release()
    }
}








