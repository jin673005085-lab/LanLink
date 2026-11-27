package transport

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestDirectOnlyDataChannel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	h := newRecoveryHarness(t)
	received := make(chan string, 1)
	connect := func(role string) *Room {
		r, err := Connect(ctx, Config{SignalURL: h.base, Room: "123456", Role: role, HostToken: recoveryToken, DirectOnly: true,
			OnChannel: func(_ PeerInfo, dc *webrtc.DataChannel) {
				dc.OnMessage(func(m webrtc.DataChannelMessage) { received <- string(m.Data) })
			}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(r.Close)
		return r
	}
	host, guest := connect("host"), connect("guest")
	for _, room := range []*Room{host, guest} {
		if len(room.servers) != 1 || !slices.Equal(room.servers[0].URLs, stunICEServer().URLs) {
			t.Fatalf("direct ICE must gather fresh-port mappings using STUN only: %v", room.servers)
		}
		await(t, ctx, func() bool {
			peers := room.Stats().Peers
			return len(peers) == 1 && peers[0].Route == "direct"
		}, "未选中直连路径")
	}
	dc, err := guest.Open(ctx, host.SelfID(), "direct-test", nil)
	if err != nil {
		t.Fatal(err)
	}
	await(t, ctx, func() bool { return dc.ReadyState() == webrtc.DataChannelStateOpen }, "直连数据通道未打开")
	const payload = "direct data"
	if err := dc.SendText(payload); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-received:
		if got != payload {
			t.Fatalf("数据不一致：%q", got)
		}
	case <-ctx.Done():
		t.Fatal("直连数据未送达")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.turnRequests != 0 {
		t.Fatalf("仅直连请求了 %d 次 TURN 凭证", h.turnRequests)
	}
}

func TestDirectOnlyRejectsUnmarkedSDPAndEmbeddedRelay(t *testing.T) {
	r := &Room{cfg: Config{DirectOnly: true}}
	desc := webrtc.SessionDescription{SDP: "v=0\r\no=- 1 1 IN IP4 0.0.0.0\r\ns=-\r\nt=0 0\r\nm=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\n"}
	if err := r.checkDirectPolicy(&desc); err == nil || !strings.Contains(err.Error(), "策略不匹配") {
		t.Fatalf("未识别不匹配的策略：%v", err)
	}
	desc.SDP += "a=" + directSDPAttribute + "\r\n"
	if err := r.checkDirectPolicy(&desc); err != nil {
		t.Fatalf("拒绝了仅直连：%v", err)
	}
	const relay = "1 1 udp 16777215 192.0.2.1 50000 typ relay raddr 192.0.2.2 rport 50001"
	if !relayCandidate("candidate:"+relay) || relayCandidate("candidate:1 1 udp 1 192.0.2.1 50000 typ host") {
		t.Fatal("未正确区分 trickle ICE 候选")
	}
	desc.SDP += "a=candidate:" + relay + "\r\n"
	if err := r.checkDirectPolicy(&desc); err == nil || !strings.Contains(err.Error(), "中继候选") {
		t.Fatalf("接受了 SDP 中的中继候选：%v", err)
	}
}
