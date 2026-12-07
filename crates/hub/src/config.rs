
use std::{
    env,
    net::{IpAddr, Ipv4Addr, SocketAddr},
    path::PathBuf,
    time::Duration,
};

use anyhow::{bail, Context, Result};

const DEFAULT_HOST: IpAddr = IpAddr::V4(Ipv4Addr::UNSPECIFIED);
const DEFAULT_PORT: u16 = 47821;
const DEFAULT_DEVICE_NAME: &str = "AirBridge Device";
const DEFAULT_DISCOVERY_PORT: u16 = 47822;

const DEFAULT_SESSION_TIMEOUT_SECS: u64 = 300;
const DEFAULT_MAX_TRANSFER_SIZE: u64 = 10 * 1024 * 1024 * 1024;
const DEFAULT_MAX_CONCURRENT_TRANSFERS: usize = 3;

#[derive(Debug, Clone)]
pub struct ServerConfig {
    pub host: IpAddr,
    pub port: u16,
}

impl ServerConfig {
    pub fn address(&self) -> SocketAddr {
        SocketAddr::new(self.host, self.port)
    }
}

#[derive(Debug, Clone)]
pub struct DiscoveryConfig {
    pub enabled: bool,
    pub port: u16,
}

#[derive(Debug, Clone)]
pub struct SessionConfig {
    pub timeout: Duration,
}

#[derive(Debug, Clone)]
pub struct TransferConfig {
    pub max_size_bytes: u64,
    pub max_concurrent_transfers: usize,
    pub storage_path: PathBuf,
}

#[derive(Debug, Clone)]
pub struct AppConfig {
    pub device_name: String,
    pub server: ServerConfig,
    pub discovery: DiscoveryConfig,
    pub session: SessionConfig,
    pub transfer: TransferConfig,
}

impl AppConfig {
    pub fn from_env() -> Result<Self> {
        let host = env::var("AIRBRIDGE_HOST")
            .unwrap_or_else(|_| DEFAULT_HOST.to_string())
            .parse::<IpAddr>()
            .context("Invalid AIRBRIDGE_HOST")?;

        let port = parse_env("AIRBRIDGE_PORT", DEFAULT_PORT)?;
        let discovery_port =
            parse_env("AIRBRIDGE_DISCOVERY_PORT", DEFAULT_DISCOVERY_PORT)?;

        let session_timeout =
            parse_env("AIRBRIDGE_SESSION_TIMEOUT", DEFAULT_SESSION_TIMEOUT_SECS)?;

        let max_transfer_size =
            parse_env("AIRBRIDGE_MAX_TRANSFER_SIZE", DEFAULT_MAX_TRANSFER_SIZE)?;

        let max_concurrent_transfers =
            parse_env(
                "AIRBRIDGE_MAX_CONCURRENT_TRANSFERS",
                DEFAULT_MAX_CONCURRENT_TRANSFERS,
            )?;

        let device_name = env::var("AIRBRIDGE_DEVICE_NAME")
            .unwrap_or_else(|_| DEFAULT_DEVICE_NAME.to_string());

        let discovery_enabled =
            parse_bool_env("AIRBRIDGE_DISCOVERY_ENABLED", true)?;

        let storage_path = env::var_os("AIRBRIDGE_STORAGE_PATH")
            .map(PathBuf::from)
            .unwrap_or_else(default_storage_path);

        let config = Self {
            device_name,
            server: ServerConfig { host, port },
            discovery: DiscoveryConfig {
                enabled: discovery_enabled,
                port: discovery_port,
            },
            session: SessionConfig {
                timeout: Duration::from_secs(session_timeout),
            },
            transfer: TransferConfig {
                max_size_bytes: max_transfer_size,
                max_concurrent_transfers,
                storage_path,
            },
        };

        config.validate()?;

        Ok(config)
    }

    pub fn validate(&self) -> Result<()> {
        if self.device_name.trim().is_empty() {
            bail!("Device name cannot be empty");
        }

        if self.server.port == 0 {
            bail!("Server port cannot be zero");
        }

        if self.discovery.port == 0 {
            bail!("Discovery port cannot be zero");
        }

        if self.server.port == self.discovery.port {
            bail!("Server and discovery ports must be different");
        }

        if self.session.timeout.is_zero() {
            bail!("Session timeout must be greater than zero");
        }

        if self.transfer.max_size_bytes == 0 {
            bail!("Maximum transfer size must be greater than zero");
        }

        if self.transfer.max_concurrent_transfers == 0 {
            bail!("Concurrent transfer limit must be greater than zero");
        }

        Ok(())
    }
}

fn parse_env<T>(key: &str, default: T) -> Result<T>
where
    T: std::str::FromStr,
    T::Err: std::fmt::Display,
{
    match env::var(key) {
        Ok(value) => value
            .parse::<T>()
            .map_err(|err| anyhow::anyhow!("{key}: {err}")),
        Err(env::VarError::NotPresent) => Ok(default),
        Err(err) => Err(err).with_context(|| format!("Reading {key}")),
    }
}

fn parse_bool_env(key: &str, default: bool) -> Result<bool> {
    match env::var(key) {
        Ok(value) => match value.to_lowercase().as_str() {
            "true" | "1" | "yes" => Ok(true),
            "false" | "0" | "no" => Ok(false),
            _ => anyhow::bail!(
                "Invalid boolean value for {key}: {value}"
            ),
        },
        Err(env::VarError::NotPresent) => Ok(default),
        Err(err) => Err(err).with_context(|| format!("Reading {key}")),
    }
}

fn default_storage_path() -> PathBuf {
    env::var_os("HOME")
        .map(PathBuf::from)
        .map(|home| home.join(".local/share/airbridge/transfers"))
        .unwrap_or_else(|| PathBuf::from("./data/transfers"))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn rejects_empty_device_name() {
        let config = AppConfig {
            device_name: "  ".into(),
            server: ServerConfig {
                host: DEFAULT_HOST,
                port: DEFAULT_PORT,
            },
            discovery: DiscoveryConfig {
                enabled: true,
                port: DEFAULT_DISCOVERY_PORT,
            },
            session: SessionConfig {
                timeout: Duration::from_secs(300),
            },
            transfer: TransferConfig {
                max_size_bytes: DEFAULT_MAX_TRANSFER_SIZE,
                max_concurrent_transfers: 3,
                storage_path: PathBuf::from("./data"),
            },
        };

        assert!(config.validate().is_err());
    }

    #[test]
    fn rejects_duplicate_ports() {
        let mut config = AppConfig {
            device_name: DEFAULT_DEVICE_NAME.into(),
            server: ServerConfig {
                host: DEFAULT_HOST,
                port: DEFAULT_PORT,
            },
            discovery: DiscoveryConfig {
                enabled: true,
                port: DEFAULT_PORT,
            },
            session: SessionConfig {
                timeout: Duration::from_secs(300),
            },
            transfer: TransferConfig {
                max_size_bytes: DEFAULT_MAX_TRANSFER_SIZE,
                max_concurrent_transfers: 3,
                storage_path: PathBuf::from("./data"),
            },
        };

        assert!(config.validate().is_err());

        config.discovery.port = DEFAULT_DISCOVERY_PORT;

        assert!(config.validate().is_ok());
    }
}