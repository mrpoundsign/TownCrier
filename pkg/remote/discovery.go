package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"
)

// StartDiscoveryResponder listens on UDP :<discoveryPort> for DiscoveryMagic or LegacyDiscoveryMagic
// probes and replies with the JSON-encoded beacon from beaconFn.
func StartDiscoveryResponder(ctx context.Context, discoveryPort int, beaconFn func() DiscoveryBeacon) error {
	return startDiscoveryResponderWithFilter(ctx, discoveryPort, beaconFn, func(probe string) bool {
		return probe == DiscoveryMagic || probe == LegacyDiscoveryMagic
	}, "primary")
}

// StartPeerDiscoveryResponder listens on UDP :<discoveryPort> ONLY for PeerDiscoveryMagic
// probes so peer workers remain invisible to desktop client scans.
func StartPeerDiscoveryResponder(ctx context.Context, discoveryPort int, beaconFn func() DiscoveryBeacon) error {
	return startDiscoveryResponderWithFilter(ctx, discoveryPort, beaconFn, func(probe string) bool {
		return probe == PeerDiscoveryMagic
	}, "peer")
}

func startDiscoveryResponderWithFilter(
	ctx context.Context,
	discoveryPort int,
	beaconFn func() DiscoveryBeacon,
	acceptProbe func(string) bool,
	defaultRole string,
) error {
	if discoveryPort <= 0 {
		return nil
	}
	pc, err := net.ListenPacket("udp4", fmt.Sprintf(":%d", discoveryPort))
	if err != nil {
		return err
	}

	go func() {
		<-ctx.Done()
		_ = pc.Close()
	}()

	go func() {
		buf := make([]byte, 512)
		for {
			n, addr, readErr := pc.ReadFrom(buf)
			if readErr != nil {
				if ctx.Err() != nil {
					return
				}
				continue
			}
			probe := strings.TrimSpace(string(buf[:n]))
			if !acceptProbe(probe) {
				continue
			}
			beacon := beaconFn()
			if strings.TrimSpace(beacon.Role) == "" {
				beacon.Role = defaultRole
			}
			payload, mErr := json.Marshal(beacon)
			if mErr != nil {
				continue
			}
			_, _ = pc.WriteTo(payload, addr)
		}
	}()

	return nil
}

// DiscoverServers broadcasts a UDP discovery probe on the LAN and returns
// all responding TownCrier remote workers within timeout.
func DiscoverServers(ctx context.Context, discoveryPort int, timeout time.Duration) ([]DiscoveryBeacon, error) {
	return discoverWithMagic(ctx, discoveryPort, timeout, DiscoveryMagic)
}

// DiscoverPeerServers broadcasts a peer-only UDP discovery probe on the LAN and returns
// all responding TownCrier peer workers within timeout.
func DiscoverPeerServers(ctx context.Context, discoveryPort int, timeout time.Duration) ([]DiscoveryBeacon, error) {
	return discoverWithMagic(ctx, discoveryPort, timeout, PeerDiscoveryMagic)
}

func discoverWithMagic(ctx context.Context, discoveryPort int, timeout time.Duration, magic string) ([]DiscoveryBeacon, error) {
	if discoveryPort <= 0 {
		discoveryPort = DefaultDiscoveryPort
	}
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}

	pc, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return nil, err
	}
	defer func() { _ = pc.Close() }()

	targets := lanBroadcastTargets(discoveryPort)
	probe := []byte(magic)
	for _, dst := range targets {
		_, _ = pc.WriteTo(probe, dst)
	}

	deadline := time.Now().Add(timeout)
	_ = pc.SetReadDeadline(deadline)

	seen := make(map[string]DiscoveryBeacon)
	buf := make([]byte, 16384)
	for ctx.Err() == nil {
		n, addr, readErr := pc.ReadFrom(buf)
		if readErr != nil {
			break
		}
		var beacon DiscoveryBeacon
		if uErr := json.Unmarshal(buf[:n], &beacon); uErr != nil {
			continue
		}
		udpAddr, ok := addr.(*net.UDPAddr)
		if !ok || udpAddr.IP == nil || beacon.Port <= 0 {
			continue
		}
		url := fmt.Sprintf("http://%s:%d", udpAddr.IP.String(), beacon.Port)
		beacon.URL = url
		seen[url] = beacon
	}

	out := make([]DiscoveryBeacon, 0, len(seen))
	for _, b := range seen {
		out = append(out, b)
	}
	slices.SortFunc(out, func(a, b DiscoveryBeacon) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.URL, b.URL)
	})
	return out, nil
}

func lanBroadcastTargets(port int) []*net.UDPAddr {
	seen := make(map[string]struct{})
	var addrs []*net.UDPAddr
	add := func(ip net.IP) {
		if ip == nil {
			return
		}
		v4 := ip.To4()
		if v4 == nil {
			return
		}
		key := v4.String()
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		addrs = append(addrs, &net.UDPAddr{IP: v4, Port: port})
	}

	add(net.IPv4bcast)
	ifaces, err := net.Interfaces()
	if err != nil {
		return addrs
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagBroadcast == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		ifAddrs, aErr := iface.Addrs()
		if aErr != nil {
			continue
		}
		for _, a := range ifAddrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || len(ipNet.Mask) != 4 {
				continue
			}
			bcast := make(net.IP, 4)
			for i := range 4 {
				bcast[i] = v4[i] | ^ipNet.Mask[i]
			}
			add(bcast)
		}
	}
	return addrs
}
