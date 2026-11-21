package transport

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/turn/v5"
	"github.com/pion/webrtc/v4"
)

// 真实本机 TURN allocation 和加密数据流；不证明 Cloudflare 公网账户或 NAT 可用。
func TestForceRelayWithLocalTURN(t *testing.T) {
	listener, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	const username, password, realm = "local-test", "temporary-test-password", "lanlink-test"
	server, err := turn.NewServer(turn.ServerConfig{
		Realm: realm,
		AuthHandler: func(request *turn.RequestAttributes) (string, []byte, bool) {
			return username, turn.GenerateAuthKey(username, realm, password), request.Username == username
		},
		PacketConnConfigs: []turn.PacketConnConfig{{
			PacketConn: listener,
			RelayAddressGenerator: &turn.RelayAddressGeneratorStatic{
				RelayAddress: net.IPv4(127, 0, 0, 1), Address: "127.0.0.1",
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	h := newRecoveryHarness(t)
	h.iceServers = []webrtc.ICEServer{{URLs: []string{"turn:" + listener.LocalAddr().String() + "?transport=udp"}, Username: username, Credential: password}}
	t.Run("独立中继诊断", func(t *testing.T) {
		harness := newRecoveryHarness(t)
		harness.iceServers = h.iceServers
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			switch req.URL.Path {
			case "/rooms":
				if req.Method != http.MethodPost {
					t.Error("预期 POST 创建诊断房间")
					http.Error(w, "不支持的方法", 405)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"v": 1, "room": "123456", "hostToken": recoveryToken})
			case "/ws":
				if req.Header.Get("Authorization") != "Bearer "+recoveryToken {
					http.Error(w, "缺少房主凭证", 401)
					return
				}
				harness.serve(w, req)
			default:
				harness.serve(w, req)
			}
		}))
		defer server.Close()
		if elapsed, err := ProbeTURN(ctx, server.URL); err != nil || elapsed <= 0 {
			t.Fatalf("诊断无法验证有效 TURN：%v", err)
		}
		bad := append([]webrtc.ICEServer(nil), h.iceServers...)
		bad[0].Credential = "invalid-test-credential"
		invalid, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		if _, err := probeRelayCandidate(invalid, bad); err == nil {
			t.Fatal("错误的 TURN 密码不应分配成功")
		}
	})
	var hostRTT, guestRTT atomic.Int32
	logRTT := func(count *atomic.Int32) func(string, ...any) {
		return func(format string, args ...any) {
			if strings.Contains(fmt.Sprintf(format, args...), "ping RTT") {
				count.Add(1)
			}
		}
	}
	got := make(chan string, 1)
	connect := func(role string, log func(string, ...any)) *Room {
		r, err := Connect(ctx, Config{SignalURL: h.base, Room: "123456", Role: role, HostToken: recoveryToken, RelayOnly: true, Log: log,
			OnChannel: func(_ PeerInfo, dc *webrtc.DataChannel) {
				dc.OnMessage(func(message webrtc.DataChannelMessage) {
					select {
					case got <- string(message.Data):
					case <-ctx.Done():
					}
				})
			}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(r.Close)
		return r
	}
	host := connect("host", logRTT(&hostRTT))
	guest := connect("guest", logRTT(&guestRTT))
	await(t, ctx, func() bool { return hostRTT.Load() > 0 && guestRTT.Load() > 0 }, "真实 TURN 未收到双方 RTT")
	for _, room := range []*Room{host, guest} {
		room.mu.RLock()
		for _, peer := range room.peers {
			pair, err := peer.pc.SCTP().Transport().ICETransport().GetSelectedCandidatePair()
			if err != nil || pair == nil || pair.Local.Typ != webrtc.ICECandidateTypeRelay || pair.Remote.Typ != webrtc.ICECandidateTypeRelay {
				room.mu.RUnlock()
				t.Fatalf("强制中继选中了非 relay 候选：%v, %v", pair, err)
			}
		}
		room.mu.RUnlock()
	}
	dc, err := guest.Open(ctx, host.SelfID(), "relay-payload", nil)
	if err != nil {
		t.Fatal(err)
	}
	await(t, ctx, func() bool { return dc.ReadyState() == webrtc.DataChannelStateOpen }, "中继业务通道未打开")
	if err = dc.SendText("LanLink TURN payload"); err != nil {
		t.Fatal(err)
	}
	select {
	case actual := <-got:
		if actual != "LanLink TURN payload" {
			t.Fatalf("中继数据错误：%q", actual)
		}
	case <-ctx.Done():
		t.Fatal("中继业务数据未送达")
	}
}
