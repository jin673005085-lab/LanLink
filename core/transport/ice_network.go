package transport

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/stun/v4"
	pionnet "github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
	"github.com/pion/webrtc/v4"
)

const DefaultICEPort = 42820

var publicIPv6 = netip.MustParsePrefix("2000::/3")
var adapterDescription = func(int) string { return "" }

func virtualInterface(name string) bool {
	name = strings.ToLower(name)
	for _, marker := range []string{"lanlink", "vethernet", "wsl", "hyper-v", "vmware", "virtualbox", "docker", "br-", "utun", "wintun", "wireguard", "tailscale", "zerotier", "radmin", "hamachi", "loopback", "tun adapter", "tap-windows"} {
		if strings.Contains(name, marker) {
			return true
		}
	}
	return false
}

type iceNetwork struct {
	settings webrtc.SettingEngine
	mux      *ice.MultiUDPMuxDefault
	tcpMux   *ice.TCPMuxDefault
	sockets  map[netip.Addr]*ice.UniversalUDPMuxDefault
	names    map[netip.Addr]string
	primary  netip.Addr
	mapper   *NATMapper
	// gatewayUDP is the endpoint the gateway forwards, when a mapping exists.
	gatewayUDP netip.AddrPort
	// tcpPublic is the address advertised for the passive TCP candidate.
	tcpPublic netip.Addr
	tcpPort   int
}

func usableICEIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	addr = addr.Unmap()
	return ok && addr.IsGlobalUnicast() && (addr.Is4() || publicIPv6.Contains(addr))
}

func selectICEInterfaces(ifaces []*pionnet.Interface, only4 bool) (map[netip.Addr]string, []string, bool) {
	names, virtual := map[netip.Addr]string{}, map[netip.Addr]string{}
	excluded := []string{}
	for _, iface := range ifaces {
		dst := names
		isVirtual := virtualInterface(iface.Name + " " + adapterDescription(iface.Index))
		if isVirtual {
			dst = virtual
		}
		eligible := false
		if iface.Flags&net.FlagUp != 0 && iface.Flags&net.FlagLoopback == 0 && !strings.Contains(strings.ToLower(iface.Name), "lanlink") {
			addrs, _ := iface.Addrs()
			for _, a := range addrs {
				prefix, err := netip.ParsePrefix(a.String())
				if err != nil {
					continue
				}
				addr := prefix.Addr().Unmap()
				if !usableICEIP(addr.AsSlice()) || (only4 && !addr.Is4()) {
					continue
				}
				dst[addr] = iface.Name
				eligible = true
			}
		}
		if !eligible || isVirtual {
			excluded = append(excluded, iface.Name)
		}
	}
	fallback := len(names) == 0 && len(virtual) > 0
	if fallback {
		names = virtual
		for _, name := range names {
			excluded = slices.DeleteFunc(excluded, func(s string) bool { return s == name })
		}
	}
	slices.Sort(excluded)
	return names, excluded, fallback
}

func localRelay(servers []webrtc.ICEServer) bool {
	for _, server := range servers {
		for _, raw := range server.URLs {
			u, err := stun.ParseURI(raw)
			if err == nil && (u.Scheme == stun.SchemeTypeTURN || u.Scheme == stun.SchemeTypeTURNS) && (net.ParseIP(u.Host).IsLoopback() || u.Host == "localhost") {
				return true
			}
		}
	}
	return false
}

func configureDirectICE(settings *webrtc.SettingEngine) {
	settings.SetLite(false)
	settings.SetICETimeouts(10*time.Second, 40*time.Second, 2*time.Second)
	// The default eight checks per pair stop in about two seconds, well before a slow UDP path may open.
	settings.SetICEMaxBindingRequests(48)
}

// pickPrimary chooses the address most likely to carry default traffic. The
// first sorted address keeps the choice stable across restarts, which matters
// because the port mapping and the advertised endpoint must agree.
func pickPrimary(names map[netip.Addr]string) netip.Addr {
	if len(names) == 0 {
		return netip.Addr{}
	}
	list := make([]netip.Addr, 0, len(names))
	for addr := range names {
		if addr.Is4() {
			list = append(list, addr)
		}
	}
	if len(list) == 0 {
		for addr := range names {
			list = append(list, addr)
		}
	}
	slices.SortFunc(list, func(a, b netip.Addr) int { return strings.Compare(a.String(), b.String()) })
	return list[0]
}

func newICENetwork(ctx context.Context, cfg Config, servers []webrtc.ICEServer) (*iceNetwork, error) {
	system, err := stdnet.NewNet()
	if err != nil {
		return nil, err
	}
	var network pionnet.Net = system
	if cfg.VLAN {
		network = vlanICENet{Net: system}
	}
	ifaces, err := system.Interfaces()
	if err != nil {
		return nil, err
	}
	names, excluded, fallback := selectICEInterfaces(ifaces, cfg.IPv4Only)
	if cfg.IPv4Only {
		// IPv6 needs no traversal and is the most reliable cross-network path,
		// so a silent skip here is worth a warning.
		if v6, err := LocalIPv6For(); err == nil {
			cfg.Log(DiagnosticPrefix+"本机有公网 IPv6 %s，但开启了仅 IPv4 模式，IPv6 直连被跳过", v6)
		}
	}
	includeLoopback := cfg.RelayOnly && localRelay(servers)
	if includeLoopback { // An explicitly local TURN service needs a loopback source on Windows.
		for _, iface := range ifaces {
			if iface.Flags&net.FlagLoopback != 0 {
				names[netip.MustParseAddr("127.0.0.1")] = iface.Name
				excluded = slices.DeleteFunc(excluded, func(s string) bool { return s == iface.Name })
				if !cfg.IPv4Only {
					names[netip.IPv6Loopback()] = iface.Name
				}
			}
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("没有可用于 ICE 的网络接口，请检查网卡是否已获得 IPv4 或公网 IPv6 地址")
	}
	n := &iceNetwork{names: names}
	allowed := map[string]bool{}
	types := []webrtc.NetworkType{webrtc.NetworkTypeUDP4}
	var included []string
	for ip, name := range names {
		if !allowed[name] {
			included = append(included, name)
			allowed[name] = true
		}
		if ip.Is6() && len(types) == 1 {
			types = append(types, webrtc.NetworkTypeUDP6)
		}
	}
	if cfg.TCPOnly {
		types = []webrtc.NetworkType{webrtc.NetworkTypeTCP4}
	}
	slices.Sort(included)
	cfg.Log(DiagnosticPrefix+"ICE 采集网卡 %q，排除 %q，网络 %v", included, excluded, types)
	if fallback {
		cfg.Log(DiagnosticPrefix + "警告：没有可用物理网卡，已放宽虚拟网卡名称过滤，仍排除 LanLink 与回环")
	}
	n.settings.SetNet(network)
	n.settings.SetIncludeLoopbackCandidate(includeLoopback)
	n.settings.SetInterfaceFilter(func(name string) bool { return allowed[name] })
	n.settings.SetIPFilter(func(ip net.IP) bool { a, _ := netip.AddrFromSlice(ip); _, ok := names[a.Unmap()]; return ok })
	n.settings.SetNetworkTypes(types)
	n.primary = pickPrimary(names)
	// Patience matters more than speed on a slow UDP path: failing at two
	// seconds guarantees a relay, so every mode gets the longer checklist.
	configureDirectICE(&n.settings)
	directPort := cfg.ICEPort
	if directPort == 0 {
		directPort = DefaultICEPort
	}
	if !cfg.DisableUPnP && n.primary.IsValid() && !includeLoopback && (cfg.TCPOnly || cfg.DirectOnly) {
		n.mapper = NewNATMapper(ctx, n.primary, cfg.Log)
	}
	if cfg.TCPOnly {
		if n.mapper != nil {
			if mapping, mapErr := n.mapper.Map(ctx, "tcp", netip.AddrPortFrom(n.primary, uint16(directPort)), directPort, 40*time.Minute); mapErr == nil {
				n.tcpPublic, n.tcpPort = mapping.External.Addr(), int(mapping.External.Port())
				if cfg.TCPPublicIPv4 == "" && n.tcpPublic.IsValid() && !n.tcpPublic.IsUnspecified() {
					cfg.TCPPublicIPv4 = n.tcpPublic.String()
					cfg.Log(DiagnosticPrefix+"网关已映射 TCP 端口 %d，自动使用公网地址 %s", directPort, n.tcpPublic)
				}
			} else {
				cfg.Log(DiagnosticPrefix+"TCP 端口映射失败，仍可在路由器手动转发：%v", mapErr)
			}
		}
		if err := n.listenICE4TCP(cfg); err != nil {
			return nil, err
		}
	} else if cfg.DirectOnly {
		var actual int
		n.mux, n.sockets, actual, err = bindICEMux(names, directPort)
		if err != nil {
			return nil, fmt.Errorf("绑定 ICE UDP 端口失败：%w", err)
		}
		cfg.Log(DiagnosticPrefix+"直连 UDP 端口 %d（首选 %d）", actual, directPort)
		n.settings.SetICEUDPMux(n.mux)
		if n.mapper != nil {
			if mapping, mapErr := n.mapper.Map(ctx, "udp", netip.AddrPortFrom(n.primary, uint16(actual)), actual, 40*time.Minute); mapErr == nil {
				n.gatewayUDP = mapping.External
			} else {
				cfg.Log(DiagnosticPrefix+"UDP 端口映射失败，异网直连要依赖打洞：%v", mapErr)
				if actual < 1024 {
					cfg.Log(DiagnosticPrefix+"首选端口 %d 属于系统端口段，路由器通常拒绝映射；改用 1024 以上（例如 42820）可让自动映射生效", actual)
				}
			}
		}
	}
	return n, nil
}

func ValidateTCPPublicIPv4(value string) error {
	if value == "" {
		return nil
	}
	addr, err := netip.ParseAddr(value)
	if err != nil || !addr.Is4() || !addr.IsGlobalUnicast() || addr.IsPrivate() || netip.MustParsePrefix("100.64.0.0/10").Contains(addr) || addr.As4()[0] == 0 || addr.As4()[0] >= 224 {
		return fmt.Errorf("请输入已配置 TCP 端口映射的公网 IPv4，或留空")
	}
	return nil
}

func (n *iceNetwork) listenICE4TCP(cfg Config) error {
	configureDirectICE(&n.settings)
	port := cfg.ICEPort
	if port == 0 {
		port = DefaultICEPort
	}
	if cfg.TCPPublicIPv4 != "" {
		// DialUDP picks the local route without sending packets.
		target := &net.UDPAddr{IP: net.ParseIP(cfg.TCPPublicIPv4), Port: port}
		route, err := net.DialUDP("udp4", nil, target)
		if err != nil {
			return fmt.Errorf("选择公网 TCP 映射网卡失败：%w", err)
		}
		local := route.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap()
		_ = route.Close()
		if _, ok := n.names[local]; !ok {
			return fmt.Errorf("公网 IPv4 的路由未使用可用的直连网卡，请检查系统路由")
		}
		if err := n.settings.SetICEAddressRewriteRules(webrtc.ICEAddressRewriteRule{
			External: []string{cfg.TCPPublicIPv4}, Local: local.String(), Mode: webrtc.ICEAddressRewriteReplace,
			AsCandidateType: webrtc.ICECandidateTypeHost, Networks: []webrtc.NetworkType{webrtc.NetworkTypeTCP4},
		}); err != nil {
			return fmt.Errorf("设置公网 TCP 候选失败：%w", err)
		}
		cfg.Log(DiagnosticPrefix+"已启用公网 IPv4 TCP 候选，端口 %d，映射网卡 %q", port, n.names[local])
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{Port: port})
	if err != nil {
		return fmt.Errorf("无法监听 IPv4 TCP 端口 %d：%w", port, err)
	}
	n.tcpMux = ice.NewTCPMuxDefault(ice.TCPMuxParams{Listener: listener, ReadBufferSize: 8, FirstStunBindTimeout: 5 * time.Second})
	n.settings.SetICETCPMux(n.tcpMux)
	cfg.Log(DiagnosticPrefix+"直连 IPv4 TCP 监听端口 %d", port)
	return nil
}

func bindICEMux(names map[netip.Addr]string, preferred int) (*ice.MultiUDPMuxDefault, map[netip.Addr]*ice.UniversalUDPMuxDefault, int, error) {
	ports := []int{}
	for p := preferred; p <= 65535 && p < preferred+8; p++ {
		ports = append(ports, p)
	}
	var err error
	for _, port := range append(ports, 0) {
		var muxes []ice.UDPMux
		sockets := map[netip.Addr]*ice.UniversalUDPMuxDefault{}
		for ip := range names {
			var conn *net.UDPConn
			conn, err = net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, uint16(port))))
			if err != nil {
				break
			}
			port = conn.LocalAddr().(*net.UDPAddr).Port
			mux := ice.NewUniversalUDPMuxDefault(ice.UniversalUDPMuxParams{UDPConn: conn})
			sockets[ip] = mux
			muxes = append(muxes, mux)
		}
		multi := ice.NewMultiUDPMuxDefault(muxes...)
		if err == nil {
			return multi, sockets, port, nil
		}
		_ = multi.Close()
	}
	return nil, nil, 0, err
}

// WebRTC exposes the host mux only. Discover reflexive endpoints on that same socket;
// its existing host candidate handles the peer's checks (and authenticated replies).
func (r *Room) gatherMapped(p *peer, host webrtc.ICECandidate, base webrtc.ICECandidateInit, servers []string) {
	ip, err := netip.ParseAddr(host.Address)
	if err != nil {
		return
	}
	mux := r.network.sockets[ip]
	if mux == nil {
		return
	}
	family := "ip4"
	if ip.Is6() {
		family = "ip6"
	}
	ctx, cancel := context.WithTimeout(r.ctx, 7*time.Second)
	defer cancel()
	type result struct {
		server string
		addr   netip.AddrPort
	}
	results := make(chan result, len(servers))
	for _, server := range servers {
		go func() {
			out := result{server: server}
			defer func() { results <- out }()
			name, port, _ := net.SplitHostPort(server)
			ips, err := net.DefaultResolver.LookupNetIP(ctx, family, name)
			if err != nil || len(ips) == 0 {
				return
			}
			addr, err := net.ResolveUDPAddr("udp", net.JoinHostPort(ips[0].String(), port))
			if err != nil {
				return
			}
			mapped, err := mux.GetXORMappedAddrContext(ctx, addr, 6*time.Second)
			if err != nil {
				return
			}
			mappedIP, ok := netip.AddrFromSlice(mapped.IP)
			if ok && mapped.Port > 0 && mapped.Port <= 65535 {
				out.addr = netip.AddrPortFrom(mappedIP.Unmap(), uint16(mapped.Port))
			}
		}()
	}
	var first netip.AddrPort
	for range servers {
		item := <-results
		p.mu.Lock()
		if ctx.Err() == context.Canceled || p.localFrag != *base.UsernameFragment {
			p.mu.Unlock()
			return
		}
		observation := "未收到有效映射"
		if item.addr.IsValid() {
			observation = "已取得映射"
			if first.IsValid() {
				switch {
				case first == item.addr:
					observation = "同一网卡/套接字，两台 STUN 映射一致"
				case first.Addr() == item.addr.Addr():
					observation = "同一网卡/套接字，同一公网 IP 的外部端口随 STUN 目标变化"
				default:
					observation = "同一网卡/套接字，公网 IP 随 STUN 目标变化"
				}
			}
			if first != item.addr {
				mapped, err := ice.NewCandidateServerReflexive(&ice.CandidateServerReflexiveConfig{Network: "udp", Address: item.addr.Addr().String(), Port: int(item.addr.Port()), Component: host.Component, RelAddr: host.Address, RelPort: int(host.Port)})
				if err == nil {
					c := base
					c.Candidate = "candidate:" + mapped.Marshal() + " ufrag " + p.localFrag
					p.mapped = append(p.mapped, c)
					r.enqueue(message{Type: "ice", To: p.info.ID, Candidate: &c})
				}
			}
			if !first.IsValid() {
				first = item.addr
			}
		}
		p.mu.Unlock()
		r.cfg.Log(DiagnosticPrefix+"成员 %s 网卡 %q 本地 UDP %d → STUN %s：%s", PeerTag(p.info.ID), r.network.names[ip], host.Port, item.server, observation)
	}
}
