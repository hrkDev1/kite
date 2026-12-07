package com.hck.kite.internal

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.Uri
import android.os.Build
import android.os.IBinder
import android.util.Log
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody.Companion.toRequestBody

class AirBridgeService : Service() {
    private val serviceScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private var loopJob: Job? = null
    private var sessionClient: SessionClient? = null

    @Volatile private var pendingInviteToken: String? = null

    @Volatile private var manualReconnectRequested = false

    @Volatile private var disconnectSignal: CompletableDeferred<Unit>? = null

    @Volatile private var resumeSignal: CompletableDeferred<Unit>? = null

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        ensureNotificationChannel()
        val initialNotif = buildPersistentNotification(statusText.value)

        startForeground(
                NOTIFICATION_ID,
                initialNotif,
                ServiceInfo.FOREGROUND_SERVICE_TYPE_CONNECTED_DEVICE
        )

        activeInstance = this

        val newInvite = intent?.getStringExtra(EXTRA_INVITE_TOKEN)?.takeIf { it.isNotBlank() }
        val forceReconnect = intent?.getBooleanExtra(EXTRA_RECONNECT, false) == true
        if (intent?.hasExtra(EXTRA_FOREGROUND) == true) {
            isAppForeground = intent.getBooleanExtra(EXTRA_FOREGROUND, false)
            if (isAppForeground) {
                resumeSignal?.complete(Unit)
            }
        }
        if (newInvite != null) {
            pendingInviteToken = newInvite
            logEvent("Queued invite/passcode for reconnect")
        }
        if (newInvite != null || forceReconnect) {
            // Force immediate reconnect so the new invite token or hub settings take effect right
            // away
            manualReconnectRequested = true
            sessionClient?.disconnect()
            disconnectSignal?.complete(Unit)
            resumeSignal?.complete(Unit)
        }

        if (loopJob == null || loopJob?.isActive != true) {
            startReconnectLoop()
        }

        return START_STICKY
    }

    private fun startReconnectLoop() {
        val identity = loadOrCreateAndroidIdentity(this)
        val client =
                SessionClient(
                        context = this,
                        scope = serviceScope,
                        identity = identity,
                        deviceName = Build.MODEL ?: "Android Device",
                        autoAcceptSenders = { loadAutoAcceptPeers(this) },
                        onRosterUpdated = { peers ->
                            livePeers.value = peers
                            val trustedCount = peers.count { it.trustState == "trusted" }
                            val summary = "Connected · $trustedCount trusted peer(s)"
                            statusText.value = summary
                            logEvent("Roster updated: ${peers.size} peer(s), $trustedCount trusted")
                            updatePersistentNotification(summary)
                        },
                        onWelcomeInfo = { hubName, trustState ->
                            connectedHubName.value = hubName
                            isTrusted.value = (trustState == "trusted")
                        },
                        onStatusChanged = { msg ->
                            statusText.value = msg
                            logEvent(msg)
                            updatePersistentNotification(msg)
                        },
                        onFileSaved = { fileName, uri ->
                            val folder = loadAndroidSettings(this).receiveFolder
                            logEvent("Received: $fileName -> Downloads/$folder")
                            postTransferNotification(
                                    "File Received",
                                    "$fileName saved to Downloads/$folder (tap to open)",
                                    uri,
                                    fileName
                            )
                            if (pendingOpenOnSave.remove(fileName)) {
                                openDownloadedUri(this, uri, fileName)
                            }
                        },
                        onFileSent = { fileName, route ->
                            logEvent("Sent: $fileName via $route")
                            postTransferNotification("File Sent ($route)", fileName)
                        },
                        onDisconnected = { reason ->
                            isTrusted.value = false
                            livePeers.value = emptyList()
                            browseCache.clear()
                            statusText.value = "Disconnected ($reason)"
                            logEvent("Disconnected: $reason")
                            updatePersistentNotification("Reconnecting to hub...")
                            disconnectSignal?.complete(Unit)
                        }
                )
        sessionClient = client

        loopJob =
                serviceScope.launch {
                    var backoffMs = 1_000L
                    var backgroundFailures = 0

                    while (isActive) {
                        manualReconnectRequested = false
                        val settings = loadAndroidSettings(this@AirBridgeService)
                        val manualTarget =
                                buildManualHubEndpoints(settings.hubUrl, settings.hubPort)
                        val target =
                                if (settings.crossSubnetManual && manualTarget != null) {
                                    statusText.value =
                                            "Connecting to ${manualTarget.httpBaseUrl}..."
                                    logEvent("Using manual hub: ${manualTarget.wsUrl}")
                                    manualTarget
                                } else {
                                    statusText.value = "Scanning LAN for hub..."
                                    val mdns = discoverHubOnce(this@AirBridgeService)
                                    if (mdns != null) {
                                        logEvent("mDNS found hub: ${mdns.wsUrl}")
                                        mdns
                                    } else {
                                        if (manualTarget != null) {
                                            logEvent("mDNS empty; falling back to ${manualTarget.wsUrl}")
                                        } else {
                                            logEvent("mDNS found no hub and no manual Hub URL configured")
                                        }
                                        manualTarget
                                    }
                                }
                        if (target != null) {
                            val signal = CompletableDeferred<Unit>()
                            disconnectSignal = signal
                            val tokenToUse = pendingInviteToken
                            pendingInviteToken = null

                            logEvent("Connecting WS: ${target.wsUrl} (invite=${tokenToUse != null})")
                            connectedHubUrl.value = target.httpBaseUrl
                            client.connect(target.wsUrl, target.httpBaseUrl, tokenToUse)

                            // Suspend cleanly until WebSocket closes or a new pair/settings event arrives
                            signal.await()
                            if (manualReconnectRequested || isTrusted.value) {
                                backoffMs = 1_000L
                                backgroundFailures = 0
                                if (manualReconnectRequested) continue
                            }
                        } else {
                            statusText.value = "No hub found, retrying..."
                        }

                        if (!isAppForeground) {
                            backgroundFailures++
                            if (backgroundFailures >= 5) {
                                statusText.value = "Paused after 5 retries (open app to retry)"
                                logEvent("Background search paused after 5 attempts; waiting for app reopen")
                                val waiter = CompletableDeferred<Unit>()
                                resumeSignal = waiter
                                waiter.await()
                                resumeSignal = null
                                backgroundFailures = 0
                                backoffMs = 1_000L
                                continue
                            }
                        } else {
                            backgroundFailures = 0
                        }

                        delay(backoffMs)
                        backoffMs = (backoffMs * 2).coerceAtMost(15_000L)
                    }
                }
    }

    override fun onDestroy() {
        if (activeInstance === this) {
            activeInstance = null
        }
        sessionClient?.disconnect()
        serviceScope.cancel()
        super.onDestroy()
    }

    private fun ensureNotificationChannel() {
        val mgr = getSystemService(NotificationManager::class.java)
        mgr.createNotificationChannel(
                NotificationChannel(
                        CHANNEL_ID,
                        "AirBridge Background Sync",
                        NotificationManager.IMPORTANCE_LOW
                )
        )
    }

    private fun buildPersistentNotification(status: String): Notification =
            Notification.Builder(this, CHANNEL_ID)
                    .setContentTitle("AirBridge")
                    .setContentText(status)
                    .setSmallIcon(android.R.drawable.stat_sys_upload_done)
                    .setOngoing(true)
                    .build()

    private fun updatePersistentNotification(status: String) {
        getSystemService(NotificationManager::class.java)
                .notify(NOTIFICATION_ID, buildPersistentNotification(status))
    }

    private fun postTransferNotification(
            title: String,
            body: String,
            fileUri: Uri? = null,
            fileName: String? = null,
    ) {
        val builder =
                Notification.Builder(this, CHANNEL_ID)
                        .setContentTitle(title)
                        .setContentText(body)
                        .setSmallIcon(android.R.drawable.stat_sys_download_done)
                        .setAutoCancel(true)

        if (fileUri != null) {
            val mime = mimeTypeForFileName(fileName ?: "")
            val openIntent =
                    Intent(Intent.ACTION_VIEW).apply {
                        setDataAndType(fileUri, mime)
                        addFlags(
                                Intent.FLAG_GRANT_READ_URI_PERMISSION or
                                        Intent.FLAG_ACTIVITY_NEW_TASK
                        )
                    }
            val pending =
                    PendingIntent.getActivity(
                            this,
                            fileUri.toString().hashCode(),
                            openIntent,
                            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
                    )
            builder.setContentIntent(pending)
        }

        getSystemService(NotificationManager::class.java).notify(body.hashCode(), builder.build())
    }

    companion object {
        const val CHANNEL_ID = "airbridge_sync"
        const val NOTIFICATION_ID = 4101
        const val EXTRA_INVITE_TOKEN = "invite_token"
        const val EXTRA_RECONNECT = "com.hck.kite.EXTRA_RECONNECT"
        const val EXTRA_FOREGROUND = "com.hck.kite.EXTRA_FOREGROUND"

        @Volatile private var isAppForeground = true

        val livePeers = MutableStateFlow<List<PeerInfo>>(emptyList())
        val statusText = MutableStateFlow("Starting AirBridge...")
        val liveLogs = MutableStateFlow<List<String>>(emptyList())
        val connectedHubName = MutableStateFlow<String?>(null)
        val connectedHubUrl = MutableStateFlow<String?>(null)
        val isTrusted = MutableStateFlow(false)

        fun logEvent(message: String) {
            Log.i("AirBridge", message)
            val updated = (liveLogs.value + message).takeLast(40)
            liveLogs.value = updated
        }

        @Volatile private var activeInstance: AirBridgeService? = null

        private const val BROWSE_CACHE_TTL_MS = 180_000L

        private data class CachedDir(
            val result: RemoteListDirResult,
            val cachedAtMs: Long,
        )

        private val browseCache = java.util.concurrent.ConcurrentHashMap<String, CachedDir>()
        private val pendingOpenOnSave = java.util.concurrent.ConcurrentHashMap.newKeySet<String>()

        private fun openDownloadedUri(context: Context, uri: Uri, fileName: String) {
            val openIntent =
                    Intent(Intent.ACTION_VIEW).apply {
                        setDataAndType(uri, mimeTypeForFileName(fileName))
                        addFlags(
                                Intent.FLAG_GRANT_READ_URI_PERMISSION or
                                        Intent.FLAG_ACTIVITY_NEW_TASK
                        )
                    }
            runCatching { context.startActivity(openIntent) }
                    .onFailure { err -> logEvent("Open failed for $fileName: ${err.message}") }
        }

        suspend fun browseRemoteDir(
            peerId: String,
            path: String,
            forceRefresh: Boolean = false,
        ): RemoteListDirResult {
            val clean = path.trim('/')
            val key = "$peerId|$clean"
            val now = System.currentTimeMillis()
            if (!forceRefresh) {
                browseCache[key]?.let { cached ->
                    if (now - cached.cachedAtMs < BROWSE_CACHE_TTL_MS && cached.result.error == null) {
                        return cached.result
                    }
                }
            }
            val client = activeInstance?.sessionClient
                ?: return RemoteListDirResult(clean, emptyList(), "Service not connected")
            val res = client.browseRemoteDir(peerId, clean)
            if (res.error == null) {
                browseCache[key] = CachedDir(res, now)
            }
            return res
        }

        fun pullRemoteFile(peerId: String, relPath: String, openAfterDownload: Boolean = true) {
            val clean = relPath.trim('/')
            val baseName = clean.substringAfterLast('/')
            if (openAfterDownload && baseName.isNotEmpty()) {
                pendingOpenOnSave.add(baseName)
            }
            logEvent("Pulling remote file: $clean")
            activeInstance?.sessionClient?.pullRemoteFile(peerId, clean)
        }

        fun enqueueOutboundUri(context: Context, recipientId: String, uri: Uri) {
            val svc = activeInstance
            if (svc?.sessionClient?.isConnected() == true) {
                svc.sessionClient?.queueOutboundUri(recipientId, uri)
            } else {
                context.startForegroundService(Intent(context, AirBridgeService::class.java))
            }
        }
    }
}

private fun buildManualHubEndpoints(rawUrl: String, port: Int): DiscoveredAndroidHub? {
    val trimmed = rawUrl.trim().trimEnd('/')
    if (trimmed.isEmpty()) return null
    val hasScheme =
            trimmed.startsWith("http://") ||
                    trimmed.startsWith("https://") ||
                    trimmed.startsWith("ws://") ||
                    trimmed.startsWith("wss://")
    val withScheme = if (hasScheme) trimmed else "http://$trimmed"
    val uri = runCatching { java.net.URI(withScheme) }.getOrNull() ?: return null
    val host = uri.host ?: return null
    val effectivePort = if (uri.port > 0) uri.port else port
    val wsScheme = if (uri.scheme == "https" || uri.scheme == "wss") "wss" else "ws"
    val httpScheme = if (wsScheme == "wss") "https" else "http"
    val path = uri.path?.takeIf { it.isNotBlank() && it != "/" } ?: "/ws"
    return DiscoveredAndroidHub(
            instanceName = host,
            wsUrl = "$wsScheme://$host:$effectivePort$path",
            httpBaseUrl = "$httpScheme://$host:$effectivePort",
            fingerprint = "",
    )
}

suspend fun createOrJoinHubNetwork(
        context: Context,
        hubUrl: String,
        hubPort: Int,
        networkName: String,
        passcode: String,
        createNew: Boolean,
): Result<String> = kotlinx.coroutines.withContext(kotlinx.coroutines.Dispatchers.IO) {
    runCatching {
        val target = buildManualHubEndpoints(hubUrl, hubPort)
                ?: error("Invalid Hub URL / IP")
        val cleanPass = passcode.trim()
        require(cleanPass.isNotEmpty()) { "Passcode is required" }

        var resolvedName = networkName.trim().ifEmpty { target.instanceName }
        val client = okhttp3.OkHttpClient.Builder()
                .connectTimeout(5, java.util.concurrent.TimeUnit.SECONDS)
                .readTimeout(5, java.util.concurrent.TimeUnit.SECONDS)
                .build()

        if (createNew) {
            val bodyJson = org.json.JSONObject().apply {
                put("network_name", resolvedName)
                put("passcode", cleanPass)
            }.toString()
            val req = okhttp3.Request.Builder()
                    .url("${target.httpBaseUrl}/network/setup")
                    .post(bodyJson.toRequestBody("application/json".toMediaType()))
                    .build()
            client.newCall(req).execute().use { resp ->
                if (resp.code == 403) {
                    error("Hub already has a network configured — switch to Join and enter its passcode")
                }
                if (!resp.isSuccessful) {
                    error("Hub rejected network setup (HTTP ${resp.code})")
                }
            }
        } else {
            val req = okhttp3.Request.Builder()
                    .url("${target.httpBaseUrl}/network")
                    .get()
                    .build()
            runCatching {
                client.newCall(req).execute().use { resp ->
                    if (resp.isSuccessful) {
                        val obj = org.json.JSONObject(resp.body.string())
                        val remoteName = obj.optString("network_name", "").trim()
                        if (remoteName.isNotEmpty()) resolvedName = remoteName
                    }
                }
            }
        }

        val current = loadAndroidSettings(context)
        saveAndroidSettings(
                context,
                current.copy(
                        hubUrl = hubUrl.trim(),
                        hubPort = hubPort,
                        crossSubnetManual = true,
                )
        )
        saveNetworkEntry(context, SavedNetwork(resolvedName, hubUrl.trim(), hubPort))

        context.startForegroundService(
                Intent(context, AirBridgeService::class.java)
                        .putExtra(AirBridgeService.EXTRA_INVITE_TOKEN, cleanPass)
                        .putExtra(AirBridgeService.EXTRA_RECONNECT, true)
        )
        resolvedName
    }
}

data class AvailableHub(
    val name: String,
    val host: String,
    val port: Int,
    val httpBaseUrl: String,
    val claimed: Boolean,
)

suspend fun scanAvailableHubs(context: Context): List<AvailableHub> =
        kotlinx.coroutines.withContext(kotlinx.coroutines.Dispatchers.IO) {
            val discovered = discoverAllHubs(context, timeoutMs = 2500L)
            val settings = loadAndroidSettings(context)
            val candidates = linkedMapOf<String, Pair<String, String>>()
            discovered.forEach { h -> candidates[h.httpBaseUrl] = h.instanceName to h.httpBaseUrl }
            if (settings.hubUrl.isNotBlank()) {
                buildManualHubEndpoints(settings.hubUrl, settings.hubPort)?.let { m ->
                    candidates.putIfAbsent(m.httpBaseUrl, m.instanceName to m.httpBaseUrl)
                }
            }
            // Also probe saved networks (including Tailscale IPs / MagicDNS)
            loadSavedNetworks(context).forEach { saved ->
                buildManualHubEndpoints(saved.hubUrl, saved.hubPort)?.let { m ->
                    candidates.putIfAbsent(m.httpBaseUrl, saved.name to m.httpBaseUrl)
                }
            }

            val client = okhttp3.OkHttpClient.Builder()
                    .connectTimeout(2, java.util.concurrent.TimeUnit.SECONDS)
                    .readTimeout(2, java.util.concurrent.TimeUnit.SECONDS)
                    .build()

            candidates.values.mapNotNull { (fallbackName, baseUrl) ->
                val uri = runCatching { java.net.URI(baseUrl) }.getOrNull()
                val host = uri?.host ?: baseUrl
                val port = if (uri != null && uri.port > 0) uri.port else 5678
                var name = fallbackName
                var claimed = false
                var reachable = false

                runCatching {
                    val req = okhttp3.Request.Builder()
                            .url("$baseUrl/network")
                            .get()
                            .build()
                    client.newCall(req).execute().use { resp ->
                        if (resp.isSuccessful) {
                            reachable = true
                            val obj = org.json.JSONObject(resp.body.string())
                            val remoteName = obj.optString("network_name", "").trim()
                            if (remoteName.isNotEmpty()) name = remoteName
                            claimed = obj.optBoolean("claimed", false)
                        }
                    }
                }

                if (!reachable && discovered.none { it.httpBaseUrl == baseUrl }) {
                    return@mapNotNull null
                }

                AvailableHub(
                        name = name,
                        host = host,
                        port = port,
                        httpBaseUrl = baseUrl,
                        claimed = claimed,
                )
            }
        }

suspend fun probeManualHub(hubUrl: String, hubPort: Int): AvailableHub? =
        kotlinx.coroutines.withContext(kotlinx.coroutines.Dispatchers.IO) {
            val target = buildManualHubEndpoints(hubUrl, hubPort) ?: return@withContext null
            val uri = runCatching { java.net.URI(target.httpBaseUrl) }.getOrNull()
            val host = uri?.host ?: hubUrl.trim()
            val port = if (uri != null && uri.port > 0) uri.port else hubPort
            val client = okhttp3.OkHttpClient.Builder()
                    .connectTimeout(3, java.util.concurrent.TimeUnit.SECONDS)
                    .readTimeout(3, java.util.concurrent.TimeUnit.SECONDS)
                    .build()

            runCatching {
                val req = okhttp3.Request.Builder()
                        .url("${target.httpBaseUrl}/network")
                        .get()
                        .build()
                client.newCall(req).execute().use { resp ->
                    if (!resp.isSuccessful) return@runCatching null
                    val obj = org.json.JSONObject(resp.body.string())
                    val remoteName = obj.optString("network_name", host).trim().ifEmpty { host }
                    val claimed = obj.optBoolean("claimed", false)
                    AvailableHub(
                            name = remoteName,
                            host = host,
                            port = port,
                            httpBaseUrl = target.httpBaseUrl,
                            claimed = claimed,
                    )
                }
            }.getOrNull()
        }
