# Kite (AirBridge) Security Model

kite pairs **ED25519 device identities** , **explicit network enrollment** and **single-use transfer capability tokens** so only trusted peers can browse files and exchange payloads.

##1. Device Identity & Challenge-Response Auth

every node-hub , dekstop daemon and android client generates and save the keypair along with deeviceid

- **Fingerprints** public keys are summarized as  a colon-seperate , upper- hex digest of the first 16 bytes of sha2556 , for human verification.
- **Mututal Handshake ** on websocket connection(ws://) , client must complete 
	auth withoin 10sec 
1. clinet  sends `hello` (device_id , display_name , platform , publidc_key_hex and hub_public_kkey_hex)
2. Hub responds with authchakkenge containing a frsh random nounce_hex and hub_public_key_hex
client signs the domain-seperate transcript (`"airbridge-auth-challenge-v1:" || device_id || nonce || hub_public_key_bytes`) and returns `AuthResponse`.
**key pinning :** once a deviceid is registered in a hub sqlite store(`sqliteIdentityStore`), presenting a differnet public key triggers `keymismatch` an reject the session.

## 2. Enrollment & Trust Lifecycle
Authentication proves *who* a device is ; enrollment determines *whether* it is trusted:

| Mechanism | Purpose | Endpoint / Flow |
| :--- | :--- | :--- |
|**Network claim & passcode**| claims an unclaimed hub and gates new joins | POST /network/setup` (`AIRBRIDGE_PASSCODE`) |
|**one-time Invite Tokens**|enrolls a peer hithout sharing the network passcode |`POST /invites` -> `AuthResponse.invite_token` |
|**Explicit device approval** | promptes a pending peer to trusted | `POST /devices/{id}/approve`|
|**Revocation**|blocks a compromised or retired device | hub sqlite `trustState check (`IdentityError::Revoked`) |

only **trusted** peers appear in peer listes , receive file offers , or can issue `ListDirRequest` / `PullFileRequest` remote-browsing calls. 

## 3. Transfer Integrity & capability Tokens 

File transfer follow a gated control-plane handshake (`TransferOffer` -> `transferDecision` -> `TransferReady`) before any payload bytes move:

- **Explicit Consent:** transfers stay in `offered` until the recipient accepts (`TransferDecision.accepted = true`)
- **Scoped Relay Tokens:** Each acceptes hub-relayed transfer mints a short-live  `relay_token`
  that bindes the connection for the duration of the upload/download.
- ** payload & path safety: ** 
    - sanitize_file_name strips control characters , derive prefixes and directory traversal segments.
    - `validate_transfer_size ` enforces `limits.max_transfer_bytes`.
    - offers declare `sha256_hex` 

## 4. Transport & Operational Boundaries

- ** LAN vs. Untrusted Network: ** the hub serves `http://` and `ws://` on port `5678` by default . on trusted local networks this avoids TLS cerificate friction; over the internet or public wifi , run kite inside **Tailscale**
- **Hub Trust on a VPS :** relayedd transfers stage payloads temporarily in `./transfers` on the hub. Host `airbridge-hub` only on hardware or a VPS you control . 