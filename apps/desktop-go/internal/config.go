package internal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

type ClientConfig struct {
	HubName           string `json:"hub_name"`
	PinnedFingerprint string `json:"pinned_fingerprint"`
	FallbackWSURL     string `json:"fallback_ws_url"`
	AutoAcceptTrusted bool   `json:"auto_accept_trusted"`
}

func profileSlug(profile string) string {
	trimmed := strings.TrimSpace(profile)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func DefaultConfigPath(profile string) (string, error) {
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	slug := profileSlug(profile)
	name := "config.json"
	if slug != "" {
		name = "config-" + slug + ".json"
	}
	return filepath.Join(cfgDir, "airbridge", name), nil
}

func SaveClientConfig(path string, cfg *ClientConfig) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, encoded, 0o600)
}
