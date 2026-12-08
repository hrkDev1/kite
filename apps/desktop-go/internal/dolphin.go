package internal

import (
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

//go:embed kite-icon.png
var kiteIconPNG []byte

type PeerSummary struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Platform    string `json:"platform"`
	TrustState  string `json:"trust_state"`
}

func ensureKiteIcon() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "network-transmit-receive"
	}
	iconPath := filepath.Join(home, ".local", "share", "icons", "hicolor", "256x256", "apps", "kite.png")
	if info, err := os.Stat(iconPath); err == nil && info.Size() == int64(len(kiteIconPNG)) {
		return iconPath
	}
	if err := os.MkdirAll(filepath.Dir(iconPath), 0o755); err != nil {
		return "network-transmit-receive"
	}
	if err := os.WriteFile(iconPath, kiteIconPNG, 0o644); err != nil {
		return "network-transmit-receive"
	}
	return iconPath
}

func NotifyDesktop(title, body string) {
	if bin, err := exec.LookPath("notify-send"); err == nil {
		_ = exec.Command(bin, "-a", "Kite", "-i", ensureKiteIcon(), title, body).Start()
	}
}

func NotifyDesktopFile(title, body, filePath string) {
	bin, err := exec.LookPath("notify-send")
	if err != nil {
		return
	}
	icon := ensureKiteIcon()
	go func() {
		out, err := exec.Command(bin, "-a", "Kite", "-i", icon, "--action=open=Open", title, body).Output()
		if err == nil && strings.TrimSpace(string(out)) == "open" && filePath != "" {
			if opener, err := exec.LookPath("xdg-open"); err == nil {
				_ = exec.Command(opener, filePath).Start()
			}
		}
	}()
}

func SyncDolphinMenu(ownDeviceID string, devices []PeerSummary, binaryPath string) error {
	return SyncDolphinMenuProfile(ownDeviceID, devices, binaryPath, "")
}

func SyncDolphinMenuProfile(ownDeviceID string, devices []PeerSummary, binaryPath string, profile string) error {
	return SyncDolphinMenuProfileWithWebDAV(ownDeviceID, devices, binaryPath, profile, "webdav://127.0.0.1:47825/")
}

func SyncDolphinMenuProfileWithWebDAV(ownDeviceID string, devices []PeerSummary, binaryPath string, profile string, webdavURL string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}

	menuDir := filepath.Join(home, ".local", "share", "kio", "servicemenus")
	if err := os.MkdirAll(menuDir, 0o755); err != nil {
		return err
	}
	slug := profileSlug(profile)
	desktopFile := "airbridge-send.desktop"
	remoteFile := "kite-devices.desktop"
	remoteName := "Kite Devices"
	if slug != "" {
		desktopFile = "airbridge-send-" + slug + ".desktop"
		remoteFile = "kite-devices-" + slug + ".desktop"
		remoteName = "Kite Devices (" + slug + ")"
	}
	target := filepath.Join(menuDir, desktopFile)

	var peers []PeerSummary
	for _, d := range devices {
		if d.ID != ownDeviceID && d.TrustState == "trusted" {
			peers = append(peers, d)
		}
	}

	if len(peers) == 0 {
		_ = os.Remove(target)
		_ = os.Remove(filepath.Join(home, ".local", "share", "remoteview", remoteFile))
		if bin, err := exec.LookPath("kbuildsycoca6"); err == nil {
			_ = exec.Command(bin).Start()
		} else if bin, err := exec.LookPath("kbuildsycoca5"); err == nil {
			_ = exec.Command(bin).Start()
		}
		return nil
	}

	if strings.TrimSpace(webdavURL) == "" {
		webdavURL = "webdav://127.0.0.1:47825/"
	}
	remoteDir := filepath.Join(home, ".local", "share", "remoteview")
	if os.MkdirAll(remoteDir, 0o755) == nil {
		remoteEntry := fmt.Sprintf("[Desktop Entry]\nName=%s\nIcon=folder-remote\nType=Link\nURL=%s\n", remoteName, webdavURL)
		_ = os.WriteFile(filepath.Join(remoteDir, remoteFile), []byte(remoteEntry), 0o644)
	}

	var b strings.Builder
	b.WriteString("[Desktop Entry]\nType=Service\nMimeType=all/allfiles;\n")

	actionIDs := make([]string, 0, len(peers))
	for _, p := range peers {
		actionIDs = append(actionIDs, "send_"+strings.ReplaceAll(p.ID, "-", ""))
	}

	fmt.Fprintf(&b, "Actions=%s;\nX-KDE-Priority=TopLevel\n", strings.Join(actionIDs, ";"))
	if len(peers) > 1 {
		b.WriteString("X-KDE-Submenu=Send via AirBridge\n")
	}
	b.WriteString("\n")

	for i, p := range peers {
		safeName := strings.NewReplacer("\n", " ", "\r", " ", "[", " ", "]", " ", "'", " ").Replace(p.DisplayName)
		label := safeName
		if len(peers) == 1 {
			label = fmt.Sprintf("Send to '%s' via kite", safeName)
		}
		icon := "network-transmit-receive"
		switch p.Platform {
		case "android":
			icon = "smartphone"
		case "desktop":
			icon = "computer"
		}
		execBin := binaryPath
		if strings.ContainsAny(execBin, " \t") {
			execBin = fmt.Sprintf("%q", execBin)
		}
		if slug != "" {
			fmt.Fprintf(&b, "[Desktop Action %s]\nName=%s\nIcon=%s\nExec=%s --profile %q --send-to %s %%F\n\n", actionIDs[i], label, icon, execBin, slug, p.ID)
		} else {
			fmt.Fprintf(&b, "[Desktop Action %s]\nName=%s\nIcon=%s\nExec=%s --send-to %s %%F\n\n", actionIDs[i], label, icon, execBin, p.ID)
		}
	}

	tmp := filepath.Join(menuDir, ".kite.desktop.tmp")
	if err := os.WriteFile(tmp, []byte(b.String()), 0o755); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		return err
	}

	if bin, err := exec.LookPath("kbuildsycoca6"); err == nil {
		_ = exec.Command(bin).Start()
	} else if bin, err := exec.LookPath("kbuildsycoca5"); err == nil {
		_ = exec.Command(bin).Start()
	}
	return nil
}
