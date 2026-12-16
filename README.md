<p align="center">
  <img src="assets/kite-icon.png" alt="Kite Logo" width="128" />
</p>

# Kite (AirBridge)

A self-hosted , local-network file -sharing ecosystem inspired by airdrop,kite pairs a rust hub with a headless go linux desktop daemon and cli featureing kde dolhpine integration(for now will add nautilus , and thunder later too.) and a native Android app.

## key features 
- ** zero-config local discovery**
; Advertises and discovers hub on the LAN via mDNS/DNS-SD(`_airbridge._tcp.local.`) or connects directly over Tailscale ( `100.x.y.z` / MagicDNS) and public VPS IPs.
- ** cryptographic device intigrity** Each node persists an ED25519 keypair and device UUID , backed by SQL-lite enrollment and invite-token and network passcodes on the hub.
**verified transfers**: websocket control plane (`hello -> Offer -> `accept/Reject`) pair with the HTTP CHUNKED STAGING AND SHA-256 integrity verification.
-** Linux desktop & Dolphine integration**: Background daemon (`kite`) with ipc , shell tab-completion (`bash`/`fish`), multi-profile support (`--profile`) , automatic KDE Dolphine context-menu entried , and  a local WebDAV mount (127.0.0.1:47825) for browsing remote peers.
- ** Android Client ** Auto-discovery , system share-sheet integration, full-folder remote browsing , and optional full strage access.

## Quick Install (Prebuilt Releases)

### Linux Desktop Client (`kite`)
```
curl -fsSL https://raw.githubusercontent.com/hrkDev1/kite/main/scripts/install-release.sh | bash
```

Reload your shell for path changes to take effort :

```
kite network
kite tailscale # Discover & connect over TailScale (100.x.y.z / MagicDNS)
```

### Android app

Download `kite-android.apk` from [GitHub Releases](https://github.com/hrkDev1/kite/releases/latest)

---

## Hosting the Hub on a Free VPS(+ Tailscale)

Running `airbridge-hub` on a free VPS lets your laptops and phones connect from **any** network (wifi , mobile data , or differnet subnets) without needing your home pc awake.

### 1. Install & start Hub on the Vps

```bash

```

*(Or from source: `cargo run --release -p airbridge-hub`.)*

By default , the hub looks for `configs/airbridge.toml` (override with `AIRBRIDGE_CONFIG`) and falls back to `0.0.0.0.5678` wuth websocket path `/ws` , SQLite database `./data/airbridge.db` , and transfer staging in `./transfers`.


### 2. Connect via Public IP or TailScale 

* **Tailscale**:
1. Insstall TailScale on the VPS (`tailscale up `) on yout laptop / phone.
2. Note the vps Tailscale IP (`tailscale ip -4`, e.g. , 100.x.y.z`) or MagicDNS name.
3. no public port needed to be exposed to the internet .



idk if its currently working or not but you should not do it as if that vps was controlled by a malicious actor then he would have acces to all your data of all your pc , 
* **Public VPS IP:** Open TCP port 5678 in your VPS firewall/security group and connect to `<VPS_PUBLIC_IP:5678>`

problem i found : please dont run it on a mix of mobile internet or through tailscale , as it will not work its the current limitation i cant solve it , if i was able to solve it later i will add it.

### #. Claim / Join the Network 
* **First device (android `network -> Create` or `kite network --create`): **
Enter the ip/tailscale ip (normallly it already contain a scanner so not needed normally ) , a **Network Name** and the **passcode**
* **other devices (`Network -> Join` or `kite network` / `kite tailscale`):**
select the hub and enter the same passcode to enroll as Trusted.


## Usage & CLi reference 

### Linux CLI (`kite`)

| Command | Description |
| --- | --- |
|`kite daemon`| run the persistent background daemon (websocket , WebDAV & Dolphin integration) |
|`kite network`| scan lan/ saved hubs , --create or --join a network (`--name`,`--passcode`)|
|`kite tailscale`| scan Tailscale peers (`100.x.y.z` / MagicDNS ) and connect |
|`kite peers`| ist connected and cached trusted peers|
|`kite browse <peer> [path]`| browse file to a trusted peer (supports Tab completion ; alias: `send`) |
|`kite config `| view settings and set `--received-dir <path>` (e.g , `~/Downloads/Kite`)
|`kite whoami`| print this device UUID , Ed25519 public ket , and fingerprint |
|`kite pull <peer> <remote path>`| download a file from aremote trusted peer|
| `kite interfaces` | list usable network interfaces and their detected mode (`lan` / `tailscale`) |
| `kite config` | view settings and set `--receive-dir <path>`, `--net-mode <auto\|lan\|tailscale>`, or `--iface <name>` |


**Global Flags:** `--profile <name>` (isolated peer profile on one host), `--name <display-name>`, `--hub <ws-url>`

### KDE Dolphine & WebDAV Integration

When `kite` is running with trusted peers online:
* **Right-click any file ** -> `send to `<peer> via kite`
* **Browse remote devices** -> open `webdav://127.0.0.1:47825/` (or **Network -> Kite Devices**)

## ANdroid app

* **Auto-connect:** scans Lan via mDNS and falls back to saved/Tailscale hubs (paushed after 5 failed retries in background ; resume on reopen ).
* **share / send** share from any file manafer and ab a  peer in 1 click , or tap **send** on a peer card to pick files.
* **Explore:** Tap **Files ** on a peer card for full-screen folder browsing with in-folder search and tap-to download & open. 
* **Full storage access:** Tap **grant full storage access** so remote peers can browse all folders on the phone.
---


##Repository Structure 

| path | Description | 
| :--- | :--- |
|`crates/hub`| Axum HTTP/WebSocket hub daemon (`airbridge-hub) with SQLite identity store and transfer.
| `crates/core` | Shred domain models(`deviceID`,`DeviceInfo`,`hub-Info` and `config`) and  error types | 
|`crate/protocol`| Versioned wire messages and control-plane definitions(`PROTOCOL_VERSION=1) | 
|`crates/identity`| Ed25519 keypairs , fingureprints , and SQLite trusted-peer stroage mDNS/DNS-SD peer andhub discovery | 
|`crates/transfer`| Transfer Coordinator , state machine , and streaming SHA-256 verification | 
|`apps/desktop-go`| Headless Linux daemon and CLI (`airbridge-desktop) with KDE dolphin & shell integration |
|`apps/desktop| Desktop UI client workspace |
|`apps/and`| android Client workspace |
|`configs`| Example hub configration (`airbridge.example.toml)|
|`docs/`| Architecture, protocol , and security specifications |
|`scripts`| Local setup helpers (`bootstrap.sh) |


## Prerequisities 

- **Rust**: `1.88+` with cargo , rustfmt and clippy
- **go**: `1.27`

## Quick Start
### 1. Bootstrap & Start the hub

```
./scripts/bootstrap.sh
cargo run -p airbridge-hub
```
by default the hub looks for `configs/airbridge.toml` (override with `AIRBRIDGE_CONFIG`) and falls back to `127.0.0.1:5678` with websocket path `/ws` , SQLITE database `./data/airbridge.db` , and transfer staging in `./transfers`.

### 2. Build & run linux desktop Client 

```
cd apps/desktop
go build -o airbridge
```
start the daemin (auto-pairs on startup , sets up KDE Dolphine service mernu if installed and installs shell completions):

```
./airbridge
```

or connect to the explicit hub:

``` 
./airbridge --hub ws://127.0.0.1:5678
```

3. pair and send Files 
```
# create or join network interactively 

./airbridge network

#pair with an invite token 
./airbridge pair <invite-token>

#List cached trusted peers and send files 
./airbridge peers
./airbridge send <device-name> ./path/to/file.txt

if your machine has multiple active interfaces , its preferable to pin on as if not then the daemon will boardcast to each interface causing it to disconnect automatically , 

``` bash 

kite interfaces

# run pinned by mode
kite -net-mode tailscale
kite --net-mode lan

#pin your interface through this command 
kite --iface wlan0 

# Persist the setting so running `kite` uses it automatically
kite config --net-mode lan --iface wlan0

```
## Configration 

```
cargo fmt --all -- --check
cargo clippy --workspcace -all-targets -- -D warnings
cargo test --workspace
```


note: if you seen somewhere airbridge in cli instead of kite  please ignore it , its really tough to change each one. 
