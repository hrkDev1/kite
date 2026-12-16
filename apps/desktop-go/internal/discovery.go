package internal

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/grandcat/zeroconf"
)

type DiscoveredHub struct {
	InstanceName string
	WSURL        string
	HTTPBaseURL  string
	Fingerprint  string
}

func DiscoverHubOnce(serviceType string, timeout time.Duration, mode, ifaceName string) (*DiscoveredHub, error) {
	pinned, err := ResolvePinIface(mode, ifaceName)
	if err != nil {
		return nil, err
	}
	var resolverOpts []zeroconf.ClientOption
	if pinned != nil {
		resolverOpts = append(resolverOpts, zeroconf.SelectIfaces([]net.Interface{pinned.Iface}))
	}
	resolver, err := zeroconf.NewResolver(resolverOpts...)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	entries := make(chan *zeroconf.ServiceEntry)
	foundCh := make(chan *DiscoveredHub, 1)

	go func() {
		for entry := range entries {
			hostIP := pickEntryIPv4(entry.AddrIPv4, mode)
			if hostIP == nil {
				continue
			}

			wsPath, fp := "/ws", ""
			for _, txt := range entry.Text {
				if v, ok := strings.CutPrefix(txt, "ws="); ok {
					wsPath = v
				} else if v, ok := strings.CutPrefix(txt, "fp="); ok {
					fp = v
				}
			}

			hostPort := net.JoinHostPort(hostIP.String(), fmt.Sprintf("%d", entry.Port))
			select {
			case foundCh <- &DiscoveredHub{
				InstanceName: entry.Instance,
				WSURL:        "ws://" + hostPort + wsPath,
				HTTPBaseURL:  "http://" + hostPort,
				Fingerprint:  fp,
			}:
				cancel()
			default:
			}
		}
	}()

	svc := strings.TrimSuffix(strings.TrimSuffix(serviceType, ".local."), ".")
	if err := resolver.Browse(ctx, svc, "local.", entries); err != nil {
		return nil, err
	}
	<-ctx.Done()

	select {
	case hub := <-foundCh:
		return hub, nil
	default:
		return nil, fmt.Errorf("no %s hub responded within %s", serviceType, timeout)
	}
}

func pickEntryIPv4(addrs []net.IP, mode string) net.IP {
	mode = strings.ToLower(strings.TrimSpace(mode))
	for _, ip := range addrs {
		v4 := ip.To4()
		if v4 == nil || v4.IsLoopback() {
			continue
		}
		if mode == "tailscale" && !cgnatNet.Contains(v4) {
			continue
		}
		if mode == "lan" && cgnatNet.Contains(v4) {
			continue
		}
		return v4
	}
	return nil
}

type AvailableHubInfo struct {
	Hub         *DiscoveredHub
	NetworkName string
	Claimed     bool
}

func DiscoverAllHubs(serviceType string, timeout time.Duration, mode string) ([]*DiscoveredHub, error) {
	resolver, err := zeroconf.NewResolver(nil)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	entries := make(chan *zeroconf.ServiceEntry)
	var mu sync.Mutex
	byURL := make(map[string]*DiscoveredHub)

	go func() {
		for entry := range entries {
			hostIP := pickEntryIPv4(entry.AddrIPv4, mode)
			if hostIP == nil {
				continue
			}

			wsPath, fp := "/ws", ""
			for _, txt := range entry.Text {
				if v, ok := strings.CutPrefix(txt, "ws="); ok {
					wsPath = v
				} else if v, ok := strings.CutPrefix(txt, "fp="); ok {
					fp = v
				}
			}

			hostPort := net.JoinHostPort(hostIP.String(), fmt.Sprintf("%d", entry.Port))
			httpBase := "http://" + hostPort
			mu.Lock()
			byURL[httpBase] = &DiscoveredHub{
				InstanceName: entry.Instance,
				WSURL:        "ws://" + hostPort + wsPath,
				HTTPBaseURL:  httpBase,
				Fingerprint:  fp,
			}
			mu.Unlock()
		}
	}()

	svc := strings.TrimSuffix(strings.TrimSuffix(serviceType, ".local."), ".")
	if err := resolver.Browse(ctx, svc, "local.", entries); err != nil {
		return nil, err
	}
	<-ctx.Done()

	mu.Lock()
	defer mu.Unlock()
	out := make([]*DiscoveredHub, 0, len(byURL))
	for _, h := range byURL {
		out = append(out, h)
	}
	return out, nil
}

func ScanAvailableHubs(ctx context.Context, timeout time.Duration, mode string) ([]AvailableHubInfo, error) {
	hubs, err := DiscoverAllHubs("_airbridge._tcp.local.", timeout, mode)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 2 * time.Second}
	out := make([]AvailableHubInfo, 0, len(hubs))
	for _, h := range hubs {
		info := AvailableHubInfo{Hub: h, NetworkName: h.InstanceName}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.HTTPBaseURL+"/network", nil)
		if err == nil {
			if resp, err := client.Do(req); err == nil {
				if resp.StatusCode == http.StatusOK {
					var netResp struct {
						NetworkName string `json:"network_name"`
						Claimed     bool   `json:"claimed"`
					}
					if json.NewDecoder(resp.Body).Decode(&netResp) == nil {
						if strings.TrimSpace(netResp.NetworkName) != "" {
							info.NetworkName = netResp.NetworkName
						}
						info.Claimed = netResp.Claimed
					}
				}
				_ = resp.Body.Close()
			}
		}
		out = append(out, info)
	}
	return out, nil
}
