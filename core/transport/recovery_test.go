package transport

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pion/webrtc/v4"
)

// 本机信令替身保留临时成员身份，测试真正的 Pion 数据流而不访问公网 TURN。
type recoveryHarness struct {
	base          string
	mu            sync.Mutex
	members       map[string]recoveryMember
	next          int
	iceServers    []webrtc.ICEServer
	blocked       bool
	blockStatus   int
	dropOfferOnce bool
	iceGate       <-chan struct{}
	offers        int
	resumes       int
	turnRequests  int
}
type recoveryMember struct {
	info PeerInfo
	ws   *websocket.Conn
}

const recoveryToken = "test-only-temporary-member-token-1234567890"

func newRecoveryHarness(t *testing.T) *recoveryHarness {
	t.Helper()
	h := &recoveryHarness{members: make(map[string]recoveryMember), iceServers: []webrtc.ICEServer{{URLs: []string{"turn:127.0.0.1:9?transport=udp"}, Username: "test", Credential: "temporary"}}}
	server := httptest.NewServer(http.HandlerFunc(h.serve))
	h.base = server.URL
	t.Cleanup(server.Close)
	return h
}

func (h *recoveryHarness) serve(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path == "/turn-credentials" {
		h.mu.Lock()
		h.turnRequests++
		h.mu.Unlock()
		if req.Header.Get("Authorization") != "Bearer "+recoveryToken {
			http.Error(w, "未授权", 401)
			return
		}
		h.mu.Lock()
		servers := h.iceServers
		h.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(credentials{Version: 1, TTL: 3600, ICEServers: servers})
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if req.URL.Query().Get("resume") != "" {
		h.resumes++
	}
	if h.blocked {
		status := h.blockStatus
		if status == 0 {
			status = 503
		}
		http.Error(w, "模拟信令离线", status)
		return
	}
	id := req.URL.Query().Get("resume")
	if id != "" {
		if _, ok := h.members[id]; !ok || req.Header.Get("Authorization") != "Bearer "+recoveryToken {
			http.Error(w, "恢复凭证错误", 401)
			return
		}
	} else {
		id = fmt.Sprintf("peer-%d", h.next)
		h.next++
	}
	ws, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	info := PeerInfo{ID: id, Role: req.URL.Query().Get("role")}
	existing := []PeerInfo{}
	for other, m := range h.members {
		if other != id {
			existing = append(existing, m.info)
		}
	}
	ctx := context.Background()
	if err := wsjson.Write(ctx, ws, message{Version: 1, Type: "join", Self: id, Host: "peer-0", Token: recoveryToken, Peers: existing}); err != nil {
		ws.CloseNow()
		return
	}
	for other, m := range h.members {
		if other != id && m.ws != nil {
			_ = wsjson.Write(ctx, m.ws, message{Version: 1, Type: "join", Peer: &info})
		}
	}
	if old := h.members[id].ws; old != nil {
		old.CloseNow()
	}
	h.members[id] = recoveryMember{info, ws}
	go h.read(ctx, id, ws)
}

func (h *recoveryHarness) read(ctx context.Context, id string, ws *websocket.Conn) {
	defer ws.CloseNow()
	defer func() {
		h.mu.Lock()
		m := h.members[id]
		if m.ws == ws {
			m.ws = nil
			h.members[id] = m
		}
		h.mu.Unlock()
	}()
	for {
		var m message
		if wsjson.Read(ctx, ws, &m) != nil {
			return
		}
		if m.Type == "leave" {
			return
		}
		h.mu.Lock()
		if m.Type == "offer" {
			h.offers++
			if h.dropOfferOnce {
				h.dropOfferOnce = false
				h.mu.Unlock()
				return
			}
		}
		target, iceGate := h.members[m.To], h.iceGate
		h.mu.Unlock()
		if m.Type == "ice" && iceGate != nil {
			<-iceGate
		}
		if target.ws != nil {
			m.From = id
			_ = wsjson.Write(ctx, target.ws, m)
		}
	}
}

func (h *recoveryHarness) connect(t *testing.T, ctx context.Context, role string, log func(string, ...any), onChannel func(PeerInfo, *webrtc.DataChannel)) *Room {
	t.Helper()
	r, err := Connect(ctx, Config{SignalURL: h.base, Room: "123456", Role: role, HostToken: recoveryToken, Log: log, OnChannel: onChannel})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return r
}

func await(t *testing.T, ctx context.Context, condition func() bool, detail string) {
	t.Helper()
	for !condition() {
		select {
		case <-ctx.Done():
			t.Fatal(detail)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestPingSignalRecoveryAndICERestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h := newRecoveryHarness(t)
	var mu sync.Mutex
	counts := map[string]int{}
	log := func(side string) func(string, ...any) {
		return func(format string, args ...any) {
			line := fmt.Sprintf(format, args...)
			if strings.Contains(line, "ping RTT") {
				mu.Lock()
				counts[side]++
				mu.Unlock()
			}
		}
	}
	got := make(chan string, 16)
	host := h.connect(t, ctx, "host", log("host"), func(_ PeerInfo, dc *webrtc.DataChannel) {
		dc.OnMessage(func(m webrtc.DataChannelMessage) { got <- string(m.Data) })
	})
	guest := h.connect(t, ctx, "guest", log("guest"), nil)
	await(t, ctx, func() bool { mu.Lock(); defer mu.Unlock(); return counts["host"] > 0 && counts["guest"] > 0 }, "双方没有收到 ping RTT")
	dc, err := guest.Open(ctx, host.SelfID(), "recovery-test", nil)
	if err != nil {
		t.Fatal(err)
	}
	await(t, ctx, func() bool { return dc.ReadyState() == webrtc.DataChannelStateOpen }, "测试数据通道未打开")
	send := func(text string) {
		t.Helper()
		if err := dc.SendText(text); err != nil {
			t.Fatal(err)
		}
		select {
		case actual := <-got:
			if actual != text {
				t.Fatalf("数据不一致 %s", actual)
			}
		case <-ctx.Done():
			t.Fatal("P2P 数据未送达")
		}
	}
	send("before")
	h.mu.Lock()
	h.blocked = true
	for _, m := range h.members {
		if m.ws != nil {
			m.ws.CloseNow()
		}
	}
	h.mu.Unlock()
	await(t, ctx, func() bool {
		host.mu.RLock()
		defer host.mu.RUnlock()
		guest.mu.RLock()
		defer guest.mu.RUnlock()
		return host.ws == nil && guest.ws == nil
	}, "客户端没有检测到信令断开")
	send("offline")
	select {
	case <-host.Done():
		t.Fatal("断信令关闭了房间")
	default:
	}
	h.mu.Lock()
	h.blocked = false
	h.mu.Unlock()
	await(t, ctx, func() bool {
		host.mu.RLock()
		defer host.mu.RUnlock()
		guest.mu.RLock()
		defer guest.mu.RUnlock()
		return host.ws != nil && guest.ws != nil
	}, "信令未自动恢复")
	send("resumed")
	host.mu.RLock()
	p := host.peers[guest.SelfID()]
	host.mu.RUnlock()
	before := p.pc.LocalDescription().SDP
	if err := host.offer(p, true); err != nil {
		t.Fatal(err)
	}
	await(t, ctx, func() bool {
		return p.pc.SignalingState() == webrtc.SignalingStateStable && p.pc.ICEConnectionState() == webrtc.ICEConnectionStateConnected && p.pc.LocalDescription().SDP != before
	}, "ICE restart 协商未恢复连接")
	send("restarted")
	if err := guest.handle(message{Type: "leave", From: host.self, Reason: "timeout"}); err != nil {
		t.Fatal(err)
	}
	guest.mu.RLock()
	retained := guest.peers[host.self]
	guest.mu.RUnlock()
	if retained == nil || retained.listed {
		t.Fatal("信令超时未保留且释放成员名额")
	}
	send("host-signal-timeout")
	if err := host.reconcilePeers(nil); err != nil {
		t.Fatal(err)
	}
	send("absent-from-roster")
	if err := guest.handle(message{Type: "leave", From: host.self, Reason: "left"}); err == nil {
		t.Fatal("房主主动离开没有结束本局")
	}
}

func TestSlowICEChecksAreNotRestarted(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	h := newRecoveryHarness(t)
	gate := make(chan struct{})
	h.mu.Lock()
	h.iceGate = gate
	h.mu.Unlock()
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	host := h.connect(t, ctx, "host", nil, nil)
	guest := h.connect(t, ctx, "guest", nil, nil)

	var p *peer
	await(t, ctx, func() bool {
		host.mu.RLock()
		p = host.peers[guest.self]
		host.mu.RUnlock()
		return p != nil && p.pc.SignalingState() == webrtc.SignalingStateStable && p.pc.ICEConnectionState() == webrtc.ICEConnectionStateChecking
	}, "未进入等待候选的 ICE 检查阶段")
	ice := p.pc.SCTP().Transport().ICETransport()
	initial, err := ice.GetLocalParameters()
	if err != nil {
		t.Fatal(err)
	}
	// 候选晚于第一次重试到达时，原 ICE 检查仍应继续。
	time.Sleep(3 * time.Second)
	current, err := ice.GetLocalParameters()
	if err != nil {
		t.Fatal(err)
	}
	if initial.UsernameFragment != current.UsernameFragment {
		t.Fatal("ICE 检查未失败就被重启")
	}
	release()
	await(t, ctx, func() bool {
		return p.pc.ConnectionState() == webrtc.PeerConnectionStateConnected
	}, "放行晚到的 ICE 候选后没有连通")
}

func TestLostInitialOfferIsAutomaticallyReplayed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h := newRecoveryHarness(t)
	h.dropOfferOnce = true
	logs := make(chan struct{}, 4)
	host := h.connect(t, ctx, "host", func(format string, _ ...any) {
		if strings.Contains(format, "ping RTT") {
			select {
			case logs <- struct{}{}:
			default:
			}
		}
	}, nil)
	guest := h.connect(t, ctx, "guest", nil, nil)
	select {
	case <-logs:
	case <-ctx.Done():
		t.Fatal("初次 offer 丢失后未自动恢复")
	}
	h.mu.Lock()
	offers, resumes := h.offers, h.resumes
	h.mu.Unlock()
	if offers < 2 || resumes < 1 || host.self != "peer-0" || guest.self != "peer-1" {
		t.Fatalf("未用原身份重发初始协商 offers=%d resumes=%d", offers, resumes)
	}
}

func TestResumeReconcilesFullRoster(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r := &Room{ctx: ctx, cancel: cancel, cfg: Config{Log: func(string, ...any) {}}, self: "z-self", host: "a0", peers: make(map[string]*peer), done: make(chan struct{}), send: make(chan message, 256)}
	defer r.Close()
	var infos []PeerInfo
	for i := 0; i < 7; i++ {
		info := PeerInfo{ID: fmt.Sprintf("a%d", i), Role: "guest"}
		if i == 0 {
			info.Role = "host"
		}
		if err := r.addPeer(info); err != nil {
			t.Fatal(err)
		}
		infos = append(infos, info)
	}
	infos[6] = PeerInfo{ID: "new-guest", Role: "guest"}
	if err := r.reconcilePeers(infos); err != nil {
		t.Fatal(err)
	}
	if len(r.peers) != 7 || r.peers["a6"] != nil || r.peers["new-guest"] == nil {
		t.Fatal("满员快照未清理离开的成员并接受新成员")
	}
}

func TestExpiredSignalSessionKeepsP2P(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	h := newRecoveryHarness(t)
	got := make(chan string, 1)
	host := h.connect(t, ctx, "host", nil, func(_ PeerInfo, dc *webrtc.DataChannel) {
		dc.OnMessage(func(m webrtc.DataChannelMessage) { got <- string(m.Data) })
	})
	guest := h.connect(t, ctx, "guest", nil, nil)
	dc, err := guest.Open(ctx, host.self, "expiry-test", nil)
	if err != nil {
		t.Fatal(err)
	}
	await(t, ctx, func() bool { return dc.ReadyState() == webrtc.DataChannelStateOpen }, "数据通道未打开")
	h.mu.Lock()
	h.blocked = true
	h.blockStatus = 401
	h.members[host.self].ws.CloseNow()
	h.mu.Unlock()
	await(t, ctx, func() bool { host.mu.RLock(); defer host.mu.RUnlock(); return host.signalExpired }, "401未停止原会话的恢复")
	if err := dc.SendText("still-p2p"); err != nil {
		t.Fatal(err)
	}
	select {
	case msg := <-got:
		if msg != "still-p2p" {
			t.Fatal(msg)
		}
	case <-ctx.Done():
		t.Fatal("信令过期关闭了P2P")
	}
	select {
	case <-host.Done():
		t.Fatal("信令过期关闭了房间")
	default:
	}
}
