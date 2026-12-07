package internal

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

type TailscaleHubCandidate struct {
	HostName    string
	DNSName     string
	IP          string
	OS          string
	Online      bool
	HubActive   bool
	NetworkName string
	Claimed     bool
}

// DetectTailscaleIP returns the local 100.64.0.0/10 Tailscale IPv4 address if present.
func DetectTailscaleIP() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if v4 := ipNet.IP.To4(); v4 != nil && cgnat.Contains(v4) {
				return v4.String()
			}
		}
	}
	return ""
}

// DiscoverTailscaleHubs queries `tailscale status --json` and probes online peers on port 5678
// (or custom port) to find active AirBridge hubs over Tailscale.
func DiscoverTailscaleHubs(ctx context.Context, port int) ([]TailscaleHubCandidate, error) {
	if port <= 0 {
		port = 5678
	}
	bin, err := exec.LookPath("tailscale")
	if err != nil {
		return nil, fmt.Errorf("tailscale CLI not found in PATH")
	}

	cmdCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cmdCtx, bin, "status", "--json").Output()
	if err != nil {
		return nil, fmt.Errorf("tailscale status failed (is tailscaled running?): %w", err)
	}

	var raw struct {
		Self *struct {
			HostName     string   `json:"HostName"`
			DNSName      string   `json:"DNSName"`
			TailscaleIPs []string `json:"TailscaleIPs"`
		} `json:"Self"`
		Peer map[string]struct {
			HostName     string   `json:"HostName"`
			DNSName      string   `json:"DNSName"`
			OS           string   `json:"OS"`
			Online       bool     `json:"Online"`
			TailscaleIPs []string `json:"TailscaleIPs"`
		} `json:"Peer"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, err
	}

	var candidates []TailscaleHubCandidate
	for _, p := range raw.Peer {
		var v4 string
		for _, ipStr := range p.TailscaleIPs {
			if ip := net.ParseIP(ipStr); ip != nil && ip.To4() != nil {
				v4 = ipStr
				break
			}
		}
		if v4 == "" {
			continue
		}
		candidates = append(candidates, TailscaleHubCandidate{
			HostName: p.HostName,
			DNSName:  strings.TrimSuffix(p.DNSName, "."),
			IP:       v4,
			OS:       p.OS,
			Online:   p.Online,
		})
	}

	// Probe online Tailscale peers in parallel for AirBridge hub /network endpoint
	client := &http.Client{Timeout: 1200 * time.Millisecond}
	var wg sync.WaitGroup
	for i := range candidates {
		if !candidates[i].Online {
			continue
		}
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			url := fmt.Sprintf("http://%s:%d/network", candidates[idx].IP, port)
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if err != nil {
				return
			}
			resp, err := client.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var netResp struct {
					NetworkName string `json:"network_name"`
					Claimed     bool   `json:"claimed"`
				}
				if json.NewDecoder(resp.Body).Decode(&netResp) == nil {
					candidates[idx].HubActive = true
					candidates[idx].NetworkName = netResp.NetworkName
					candidates[idx].Claimed = netResp.Claimed
				}
			}
		}(i)
	}
	wg.Wait()
	return candidates, nil
}

// ConnectTailscaleInteractive scans Tailscale peers for AirBridge hubs (or accepts
// a peer name / IP) and configures desktop-go to connect over Tailscale.
func ConnectTailscaleInteractive(
	ctx context.Context,
	profile, peerQuery, passcode, networkName string,
	port int,
	createFlag *bool,
) (*ClientConfig, string, error) {
	if port <= 0 {
		port = 5678
	}
	if tsIP := DetectTailscaleIP(); tsIP != "" {
		fmt.Printf("Local Tailscale IP: %s\n", tsIP)
	}

	peers, err := DiscoverTailscaleHubs(ctx, port)
	if err != nil && strings.TrimSpace(peerQuery) == "" {
		return nil, "", err
	}

	var targetHost string
	var detectedClaimed *bool
	var detectedNetName string

	q := strings.TrimSpace(peerQuery)
	if q == "" {
		fmt.Println("Tailscale peers:")
		for i, p := range peers {
			status := "offline"
			if p.Online {
				status = "online"
			}
			hubTag := ""
			if p.HubActive {
				mode := "New"
				if p.Claimed {
					mode = "Join"
				}
				hubTag = fmt.Sprintf("  [AirBridge Hub: %q (%s)]", p.NetworkName, mode)
			}
			fmt.Printf("  [%d] %-16s %-15s (%s, %s)%s\n", i+1, p.HostName, p.IP, p.OS, status, hubTag)
		}
		fmt.Print("Select peer number or enter Tailscale IP / MagicDNS host: ")
		reader := bufio.NewReader(os.Stdin)
		choice, _ := reader.ReadString('\n')
		choice = strings.TrimSpace(choice)
		if idx, convErr := strconv.Atoi(choice); convErr == nil && idx >= 1 && idx <= len(peers) {
			picked := peers[idx-1]
			targetHost = picked.IP
			if picked.HubActive {
				c := picked.Claimed
				detectedClaimed = &c
				detectedNetName = picked.NetworkName
			}
		} else {
			targetHost = choice
		}
	} else {
		for _, p := range peers {
			if strings.EqualFold(p.HostName, q) || strings.EqualFold(p.DNSName, q) || p.IP == q {
				targetHost = p.IP
				if p.HubActive {
					c := p.Claimed
					detectedClaimed = &c
					detectedNetName = p.NetworkName
				}
				break
			}
		}
		if targetHost == "" {
			targetHost = q
		}
	}

	if targetHost == "" {
		return nil, "", fmt.Errorf("no Tailscale host selected")
	}

	wsURL := normalizeManualWS(fmt.Sprintf("%s:%d", targetHost, port))
	if createFlag == nil && detectedClaimed != nil {
		v := !*detectedClaimed
		createFlag = &v
	}
	if strings.TrimSpace(networkName) == "" && detectedNetName != "" {
		networkName = detectedNetName
	}
	return CreateOrJoinNetworkInteractive(ctx, profile, wsURL, networkName, passcode, createFlag)
}
