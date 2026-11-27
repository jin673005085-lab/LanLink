package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSettingsValidation(t *testing.T) {
	b := newBridge(true)
	good := `{"signalDomain":"example.com","stun":[],"strategy":"direct","turn":true}`
	if err := b.Action("settings", good); err != nil {
		t.Fatal(err)
	}
	if got := b.GetSettings().SignalDomain; got != "https://example.com" {
		t.Fatal(got)
	}
	if !b.GetCapabilities()["directOnly"].(bool) || b.GetSettings().Strategy != "direct" {
		t.Fatal("仅直连策略未通过真实 GUI 公开")
	}
	if err := b.SetPolicy("auto"); err != nil {
		t.Fatal(err)
	}
	if err := b.SetPolicy("direct"); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{
		`{"signalDomain":"http://example.com","stun":[],"strategy":"auto","turn":true}`,
		`{"signalDomain":"example.com/path","stun":[],"strategy":"auto","turn":true}`,
		`{"signalDomain":"example.com","stun":["stun:example.com"],"strategy":"auto","turn":true}`,
		`{"signalDomain":"example.com","stun":[],"strategy":"invalid","turn":true}`,
		`{"signalDomain":"example.com","stun":[],"strategy":"auto","turn":false}`,
		`{"signalDomain":"example.com","stun":[],"strategy":"auto","turn":true} {}`,
	} {
		if err := b.Action("settings", input); err == nil {
			t.Fatalf("accepted %s", input)
		}
	}
	if err := b.AddTunnel(`{}`); err == nil {
		t.Fatal("invalid tunnel accepted")
	}
	if err := b.JoinRoom("12345x"); err == nil {
		t.Fatal("invalid code accepted")
	}
	if err := newBridge(false).CreateRoom(); err == nil {
		t.Fatal("mock mode contacted the network")
	}
	data, err := json.Marshal(b.GetState())
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"tunnels":null`, `"detected":null`, `"quality":null`} {
		if !strings.Contains(string(data), field) {
			t.Fatalf("missing %s: %s", field, data)
		}
	}
}

func TestVLANSettingsPreservedWhenOmitted(t *testing.T) {
	b := newBridge(true)
	t.Cleanup(b.hub.Close)
	if b.GetSettings().VLAN {
		t.Fatal("VLAN must default to off")
	}
	if err := b.Action("settings", `{"signalDomain":"http://127.0.0.1:1","stun":[],"strategy":"auto","turn":true,"vlan":true}`); err != nil {
		t.Fatal(err)
	}
	if err := b.Action("settings", `{"signalDomain":"http://127.0.0.1:1","stun":[],"strategy":"auto","turn":true}`); err != nil {
		t.Fatal(err)
	}
	if !b.GetSettings().VLAN {
		t.Fatal("omitting VLAN reset the setting")
	}
	if err := b.Action("settings", `{"signalDomain":"http://127.0.0.1:1","stun":[],"strategy":"auto","turn":true,"vlan":false}`); err != nil {
		t.Fatal(err)
	}
	if b.GetSettings().VLAN {
		t.Fatal("VLAN did not turn off")
	}
}

func TestProxyPortPersistsAndClears(t *testing.T) {
	path := filepath.Join(t.TempDir(), "LanLink", "proxy-port")
	b := newBridge(true)
	t.Cleanup(b.hub.Close)
	b.proxyFile = path
	for _, port := range []int{7897, 65536, 0} {
		settings := fmt.Sprintf(`{"signalDomain":"http://127.0.0.1:1","proxyPort":%d,"stun":[],"strategy":"auto","turn":true}`, port)
		err := b.Action("settings", settings)
		if port == 65536 {
			if err == nil || b.GetSettings().ProxyPort != 7897 {
				t.Fatalf("invalid port changed settings: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		reopened := newBridge(true)
		t.Cleanup(reopened.hub.Close)
		reopened.proxyFile = path
		applyLocalSettings(t, reopened, "http://127.0.0.1:1")
		if err := reopened.restoreProxyPort(); err != nil {
			t.Fatal(err)
		}
		if got := reopened.GetSettings().ProxyPort; got != port {
			t.Fatalf("proxy port after restart = %d; want %d", got, port)
		}
	}
}

func applyLocalSettings(t *testing.T, b *Bridge, address string) {
	t.Helper()
	if err := b.Action("settings", fmt.Sprintf(`{"signalDomain":%q,"stun":[],"strategy":"auto","turn":true}`, address)); err != nil {
		t.Fatal(err)
	}
}

func TestJoinFailureSupportTimeline(t *testing.T) {
	const private = "654321 192.0.2.91 private-test-token"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": private})
	}))
	defer ts.Close()
	b := newBridge(true)
	t.Cleanup(b.hub.Close)
	applyLocalSettings(t, b, ts.URL)
	if err := b.JoinRoom("654321"); err == nil || !strings.Contains(err.Error(), private) {
		t.Fatalf("expected original local error, got %v", err)
	}
	var details []string
	for _, e := range b.GetRecords().Events {
		if e.Title == "联机诊断" {
			if _, err := time.Parse(time.RFC3339Nano, e.Time); err != nil {
				t.Fatal(err)
			}
			details = append(details, e.Detail)
		}
	}
	timeline := strings.Join(details, "\n")
	for _, want := range []string{"guest", "WebSocket", "HTTP 403"} {
		if !strings.Contains(timeline, want) {
			t.Errorf("missing %q in %q", want, timeline)
		}
	}
	for _, sensitive := range append(strings.Fields(private), ts.URL) {
		if strings.Contains(timeline, sensitive) {
			t.Errorf("private data in shared timeline: %s", sensitive)
		}
	}
}

func TestRoomsWithLocalWorker(t *testing.T) {
	address := os.Getenv("LANLINK_E2E_SIGNAL")
	if address == "" {
		t.Skip("set LANLINK_E2E_SIGNAL to the local test worker")
	}
	if address != "http://127.0.0.1:18787" {
		t.Fatal("integration test requires the local test worker")
	}
	probe, err := net.Listen("tcp4", "127.0.0.1:25565")
	if err != nil {
		t.Skipf("GUI 端口转发联调需要空闲的 127.0.0.1:25565：%v", err)
	}
	_ = probe.Close()
	host, guest := newBridge(true), newBridge(true)
	for _, b := range []*Bridge{host, guest} {
		t.Cleanup(b.hub.Close)
		applyLocalSettings(t, b, address)
		if err := b.Action("discovery", `{"enabled":false}`); err != nil {
			t.Fatal(err)
		}
	}
	if err := host.CreateRoom(); err != nil {
		t.Fatal(err)
	}
	code := host.GetState().Room.Code
	if len(code) != 6 {
		t.Fatalf("invalid room code %q", code)
	}
	if err := guest.JoinRoom(code); err != nil {
		t.Fatal(err)
	}
	await(t, 20*time.Second, func() bool {
		s := guest.GetState()
		return s.Status == "connected" && len(s.Room.Members) == 1 && s.Room.Members[0].Conn != nil && *s.Room.Members[0].Conn == "direct" && s.Services.Signal.RTTMS != nil && s.Room.Members[0].Loss != nil && s.Me.Quality != nil
	})
	tcpServer, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcpServer.Close()
	go func() {
		conn, err := tcpServer.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = io.Copy(conn, conn)
	}()
	reservation, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listenPort := reservation.Addr().(*net.TCPAddr).Port
	_ = reservation.Close()
	targetPort := tcpServer.Addr().(*net.TCPAddr).Port
	if err := host.AddTunnel(fmt.Sprintf(`{"proto":"tcp","targetPort":%d}`, targetPort)); err != nil {
		t.Fatal(err)
	}
	if err := guest.AddTunnel(fmt.Sprintf(`{"proto":"tcp","localPort":%d,"targetPort":%d}`, listenPort, targetPort)); err != nil {
		t.Fatal(err)
	}
	local := fmt.Sprintf("127.0.0.1:%d", listenPort)
	c, err := net.DialTimeout("tcp4", local, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	payload := bytes.Repeat([]byte("LanLink 5B"), 20_000)
	if _, err := c.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := c.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(c)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("echo bytes=%d, err=%v", len(got), err)
	}
	await(t, 5*time.Second, func() bool {
		s := guest.GetState()
		return s.Traffic.UpTotal != nil && *s.Traffic.UpTotal >= float64(len(payload)) && s.Traffic.DownTotal != nil && *s.Traffic.DownTotal >= float64(len(payload)) && s.Traffic.UpPeak != nil && *s.Traffic.UpPeak > 0
	})
	id := fmt.Sprintf("tcp/%d", targetPort)
	if err := guest.Action("toggleTunnel", fmt.Sprintf(`{"id":%q,"enabled":false}`, id)); err != nil {
		t.Fatal(err)
	}
	if conn, err := net.DialTimeout("tcp4", local, time.Second); err == nil {
		conn.Close()
		t.Fatal("disabled listener still accepted TCP")
	}
	if err := guest.Action("toggleTunnel", fmt.Sprintf(`{"id":%q,"enabled":true}`, id)); err != nil {
		t.Fatal(err)
	}
	if err := guest.RemoveTunnel(id); err != nil {
		t.Fatal(err)
	}
	if len(guest.GetState().Tunnels) != 1 {
		t.Fatal("removed tunnel still in snapshot")
	}
	if err := guest.Leave(); err != nil {
		t.Fatal(err)
	}
	if guest.GetState().Status != "idle" {
		t.Fatal("guest still in room")
	}
	await(t, 5*time.Second, func() bool {
		s := host.GetState()
		return len(s.Room.Members) == 0 && s.Traffic.UpTotal != nil && *s.Traffic.UpTotal >= float64(len(payload)) && s.Traffic.DownTotal != nil && *s.Traffic.DownTotal >= float64(len(payload))
	})
}

func await(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("超时，未收到预期房间或流量状态")
}

func TestDisconnectCancelsCreate(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rooms" {
			http.NotFound(w, r)
			return
		}
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	b := newBridge(true)
	t.Cleanup(b.hub.Close)
	applyLocalSettings(t, b, server.URL)
	done := make(chan error, 1)
	go func() { done <- b.CreateRoom() }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("request did not start")
	}
	if b.GetState().Status != "signaling" {
		t.Fatal("missing signaling state")
	}
	if err := b.Leave(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled create succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("create was not canceled")
	}
	if got := b.GetState().Status; got != "idle" {
		t.Fatalf("late failure changed state to %s", got)
	}
}

func TestVLANNoiseFilterPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy-port")
	bridge := newBridge(true)
	defer bridge.hub.Close()
	bridge.proxyFile = path
	if !bridge.GetSettings().VLANNoiseFilter {
		t.Fatal("noise filter must default to on")
	}
	if err := bridge.Action("vlanNoiseFilter", `{"enabled":false}`); err != nil {
		t.Fatal(err)
	}
	if err := bridge.Action("settings", `{"signalDomain":"example.com","stun":[],"strategy":"auto","turn":true}`); err != nil {
		t.Fatal(err)
	}
	if bridge.GetSettings().VLANNoiseFilter {
		t.Fatal("omitted noise setting was reset")
	}
	reopened := newBridge(true)
	defer reopened.hub.Close()
	reopened.proxyFile = path
	if err := reopened.restoreVLANNoiseFilter(); err != nil {
		t.Fatal(err)
	}
	if reopened.GetSettings().VLANNoiseFilter {
		t.Fatal("reopening did not restore the setting")
	}
}

func TestDirectPreferencesSurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy-port")
	b := newBridge(true)
	t.Cleanup(b.hub.Close)
	b.proxyFile = path
	if err := b.Action("settings", `{"signalDomain":"http://127.0.0.1:1","stun":[],"strategy":"auto","turn":true,"ipv4Only":true,"icePort":42850}`); err != nil {
		t.Fatal(err)
	}
	if err := b.SetPolicy("direct"); err != nil {
		t.Fatal(err)
	}
	next := newBridge(true)
	t.Cleanup(next.hub.Close)
	next.proxyFile = path
	if err := next.restoreNetwork(); err != nil {
		t.Fatal(err)
	}
	got := next.GetSettings()
	if got.Strategy != "direct" || !got.IPv4Only || got.ICEPort != 42850 || got.SignalDomain != "http://127.0.0.1:1" {
		t.Fatal(got)
	}
}
