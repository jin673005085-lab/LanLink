//go:build windows

package vlan

import (
	"bytes"
	"context"
	"encoding/binary"
	"log"
	"net/netip"
	"os"
	"strconv"
	"testing"
	"time"

	"lanlink/core/transport"
)

type fixtureDevice struct {
	tx, rx   chan []byte
	assigned chan netip.Addr
	closed   chan struct{}
}

func (d *fixtureDevice) Configure(ip netip.Addr) error { d.assigned <- ip; return nil }
func (d *fixtureDevice) Close() error                  { close(d.closed); return nil }
func (d *fixtureDevice) Write(packet []byte) error {
	// Like Wintun, a full receive ring must never block the DataChannel reader.
	select {
	case d.rx <- bytes.Clone(packet):
	default:
	}
	return nil
}
func (d *fixtureDevice) Read(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case packet := <-d.tx:
		return packet, nil
	}
}

func TestVLANWorkerMesh(t *testing.T) {
	base := os.Getenv("LANLINK_VLAN_E2E_SIGNAL")
	if base == "" {
		base = os.Getenv("LANLINK_E2E_SIGNAL")
	}
	if base == "" {
		t.Skip("需要本地新版 Worker：LANLINK_E2E_SIGNAL")
	}
	proxyPort := 0
	if raw := os.Getenv("LANLINK_VLAN_E2E_PROXY_PORT"); raw != "" {
		var err error
		proxyPort, err = strconv.Atoi(raw)
		if err != nil || proxyPort < 1 || proxyPort > 65535 {
			t.Fatal("LANLINK_VLAN_E2E_PROXY_PORT 必须为 1–65535")
		}
	}
	signal, err := transport.NewSignalClient(proxyPort)
	if err != nil {
		t.Fatal(err)
	}
	relayOnly := os.Getenv("LANLINK_VLAN_E2E_RELAY_ONLY") == "1"
	directOnly := os.Getenv("LANLINK_VLAN_E2E_DIRECT_ONLY") == "1"
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	code, token, err := signal.CreateRoom(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	type member struct {
		room    *transport.Room
		service *Service
		device  *fixtureDevice
	}
	join := func(role string, exclude ...uint8) member {
		dev := &fixtureDevice{make(chan []byte, 8), make(chan []byte, 8), make(chan netip.Addr, 8), make(chan struct{})}
		svc := newService(dev, t.Logf)
		t.Cleanup(svc.Close)
		r, err := transport.Connect(ctx, transport.Config{SignalURL: base, SignalClient: signal, RelayOnly: relayOnly, DirectOnly: directOnly, Room: code, Role: role, HostToken: token, VLAN: true, VLANExclusions: exclude, OnStream: svc.Handle, Log: log.Printf})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(r.Close)
		if err := svc.Attach(r); err != nil {
			t.Fatal(err)
		}
		return member{r, svc, dev}
	}
	waitAssigned := func(m member) netip.Addr {
		select {
		case ip := <-m.device.assigned:
			return ip
		case <-ctx.Done():
			t.Fatal("等待虚拟 IP 超时")
			return netip.Addr{}
		}
	}
	host := join("host")
	oldIP := waitAssigned(host)
	guest := join("guest", oldIP.As4()[2])
	hostIP, guestIP := waitAssigned(host), waitAssigned(guest)
	if oldIP == hostIP || hostIP.As4()[2] != guestIP.As4()[2] {
		t.Fatalf("网段未同步切换：%s → %s / %s", oldIP, hostIP, guestIP)
	}
	third := join("guest")
	thirdIP := waitAssigned(third)
	if thirdIP.As4()[2] != hostIP.As4()[2] {
		t.Fatal("第三名成员使用了不同网段")
	}
	exchange := func(from, to member, src, dst netip.Addr, marker byte) {
		packet := fixturePacket(src, dst, marker)
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				t.Fatalf("从 %s 转发到 %s 超时：%v", src, dst, ctx.Err())
			case <-tick.C:
				select {
				case from.device.tx <- packet:
				default:
				}
			case actual := <-to.device.rx:
				if bytes.Equal(actual, packet) {
					t.Logf("IPv4 %s → %s 成功", src, dst)
					return
				}
			}
		}
	}
	exchange(host, guest, hostIP, guestIP, 1)
	exchange(guest, third, guestIP, thirdIP, 2)
	exchange(third, host, thirdIP, hostIP, 3)
	wantRoute := ""
	if directOnly {
		wantRoute = "direct"
	} else if relayOnly {
		wantRoute = "relay"
	}
	if wantRoute != "" {
		for _, m := range []member{host, guest, third} {
			peers := m.room.Stats().Peers
			if len(peers) != 2 {
				t.Fatalf("成员 %s 预期连接两名对端，实际 %d", m.room.SelfID(), len(peers))
			}
			for _, p := range peers {
				if p.Route != wantRoute {
					t.Fatalf("成员 %s → %s：预期路径 %s，实际 %q", m.room.SelfID(), p.ID, wantRoute, p.Route)
				}
			}
		}
		t.Logf("已验证三对成员实际使用 %s 路径", wantRoute)
	}

	waitGroup := func(packet []byte, receivers ...member) {
		t.Helper()
		for _, receiver := range receivers {
			tick := time.NewTicker(40 * time.Millisecond)
		wait:
			for {
				select {
				case <-ctx.Done():
					tick.Stop()
					t.Fatal("等待广播或组播超时")
				case <-tick.C:
					select {
					case host.device.tx <- packet:
					default:
					}
				case result := <-receiver.device.rx:
					if bytes.Equal(result, packet) {
						tick.Stop()
						break wait
					}
				}
			}
		}
	}
	ensureNotDelivered := func(packet []byte, send func(), receivers ...member) {
		t.Helper()
		for _, receiver := range receivers {
			deadline := time.NewTimer(200 * time.Millisecond)
			send()
		wait:
			for {
				select {
				case result := <-receiver.device.rx:
					if bytes.Equal(result, packet) {
						deadline.Stop()
						t.Fatal("收到了应阻止的广播或组播")
					}
				case <-deadline.C:
					break wait
				}
			}
		}
	}
	mc := netip.MustParseAddr("224.0.2.60")
	broadcast := hostIP.As4()
	broadcast[3] = 255
	for i, dst := range []netip.Addr{netip.AddrFrom4(broadcast), limitedBroadcast, mc} {
		waitGroup(fixtureUDP(hostIP, dst, 4445, byte(10+i)), guest, third)
	}
	loop := fixtureUDP(hostIP, mc, 4445, 20)
	ensureNotDelivered(loop, func() { guest.device.tx <- loop }, host, third)
	noise := fixtureUDP(hostIP, netip.MustParseAddr("224.0.0.251"), 5353, 21)
	guest.service.SetNoiseFilter(false)
	third.service.SetNoiseFilter(false)
	ensureNotDelivered(noise, func() { host.device.tx <- noise }, guest, third)
	host.service.SetNoiseFilter(false)
	third.service.SetNoiseFilter(true)
	waitGroup(noise, guest)
	ensureNotDelivered(noise, func() { host.device.tx <- noise }, third)
	third.service.SetNoiseFilter(false)
	waitGroup(noise, third)

	for _, m := range []member{host, guest, third} {
		if m.service.fromDevice.Load() == 0 || m.service.sent.Load() == 0 || m.service.injected.Load() == 0 || m.service.writeFailed.Load() != 0 {
			t.Fatal("网卡发送、接收计数与单播测试不符")
		}
	}
	if host.service.filtered.Load() == 0 {
		t.Fatal("未记录降噪丢包")
	}

	third.service.mu.Lock()
	dc := third.service.channels[host.room.SelfID()]
	third.service.mu.Unlock()
	if err := dc.Send(fixturePacket(guestIP, hostIP, 9)); err != nil {
		t.Fatal(err)
	}
	check := time.NewTimer(250 * time.Millisecond)
	defer check.Stop()
	for {
		select {
		case actual := <-host.device.rx:
			if actual[20] == 9 {
				t.Fatal("接受了伪造源 IP 的数据包")
			}
		case <-check.C:
			third.room.Close()
			select {
			case <-third.device.closed:
			case <-ctx.Done():
				t.Fatal("退出结束后虚拟网卡未关闭")
			}
			return
		}
	}
}

func fixturePacket(src, dst netip.Addr, marker byte) []byte {
	packet := make([]byte, 21)
	packet[0], packet[8], packet[9], packet[20] = 0x45, 64, 1, marker
	binary.BigEndian.PutUint16(packet[2:4], uint16(len(packet)))
	s, d := src.As4(), dst.As4()
	copy(packet[12:16], s[:])
	copy(packet[16:20], d[:])
	return packet
}

func TestRejectMalformedPacket(t *testing.T) {
	packet := fixturePacket(netip.MustParseAddr("10.26.0.2"), netip.MustParseAddr("10.26.0.3"), 1)
	if _, _, ok := packetIPs(packet); !ok {
		t.Fatal("未识别有效的 IPv4 包")
	}
	for _, invalid := range [][]byte{nil, packet[:20], append(bytes.Clone(packet), 0), append([]byte{0x65}, packet[1:]...), make([]byte, MTU+1)} {
		if _, _, ok := packetIPs(invalid); ok {
			t.Fatal("接受了损坏的数据包")
		}
	}
}

func fixtureUDP(src, dst netip.Addr, port uint16, marker byte) []byte {
	packet := append(fixturePacket(src, dst, 0)[:20], make([]byte, 9)...)
	packet[9], packet[28] = 17, marker
	binary.BigEndian.PutUint16(packet[2:4], uint16(len(packet)))
	binary.BigEndian.PutUint16(packet[20:22], 9999)
	binary.BigEndian.PutUint16(packet[22:24], port)
	binary.BigEndian.PutUint16(packet[24:26], 9)
	return packet
}

func TestGroupAddressAndNoiseFilter(t *testing.T) {
	local := netip.MustParseAddr("10.26.8.2")
	for _, raw := range []string{"10.26.8.255", "255.255.255.255", "224.0.0.1", "239.255.255.255"} {
		if !groupDestination(netip.MustParseAddr(raw), local) {
			t.Fatalf("未识别群发地址 %s", raw)
		}
	}
	for _, raw := range []string{"10.26.9.255", "10.26.8.3", "240.0.0.1"} {
		if groupDestination(netip.MustParseAddr(raw), local) {
			t.Fatalf("接受了错误群发地址 %s", raw)
		}
	}
	mc := netip.MustParseAddr("224.0.2.60")
	for _, port := range []uint16{137, 138, 1900, 5353, 5355, 4445} {
		packet := fixtureUDP(local, mc, port, 0)
		if noisyUDP(packet) != (port != 4445) {
			t.Fatalf("过滤 UDP 端口 %d 错误", port)
		}
	}
	packet := fixtureUDP(local, mc, 5353, 0)
	binary.BigEndian.PutUint16(packet[6:8], 0x2000)
	if !noisyUDP(packet) {
		t.Fatal("未过滤噪音包的首片")
	}
	binary.BigEndian.PutUint16(packet[6:8], 1)
	if noisyUDP(packet) {
		t.Fatal("把后续分片误认为 UDP 首部")
	}
	packet[6], packet[7] = 0, 0
	if !noisyUDP(packet[:23]) {
		t.Fatal("未过滤截断的 UDP 首部")
	}
	withOptions := append(append(bytes.Clone(packet[:20]), 148, 4, 0, 0), packet[20:]...)
	withOptions[0] = 0x46
	binary.BigEndian.PutUint16(withOptions[2:4], uint16(len(withOptions)))
	if _, _, ok := packetIPs(withOptions); !ok || !noisyUDP(withOptions) {
		t.Fatal("未按 IPv4 首部长度读取 UDP 端口")
	}
	withOptions[20] = 131
	if _, _, ok := packetIPs(withOptions); ok {
		t.Fatal("接受了源路由选项")
	}
}
