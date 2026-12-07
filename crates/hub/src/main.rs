//! Entry point for the `AirBridge` self-hosted hub daemon.
//!
//! Runs the Axum HTTP/WebSocket control-plane server with SQLite-backed
//! Ed25519 device enrollment and active WebSocket session presence.

use std::collections::HashMap;
use std::env;
use std::net::{IpAddr, Ipv4Addr, SocketAddr};
use std::path::PathBuf;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use airbridge_core::{
    DeviceId, DeviceSummary, DiscoverySection, HubConfig, HubSection, LimitsSection,
    LoggingSection, StorageSection,
};
use airbridge_discovery::DEFAULT_SERVICE_TYPE;
use airbridge_identity::{IdentityError, LocalDeviceKeypair, SqliteIdentityStore, generate_nonce};
use airbridge_protocol::{ControlMessage, PROTOCOL_VERSION_MAJOR, ProtocolVersion, WireEnvelope};
use airbridge_transfer::TransferCoordinator;
use axum::extract::ws::{Message, WebSocket, WebSocketUpgrade};
use axum::extract::{ConnectInfo, State};
use axum::http::StatusCode;
use axum::response::IntoResponse;
use axum::routing::{get, post};
use axum::{Json, Router};
use futures_util::{SinkExt, StreamExt};
use serde::{Deserialize, Serialize};
use tokio::net::TcpListener;
use tokio::sync::{RwLock, mpsc};
use tokio::time::timeout;
use tracing::{error, info, warn};
use tracing_subscriber::EnvFilter;

/// Timeout for a newly connected WebSocket client to complete Ed25519 handshake.
const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(10);

struct NetworkSettings {
    name: String,
    passcode: Option<String>,
    claimed: bool,
}

struct AppState {
    config: HubConfig,
    hub_keypair: LocalDeviceKeypair,
    store: Mutex<SqliteIdentityStore>,
    /// Active authenticated WebSocket outbound channels keyed by `DeviceId`.
    sessions: RwLock<HashMap<DeviceId, mpsc::UnboundedSender<String>>>,
    transfers: RwLock<TransferCoordinator>,
    network: RwLock<NetworkSettings>,
}

#[derive(Serialize)]
struct HealthResponse {
    status: &'static str,
    hub_name: String,
    hub_fingerprint: String,
    protocol_version: ProtocolVersion,
    online_devices: usize,
}

#[derive(Serialize)]
struct InviteResponse {
    invite_token: String,
    pairing_uri: String,
}

#[derive(Serialize)]
struct NetworkStatusResponse {
    network_name: String,
    claimed: bool,
}

#[derive(Deserialize)]
struct NetworkSetupRequest {
    network_name: String,
    passcode: String,
    #[serde(default)]
    current_passcode: Option<String>,
}

fn default_config() -> HubConfig {
    HubConfig {
        hub: HubSection {
            name: String::from("AirBridge Local Hub"),
            bind_address: IpAddr::V4(Ipv4Addr::UNSPECIFIED),
            http_port: 5678,
            websocket_path: String::from("/ws"),
            pairing_passcode: Some(String::from("kite-pair")),
        },
        discovery: DiscoverySection {
            enabled: true,
            service_type: String::from(DEFAULT_SERVICE_TYPE),
        },
        storage: StorageSection {
            sqlite_path: PathBuf::from("./data/airbridge.db"),
            transfer_dir: PathBuf::from("./transfers"),
        },
        limits: LimitsSection {
            max_transfer_bytes: 1_073_741_824,
        },
        logging: LoggingSection {
            level: String::from("info"),
        },
    }
}

fn load_config() -> HubConfig {
    let config_path = env::var("AIRBRIDGE_CONFIG")
        .map_or_else(|_| PathBuf::from("configs/airbridge.toml"), PathBuf::from);

    let mut cfg = HubConfig::from_file(&config_path).unwrap_or_else(|_| default_config());
    if let Ok(pass) = env::var("AIRBRIDGE_PASSCODE") {
        let trimmed = pass.trim().to_string();
        cfg.hub.pairing_passcode = if trimmed.is_empty() { None } else { Some(trimmed) };
    }
    cfg
}

async fn health_handler(State(state): State<Arc<AppState>>) -> Json<HealthResponse> {
    let online_devices = state.sessions.read().await.len();
    let hub_name = state.network.read().await.name.clone();
    Json(HealthResponse {
        status: "ok",
        hub_name,
        hub_fingerprint: state.hub_keypair.fingerprint(),
        protocol_version: ProtocolVersion::default(),
        online_devices,
    })
}

async fn network_status_handler(State(state): State<Arc<AppState>>) -> Json<NetworkStatusResponse> {
    let net = state.network.read().await;
    Json(NetworkStatusResponse {
        network_name: net.name.clone(),
        claimed: net.claimed,
    })
}

async fn network_setup_handler(
    State(state): State<Arc<AppState>>,
    Json(req): Json<NetworkSetupRequest>,
) -> Result<Json<NetworkStatusResponse>, StatusCode> {
    let network_name = req.network_name.trim().to_string();
    let passcode = req.passcode.trim().to_string();
    if network_name.is_empty() || passcode.is_empty() {
        return Err(StatusCode::BAD_REQUEST);
    }

    {
        let mut net = state.network.write().await;
        if net.claimed
            && net.passcode.as_deref() != req.current_passcode.as_deref().map(str::trim)
        {
            return Err(StatusCode::FORBIDDEN);
        }

        {
            let store = state
                .store
                .lock()
                .map_err(|_| StatusCode::INTERNAL_SERVER_ERROR)?;
            store
                .set_network_settings(&network_name, &passcode)
                .map_err(|_| StatusCode::INTERNAL_SERVER_ERROR)?;
        }

        net.name = network_name.clone();
        net.passcode = Some(passcode);
        net.claimed = true;
    }

    broadcast_roster(&state).await;
    Ok(Json(NetworkStatusResponse {
        network_name,
        claimed: true,
    }))
}

async fn create_invite_handler(
    ConnectInfo(addr): ConnectInfo<SocketAddr>,
    State(state): State<Arc<AppState>>,
) -> Result<Json<InviteResponse>, StatusCode> {
    // Only allow generating pairing invites from localhost admin requests.
    if !addr.ip().is_loopback() {
        return Err(StatusCode::FORBIDDEN);
    }

    let token = {
        let store = state
            .store
            .lock()
            .map_err(|_| StatusCode::INTERNAL_SERVER_ERROR)?;
        store
            .issue_invite_token()
            .map_err(|_| StatusCode::INTERNAL_SERVER_ERROR)?
    };

    let pairing_uri = format!(
        "airbridge://{}:{}?fp={}&token={}",
        state.config.hub.bind_address,
        state.config.hub.http_port,
        state.hub_keypair.fingerprint(),
        token
    );

    info!(%pairing_uri, "Issued single-use pairing invite token");
    Ok(Json(InviteResponse {
        invite_token: token,
        pairing_uri,
    }))
}

async fn ws_handler(
    ws: WebSocketUpgrade,
    ConnectInfo(peer_addr): ConnectInfo<SocketAddr>,
    State(state): State<Arc<AppState>>,
) -> impl IntoResponse {
    ws.on_upgrade(move |socket| handle_ws_connection(socket, peer_addr, state))
}

async fn recv_envelope(
    receiver: &mut futures_util::stream::SplitStream<WebSocket>,
) -> Option<WireEnvelope> {
    while let Some(Ok(msg)) = receiver.next().await {
        match msg {
            Message::Text(text) => {
                if let Ok(env) = serde_json::from_str::<WireEnvelope>(&text)
                    && env.version.major == PROTOCOL_VERSION_MAJOR
                {
                    return Some(env);
                }
                return None;
            }
            Message::Close(_) => return None,
            _ => {}
        }
    }
    None
}

async fn send_envelope(
    tx: &mpsc::UnboundedSender<String>,
    payload: ControlMessage,
) -> Result<(), ()> {
    let envelope = WireEnvelope {
        version: ProtocolVersion::default(),
        payload,
    };
    let serialized = serde_json::to_string(&envelope).map_err(|_| ())?;
    tx.send(serialized).map_err(|_| ())
}

async fn build_active_device_roster(state: &AppState) -> Vec<DeviceSummary> {
    let active_ids: std::collections::HashSet<DeviceId> = {
        let sessions = state.sessions.read().await;
        sessions.keys().copied().collect()
    };

    state
        .store
        .lock()
        .ok()
        .and_then(|s| s.list().ok())
        .map(|records| {
            records
                .iter()
                .filter(|r| active_ids.contains(&r.device_id))
                .map(DeviceSummary::from)
                .collect()
        })
        .unwrap_or_default()
}


async fn approve_device_handler(
    ConnectInfo(addr): ConnectInfo<SocketAddr>,
    axum::extract::Path(id_str): axum::extract::Path<String>,
    State(state): State<Arc<AppState>>,
) -> Result<StatusCode, StatusCode> {
    if !addr.ip().is_loopback() {
        return Err(StatusCode::FORBIDDEN);
    }
    let uuid = uuid::Uuid::parse_str(&id_str).map_err(|_| StatusCode::BAD_REQUEST)?;
    let device_id = DeviceId(uuid);

    {
        let store = state
            .store
            .lock()
            .map_err(|_| StatusCode::INTERNAL_SERVER_ERROR)?;
        store.approve(device_id).map_err(|err| match err {
            IdentityError::UnknownDevice(_) => StatusCode::NOT_FOUND,
            IdentityError::Revoked(_) => StatusCode::FORBIDDEN,
            _ => StatusCode::INTERNAL_SERVER_ERROR,
        })?;
    }

    broadcast_roster(&state).await;
    Ok(StatusCode::OK)
}


async fn broadcast_roster(state: &AppState) {
    let devices = build_active_device_roster(state).await;
    let hub_name = state.network.read().await.name.clone();
    let trust_by_id: HashMap<DeviceId, airbridge_core::TrustState> =
        devices.iter().map(|d| (d.id, d.trust_state)).collect();

    let sessions = state.sessions.read().await;
    for (peer_id, tx) in sessions.iter() {
        let own_trust = trust_by_id
            .get(peer_id)
            .copied()
            .unwrap_or(airbridge_core::TrustState::Pending);

        let _ = send_envelope(
            tx,
            ControlMessage::Welcome {
                hub_name: hub_name.clone(),
                trust_state: own_trust,
                devices: devices.clone(),
            },
        )
        .await;
    }
}

async fn handle_ws_connection(socket: WebSocket, peer_addr: SocketAddr, state: Arc<AppState>) {
    let (mut ws_sender, mut ws_receiver) = socket.split();
    let (out_tx, mut out_rx) = mpsc::unbounded_channel::<String>();

    let writer_task = tokio::spawn(async move {
        while let Some(frame) = out_rx.recv().await {
            if ws_sender.send(Message::Text(frame.into())).await.is_err() {
                break;
            }
        }
    });

    // Step 1: Expect Hello within HANDSHAKE_TIMEOUT
    let Ok(Some(WireEnvelope {
        payload:
            ControlMessage::Hello {
                device_id,
                display_name,
                platform,
                public_key_hex,
            },
        ..
    })) = timeout(HANDSHAKE_TIMEOUT, recv_envelope(&mut ws_receiver)).await
    else {
        warn!(%peer_addr, "WebSocket closed or timed out before valid Hello");
        writer_task.abort();
        return;
    };

    // Step 2: Issue 32-byte random challenge bound to hub's Ed25519 public key
    let nonce = generate_nonce();
    if send_envelope(
        &out_tx,
        ControlMessage::AuthChallenge {
            nonce_hex: hex::encode(nonce),
            hub_public_key_hex: state.hub_keypair.public_key_hex(),
        },
    )
    .await
    .is_err()
    {
        writer_task.abort();
        return;
    }

    // Step 3: Receive signed AuthResponse within HANDSHAKE_TIMEOUT
    let Ok(Some(WireEnvelope {
        payload:
            ControlMessage::AuthResponse {
                signature_hex,
                invite_token,
            },
        ..
    })) = timeout(HANDSHAKE_TIMEOUT, recv_envelope(&mut ws_receiver)).await
    else {
        warn!(%peer_addr, ?device_id, "Timed out waiting for AuthResponse");
        writer_task.abort();
        return;
    };

    // Step 4: Verify signature and persist enrollment in SQLite
    let active_passcode = state.network.read().await.passcode.clone();
    let enrollment_result = {
        let Ok(mut store) = state.store.lock() else {
            writer_task.abort();
            return;
        };
        store.verify_and_enroll_with_passcode(
            device_id,
            &display_name,
            platform,
            &public_key_hex,
            &nonce,
            &state.hub_keypair.public_key_bytes(),
            &signature_hex,
            invite_token.as_deref(),
            active_passcode.as_deref(),
        )
    };

    let enrolled = match enrollment_result {
        Ok(record) => record,
        Err(IdentityError::Revoked(id)) => {
            warn!(%peer_addr, ?id, "Rejected revoked device");
            writer_task.abort();
            return;
        }
        Err(err) => {
            warn!(%peer_addr, ?device_id, error = %err, "Authentication failed");
            writer_task.abort();
            return;
        }
    };

    info!(
        %peer_addr,
        device_id = %enrolled.device_id.0,
        display_name = %enrolled.display_name,
        fingerprint = %enrolled.public_key_fingerprint,
        trust_state = ?enrolled.trust_state,
        "Authenticated peer session established"
    );

    // Register active session and broadcast updated roster to all connected peers
    state
        .sessions
        .write()
        .await
        .insert(device_id, out_tx.clone());
    broadcast_roster(&state).await;

    // Main authenticated message loop
    while let Some(envelope) = recv_envelope(&mut ws_receiver).await {
        match envelope.payload {
            ControlMessage::Ping => {
                if send_envelope(&out_tx, ControlMessage::Pong).await.is_err() {
                    break;
                }
            }
            ControlMessage::TransferOffer {
                transfer_id,
                sender_id,
                recipient_id,
                file_name,
                byte_size,
                sha256_hex,
            } => {
                // Enforce sender identity matches authenticated socket and size/digest are valid
                if sender_id != device_id
                    || sender_id == recipient_id
                    || !airbridge_transfer::is_valid_sha256_hex(&sha256_hex)
                    || airbridge_transfer::validate_transfer_size(
                        byte_size,
                        state.config.limits.max_transfer_bytes,
                    )
                    .is_err()
                {
                    continue;
                }

                // Verify both sender and recipient are Trusted in SQLite
                let both_trusted = state
                    .store
                    .lock()
                    .ok()
                    .and_then(|s| s.list().ok())
                    .is_some_and(|list| {
                        let sender_ok = list.iter().any(|d| {
                            d.device_id == sender_id
                                && d.trust_state == airbridge_core::TrustState::Trusted
                        });
                        let recip_ok = list.iter().any(|d| {
                            d.device_id == recipient_id
                                && d.trust_state == airbridge_core::TrustState::Trusted
                        });
                        sender_ok && recip_ok
                    });

                if !both_trusted {
                    continue;
                }

                let managed = state.transfers.write().await.register_offer(
                    transfer_id,
                    sender_id,
                    recipient_id,
                    &file_name,
                    byte_size,
                    sha256_hex.clone(),
                );

                if let Some(recip_tx) = state.sessions.read().await.get(&recipient_id) {
                    let _ = send_envelope(
                        recip_tx,
                        ControlMessage::TransferOffer {
                            transfer_id,
                            sender_id,
                            recipient_id,
                            file_name: managed.session.file_name,
                            byte_size,
                            sha256_hex,
                        },
                    )
                    .await;
                }
            }
            ControlMessage::TransferDecision {
                transfer_id,
                accepted,
                direct_endpoint,
            } => {
                let Some(updated) = state
                    .transfers
                    .write()
                    .await
                    .apply_decision(transfer_id, device_id, accepted)
                else {
                    continue;
                };

                let sessions = state.sessions.read().await;
                if let Some(sender_tx) = sessions.get(&updated.session.sender_id) {
                    let _ = send_envelope(
                        sender_tx,
                        ControlMessage::TransferDecision {
                            transfer_id,
                            accepted,
                            direct_endpoint,
                        },
                    )
                    .await;

                    if accepted && let Some(up_tok) = updated.upload_token {
                        let _ = send_envelope(
                            sender_tx,
                            ControlMessage::TransferReady {
                                transfer_id,
                                relay_path: format!("/transfers/{}/upload", transfer_id.0),
                                relay_token: up_tok,
                            },
                        )
                        .await;
                    }
                }
            }
            ControlMessage::TransferFallbackToRelay { transfer_id } => {
                let relay_info = {
                    let transfers = state.transfers.read().await;
                    transfers.get_pending_upload(transfer_id, device_id)
                };

                if let Some(up_tok) = relay_info {
                    let _ = send_envelope(
                        &out_tx,
                        ControlMessage::TransferReady {
                            transfer_id,
                            relay_path: format!("/transfers/{}/upload", transfer_id.0),
                            relay_token: up_tok,
                        },
                    )
                    .await;
                }
            }
            ControlMessage::ListDirRequest {
                request_id,
                requester_id,
                target_device_id,
                path,
            } => {
                if requester_id != device_id || !are_both_trusted(&state, requester_id, target_device_id) {
                    continue;
                }
                if let Some(target_tx) = state.sessions.read().await.get(&target_device_id) {
                    let _ = send_envelope(
                        target_tx,
                        ControlMessage::ListDirRequest {
                            request_id,
                            requester_id,
                            target_device_id,
                            path,
                        },
                    )
                    .await;
                }
            }
            ControlMessage::ListDirResponse {
                request_id,
                requester_id,
                target_device_id,
                path,
                entries,
                error,
            } => {
                if target_device_id != device_id || !are_both_trusted(&state, requester_id, target_device_id) {
                    continue;
                }
                if let Some(req_tx) = state.sessions.read().await.get(&requester_id) {
                    let _ = send_envelope(
                        req_tx,
                        ControlMessage::ListDirResponse {
                            request_id,
                            requester_id,
                            target_device_id,
                            path,
                            entries,
                            error,
                        },
                    )
                    .await;
                }
            }
            ControlMessage::PullFileRequest {
                requester_id,
                target_device_id,
                path,
            } => {
                if requester_id != device_id || !are_both_trusted(&state, requester_id, target_device_id) {
                    continue;
                }
                if let Some(target_tx) = state.sessions.read().await.get(&target_device_id) {
                    let _ = send_envelope(
                        target_tx,
                        ControlMessage::PullFileRequest {
                            requester_id,
                            target_device_id,
                            path,
                        },
                    )
                    .await;
                }
            }
            _ => {}
        }
    }

    state.sessions.write().await.remove(&device_id);
    broadcast_roster(&state).await;
    writer_task.abort();
    info!(device_id = %device_id.0, "Peer session disconnected");
}

#[tokio::main]
async fn main() {
    let config = load_config();

    let filter =
        EnvFilter::try_new(&config.logging.level).unwrap_or_else(|_| EnvFilter::new("info"));
    tracing_subscriber::fmt().with_env_filter(filter).init();

    let store = match SqliteIdentityStore::open(&config.storage.sqlite_path) {
        Ok(s) => s,
        Err(err) => {
            error!(error = %err, path = ?config.storage.sqlite_path, "Failed to open SQLite database");
            std::process::exit(1);
        }
    };

    let hub_keypair = match store.load_or_create_hub_keypair() {
        Ok(kp) => kp,
        Err(err) => {
            error!(error = %err, "Failed to initialize hub Ed25519 identity");
            std::process::exit(1);
        }
    };

    let bind_addr = SocketAddr::new(config.hub.bind_address, config.hub.http_port);
    let ws_path = config.hub.websocket_path.clone();

    info!(
        hub_name = %config.hub.name,
        hub_fingerprint = %hub_keypair.fingerprint(),
        %bind_addr,
        %ws_path,
        pairing_passcode = ?config.hub.pairing_passcode,
        sqlite_path = ?config.storage.sqlite_path,
        "Starting AirBridge control-plane hub"
    );

    let initial_network = match store.get_network_settings() {
        Ok(Some((name, passcode))) => NetworkSettings {
            name,
            passcode: Some(passcode),
            claimed: true,
        },
        _ => NetworkSettings {
            name: config.hub.name.clone(),
            passcode: config.hub.pairing_passcode.clone(),
            claimed: false,
        },
    };

    let state = Arc::new(AppState {
        config,
        hub_keypair,
        store: Mutex::new(store),
        sessions: RwLock::new(HashMap::new()),
        transfers: RwLock::new(TransferCoordinator::new()),
        network: RwLock::new(initial_network),
    });

    let app = Router::new()
        .route("/health", get(health_handler))
        .route("/network", get(network_status_handler))
        .route("/network/setup", post(network_setup_handler))
        .route("/invites", post(create_invite_handler))
        .route("/transfers/{id}/upload", post(upload_transfer_handler))
        .route("/transfers/{id}/download", get(download_transfer_handler))
        .route("/devices/{id}/approve", post(approve_device_handler))
        .route(&ws_path, get(ws_handler))
        .layer(tower_http::cors::CorsLayer::permissive())
        .with_state(Arc::clone(&state));

    let listener = match TcpListener::bind(bind_addr).await {
        Ok(l) => l,
        Err(err) => {
            error!(error = %err, %bind_addr, "Failed to bind TCP listener");
            std::process::exit(1);
        }
    };

    let advertiser = if state.config.discovery.enabled {
    let ad = airbridge_discovery::HubAdvertisement {
        instance_name: state.config.hub.name.clone(),
        port: state.config.hub.http_port,
        ws_path: state.config.hub.websocket_path.clone(),
        fingerprint: state.hub_keypair.fingerprint(),
        protocol_version: format!("{PROTOCOL_VERSION_MAJOR}.0"),
    };
    match airbridge_discovery::MdnsAdvertiser::start(&state.config.discovery.service_type, &ad) {
        Ok(adv) => {
            info!(
                service_type = %state.config.discovery.service_type,
                "Advertising AirBridge hub over mDNS/DNS-SD"
            );
            Some(adv)
        }
        Err(err) => {
            warn!(error = %err, "Failed to start mDNS advertiser; continuing with manual IP mode");
            None
        }
    }
    } else {
        None
    }; 

    if let Err(err) = axum::serve(
        listener,
        app.into_make_service_with_connect_info::<SocketAddr>(),
    )
    .with_graceful_shutdown(shutdown_signal())
    .await
    {
        error!(error = %err, "HTTP/WebSocket server terminated with error");
    }

    if let Some(adv) = advertiser {
        adv.shutdown();
    }
} 

async fn shutdown_signal() {
    let _ = tokio::signal::ctrl_c().await;
    info!("Shutdown signal received, stopping AirBridge hub");
}



fn extract_bearer_token(headers: &axum::http::HeaderMap) -> Option<&str> {
    headers
        .get(axum::http::header::AUTHORIZATION)?
        .to_str()
        .ok()?
        .strip_prefix("Bearer ")
}

async fn upload_transfer_handler(
    axum::extract::Path(id_str): axum::extract::Path<String>,
    headers: axum::http::HeaderMap,
    State(state): State<Arc<AppState>>,
    body: axum::body::Body,
) -> Result<StatusCode, StatusCode> {
    let uuid = uuid::Uuid::parse_str(&id_str).map_err(|_| StatusCode::BAD_REQUEST)?;
    let transfer_id = airbridge_core::TransferId(uuid);
    let token = extract_bearer_token(&headers).ok_or(StatusCode::UNAUTHORIZED)?;

    let managed = state
        .transfers
        .write()
        .await
        .authorize_upload(transfer_id, token)
        .ok_or(StatusCode::FORBIDDEN)?;

    tokio::fs::create_dir_all(&state.config.storage.transfer_dir)
        .await
        .map_err(|_| StatusCode::INTERNAL_SERVER_ERROR)?;

    let part_path = state
        .config
        .storage
        .transfer_dir
        .join(format!("{}.part", transfer_id.0));
    let final_path = state
        .config
        .storage
        .transfer_dir
        .join(format!("{}.staged", transfer_id.0));

    let mut file = tokio::fs::File::create(&part_path)
        .await
        .map_err(|_| StatusCode::INTERNAL_SERVER_ERROR)?;

    let mut stream = body.into_data_stream();
    let mut verifier = airbridge_transfer::StreamVerifier::new();

    use tokio::io::AsyncWriteExt;
    while let Some(chunk_res) = stream.next().await {
        let Ok(chunk) = chunk_res else {
            let _ = tokio::fs::remove_file(&part_path).await;
            state.transfers.write().await.mark_failed(transfer_id);
            return Err(StatusCode::BAD_REQUEST);
        };

        if verifier.update(&chunk, managed.session.byte_size).is_err()
            || file.write_all(&chunk).await.is_err()
        {
            let _ = tokio::fs::remove_file(&part_path).await;
            state.transfers.write().await.mark_failed(transfer_id);
            return Err(StatusCode::PAYLOAD_TOO_LARGE);
        }
    }

    if file.flush().await.is_err()
        || !verifier.finalize_and_verify(managed.session.byte_size, &managed.expected_sha256)
    {
        let _ = tokio::fs::remove_file(&part_path).await;
        state.transfers.write().await.mark_failed(transfer_id);
        return Err(StatusCode::UNPROCESSABLE_ENTITY);
    }

    drop(file);
    tokio::fs::rename(&part_path, &final_path)
        .await
        .map_err(|_| StatusCode::INTERNAL_SERVER_ERROR)?;

    if let Some(staged_entry) = state
    .transfers
    .write()
    .await
    .mark_staged(transfer_id, final_path)
    && let Some(dl_tok) = staged_entry.download_token
    && let Some(recip_tx) = state
        .sessions
        .read()
        .await
        .get(&staged_entry.session.recipient_id)
{
    let _ = send_envelope(
        recip_tx,
        ControlMessage::TransferReady {
            transfer_id,
            relay_path: format!("/transfers/{}/download", transfer_id.0),
            relay_token: dl_tok,
        },
    )
    .await;
}
        

    Ok(StatusCode::CREATED)
}

async fn download_transfer_handler(
    axum::extract::Path(id_str): axum::extract::Path<String>,
    headers: axum::http::HeaderMap,
    State(state): State<Arc<AppState>>,

) -> Result<impl IntoResponse, StatusCode> {
    let uuid = uuid::Uuid::parse_str(&id_str).map_err(|_| StatusCode::BAD_REQUEST)?;
    let transfer_id = airbridge_core::TransferId(uuid);
    let token = extract_bearer_token(&headers).ok_or(StatusCode::UNAUTHORIZED)?;

    let (staged_path, file_name) = state
        .transfers
        .write()
        .await
        .authorize_download(transfer_id, token)
        .ok_or(StatusCode::FORBIDDEN)?;

    let file = tokio::fs::File::open(&staged_path)
        .await
        .map_err(|_| StatusCode::NOT_FOUND)?;

    // Delete staged file on disk immediately after opening file descriptor (Unix/Windows safe cleanup)
    let _ = tokio::fs::remove_file(&staged_path).await;

    let reader_stream = tokio_util::io::ReaderStream::new(file);
    let body = axum::body::Body::from_stream(reader_stream);

    let mut resp_headers = axum::http::HeaderMap::new();
    resp_headers.insert(
        axum::http::header::CONTENT_TYPE,
        axum::http::HeaderValue::from_static("application/octet-stream"),
    );
    if let Ok(disposition) =
        axum::http::HeaderValue::from_str(&format!("attachment; filename=\"{file_name}\""))
    {
        resp_headers.insert(axum::http::header::CONTENT_DISPOSITION, disposition);
    }

    Ok((resp_headers, body))
}


fn are_both_trusted(state: &AppState, a: DeviceId, b: DeviceId) -> bool {
    a != b
        && state
            .store
            .lock()
            .ok()
            .and_then(|s| s.list().ok())
            .is_some_and(|list| {
                let a_ok = list.iter().any(|d| {
                    d.device_id == a && d.trust_state == airbridge_core::TrustState::Trusted
                });
                let b_ok = list.iter().any(|d| {
                    d.device_id == b && d.trust_state == airbridge_core::TrustState::Trusted
                });
                a_ok && b_ok
            })
}
