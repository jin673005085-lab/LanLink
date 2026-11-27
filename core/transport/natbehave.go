package transport

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/pion/stun/v4"
)

// NATObservation is one STUN reflection seen from a single socket.
type NATObservation struct {
	Server string
	Mapped netip.AddrPort
	RTT    time.Duration
	Error  string
}

// NATReport answers the two questions that decide whether cross-network direct
// play is possible at all: does the mapping depend on the destination, and does
// the mapped port match the port we listen on.
type NATReport struct {
	Local     netip.AddrPort
	Mappings  []NATObservation
	Public    netip.Addr
	Stable    bool // every server reported the same mapped port
	Preserved bool // mapped port equals the local port
}

// Verdict renders a Chinese conclusion suitable for the log and the CLI. It
// derives stability from the observations instead of trusting a cached field,
// so a manually assembled report still reads correctly.
func (r NATReport) Verdict() string {
	ports := map[uint16]bool{}
	valid := 0
	for _, item := range r.Mappings {
		if !item.Mapped.IsValid() {
			continue
		}
		valid++
		ports[item.Mapped.Port()] = true
	}
	switch {
	case valid == 0:
		return "所有 STUN 无响应：UDP 可能被当前网络阻断，直连无法建立"
	case valid == 1:
		return "只取得一个映射，无法判断 NAT 类型；直连结果取决于对端网络"
	case len(ports) == 1:
		return "映射与目的地无关（锥形 NAT），对端主动发包可以打通"
	default:
		return "映射随目的地变化（对称 NAT），只能靠端口预测或中继"
	}
}

// LocalIPv4For reports the local address the default route would use. Dialing
// without sending picks the route and costs nothing.
func LocalIPv4For() (netip.Addr, error) {
	conn, err := net.Dial("udp4", "223.5.5.5:53")
	if err != nil {
		return netip.Addr{}, err
	}
	defer conn.Close()
	addr, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok {
		return netip.Addr{}, fmt.Errorf("无法读取本地地址")
	}
	ip, ok := netip.AddrFromSlice(addr.IP)
	if !ok || !ip.Is4() {
		return netip.Addr{}, fmt.Errorf("默认路由没有 IPv4 地址")
	}
	return ip, nil
}

// LocalIPv6For returns the first global unicast IPv6 address, if the host has
// one. IPv6 is the only direct path that needs no traversal at all.
func LocalIPv6For() (netip.Addr, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return netip.Addr{}, err
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, item := range addrs {
			prefix, err := netip.ParsePrefix(item.String())
			if err != nil {
				continue
			}
			addr := prefix.Addr()
			if addr.Is6() && addr.IsGlobalUnicast() && publicIPv6.Contains(addr) {
				return addr, nil
			}
		}
	}
	return netip.Addr{}, errors.New("没有公网 IPv6 地址")
}

// ProbeIPv6 checks IPv6 egress against a domestic resolver; a TCP handshake is
// enough and does not depend on ICMP being allowed.
func ProbeIPv6(ctx context.Context, target string) error {
	if target == "" {
		target = "[2400:3200::1]:53"
	}
	dialer := net.Dialer{Timeout: 2500 * time.Millisecond}
	conn, err := dialer.DialContext(ctx, "tcp6", target)
	if err != nil {
		return err
	}
	return conn.Close()
}

// ProbeNATMapping asks several STUN servers from one socket. A single socket is
// essential: the mapping is a property of the 5-tuple, not of the host.
func ProbeNATMapping(ctx context.Context, local netip.Addr, port int, servers []string) NATReport {
	report := NATReport{}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: local.AsSlice(), Port: port})
	if err != nil && port != 0 {
		conn, err = net.ListenUDP("udp4", &net.UDPAddr{IP: local.AsSlice()})
	}
	if err != nil {
		report.Mappings = []NATObservation{{Error: "无法绑定本地 UDP 端口：" + err.Error()}}
		return report
	}
	defer conn.Close()
	if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok {
		report.Local = addr.AddrPort()
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	for _, server := range servers {
		report.Mappings = append(report.Mappings, observeSTUN(ctx, conn, server))
	}

	ports := map[uint16]bool{}
	ips := map[netip.Addr]bool{}
	for _, item := range report.Mappings {
		if !item.Mapped.IsValid() {
			continue
		}
		ports[item.Mapped.Port()] = true
		ips[item.Mapped.Addr()] = true
	}
	if len(ips) == 1 {
		for ip := range ips {
			report.Public = ip
		}
	}
	report.Stable = len(ports) == 1
	report.Preserved = len(ports) == 1 && report.Local.IsValid() && ports[report.Local.Port()]
	return report
}

func observeSTUN(ctx context.Context, conn *net.UDPConn, server string) NATObservation {
	observation := NATObservation{Server: server}
	host, portText, err := net.SplitHostPort(server)
	if err != nil {
		observation.Error = "地址无效"
		return observation
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		observation.Error = "端口无效"
		return observation
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(lookupCtx, "ip4", host)
	if err != nil || len(ips) == 0 {
		observation.Error = "DNS 解析失败"
		return observation
	}
	addr := &net.UDPAddr{IP: ips[0].AsSlice(), Port: port}
	request := stun.MustBuild(stun.TransactionID, stun.BindingRequest)
	// Drop late replies from a previous server before timing this one.
	_ = conn.SetReadDeadline(time.Now())
	drain := make([]byte, 2048)
	for {
		if _, _, err := conn.ReadFromUDP(drain); err != nil {
			break
		}
	}
	buf := make([]byte, 2048)
	for attempt := 0; attempt < 2; attempt++ {
		started := time.Now()
		deadline := started.Add(1200 * time.Millisecond)
		if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
			deadline = d
		}
		_ = conn.SetDeadline(deadline)
		if _, err := conn.WriteToUDP(request.Raw, addr); err != nil {
			observation.Error = "发送失败"
			return observation
		}
		for {
			n, from, err := conn.ReadFromUDP(buf)
			if err != nil {
				observation.Error = "无响应"
				break
			}
			if !from.IP.Equal(addr.IP) || from.Port != addr.Port {
				continue
			}
			message := &stun.Message{Raw: append([]byte(nil), buf[:n]...)}
			if message.Decode() != nil || message.Type != stun.BindingSuccess || message.TransactionID != request.TransactionID {
				continue
			}
			var mapped stun.XORMappedAddress
			if mapped.GetFrom(message) != nil || mapped.Port < 1 {
				continue
			}
			ip, ok := netip.AddrFromSlice(mapped.IP)
			if !ok {
				continue
			}
			observation.Mapped = netip.AddrPortFrom(ip.Unmap(), uint16(mapped.Port))
			observation.RTT = time.Since(started)
			observation.Error = ""
			return observation
		}
		if ctx.Err() != nil {
			return observation
		}
	}
	return observation
}

// FormatNATReport renders the probe for the log and for `lanlink nat`.
func FormatNATReport(report NATReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "本地套接字 %s\n", report.Local)
	for _, item := range report.Mappings {
		switch {
		case item.Mapped.IsValid():
			fmt.Fprintf(&b, "  %-26s → %s  (%s)\n", item.Server, item.Mapped, item.RTT.Round(time.Millisecond))
		default:
			fmt.Fprintf(&b, "  %-26s → %s\n", item.Server, item.Error)
		}
	}
	if report.Public.IsValid() {
		fmt.Fprintf(&b, "公网 IPv4：%s\n", report.Public)
	}
	if report.Stable && report.Local.IsValid() {
		if report.Preserved {
			fmt.Fprintf(&b, "端口：对外与本地一致（%d）\n", report.Local.Port())
		} else {
			fmt.Fprintf(&b, "端口：对外由网关分配，与本地 %d 不同\n", report.Local.Port())
		}
	}
	fmt.Fprintf(&b, "结论：%s\n", report.Verdict())
	return b.String()
}
