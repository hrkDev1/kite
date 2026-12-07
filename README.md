# Kite (AirBridge)

A self-hosted , local-network file -sharing ecosystem inspired by airdrop,kite pairs a rust hub with a headless go linux desktop daemon and cli featureing kde dolhpine integration(for now will add nautilus , and thunder later too.)

## key features 
- ** zero-config local discovery**
; Advertises and discovers hub on the LAN via mDNS/DNS-SD(`_airbridge._tcp.local.`)
- ** cryptographic device intigrity** Each node persists an ED25519 keypair and device UUID , backed by SQL-lite enrollment and invite-token pairing on the hub.
**verified transfers**: websocket control plane (`hello -> Offer -> `accept/Reject`) pair with the HTTP CHUNKED STAGING AND SHA-256 integrity verification.
-** Linux desktop & Dolphine integration**: Background Daemon(`airbrige) with IPC , shell tab-completion(`bash`/`fish`) , multi-profile support (`--profile`), and automatic KDE Dolphine context-menu entries. 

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
|`apps/android`| android Client workspace |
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

#Desktop CLI Reference 

|Commands | Discription |
| :--- | :--- |
|   `airbridge daemon`| run the persistent background daemon (websocket + dolphine intigration)
|`airbridge pair [token]| show current connection and pair/add a hub network 
|`airbridge network`| scan hubs , `--create` , `--join ` a network (`--name` , `--passcode`) | 
|`airbridge peers`| list paired and cached trusted peers |
|`airbridge files` | list received files in the configured receive folder |
|`airbridge config`| view settings or set `--receive-dir <path>` |
|`airbridge whoami` | print this device uuid , ed25519 public key , and key
|`airbridge status`| Show device ID , daemon status , and apir hub networks |
|`airbridge shell-setup`| install `send <tab> completion for `bash` and `fish` | 

Global flags: `--profile <name>` (isolated peer profile on the one host), `--name <display-name>, `--hub <ws-url>`

## Configration 

```
cargo fmt --all -- --check
cargo clippy --workspcace -all-targets -- -D warnings
cargo test --workspace
```

## Futher Documentatio
- `docs/architecture.md` - system components and responsibilities 
- `docs/protocol.md` - control-plane flow and mDNS discovery
- `docs/security.md` - Identity , pairing and trust model 




