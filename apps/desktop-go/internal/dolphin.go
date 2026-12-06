package internal

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type PeerSummary struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Platform    string `json:"platform"`
	TrustState  string `json:"trust_state"`
}

func NotifyDesktop(title, body string) {
	if bin, err := exec.LookPath("notify-send"); err == nil {
		_ = exec.Command(bin, "-a", "AirBridge", "-i", "network-transmit-receive", title, body).Start()
	}
}

func NotifyDesktopFile(title, body, filePath string) {
	bin, err := exec.LookPath("notify-send")
	if err != nil {
		return
	}
	go func() {
		out, err := exec.Command(bin, "-a", "AirBridge", "-i", "network-transmit-receive", "--action=open=Open", title, body).Output()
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
	if slug != "" {
		desktopFile = "airbridge-send-" + slug + ".desktop"
	}
	target := filepath.Join(menuDir, desktopFile)

	var peers []PeerSummary
	for _, d := range devices {
		if d.ID != ownDeviceID && d.TrustState == "trusted" {
			peers = append(peers, d)
		}
	}

	var b strings.Builder
	b.WriteString("[Desktop Entry]\nType=Service\nMimeType=all/allfiles;\n")

	if len(peers) == 0 {
		b.WriteString("Actions=no_peers;\nX-KDE-Priority=TopLevel\n\n")
		fmt.Fprintf(&b, "[Desktop Action no_peers]\nName=AirBridge (no trusted peers online)\nIcon=network-transmit-receive\nExec=%q\n", binaryPath)
	} else {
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
			if slug != "" {
				fmt.Fprintf(&b, "[Desktop Action %s]\nName=%s\nIcon=%s\nExec=%q --profile %q --send-to %s %%F\n\n", actionIDs[i], label, icon, binaryPath, slug, p.ID)
			} else {
				fmt.Fprintf(&b, "[Desktop Action %s]\nName=%s\nIcon=%s\nExec=%q --send-to %s %%F\n\n", actionIDs[i], label, icon, binaryPath, p.ID)
			}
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
