package internal

import (
	"fmt"
	"net"
	"strings"
)

type UsableIface struct {
	Iface net.Interface
	IPV4  net.IP
	Kind  string
}

var _, cgnatNet, _ = net.ParseCIDR("100.64.0.0/10")

func VirtualIgnore(name string) bool {
	lower := strings.ToLower(name)
	for _, p := range []string{"docker", "br-", "veth", "virbr", "vmnet", "vboxnet"} {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

func ListIface() []UsableIface {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []UsableIface
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || VirtualIgnore(iface.Name) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			v4 := ipnet.IP.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() {
				continue
			}
			kind := "lan"
			if cgnatNet.Contains(v4) {
				kind = "tailscale"
			}
			out = append(out, UsableIface{Iface: iface, IPV4: v4, Kind: kind})
		}
	}
	return out
}

func ResolvePinIface(mode, ifaceName string) (*UsableIface, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	ifaceName = strings.TrimSpace(ifaceName)
	if (mode == "" || mode == "auto") && ifaceName == "" {
		return nil, nil
	}

	items := ListIface()
	for i := range items {
		if ifaceName != "" && items[i].Iface.Name != ifaceName {
			continue
		}
		if mode != "" && mode != "auto" && items[i].Kind != mode {
			continue
		}
		return &items[i], nil
	}
	return nil, fmt.Errorf("no UP IPv4 interface matched mode=%q iface=%q", mode, ifaceName)
}
