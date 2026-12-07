package internal

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// EnsureUserService writes, enables, and starts a systemd --user unit for the daemon.
// Skips unit creation when invoked via `go run` (temporary build binary).
func EnsureUserService(binaryPath, profile, hubWS string) error {
	if strings.Contains(binaryPath, "go-build") || strings.HasPrefix(binaryPath, os.TempDir()) {
		return fmt.Errorf("skipping systemd unit for temporary 'go run' binary (%s); build a persistent binary first", binaryPath)
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		return fmt.Errorf("systemctl not found: %w", err)
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}

	slug := profileSlug(profile)
	unitName := "airbridge-desktop.service"
	if slug != "" {
		unitName = "airbridge-desktop-" + slug + ".service"
	}

	unitDir := filepath.Join(home, ".config", "systemd", "user")
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		return err
	}

	var execArgs []string
	if slug != "" {
		execArgs = append(execArgs, "--profile", slug)
	}
	if strings.TrimSpace(hubWS) != "" {
		execArgs = append(execArgs, "--hub", strings.TrimSpace(hubWS))
	}
	execArgs = append(execArgs, "daemon")

	unit := fmt.Sprintf(`[Unit]
Description=AirBridge Desktop Daemon (%s)
After=network-online.target

[Service]
ExecStart=%q %s
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
`, unitName, binaryPath, strings.Join(execArgs, " "))

	unitPath := filepath.Join(unitDir, unitName)
	if err := os.WriteFile(unitPath, []byte(unit), 0o644); err != nil {
		return err
	}

	if out, err := exec.Command("systemctl", "--user", "daemon-reload").CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command("systemctl", "--user", "enable", "--now", unitName).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl enable --now %s: %w (%s)", unitName, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// AutoPairOnStartup discovers (or uses explicitWS) on first run, requests a local
// invite token, saves ClientConfig, and ensures the background user service is running.
func AutoPairOnStartup(ctx context.Context, profile, explicitWS, binaryPath string) (*ClientConfig, string, error) {
	cfgPath, err := DefaultConfigPath(profile)
	if err != nil {
		return nil, "", err
	}

	if existing, err := LoadClientConfig(cfgPath); err == nil && existing.FallbackWSURL != "" {
		_ = EnsureUserService(binaryPath, profile, existing.FallbackWSURL)
		return existing, "", nil
	}

	wsURL, httpBase, fp, hubName, err := resolveHubTarget(explicitWS)
	if err != nil {
		return nil, "", err
	}

	token, err := RequestToken(ctx, httpBase)
	if err != nil {
		return nil, "", err
	}

	cfg := &ClientConfig{
		HubName:           hubName,
		PinnedFingerprint: fp,
		FallbackWSURL:     wsURL,
		AutoAcceptTrusted: true,
	}
	cfg.UpsertNetwork(NetworkEntry{
		HubName:           hubName,
		WSURL:             wsURL,
		PinnedFingerprint: fp,
	})
	if err := SaveClientConfig(cfgPath, cfg); err != nil {
		return nil, "", err
	}

	if err := EnsureUserService(binaryPath, profile, wsURL); err != nil {
		return cfg, token, err
	}
	return cfg, token, nil
}

// ShowConnectionAndPairNetwork displays the active/saved connections and pairs
// with an additional hub network (auto-requesting an invite if inviteToken is empty).
func ShowConnectionAndPairNetwork(ctx context.Context, profile, newHubWS, inviteToken string) (*ClientConfig, string, error) {
	cfgPath, err := DefaultConfigPath(profile)
	if err != nil {
		return nil, "", err
	}

	var next *ClientConfig
	if current, err := LoadClientConfig(cfgPath); err == nil {
		fmt.Printf("Current connection: hub=%q ws=%s fingerprint=%s\n",
			current.HubName, current.FallbackWSURL, current.PinnedFingerprint)
		if len(current.Networks) > 0 {
			fmt.Println("Saved networks:")
			for i, n := range current.Networks {
				fmt.Printf("  %d. %s (%s)\n", i+1, n.HubName, n.WSURL)
			}
		}
		next = current
	} else {
		fmt.Println("Current connection: none")
		next = &ClientConfig{AutoAcceptTrusted: true}
	}

	wsURL, httpBase, fp, hubName, err := resolveHubTarget(newHubWS)
	if err != nil {
		return nil, "", err
	}

	token := strings.TrimSpace(inviteToken)
	if token == "" {
		token, err = RequestToken(ctx, httpBase)
		if err != nil {
			return nil, "", err
		}
	}

	next.HubName = hubName
	next.PinnedFingerprint = fp
	next.FallbackWSURL = wsURL
	next.AutoAcceptTrusted = true
	next.UpsertNetwork(NetworkEntry{
		HubName:           hubName,
		WSURL:             wsURL,
		PinnedFingerprint: fp,
	})

	if err := SaveClientConfig(cfgPath, next); err != nil {
		return nil, "", err
	}

	fmt.Printf("Added/paired network: hub=%q ws=%s (total networks: %d)\n",
		next.HubName, next.FallbackWSURL, len(next.Networks))
	return next, token, nil
}

// PrintStatus prints the local identity, daemon IPC status, and saved networks.
func PrintStatus(profile string) error {
	idPath, err := ProfileIdentityPath(profile)
	if err != nil {
		return err
	}
	kp, err := LoadOrCreateKeypair(idPath)
	if err != nil {
		return err
	}

	running := IsDaemonRunningProfile(profile)
	fmt.Printf("Device ID : %s\n", kp.DeviceID)
	fmt.Printf("Daemon    : %v (socket: %s)\n", running, SocketPathProfile(profile))
	if tsIP := DetectTailscaleIP(); tsIP != "" {
		fmt.Printf("Tailscale : %s\n", tsIP)
	}

	cfgPath, err := DefaultConfigPath(profile)
	if err != nil {
		return err
	}
	cfg, err := LoadClientConfig(cfgPath)
	if err != nil {
		fmt.Println("Hub       : not paired yet")
		return nil
	}

	fmt.Printf("Active Hub: %s (%s)\n", cfg.HubName, cfg.FallbackWSURL)
	fmt.Printf("ReceiveDir: %s\n", EffectiveReceiveDir(profile))
	if len(cfg.Networks) > 0 {
		fmt.Println("Networks  :")
		for i, n := range cfg.Networks {
			fmt.Printf("  %d. %s (%s)\n", i+1, n.HubName, n.WSURL)
		}
	}
	return nil
}

// CreateOrJoinNetworkInteractive lets the user scan/pick a hub or enter a subnet IP,
// then create a new network (name + passcode) or join an existing one.
func CreateOrJoinNetworkInteractive(
	ctx context.Context,
	profile, explicitWS, networkName, passcode string,
	createNew *bool,
) (*ClientConfig, string, error) {
	cfgPath, err := DefaultConfigPath(profile)
	if err != nil {
		return nil, "", err
	}
	cfg, err := LoadClientConfig(cfgPath)
	if err != nil {
		cfg = &ClientConfig{AutoAcceptTrusted: true}
	}

	wsURL := strings.TrimSpace(explicitWS)
	var httpBase, fp, hubName string

	if wsURL == "" {
		fmt.Println("Scanning LAN for available AirBridge hubs...")
		scanned, _ := ScanAvailableHubs(ctx, 2500*time.Millisecond)
		for i, item := range scanned {
			state := "New"
			if item.Claimed {
				state = "Join"
			}
			fmt.Printf("  [%d] %s (%s) [%s]\n", i+1, item.NetworkName, item.Hub.HTTPBaseURL, state)
		}
		for i, saved := range cfg.Networks {
			fmt.Printf("  [S%d] Saved: %s (%s)\n", i+1, saved.HubName, saved.WSURL)
		}

		reader := bufio.NewReader(os.Stdin)
		fmt.Print("Select hub number (e.g. 1, S1) or enter Hub IP/URL (e.g. 192.168.1.50:5678): ")
		choice, _ := reader.ReadString('\n')
		choice = strings.TrimSpace(choice)

		if idx, convErr := strconv.Atoi(choice); convErr == nil && idx >= 1 && idx <= len(scanned) {
			picked := scanned[idx-1]
			wsURL = picked.Hub.WSURL
			httpBase = picked.Hub.HTTPBaseURL
			fp = picked.Hub.Fingerprint
			hubName = picked.NetworkName
			if createNew == nil {
				v := !picked.Claimed
				createNew = &v
			}
		} else if strings.HasPrefix(strings.ToUpper(choice), "S") {
			if idx, convErr := strconv.Atoi(choice[1:]); convErr == nil && idx >= 1 && idx <= len(cfg.Networks) {
				picked := cfg.Networks[idx-1]
				wsURL = picked.WSURL
				fp = picked.PinnedFingerprint
				hubName = picked.HubName
			}
		} else if choice != "" {
			wsURL = normalizeManualWS(choice)
		} else if len(scanned) > 0 {
			picked := scanned[0]
			wsURL = picked.Hub.WSURL
			httpBase = picked.Hub.HTTPBaseURL
			fp = picked.Hub.Fingerprint
			hubName = picked.NetworkName
		}
	} else {
		wsURL = normalizeManualWS(wsURL)
	}

	if wsURL == "" {
		return nil, "", fmt.Errorf("no hub selected or discovered")
	}
	if httpBase == "" {
		_, httpBase, _, _, _ = resolveHubTarget(wsURL)
	}

	isCreate := false
	if createNew != nil {
		isCreate = *createNew
	} else {
		reader := bufio.NewReader(os.Stdin)
		fmt.Print("Create new network or Join existing? [c/J]: ")
		ans, _ := reader.ReadString('\n')
		isCreate = strings.HasPrefix(strings.ToLower(strings.TrimSpace(ans)), "c")
	}

	reader := bufio.NewReader(os.Stdin)
	if isCreate {
		if strings.TrimSpace(networkName) == "" {
			fmt.Print("Network Name (e.g. Home Subnet): ")
			networkName, _ = reader.ReadString('\n')
			networkName = strings.TrimSpace(networkName)
		}
		if networkName == "" {
			networkName = "AirBridge Network"
		}
		if strings.TrimSpace(passcode) == "" {
			fmt.Print("Create Network Passcode: ")
			passcode, _ = reader.ReadString('\n')
			passcode = strings.TrimSpace(passcode)
		}
		if passcode == "" {
			return nil, "", fmt.Errorf("passcode cannot be empty")
		}
		if err := SetupHubNetwork(ctx, httpBase, networkName, passcode); err != nil {
			return nil, "", err
		}
		hubName = networkName
	} else {
		if remoteName, _, err := FetchHubNetworkStatus(ctx, httpBase); err == nil && remoteName != "" {
			hubName = remoteName
		}
		if hubName == "" {
			hubName = httpBase
		}
		if strings.TrimSpace(passcode) == "" {
			fmt.Printf("Enter passcode for %q (leave empty for local invite): ", hubName)
			passcode, _ = reader.ReadString('\n')
			passcode = strings.TrimSpace(passcode)
		}
		if passcode == "" {
			passcode, err = RequestToken(ctx, httpBase)
			if err != nil {
				return nil, "", err
			}
		}
	}

	cfg.HubName = hubName
	cfg.PinnedFingerprint = fp
	cfg.FallbackWSURL = wsURL
	cfg.AutoAcceptTrusted = true
	cfg.UpsertNetwork(NetworkEntry{
		HubName:           hubName,
		WSURL:             wsURL,
		PinnedFingerprint: fp,
	})
	if err := SaveClientConfig(cfgPath, cfg); err != nil {
		return nil, "", err
	}

	fmt.Printf("Configured network %q (%s)\n", cfg.HubName, cfg.FallbackWSURL)
	return cfg, passcode, nil
}

func normalizeManualWS(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if !strings.HasPrefix(trimmed, "ws://") && !strings.HasPrefix(trimmed, "wss://") {
		trimmed = strings.TrimPrefix(trimmed, "http://")
		trimmed = strings.TrimPrefix(trimmed, "https://")
		if !strings.Contains(trimmed, ":") {
			trimmed += ":5678"
		}
		trimmed = "ws://" + strings.TrimSuffix(trimmed, "/") + "/ws"
	}
	if !strings.HasSuffix(trimmed, "/ws") && !strings.Contains(strings.TrimPrefix(trimmed, "ws://"), "/") {
		trimmed = strings.TrimRight(trimmed, "/") + "/ws"
	}
	return trimmed
}

func resolveHubTarget(explicitWS string) (wsURL, httpBase, fingerprint, hubName string, err error) {
	trimmed := strings.TrimSpace(explicitWS)
	if trimmed != "" {
		httpBase = trimmed
		switch {
		case strings.HasPrefix(httpBase, "ws://"):
			httpBase = "http://" + strings.TrimPrefix(httpBase, "ws://")
		case strings.HasPrefix(httpBase, "wss://"):
			httpBase = "https://" + strings.TrimPrefix(httpBase, "wss://")
		}
		httpBase = strings.TrimSuffix(httpBase, "/ws")
		return trimmed, httpBase, "", "Explicit Hub", nil
	}

	hub, err := DiscoverHubOnce("_airbridge._tcp.local.", 2*time.Second)
	if err != nil {
		return "", "", "", "", err
	}
	return hub.WSURL, hub.HTTPBaseURL, hub.Fingerprint, hub.InstanceName, nil
}
