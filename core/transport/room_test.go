package transport

import (
	"context"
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

func TestSignalURLBoundary(t *testing.T) {
	for _, raw := range []string{"http://example.com", "https://user:pass@example.com", "https://example.com/path", "https://example.com?token=secret", "file:///foo", "https://example.com#fragment"} {
		if _, err := signalBase(raw); err == nil {
			t.Errorf("接受了非法地址 %s", raw)
		}
	}
	for _, raw := range []string{"https://example.com/", "http://127.0.0.1:8787", "http://localhost:8787"} {
		if _, err := signalBase(raw); err != nil {
			t.Fatal(err)
		}
	}
	for _, code := range []string{"", "12345", "1234567", "１２３４５６", "12345a"} {
		if validRoom(code) {
			t.Errorf("接受非法房间码 %q", code)
		}
	}
}

func TestJoinDisplaysServerChineseError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(409)
		fmt.Fprint(w, `{"message":"房主尚未上线，请稍后重试"}`)
	}))
	defer server.Close()
	_, err := Connect(context.Background(), Config{SignalURL: server.URL, Room: "123456", Role: "guest"})
	if err == nil || !strings.Contains(err.Error(), "房主尚未上线") {
		t.Fatalf("错误没有保留服务端中文提示：%v", err)
	}
}

func TestThreePeerMesh(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	type member struct {
		info PeerInfo
		ws   *websocket.Conn
	}
	var mu sync.Mutex
	members := map[string]member{}
	next := 0
	token := strings.Repeat("t", 40)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/turn-credentials" {
			if req.Header.Get("Authorization") != "Bearer "+token {
				http.Error(w, "未授权", 401)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"v":1,"ttl":3600,"iceServers":[{"urls":["turn:127.0.0.1:9?transport=udp"],"username":"test","credential":"temporary"}]}`)
			return
		}
		ws, err := websocket.Accept(w, req, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		mu.Lock()
		id := fmt.Sprintf("peer-%d", next)
		next++
		info := PeerInfo{ID: id, Role: req.URL.Query().Get("role")}
		existing := []PeerInfo{}
		for _, m := range members {
			existing = append(existing, m.info)
		}
		if err := wsjson.Write(ctx, ws, message{Version: 1, Type: "join", Self: id, Host: "peer-0", Token: token, Peers: existing}); err != nil {
			mu.Unlock()
			return
		}
		for _, m := range members {
			_ = wsjson.Write(ctx, m.ws, message{Version: 1, Type: "join", Peer: &info})
		}
		members[id] = member{info, ws}
		mu.Unlock()
		defer func() { mu.Lock(); delete(members, id); mu.Unlock() }()
		for {
			var msg message
			if wsjson.Read(ctx, ws, &msg) != nil {
				return
			}
			mu.Lock()
			target, ok := members[msg.To]
			mu.Unlock()
			if ok {
				msg.From = id
				_ = wsjson.Write(ctx, target.ws, msg)
			}
		}
	}))
	defer server.Close()
	got := make(chan string, 8)
	streams := make(chan string, 16)
	closed := make(chan string, 16)
	var rooms []*Room
	defer func() {
		for _, r := range rooms {
			r.Close()
		}
	}()
	for i := 0; i < 3; i++ {
		receiver := i
		role := "guest"
		if i == 0 {
			role = "host"
		}
		r, err := Connect(ctx, Config{SignalURL: server.URL, Room: "123456", Role: role, HostToken: token, OnStream: func(peer PeerInfo, dc *webrtc.DataChannel) {
			key := fmt.Sprintf("%s>%d/%t", peer.ID, receiver, dc.Ordered())
			if !validStream(dc) {
				t.Errorf("流的可靠性设置无效：%s", key)
			}
			dc.OnMessage(func(m webrtc.DataChannelMessage) { streams <- key + ":" + string(m.Data) })
			dc.OnClose(func() { closed <- key })
		}, OnChannel: func(_ PeerInfo, dc *webrtc.DataChannel) {
			dc.OnMessage(func(m webrtc.DataChannelMessage) { got <- string(m.Data) })
		}})
		if err != nil {
			t.Fatal(err)
		}
		rooms = append(rooms, r)
	}
	for {
		all := true
		for _, r := range rooms {
			r.mu.RLock()
			if len(r.peers) != 2 {
				all = false
			}
			for _, p := range r.peers {
				if p.pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
					all = false
				}
			}
			r.mu.RUnlock()
		}
		if all {
			break
		}
		select {
		case <-ctx.Done():
			for _, r := range rooms {
				t.Logf("room %s err %v peers %v", r.self, r.Err(), r.Peers())
			}
			t.Fatal("三人全连接超时")
		case <-time.After(20 * time.Millisecond):
		}
	}
	// Verify both reliability modes in both directions for every pair.
	opened := make(map[string]*webrtc.DataChannel)
	want := make(map[string]bool)
	for from, r := range rooms {
		for to, dest := range rooms {
			if from == to {
				continue
			}
			for _, reliable := range []bool{true, false} {
				dc, err := r.OpenStream(dest.SelfID(), reliable)
				if err != nil {
					t.Fatal(err)
				}
				key := fmt.Sprintf("%s>%d/%t", r.SelfID(), to, reliable)
				opened[key] = dc
				want[key+":hello"] = true
				var once sync.Once
				send := func() {
					once.Do(func() {
						if err := dc.SendText("hello"); err != nil {
							t.Error(err)
						}
					})
				}
				dc.OnOpen(send)
				if dc.ReadyState() == webrtc.DataChannelStateOpen {
					send()
				}
			}
		}
	}
	for len(want) > 0 {
		select {
		case msg := <-streams:
			if !want[msg] {
				t.Fatalf("收到意外流数据：%s", msg)
			}
			delete(want, msg)
		case <-ctx.Done():
			t.Fatalf("流数据未全部送达：%v", want)
		}
	}
	closeKey := fmt.Sprintf("%s>1/true", rooms[0].SelfID())
	if err := opened[closeKey].Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case key := <-closed:
		if key != closeKey {
			t.Fatalf("关闭了错误的流：%s", key)
		}
	case <-ctx.Done():
		t.Fatal("远端未收到流关闭事件")
	}
	ordered, retries := true, uint16(0)
	invalid, err := rooms[0].Open(ctx, rooms[1].SelfID(), streamLabel, &webrtc.DataChannelInit{Ordered: &ordered, MaxRetransmits: &retries})
	if err != nil {
		t.Fatal(err)
	}
	rejected := make(chan struct{})
	invalid.OnClose(func() { close(rejected) })
	select {
	case <-rejected:
	case <-ctx.Done():
		t.Fatal("非法可靠性设置的流未被拒绝")
	}
	for i, r := range rooms {
		to := rooms[(i+1)%3].SelfID()
		dc, err := r.Open(ctx, to, "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		once := sync.Once{}
		send := func() {
			once.Do(func() {
				if err := dc.SendText(fmt.Sprint(i)); err != nil {
					t.Error(err)
				}
			})
		}
		dc.OnOpen(send)
		if dc.ReadyState() == webrtc.DataChannelStateOpen {
			send()
		}
	}
	seen := map[string]bool{}
	for len(seen) < 3 {
		select {
		case msg := <-got:
			seen[msg] = true
		case <-ctx.Done():
			t.Fatal("全连接 DataChannel 数据未全部收到")
		}
	}
	// 单个成员的损坏 SDP 不得中断房主与其他朋友的连接。
	rooms[2].enqueue(message{Type: "offer", To: rooms[0].SelfID(), SDP: &webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: "invalid"}})
	for len(rooms[0].Peers()) != 1 {
		select {
		case <-rooms[0].Done():
			t.Fatal("坏成员信令关闭了整个房间")
		case <-ctx.Done():
			t.Fatal("未隔离坏成员")
		case <-time.After(10 * time.Millisecond):
		}
	}
	dc, err := rooms[1].Open(ctx, rooms[0].SelfID(), "still-alive", nil)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	send := func() { once.Do(func() { _ = dc.SendText("still-alive") }) }
	dc.OnOpen(send)
	if dc.ReadyState() == webrtc.DataChannelStateOpen {
		send()
	}
	select {
	case msg := <-got:
		if msg != "still-alive" {
			t.Fatal(msg)
		}
	case <-ctx.Done():
		t.Fatal("其他成员连接受到了影响")
	}
	rooms[1].Close()
	if _, err := rooms[1].OpenStream(rooms[0].SelfID(), true); err == nil {
		t.Fatal("已关闭的房间仍允许创建流")
	}
	roomCloseKey := fmt.Sprintf("%s>0/true", rooms[1].SelfID())
	for {
		select {
		case key := <-closed:
			if key == roomCloseKey {
				return
			}
		case <-ctx.Done():
			t.Fatal("关闭房间后远端流未关闭")
		}
	}
}
