package portforward

import (
	"context"
	"net"
	"os"
	"testing"
	"time"

	"golang.org/x/net/ipv4"
)

func TestHostDiscoveryTargetAndSource(t *testing.T) {
	localIPs := map[string]struct{}{"192.168.1.5": {}}
	local := &net.UDPAddr{IP: net.ParseIP("192.168.1.5")}
	remote := &net.UDPAddr{IP: net.ParseIP("192.168.1.6")}
	first := []byte("[MOTD]世界[/MOTD][AD]12345[/AD]")
	second := []byte("[MOTD]其他世界[/MOTD][AD]23456[/AD]")
	s := &Service{cfg: Config{Role: "host", AutoTarget: true}}
	if _, ok := s.gameTarget(); ok {
		t.Fatal("没有公告时不能选择目标")
	}
	if s.acceptHostAnnouncement(first, remote, localIPs) {
		t.Fatal("错误接受其他设备的公告")
	}
	if s.acceptHostAnnouncement(append(append([]byte(nil), first...), []byte("[LanLink]")...), local, localIPs) {
		t.Fatal("错误接受访客重播公告")
	}
	if !s.acceptHostAnnouncement(first, local, localIPs) {
		t.Fatal("未接受本机公告")
	}
	if s.acceptHostAnnouncement(second, local, localIPs) {
		t.Fatal("首个世界仍有效时切换了目标")
	}
	if target, ok := s.gameTarget(); !ok || target != "127.0.0.1:12345" {
		t.Fatalf("目标错误：%q %v", target, ok)
	}
	worlds := s.DetectedWorlds()
	if len(worlds) != 1 || worlds[0] != (World{MOTD: "世界", Port: 12345}) {
		t.Fatalf("公告快照错误：%v", worlds)
	}
	s.hostAnnouncementAt = time.Now().Add(-mcExpiry - time.Second)
	if len(s.DetectedWorlds()) != 0 {
		t.Fatal("过期公告仍出现在快照中")
	}
	if _, ok := s.gameTarget(); ok {
		t.Fatal("过期公告仍然有效")
	}
	if !s.acceptHostAnnouncement(second, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 2)}, localIPs) {
		t.Fatal("过期后未接受新的本机公告")
	}
	if target, ok := s.gameTarget(); !ok || target != "127.0.0.1:23456" {
		t.Fatalf("新目标错误：%q %v", target, ok)
	}
	manual := &Service{cfg: Config{Target: "127.0.0.1:12345", TCPPort: 12345}}
	if manual.acceptHostAnnouncement(second, local, localIPs) || !manual.acceptHostAnnouncement(first, local, localIPs) {
		t.Fatal("手动模式未按端口过滤")
	}
	if target, ok := manual.gameTarget(); !ok || target != manual.cfg.Target {
		t.Fatalf("手动目标错误：%q %v", target, ok)
	}
}

func TestHostDiscoveryMulticast(t *testing.T) {
	name := os.Getenv("LANLINK_MULTICAST_INTERFACE")
	if name == "" {
		t.Skip("设置 LANLINK_MULTICAST_INTERFACE 启用本机组播测试")
	}
	iface, err := net.InterfaceByName(name)
	if err != nil {
		t.Fatal(err)
	}
	other, err := net.ListenMulticastUDP("udp4", iface, multicastAddress)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{ctx: ctx, cancel: cancel, network: &directNetwork{}, iface: iface, cfg: Config{Role: "host", AutoTarget: true}}
	if err := s.startDiscovery(); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sender, err := net.ListenUDP("udp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sender.Close()
	packet := ipv4.NewPacketConn(sender)
	if err := packet.SetMulticastInterface(iface); err != nil {
		t.Fatal(err)
	}
	if err := packet.SetMulticastLoopback(true); err != nil {
		t.Fatal(err)
	}
	if _, err := sender.WriteToUDP([]byte("[MOTD]本机测试[/MOTD][AD]54321[/AD]"), multicastAddress); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if target, ok := s.gameTarget(); ok && target == "127.0.0.1:54321" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("未收到本机 Minecraft 公告或未设置目标")
}

func TestParseHostAnnouncement(t *testing.T) {
	motd, port, ok := parseAnnouncement([]byte("[MOTD]朋友的世界[/MOTD][AD]65535[/AD]"))
	if !ok || motd != "朋友的世界" || port != 65535 {
		t.Fatalf("解析错误：%q %d %v", motd, port, ok)
	}
	for _, text := range []string{
		"[MOTD]x[/MOTD][AD]0[/AD]", "[MOTD]x[/MOTD][AD]65536[/AD]",
		"[MOTD]x[/MOTD][AD]+1[/AD]", "[MOTD]x[/MOTD][AD]1[/AD][LanLink]",
	} {
		if _, _, ok := parseAnnouncement([]byte(text)); ok {
			t.Errorf("错误接受公告 %q", text)
		}
	}
}
