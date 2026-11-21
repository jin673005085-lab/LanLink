package statehub

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"testing"
	"time"
)

// Opt-in: keep a Worker room open and test a fresh TCP channel every ten seconds.
func TestFourHourSoak(t *testing.T) {
	setting := os.Getenv("LANLINK_SOAK_DURATION")
	if setting == "" {
		t.Skip("设置 LANLINK_SOAK_DURATION=4h 以运行挂机验收")
	}
	duration, err := time.ParseDuration(setting)
	if err != nil || duration < 10*time.Second {
		t.Fatalf("挂机时长无效：%q", setting)
	}
	signal := os.Getenv("LANLINK_E2E_SIGNAL")
	if signal != "http://127.0.0.1:18787" {
		t.Fatal("请启动本机 Worker fixture 并设置 LANLINK_E2E_SIGNAL")
	}
	game, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer game.Close()
	go func() {
		for {
			conn, err := game.AcceptTCP()
			if err != nil {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			_, _ = io.Copy(conn, conn)
			_ = conn.Close()
		}
	}()
	host, guest := New(signal), New(signal)
	defer host.Close()
	defer guest.Close()
	if err := host.SetDiscovery(false); err != nil {
		t.Fatal(err)
	}
	if err := guest.SetDiscovery(false); err != nil {
		t.Fatal(err)
	}
	if err := host.CreateRoom(); err != nil {
		t.Fatal(err)
	}
	if err := guest.JoinRoom(host.Sample().Room.Code); err != nil {
		t.Fatal(err)
	}
	if err := guest.ToggleTunnel(minecraftID, false); err != nil {
		t.Fatal(err)
	}
	local, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	listenPort := local.Addr().(*net.TCPAddr).Port
	_ = local.Close()
	cfg := TunnelConfig{Proto: "tcp", TargetPort: game.Addr().(*net.TCPAddr).Port, LocalPort: listenPort}
	if err := host.AddTunnel(cfg); err != nil {
		t.Fatal(err)
	}
	if err := guest.AddTunnel(cfg); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); guest.Sample().Status != "connected"; {
		if time.Now().After(deadline) {
			t.Fatal("未建立房间连接")
		}
		time.Sleep(50 * time.Millisecond)
	}
	roundTrip := func() error {
		conn, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", listenPort), 5*time.Second)
		if err != nil {
			return err
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		data := make([]byte, 32*1024)
		if _, err := rand.Read(data); err != nil {
			return err
		}
		if _, err := conn.Write(data); err != nil {
			return err
		}
		if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
			return err
		}
		actual, err := io.ReadAll(io.LimitReader(conn, int64(len(data)+1)))
		if err != nil {
			return err
		}
		if !bytes.Equal(data, actual) {
			return fmt.Errorf("回显不一致：%d/%d", len(actual), len(data))
		}
		return nil
	}
	measure := func() (uint64, int) {
		runtime.GC()
		var mem runtime.MemStats
		runtime.ReadMemStats(&mem)
		return mem.HeapAlloc, runtime.NumGoroutine()
	}
	if err := roundTrip(); err != nil {
		t.Fatal(err)
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	start := time.Now()
	initialHeap, initialG := measure()
	t.Logf("开始 %s，目标 %v，heap=%d goroutines=%d", start.Format(time.RFC3339), duration, initialHeap, initialG)
	rounds := 1
	nextRound, nextReport := start.Add(10*time.Second), start.Add(time.Minute)
	for now := range ticker.C {
		h, g := host.Sample(), guest.Sample()
		if h.Status != "connected" || g.Status != "connected" {
			t.Fatalf("%v 房间掉线：%s/%s", now.Sub(start), h.Status, g.Status)
		}
		if !now.Before(nextRound) || now.Sub(start) >= duration {
			if err := roundTrip(); err != nil {
				t.Fatalf("%v 第 %d 次 TCP 往返失败：%v", now.Sub(start), rounds+1, err)
			}
			rounds++
			nextRound = nextRound.Add(10 * time.Second)
		}
		if !now.Before(nextReport) || now.Sub(start) >= duration {
			heap, goroutines := measure()
			t.Logf("已运行 %v，TCP 往返=%d，heap=%d goroutines=%d", now.Sub(start).Round(time.Second), rounds, heap, goroutines)
			if now.Sub(start) >= duration {
				if heap > initialHeap+(16<<20) || goroutines > initialG+8 {
					t.Fatal("堆或 goroutine 超过允许的增长上限")
				}
				return
			}
			nextReport = nextReport.Add(time.Minute)
		}
	}
}
