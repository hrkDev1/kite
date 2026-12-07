

use airbridge_core::{DeviceId, DevicePlatform, DeviceSummary, TransferId, TrustState};
use serde::{Deserialize, Serialize};

pub const PROTOCOL_VERSION_MAJOR: u16 = 1;
pub const PROTOCOL_VERSION_MINOR: u16 = 0;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub struct ProtocolVersion {
    pub major: u16,
    pub minor: u16,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DirectEndpoint {
    pub candidates: Vec<std::net::SocketAddr>,
    pub direct_token: String,
}


/// Metadata for a single directory entry returned during remote file browsing.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DirEntry {
    /// Entry base name.
    pub name: String,
    /// Whether this entry is a directory.
    pub is_dir: bool,
    /// File size in bytes (0 for directories).
    pub byte_size: u64,
    /// Last modification timestamp in Unix seconds.
    pub modified_unix: i64,
}

impl Default for ProtocolVersion {
    fn default() -> Self {
        Self {
            major: PROTOCOL_VERSION_MAJOR,
            minor: PROTOCOL_VERSION_MINOR,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct WireEnvelope {
    pub version: ProtocolVersion,
    pub payload: ControlMessage,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "type", content = "data", rename_all = "snake_case")]
pub enum ControlMessage {
    Hello {
        device_id: DeviceId,
        display_name: String,
        platform: DevicePlatform,
        public_key_hex: String,
    },
    AuthChallenge {
        nonce_hex: String,
        hub_public_key_hex: String,
    },
    AuthResponse {
        signature_hex: String,
        invite_token: Option<String>,
    },
    Welcome {
        hub_name: String,
        trust_state: TrustState,
        devices: Vec<DeviceSummary>,
    },
    TransferOffer {
        transfer_id: TransferId,
        sender_id: DeviceId,
        recipient_id: DeviceId,

        file_name: String,
        byte_size: u64,
        sha256_hex: String,
    },
    TransferDecision {
        transfer_id: TransferId,
        accepted: bool,
        direct_endpoint: Option<DirectEndpoint>,
    },

    TransferReady {
        
        transfer_id: TransferId,
        
        relay_path: String,
        relay_token: String,
    },
    TransferFallbackToRelay {
        transfer_id: TransferId,
    },
    Ping,
    Pong,
    /// Request to list a directory on a remote trusted peer.
    ListDirRequest {
        /// Correlation identifier for the response.
        request_id: String,
        /// Requesting device identifier.
        requester_id: DeviceId,
        /// Target peer device identifier.
        target_device_id: DeviceId,
        /// Relative path under the target's shared root.
        path: String,
    },
    /// Directory listing response from a remote peer.
    ListDirResponse {
        /// Correlation identifier matching [`ControlMessage::ListDirRequest`].
        request_id: String,
        /// Requesting device identifier.
        requester_id: DeviceId,
        /// Responding peer device identifier.
        target_device_id: DeviceId,
        /// Normalized relative path that was listed.
        path: String,
        /// Directory entries at `path`.
        entries: Vec<DirEntry>,
        /// Optional error message if listing failed.
        #[serde(default)]
        error: Option<String>,
    },
    /// Request a remote trusted peer to push a file back via transfer offer.
    PullFileRequest {
        /// Requesting device identifier.
        requester_id: DeviceId,
        /// Target peer device identifier holding the file.
        target_device_id: DeviceId,
        /// Relative path under the target's shared root.
        path: String,
    },
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn roundtrip_wire_envelope() {
        let env = WireEnvelope {
            version: ProtocolVersion::default(),
            payload: ControlMessage::Ping,
        };
        let json = serde_json::to_string(&env).expect("serialize");
        let decoded: WireEnvelope = serde_json::from_str(&json).expect("deserialize");
        assert_eq!(env, decoded);
    }
}