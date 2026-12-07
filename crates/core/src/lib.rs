
use std::net::IpAddr;
use std::path::{Path, PathBuf};

use serde::{Deserialize, Serialize};
use thiserror::Error;
use uuid::Uuid;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub struct DeviceId(pub Uuid);

impl DeviceId {
    #[must_use]
    pub fn new() -> Self {
        Self(Uuid::new_v4())
    }
}

impl Default for DeviceId {
    fn default() -> Self {
        Self::new()
    }
}

/// Unique identifier for a file transfer session.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub struct TransferId(pub Uuid);

impl TransferId {
    #[must_use]
    pub fn new() -> Self {
        Self(Uuid::new_v4())
    }
}

impl Default for TransferId {
    fn default() -> Self {
        Self::new()
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum DevicePlatform {
    Desktop,
    Android,
    Hub,
    Unknown,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum TrustState {
    Pending,
    Trusted,
    Revoked,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DeviceSummary {
    pub id: DeviceId,
    pub display_name: String,
    pub platform: DevicePlatform,
    pub trust_state: TrustState,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct HubConfig {
    pub hub: HubSection,
    pub discovery: DiscoverySection,
    pub storage: StorageSection,
    pub limits: LimitsSection,
    pub logging: LoggingSection,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct HubSection {
    pub name: String,
    pub bind_address: IpAddr,
    pub http_port: u16,
    pub websocket_path: String,
    #[serde(default)]
    pub pairing_passcode: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DiscoverySection {
    pub enabled: bool,
    pub service_type: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct StorageSection {
    pub sqlite_path: PathBuf,
    pub transfer_dir: PathBuf,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct LimitsSection {
    pub max_transfer_bytes: u64,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct LoggingSection {
    pub level: String,
}

#[derive(Debug, Error)]
pub enum CoreError {
    #[error("failed to read configuration file: {0}")]
    ConfigIo(#[from] std::io::Error),
    #[error("failed to parse configuration TOML: {0}")]
    ConfigParse(#[from] toml::de::Error),
    #[error("entity not found: {0}")]
    NotFound(String),
    #[error("operation forbidden: {0}")]
    Forbidden(String),
}

impl HubConfig {
    pub fn from_file(path: impl AsRef<Path>) -> Result<Self, CoreError> {
        let raw = std::fs::read_to_string(path)?;
        let config = toml::from_str(&raw)?;
        Ok(config)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_example_config() {
        let sample = r#"
[hub]
name = "AirBridge Hub"
bind_address = "0.0.0.0"
http_port = 7443
websocket_path = "/ws"

[discovery]
enabled = true
service_type = "_airbridge._tcp.local."

[storage]
sqlite_path = "./airbridge.db"
transfer_dir = "./transfers"

[limits]
max_transfer_bytes = 4294967296

[logging]
level = "info"
"#;
        let cfg: HubConfig = toml::from_str(sample).expect("example config should parse");
        assert_eq!(cfg.hub.http_port, 7443);
        assert!(cfg.discovery.enabled);
    }
}

