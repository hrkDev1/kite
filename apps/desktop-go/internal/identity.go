package internal

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

const challengeDomain = "airbridge-auth-challenge-v1:"

type LocalKeypair struct {
	DeviceID   uuid.UUID
	PrivateKey ed25519.PrivateKey
	PublicKey  ed25519.PublicKey
}

type persistedKeyFile struct {
	DeviceID      string `json:"device_id"`
	PrivateKeyHex string `json:"private_key_hex"`
}

func DefaultIdentityPath() (string, error) {
	return ProfileIdentityPath("")
}

func ProfileIdentityPath(profile string) (string, error) {
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	slug := profileSlug(profile)
	name := "identity.json"
	if slug != "" {
		name = "identity-" + slug + ".json"
	}
	return filepath.Join(cfgDir, "airbridge", name), nil
}

func LoadOrCreateKeypair(path string) (*LocalKeypair, error) {
	if raw, err := os.ReadFile(path); err == nil {
		var saved persistedKeyFile
		if err := json.Unmarshal(raw, &saved); err != nil {
			return nil, err
		}
		id, err := uuid.Parse(saved.DeviceID)
		if err != nil {
			return nil, err
		}
		privBytes, err := hex.DecodeString(saved.PrivateKeyHex)
		if err != nil || len(privBytes) != ed25519.PrivateKeySize {
			return nil, os.ErrInvalid
		}
		priv := ed25519.PrivateKey(privBytes)
		return &LocalKeypair{
			DeviceID:   id,
			PrivateKey: priv,
			PublicKey:  priv.Public().(ed25519.PublicKey),
		}, nil
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	kp := &LocalKeypair{DeviceID: uuid.New(), PrivateKey: priv, PublicKey: pub}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	encoded, err := json.MarshalIndent(persistedKeyFile{
		DeviceID:      kp.DeviceID.String(),
		PrivateKeyHex: hex.EncodeToString(kp.PrivateKey),
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		return nil, err
	}
	return kp, nil
}

func (k *LocalKeypair) PublicKeyHex() string {
	return hex.EncodeToString(k.PublicKey)
}

func (k *LocalKeypair) SignChallenge(nonceHex, hubPubKeyHex string) (string, error) {
	nonce, err := hex.DecodeString(nonceHex)
	if err != nil || len(nonce) != 32 {
		return "", errors.New("invalid 32-byte challenge nonce")
	}
	hubPub, err := hex.DecodeString(hubPubKeyHex)
	if err != nil || len(hubPub) != 32 {
		return "", errors.New("invalid 32-byte hub public key")
	}

	transcript := make([]byte, 0, len(challengeDomain)+16+32+32)
	transcript = append(transcript, challengeDomain...)
	transcript = append(transcript, k.DeviceID[:]...)
	transcript = append(transcript, nonce...)
	transcript = append(transcript, hubPub...)

	return hex.EncodeToString(ed25519.Sign(k.PrivateKey, transcript)), nil
}
