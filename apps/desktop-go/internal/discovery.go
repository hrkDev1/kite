package internal

import (
	"context"
	"fmt"
	"net"
	"strings"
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
