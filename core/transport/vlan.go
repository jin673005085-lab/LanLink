package transport

import (
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"

	"github.com/pion/transport/v5"
)

type vlanICENet struct{ transport.Net }

func (n vlanICENet) Interfaces() ([]*transport.Interface, error) {
	interfaces, err := n.Net.Interfaces()
	if err != nil {
		return nil, err
	}
	// 排除隧道网卡，同时让 STUN/TURN 套接字沿系统路由出站。
	return slices.DeleteFunc(slices.Clone(interfaces), func(iface *transport.Interface) bool {
		return strings.EqualFold(iface.Name, "LanLink")
	}), nil
}

// VLANState is the Worker-assigned address and room member routing table.
type VLANState struct {
	Subnet netip.Prefix
	IP     netip.Addr
	Peers  map[string]netip.Addr
}

func (r *Room) VLANState() VLANState {
	state, _ := r.WatchVLAN()
	return state
}

// WatchVLAN returns one snapshot and a notification that closes when it changes.
func (r *Room) WatchVLAN() (VLANState, <-chan struct{}) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	state := r.vlan
	state.Peers = maps.Clone(state.Peers)
	return state, r.vlanChanged
}

func (r *Room) setVLAN(m message) error {
	if m.VLANSubnet == "" || m.VirtualIP == "" {
		return fmt.Errorf("信令服务未分配虚拟 IP，请更新 Worker 并启用虚拟局域网")
	}
	subnet, err := netip.ParsePrefix(m.VLANSubnet)
	if err != nil || !subnet.Addr().Is4() || subnet.Bits() != 24 || subnet != subnet.Masked() {
		return fmt.Errorf("信令服务分配了无效的虚拟网段")
	}
	prefix := subnet.Addr().As4()
	if prefix[0] != 10 || prefix[1] != 26 || slices.Contains(r.cfg.VLANExclusions, prefix[2]) {
		return fmt.Errorf("虚拟网段不在 10.26.0.0/16 内或与本机网络冲突：%s", subnet)
	}
	validIP := func(raw string) (netip.Addr, bool) {
		ip, err := netip.ParseAddr(raw)
		if err != nil || !subnet.Contains(ip) {
			return netip.Addr{}, false
		}
		last := ip.As4()[3]
		return ip, last != 0 && last != 255
	}
	ip, ok := validIP(m.VirtualIP)
	if !ok {
		return fmt.Errorf("信令服务分配了无效的本机虚拟 IP")
	}
	peers := m.VLANPeers
	if peers == nil {
		peers = m.Peers
	}
	if len(peers) > 7 {
		return fmt.Errorf("虚拟局域网成员超过房间人数限制")
	}
	next := VLANState{Subnet: subnet, IP: ip, Peers: make(map[string]netip.Addr, len(peers))}
	used := map[netip.Addr]bool{ip: true}
	for _, peer := range peers {
		if peer.VirtualIP == "" {
			continue
		}
		ip, ok := validIP(peer.VirtualIP)
		if !ok || used[ip] || peer.ID == "" || peer.ID == r.self || next.Peers[peer.ID].IsValid() {
			return fmt.Errorf("信令服务分配了重复或无效的成员虚拟 IP")
		}
		used[ip] = true
		next.Peers[peer.ID] = ip
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.vlan.IP == next.IP && r.vlan.Subnet == next.Subnet && maps.Equal(r.vlan.Peers, next.Peers) {
		return nil
	}
	if r.vlanChanged != nil {
		close(r.vlanChanged)
	}
	r.vlan, r.vlanChanged = next, make(chan struct{})
	return nil
}
