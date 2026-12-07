package com.hck.kite.internal

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import java.nio.ByteBuffer
import java.security.KeyFactory
import java.security.KeyPairGenerator
import java.security.KeyStore
import java.security.Signature
import java.security.spec.PKCS8EncodedKeySpec
import java.util.UUID
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

private val CHALLENGE_DOMAIN = "airbridge-auth-challenge-v1:".toByteArray(Charsets.UTF_8)
private const val KEYSTORE_ALIAS = "airbridge_identity_wrap_v1"
private const val PREFS_NAME = "airbridge_identity_prefs"

data class AndroidIdentity(
    val deviceId: UUID,
    val publicKeyHex: String,
    val pkcs8PrivateBytes: ByteArray,
)

fun loadOrCreateAndroidIdentity(context: Context): AndroidIdentity {
    val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
    val savedId = prefs.getString("device_id", null)
    val savedPub = prefs.getString("public_key_hex", null)
    val savedCipher = prefs.getString("enc_priv_b64", null)
    val savedIv = prefs.getString("enc_iv_b64", null)

    if (savedId != null && savedPub != null && savedCipher != null && savedIv != null) {
        val cipher = Cipher.getInstance("AES/GCM/NoPadding").apply {
            init(
                Cipher.DECRYPT_MODE,
                getOrCreateMasterKey(),
                GCMParameterSpec(128, Base64.decode(savedIv, Base64.NO_WRAP))
            )
        }
        val privBytes = cipher.doFinal(Base64.decode(savedCipher, Base64.NO_WRAP))
        return AndroidIdentity(
            deviceId = UUID.fromString(savedId),
            publicKeyHex = savedPub,
            pkcs8PrivateBytes = privBytes,
        )
    }

    val kp = KeyPairGenerator.getInstance("Ed25519").generateKeyPair()
    val x509 = kp.public.encoded
    val rawPub32 = x509.copyOfRange(x509.size - 32, x509.size)
    val pubHex = rawPub32.toHexLower()
    val privBytes = kp.private.encoded
    val newId = UUID.randomUUID()

    val cipher = Cipher.getInstance("AES/GCM/NoPadding").apply {
        init(Cipher.ENCRYPT_MODE, getOrCreateMasterKey())
    }
    val encrypted = cipher.doFinal(privBytes)

    prefs.edit()
        .putString("device_id", newId.toString())
        .putString("public_key_hex", pubHex)
        .putString("enc_priv_b64", Base64.encodeToString(encrypted, Base64.NO_WRAP))
        .putString("enc_iv_b64", Base64.encodeToString(cipher.iv, Base64.NO_WRAP))
        .apply()

    return AndroidIdentity(
        deviceId = newId,
        publicKeyHex = pubHex,
        pkcs8PrivateBytes = privBytes,
    )
}

fun signHubChallenge(
    identity: AndroidIdentity,
    nonceHex: String,
    hubPublicKeyHex: String,
): String {
    val nonceBytes = nonceHex.hexToBytes()
    val hubPubBytes = hubPublicKeyHex.hexToBytes()
    require(nonceBytes.size == 32 && hubPubBytes.size == 32) {
        "Nonce and hub public key must each be 32 bytes"
    }

    val uuidBytes = ByteBuffer.allocate(16).apply {
        putLong(identity.deviceId.mostSignificantBits)
        putLong(identity.deviceId.leastSignificantBits)
    }.array()

    val transcript = ByteArray(CHALLENGE_DOMAIN.size + 16 + 32 + 32)
    var offset = 0
    System.arraycopy(CHALLENGE_DOMAIN, 0, transcript, offset, CHALLENGE_DOMAIN.size)
    offset += CHALLENGE_DOMAIN.size
    System.arraycopy(uuidBytes, 0, transcript, offset, 16)
    offset += 16
    System.arraycopy(nonceBytes, 0, transcript, offset, 32)
    offset += 32
    System.arraycopy(hubPubBytes, 0, transcript, offset, 32)

    val privKey = KeyFactory.getInstance("Ed25519")
        .generatePrivate(PKCS8EncodedKeySpec(identity.pkcs8PrivateBytes))

    val sig = Signature.getInstance("Ed25519").run {
        initSign(privKey)
        update(transcript)
        sign()
    }
    return sig.toHexLower()
}

fun loadAutoAcceptPeers(context: Context): Set<String> =
    context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        .getStringSet("auto_accept_peers", emptySet()) ?: emptySet()

fun setAutoAcceptPeer(context: Context, peerId: String, enabled: Boolean) {
    val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
    val current = (prefs.getStringSet("auto_accept_peers", emptySet()) ?: emptySet()).toMutableSet()
    if (enabled) current.add(peerId) else current.remove(peerId)
    prefs.edit().putStringSet("auto_accept_peers", current).apply()
}

data class AndroidSettings(
    val hubUrl: String = "",
    val hubPort: Int = 5678,
    val crossSubnetManual: Boolean = false,
    val receiveFolder: String = "AirBridge",
)

fun loadAndroidSettings(context: Context): AndroidSettings {
    val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
    val folder = prefs.getString("receive_folder", "AirBridge")
        ?.trim()?.ifEmpty { "AirBridge" } ?: "AirBridge"
    return AndroidSettings(
        hubUrl = prefs.getString("hub_url", "")?.trim().orEmpty(),
        hubPort = prefs.getInt("hub_port", 5678).coerceIn(1, 65535),
        crossSubnetManual = prefs.getBoolean("cross_subnet_manual", false),
        receiveFolder = folder,
    )
}

fun saveAndroidSettings(context: Context, settings: AndroidSettings) {
    val cleanFolder = settings.receiveFolder.trim()
        .replace("/", "")
        .replace("\\", "")
        .ifEmpty { "AirBridge" }
    context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE).edit()
        .putString("hub_url", settings.hubUrl.trim())
        .putInt("hub_port", settings.hubPort.coerceIn(1, 65535))
        .putBoolean("cross_subnet_manual", settings.crossSubnetManual)
        .putString("receive_folder", cleanFolder)
        .apply()
}

data class SavedNetwork(
    val name: String,
    val hubUrl: String,
    val hubPort: Int,
)

fun loadSavedNetworks(context: Context): List<SavedNetwork> {
    val raw = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        .getString("saved_networks_json", null) ?: return emptyList()
    return runCatching {
        val arr = org.json.JSONArray(raw)
        buildList {
            for (i in 0 until arr.length()) {
                val obj = arr.getJSONObject(i)
                add(
                    SavedNetwork(
                        name = obj.optString("name", "Network"),
                        hubUrl = obj.optString("hubUrl", ""),
                        hubPort = obj.optInt("hubPort", 5678),
                    )
                )
            }
        }
    }.getOrDefault(emptyList())
}

fun saveNetworkEntry(context: Context, entry: SavedNetwork) {
    val current = loadSavedNetworks(context).filterNot {
        it.hubUrl.equals(entry.hubUrl, ignoreCase = true) && it.hubPort == entry.hubPort
    }
    val updated = listOf(entry) + current
    val arr = org.json.JSONArray()
    updated.forEach { n ->
        arr.put(
            org.json.JSONObject().apply {
                put("name", n.name)
                put("hubUrl", n.hubUrl)
                put("hubPort", n.hubPort)
            }
        )
    }
    context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        .edit()
        .putString("saved_networks_json", arr.toString())
        .apply()
}

private fun getOrCreateMasterKey(): SecretKey {
    val ks = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
    (ks.getKey(KEYSTORE_ALIAS, null) as? SecretKey)?.let { return it }

    val spec = KeyGenParameterSpec.Builder(
        KEYSTORE_ALIAS,
        KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT
    )
        .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
        .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
        .setKeySize(256)
        .build()

    return KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore").run {
        init(spec)
        generateKey()
    }
}

fun ByteArray.toHexLower(): String = joinToString("") { "%02x".format(it) }

fun String.hexToBytes(): ByteArray {
    require(length % 2 == 0) { "Odd hex length" }
    return ByteArray(length / 2) { i ->
        substring(i * 2, i * 2 + 2).toInt(16).toByte()
    }
}

