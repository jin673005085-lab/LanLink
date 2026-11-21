package portforward

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"lanlink/core/transport"

	"github.com/pion/webrtc/v4"
	"golang.org/x/net/ipv4"
)

type directNetwork struct {
	pc    *webrtc.PeerConnection
	self  string
	other transport.PeerInfo
}

func (n *directNetwork) HostID() string              { return "host" }
func (n *directNetwork) SelfID() string              { return n.self }
func (n *directNetwork) Peers() []transport.PeerInfo { return []transport.PeerInfo{n.other} }
func (n *directNetwork) Open(ctx context.Context, peer, label string, opts *webrtc.DataChannelInit) (*webrtc.DataChannel, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if peer != n.other.ID {
		return nil, fmt.Errorf("成员不存在")
	}
	return n.pc.CreateDataChannel(label, opts)
}

func peerPair(t *testing.T) (*directNetwork, *directNetwork) {
	t.Helper()
	hostPC, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	guestPC, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = guestPC.Close(); _ = hostPC.Close() })
	ready := make(chan struct{})
	var once sync.Once
	dc, err := guestPC.CreateDataChannel("test/bootstrap", nil)
	if err != nil {
		t.Fatal(err)
	}
	dc.OnOpen(func() { once.Do(func() { close(ready) }) })
	offer, err := guestPC.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gather := webrtc.GatheringCompletePromise(guestPC)
	if err = guestPC.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gather:
	case <-time.After(10 * time.Second):
		t.Fatal("guest ICE gathering timeout")
	}
	if err = hostPC.SetRemoteDescription(*guestPC.LocalDescription()); err != nil {
		t.Fatal(err)
	}
	answer, err := hostPC.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gather = webrtc.GatheringCompletePromise(hostPC)
	if err = hostPC.SetLocalDescription(answer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gather:
	case <-time.After(10 * time.Second):
		t.Fatal("host ICE gathering timeout")
	}
	if err = guestPC.SetRemoteDescription(*hostPC.LocalDescription()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("data channel open timeout")
	}
	return &directNetwork{pc: hostPC, self: "host", other: transport.PeerInfo{ID: "guest", Role: "guest"}},
		&directNetwork{pc: guestPC, self: "guest", other: transport.PeerInfo{ID: "host", Role: "host"}}
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func services(t *testing.T, hostPort, udpPort int) (*Service, *Service) {
	t.Helper()
	hostNetwork, guestNetwork := peerPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	host, err := Start(ctx, hostNetwork, Config{Role: "host", TCPPort: hostPort, UDPPort: udpPort, Log: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	guestPort := freeTCPPort(t)
	if udpPort != 0 {
		guestPort = freeDualPort(t)
	}
	guest, err := Start(ctx, guestNetwork, Config{Role: "guest", ListenPort: guestPort, UDPPort: udpPort, Log: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(guest.Close)
	hostNetwork.pc.OnDataChannel(func(dc *webrtc.DataChannel) { host.Handle(hostNetwork.other, dc) })
	guestNetwork.pc.OnDataChannel(func(dc *webrtc.DataChannel) { guest.Handle(guestNetwork.other, dc) })
	return host, guest
}

func freeDualPort(t *testing.T) int {
	t.Helper()
	// Windows TCP and UDP can reserve different blocks within the dynamic port range.
	loopback := net.IPv4(127, 0, 0, 1)
	for range 20 {
		port := 20000 + rand.IntN(20000)
		tcp, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: loopback, Port: port})
		if err != nil {
			continue
		}
		udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: loopback, Port: port})
		_ = tcp.Close()
		if err == nil {
			_ = udp.Close()
			return port
		}
	}
	t.Fatal("无法为测试分配同时可用的 TCP/UDP 端口")
	return 0
}

func TestTCPLargeStreamAndHalfClose(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	payload := bytes.Repeat([]byte("LanLink\x00\xff reliable TCP "), 200000)
	want := sha256.Sum256(payload)
	serverResult := make(chan error, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			serverResult <- acceptErr
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		request, readErr := io.ReadAll(conn)
		if readErr != nil {
			serverResult <- readErr
			return
		}
		if sha256.Sum256(request) != want {
			serverResult <- fmt.Errorf("服务器收到的数据校验失败")
			return
		}
		serverResult <- writeAll(conn, request)
	}()
	host, guest := services(t, listener.Addr().(*net.TCPAddr).Port, 0)
	conn, err := net.DialTimeout("tcp4", guest.listener.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	if err := writeAll(conn, payload); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	response, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(response) != want {
		t.Fatalf("返回数据校验失败：收到 %d 字节，需要 %d 字节", len(response), len(payload))
	}
	if err := <-serverResult; err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		host.mu.Lock()
		h := len(host.sessions)
		host.mu.Unlock()
		guest.mu.Lock()
		g := len(guest.sessions)
		guest.mu.Unlock()
		if h == 0 && g == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("TCP EOF 后未释放 DataChannel")
}

func TestUDPDatagramBoundariesAndSourceIsolation(t *testing.T) {
	server, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	go func() {
		buffer := make([]byte, 65536)
		for {
			n, addr, readErr := server.ReadFromUDP(buffer)
			if readErr != nil {
				return
			}
			_, _ = server.WriteToUDP(buffer[:n], addr)
		}
	}()
	_, guest := services(t, freeTCPPort(t), server.LocalAddr().(*net.UDPAddr).Port)
	clients := make([]*net.UDPConn, 2)
	for index := range clients {
		clients[index], err = net.DialUDP("udp4", nil, guest.udp.LocalAddr().(*net.UDPAddr))
		if err != nil {
			t.Fatal(err)
		}
		defer clients[index].Close()
	}
	for _, size := range []int{0, 1, 1200, maxUDPSize} {
		for index, client := range clients {
			payload := bytes.Repeat([]byte{byte(index + size%251)}, size)
			var got []byte
			for attempt := 0; attempt < 5; attempt++ {
				_ = client.SetDeadline(time.Now().Add(2 * time.Second))
				if _, err := client.Write(payload); err != nil {
					t.Fatal(err)
				}
				buffer := make([]byte, 65536)
				n, readErr := client.Read(buffer)
				if readErr == nil {
					got = buffer[:n]
					break
				}
			}
			if got == nil || !bytes.Equal(got, payload) {
				t.Fatalf("UDP size=%d source=%d：数据或报文边界错误，实际 %d 字节", size, index, len(got))
			}
		}
	}
}

func TestAnnouncementValidation(t *testing.T) {
	valid := []byte("[MOTD]朋友的世界[/MOTD][AD]54321[/AD]")
	got, ok := rewriteAnnouncement(valid, 54321, 25565)
	if !ok || string(got) != "[MOTD]朋友的世界[/MOTD][AD]25565[/AD]" {
		t.Fatalf("重写错误 %q", got)
	}
	invalid := [][]byte{valid, []byte("[MOTD]x[/MOTD][AD]0[/AD]"), []byte("[MOTD]x[/MOTD][AD]-1[/AD]"), []byte("[MOTD]x[/MOTD][AD]65536[/AD]"), []byte("[MOTD]x[/MOTD][AD]1[/AD]suffix"), []byte("[MOTD]x[/MOTD][AD]+1[/AD]"), bytes.Repeat([]byte("x"), 2049)}
	for _, packet := range invalid {
		if _, accepted := rewriteAnnouncement(packet, 25565, 25565); accepted {
			t.Errorf("错误接受公告 %q", packet)
		}
	}
}

func TestOnlyLocalTCPSourceAllowed(t *testing.T) {
	local := map[string]struct{}{"192.168.1.5": {}}
	for _, test := range []struct {
		ip      string
		allowed bool
	}{{"127.0.0.1", true}, {"127.0.0.2", true}, {"192.168.1.5", true}, {"192.168.1.6", false}, {"8.8.8.8", false}} {
		if localTCPSource(&net.TCPAddr{IP: net.ParseIP(test.ip)}, local) != test.allowed {
			t.Errorf("来源判断错误 %s", test.ip)
		}
	}
	if localTCPSource(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}, local) {
		t.Fatal("接受了非TCP来源")
	}
}

func TestConfigurationValidation(t *testing.T) {
	for _, cfg := range []Config{{Role: "bad"}, {Role: "host", TCPPort: 0}, {Role: "guest", ListenPort: 65536}, {Role: "host", TCPPort: 25565, UDPPort: -1}} {
		if _, err := Start(context.Background(), &directNetwork{}, cfg); err == nil {
			t.Errorf("错误接受配置 %+v", cfg)
		}
	}
}

func TestRejectUnauthorizedChannels(t *testing.T) {
	hostNetwork, guestNetwork := peerPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	host, err := Start(ctx, hostNetwork, Config{Role: "host", TCPPort: freeTCPPort(t), UDPPort: 12345})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	closed := make(chan string, 3)
	hostNetwork.pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		peer := hostNetwork.other
		if dc.Label() == tcpPrefix+"00000000000000000000000000000000" {
			peer.Role = "host"
		}
		host.Handle(peer, dc)
	})
	for _, label := range []string{"arbitrary/service", tcpPrefix + "00000000000000000000000000000000", udpPrefix + "11111111111111111111111111111111"} {
		dc, err := guestNetwork.pc.CreateDataChannel(label, nil)
		if err != nil {
			t.Fatal(err)
		}
		dc.OnClose(func() { closed <- label })
	}
	for count := 0; count < 3; count++ {
		select {
		case <-closed:
		case <-time.After(3 * time.Second):
			t.Fatal("未关闭未知、角色伪造或错误可靠性通道")
		}
	}
	host.mu.Lock()
	count := len(host.sessions)
	host.mu.Unlock()
	if count != 0 {
		t.Fatalf("拒绝的通道仍占用业务资源：%d", count)
	}
}

func TestMinecraftMulticastRelay(t *testing.T) {
	interfaceName := os.Getenv("LANLINK_MULTICAST_INTERFACE")
	if interfaceName == "" {
		t.Skip("设置 LANLINK_MULTICAST_INTERFACE 显式启用依赖本机网卡/防火墙的组播集成测试")
	}
	iface, err := net.InterfaceByName(interfaceName)
	if err != nil {
		t.Fatal(err)
	}
	announcements, err := net.ListenMulticastUDP("udp4", iface, multicastAddress)
	if err != nil {
		t.Fatal(err)
	}
	defer announcements.Close()
	if err = ipv4.NewPacketConn(announcements).SetMulticastLoopback(true); err != nil {
		t.Fatal(err)
	}
	hostNetwork, guestNetwork := peerPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	game, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer game.Close()
	hostPort := game.Addr().(*net.TCPAddr).Port
	go func() {
		conn, acceptErr := game.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		buffer := make([]byte, 4)
		if _, readErr := io.ReadFull(conn, buffer); readErr == nil && string(buffer) == "ping" {
			_, _ = conn.Write([]byte("pong"))
		}
	}()
	host, err := Start(ctx, hostNetwork, Config{Role: "host", TCPPort: 25565, Discovery: true, AutoTarget: true, Log: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	guestPort := freeTCPPort(t)
	guest, err := Start(ctx, guestNetwork, Config{Role: "guest", ListenPort: guestPort, Discovery: true, Log: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	defer guest.Close()
	hostNetwork.pc.OnDataChannel(func(dc *webrtc.DataChannel) { host.Handle(hostNetwork.other, dc) })
	guestNetwork.pc.OnDataChannel(func(dc *webrtc.DataChannel) { guest.Handle(guestNetwork.other, dc) })
	sender, err := net.ListenUDP("udp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sender.Close()
	packetConn := ipv4.NewPacketConn(sender)
	if err = packetConn.SetMulticastInterface(iface); err != nil {
		t.Fatal(err)
	}
	if err = packetConn.SetMulticastLoopback(true); err != nil {
		t.Fatal(err)
	}
	if err = packetConn.SetMulticastTTL(1); err != nil {
		t.Fatal(err)
	}
	if target, ok := host.gameTarget(); ok {
		t.Fatalf("未收到公告前没有可用目标，实际为 %q", target)
	}
	_ = announcements.SetReadDeadline(time.Now().Add(2 * mcExpiry))
	if _, err = sender.WriteToUDP([]byte(fmt.Sprintf("[MOTD]LanLink multicast test[/MOTD][AD]%d[/AD]", hostPort)), multicastAddress); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("[MOTD]LanLink multicast test[/MOTD][AD]%d[/AD]%s", guestPort, mcRelaySuffix)
	buffer := make([]byte, 2048)
	var first time.Time
	var firstSource string
	for {
		n, address, readErr := announcements.ReadFromUDP(buffer)
		if readErr != nil {
			t.Fatalf("未收到两轮改写后的本机组播公告：%v", readErr)
		}
		if string(buffer[:n]) != want {
			continue
		}
		if !first.IsZero() {
			if address.IP.String() == firstSource && time.Since(first) >= time.Second {
				t.Logf("在 %s 上连续收到改写公告，间隔 %v", firstSource, time.Since(first))
				break
			}
			continue
		}
		first, firstSource = time.Now(), address.IP.String()
		if !localTCPSource(&net.TCPAddr{IP: address.IP}, guest.localIPs) {
			t.Fatalf("公告来源地址无法通过本机 TCP 来源检查：%s", address)
		}
		conn, dialErr := net.DialTimeout("tcp4", net.JoinHostPort(firstSource, fmt.Sprint(guestPort)), 5*time.Second)
		if dialErr != nil {
			t.Fatalf("无法连接公告中的本机地址：%v", dialErr)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := conn.Write([]byte("ping")); err != nil {
			t.Fatal(err)
		}
		reply := make([]byte, 4)
		if _, err := io.ReadFull(conn, reply); err != nil || string(reply) != "pong" {
			t.Fatalf("公告地址不能访问实际隧道：%q %v", reply, err)
		}
		_ = conn.Close()
	}
	deadline := time.Now().Add(mcExpiry + mcInterval)
	for time.Now().Before(deadline) {
		if target, ok := host.gameTarget(); !ok {
			return
		} else if target != game.Addr().String() {
			t.Fatalf("房主误把访客的重播端口当作新目标：%s", target)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("停止发送原始公告后自动目标未过期")
}
