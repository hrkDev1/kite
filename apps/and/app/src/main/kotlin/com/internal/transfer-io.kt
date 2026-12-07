package com.hck.kite.internal

import android.content.ContentValues
import android.content.Context
import android.net.Uri
import android.os.Environment
import android.provider.MediaStore
import android.provider.OpenableColumns
import android.webkit.MimeTypeMap
import java.io.IOException
import java.security.MessageDigest
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody
import okio.BufferedSink
import okio.source

data class PreparedUriFile(
        val uri: Uri,
        val fileName: String,
        val byteSize: Long,
        val sha256Hex: String,
)

suspend fun prepareUriForTransfer(context: Context, uri: Uri): PreparedUriFile =
        withContext(Dispatchers.IO) {
            val resolver = context.contentResolver
            var fileName = "shared_file.bin"
            resolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME), null, null, null)?.use {
                    cursor ->
                if (cursor.moveToFirst()) {
                    val idx = cursor.getColumnIndex(OpenableColumns.DISPLAY_NAME)
                    if (idx >= 0 && !cursor.isNull(idx)) {
                        fileName = cursor.getString(idx)
                    }
                }
            }

            val digest = MessageDigest.getInstance("SHA-256")
            var byteSize = 0L
            resolver.openInputStream(uri)?.use { input ->
                val buf = ByteArray(64 * 1024)
                while (true) {
                    val n = input.read(buf)
                    if (n == -1) break
                    digest.update(buf, 0, n)
                    byteSize += n
                }
            }
                    ?: throw IOException("Unable to open content URI: $uri")

            PreparedUriFile(uri, fileName, byteSize, digest.digest().toHexLower())
        }

suspend fun downloadToDownloadsVerified(
        context: Context,
        httpClient: OkHttpClient,
        url: String,
        bearerToken: String,
        fileName: String,
        expectedByteSize: Long,
        expectedSha256Hex: String,
): Uri =
        withContext(Dispatchers.IO) {
            val resolver = context.contentResolver
            val receiveFolder = loadAndroidSettings(context).receiveFolder
            val values =
                    ContentValues().apply {
                        put(MediaStore.Downloads.DISPLAY_NAME, fileName)
                        put(MediaStore.Downloads.MIME_TYPE, mimeTypeForFileName(fileName))
                        put(
                                MediaStore.Downloads.RELATIVE_PATH,
                                "${Environment.DIRECTORY_DOWNLOADS}/$receiveFolder"
                        )
                        put(MediaStore.Downloads.IS_PENDING, 1)
                    }

            val itemUri =
                    resolver.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, values)
                            ?: throw IOException("Failed to allocate MediaStore download entry")

            try {
                val request =
                        Request.Builder()
                                .url(url)
                                .header("Authorization", "Bearer $bearerToken")
                                .get()
                                .build()

                httpClient.newCall(request).execute().use { response ->
                    if (!response.isSuccessful) throw IOException("HTTP ${response.code}")
                    val body = response.body ?: throw IOException("Empty response body")
                    val digest = MessageDigest.getInstance("SHA-256")
                    var totalBytes = 0L

                    resolver.openOutputStream(itemUri)?.use { out ->
                        body.byteStream().use { input ->
                            val buffer = ByteArray(64 * 1024)
                            while (true) {
                                val read = input.read(buffer)
                                if (read == -1) break
                                totalBytes += read
                                if (totalBytes > expectedByteSize) {
                                    throw IOException("Payload exceeded declared byte_size")
                                }
                                digest.update(buffer, 0, read)
                                out.write(buffer, 0, read)
                            }
                            out.flush()
                        }
                    }
                            ?: throw IOException("Failed opening output stream")

                    val actualSha = digest.digest().toHexLower()
                    if (totalBytes != expectedByteSize ||
                                    !actualSha.equals(expectedSha256Hex, ignoreCase = true)
                    ) {
                        throw IOException("SHA-256 or byte count mismatch")
                    }
                }

                resolver.update(
                        itemUri,
                        ContentValues().apply { put(MediaStore.Downloads.IS_PENDING, 0) },
                        null,
                        null
                )
                itemUri
            } catch (e: Exception) {
                resolver.delete(itemUri, null, null)
                throw e
            }
        }

suspend fun sendUriWithDirectFallback(
        context: Context,
        prepared: PreparedUriFile,
        transferId: String,
        directEndpoints: List<String>,
        directToken: String?,
        hubBaseUrl: String,
        hubRelayPath: String,
        hubRelayToken: String,
): String =
        withContext(Dispatchers.IO) {
            val directClient =
                    OkHttpClient.Builder()
                            .connectTimeout(1500, TimeUnit.MILLISECONDS)
                            .readTimeout(0, TimeUnit.SECONDS)
                            .writeTimeout(0, TimeUnit.SECONDS)
                            .build()

            if (!directToken.isNullOrEmpty()) {
                for (ep in directEndpoints) {
                    val host =
                            if (ep.count { it == ':' } > 1 && !ep.startsWith("[")) "[$ep]" else ep
                    val url = "http://$host/direct/$transferId"
                    val ok =
                            runCatching {
                                        streamUriRequest(
                                                context,
                                                directClient,
                                                "PUT",
                                                url,
                                                directToken,
                                                prepared
                                        )
                                    }
                                    .isSuccess
                    if (ok) return@withContext "direct_lan"
                }
            }

            streamUriRequest(
                    context,
                    directClient,
                    "POST",
                    "${hubBaseUrl.trimEnd('/')}$hubRelayPath",
                    hubRelayToken,
                    prepared,
            )
            "hub_relay"
        }

private fun streamUriRequest(
        context: Context,
        client: OkHttpClient,
        method: String,
        url: String,
        bearerToken: String,
        prepared: PreparedUriFile,
) {
    val body =
            object : RequestBody() {
                override fun contentType() = "application/octet-stream".toMediaType()
                override fun contentLength(): Long = prepared.byteSize
                override fun writeTo(sink: BufferedSink) {
                    context.contentResolver.openInputStream(prepared.uri)?.source()?.use { src ->
                        sink.writeAll(src)
                    }
                            ?: throw IOException("Failed opening input stream for ${prepared.uri}")
                }
            }

    val req =
            Request.Builder()
                    .url(url)
                    .header("Authorization", "Bearer $bearerToken")
                    .method(method, body)
                    .build()

    client.newCall(req).execute().use { resp ->
        if (!resp.isSuccessful) {
            throw IOException("Upload rejected with HTTP ${resp.code}")
        }
    }
}

data class ReceivedFileItem(
        val uri: Uri,
        val name: String,
        val sizeBytes: Long,
)

fun mimeTypeForFileName(fileName: String): String {
    val ext = fileName.substringAfterLast('.', "").lowercase()
    if (ext.isEmpty()) return "application/octet-stream"
    return MimeTypeMap.getSingleton().getMimeTypeFromExtension(ext) ?: "application/octet-stream"
}

fun listReceivedFiles(context: Context): List<ReceivedFileItem> {
    val folder = loadAndroidSettings(context).receiveFolder
    val relPrefix = "${Environment.DIRECTORY_DOWNLOADS}/$folder/"
    val projection =
            arrayOf(
                    MediaStore.Downloads._ID,
                    MediaStore.Downloads.DISPLAY_NAME,
                    MediaStore.Downloads.SIZE,
            )
    val out = mutableListOf<ReceivedFileItem>()
    context.contentResolver.query(
                    MediaStore.Downloads.EXTERNAL_CONTENT_URI,
                    projection,
                    "${MediaStore.Downloads.RELATIVE_PATH} LIKE ?",
                    arrayOf("$relPrefix%"),
                    "${MediaStore.Downloads.DATE_ADDED} DESC",
            )
            ?.use { cursor ->
                val idCol = cursor.getColumnIndexOrThrow(MediaStore.Downloads._ID)
                val nameCol = cursor.getColumnIndexOrThrow(MediaStore.Downloads.DISPLAY_NAME)
                val sizeCol = cursor.getColumnIndexOrThrow(MediaStore.Downloads.SIZE)
                while (cursor.moveToNext()) {
                    val id = cursor.getLong(idCol)
                    out +=
                            ReceivedFileItem(
                                    uri =
                                            Uri.withAppendedPath(
                                                    MediaStore.Downloads.EXTERNAL_CONTENT_URI,
                                                    id.toString()
                                            ),
                                    name = cursor.getString(nameCol) ?: "file",
                                    sizeBytes = cursor.getLong(sizeCol),
                            )
                }
            }
    return out
}

fun listAndroidSharedDirectory(context: Context, rawPath: String): RemoteListDirResult {
    val clean = rawPath.trim().trim('/')
    if (Environment.isExternalStorageManager()) {
        val root = Environment.getExternalStorageDirectory()
        val target = if (clean.isEmpty()) root else java.io.File(root, clean)
        val rootCanonical = runCatching { root.canonicalPath }.getOrNull()
        val targetCanonical = runCatching { target.canonicalPath }.getOrNull()
        if (rootCanonical == null || targetCanonical == null ||
            (targetCanonical != rootCanonical && !targetCanonical.startsWith("$rootCanonical/"))
        ) {
            return RemoteListDirResult(clean, emptyList(), "access denied")
        }
        if (!target.exists() || !target.isDirectory) {
            return RemoteListDirResult(clean, emptyList(), "not a directory")
        }
        val items = target.listFiles()?.toList().orEmpty()
            .filter { !it.name.startsWith(".") }
            .sortedWith(compareBy<java.io.File>({ !it.isDirectory }, { it.name.lowercase() }))
            .map { f ->
                RemoteDirEntry(
                    name = f.name,
                    isDir = f.isDirectory,
                    byteSize = if (f.isDirectory) 0L else f.length(),
                    modifiedUnix = f.lastModified() / 1000L,
                )
            }
        return RemoteListDirResult(clean, items)
    }

    if (clean.isEmpty()) {
        val now = System.currentTimeMillis() / 1000L
        return RemoteListDirResult(
            path = "",
            entries = listOf(
                RemoteDirEntry("Downloads", true, 0L, now),
                RemoteDirEntry("Pictures", true, 0L, now),
                RemoteDirEntry("Documents", true, 0L, now),
            ),
        )
    }

    val top = clean.substringBefore('/')
    val collectionUri = when (top) {
        "Downloads" -> MediaStore.Downloads.EXTERNAL_CONTENT_URI
        "Pictures" -> MediaStore.Images.Media.EXTERNAL_CONTENT_URI
        "Documents" -> MediaStore.Files.getContentUri("external")
        else -> return RemoteListDirResult(clean, emptyList(), "Unknown folder: $top")
    }

    val entries = mutableListOf<RemoteDirEntry>()
    val projection = arrayOf(
        MediaStore.MediaColumns.DISPLAY_NAME,
        MediaStore.MediaColumns.SIZE,
        MediaStore.MediaColumns.DATE_MODIFIED,
    )
    val selection = if (top == "Documents") {
        "${MediaStore.MediaColumns.RELATIVE_PATH} LIKE ?"
    } else {
        null
    }
    val selectionArgs = if (top == "Documents") arrayOf("Documents/%") else null

    runCatching {
        context.contentResolver.query(
            collectionUri,
            projection,
            selection,
            selectionArgs,
            "${MediaStore.MediaColumns.DATE_MODIFIED} DESC",
        )?.use { cursor ->
            val nameCol = cursor.getColumnIndexOrThrow(MediaStore.MediaColumns.DISPLAY_NAME)
            val sizeCol = cursor.getColumnIndexOrThrow(MediaStore.MediaColumns.SIZE)
            val modCol = cursor.getColumnIndexOrThrow(MediaStore.MediaColumns.DATE_MODIFIED)
            val seen = HashSet<String>()
            while (cursor.moveToNext() && entries.size < 200) {
                val name = cursor.getString(nameCol) ?: continue
                if (seen.add(name)) {
                    entries += RemoteDirEntry(
                        name = name,
                        isDir = false,
                        byteSize = cursor.getLong(sizeCol),
                        modifiedUnix = cursor.getLong(modCol),
                    )
                }
            }
        }
    }.onFailure { err ->
        return RemoteListDirResult(clean, emptyList(), err.message ?: "Query failed")
    }

    return RemoteListDirResult(clean, entries)
}

fun resolveAndroidSharedUri(context: Context, rawPath: String): Uri? {
    val clean = rawPath.trim().trim('/')
    if (clean.isEmpty()) return null
    if (Environment.isExternalStorageManager()) {
        val root = Environment.getExternalStorageDirectory()
        val target = java.io.File(root, clean)
        val rootCanonical = runCatching { root.canonicalPath }.getOrNull()
        val targetCanonical = runCatching { target.canonicalPath }.getOrNull()
        if (rootCanonical != null && targetCanonical != null &&
            targetCanonical.startsWith("$rootCanonical/") && target.isFile
        ) {
            return Uri.fromFile(target)
        }
        return null
    }
    val top = clean.substringBefore('/')
    val fileName = clean.substringAfter('/', "")
    if (fileName.isEmpty()) return null

    val collectionUri = when (top) {
        "Downloads" -> MediaStore.Downloads.EXTERNAL_CONTENT_URI
        "Pictures" -> MediaStore.Images.Media.EXTERNAL_CONTENT_URI
        "Documents" -> MediaStore.Files.getContentUri("external")
        else -> return null
    }

    context.contentResolver.query(
        collectionUri,
        arrayOf(MediaStore.MediaColumns._ID),
        "${MediaStore.MediaColumns.DISPLAY_NAME} = ?",
        arrayOf(fileName),
        "${MediaStore.MediaColumns.DATE_MODIFIED} DESC",
    )?.use { cursor ->
        if (cursor.moveToFirst()) {
            val id = cursor.getLong(cursor.getColumnIndexOrThrow(MediaStore.MediaColumns._ID))
            return Uri.withAppendedPath(collectionUri, id.toString())
        }
    }
    return null
}
