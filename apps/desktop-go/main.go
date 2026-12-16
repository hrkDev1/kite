package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"com.hck.kite/internal"
)

type globalOpts struct {
	profile string
	name    string
	hubURL  string
	sendTo  string
	netMode string
	iface   string
}

func main() {
	if err := newRootCmd().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	var opts globalOpts

	rootCmd := &cobra.Command{
		Use:           "kite",
		Short:         "Kite headless Linux daemon and CLI",
		Args:          cobra.ArbitraryArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Preserve direct "--send-to <uuid> %F" compatibility for Dolphin .desktop entries
			if opts.sendTo != "" {
				if len(args) == 0 {
					return fmt.Errorf("--send-to requires at least one file path")
				}
				target := internal.ResolvePeerID(opts.profile, opts.sendTo)
				absFiles := make([]string, 0, len(args))
				for _, p := range args {
					norm := internal.NormalizeLocalPath(p)
					if abs, err := filepath.Abs(norm); err == nil {
						absFiles = append(absFiles, abs)
					} else {
						absFiles = append(absFiles, norm)
					}
				}
				return internal.SendViaRunningDaemonProfile(opts.profile, internal.SendCommand{
					RecipientID: target,
					FilePaths:   absFiles,
				})
			}
			if len(args) > 0 {
				return fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath())
			}

			binPath := resolveBinaryPath()
			cfg, token, err := internal.AutoPairOnStartup(cmd.Context(), opts.profile, opts.hubURL, binPath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Auto-pair/service setup warning: %v\n", err)
			} else if cfg != nil && opts.hubURL == "" {
				opts.hubURL = cfg.FallbackWSURL
			}

			if err := ensureDolphinExtension(opts.profile, binPath); err != nil {
				fmt.Fprintf(os.Stderr, "Dolphin extension setup warning: %v\n", err)
			}
			_ = internal.EnsureShellIntegration()

			if internal.IsDaemonRunningProfile(opts.profile) {
				fmt.Println("AirBridge daemon is already running.")
				return nil
			}

			return runDaemon(cmd.Context(), opts, token)
		},
	}

	rootCmd.PersistentFlags().StringVar(&opts.profile, "profile", "", "Isolated profile name for running multiple peers on one host")
	rootCmd.PersistentFlags().StringVar(&opts.name, "name", "", "Display name advertised to the hub (defaults to hostname)")
	rootCmd.PersistentFlags().StringVar(&opts.hubURL, "hub", "", "Explicit hub WebSocket URL (e.g. ws://127.0.0.1:5678/ws)")
	rootCmd.PersistentFlags().StringVar(&opts.netMode, "net-mode", "", "Interface mode: auto, lan, or tailscale")
	rootCmd.PersistentFlags().StringVar(&opts.iface, "iface", "", "Pin to a specific network interface name (e.g. wlp2s0)")
	rootCmd.Flags().StringVar(&opts.sendTo, "send-to", "", "Target recipient DeviceId UUID (shorthand for 'send')")

	rootCmd.CompletionOptions.HiddenDefaultCmd = true
	rootCmd.AddCommand(
		newDaemonCmd(&opts),
		newPairCmd(&opts),
		newNetworkCmd(&opts),
		newTailscaleCmd(&opts),
		newInterfacesCmd(),
		newConfigCmd(&opts),
		newPeersCmd(&opts),
		newFilesCmd(&opts),
		newSendCmd(&opts),
		newWhoamiCmd(&opts),
		newStatusCmd(&opts),
		newBrowseCmd(&opts),
		newPullCmd(&opts),
	)

	return rootCmd
}

func newDaemonCmd(opts *globalOpts) *cobra.Command {
	return &cobra.Command{
		Use:   "daemon",
		Short: "Run the persistent background daemon (WebSocket + Dolphin menu sync + IPC)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			_ = ensureDolphinExtension(opts.profile, resolveBinaryPath())
			return runDaemon(cmd.Context(), *opts, "")
		},
	}
}

func newPairCmd(opts *globalOpts) *cobra.Command {
	var detach bool

	pairCmd := &cobra.Command{
		Use:   "pair [invite-token]",
		Short: "Show current connection and pair/add a hub network",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var tokenArg string
			if len(args) == 1 {
				tokenArg = args[0]
			}

			cfg, token, err := internal.ShowConnectionAndPairNetwork(cmd.Context(), opts.profile, opts.hubURL, tokenArg)
			if err != nil {
				return err
			}
			if opts.hubURL == "" {
				opts.hubURL = cfg.FallbackWSURL
			}

			binPath := resolveBinaryPath()
			_ = ensureDolphinExtension(opts.profile, binPath)

			if detach {
				return nil
			}
			if internal.IsDaemonRunningProfile(opts.profile) {
				_ = internal.SendViaRunningDaemonProfile(opts.profile, internal.SendCommand{
					Action:   "reconnect",
					Passcode: token,
				})
				fmt.Println("Switched running daemon to the new network.")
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

	peerCompletions := func() ([]string, cobra.ShellCompDirective) {
		peers := internal.LoadCachedPeers(opts.profile)
		out := make([]string, 0, len(peers))
		for _, p := range peers {
			out = append(out, fmt.Sprintf("%s\t%s (%s)", p.ID, p.DisplayName, p.Platform))
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}

	sendCmd := &cobra.Command{
		Use:   "send <device-name-or-uuid> <file> [files...]",
		Short: "Send one or more files via the running background daemon",
		Args: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(recipientID) != "" {
				return cobra.MinimumNArgs(1)(cmd, args)
			}
			return cobra.MinimumNArgs(2)(cmd, args)
		},
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if strings.TrimSpace(recipientID) == "" && len(args) == 0 {
				return peerCompletions()
			}
			return nil, cobra.ShellCompDirectiveDefault
		},
		RunE: func(_ *cobra.Command, args []string) error {
			target := strings.TrimSpace(recipientID)
			files := args
			if target == "" {
				target = internal.ResolvePeerID(opts.profile, args[0])
				files = args[1:]
			} else {
				target = internal.ResolvePeerID(opts.profile, target)
			}
			absFiles := make([]string, 0, len(files))
			for _, p := range files {
				if abs, err := filepath.Abs(p); err == nil {
					absFiles = append(absFiles, abs)
				} else {
					absFiles = append(absFiles, p)
				}
			}
			return internal.SendViaRunningDaemonProfile(opts.profile, internal.SendCommand{
				RecipientID: target,
				FilePaths:   absFiles,
			})
		},
	}

	sendCmd.Flags().StringVar(&recipientID, "to", "", "Target recipient DeviceId UUID or name")
	_ = sendCmd.RegisterFlagCompletionFunc("to", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return peerCompletions()
	})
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

func newShellSetupCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "shell-setup",
		Short: "Install `send <TAB>` shell completion into ~/.bashrc and ~/.config/fish/config.fish",
		RunE: func(_ *cobra.Command, _ []string) error {
			if err := internal.EnsureShellIntegration(); err != nil {
				return err
			}
			fmt.Println("Shell integration updated. Reload your shell (e.g. `source ~/.config/fish/config.fish`).")
			return nil
		},
	}
}

func newStatusCmd(opts *globalOpts) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show device ID, daemon status, and paired hub networks",
		RunE: func(_ *cobra.Command, _ []string) error {
			return internal.PrintStatus(opts.profile)
		},
	}
}

func newNetworkCmd(opts *globalOpts) *cobra.Command {
	var createFlag bool
	var joinFlag bool
	var netName string
	var passcode string
	var saveOnly bool

	cmd := &cobra.Command{
		Use:   "network",
		Short: "Scan hubs, create a new network, or join an existing hub/subnet",
		RunE: func(cmd *cobra.Command, _ []string) error {
			var mode *bool
			if createFlag {
				v := true
				mode = &v
			} else if joinFlag {
				v := false
				mode = &v
			}
			cfg, token, err := internal.CreateOrJoinNetworkInteractive(
				cmd.Context(),
				opts.profile,
				opts.hubURL,
				netName,
				passcode,
				mode,
			)
			if err != nil {
				return err
			}
			opts.hubURL = cfg.FallbackWSURL
			_ = ensureDolphinExtension(opts.profile, resolveBinaryPath())

			if saveOnly {
				return nil
			}
			if internal.IsDaemonRunningProfile(opts.profile) {
				_ = internal.SendViaRunningDaemonProfile(opts.profile, internal.SendCommand{
					Action:   "reconnect",
					Passcode: token,
				})
				fmt.Println("Switched running daemon to the configured network.")
				return nil
			}
			return runDaemon(cmd.Context(), *opts, token)
		},
	}

	cmd.Flags().BoolVar(&createFlag, "create", false, "Create/claim a new network on the target hub")
	cmd.Flags().BoolVar(&joinFlag, "join", false, "Join an existing network")
	cmd.Flags().StringVar(&netName, "name", "", "Network name when creating")
	cmd.Flags().StringVar(&passcode, "passcode", "", "Network passcode")
	cmd.Flags().BoolVar(&saveOnly, "save-only", false, "Save config without starting foreground daemon")
	return cmd
}

func newTailscaleCmd(opts *globalOpts) *cobra.Command {
	var peerQuery string
	var passcode string
	var netName string
	var port int
	var createFlag bool
	var joinFlag bool
	var saveOnly bool

	cmd := &cobra.Command{
		Use:   "tailscale",
		Short: "Discover and connect to an AirBridge hub over Tailscale (100.x.y.z / MagicDNS)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			var mode *bool
			if createFlag {
				v := true
				mode = &v
			} else if joinFlag {
				v := false
				mode = &v
			}
			cfg, token, err := internal.ConnectTailscaleInteractive(
				cmd.Context(),
				opts.profile,
				peerQuery,
				passcode,
				netName,
				port,
				mode,
			)
			if err != nil {
				return err
			}
			opts.hubURL = cfg.FallbackWSURL
			_ = ensureDolphinExtension(opts.profile, resolveBinaryPath())

			if saveOnly {
				return nil
			}
			if internal.IsDaemonRunningProfile(opts.profile) {
				_ = internal.SendViaRunningDaemonProfile(opts.profile, internal.SendCommand{
					Action:   "reconnect",
					Passcode: token,
				})
				fmt.Println("Switched running daemon to Tailscale hub.")
				return nil
			}
			return runDaemon(cmd.Context(), *opts, token)
		},
	}

	cmd.Flags().StringVar(&peerQuery, "peer", "", "Tailscale peer hostname, MagicDNS name, or 100.x.y.z IP")
	cmd.Flags().StringVar(&passcode, "passcode", "", "Network passcode")
	cmd.Flags().StringVar(&netName, "name", "", "Network name when creating")
	cmd.Flags().IntVar(&port, "port", 5678, "Hub port on the Tailscale peer")
	cmd.Flags().BoolVar(&createFlag, "create", false, "Create/claim a new network on the Tailscale hub")
	cmd.Flags().BoolVar(&joinFlag, "join", false, "Join an existing network on the Tailscale hub")
	cmd.Flags().BoolVar(&saveOnly, "save-only", false, "Save config without starting foreground daemon")
	return cmd
}

func newInterfacesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "interfaces",
		Short: "List usable network interfaces and their detected mode (lan / tailscale)",
		RunE: func(_ *cobra.Command, _ []string) error {
			items := internal.ListIface()
			if len(items) == 0 {
				fmt.Println("No usable UP IPv4 interfaces found.")
				return nil
			}
			for _, item := range items {
				fmt.Printf("%-16s %-16s [%s]\n", item.Iface.Name, item.IPV4.String(), item.Kind)
			}
			return nil
		},
	}
}

func newConfigCmd(opts *globalOpts) *cobra.Command {
	var receiveDir string
	var netMode string
	var iface string

	cmd := &cobra.Command{
		Use:   "config",
		Short: "View or update AirBridge desktop settings (receive folder, hub, interface)",
		RunE: func(_ *cobra.Command, _ []string) error {
			cfgPath, err := internal.DefaultConfigPath(opts.profile)
			if err != nil {
				return err
			}
			cfg, err := internal.LoadClientConfig(cfgPath)
			if err != nil {
				cfg = &internal.ClientConfig{AutoAcceptTrusted: true}
			}
			updated := false
			if strings.TrimSpace(receiveDir) != "" {
				abs, absErr := filepath.Abs(strings.TrimSpace(receiveDir))
				if absErr == nil {
					cfg.ReceiveDir = abs
				} else {
					cfg.ReceiveDir = strings.TrimSpace(receiveDir)
				}
				updated = true
			}
			if strings.TrimSpace(netMode) != "" {
				cfg.InterfaceMode = strings.ToLower(strings.TrimSpace(netMode))
				updated = true
			}
			if strings.TrimSpace(iface) != "" {
				v := strings.TrimSpace(iface)
				if v == "none" || v == "auto" {
					v = ""
				}
				cfg.PinnedInterface = v
				updated = true
			}
			if updated {
				if err := internal.SaveClientConfig(cfgPath, cfg); err != nil {
					return err
				}
				fmt.Printf("Updated config (%s)\n", cfgPath)
				return nil
			}
			fmt.Printf("Config File : %s\n", cfgPath)
			fmt.Printf("Active Hub  : %s (%s)\n", cfg.HubName, cfg.FallbackWSURL)
			fmt.Printf("Receive Dir : %s\n", internal.EffectiveReceiveDir(opts.profile))
			fmt.Printf("Net Mode    : %s\n", cfg.InterfaceMode)
			fmt.Printf("Pinned Iface: %s\n", cfg.PinnedInterface)
			return nil
		},
	}

	cmd.Flags().StringVar(&receiveDir, "receive-dir", "", "Directory where received files are saved")
	cmd.Flags().StringVar(&netMode, "net-mode", "", "Interface mode: auto, lan, or tailscale")
	cmd.Flags().StringVar(&iface, "iface", "", "Pin to a specific interface name (or 'auto' to clear)")
	return cmd
}

func newPeersCmd(opts *globalOpts) *cobra.Command {
	return &cobra.Command{
		Use:   "peers",
		Short: "List paired and online trusted peers",
		RunE: func(_ *cobra.Command, _ []string) error {
			peers := internal.LoadCachedPeers(opts.profile)
			if len(peers) == 0 {
				fmt.Println("No trusted peers cached yet.")
				return nil
			}
			for _, p := range peers {
				fmt.Printf("- %s (%s)  id=%s\n", p.DisplayName, p.Platform, p.ID)
			}
			return nil
		},
	}
}

func newFilesCmd(opts *globalOpts) *cobra.Command {
	return &cobra.Command{
		Use:   "files",
		Short: "List received files in the configured receive folder",
		RunE: func(_ *cobra.Command, _ []string) error {
			dir := internal.EffectiveReceiveDir(opts.profile)
			entries, err := os.ReadDir(dir)
			if err != nil {
				fmt.Printf("Receive folder (%s): empty or not created yet\n", dir)
				return nil
			}
			fmt.Printf("Received files in %s:\n", dir)
			count := 0
			for _, e := range entries {
				if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
					continue
				}
				if info, err := e.Info(); err == nil {
					fmt.Printf("  - %s (%d bytes)\n", e.Name(), info.Size())
					count++
				}
			}
			if count == 0 {
				fmt.Println("  (no files yet)")
			}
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

	binPath := resolveBinaryPath()

	displayName := strings.TrimSpace(opts.name)
	if displayName == "" {
		displayName, _ = os.Hostname()
		if displayName == "" {
			displayName = "Linux Desktop"
		}
	}

	netMode, ifaceName := opts.netMode, opts.iface
	if cfgPath, err := internal.DefaultConfigPath(opts.profile); err == nil {
		if cfg, err := internal.LoadClientConfig(cfgPath); err == nil {
			if strings.TrimSpace(netMode) == "" {
				netMode = cfg.InterfaceMode
			}
			if strings.TrimSpace(ifaceName) == "" {
				ifaceName = cfg.PinnedInterface
			}
		}
	}
	pinned, err := internal.ResolvePinIface(netMode, ifaceName)
	if err != nil {
		return err
	}

	session := &internal.DaemonSession{
		Keypair:     kp,
		DisplayName: displayName,
		BinaryPath:  binPath,
		Profile:     opts.profile,
	}
	if pinned != nil {
		session.LocalIP = pinned.IPV4
		fmt.Printf("Pinned interface: %s (%s) [%s]\n", pinned.Iface.Name, pinned.IPV4.String(), pinned.Kind)
	}

	reconnectCh := make(chan string, 1)

	go func() {
		err := internal.ListenIPCProfile(ctx, opts.profile, func(callCtx context.Context, cmd internal.SendCommand) {
			switch cmd.Action {
			case "reconnect":
				select {
				case reconnectCh <- cmd.Passcode:
				default:
				}
				session.ForceReconnect()
				return
			case "browse":
				resp, err := session.BrowseRemoteDir(callCtx, cmd.RecipientID, cmd.Path)
				if err != nil {
					resp = internal.ListDirResponse{Error: err.Error()}
				}
				if cmd.Reply != nil {
					_ = cmd.Reply(resp)
				}
				return
			case "pull":
				if err := session.RequestRemoteFile(callCtx, cmd.RecipientID, cmd.Path); err != nil {
					internal.NotifyDesktop("Pull Failed", err.Error())
				}
				return
			}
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

	if webdavLn, webdavURL, err := internal.ListenWebDAV("127.0.0.1:47825"); err != nil {
		fmt.Fprintf(os.Stderr, "WebDAV server warning: %v\n", err)
	} else {
		session.WebDAVURL = webdavURL
		fmt.Printf("WebDAV server listening at %s\n", webdavURL)
		go func() {
			if err := internal.ServeWebDAV(ctx, webdavLn, session); err != nil {
				fmt.Fprintf(os.Stderr, "WebDAV server warning: %v\n", err)
			}
		}()
	}

	defer func() {
		_ = internal.SyncDolphinMenuProfile(kp.DeviceID.String(), nil, binPath, opts.profile)
	}()

	pendingInvite := strings.TrimSpace(initialInvite)
	backoff := time.Second

	for ctx.Err() == nil {
		select {
		case nextPass := <-reconnectCh:
			if strings.TrimSpace(nextPass) != "" {
				pendingInvite = strings.TrimSpace(nextPass)
			}
			opts.hubURL = ""
			backoff = time.Second
		default:
		}
		wsTarget, httpBase, _, _, err := resolveHubWithMetadata(opts.profile, opts.hubURL, netMode, ifaceName)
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
		case nextPass := <-reconnectCh:
			if strings.TrimSpace(nextPass) != "" {
				pendingInvite = strings.TrimSpace(nextPass)
			}
			opts.hubURL = ""
			backoff = time.Second
			continue
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 15*time.Second)
	}

	return nil
}

func resolveBinaryPath() string {
	binPath, err := os.Executable()
	if err == nil && binPath != "" && !strings.Contains(binPath, "go-build") && !strings.HasPrefix(binPath, os.TempDir()) {
		return binPath
	}
	if home, err := os.UserHomeDir(); err == nil {
		localKite := filepath.Join(home, ".local", "bin", "kite")
		if _, err := os.Stat(localKite); err == nil {
			return localKite
		}
	}
	if p, err := exec.LookPath("kite"); err == nil {
		return p
	}
	if binPath != "" {
		return binPath
	}
	return "kite"
}

func ensureDolphinExtension(profile, binaryPath string) error {
	if _, err := exec.LookPath("dolphin"); err != nil {
		return nil
	}

	idPath, err := internal.ProfileIdentityPath(profile)
	if err != nil {
		return err
	}
	kp, err := internal.LoadOrCreateKeypair(idPath)
	if err != nil {
		return err
	}

	return internal.SyncDolphinMenuProfile(kp.DeviceID.String(), nil, binaryPath, profile)
}

func resolveHubWithMetadata(profile, explicitWS, mode, ifaceName string) (wsURL, httpBase, fingerprint, hubName string, err error) {
	trimmed := strings.TrimSpace(explicitWS)
	if trimmed == "" {
		if cfgPath, err := internal.DefaultConfigPath(profile); err == nil {
			if cfg, err := internal.LoadClientConfig(cfgPath); err == nil && strings.TrimSpace(cfg.FallbackWSURL) != "" {
				trimmed = strings.TrimSpace(cfg.FallbackWSURL)
			}
		}
	}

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

	hub, err := internal.DiscoverHubOnce("_airbridge._tcp.local.", 2*time.Second, mode, ifaceName)
	if err != nil {
		return "", "", "", "", err
	}
	return hub.WSURL, hub.HTTPBaseURL, hub.Fingerprint, hub.InstanceName, nil
}

func newBrowseCmd(opts *globalOpts) *cobra.Command {
	return &cobra.Command{
		Use:   "browse <device-name-or-uuid> [path]",
		Short: "List files and folders on a connected trusted peer",
		Args:  cobra.RangeArgs(1, 2),
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) == 0 {
				peers := internal.LoadCachedPeers(opts.profile)
				out := make([]string, 0, len(peers))
				for _, p := range peers {
					out = append(out, fmt.Sprintf("%s\t%s (%s)", p.ID, p.DisplayName, p.Platform))
				}
				return out, cobra.ShellCompDirectiveNoFileComp
			}
			return nil, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(_ *cobra.Command, args []string) error {
			target := internal.ResolvePeerID(opts.profile, args[0])
			relPath := ""
			if len(args) == 2 {
				relPath = args[1]
			}
			var resp internal.ListDirResponse
			if err := internal.CallDaemonProfile(opts.profile, internal.SendCommand{
				Action:      "browse",
				RecipientID: target,
				Path:        relPath,
			}, &resp); err != nil {
				return err
			}
			if resp.Error != "" {
				return fmt.Errorf("remote error: %s", resp.Error)
			}
			fmt.Printf("/%s\n", resp.Path)
			for _, e := range resp.Entries {
				if e.IsDir {
					fmt.Printf("  [DIR]  %s/\n", e.Name)
				} else {
					fmt.Printf("  [FILE] %s (%d bytes)\n", e.Name, e.ByteSize)
				}
			}
			return nil
		},
	}
}

func newPullCmd(opts *globalOpts) *cobra.Command {
	return &cobra.Command{
		Use:   "pull <device-name-or-uuid> <remote-path>",
		Short: "Download a file from a connected trusted peer",
		Args:  cobra.ExactArgs(2),
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) == 0 {
				peers := internal.LoadCachedPeers(opts.profile)
				out := make([]string, 0, len(peers))
				for _, p := range peers {
					out = append(out, fmt.Sprintf("%s\t%s (%s)", p.ID, p.DisplayName, p.Platform))
				}
				return out, cobra.ShellCompDirectiveNoFileComp
			}
			return nil, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(_ *cobra.Command, args []string) error {
			target := internal.ResolvePeerID(opts.profile, args[0])
			if err := internal.SendViaRunningDaemonProfile(opts.profile, internal.SendCommand{
				Action:      "pull",
				RecipientID: target,
				Path:        args[1],
			}); err != nil {
				return err
			}
			fmt.Printf("Requested %s (transfer will auto-save to %s)\n", args[1], internal.EffectiveReceiveDir(opts.profile))
			return nil
		},
	}
}
