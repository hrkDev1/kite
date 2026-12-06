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

func DiscoverHubOnce(serviceType string, timeout time.Duration) (*DiscoveredHub, error) {
	resolver, err := zeroconf.NewResolver(nil)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	entries := make(chan *zeroconf.ServiceEntry)
	foundCh := make(chan *DiscoveredHub, 1)

	go func() {
		for entry := range entries {
			var hostIP net.IP
			for _, ip := range entry.AddrIPv4 {
				if !ip.IsLoopback() {
					hostIP = ip
					break
				}
			}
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

type AvailableHubInfo struct {
	Hub         *DiscoveredHub
	NetworkName string
	Claimed     bool
}

func DiscoverAllHubs(serviceType string, timeout time.Duration) ([]*DiscoveredHub, error) {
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
			var hostIP net.IP
			for _, ip := range entry.AddrIPv4 {
				if !ip.IsLoopback() {
					hostIP = ip
					break
				}
			}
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

func ScanAvailableHubs(ctx context.Context, timeout time.Duration) ([]AvailableHubInfo, error) {
	hubs, err := DiscoverAllHubs("_airbridge._tcp.local.", timeout)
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
