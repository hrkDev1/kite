//! Cryptographic device identity, Ed25519 challenge-response authentication,
//! one-time invite enrollment, and revocation for `AirBridge`.

use std::path::Path;

use airbridge_core::{DeviceId, DevicePlatform, DeviceSummary, TrustState};
use ed25519_dalek::{Signature, Signer, SigningKey, VerifyingKey};
use rand::Rng;
use rusqlite::{Connection, OptionalExtension, params};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use thiserror::Error;
use uuid::Uuid;

const CHALLENGE_DOMAIN: &[u8] = b"airbridge-auth-challenge-v1:";

pub struct LocalDeviceKeypair {
    device_id: DeviceId,
    signing_key: SigningKey,
}
impl LocalDeviceKeypair {
    #[must_use]
    pub fn generate() -> Self {
        let mut seed = [0u8; 32];
        rand::rng().fill_bytes(&mut seed);
        let signing_key = SigningKey::from_bytes(&seed);
        Self {
            device_id: DeviceId::new(),
            signing_key,
        }
    }

    #[must_use]
    pub fn from_seed(device_id: DeviceId, seed: &[u8; 32]) -> Self {
        Self {
            device_id,
            signing_key: SigningKey::from_bytes(seed),
        }
    }

    #[must_use]
    pub fn seed_bytes(&self) -> [u8; 32] {
        self.signing_key.to_bytes()
    }

    #[must_use]
    pub const fn device_id(&self) -> DeviceId {
        self.device_id
    }

    #[must_use]
    pub fn public_key_bytes(&self) -> [u8; 32] {
        self.signing_key.verifying_key().to_bytes()
    }

    #[must_use]
    pub fn public_key_hex(&self) -> String {
        hex::encode(self.public_key_bytes())
    }

    #[must_use]
    pub fn fingerprint(&self) -> String {
        derive_fingerprint(&self.public_key_bytes())
    }

    #[must_use]
    pub fn sign_challenge(&self, nonce: &[u8; 32], hub_public_key_bytes: &[u8; 32]) -> String {
        let transcript = build_challenge_transcript(self.device_id, nonce, hub_public_key_bytes);
        let signature: Signature = self.signing_key.sign(&transcript);
        hex::encode(signature.to_bytes())
    }
}

/// Persisted public identity record stored by the `AirBridge` hub.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DeviceIdentity {
    /// Unique device identifier.
    pub device_id: DeviceId,
    /// User-facing device name.
    pub display_name: String,
    /// Client platform category.
    pub platform: DevicePlatform,
    /// Hex-encoded 32-byte Ed25519 public key.
    pub public_key_hex: String,
    /// Human-verifiable SHA-256 public key fingerprint.
    pub public_key_fingerprint: String,
    /// Current trust authorization status.
    pub trust_state: TrustState,
}

impl From<&DeviceIdentity> for DeviceSummary {
    fn from(value: &DeviceIdentity) -> Self {
        Self {
            id: value.device_id,
            display_name: value.display_name.clone(),
            platform: value.platform,
            trust_state: value.trust_state,
        }
    }
}

/// Errors produced by identity, pairing, and signature verification operations.
#[derive(Debug, Error)]
pub enum IdentityError {
    #[error("invalid hex encoding: {0}")]
    InvalidHex(#[from] hex::FromHexError),
    #[error("invalid cryptographic byte length")]
    InvalidLength,
    #[error("invalid or weak Ed25519 public key")]
    InvalidPublicKey,
    #[error("cryptographic signature verification failed")]
    SignatureInvalid,
    #[error("public key mismatch for existing device {0:?}")]
    KeyMismatch(DeviceId),
    #[error("device {0:?} has been revoked")]
    Revoked(DeviceId),
    #[error("invalid or expired pairing invite token")]
    InvalidInviteToken,
    #[error("device {0:?} is not registered")]
    UnknownDevice(DeviceId),
    #[error("database directory I/O error: {0}")]
    Io(#[from] std::io::Error),
    #[error("sqlite storage error: {0}")]
    Storage(#[from] rusqlite::Error),
    #[error("corrupted database value: {0}")]
    CorruptedRecord(String),
}

/// Derives a short human-readable SHA-256 fingerprint (first 16 bytes formatted in pairs).
#[must_use]
pub fn derive_fingerprint(public_key_bytes: &[u8; 32]) -> String {
    let digest = Sha256::digest(public_key_bytes);
    digest[..16]
        .chunks(2)
        .map(hex::encode_upper)
        .collect::<Vec<_>>()
        .join(":")
}

/// Generates a fresh 32-byte cryptographically random challenge nonce.
#[must_use]
pub fn generate_nonce() -> [u8; 32] {
    let mut nonce = [0u8; 32];
    rand::rng().fill_bytes(&mut nonce);
    nonce
}

fn build_challenge_transcript(
    device_id: DeviceId,
    nonce: &[u8; 32],
    hub_public_key_bytes: &[u8; 32],
) -> Vec<u8> {
    let mut buf = Vec::with_capacity(CHALLENGE_DOMAIN.len() + 16 + 32 + 32);
    buf.extend_from_slice(CHALLENGE_DOMAIN);
    buf.extend_from_slice(device_id.0.as_bytes());
    buf.extend_from_slice(nonce);
    buf.extend_from_slice(hub_public_key_bytes);
    buf
}

fn decode_32_bytes(hex_str: &str) -> Result<[u8; 32], IdentityError> {
    let bytes = hex::decode(hex_str)?;
    bytes.try_into().map_err(|_| IdentityError::InvalidLength)
}

fn decode_64_bytes(hex_str: &str) -> Result<[u8; 64], IdentityError> {
    let bytes = hex::decode(hex_str)?;
    bytes.try_into().map_err(|_| IdentityError::InvalidLength)
}

const fn platform_to_str(platform: DevicePlatform) -> &'static str {
    match platform {
        DevicePlatform::Desktop => "desktop",
        DevicePlatform::Android => "android",
        DevicePlatform::Hub => "hub",
        DevicePlatform::Unknown => "unknown",
    }
}

fn str_to_platform(raw: &str) -> DevicePlatform {
    match raw {
        "desktop" => DevicePlatform::Desktop,
        "android" => DevicePlatform::Android,
        "hub" => DevicePlatform::Hub,
        _ => DevicePlatform::Unknown,
    }
}

const fn trust_to_str(state: TrustState) -> &'static str {
    match state {
        TrustState::Pending => "pending",
        TrustState::Trusted => "trusted",
        TrustState::Revoked => "revoked",
    }
}

fn str_to_trust(raw: &str) -> Result<TrustState, IdentityError> {
    match raw {
        "pending" => Ok(TrustState::Pending),
        "trusted" => Ok(TrustState::Trusted),
        "revoked" => Ok(TrustState::Revoked),
        other => Err(IdentityError::CorruptedRecord(format!(
            "unknown trust_state '{other}'"
        ))),
    }
}

/// SQLite-backed persistence layer for hub identity, enrolled devices, and single-use invites.
pub struct SqliteIdentityStore {
    conn: Connection,
}

impl SqliteIdentityStore {
    /// Opens (or creates) the SQLite database at `path` and initializes required tables.
    ///
    /// # Errors
    /// Returns [`IdentityError::Io`] or [`IdentityError::Storage`] on initialization failure.
    pub fn open(path: impl AsRef<Path>) -> Result<Self, IdentityError> {
        let path_ref = path.as_ref();
        if let Some(parent) = path_ref.parent()
            && !parent.as_os_str().is_empty()
        {
            std::fs::create_dir_all(parent)?;
        }

        let conn = Connection::open(path_ref)?;
        conn.pragma_update(None, "journal_mode", "WAL")?;
        conn.pragma_update(None, "foreign_keys", "ON")?;

        let store = Self { conn };
        store.migrate()?;
        Ok(store)
    }

    /// Opens an in-memory SQLite database (useful for tests).
    ///
    /// # Errors
    /// Returns [`IdentityError::Storage`] if schema creation fails.
    pub fn open_in_memory() -> Result<Self, IdentityError> {
        let conn = Connection::open_in_memory()?;
        let store = Self { conn };
        store.migrate()?;
        Ok(store)
    }

    fn migrate(&self) -> Result<(), IdentityError> {
        self.conn.execute_batch(
            "
            CREATE TABLE IF NOT EXISTS hub_identity (
                singleton_id INTEGER PRIMARY KEY CHECK (singleton_id = 1),
                device_id TEXT NOT NULL,
                seed_hex TEXT NOT NULL
            );

            CREATE TABLE IF NOT EXISTS devices (
                device_id TEXT PRIMARY KEY,
                display_name TEXT NOT NULL,
                platform TEXT NOT NULL,
                public_key_hex TEXT NOT NULL,
                public_key_fingerprint TEXT NOT NULL,
                trust_state TEXT NOT NULL,
                updated_at INTEGER NOT NULL DEFAULT (unixepoch())
            );

            CREATE TABLE IF NOT EXISTS invite_tokens (
                token TEXT PRIMARY KEY,
                created_at INTEGER NOT NULL DEFAULT (unixepoch())
            );

            CREATE TABLE IF NOT EXISTS hub_settings (
                singleton_id INTEGER PRIMARY KEY CHECK (singleton_id = 1),
                network_name TEXT NOT NULL,
                pairing_passcode TEXT NOT NULL
            );
            ",
        )?;
        Ok(())
    }

    /// Loads the persisted network name and reusable pairing passcode, if configured.
    ///
    /// # Errors
    /// Returns [`IdentityError::Storage`] on SQLite failure.
    pub fn get_network_settings(&self) -> Result<Option<(String, String)>, IdentityError> {
        self.conn
            .query_row(
                "SELECT network_name, pairing_passcode FROM hub_settings WHERE singleton_id = 1",
                [],
                |row| Ok((row.get(0)?, row.get(1)?)),
            )
            .optional()
            .map_err(Into::into)
    }

    /// Persists the network name and reusable pairing passcode in SQLite.
    ///
    /// # Errors
    /// Returns [`IdentityError::Storage`] on SQLite failure.
    pub fn set_network_settings(
        &self,
        network_name: &str,
        pairing_passcode: &str,
    ) -> Result<(), IdentityError> {
        self.conn.execute(
            "INSERT INTO hub_settings (singleton_id, network_name, pairing_passcode)
             VALUES (1, ?1, ?2)
             ON CONFLICT(singleton_id) DO UPDATE SET
                network_name = excluded.network_name,
                pairing_passcode = excluded.pairing_passcode",
            params![network_name, pairing_passcode],
        )?;
        Ok(())
    }

    /// Loads the hub's persistent Ed25519 keypair, generating and saving one on first boot.
    ///
    /// # Errors
    /// Returns [`IdentityError`] if reading, decoding, or inserting the keypair fails.
    pub fn load_or_create_hub_keypair(&self) -> Result<LocalDeviceKeypair, IdentityError> {
        let existing: Option<(String, String)> = self
            .conn
            .query_row(
                "SELECT device_id, seed_hex FROM hub_identity WHERE singleton_id = 1",
                [],
                |row| Ok((row.get(0)?, row.get(1)?)),
            )
            .optional()?;

        if let Some((id_str, seed_hex)) = existing {
            let uuid = Uuid::parse_str(&id_str)
                .map_err(|e| IdentityError::CorruptedRecord(e.to_string()))?;
            let seed = decode_32_bytes(&seed_hex)?;
            return Ok(LocalDeviceKeypair::from_seed(DeviceId(uuid), &seed));
        }

        let generated = LocalDeviceKeypair::generate();
        let seed_hex = hex::encode(generated.seed_bytes());
        self.conn.execute(
            "INSERT INTO hub_identity (singleton_id, device_id, seed_hex) VALUES (1, ?1, ?2)",
            params![generated.device_id().0.to_string(), seed_hex],
        )?;
        Ok(generated)
    }

    /// Generates and persists a single-use hex pairing token.
    ///
    /// # Errors
    /// Returns [`IdentityError::Storage`] if the insert fails.
    pub fn issue_invite_token(&self) -> Result<String, IdentityError> {
        let mut raw = [0u8; 16];
        rand::rng().fill_bytes(&mut raw);
        let token = hex::encode(raw);
        self.conn.execute(
            "INSERT INTO invite_tokens (token) VALUES (?1)",
            params![token],
        )?;
        Ok(token)
    }

    /// Verifies a client's Ed25519 challenge-response signature and persists enrollment state
    /// inside an atomic SQLite transaction.
    ///
    /// # Errors
    /// Returns [`IdentityError`] on invalid crypto, key mismatch, revocation, or SQLite failure.
    #[allow(clippy::too_many_arguments)]
    pub fn verify_and_enroll(
        &mut self,
        device_id: DeviceId,
        display_name: &str,
        platform: DevicePlatform,
        public_key_hex: &str,
        nonce: &[u8; 32],
        hub_public_key_bytes: &[u8; 32],
        signature_hex: &str,
        invite_token: Option<&str>,
    ) -> Result<DeviceIdentity, IdentityError> {
        self.verify_and_enroll_with_passcode(
            device_id,
            display_name,
            platform,
            public_key_hex,
            nonce,
            hub_public_key_bytes,
            signature_hex,
            invite_token,
            None,
        )
    }

    /// Verifies an Ed25519 challenge signature and enrolls/updates the device,
    /// accepting either a single-use SQLite invite token or the reusable hub passcode.
    ///
    /// # Errors
    /// Returns [`IdentityError`] on invalid key/signature, bad invite/passcode, or revoked device.
    #[allow(clippy::too_many_arguments)]
    pub fn verify_and_enroll_with_passcode(
        &mut self,
        device_id: DeviceId,
        display_name: &str,
        platform: DevicePlatform,
        public_key_hex: &str,
        nonce: &[u8; 32],
        hub_public_key_bytes: &[u8; 32],
        signature_hex: &str,
        invite_token: Option<&str>,
        pairing_passcode: Option<&str>,
    ) -> Result<DeviceIdentity, IdentityError> {
        let pub_bytes = decode_32_bytes(public_key_hex)?;
        let verifying_key =
            VerifyingKey::from_bytes(&pub_bytes).map_err(|_| IdentityError::InvalidPublicKey)?;

        if verifying_key.is_weak() {
            return Err(IdentityError::InvalidPublicKey);
        }

        let sig_bytes = decode_64_bytes(signature_hex)?;
        let signature = Signature::from_bytes(&sig_bytes);

        let transcript = build_challenge_transcript(device_id, nonce, hub_public_key_bytes);
        verifying_key
            .verify_strict(&transcript, &signature)
            .map_err(|_| IdentityError::SignatureInvalid)?;

        let tx = self.conn.transaction()?;

        let redeemed_invite = match invite_token {
            Some(token) => {
                let passcode_matches = pairing_passcode
                    .map(str::trim)
                    .filter(|p| !p.is_empty())
                    .is_some_and(|p| p == token);
                if passcode_matches {
                    true
                } else {
                    let deleted =
                        tx.execute("DELETE FROM invite_tokens WHERE token = ?1", params![token])?;
                    if deleted == 0 {
                        return Err(IdentityError::InvalidInviteToken);
                    }
                    true
                }
            }
            None => false,
        };

        let id_str = device_id.0.to_string();
        let existing: Option<(String, String, String)> = tx
            .query_row(
                "SELECT public_key_hex, public_key_fingerprint, trust_state FROM devices WHERE device_id = ?1",
                params![id_str],
                |row| Ok((row.get(0)?, row.get(1)?, row.get(2)?)),
            )
            .optional()?;

        let identity = if let Some((stored_key, stored_fp, trust_raw)) = existing {
            if stored_key != public_key_hex {
                return Err(IdentityError::KeyMismatch(device_id));
            }
            let current_trust = str_to_trust(&trust_raw)?;
            if current_trust == TrustState::Revoked {
                return Err(IdentityError::Revoked(device_id));
            }
            let next_trust = if redeemed_invite {
                TrustState::Trusted
            } else {
                current_trust
            };

            tx.execute(
                "UPDATE devices
                 SET display_name = ?1, platform = ?2, trust_state = ?3, updated_at = unixepoch()
                 WHERE device_id = ?4",
                params![
                    display_name,
                    platform_to_str(platform),
                    trust_to_str(next_trust),
                    id_str
                ],
            )?;

            DeviceIdentity {
                device_id,
                display_name: display_name.to_owned(),
                platform,
                public_key_hex: stored_key,
                public_key_fingerprint: stored_fp,
                trust_state: next_trust,
            }
        } else {
            let trust_state = if redeemed_invite {
                TrustState::Trusted
            } else {
                TrustState::Pending
            };
            let fingerprint = derive_fingerprint(&pub_bytes);

            tx.execute(
                "INSERT INTO devices (
                    device_id, display_name, platform, public_key_hex, public_key_fingerprint, trust_state
                 ) VALUES (?1, ?2, ?3, ?4, ?5, ?6)",
                params![
                    id_str,
                    display_name,
                    platform_to_str(platform),
                    public_key_hex,
                    fingerprint,
                    trust_to_str(trust_state)
                ],
            )?;

            DeviceIdentity {
                device_id,
                display_name: display_name.to_owned(),
                platform,
                public_key_hex: public_key_hex.to_owned(),
                public_key_fingerprint: fingerprint,
                trust_state,
            }
        };

        tx.commit()?;
        Ok(identity)
    }

    /// Manually promotes a [`TrustState::Pending`] device to [`TrustState::Trusted`].
    ///
    /// # Errors
    /// Returns [`IdentityError::UnknownDevice`], [`IdentityError::Revoked`], or storage errors.
    pub fn approve(&self, device_id: DeviceId) -> Result<(), IdentityError> {
        let id_str = device_id.0.to_string();
        let current: Option<String> = self
            .conn
            .query_row(
                "SELECT trust_state FROM devices WHERE device_id = ?1",
                params![id_str],
                |row| row.get(0),
            )
            .optional()?;

        let Some(trust_raw) = current else {
            return Err(IdentityError::UnknownDevice(device_id));
        };

        if str_to_trust(&trust_raw)? == TrustState::Revoked {
            return Err(IdentityError::Revoked(device_id));
        }

        self.conn.execute(
            "UPDATE devices SET trust_state = 'trusted', updated_at = unixepoch() WHERE device_id = ?1",
            params![id_str],
        )?;
        Ok(())
    }

    /// Permanently revokes a device in SQLite.
    ///
    /// # Errors
    /// Returns [`IdentityError::Storage`] on SQLite failure.
    pub fn revoke(&self, device_id: DeviceId) -> Result<bool, IdentityError> {
        let updated = self.conn.execute(
            "UPDATE devices SET trust_state = 'revoked', updated_at = unixepoch() WHERE device_id = ?1",
            params![device_id.0.to_string()],
        )?;
        Ok(updated > 0)
    }

    /// Lists all enrolled/pending/revoked device records from SQLite.
    ///
    /// # Errors
    /// Returns [`IdentityError`] if querying or parsing rows fails.
    pub fn list(&self) -> Result<Vec<DeviceIdentity>, IdentityError> {
        let mut stmt = self.conn.prepare(
            "SELECT device_id, display_name, platform, public_key_hex, public_key_fingerprint, trust_state
             FROM devices
             ORDER BY updated_at DESC",
        )?;

        let rows = stmt.query_map([], |row| {
            Ok((
                row.get::<_, String>(0)?,
                row.get::<_, String>(1)?,
                row.get::<_, String>(2)?,
                row.get::<_, String>(3)?,
                row.get::<_, String>(4)?,
                row.get::<_, String>(5)?,
            ))
        })?;

        let mut results = Vec::new();
        for row in rows {
            let (id_str, display_name, platform_raw, public_key_hex, fingerprint, trust_raw) = row?;
            let uuid = Uuid::parse_str(&id_str)
                .map_err(|e| IdentityError::CorruptedRecord(e.to_string()))?;
            results.push(DeviceIdentity {
                device_id: DeviceId(uuid),
                display_name,
                platform: str_to_platform(&platform_raw),
                public_key_hex,
                public_key_fingerprint: fingerprint,
                trust_state: str_to_trust(&trust_raw)?,
            });
        }
        Ok(results)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn sqlite_store_persists_hub_keypair_and_enrolled_devices() {
        let mut store = SqliteIdentityStore::open_in_memory().expect("in-memory sqlite");
        let hub_1 = store.load_or_create_hub_keypair().expect("create hub key");
        let hub_2 = store.load_or_create_hub_keypair().expect("reload hub key");
        assert_eq!(hub_1.device_id(), hub_2.device_id());
        assert_eq!(hub_1.fingerprint(), hub_2.fingerprint());

        let client = LocalDeviceKeypair::generate();
        let invite = store.issue_invite_token().expect("issue invite");
        let nonce = generate_nonce();
        let sig = client.sign_challenge(&nonce, &hub_1.public_key_bytes());

        let enrolled = store
            .verify_and_enroll(
                client.device_id(),
                "Workstation",
                DevicePlatform::Desktop,
                &client.public_key_hex(),
                &nonce,
                &hub_1.public_key_bytes(),
                &sig,
                Some(&invite),
            )
            .expect("enroll succeeds");

        assert_eq!(enrolled.trust_state, TrustState::Trusted);
        assert_eq!(store.list().expect("list").len(), 1);
    }
}
