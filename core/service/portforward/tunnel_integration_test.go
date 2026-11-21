package portforward

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"runtime"
	"runtime/pprof"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/pion/webrtc/v4"
)

// A fake game server exercises real TCP sockets and real Pion/SCTP, not a
// DataChannel mock. Every accepted socket has a deadline and cleanup cancels it.
func fakeGame(t *testing.T, handle func(*net.TCPConn) error) (net.Listener, <-chan error) {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 128)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(conn *net.TCPConn) {
				defer wg.Done()
				defer conn.Close()
				closed := make(chan struct{})
				go func() {
					select {
					case <-stop:
						_ = conn.Close()
					case <-closed:
					}
				}()
				defer close(closed)
				_ = conn.SetDeadline(time.Now().Add(2 * time.Minute))
				results <- handle(conn)
			}(conn.(*net.TCPConn))
		}
	}()
	t.Cleanup(func() {
		close(stop)
		_ = listener.Close()
		wg.Wait()
	})
	return listener, results
}

func waitGame(t *testing.T, results <-chan error) {
	t.Helper()
	select {
	case err := <-results:
		if err != nil {
			t.Fatal("假游戏服务端：", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("假游戏服务端未退出")
	}
}

func dialGame(t *testing.T, guest *Service) *net.TCPConn {
	t.Helper()
	conn, err := net.DialTimeout("tcp4", guest.listener.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(2 * time.Minute))
	return conn.(*net.TCPConn)
}

func waitNoSessions(t *testing.T, services ...*Service) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		remaining := 0
		for _, s := range services {
			s.mu.Lock()
			remaining += len(s.sessions) + len(s.udpFlows)
			s.mu.Unlock()
			remaining += len(s.tcpSlots)
		}
		if remaining == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("隧道会话未释放：%d", remaining)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTCP100MiBIntegrityAndHalfClose(t *testing.T) {
	const size int64 = 100 * 1024 * 1024
	request, response := [32]byte{1}, [32]byte{2}
	streamHash := func(seed [32]byte) []byte {
		h := sha256.New()
		if _, err := io.CopyN(h, rand.NewChaCha8(seed), size); err != nil {
			t.Fatal(err)
		}
		return h.Sum(nil)
	}
	wantRequest, wantResponse := streamHash(request), streamHash(response)
	listener, results := fakeGame(t, func(conn *net.TCPConn) error {
		h := sha256.New()
		n, err := io.Copy(h, conn) // Must see guest FIN before replying.
		if err != nil || n != size || !bytes.Equal(h.Sum(nil), wantRequest) {
			return fmt.Errorf("上行数据不完整：%d/%d，错误=%v，SHA256=%x", n, size, err, h.Sum(nil))
		}
		_, err = io.CopyN(conn, rand.NewChaCha8(response), size)
		return err
	})
	host, guest := services(t, listener.Addr().(*net.TCPAddr).Port, 0)
	conn := dialGame(t, guest)
	started := time.Now()
	if _, err := io.CopyN(conn, rand.NewChaCha8(request), size); err != nil {
		t.Fatal("上行失败：", err)
	}
	if err := conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	n, err := io.Copy(h, conn)
	if err != nil || n != size || !bytes.Equal(h.Sum(nil), wantResponse) {
		t.Fatalf("下行数据不完整：%d/%d，错误=%v，SHA256=%x", n, size, err, h.Sum(nil))
	}
	waitGame(t, results)
	waitNoSessions(t, host, guest)
	t.Logf("双向各 %d 字节 SHA-256 一致，FIN/EOF 正常，耗时 %s", size, time.Since(started))
}

func TestTCPHostHalfCloseStillReceives(t *testing.T) {
	listener, results := fakeGame(t, func(conn *net.TCPConn) error {
		if err := writeAll(conn, []byte("server finished sending")); err != nil {
			return err
		}
		if err := conn.CloseWrite(); err != nil {
			return err
		}
		got, err := io.ReadAll(conn)
		if err != nil || string(got) != "client writes after EOF" {
			return fmt.Errorf("房主半关闭后不能继续接收：%q %v", got, err)
		}
		return nil
	})
	host, guest := services(t, listener.Addr().(*net.TCPAddr).Port, 0)
	conn := dialGame(t, guest)
	got, err := io.ReadAll(conn)
	if err != nil || string(got) != "server finished sending" {
		t.Fatalf("访客接收 EOF 失败：%q %v", got, err)
	}
	if err := writeAll(conn, []byte("client writes after EOF")); err != nil {
		t.Fatal(err)
	}
	if err := conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	waitGame(t, results)
	waitNoSessions(t, host, guest)
}

func goroutineState() (int, int, string) {
	var stacks bytes.Buffer
	_ = pprof.Lookup("goroutine").WriteTo(&stacks, 2)
	text := stacks.String()
	owned := 0
	for _, stack := range strings.Split(text, "\n\n") {
		// Count goroutines, not frames (a goroutine may have several owned frames).
		if strings.Contains(stack, "lanlink/core/service/portforward.") &&
			!strings.Contains(stack, "testing.tRunner(") {
			owned++
		}
	}
	return runtime.NumGoroutine(), owned, text
}

func TestTCP50ConnectionsNoGoroutineLeak(t *testing.T) {
	listener, results := fakeGame(t, func(conn *net.TCPConn) error {
		data, err := io.ReadAll(conn)
		if err != nil {
			return err
		}
		return writeAll(conn, data)
	})
	host, guest := services(t, listener.Addr().(*net.TCPAddr).Port, 0)
	roundTrip := func(index int) {
		conn := dialGame(t, guest)
		payload := bytes.Repeat([]byte(fmt.Sprintf("fake MC packet %d\x00", index)), 1024)
		if err := writeAll(conn, payload); err != nil {
			t.Fatal(err)
		}
		if err := conn.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(conn)
		_ = conn.Close()
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("连接 %d 数据错误：%d/%d %v", index, len(got), len(payload), err)
		}
		waitGame(t, results)
		waitNoSessions(t, host, guest)
	}
	roundTrip(-1) // Warm up Pion's lazy SCTP workers before taking the baseline.
	time.Sleep(100 * time.Millisecond)
	baseline, ownedBaseline, _ := goroutineState()
	for index := 0; index < 50; index++ {
		roundTrip(index)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		current, owned, stacks := goroutineState()
		if current <= baseline+2 && owned <= ownedBaseline {
			t.Logf("连续 50 次：session=0，TCP slot=0；goroutine %d → %d，业务 goroutine %d → %d", baseline, current, ownedBaseline, owned)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("疑似 goroutine 泄漏：总数 %d → %d，业务 %d → %d\n%s", baseline, current, ownedBaseline, owned, stacks)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTCPCloseUnblocksBackpressure(t *testing.T) {
	// A target that never reads eventually fills TCP, bounded receive queues,
	// SCTP and the sender's BufferedAmount queue. Service.Close must unblock all.
	block := make(chan struct{})
	listener, results := fakeGame(t, func(conn *net.TCPConn) error {
		var marker [1]byte
		if _, err := io.ReadFull(conn, marker[:]); err != nil {
			return err
		}
		if marker[0] == 'S' {
			_ = conn.SetReadBuffer(1024)
			<-block
			return nil
		}
		data, err := io.ReadAll(conn)
		if err != nil {
			return err
		}
		return writeAll(conn, data)
	})
	t.Cleanup(func() { close(block) })
	host, guest := services(t, listener.Addr().(*net.TCPAddr).Port, 0)
	conn := dialGame(t, guest)
	if err := writeAll(conn, []byte{'S'}); err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	var written atomic.Int64
	go func() {
		defer close(finished)
		data := bytes.Repeat([]byte{0x5a}, 32*1024)
		for written.Load() < 256*1024*1024 {
			n, err := conn.Write(data)
			written.Add(int64(n))
			if err != nil {
				return
			}
		}
	}()
	// Prove the local socket writer stops progressing under per-stream credit
	// backpressure, not just that an idle connection can be closed.
	deadline := time.Now().Add(10 * time.Second)
	congested := false
	previous, stable := int64(-1), time.Now()
	for time.Now().Before(deadline) {
		n := written.Load()
		if n != previous {
			previous, stable = n, time.Now()
		} else if n > 0 && time.Since(stable) > 150*time.Millisecond {
			congested = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !congested {
		t.Fatal("未建立预期的背压测试条件")
	}
	select {
	case <-finished:
		t.Fatal("慢目标未读取时，发送方意外退出")
	default:
	}
	// Another stream on the SAME SCTP association must remain usable.
	healthy := dialGame(t, guest)
	_ = healthy.SetDeadline(time.Now().Add(5 * time.Second))
	payload := bytes.Repeat([]byte("healthy stream"), 100000)
	if err := writeAll(healthy, append([]byte{'H'}, payload...)); err != nil {
		t.Fatal("慢流阻塞了健康流写入：", err)
	}
	_ = healthy.CloseWrite()
	got, err := io.ReadAll(healthy)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("慢流影响健康流：%d/%d %v", len(got), len(payload), err)
	}
	waitGame(t, results)
	guest.Close()
	host.Close()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("服务关闭后，背压中的 TCP 写入未被取消")
	}
	waitNoSessions(t, host, guest)
}

func TestTCPReadyCannotRaceOpenReturn(t *testing.T) {
	listener, results := fakeGame(t, func(conn *net.TCPConn) error {
		_, err := conn.Write([]byte("server speaks first"))
		return err
	})
	hn, gn := peerPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	host, err := Start(ctx, hn, Config{Role: "host", TCPPort: listener.Addr().(*net.TCPAddr).Port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	guest, err := Start(ctx, &delayedNetwork{gn}, Config{Role: "guest", ListenPort: freeTCPPort(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(guest.Close)
	hn.pc.OnDataChannel(func(dc *webrtc.DataChannel) { host.Handle(hn.other, dc) })
	conn := dialGame(t, guest)
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	got, err := io.ReadAll(conn)
	if err != nil || string(got) != "server speaks first" {
		t.Fatalf("READY 在 Open 返回之前丢失：%q %v", got, err)
	}
	_ = conn.CloseWrite()
	waitGame(t, results)
	waitNoSessions(t, host, guest)
}

type delayedNetwork struct{ *directNetwork }

func (n *delayedNetwork) Open(ctx context.Context, peer, label string, opts *webrtc.DataChannelInit) (*webrtc.DataChannel, error) {
	dc, err := n.directNetwork.Open(ctx, peer, label, opts)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(2 * time.Second)
	for dc.ReadyState() != webrtc.DataChannelStateOpen && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	// Deliberately let the remote OnOpen execute while the local caller has
	// not yet had any opportunity to install its OnMessage callback.
	time.Sleep(150 * time.Millisecond)
	return dc, nil
}

func sessionReferences(s *Service) []weak.Pointer[session] {
	s.mu.Lock()
	defer s.mu.Unlock()
	var refs []weak.Pointer[session]
	for _, ch := range s.sessions {
		refs = append(refs, weak.Make(ch))
	}
	return refs
}

func TestClosedChannelReleasesBusinessState(t *testing.T) {
	listener, results := fakeGame(t, func(conn *net.TCPConn) error {
		var data [1]byte
		if _, err := io.ReadFull(conn, data[:]); err != nil {
			return err
		}
		if _, err := conn.Write(data[:]); err != nil {
			return err
		}
		_, err := io.Copy(io.Discard, conn)
		return err
	})
	host, guest := services(t, listener.Addr().(*net.TCPAddr).Port, 0)
	conn := dialGame(t, guest)
	if _, err := conn.Write([]byte{42}); err != nil {
		t.Fatal(err)
	}
	var reply [1]byte
	if _, err := io.ReadFull(conn, reply[:]); err != nil {
		t.Fatal(err)
	}
	refs := append(sessionReferences(host), sessionReferences(guest)...)
	if len(refs) != 2 {
		t.Fatalf("预期两个活跃会话，实际 %d", len(refs))
	}
	guest.Close()
	host.Close()
	waitGame(t, results)
	waitNoSessions(t, host, guest)
	// Keep PeerConnections alive: Pion still retains the closed DataChannels.
	// The business sessions must nevertheless be collectible.
	deadline := time.Now().Add(5 * time.Second)
	for {
		runtime.GC()
		remaining := 0
		for _, ref := range refs {
			if ref.Value() != nil {
				remaining++
			}
		}
		if remaining == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("PeerConnection 仍活跃时，关闭通道保留了 %d 个业务会话", remaining)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestUDPOpeningDeadlineIgnoresKeepalive(t *testing.T) {
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	// No SDP/ICE exchange: every business channel remains Connecting.
	network := &directNetwork{pc: pc, self: "guest"}
	network.other.ID = "host"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	guest, err := Start(ctx, network, Config{Role: "guest", ListenPort: freeDualPort(t), UDPPort: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer guest.Close()
	client, err := net.DialUDP("udp4", nil, guest.udp.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(23 * time.Second)
	defer deadline.Stop()
	var pending *session
	for {
		select {
		case <-ticker.C:
			_, _ = client.Write([]byte("keepalive"))
			if pending == nil {
				guest.mu.Lock()
				for _, ch := range guest.sessions {
					pending = ch
				}
				guest.mu.Unlock()
			} else if pending.ctx.Err() != nil {
				return // Continuous local traffic did not renew the opening deadline.
			}
		case <-deadline.C:
			t.Fatal("持续 UDP 保活使未打开通道永久占用配额")
		}
	}
}

func TestLocalAddressValidation(t *testing.T) {
	for _, address := range []string{"127.0.0.1:25565", "127.0.0.2:1"} {
		if _, _, err := ParseLocalAddress(address, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := ParseLocalAddress("0.0.0.0:25565", true); err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{"localhost:25565", "192.168.1.1:25565", "0.0.0.0:25565", "[::1]:25565", "127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:+1", "127.0.0.1:"} {
		if _, _, err := ParseLocalAddress(address, false); err == nil {
			t.Errorf("不应接受目标 %q", address)
		}
	}
}
