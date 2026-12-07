use std::time::Duration;

use airbridge_core::{DevicePlatform, TransferId};
use airbridge_identity::{LocalDeviceKeypair, SqliteIdentityStore, generate_nonce};
use airbridge_transfer::direct::spawn_direct_receiver;
use sha2::{Digest, Sha256};
use tokio::io::AsyncReadExt;

#[tokio::test]
async fn direct_lan_end_to_end_transfer_verifies_sha256() {
    let temp_dir = std::env::temp_dir().join(format!("airbridge-test-{}", uuid::Uuid::new_v4()));
    tokio::fs::create_dir_all(&temp_dir).await.expect("create temp dir");

    // 1. Verify two distinct Ed25519 peers enroll into SQLite hub store
    let mut store = SqliteIdentityStore::open_in_memory().expect("sqlite");
    let hub_kp = store.load_or_create_hub_keypair().expect("hub key");

    let alice = LocalDeviceKeypair::generate();
    let bob = LocalDeviceKeypair::generate();

    for (kp, name) in [(&alice, "Alice Desktop"), (&bob, "Bob Desktop")] {
        let invite = store.issue_invite_token().expect("invite");
        let nonce = generate_nonce();
        let sig = kp.sign_challenge(&nonce, &hub_kp.public_key_bytes());
        store
            .verify_and_enroll(
                kp.device_id(),
                name,
                DevicePlatform::Desktop,
                &kp.public_key_hex(),
                &nonce,
                &hub_kp.public_key_bytes(),
                &sig,
                Some(&invite),
            )
            .expect("peer enrolls as Trusted");
    }

    // 2. Bob spawns ephemeral DirectLan receiver
    let payload = b"AirBridge direct LAN desktop-to-desktop payload bytes";
    let expected_sha256 = hex::encode(Sha256::digest(payload));
    let transfer_id = TransferId::new();

    let ticket = spawn_direct_receiver(
        transfer_id,
        "report.txt",
        payload.len() as u64,
        expected_sha256,
        &temp_dir,
    )
    .await
    .expect("spawn direct receiver");

    // 3. Alice streams payload directly to Bob's ephemeral port with single-use bearer token
    let client = reqwest::Client::builder()
        .timeout(Duration::from_secs(5))
        .build()
        .expect("reqwest client");

    let url = format!("http://127.0.0.1:{}/direct/{}", ticket.port, transfer_id.0);
    let resp = client
        .put(&url)
        .bearer_auth(&ticket.token)
        .body(payload.to_vec())
        .send()
        .await
        .expect("PUT direct");

    assert_eq!(resp.status(), reqwest::StatusCode::CREATED);

    let saved_path = ticket
        .completion
        .await
        .expect("oneshot ok")
        .expect("transfer verified");

    let mut written = Vec::new();
    tokio::fs::File::open(&saved_path)
        .await
        .expect("open saved")
        .read_to_end(&mut written)
        .await
        .expect("read saved");

    assert_eq!(written, payload);
    let _ = tokio::fs::remove_dir_all(&temp_dir).await;
}