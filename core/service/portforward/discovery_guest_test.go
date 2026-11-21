package portforward

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestGuestDiscoveryConcurrentChannels(t *testing.T) {
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{ctx: ctx, cancel: cancel, cfg: Config{ListenPort: 25565},
		sessions: make(map[*webrtc.DataChannel]*session), discovery: make(map[string]*session)}
	defer s.Close()
	var channels []*webrtc.DataChannel
	for i := 0; i < 2; i++ {
		dc, err := pc.CreateDataChannel(mcLabel, nil)
		if err != nil {
			t.Fatal(err)
		}
		channels = append(channels, dc)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, dc := range channels {
		wg.Add(1)
		go func(dc *webrtc.DataChannel) {
			defer wg.Done()
			<-start
			s.receiveDiscovery("host", dc)
		}(dc)
	}
	close(start)
	wg.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.discovery) != 1 || len(s.sessions) != 1 {
		t.Fatalf("并发通道数异常：discovery=%d sessions=%d", len(s.discovery), len(s.sessions))
	}
}

func TestGuestAnnouncementExpiryAndRelayMarker(t *testing.T) {
	var latest guestAnnouncement
	now := time.Now()
	first := []byte("[MOTD]first[/MOTD][AD]1234[/AD]")
	second := []byte("[MOTD]second[/MOTD][AD]5678[/AD]")
	latest.set(first, now)
	latest.set(second, now.Add(time.Second))
	got := latest.current(now.Add(mcExpiry))
	if string(got) != string(second) {
		t.Fatalf("最新公告 = %q", got)
	}
	rebroadcast := guestBroadcastPacket(got)
	if string(rebroadcast) != string(second)+mcRelaySuffix || string(got) != string(second) {
		t.Fatalf("本机公告标记错误或修改了原公告：%q / %q", rebroadcast, got)
	}
	if _, ok := rewriteAnnouncement(rebroadcast, 0, 5678); ok {
		t.Fatal("房主解析器不能接受访客重播公告")
	}
	if got = latest.current(now.Add(time.Second + mcExpiry)); got != nil {
		t.Fatalf("过期公告仍有效：%q", got)
	}
}

func TestGuestDiscoveryRejectsDuplicateAndAllowsReconnect(t *testing.T) {
	host, guest := peerPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{ctx: ctx, cancel: cancel, cfg: Config{ListenPort: 25565},
		sessions: make(map[*webrtc.DataChannel]*session), discovery: make(map[string]*session)}
	t.Cleanup(s.Close)
	guest.pc.OnDataChannel(func(dc *webrtc.DataChannel) { s.receiveDiscovery("host", dc) })
	open := func() (*webrtc.DataChannel, <-chan struct{}, <-chan struct{}) {
		t.Helper()
		dc, err := host.pc.CreateDataChannel(mcLabel, nil)
		if err != nil {
			t.Fatal(err)
		}
		opened, closed := make(chan struct{}), make(chan struct{})
		dc.OnOpen(func() { close(opened) })
		dc.OnClose(func() { close(closed) })
		return dc, opened, closed
	}
	wait := func(ch <-chan struct{}, description string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("等待%s超时", description)
		}
	}
	first, firstOpen, firstClosed := open()
	wait(firstOpen, "首个通道打开")
	_, _, duplicateClosed := open()
	wait(duplicateClosed, "重复通道关闭")
	if err := first.Send([]byte("invalid")); err != nil {
		t.Fatal(err)
	}
	wait(firstClosed, "非法公告通道关闭")
	replacement, replacementOpen, replacementClosed := open()
	wait(replacementOpen, "重连通道打开")
	if err := replacement.Send([]byte("invalid")); err != nil {
		t.Fatal(err)
	}
	wait(replacementClosed, "重连通道关闭")
}

func TestGuestDetectedWorlds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	channel := &session{ctx: ctx}
	s := &Service{cfg: Config{Role: "guest"}, discovery: map[string]*session{"host": channel}}
	packet, ok := rewriteAnnouncement([]byte("[MOTD]山谷[/MOTD][AD]12345[/AD]"), 0, 25565)
	if !ok {
		t.Fatal("无法重写公告")
	}
	channel.announcement.set(packet, time.Now())
	if worlds := s.DetectedWorlds(); len(worlds) != 1 || worlds[0] != (World{MOTD: "山谷", Port: 25565}) {
		t.Fatalf("访客公告快照错误：%v", worlds)
	}
	cancel()
	if len(s.DetectedWorlds()) != 0 {
		t.Fatal("已断开的通道仍提供公告")
	}
}
