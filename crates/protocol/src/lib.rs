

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


#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DirEntry {
    
    pub name: String,
    pub is_dir: bool,
    pub byte_size: u64,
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
    
    ListDirRequest {
        request_id: String,
        requester_id: DeviceId,
        target_device_id: DeviceId,
        path: String,
    },
    ListDirResponse {
        request_id: String,
        requester_id: DeviceId,
        target_device_id: DeviceId,
        path: String,
        entries: Vec<DirEntry>,
        #[serde(default)]
        error: Option<String>,
    },

    PullFileRequest {
        requester_id: DeviceId,
        target_device_id: DeviceId,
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