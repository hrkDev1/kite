package com.hck.kite.internal

import android.content.Context
import android.net.Uri
import android.util.Log
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import org.json.JSONArray
import org.json.JSONObject
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicReference

data class PeerInfo(
    val id: String,
    val displayName: String,
    val platform: String,
    val trustState: String,
)

data class RemoteDirEntry(
    val name: String,
    val isDir: Boolean,
    val byteSize: Long,
    val modifiedUnix: Long,
)

data class RemoteListDirResult(
    val path: String,
    val entries: List<RemoteDirEntry>,
    val error: String? = null,
)

private data class PendingInboundOffer(
    val fileName: String,
    val byteSize: Long,
    val sha256Hex: String,
)

private data class PendingOutboundOffer(
    val prepared: PreparedUriFile,
    @Volatile var directEndpoints: List<String> = emptyList(),
    @Volatile var directToken: String? = null,
)

class SessionClient(
    private val context: Context,
    private val scope: CoroutineScope,
    private val identity: AndroidIdentity,
    private val deviceName: String,
    private val autoAcceptSenders: () -> Set<String>,
    private val onRosterUpdated: (List<PeerInfo>) -> Unit,
    private val onWelcomeInfo: (hubName: String, trustState: String) -> Unit = { _, _ -> },
    private val onStatusChanged: (String) -> Unit,
    private val onFileSaved: (fileName: String, uri: Uri) -> Unit,
    private val onFileSent: (fileName: String, route: String) -> Unit,
    private val onDisconnected: (String) -> Unit,
) {
    private val httpClient = OkHttpClient.Builder()
        .pingInterval(25, TimeUnit.SECONDS)
        .connectTimeout(5, TimeUnit.SECONDS)
        .readTimeout(0, TimeUnit.SECONDS)
        .build()

    private val activeSocket = AtomicReference<WebSocket?>(null)
    private val trustedPeers = ConcurrentHashMap<String, PeerInfo>()
    private val pendingInbound = ConcurrentHashMap<String, PendingInboundOffer>()
    private val pendingOutbound = ConcurrentHashMap<String, PendingOutboundOffer>()
    private val pendingBrowse = ConcurrentHashMap<String, kotlinx.coroutines.CompletableDeferred<RemoteListDirResult>>()

    @Volatile
    private var currentHttpBaseUrl: String = ""

    fun isConnected(): Boolean = activeSocket.get() != null

    fun connect(wsUrl: String, httpBaseUrl: String, inviteToken: String? = null) {
        disconnect()
        currentHttpBaseUrl = httpBaseUrl.trimEnd('/')
        var remainingInvite = inviteToken

        val request = Request.Builder().url(wsUrl).build()
        val ws = httpClient.newWebSocket(request, object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) {
                activeSocket.set(webSocket)
                onStatusChanged("Authenticating with hub...")
                sendEnvelope(
                    webSocket,
                    "hello",
                    JSONObject().apply {
                        put("device_id", identity.deviceId.toString())
                        put("display_name", deviceName)
                        put("platform", "android")
                        put("public_key_hex", identity.publicKeyHex)
                    }
                )
            }

            override fun onMessage(webSocket: WebSocket, text: String) {
                runCatching {
                    handleIncomingFrame(webSocket, text, remainingInvite) {
                        remainingInvite = null
                    }
                }.onFailure { err ->
                    Log.e("AirBridge", "Error handling WS frame: ${err.message}", err)
                }
            }

            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                Log.i("AirBridge", "WebSocket closed ($code): $reason")
                if (activeSocket.compareAndSet(webSocket, null)) {
                    onDisconnected("Closed ($code): $reason")
                }
            }

            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                Log.w("AirBridge", "WebSocket failure: ${t.message}", t)
                if (activeSocket.compareAndSet(webSocket, null)) {
                    onDisconnected(t.message ?: "Connection failed")
                }
            }
        })
        activeSocket.set(ws)
    }

    fun disconnect() {
        activeSocket.getAndSet(null)?.close(1000, "client shutdown")
    }

    fun queueOutboundUri(recipientId: String, uri: Uri) {
        val ws = activeSocket.get() ?: return
        scope.launch {
            runCatching {
                val prepared = prepareUriForTransfer(context, uri)
                val transferId = UUID.randomUUID().toString()
                pendingOutbound[transferId] = PendingOutboundOffer(prepared)

                sendEnvelope(
                    ws,
                    "transfer_offer",
                    JSONObject().apply {
                        put("transfer_id", transferId)
                        put("sender_id", identity.deviceId.toString())
                        put("recipient_id", recipientId)
                        put("file_name", prepared.fileName)
                        put("byte_size", prepared.byteSize)
                        put("sha256_hex", prepared.sha256Hex)
                    }
                )
            }
        }
    }

    suspend fun browseRemoteDir(
        targetDeviceId: String,
        path: String,
        timeoutMs: Long = 10_000L,
    ): RemoteListDirResult {
        val ws = activeSocket.get() ?: return RemoteListDirResult(path, emptyList(), "Not connected to hub")
        val reqId = UUID.randomUUID().toString()
        val deferred = kotlinx.coroutines.CompletableDeferred<RemoteListDirResult>()
        pendingBrowse[reqId] = deferred
        return try {
            sendEnvelope(
                ws,
                "list_dir_request",
                JSONObject().apply {
                    put("request_id", reqId)
                    put("requester_id", identity.deviceId.toString())
                    put("target_device_id", targetDeviceId)
                    put("path", path)
                }
            )
            kotlinx.coroutines.withTimeout(timeoutMs) { deferred.await() }
        } catch (e: Exception) {
            RemoteListDirResult(path, emptyList(), e.message ?: "Timed out")
        } finally {
            pendingBrowse.remove(reqId)
        }
    }

    fun pullRemoteFile(targetDeviceId: String, relPath: String) {
        val ws = activeSocket.get() ?: return
        sendEnvelope(
            ws,
            "pull_file_request",
            JSONObject().apply {
                put("requester_id", identity.deviceId.toString())
                put("target_device_id", targetDeviceId)
                put("path", relPath)
            }
        )
    }

    private fun handleIncomingFrame(
        ws: WebSocket,
        rawText: String,
        inviteToken: String?,
        consumeInvite: () -> Unit,
    ) {
        val env = JSONObject(rawText)
        val payload = env.optJSONObject("payload") ?: return
        val type = payload.optString("type")
        val data = payload.optJSONObject("data")

        when (type) {
            "auth_challenge" -> {
                data ?: return
                val nonceHex = data.getString("nonce_hex")
                val hubPubHex = data.getString("hub_public_key_hex")
                val sigHex = signHubChallenge(identity, nonceHex, hubPubHex)

                sendEnvelope(
                    ws,
                    "auth_response",
                    JSONObject().apply {
                        put("signature_hex", sigHex)
                        put("invite_token", inviteToken ?: JSONObject.NULL)
                    }
                )
                consumeInvite()
            }

            "welcome" -> {
                data ?: return
                val hubName = data.optString("hub_name", "AirBridge Hub")
                val trustState = data.optString("trust_state", "pending")
                val arr = data.optJSONArray("devices") ?: JSONArray()

                val roster = mutableListOf<PeerInfo>()
                trustedPeers.clear()

                for (i in 0 until arr.length()) {
                    val item = arr.getJSONObject(i)
                    val peer = PeerInfo(
                        id = item.getString("id"),
                        displayName = item.getString("display_name"),
                        platform = item.getString("platform"),
                        trustState = item.getString("trust_state"),
                    )
                    if (peer.id != identity.deviceId.toString()) {
                        roster.add(peer)
                        if (peer.trustState == "trusted") {
                            trustedPeers[peer.id] = peer
                        }
                    }
                }

                onWelcomeInfo(hubName, trustState)
                onStatusChanged(
                    if (trustState == "trusted") "Connected to $hubName"
                    else "Awaiting hub approval ($hubName)"
                )
                onRosterUpdated(roster)
            }

            "transfer_offer" -> {
                data ?: return
                val transferId = data.getString("transfer_id")
                val senderId = data.getString("sender_id")
                val fileName = data.getString("file_name")
                val byteSize = data.getLong("byte_size")
                val sha256Hex = data.getString("sha256_hex")

                val isTrusted = trustedPeers.containsKey(senderId)
                val configuredAuto = autoAcceptSenders()
                val isAutoAccepted = configuredAuto.isEmpty() || configuredAuto.contains(senderId)

                if (!isTrusted || !isAutoAccepted) {
                    sendEnvelope(
                        ws,
                        "transfer_decision",
                        JSONObject().apply {
                            put("transfer_id", transferId)
                            put("accepted", false)
                        }
                    )
                    return
                }

                pendingInbound[transferId] = PendingInboundOffer(fileName, byteSize, sha256Hex)
                sendEnvelope(
                    ws,
                    "transfer_decision",
                    JSONObject().apply {
                        put("transfer_id", transferId)
                        put("accepted", true)
                        put("direct_endpoint", JSONObject.NULL)
                    }
                )
            }

            "transfer_decision" -> {
                data ?: return
                val transferId = data.getString("transfer_id")
                val accepted = data.getBoolean("accepted")
                val outbound = pendingOutbound[transferId] ?: return

                if (!accepted) {
                    pendingOutbound.remove(transferId)
                    return
                }

                val directObj = data.optJSONObject("direct_endpoint")
                val endpointsArr = directObj?.optJSONArray("candidates") ?: data.optJSONArray("direct_endpoints") ?: JSONArray()
                val endpoints = buildList {
                    for (i in 0 until endpointsArr.length()) {
                        add(endpointsArr.getString(i))
                    }
                }
                outbound.directEndpoints = endpoints
                val tokenRaw = directObj?.optString("direct_token", "") ?: data.optString("direct_token", "")
                outbound.directToken = tokenRaw.takeIf { it.isNotEmpty() && it != "null" }
            }

            "list_dir_response" -> {
                data ?: return
                val reqId = data.optString("request_id", "")
                val path = data.optString("path", "")
                val err = data.optString("error", "").takeIf { it.isNotEmpty() && it != "null" }
                val arr = data.optJSONArray("entries") ?: JSONArray()
                val entries = buildList {
                    for (i in 0 until arr.length()) {
                        val obj = arr.getJSONObject(i)
                        add(
                            RemoteDirEntry(
                                name = obj.optString("name", ""),
                                isDir = obj.optBoolean("is_dir", false),
                                byteSize = obj.optLong("byte_size", 0L),
                                modifiedUnix = obj.optLong("modified_unix", 0L),
                            )
                        )
                    }
                }
                pendingBrowse.remove(reqId)?.complete(RemoteListDirResult(path, entries, err))
            }

            "list_dir_request" -> {
                data ?: return
                val reqId = data.optString("request_id", "")
                val requesterId = data.optString("requester_id", "")
                val path = data.optString("path", "")
                scope.launch {
                    val result = if (!trustedPeers.containsKey(requesterId)) {
                        RemoteListDirResult(path, emptyList(), "unauthorized")
                    } else {
                        listAndroidSharedDirectory(context, path)
                    }
                    val entriesArr = JSONArray()
                    result.entries.forEach { e ->
                        entriesArr.put(
                            JSONObject().apply {
                                put("name", e.name)
                                put("is_dir", e.isDir)
                                put("byte_size", e.byteSize)
                                put("modified_unix", e.modifiedUnix)
                            }
                        )
                    }
                    sendEnvelope(
                        ws,
                        "list_dir_response",
                        JSONObject().apply {
                            put("request_id", reqId)
                            put("requester_id", requesterId)
                            put("target_device_id", identity.deviceId.toString())
                            put("path", result.path)
                            put("entries", entriesArr)
                            if (result.error != null) put("error", result.error)
                        }
                    )
                }
            }

            "pull_file_request" -> {
                data ?: return
                val requesterId = data.optString("requester_id", "")
                val path = data.optString("path", "")
                if (!trustedPeers.containsKey(requesterId)) return
                scope.launch {
                    val uri = resolveAndroidSharedUri(context, path) ?: return@launch
                    queueOutboundUri(requesterId, uri)
                }
            }

            "transfer_ready" -> {
                data ?: return
                val transferId = data.getString("transfer_id")
                val relayPath = data.getString("relay_path")
                val relayToken = data.getString("relay_token")

                if (relayPath.endsWith("/download")) {
                    val offer = pendingInbound.remove(transferId) ?: return
                    scope.launch {
                        runCatching {
                            downloadToDownloadsVerified(
                                context = context,
                                httpClient = httpClient,
                                url = "$currentHttpBaseUrl$relayPath",
                                bearerToken = relayToken,
                                fileName = offer.fileName,
                                expectedByteSize = offer.byteSize,
                                expectedSha256Hex = offer.sha256Hex,
                            )
                        }.onSuccess { savedUri ->
                            onFileSaved(offer.fileName, savedUri)
                        }.onFailure { err ->
                            Log.e("AirBridge", "Download failed for ${offer.fileName}: ${err.message}", err)
                            onStatusChanged("Receive failed: ${err.message}")
                        }
                    }
                } else if (relayPath.endsWith("/upload")) {
                    val outbound = pendingOutbound.remove(transferId) ?: return
                    scope.launch {
                        runCatching {
                            sendUriWithDirectFallback(
                                context = context,
                                prepared = outbound.prepared,
                                transferId = transferId,
                                directEndpoints = outbound.directEndpoints,
                                directToken = outbound.directToken,
                                hubBaseUrl = currentHttpBaseUrl,
                                hubRelayPath = relayPath,
                                hubRelayToken = relayToken,
                            )
                        }.onSuccess { route ->
                            onFileSent(outbound.prepared.fileName, route)
                        }.onFailure { err ->
                            Log.e("AirBridge", "Upload failed for ${outbound.prepared.fileName}: ${err.message}", err)
                            onStatusChanged("Send failed: ${err.message}")
                        }
                    }
                }
            }
        }
    }

    private fun sendEnvelope(ws: WebSocket, type: String, data: JSONObject?) {
        val envelope = JSONObject().apply {
            put("version", JSONObject().apply {
                put("major", 1)
                put("minor", 0)
            })
            put("payload", JSONObject().apply {
                put("type", type)
                if (data != null) put("data", data)
            })
        }
        ws.send(envelope.toString())
    }
}