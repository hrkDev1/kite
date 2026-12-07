//! Transfer session state machine, routing mode definitions, and integrity metadata.

pub mod direct;

use std::collections::HashMap;
use std::path::{Path, PathBuf};

use airbridge_core::{DeviceId, TransferId};
use rand::Rng;
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use thiserror::Error;

/// Transport route used for a transfer session.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum TransferRoute {
    /// Relayed through the AirBridge hub over HTTP.
    HubRelay,
}

/// Lifecycle status of a transfer session.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum TransferStatus {
    /// Offer sent by sender, awaiting recipient decision.
    Offered,
    /// Accepted by recipient, ready for upload.
    Accepted,
    /// Payload upload/streaming in progress.
    InProgress,
    /// Transfer completed and downloaded.
    Completed,
    /// Rejected or cancelled before completion.
    Cancelled,
    /// Failed due to verification or I/O error.
    Failed,
}

/// Core metadata describing a file transfer session.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct TransferSession {
    /// Unique transfer identifier.
    pub id: TransferId,
    /// Sender device identifier.
    pub sender_id: DeviceId,
    /// Recipient device identifier.
    pub recipient_id: DeviceId,
    /// Sanitized base filename.
    pub file_name: String,
    /// Total byte length of the payload.
    pub byte_size: u64,
    /// Transport route selected for this session.
    pub route: TransferRoute,
    /// Current lifecycle status.
    pub status: TransferStatus,
}

/// Errors produced by transfer validation and streaming checks.
#[derive(Debug, Error, PartialEq, Eq)]
pub enum TransferError {
    /// Declared or streamed payload exceeds the configured maximum size.
    #[error("payload size {requested} exceeds maximum allowed {max_allowed} bytes")]
    PayloadTooLarge {
        /// Requested or observed byte count.
        requested: u64,
        /// Configured ceiling in bytes.
        max_allowed: u64,
    },
    /// Requested feature or direct transfer path is unavailable.
    #[error("direct transfer unavailable or failed")]
    NotImplemented,
}

/// Validates that a declared transfer size does not exceed `max_allowed`.
///
/// # Errors
/// Returns [`TransferError::PayloadTooLarge`] if `byte_size > max_allowed`.
pub const fn validate_transfer_size(byte_size: u64, max_allowed: u64) -> Result<(), TransferError> {
    if byte_size > max_allowed {
        return Err(TransferError::PayloadTooLarge {
            requested: byte_size,
            max_allowed,
        });
    }
    Ok(())
}

/// Strips directory separators, drive prefixes, and relative traversal segments.
#[must_use]
pub fn sanitize_file_name(raw: &str) -> String {
    let base = Path::new(raw)
        .file_name()
        .and_then(|s| s.to_str())
        .unwrap_or("unnamed_transfer.bin");

    let cleaned: String = base
        .chars()
        .filter(|&c| !c.is_control() && c != '/' && c != '\\' && c != ':')
        .collect();

    if cleaned.is_empty() || cleaned == "." || cleaned == ".." {
        String::from("unnamed_transfer.bin")
    } else {
        cleaned
    }
}

/// Validates that a declared SHA-256 string is 64 valid hex characters.
#[must_use]
pub fn is_valid_sha256_hex(digest: &str) -> bool {
    digest.len() == 64 && digest.bytes().all(|b| b.is_ascii_hexdigit())
}

/// Generates a 128-bit single-use hex capability token for HTTP relay upload/download.
#[must_use]
pub fn generate_relay_token() -> String {
    let mut raw = [0u8; 16];
    rand::rng().fill_bytes(&mut raw);
    hex::encode(raw)
}

/// Extended transfer record managed by the hub coordinator.
#[derive(Debug, Clone)]
pub struct ManagedTransfer {
    /// Core session metadata.
    pub session: TransferSession,
    /// Expected lowercase SHA-256 digest declared by sender.
    pub expected_sha256: String,
    /// Single-use token authorizing sender HTTP upload.
    pub upload_token: Option<String>,
    /// Single-use token authorizing recipient HTTP download.
    pub download_token: Option<String>,
    /// Path to verified staged payload on hub disk.
    pub staged_path: Option<PathBuf>,
}

/// In-memory coordinator enforcing transfer state machine invariants.
#[derive(Debug, Default)]
pub struct TransferCoordinator {
    transfers: HashMap<TransferId, ManagedTransfer>,
}

impl TransferCoordinator {
    /// Creates an empty [`TransferCoordinator`].
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    /// Registers a validated transfer offer in [`TransferStatus::Offered`] state.
    pub fn register_offer(
        &mut self,
        id: TransferId,
        sender_id: DeviceId,
        recipient_id: DeviceId,
        raw_file_name: &str,
        byte_size: u64,
        sha256_hex: String,
    ) -> ManagedTransfer {
        let managed = ManagedTransfer {
            session: TransferSession {
                id,
                sender_id,
                recipient_id,
                file_name: sanitize_file_name(raw_file_name),
                byte_size,
                route: TransferRoute::HubRelay,
                status: TransferStatus::Offered,
            },
            expected_sha256: sha256_hex.to_ascii_lowercase(),
            upload_token: None,
            download_token: None,
            staged_path: None,
        };
        self.transfers.insert(id, managed.clone());
        managed
    }

    /// Applies recipient acceptance/rejection; issues single-use relay tokens on accept.
    pub fn apply_decision(
        &mut self,
        id: TransferId,
        acting_device: DeviceId,
        accepted: bool,
    ) -> Option<ManagedTransfer> {
        let entry = self.transfers.get_mut(&id)?;
        if entry.session.recipient_id != acting_device
            || entry.session.status != TransferStatus::Offered
        {
            return None;
        }

        if accepted {
            entry.session.status = TransferStatus::Accepted;
            entry.upload_token = Some(generate_relay_token());
            entry.download_token = Some(generate_relay_token());
        } else {
            entry.session.status = TransferStatus::Cancelled;
        }
        Some(entry.clone())
    }

    /// Returns the pending upload token if `sender_id` owns the transfer and it is [`TransferStatus::Accepted`].
    #[must_use]
    pub fn get_pending_upload(&self, id: TransferId, sender_id: DeviceId) -> Option<String> {
        let entry = self.transfers.get(&id)?;
        if entry.session.sender_id == sender_id && entry.session.status == TransferStatus::Accepted {
            entry.upload_token.clone()
        } else {
            None
        }
    }

    /// Consumes the upload token and transitions the transfer to [`TransferStatus::InProgress`].
    pub fn authorize_upload(&mut self, id: TransferId, token: &str) -> Option<ManagedTransfer> {
        let entry = self.transfers.get_mut(&id)?;
        if entry.session.status != TransferStatus::Accepted {
            return None;
        }
        if entry.upload_token.as_deref() != Some(token) {
            return None;
        }
        // Single-use: burn upload token immediately
        entry.upload_token = None;
        entry.session.status = TransferStatus::InProgress;
        Some(entry.clone())
    }

    /// Marks staging complete after SHA-256 verification succeeds.
    pub fn mark_staged(&mut self, id: TransferId, path: PathBuf) -> Option<ManagedTransfer> {
        let entry = self.transfers.get_mut(&id)?;
        entry.staged_path = Some(path);
        Some(entry.clone())
    }

    /// Consumes the download token and returns the staged file path + sanitized filename.
    pub fn authorize_download(&mut self, id: TransferId, token: &str) -> Option<(PathBuf, String)> {
        let entry = self.transfers.get_mut(&id)?;
        if entry.download_token.as_deref() != Some(token) {
            return None;
        }
        let path = entry.staged_path.clone()?;
        entry.download_token = None;
        entry.session.status = TransferStatus::Completed;
        Some((path, entry.session.file_name.clone()))
    }

    /// Marks a transfer as [`TransferStatus::Failed`].
    pub fn mark_failed(&mut self, id: TransferId) {
        if let Some(entry) = self.transfers.get_mut(&id) {
            entry.session.status = TransferStatus::Failed;
            entry.upload_token = None;
            entry.download_token = None;
        }
    }
}

/// Incrementally hashes streamed chunks and checks against the expected digest.
#[derive(Default)]
pub struct StreamVerifier {
    hasher: Sha256,
    bytes_written: u64,
}

impl StreamVerifier {
    /// Creates a new [`StreamVerifier`].
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    /// Feeds a chunk into the SHA-256 state and enforces the byte ceiling.
    ///
    /// # Errors
    /// Returns [`TransferError::PayloadTooLarge`] if cumulative bytes exceed `expected_size`.
    pub fn update(&mut self, chunk: &[u8], expected_size: u64) -> Result<(), TransferError> {
        self.bytes_written = self.bytes_written.checked_add(chunk.len() as u64).ok_or(
            TransferError::PayloadTooLarge {
                requested: u64::MAX,
                max_allowed: expected_size,
            },
        )?;

        if self.bytes_written > expected_size {
            return Err(TransferError::PayloadTooLarge {
                requested: self.bytes_written,
                max_allowed: expected_size,
            });
        }
        self.hasher.update(chunk);
        Ok(())
    }

    /// Finalizes the stream and verifies exact byte length and SHA-256 match.
    #[must_use]
    pub fn finalize_and_verify(self, expected_size: u64, expected_sha256_hex: &str) -> bool {
        if self.bytes_written != expected_size {
            return false;
        }
        let actual_hex = hex::encode(self.hasher.finalize());
        actual_hex.eq_ignore_ascii_case(expected_sha256_hex)
    }
}
