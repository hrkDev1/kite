package internal

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type SendCommand struct {
	Action      string          `json:"action,omitempty"`
	RecipientID string          `json:"recipient_id"`
	FilePaths   []string        `json:"file_paths"`
	Passcode    string          `json:"passcode,omitempty"`
	Path        string          `json:"path"`
	Reply       func(any) error `json:"-"`
}

func SocketPath() string {
	return SocketPathProfile("")
}

func SocketPathProfile(profile string) string {
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		runtimeDir = os.TempDir()
	}
	slug := profileSlug(profile)
	name := "airbridge-desktop.sock"
	if slug != "" {
		name = "airbridge-desktop-" + slug + ".sock"
	}
	return filepath.Join(runtimeDir, name)
}

func SendViaRunningDaemon(cmd SendCommand) error {
	return SendViaRunningDaemonProfile("", cmd)
}

func CallDaemonProfile(profile string, cmd SendCommand, out any) error {
	conn, err := net.Dial("unix", SocketPathProfile(profile))
	if err != nil {
		return fmt.Errorf("airbridge daemon not running: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	if err := json.NewEncoder(conn).Encode(cmd); err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(conn).Decode(out)
}

func SendViaRunningDaemonProfile(profile string, cmd SendCommand) error {
	conn, err := net.Dial("unix", SocketPathProfile(profile))
	if err != nil {
		return fmt.Errorf("airbridge daemon not running: %w", err)
	}
	defer conn.Close()
	return json.NewEncoder(conn).Encode(cmd)
}

func IsDaemonRunningProfile(profile string) bool {
	conn, err := net.Dial("unix", SocketPathProfile(profile))
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func ListenIPC(ctx context.Context, onSend func(ctx context.Context, cmd SendCommand)) error {
	return ListenIPCProfile(ctx, "", onSend)
}

func ListenIPCProfile(ctx context.Context, profile string, onSend func(ctx context.Context, cmd SendCommand)) error {
	sockPath := SocketPathProfile(profile)
	if probe, err := net.Dial("unix", sockPath); err == nil {
		_ = probe.Close()
		return errors.New("airbridge-desktop daemon is already running")
	}
	_ = os.Remove(sockPath)

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return err
	}
	_ = os.Chmod(sockPath, 0o600)

	go func() {
		<-ctx.Done()
		_ = ln.Close()
		_ = os.Remove(sockPath)
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			continue
		}
		go func(c net.Conn) {
			defer c.Close()
			scanner := bufio.NewScanner(c)
			if !scanner.Scan() {
				return
			}
			var cmd SendCommand
			if err := json.Unmarshal(scanner.Bytes(), &cmd); err != nil {
				return
			}
			if cmd.Action != "reconnect" && cmd.RecipientID == "" {
				return
			}
			for i, p := range cmd.FilePaths {
				cmd.FilePaths[i] = NormalizeLocalPath(p)
			}
			cmd.Reply = func(v any) error {
				return json.NewEncoder(c).Encode(v)
			}
			onSend(ctx, cmd)
		}(conn)
	}
}

func NormalizeLocalPath(raw string) string {
	if strings.HasPrefix(raw, "file://") {
		if parsed, err := url.Parse(raw); err == nil && parsed.Path != "" {
			return parsed.Path
		}
	}
	return raw
}
