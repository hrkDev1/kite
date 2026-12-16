package internal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

type NetworkEntry struct {
	HubName           string `json:"hub_name"`
	WSURL             string `json:"ws_url"`
	PinnedFingerprint string `json:"pinned_fingerprint,omitempty"`
}

type ClientConfig struct {
	HubName           string         `json:"hub_name"`
	PinnedFingerprint string         `json:"pinned_fingerprint"`
	FallbackWSURL     string         `json:"fallback_ws_url"`
	AutoAcceptTrusted bool           `json:"auto_accept_trusted"`
	ReceiveDir        string         `json:"receive_dir,omitempty"`
	Networks          []NetworkEntry `json:"networks,omitempty"`
	BrowseRoot        string         `json:"browse_root,omitempty"`
	DisableBrowse     bool           `json:"disable_browse"`
	InterfaceMode     string         `json:"interface_mode,omitempty"`
	PinnedInterface   string         `json:"pinned_interface,omitempty"`
}

func EffectiveReceiveDir(profile string) string {
	if cfgPath, err := DefaultConfigPath(profile); err == nil {
		if cfg, err := LoadClientConfig(cfgPath); err == nil && strings.TrimSpace(cfg.ReceiveDir) != "" {
			return strings.TrimSpace(cfg.ReceiveDir)
		}
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Downloads", "AirBridge")
}

func (c *ClientConfig) UpsertNetwork(entry NetworkEntry) {
	if strings.TrimSpace(entry.WSURL) == "" {
		return
	}
	for i, existing := range c.Networks {
		if existing.WSURL == entry.WSURL {
			c.Networks[i] = entry
			return
		}
	}
	c.Networks = append(c.Networks, entry)
}

func LoadClientConfig(path string) (*ClientConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg ClientConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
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

func PeerCatchPath(profile string) (string, error) {
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	slug := profileSlug(profile)
	name := "peer-catch"
	if slug != "" {
		name = "peer-catch-" + slug
	}
	return filepath.Join(cfgDir, "airbridge", "catch", name), nil
}

func SaveCachedPeers(profile string, ownDeviceID string, devices []PeerSummary) error {
	path, err := PeerCatchPath(profile)
	if err != nil {
		return err
	}
	var trusted []PeerSummary
	for _, d := range devices {
		if d.ID != ownDeviceID && d.TrustState == "trusted" {
			trusted = append(trusted, d)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(trusted, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func LoadCachedPeers(profile string) []PeerSummary {
	path, err := PeerCatchPath(profile)
	if err != nil {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var peers []PeerSummary
	_ = json.Unmarshal(raw, &peers)
	return peers
}

func ResolvePeerID(profile, query string) string {
	q := strings.TrimSpace(query)
	for _, p := range LoadCachedPeers(profile) {
		if strings.EqualFold(p.ID, q) || strings.EqualFold(p.DisplayName, q) {
			return p.ID
		}
	}
	return q
}
