//! Core domain types, runtime configuration models, and error definitions
//! shared across all `AirBridge` components.

use std::net::IpAddr;
use std::path::{Path, PathBuf};

use serde::{Deserialize, Serialize};
use thiserror::Error;
use uuid::Uuid;

/// Unique identifier assigned to a registered `AirBridge` device.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub struct DeviceId(pub Uuid);

impl DeviceId {
    /// Generates a new random device identifier.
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
    /// Generates a new random transfer identifier.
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

/// Supported device form factors on the local network.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum DevicePlatform {
    /// Desktop workstation or laptop.
    Desktop,
    /// Android mobile device.
    Android,
    /// `AirBridge` central coordination hub.
    Hub,
    /// Unclassified client platform.
    Unknown,
}

/// Trust lifecycle state of a peer device.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum TrustState {
    /// Discovered or registered, awaiting explicit operator approval.
    Pending,
    /// Paired and authorized to initiate or receive transfers.
    Trusted,
    /// Explicitly revoked; all control and data operations denied.
    Revoked,
}

/// Metadata representing a device in the `AirBridge` ecosystem.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DeviceSummary {
    /// Stable device identifier.
    pub id: DeviceId,
    /// Human-readable device label.
    pub display_name: String,
    /// Operating system / client category.
    pub platform: DevicePlatform,
    /// Current trust state relative to the hub.
    pub trust_state: TrustState,
}

/// Top-level hub configuration loaded from TOML.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct HubConfig {
    /// Network and service identity settings.
    pub hub: HubSection,
    /// Local mDNS/DNS-SD discovery settings.
    pub discovery: DiscoverySection,
    /// Persistence and temporary transfer staging paths.
    pub storage: StorageSection,
    /// Transfer guardrails and resource caps.
    pub limits: LimitsSection,
    /// Observability settings.
    pub logging: LoggingSection,
}

/// Core HTTP/WebSocket listener settings.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct HubSection {
    /// Friendly name advertised to local peers.
    pub name: String,
    /// IP address to bind the HTTP/WS server on.
    pub bind_address: IpAddr,
    /// TCP port for control-plane HTTP and WebSocket endpoints.
    pub http_port: u16,
    /// Relative path for the WebSocket control channel.
    pub websocket_path: String,
    /// Optional reusable pairing passcode allowing multiple devices to enroll as Trusted.
    #[serde(default)]
    pub pairing_passcode: Option<String>,
}

/// mDNS/DNS-SD advertisement and browsing configuration.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DiscoverySection {
    /// Whether mDNS announcement and browsing are active.
    pub enabled: bool,
    /// DNS-SD service type (e.g., `_airbridge._tcp.local.`).
    pub service_type: String,
}

/// Local filesystem storage paths.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct StorageSection {
    /// Path to the SQLite metadata database file.
    pub sqlite_path: PathBuf,
    /// Directory where relayed payloads are staged or written.
    pub transfer_dir: PathBuf,
}

/// Safety limits enforced by the hub.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct LimitsSection {
    /// Maximum allowed payload size in bytes for a single transfer.
    pub max_transfer_bytes: u64,
}

/// Logging configuration.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct LoggingSection {
    /// Tracing filter directive (e.g., `info`, `debug`).
    pub level: String,
}

/// Domain-level error variants for `AirBridge`.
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
    /// Loads and parses a [`HubConfig`] from a TOML file on disk.
    ///
    /// # Errors
    /// Returns [`CoreError::ConfigIo`] if the file cannot be read, or
    /// [`CoreError::ConfigParse`] if the TOML structure is invalid.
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

