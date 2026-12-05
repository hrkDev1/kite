package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"com.hck.kite/internal"
	"github.com/spf13/cobra"
)

type globalOpts struct {
	profile string
	name    string
	hubURL  string
	sendTo  string
}

func main() {
	if err := newRootCmd().Execute(); err != nil {
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	var opts globalOpts

	rootCmd := &cobra.Command{
		Use:           "kite-linux",
		Short:         "Kite headless Linux daemon and CLI",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.sendTo != "" {
				if len(args) == 0 {
					return fmt.Errorf("--send-to requires at least one file path")
				}
				return internal.SendViaRunningDaemonProfile(opts.profile, internal.SendCommand{
					RecipientID: opts.sendTo,
					FilePaths:   args,
				})
			}
			return runDaemon(cmd.Context(), opts, "")
		},
	}

	rootCmd.PersistentFlags().StringVar(&opts.profile, "profile", "", "Isolated profile name for running multiple peers on one host")
	rootCmd.PersistentFlags().StringVar(&opts.name, "name", "", "Display name advertised to the hub (defaults to hostname)")
	rootCmd.PersistentFlags().StringVar(&opts.hubURL, "hub", "", "Explicit hub WebSocket URL (e.g. ws://127.0.0.1:8787/ws)")
	rootCmd.Flags().StringVar(&opts.sendTo, "send-to", "", "Target recipient DeviceId UUID (shorthand for 'send')")

	rootCmd.AddCommand(
		newDaemonCmd(&opts),
		newPairCmd(&opts),
		newSendCmd(&opts),
		newWhoamiCmd(&opts),
	)

	return rootCmd
}

func newDaemonCmd(opts *globalOpts) *cobra.Command {
	return &cobra.Command{
		Use:   "daemon",
		Short: "Run the persistent background daemon (WebSocket + Dolphin menu sync + IPC)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runDaemon(cmd.Context(), *opts, "")
		},
	}
}

func newPairCmd(opts *globalOpts) *cobra.Command {
	var detach bool

	pairCmd := &cobra.Command{
		Use:   "pair <invite-token>",
		Short: "Enroll this Linux device with the Rust hub using a one-time invite token",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			token := strings.TrimSpace(args[0])
			if token == "" {
				return fmt.Errorf("invite token cannot be empty")
			}

			wsTarget, httpBase, fp, hubName, err := resolveHubWithMetadata(opts.hubURL)
			if err != nil {
				return err
			}

			cfgPath, err := internal.DefaultConfigPath(opts.profile)
			if err != nil {
				return err
			}
			_ = internal.SaveClientConfig(cfgPath, &internal.ClientConfig{
				HubName:           hubName,
				PinnedFingerprint: fp,
				FallbackWSURL:     wsTarget,
				AutoAcceptTrusted: true,
			})

			fmt.Printf("Hub resolved at %s (fingerprint=%s)\n", httpBase, fp)
			if detach {
				fmt.Println("Saved hub config; restart or start 'airbridge-desktop daemon' with --invite if not running.")
				return nil
			}
			return runDaemon(cmd.Context(), *opts, token)
		},
	}

	pairCmd.Flags().BoolVar(&detach, "save-only", false, "Persist hub endpoint without starting the foreground daemon loop")
	return pairCmd
}

func newSendCmd(opts *globalOpts) *cobra.Command {
	var recipientID string

	sendCmd := &cobra.Command{
		Use:   "send --to <device-uuid> <file> [files...]",
		Short: "Send one or more files via the running background daemon",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if strings.TrimSpace(recipientID) == "" {
				return fmt.Errorf("--to <device-uuid> is required")
			}
			return internal.SendViaRunningDaemonProfile(opts.profile, internal.SendCommand{
				RecipientID: recipientID,
				FilePaths:   args,
			})
		},
	}

	sendCmd.Flags().StringVar(&recipientID, "to", "", "Target recipient DeviceId UUID")
	_ = sendCmd.MarkFlagRequired("to")
	return sendCmd
}

func newWhoamiCmd(opts *globalOpts) *cobra.Command {
	return &cobra.Command{
		Use:   "whoami",
		Short: "Print this device's persisted UUID and Ed25519 public key",
		RunE: func(_ *cobra.Command, _ []string) error {
			idPath, err := internal.ProfileIdentityPath(opts.profile)
			if err != nil {
				return err
			}
			kp, err := internal.LoadOrCreateKeypair(idPath)
			if err != nil {
				return err
			}
			fmt.Printf("Device ID  : %s\n", kp.DeviceID)
			fmt.Printf("Public Key : %s\n", kp.PublicKeyHex())
			fmt.Printf("Key File   : %s\n", idPath)
			return nil
		},
	}
}

func runDaemon(parentCtx context.Context, opts globalOpts, initialInvite string) error {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, stop := signal.NotifyContext(parentCtx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	idPath, err := internal.ProfileIdentityPath(opts.profile)
	if err != nil {
		return err
	}
	kp, err := internal.LoadOrCreateKeypair(idPath)
	if err != nil {
		return err
	}

	binPath, err := os.Executable()
	if err != nil {
		binPath = "airbridge-desktop"
	}

	displayName := strings.TrimSpace(opts.name)
	if displayName == "" {
		displayName, _ = os.Hostname()
		if displayName == "" {
			displayName = "Linux Desktop"
		}
	}

	session := &internal.DaemonSession{
		Keypair:     kp,
		DisplayName: displayName,
		BinaryPath:  binPath,
		Profile:     opts.profile,
	}

	go func() {
		err := internal.ListenIPCProfile(ctx, opts.profile, func(callCtx context.Context, cmd internal.SendCommand) {
			for _, fp := range cmd.FilePaths {
				if err := session.QueueFileSend(callCtx, cmd.RecipientID, fp); err != nil {
					internal.NotifyDesktop("Transfer Failed", fmt.Sprintf("%s: %v", filepath.Base(fp), err))
				} else {
					internal.NotifyDesktop("Sending File", filepath.Base(fp))
				}
			}
		})
		if err != nil && ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "IPC listener error: %v\n", err)
			stop()
		}
	}()

	defer func() {
		_ = internal.SyncDolphinMenuProfile(kp.DeviceID.String(), nil, binPath, opts.profile)
	}()

	pendingInvite := strings.TrimSpace(initialInvite)
	backoff := time.Second

	for ctx.Err() == nil {
		wsTarget, httpBase, _, _, err := resolveHubWithMetadata(opts.hubURL)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Hub lookup failed (%v), retrying in %s\n", err, backoff)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, 15*time.Second)
			continue
		}

		session.HubBaseURL = httpBase
		fmt.Printf("Connecting to hub %s as %q (%s)\n", wsTarget, displayName, kp.DeviceID)

		err = session.RunLoop(ctx, wsTarget, pendingInvite)
		pendingInvite = ""
		if ctx.Err() != nil {
			return nil
		}

		fmt.Fprintf(os.Stderr, "Disconnected from hub (%v), reconnecting in %s\n", err, backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 15*time.Second)
	}

	return nil
}

func resolveHubWithMetadata(explicitWS string) (wsURL, httpBase, fingerprint, hubName string, err error) {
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

	hub, err := internal.DiscoverHubOnce("_airbridge._tcp.local.", 2*time.Second)
	if err != nil {
		return "", "", "", "", err
	}
	return hub.WSURL, hub.HTTPBaseURL, hub.Fingerprint, hub.InstanceName, nil
}
