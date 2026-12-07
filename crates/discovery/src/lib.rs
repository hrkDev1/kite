use std::collections::HashMap;
use std::net::SocketAddr;
use std::time::Duration;

use mdns_sd::{ServiceDaemon, ServiceEvent, ServiceInfo};
use serde::{Deserialize, Serialize};
use thiserror::Error;

/// Default DNS-SD service type used by `AirBridge` nodes on the LAN.
pub const DEFAULT_SERVICE_TYPE: &str = "_airbridge._tcp.local.";

/// Metadata published in mDNS TXT records so clients can verify identity before connecting.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct HubAdvertisement {
    /// Human-readable hub instance name (e.g., `"AirBridge Home Hub"`).
    pub instance_name: String,
    /// TCP port where HTTP/WebSocket endpoints are listening.
    pub port: u16,
    /// WebSocket endpoint path (e.g., `"/ws"`).
    pub ws_path: String,
    /// Hub's SHA-256 Ed25519 public-key fingerprint for pre-connection pinning.
    pub fingerprint: String,
    /// Wire protocol version string (e.g., `"1.0"`).
    pub protocol_version: String,
}

/// Resolved hub or peer endpoint discovered via local multicast DNS.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DiscoveredHub {
    /// Full DNS-SD service instance name.
    pub fullname: String,
    /// Friendly hub name.
    pub instance_name: String,
    /// Resolved non-loopback LAN socket addresses.
    pub addresses: Vec<SocketAddr>,
    /// WebSocket path extracted from TXT record (defaults to `"/ws"`).
    pub ws_path: String,
    /// Advertised Ed25519 public-key fingerprint, if present.
    pub fingerprint: Option<String>,
    /// Advertised protocol version, if present.
    pub protocol_version: Option<String>,
}

/// Errors emitted by the mDNS/DNS-SD discovery subsystem.
#[derive(Debug, Error)]
pub enum DiscoveryError {
    /// Failed to initialize or communicate with the `mdns-sd` daemon.
    #[error("mDNS daemon error: {0}")]
    Mdns(#[from] mdns_sd::Error),
    /// Configured service type or hostname did not conform to `.local.` DNS-SD rules.
    #[error("invalid DNS-SD service parameters: {0}")]
    InvalidService(String),
}

/// Active mDNS responder handle; unregisters the service cleanly when shut down.
pub struct MdnsAdvertiser {
    daemon: ServiceDaemon,
    fullname: String,
}

impl MdnsAdvertiser {
    /// Registers the hub on `_airbridge._tcp.local.` using automatic non-loopback LAN IP detection.
    ///
    /// # Errors
    /// Returns [`DiscoveryError`] if the mDNS socket cannot bind or service metadata is invalid.
    pub fn start(service_type: &str, ad: &HubAdvertisement) -> Result<Self, DiscoveryError> {
        if !service_type.ends_with(".local.") {
            return Err(DiscoveryError::InvalidService(format!(
                "service_type '{service_type}' must end with '.local.'"
            )));
        }

        let daemon = ServiceDaemon::new()?;
        let sanitized_host = sanitize_mdns_label(&ad.instance_name);
        let host_fqdn = format!("{sanitized_host}.local.");

        let mut txt_props = HashMap::new();
        txt_props.insert(String::from("fp"), ad.fingerprint.clone());
        txt_props.insert(String::from("ws"), ad.ws_path.clone());
        txt_props.insert(String::from("ver"), ad.protocol_version.clone());

        let service_info = ServiceInfo::new(
            service_type,
            &ad.instance_name,
            &host_fqdn,
            "",
            ad.port,
            Some(txt_props),
        )?
        .enable_addr_auto();

        let fullname = service_info.get_fullname().to_owned();
        daemon.register(service_info)?;

        Ok(Self { daemon, fullname })
    }

    /// Sends an mDNS goodbye packet (`TTL=0`) and shuts down the background responder thread.
    pub fn shutdown(self) {
        if let Ok(receiver) = self.daemon.unregister(&self.fullname) {
            let _ = receiver.recv_timeout(Duration::from_millis(250));
        }
        let _ = self.daemon.shutdown();
    }
}

/// Performs a bounded, one-shot DNS-SD browse query (no continuous background polling).
///
/// # Errors
/// Returns [`DiscoveryError`] if the mDNS daemon cannot be started.
pub async fn browse_hubs_once(
    service_type: &str,
    scan_window: Duration,
) -> Result<Vec<DiscoveredHub>, DiscoveryError> {
    let daemon = ServiceDaemon::new()?;
    let receiver = daemon.browse(service_type)?;
    let mut found: HashMap<String, DiscoveredHub> = HashMap::new();

    let deadline = tokio::time::Instant::now() + scan_window;
    loop {
        let remaining = deadline.saturating_duration_since(tokio::time::Instant::now());
        if remaining.is_zero() {
            break;
        }

        match tokio::time::timeout(remaining, receiver.recv_async()).await {
            Ok(Ok(ServiceEvent::ServiceResolved(resolved))) => {
                let port = resolved.get_port();
                let mut addresses: Vec<SocketAddr> = resolved
                    .get_addresses()
                    .iter()
                    .filter(|scoped| !scoped.is_loopback())
                    .map(|scoped| SocketAddr::from((*scoped, port)))
                    .collect();
                addresses.sort_unstable();
                addresses.dedup();
                
                if addresses.is_empty() {
                    continue;
                }

                let props = resolved.get_properties();
                let ws_path = props
                    .get_property_val_str("ws")
                    .unwrap_or("/ws")
                    .to_owned();
                let fingerprint = props.get_property_val_str("fp").map(ToOwned::to_owned);
                let protocol_version = props.get_property_val_str("ver").map(ToOwned::to_owned);

                let fullname = resolved.get_fullname().to_owned();
                let instance_name = fullname
                    .strip_suffix(&format!(".{service_type}"))
                    .unwrap_or(&fullname)
                    .to_owned();

                found.insert(
                    fullname.clone(),
                    DiscoveredHub {
                        fullname,
                        instance_name,
                        addresses,
                        ws_path,
                        fingerprint,
                        protocol_version,
                    },
                );
            }
            Ok(Ok(_)) => {}
            Ok(Err(_)) | Err(_) => break,
        }
    }

    let _ = daemon.stop_browse(service_type);
    let _ = daemon.shutdown();

    Ok(found.into_values().collect())
}

fn sanitize_mdns_label(raw: &str) -> String {
    let slug: String = raw
        .chars()
        .map(|c| if c.is_ascii_alphanumeric() { c.to_ascii_lowercase() } else { '-' })
        .collect();
    let trimmed = slug.trim_matches('-');
    if trimmed.is_empty() {
        String::from("airbridge-hub")
    } else {
        trimmed.chars().take(63).collect()
    }
} 
