package internal

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type inviteResponse struct {
	InviteToken string `json:"invite_token"`
	PairingURI  string `json:"pairing_uri"`
}

func RequestToken(ctx context.Context, base string) (string, error) {

	url := strings.TrimRight(base, "/") + "/invites"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		return "", err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("request invite from %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("POST %s returned status %s", url, resp.Status)
	}

	var out inviteResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("decode invite response: %w", err)
	}
	if strings.TrimSpace(out.InviteToken) == "" {
		return "", fmt.Errorf("hub returned empty invite_token")
	}
	return out.InviteToken, nil
}

func SetupHubNetwork(ctx context.Context, httpBase, networkName, passcode string) error {
	payload, err := json.Marshal(map[string]string{
		"network_name": strings.TrimSpace(networkName),
		"passcode":     strings.TrimSpace(passcode),
	})
	if err != nil {
		return err
	}

	url := strings.TrimRight(httpBase, "/") + "/network/setup"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("POST %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("hub already has a network configured (use Join and enter its passcode)")
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("POST %s returned status %s", url, resp.Status)
	}
	return nil
}

func FetchHubNetworkStatus(ctx context.Context, httpBase string) (string, bool, error) {
	url := strings.TrimRight(httpBase, "/") + "/network"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", false, err
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", false, fmt.Errorf("GET %s returned %s", url, resp.Status)
	}
	var out struct {
		NetworkName string `json:"network_name"`
		Claimed     bool   `json:"claimed"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", false, err
	}
	return out.NetworkName, out.Claimed, nil
}
