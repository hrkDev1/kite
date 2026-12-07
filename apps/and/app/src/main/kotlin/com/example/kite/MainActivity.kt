package com.hck.kite

import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Environment
import android.provider.Settings
import androidx.activity.ComponentActivity
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import com.hck.kite.internal.*
import kotlinx.coroutines.launch

class MainActivity : ComponentActivity() {
    private val sharedUrisState = mutableStateListOf<Uri>()

    private val multiPermLauncher =
            registerForActivityResult(ActivityResultContracts.RequestMultiplePermissions()) {}

    private var hasAllFilesAccess by mutableStateOf(false)

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        hasAllFilesAccess = Environment.isExternalStorageManager()
        requestRequiredPermissions()
        extractSharedUris(intent)
        startForegroundService(Intent(this, AirBridgeService::class.java))

        setContent {
            MaterialTheme {
                AirBridgeScreen(
                        sharedUris = sharedUrisState,
                        onPairWithToken = { token ->
                            val svcIntent =
                                    Intent(this, AirBridgeService::class.java)
                                            .putExtra(
                                                    AirBridgeService.EXTRA_INVITE_TOKEN,
                                                    token.trim()
                                            )
                            startForegroundService(svcIntent)
                        },
                        onToggleAutoAccept = { peerId, enabled ->
                            setAutoAcceptPeer(this, peerId, enabled)
                        },
                        onSendSharedToPeer = { peerId ->
                            val uris = sharedUrisState.toList()
                            sharedUrisState.clear()
                            uris.forEach { uri ->
                                AirBridgeService.enqueueOutboundUri(this, peerId, uri)
                            }
                        },
                        initialAutoAcceptIds = loadAutoAcceptPeers(this),
                    hasAllFilesAccess = hasAllFilesAccess,
                    onRequestAllFilesAccess = {
                        val intent = Intent(
                            Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION,
                            Uri.parse("package:$packageName")
                        )
                        runCatching { startActivity(intent) }
                    }
                )
            }
        }
    }

    override fun onStart() {
        super.onStart()
        hasAllFilesAccess = Environment.isExternalStorageManager()
        startForegroundService(
            Intent(this, AirBridgeService::class.java)
                .putExtra(AirBridgeService.EXTRA_FOREGROUND, true)
        )
    }

    override fun onStop() {
        super.onStop()
        startService(
            Intent(this, AirBridgeService::class.java)
                .putExtra(AirBridgeService.EXTRA_FOREGROUND, false)
        )
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        extractSharedUris(intent)
    }

    private fun extractSharedUris(intent: Intent?) {
        when (intent?.action) {
            Intent.ACTION_SEND -> {
                intent.getParcelableExtra(Intent.EXTRA_STREAM, Uri::class.java)?.let {
                    sharedUrisState.add(it)
                }
            }
            Intent.ACTION_SEND_MULTIPLE -> {
                intent.getParcelableArrayListExtra(Intent.EXTRA_STREAM, Uri::class.java)?.let {
                    sharedUrisState.addAll(it)
                }
            }
        }
    }

    private fun requestRequiredPermissions() {
        val needed = mutableListOf<String>()
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            listOf(
                Manifest.permission.POST_NOTIFICATIONS,
                Manifest.permission.READ_MEDIA_IMAGES,
                Manifest.permission.READ_MEDIA_VIDEO,
                Manifest.permission.READ_MEDIA_AUDIO,
            ).forEach { perm ->
                if (ContextCompat.checkSelfPermission(this, perm) != PackageManager.PERMISSION_GRANTED) {
                    needed.add(perm)
                }
            }
        }
        if (needed.isNotEmpty()) {
            multiPermLauncher.launch(needed.toTypedArray())
        }
    }
}

@Composable
private fun AirBridgeScreen(
        sharedUris: List<Uri>,
        onPairWithToken: (String) -> Unit,
        onToggleAutoAccept: (String, Boolean) -> Unit,
        onSendSharedToPeer: (String) -> Unit,
        initialAutoAcceptIds: Set<String>,
        hasAllFilesAccess: Boolean,
        onRequestAllFilesAccess: () -> Unit,
) {
    val context = androidx.compose.ui.platform.LocalContext.current
    val scope = rememberCoroutineScope()
    var inviteInput by remember { mutableStateOf("") }
    val peers by AirBridgeService.livePeers.collectAsState()
    val status by AirBridgeService.statusText.collectAsState()
    val logs by AirBridgeService.liveLogs.collectAsState()
    val connectedHubName by AirBridgeService.connectedHubName.collectAsState()
    val connectedHubUrl by AirBridgeService.connectedHubUrl.collectAsState()
    val isTrusted by AirBridgeService.isTrusted.collectAsState()
    var autoAcceptSet by remember { mutableStateOf(initialAutoAcceptIds) }
    var showSettings by remember { mutableStateOf(false) }
    var showNetworkDialog by remember { mutableStateOf(false) }
    var browsingPeer by remember { mutableStateOf<PeerInfo?>(null) }
    var activeTab by remember { mutableStateOf("peers") }
    var pendingPickPeerId by remember { mutableStateOf<String?>(null) }
    var settings by remember { mutableStateOf(loadAndroidSettings(context)) }
    var savedNetworks by remember { mutableStateOf(loadSavedNetworks(context)) }
    var receivedFiles by remember { mutableStateOf(listReceivedFiles(context)) }

    val filePicker =
            rememberLauncherForActivityResult(ActivityResultContracts.OpenMultipleDocuments()) { uris ->
                val targetPeer = pendingPickPeerId
                pendingPickPeerId = null
                if (targetPeer != null && uris.isNotEmpty()) {
                    uris.forEach { uri -> AirBridgeService.enqueueOutboundUri(context, targetPeer, uri) }
                }
            }

    Scaffold(modifier = Modifier.fillMaxSize()) { padding ->
        Column(
                modifier = Modifier.padding(padding).padding(16.dp).fillMaxSize(),
                verticalArrangement = Arrangement.spacedBy(12.dp)
        ) {
            Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.SpaceBetween,
                    verticalAlignment = Alignment.CenterVertically
            ) {
                Text("AirBridge", style = MaterialTheme.typography.headlineSmall)
                Row(horizontalArrangement = Arrangement.spacedBy(2.dp)) {
                    TextButton(
                            onClick = { activeTab = "peers" }
                    ) { Text("Peers") }
                    TextButton(
                            onClick = {
                                receivedFiles = listReceivedFiles(context)
                                activeTab = "received"
                            }
                    ) { Text("Files") }
                    TextButton(onClick = {
                        savedNetworks = loadSavedNetworks(context)
                        showNetworkDialog = true
                    }) { Text("Network") }
                    TextButton(onClick = { activeTab = "logs" }) { Text("Logs") }
                    TextButton(onClick = { showSettings = true }) { Text("Settings") }
                }
            }
            Text(status, style = MaterialTheme.typography.bodyMedium)

            if (!hasAllFilesAccess) {
                OutlinedButton(
                        onClick = onRequestAllFilesAccess,
                        modifier = Modifier.fillMaxWidth()
                ) { Text("Grant Full Storage Access (share all folders)") }
            }

            if (activeTab == "peers") {
                if (isTrusted) {
                    Card(modifier = Modifier.fillMaxWidth()) {
                        Column(
                                modifier = Modifier.padding(12.dp),
                                verticalArrangement = Arrangement.spacedBy(2.dp)
                        ) {
                            Text(
                                    connectedHubName ?: "AirBridge Hub",
                                    style = MaterialTheme.typography.titleMedium
                            )
                            Text(
                                    "${connectedHubUrl ?: "LAN"} · Trusted (${peers.count { it.trustState == "trusted" }} peer(s))",
                                    style = MaterialTheme.typography.bodySmall
                            )
                        }
                    }
                } else {
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        OutlinedTextField(
                                value = inviteInput,
                                onValueChange = { inviteInput = it },
                                label = { Text("Passcode (or use Network tab)") },
                                placeholder = { Text("kite-pair") },
                                singleLine = true,
                                modifier = Modifier.weight(1f)
                        )
                        Button(
                                onClick = {
                                    if (inviteInput.isNotBlank()) {
                                        onPairWithToken(inviteInput)
                                        inviteInput = ""
                                    }
                                },
                                modifier = Modifier.align(Alignment.CenterVertically)
                        ) { Text("Pair") }
                    }
                }

                if (!isTrusted) {
                    Text(
                            "Not connected to a trusted network yet. Use Network tab or enter passcode above.",
                            style = MaterialTheme.typography.bodySmall
                    )
                } else {
                    if (sharedUris.isNotEmpty()) {
                        Text(
                                "Tap a peer to send ${sharedUris.size} shared file(s):",
                                style = MaterialTheme.typography.titleMedium
                        )
                    } else {
                        Text(
                                "Paired Devices",
                                style = MaterialTheme.typography.titleMedium
                        )
                    }

                    LazyColumn(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        items(peers.filter { it.trustState == "trusted" }, key = { it.id }) { peer ->
                            Card(
                                    onClick = {
                                        if (sharedUris.isNotEmpty()) {
                                            onSendSharedToPeer(peer.id)
                                        } else {
                                            pendingPickPeerId = peer.id
                                            filePicker.launch(arrayOf("*/*"))
                                        }
                                    },
                                    modifier = Modifier.fillMaxWidth()
                            ) {
                                Row(
                                        modifier = Modifier.padding(12.dp).fillMaxWidth(),
                                        horizontalArrangement = Arrangement.SpaceBetween,
                                        verticalAlignment = Alignment.CenterVertically
                                ) {
                                    Column(modifier = Modifier.weight(1f)) {
                                        Text(peer.displayName, style = MaterialTheme.typography.titleSmall)
                                        Text(peer.platform, style = MaterialTheme.typography.bodySmall)
                                    }
                                    if (sharedUris.isNotEmpty()) {
                                        Button(onClick = { onSendSharedToPeer(peer.id) }) { Text("Send") }
                                    } else {
                                        Row(
                                                horizontalArrangement = Arrangement.spacedBy(6.dp),
                                                verticalAlignment = Alignment.CenterVertically
                                        ) {
                                            OutlinedButton(
                                                    onClick = {
                                                        browsingPeer = peer
                                                        activeTab = "browse"
                                                    }
                                            ) { Text("Files") }
                                            Button(
                                                    onClick = {
                                                        pendingPickPeerId = peer.id
                                                        filePicker.launch(arrayOf("*/*"))
                                                    }
                                            ) { Text("Send") }
                                            val checked = autoAcceptSet.isEmpty() || autoAcceptSet.contains(peer.id)
                                            Switch(
                                                    checked = checked,
                                                    onCheckedChange = { isOn ->
                                                        autoAcceptSet =
                                                                if (isOn) autoAcceptSet + peer.id
                                                                else autoAcceptSet - peer.id
                                                        onToggleAutoAccept(peer.id, isOn)
                                                    }
                                            )
                                        }
                                    }
                                }
                            }
                        }
                    }
                }
            } else if (activeTab == "received") {
                Text(
                        "Received in Downloads/${settings.receiveFolder}",
                        style = MaterialTheme.typography.titleMedium
                )
                LazyColumn(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    items(receivedFiles, key = { it.uri.toString() }) { item ->
                        Card(
                                onClick = {
                                    val openIntent =
                                            Intent(Intent.ACTION_VIEW).apply {
                                                setDataAndType(item.uri, mimeTypeForFileName(item.name))
                                                addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                                            }
                                    runCatching { context.startActivity(openIntent) }
                                },
                                modifier = Modifier.fillMaxWidth()
                        ) {
                            Column(modifier = Modifier.padding(12.dp)) {
                                Text(item.name, style = MaterialTheme.typography.titleSmall)
                                Text("${item.sizeBytes} bytes", style = MaterialTheme.typography.bodySmall)
                            }
                        }
                    }
                }
            } else if (activeTab == "browse" && browsingPeer != null) {
                val targetBrowsePeer = browsingPeer!!
                var currentPath by remember(targetBrowsePeer.id) { mutableStateOf("") }
                var entries by remember(targetBrowsePeer.id) { mutableStateOf<List<RemoteDirEntry>>(emptyList()) }
                var browseError by remember(targetBrowsePeer.id) { mutableStateOf<String?>(null) }
                var loading by remember(targetBrowsePeer.id) { mutableStateOf(true) }
                var refreshSeq by remember(targetBrowsePeer.id) { mutableIntStateOf(0) }
                var pullingName by remember(targetBrowsePeer.id) { mutableStateOf<String?>(null) }
                var searchQuery by remember(targetBrowsePeer.id, currentPath) { mutableStateOf("") }

                LaunchedEffect(targetBrowsePeer.id, currentPath, refreshSeq) {
                    loading = true
                    browseError = null
                    val res = AirBridgeService.browseRemoteDir(
                            peerId = targetBrowsePeer.id,
                            path = currentPath,
                            forceRefresh = refreshSeq > 0,
                    )
                    entries = res.entries
                    browseError = res.error
                    loading = false
                }

                Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically
                ) {
                    Column(modifier = Modifier.weight(1f)) {
                        Text(
                                "${targetBrowsePeer.displayName} · Explorer",
                                style = MaterialTheme.typography.titleMedium
                        )
                        Text(
                                if (currentPath.isEmpty()) "/ (Home)" else "/$currentPath",
                                style = MaterialTheme.typography.bodySmall
                        )
                    }
                    Row(horizontalArrangement = Arrangement.spacedBy(4.dp)) {
                        if (currentPath.isNotEmpty()) {
                            OutlinedButton(
                                    onClick = {
                                        currentPath = currentPath.substringBeforeLast('/', "")
                                        refreshSeq = 0
                                    }
                            ) { Text("Up") }
                        }
                        OutlinedButton(
                                enabled = !loading,
                                onClick = { refreshSeq++ }
                        ) { Text("Refresh") }
                        TextButton(
                                onClick = {
                                    browsingPeer = null
                                    activeTab = "peers"
                                }
                        ) { Text("Done") }
                    }
                }

                if (pullingName != null) {
                    Card(modifier = Modifier.fillMaxWidth()) {
                        Text(
                                "Downloading & opening ${pullingName}...",
                                modifier = Modifier.padding(12.dp),
                                style = MaterialTheme.typography.bodySmall
                        )
                    }
                }

                OutlinedTextField(
                        value = searchQuery,
                        onValueChange = { searchQuery = it },
                        label = { Text("Search in this folder") },
                        singleLine = true,
                        modifier = Modifier.fillMaxWidth()
                )

                val filteredEntries =
                        remember(entries, searchQuery) {
                            val q = searchQuery.trim()
                            if (q.isEmpty()) entries
                            else entries.filter { it.name.contains(q, ignoreCase = true) }
                        }

                if (loading) {
                    Box(
                            modifier = Modifier.fillMaxSize(),
                            contentAlignment = Alignment.Center
                    ) {
                        CircularProgressIndicator()
                    }
                } else if (browseError != null) {
                    Text(
                            browseError!!,
                            color = MaterialTheme.colorScheme.error,
                            style = MaterialTheme.typography.bodyMedium
                    )
                } else if (filteredEntries.isEmpty()) {
                    Text("(no matching files)", style = MaterialTheme.typography.bodyMedium)
                } else {
                    LazyColumn(
                            modifier = Modifier.weight(1f).fillMaxWidth(),
                            verticalArrangement = Arrangement.spacedBy(8.dp)
                    ) {
                        items(filteredEntries, key = { "${it.isDir}:${it.name}" }) { entry ->
                            Card(
                                    onClick = {
                                        val nextRel = if (currentPath.isEmpty()) entry.name else "$currentPath/${entry.name}"
                                        if (entry.isDir) {
                                            currentPath = nextRel
                                            refreshSeq = 0
                                        } else {
                                            pullingName = entry.name
                                            AirBridgeService.pullRemoteFile(targetBrowsePeer.id, nextRel, openAfterDownload = true)
                                        }
                                    },
                                    modifier = Modifier.fillMaxWidth()
                            ) {
                                Row(
                                        modifier = Modifier.padding(14.dp).fillMaxWidth(),
                                        horizontalArrangement = Arrangement.SpaceBetween,
                                        verticalAlignment = Alignment.CenterVertically
                                ) {
                                    Column(modifier = Modifier.weight(1f)) {
                                        Text(
                                                if (entry.isDir) "📁 ${entry.name}" else "📄 ${entry.name}",
                                                style = MaterialTheme.typography.titleSmall
                                        )
                                        Text(
                                                if (entry.isDir) "Folder" else formatFileSize(entry.byteSize),
                                                style = MaterialTheme.typography.bodySmall
                                        )
                                    }
                                    Text(
                                            if (entry.isDir) "Open" else "Download & Open",
                                            style = MaterialTheme.typography.labelMedium
                                    )
                                }
                            }
                        }
                    }
                }
            } else {
                Text("Connection Logs", style = MaterialTheme.typography.titleMedium)
                LazyColumn(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    items(logs.asReversed()) { line ->
                        Text(line, style = MaterialTheme.typography.bodySmall)
                    }
                }
            }
        }
    }

    if (showSettings) {
        var urlInput by remember { mutableStateOf(settings.hubUrl) }
        var portInput by remember { mutableStateOf(settings.hubPort.toString()) }
        var crossSubnet by remember { mutableStateOf(settings.crossSubnetManual) }
        var folderInput by remember { mutableStateOf(settings.receiveFolder) }

        AlertDialog(
                onDismissRequest = { showSettings = false },
                title = { Text("AirBridge Settings") },
                text = {
                    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        OutlinedTextField(
                                value = urlInput,
                                onValueChange = { urlInput = it },
                                label = { Text("Hub URL / IP (for different subnet)") },
                                singleLine = true
                        )
                        OutlinedTextField(
                                value = portInput,
                                onValueChange = { portInput = it.filter(Char::isDigit) },
                                label = { Text("Hub Port") },
                                singleLine = true
                        )
                        Row(
                                modifier = Modifier.fillMaxWidth(),
                                horizontalArrangement = Arrangement.SpaceBetween,
                                verticalAlignment = Alignment.CenterVertically
                        ) {
                            Text("Different subnet (skip mDNS)", modifier = Modifier.weight(1f))
                            Switch(checked = crossSubnet, onCheckedChange = { crossSubnet = it })
                        }
                        OutlinedTextField(
                                value = folderInput,
                                onValueChange = { folderInput = it },
                                label = { Text("Receive folder (Downloads/<name>)") },
                                singleLine = true
                        )
                    }
                },
                confirmButton = {
                    Button(
                            onClick = {
                                val next =
                                        AndroidSettings(
                                                hubUrl = urlInput,
                                                hubPort = portInput.toIntOrNull() ?: 5678,
                                                crossSubnetManual = crossSubnet,
                                                receiveFolder = folderInput
                                        )
                                saveAndroidSettings(context, next)
                                settings = next
                                showSettings = false
                                context.startForegroundService(
                                        Intent(context, AirBridgeService::class.java)
                                                .putExtra(AirBridgeService.EXTRA_RECONNECT, true)
                                )
                            }
                    ) { Text("Save & Reconnect") }
                },
                dismissButton = {
                    TextButton(onClick = { showSettings = false }) { Text("Cancel") }
                }
        )
    }

    if (showNetworkDialog) {
        var createNew by remember { mutableStateOf(true) }
        var netNameInput by remember { mutableStateOf("My AirBridge Network") }
        var netHostInput by remember { mutableStateOf(settings.hubUrl) }
        var netPortInput by remember { mutableStateOf(settings.hubPort.toString()) }
        var netPassInput by remember { mutableStateOf("") }
        var netError by remember { mutableStateOf<String?>(null) }
        var busy by remember { mutableStateOf(false) }
        var scanning by remember { mutableStateOf(true) }
        var availableHubs by remember { mutableStateOf<List<AvailableHub>>(emptyList()) }
        val tailscaleIp = remember { detectTailscaleLocalIp() }

        LaunchedEffect(Unit) {
            scanning = true
            availableHubs = scanAvailableHubs(context)
            scanning = false
        }

        AlertDialog(
                onDismissRequest = { if (!busy) showNetworkDialog = false },
                title = { Text(if (createNew) "Create Network" else "Join Network") },
                text = {
                    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                        Text(
                                if (tailscaleIp != null) "Tailscale VPN active ($tailscaleIp)"
                                else "LAN mDNS · or enter Tailscale IP / MagicDNS",
                                style = MaterialTheme.typography.labelSmall
                        )
                        Row(
                                modifier = Modifier.fillMaxWidth(),
                                horizontalArrangement = Arrangement.SpaceBetween,
                                verticalAlignment = Alignment.CenterVertically
                        ) {
                            Text(
                                    if (scanning) "Scanning for hubs..." else "Available Hubs (${availableHubs.size})",
                                    style = MaterialTheme.typography.labelMedium
                            )
                            TextButton(
                                    enabled = !scanning && !busy,
                                    onClick = {
                                        scanning = true
                                        scope.launch {
                                            availableHubs = scanAvailableHubs(context)
                                            scanning = false
                                        }
                                    }
                            ) { Text("Scan") }
                        }

                        if (availableHubs.isNotEmpty()) {
                            availableHubs.take(4).forEach { hub ->
                                Card(
                                        onClick = {
                                            netHostInput = hub.host
                                            netPortInput = hub.port.toString()
                                            netNameInput = hub.name
                                            createNew = !hub.claimed
                                            netError = null
                                        },
                                        modifier = Modifier.fillMaxWidth()
                                ) {
                                    Column(modifier = Modifier.padding(8.dp)) {
                                        Text(
                                                "${hub.name} (${if (hub.claimed) "Join" else "New"})",
                                                style = MaterialTheme.typography.titleSmall
                                        )
                                        Text(
                                                "${hub.host}:${hub.port}",
                                                style = MaterialTheme.typography.bodySmall
                                        )
                                    }
                                }
                            }
                        }

                        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            Button(
                                    onClick = { createNew = true; netError = null },
                                    modifier = Modifier.weight(1f)
                            ) { Text("Create") }
                            OutlinedButton(
                                    onClick = { createNew = false; netError = null },
                                    modifier = Modifier.weight(1f)
                            ) { Text("Join") }
                        }
                        if (createNew) {
                            OutlinedTextField(
                                    value = netNameInput,
                                    onValueChange = { netNameInput = it },
                                    label = { Text("Network Name") },
                                    singleLine = true
                            )
                        }
                        Row(
                                horizontalArrangement = Arrangement.spacedBy(6.dp),
                                verticalAlignment = Alignment.CenterVertically
                        ) {
                            OutlinedTextField(
                                    value = netHostInput,
                                    onValueChange = { netHostInput = it },
                                    label = { Text("Hub IP / Tailscale / MagicDNS") },
                                    placeholder = { Text("100.x.y.z or laptop.ts.net") },
                                    singleLine = true,
                                    modifier = Modifier.weight(1f)
                            )
                            TextButton(
                                    enabled = !busy && netHostInput.isNotBlank(),
                                    onClick = {
                                        busy = true
                                        netError = null
                                        scope.launch {
                                            val probed = probeManualHub(
                                                    netHostInput,
                                                    netPortInput.toIntOrNull() ?: 5678
                                            )
                                            busy = false
                                            if (probed == null) {
                                                netError = "No AirBridge hub reachable at $netHostInput"
                                            } else {
                                                netNameInput = probed.name
                                                createNew = !probed.claimed
                                            }
                                        }
                                    }
                            ) { Text("Probe") }
                        }
                        OutlinedTextField(
                                value = netPortInput,
                                onValueChange = { netPortInput = it.filter(Char::isDigit) },
                                label = { Text("Hub Port") },
                                singleLine = true
                        )
                        OutlinedTextField(
                                value = netPassInput,
                                onValueChange = { netPassInput = it },
                                label = { Text(if (createNew) "Create Network Passcode" else "Enter Network Passcode") },
                                singleLine = true
                        )
                        if (!createNew && savedNetworks.isNotEmpty()) {
                            Text("Saved Networks:", style = MaterialTheme.typography.labelMedium)
                            savedNetworks.take(3).forEach { saved ->
                                TextButton(
                                        onClick = {
                                            netHostInput = saved.hubUrl
                                            netPortInput = saved.hubPort.toString()
                                            netNameInput = saved.name
                                        }
                                ) { Text("${saved.name} (${saved.hubUrl}:${saved.hubPort})") }
                            }
                        }
                        if (netError != null) {
                            Text(netError!!, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
                        }
                    }
                },
                confirmButton = {
                    Button(
                            enabled = !busy,
                            onClick = {
                                busy = true
                                netError = null
                                scope.launch {
                                    val res = createOrJoinHubNetwork(
                                            context = context,
                                            hubUrl = netHostInput,
                                            hubPort = netPortInput.toIntOrNull() ?: 5678,
                                            networkName = netNameInput,
                                            passcode = netPassInput,
                                            createNew = createNew,
                                    )
                                    busy = false
                                    res.onSuccess {
                                        settings = loadAndroidSettings(context)
                                        savedNetworks = loadSavedNetworks(context)
                                        showNetworkDialog = false
                                    }.onFailure { err ->
                                        netError = err.message ?: "Failed to connect"
                                    }
                                }
                            }
                    ) { Text(if (createNew) "Create & Connect" else "Join & Connect") }
                },
                dismissButton = {
                    TextButton(enabled = !busy, onClick = { showNetworkDialog = false }) { Text("Cancel") }
                }
        )
    }
}

private fun formatFileSize(bytes: Long): String {
    if (bytes < 1024) return "$bytes B"
    val kb = bytes / 1024.0
    if (kb < 1024) return "%.1f KB".format(kb)
    val mb = kb / 1024.0
    if (mb < 1024) return "%.1f MB".format(mb)
    val gb = mb / 1024.0
    return "%.2f GB".format(gb)
}
