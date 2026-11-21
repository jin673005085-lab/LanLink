package transport

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestRecoveryWithWorker(t *testing.T) {
	base := os.Getenv("LANLINK_E2E_SIGNAL")
	if base == "" {
		t.Skip("设置 LANLINK_E2E_SIGNAL=http://127.0.0.1:18787 并启动 worker/test/serve.mjs")
	}
	if base != "http://127.0.0.1:18787" {
		t.Fatal("恢复联调仅允许本机测试 Worker")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	code, token, err := CreateRoom(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	var resumed atomic.Int32
	log := func(format string, args ...any) {
		if strings.Contains(fmt.Sprintf(format, args...), "信令已恢复") {
			resumed.Add(1)
		}
	}
	got := make(chan string, 1)
	host, err := Connect(ctx, Config{SignalURL: base, Room: code, Role: "host", HostToken: token, Log: log,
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
	defer host.Close()
	guest, err := Connect(ctx, Config{SignalURL: base, Room: code, Role: "guest", Log: log})
	if err != nil {
		t.Fatal(err)
	}
	defer guest.Close()
	hostID, guestID := host.SelfID(), guest.SelfID()
	dc, err := guest.Open(ctx, hostID, "worker-recovery", nil)
	if err != nil {
		t.Fatal(err)
	}
	await(t, ctx, func() bool { return dc.ReadyState() == webrtc.DataChannelStateOpen }, "真实 Worker 业务通道未打开")
	for _, room := range []*Room{host, guest} {
		room.mu.RLock()
		ws := room.ws
		room.mu.RUnlock()
		_ = ws.CloseNow()
	}
	await(t, ctx, func() bool { return resumed.Load() >= 2 }, "真实 Worker 未恢复两个原成员会话")
	if host.SelfID() != hostID || guest.SelfID() != guestID {
		t.Fatal("信令恢复改变了成员身份")
	}
	if err := dc.SendText("same-channel-after-worker-resume"); err != nil {
		t.Fatal(err)
	}
	select {
	case actual := <-got:
		if actual != "same-channel-after-worker-resume" {
			t.Fatalf("恢复后数据错误：%q", actual)
		}
	case <-ctx.Done():
		t.Fatal("真实 Worker 恢复后原 DataChannel 未送达数据")
	}
}
