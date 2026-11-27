package transport

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestSignalClientUsesHTTPConnectForHTTPSAndWSS(t *testing.T) {
	var count atomic.Int32
	worker := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/whoami":
			_, _ = io.WriteString(w, `{"country":"JP"}`)
		case "/rooms":
			time.Sleep(5200 * time.Millisecond) // The proxy must tolerate a cold upstream taking over five seconds.
			_, _ = io.WriteString(w, `{"v":1,"room":"123456","hostToken":"temporary-host-token-more-than-32-chars"}`)
		case "/ws":
			time.Sleep(5200 * time.Millisecond)
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			_ = wsjson.Write(r.Context(), conn, message{Version: protocolVersion, Type: "join", Self: "host", Host: "host", Token: "temporary-access-token-more-than-32-chars"})
			_, _, _ = conn.Read(r.Context())
		default:
			http.NotFound(w, r)
		}
	}))
	defer worker.Close()
	workerURL, err := url.Parse(worker.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != workerURL.Host {
			http.Error(w, "expected CONNECT", 400)
			return
		}
		upstream, err := net.DialTimeout("tcp", workerURL.Host, time.Second)
		if err != nil {
			http.Error(w, "upstream unavailable", 502)
			return
		}
		defer upstream.Close()
		downstream, buffer, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer downstream.Close()
		if _, err := buffer.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		if err := buffer.Flush(); err != nil {
			return
		}
		count.Add(1)
		done := make(chan struct{})
		go func() { defer close(done); _, _ = io.Copy(downstream, upstream); _ = downstream.Close() }()
		_, _ = io.Copy(upstream, buffer)
		_ = upstream.Close()
		<-done
	}))
	defer proxy.Close()
	client, err := NewSignalClient(proxy.Listener.Addr().(*net.TCPAddr).Port)
	if err != nil {
		t.Fatal(err)
	}
	tr := client.http().Transport.(*http.Transport)
	tr.TLSClientConfig = worker.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	tr.DisableKeepAlives = true
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	identity, err := client.WhoAmI(ctx, worker.URL)
	if err != nil || identity.Country == nil || *identity.Country != "JP" {
		t.Fatalf("whoami: %v %v", identity, err)
	}
	code, token, err := client.CreateRoom(ctx, worker.URL)
	if err != nil {
		t.Fatal(err)
	}
	room := &Room{endpoint: worker.URL, cfg: Config{SignalClient: client, Room: code, Role: "host", HostToken: token}}
	ws, _, err := room.dialSignal(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	_ = ws.CloseNow()
	if got := count.Load(); got != 3 {
		t.Fatalf("proxy saw %d CONNECT requests, want 3", got)
	}
}

func TestTransientProxyConnectRetryAndGate(t *testing.T) {
	var attempts atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" {
			t.Error("expected CONNECT")
		}
		if attempts.Add(1) == 1 {
			w.WriteHeader(502)
		} else {
			w.WriteHeader(429)
		}
	}))
	defer proxy.Close()
	client, _ := NewSignalClient(proxy.Listener.Addr().(*net.TCPAddr).Port)
	_, _, err := client.CreateRoom(context.Background(), "https://signal.invalid")
	if err == nil || attempts.Load() != 2 || !strings.Contains(DiagnosticCause(err), "HTTP 429") {
		t.Fatalf("attempts=%d cause=%v", attempts.Load(), err)
	}
	attempts.Store(0)
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { attempts.Add(1); w.WriteHeader(429) }))
	defer worker.Close()
	_, _, err = CreateRoom(context.Background(), worker.URL)
	if err == nil || attempts.Load() != 1 {
		t.Fatalf("replayed rate-limited create: %v", err)
	}
}
