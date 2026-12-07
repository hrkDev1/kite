//! Ephemeral peer-to-peer HTTP receiver and direct-with-fallback sender for `TransferRoute::DirectLan`.

use std::net::{IpAddr, Ipv4Addr, SocketAddr, UdpSocket};
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::time::Duration;

use airbridge_core::TransferId;
use axum::body::Body;
use axum::extract::{Path as AxumPath, State};
use axum::http::{HeaderMap, StatusCode, header};
use axum::routing::put;
use axum::Router;
use futures_util::StreamExt;
use tokio::io::AsyncWriteExt;
use tokio::net::TcpListener;
use tokio::sync::{Mutex, oneshot};
use tokio::time::timeout;

use crate::{StreamVerifier, TransferError, generate_relay_token, sanitize_file_name};

/// Maximum time the ephemeral direct listener waits for the sender to connect.
const DIRECT_ACCEPT_TIMEOUT: Duration = Duration::from_secs(15);

/// Result returned when an ephemeral direct LAN receiver finishes or aborts.
#[derive(Debug)]
pub struct DirectReceiveOutcome {
    /// Final verified destination file path on disk.
    pub saved_path: PathBuf,
}

/// Handle returned by [`spawn_direct_receiver`] for local/loopback direct transfers.
pub struct DirectReceiverTicket {
    /// Ephemeral TCP port the receiver is listening on.
    pub port: u16,
    /// Single-use bearer token required for `PUT /direct/{transfer_id}`.
    pub token: String,
    /// Resolves with the verified destination path once the upload completes.
    pub completion: oneshot::Receiver<Result<PathBuf, TransferError>>,
}

/// Starts a single-use, ephemeral HTTP `PUT /direct/{transfer_id}` listener on `0.0.0.0:0`.
///
/// # Errors
/// Returns [`TransferError`] if binding the listener or creating `download_dir` fails.
pub async fn spawn_direct_receiver(
    transfer_id: TransferId,
    raw_file_name: &str,
    expected_size: u64,
    expected_sha256: String,
    download_dir: &Path,
) -> Result<DirectReceiverTicket, TransferError> {
    let listener = TcpListener::bind(SocketAddr::new(IpAddr::V4(Ipv4Addr::UNSPECIFIED), 0))
        .await
        .map_err(|_| TransferError::NotImplemented)?;

    let port = listener
        .local_addr()
        .map_err(|_| TransferError::NotImplemented)?
        .port();

    tokio::fs::create_dir_all(download_dir)
        .await
        .map_err(|_| TransferError::NotImplemented)?;

    let safe_name = sanitize_file_name(raw_file_name);
    let part_path = download_dir.join(format!(".{}.part", transfer_id.0));
    let final_path = download_dir.join(&safe_name);
    let token = generate_relay_token();

    let (inner_tx, inner_rx) = oneshot::channel();
    let (completion_tx, completion_rx) = oneshot::channel();

    let state = Arc::new(DirectServerState {
        expected_transfer_id: transfer_id,
        expected_token: token.clone(),
        expected_size,
        expected_sha256,
        part_path,
        final_path,
        completion_tx: Mutex::new(Some(inner_tx)),
    });

    let app = Router::new()
        .route("/direct/{id}", put(handle_direct_put))
        .with_state(state);

    let (shutdown_tx, shutdown_rx) = oneshot::channel::<()>();
    let server_task = tokio::spawn(async move {
        let _ = axum::serve(listener, app)
            .with_graceful_shutdown(async move {
                let _ = shutdown_rx.await;
            })
            .await;
    });

    tokio::spawn(async move {
        let outcome = match timeout(DIRECT_ACCEPT_TIMEOUT, inner_rx).await {
            Ok(Ok(res)) => res,
            _ => Err(TransferError::NotImplemented),
        };
        let _ = shutdown_tx.send(());
        let _ = server_task.await;
        let _ = completion_tx.send(outcome);
    });

    Ok(DirectReceiverTicket {
        port,
        token,
        completion: completion_rx,
    })
}

struct DirectServerState {
    expected_transfer_id: TransferId,
    expected_token: String,
    expected_size: u64,
    expected_sha256: String,
    part_path: PathBuf,
    final_path: PathBuf,
    /// Single-use completion signal; `None` once an upload attempt has claimed the slot.
    completion_tx: Mutex<Option<oneshot::Sender<Result<PathBuf, TransferError>>>>,
}

/// Detects the primary outbound local LAN IPv4 address without sending network packets.
#[must_use]
pub fn detect_primary_lan_ip() -> Option<IpAddr> {
    let socket = UdpSocket::bind((Ipv4Addr::UNSPECIFIED, 0)).ok()?;
    // UDP connect() on a non-routed address only queries the OS routing table
    socket.connect("192.0.2.1:80").ok()?;
    let ip = socket.local_addr().ok()?.ip();
    if ip.is_loopback() || ip.is_unspecified() {
        None
    } else {
        Some(ip)
    }
}

/// Starts a single-use, ephemeral HTTP `PUT /direct/{transfer_id}` listener on `0.0.0.0:0`.
///
/// Returns `(advertised_candidates, single_use_token, join_handle)` immediately so the
/// recipient can send `TransferDecision` with `DirectEndpoint` over the hub WebSocket.
///
/// # Errors
/// Returns [`TransferError`] if no LAN interface is found or the ephemeral TCP port fails to bind.
pub async fn spawn_ephemeral_direct_receiver(
    transfer_id: TransferId,
    raw_file_name: &str,
    expected_size: u64,
    expected_sha256: String,
    download_dir: &Path,
) -> Result<
    (
        Vec<SocketAddr>,
        String,
        tokio::task::JoinHandle<Result<DirectReceiveOutcome, TransferError>>,
    ),
    TransferError,
> {
    let lan_ip = detect_primary_lan_ip().ok_or(TransferError::NotImplemented)?;
    let listener = TcpListener::bind(SocketAddr::new(IpAddr::V4(Ipv4Addr::UNSPECIFIED), 0))
        .await
        .map_err(|_| TransferError::NotImplemented)?;

    let local_port = listener
        .local_addr()
        .map_err(|_| TransferError::NotImplemented)?
        .port();

    tokio::fs::create_dir_all(download_dir)
        .await
        .map_err(|_| TransferError::NotImplemented)?;

    let safe_name = sanitize_file_name(raw_file_name);
    let part_path = download_dir.join(format!(".{}.part", transfer_id.0));
    let final_path = download_dir.join(&safe_name);
    let token = generate_relay_token();

    let (tx, rx) = oneshot::channel();
    let state = Arc::new(DirectServerState {
        expected_transfer_id: transfer_id,
        expected_token: token.clone(),
        expected_size,
        expected_sha256,
        part_path,
        final_path,
        completion_tx: Mutex::new(Some(tx)),
    });

    let app = Router::new()
        .route("/direct/{id}", put(handle_direct_put))
        .with_state(state);

    let (shutdown_tx, shutdown_rx) = oneshot::channel::<()>();
    let server_task = tokio::spawn(async move {
        let _ = axum::serve(listener, app)
            .with_graceful_shutdown(async move {
                let _ = shutdown_rx.await;
            })
            .await;
    });

    let handle = tokio::spawn(async move {
        let outcome = match timeout(DIRECT_ACCEPT_TIMEOUT, rx).await {
            Ok(Ok(Ok(saved_path))) => Ok(DirectReceiveOutcome { saved_path }),
            Ok(Ok(Err(err))) => Err(err),
            _ => Err(TransferError::NotImplemented),
        };
        let _ = shutdown_tx.send(());
        let _ = server_task.await;
        outcome
    });

    let candidates = vec![SocketAddr::new(lan_ip, local_port)];
    Ok((candidates, token, handle))
}

async fn handle_direct_put(
    AxumPath(id_str): AxumPath<String>,
    headers: HeaderMap,
    State(state): State<Arc<DirectServerState>>,
    body: Body,
) -> StatusCode {
    let Ok(parsed_id) = uuid::Uuid::parse_str(&id_str) else {
        return StatusCode::BAD_REQUEST;
    };
    if TransferId(parsed_id) != state.expected_transfer_id {
        return StatusCode::NOT_FOUND;
    }

    let provided_token = headers
        .get(header::AUTHORIZATION)
        .and_then(|v| v.to_str().ok())
        .and_then(|s| s.strip_prefix("Bearer "));

    if provided_token != Some(state.expected_token.as_str()) {
        return StatusCode::UNAUTHORIZED;
    }

    // Claim single-use slot atomically; reject concurrent/duplicate uploads
    let Some(done_tx) = state.completion_tx.lock().await.take() else {
        return StatusCode::CONFLICT;
    };

    let result = stream_and_verify_to_disk(&state, body).await;
    let status = match &result {
        Ok(_) => StatusCode::CREATED,
        Err(TransferError::PayloadTooLarge { .. }) => StatusCode::PAYLOAD_TOO_LARGE,
        Err(_) => StatusCode::UNPROCESSABLE_ENTITY,
    };

    let _ = done_tx.send(result);
    status
}

async fn stream_and_verify_to_disk(
    state: &DirectServerState,
    body: Body,
) -> Result<PathBuf, TransferError> {
    let mut file = tokio::fs::File::create(&state.part_path)
        .await
        .map_err(|_| TransferError::NotImplemented)?;

    let mut stream = body.into_data_stream();
    let mut verifier = StreamVerifier::new();

    while let Some(chunk_res) = stream.next().await {
        let Ok(chunk) = chunk_res else {
            let _ = tokio::fs::remove_file(&state.part_path).await;
            return Err(TransferError::NotImplemented);
        };

        if let Err(err) = verifier.update(&chunk, state.expected_size) {
            let _ = tokio::fs::remove_file(&state.part_path).await;
            return Err(err);
        }

        if file.write_all(&chunk).await.is_err() {
            let _ = tokio::fs::remove_file(&state.part_path).await;
            return Err(TransferError::NotImplemented);
        }
    }

    if file.flush().await.is_err()
        || !verifier.finalize_and_verify(state.expected_size, &state.expected_sha256)
    {
        let _ = tokio::fs::remove_file(&state.part_path).await;
        return Err(TransferError::NotImplemented);
    }

    drop(file);
    tokio::fs::rename(&state.part_path, &state.final_path)
        .await
        .map_err(|_| TransferError::NotImplemented)?;

    Ok(state.final_path.clone())
}
/// Attempts direct LAN upload across candidate addresses with a 1.5s connect timeout.
///
/// Returns `Ok(())` if the file was streamed directly to the recipient, or `Err` if
/// AP isolation / firewall blocked direct reachability (signaling caller to use `HubRelay`).
///
/// # Errors
/// Returns [`TransferError::NotImplemented`] if no candidate address accepts the upload.
pub async fn try_direct_lan_upload(
    transfer_id: TransferId,
    candidates: &[SocketAddr],
    direct_token: &str,
    source_path: &Path,
    byte_size: u64,
) -> Result<(), TransferError> {
    let client = reqwest::Client::builder()
        .connect_timeout(Duration::from_millis(1500))
        .build()
        .map_err(|_| TransferError::NotImplemented)?;

    for addr in candidates {
        let Ok(file) = tokio::fs::File::open(source_path).await else {
            return Err(TransferError::NotImplemented);
        };

        let url = format!("http://{addr}/direct/{}", transfer_id.0);
        let stream = tokio_util::io::ReaderStream::new(file);
        let body = reqwest::Body::wrap_stream(stream);

        let resp = client
            .put(&url)
            .bearer_auth(direct_token)
            .header(reqwest::header::CONTENT_LENGTH, byte_size)
            .body(body)
            .send()
            .await;

        if let Ok(r) = resp
            && r.status().is_success()
        {
            return Ok(());
        }
    }

    Err(TransferError::NotImplemented)
}