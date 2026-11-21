package statehub

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pion/stun/v4"
	"lanlink/core/transport"
)

func localSTUN(t *testing.T, port int, valid bool) (string, <-chan int) {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	seen := make(chan int, 1)
	go func() {
		buf := make([]byte, 2048)
		for {
			n, client, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			select {
			case seen <- client.Port:
			default:
			}
			request := &stun.Message{Raw: append([]byte(nil), buf[:n]...)}
			if request.Decode() != nil {
				continue
			}
			id := request.TransactionID
			if !valid {
				id[0] ^= 0xff
			}
			response, err := stun.Build(stun.NewTransactionIDSetter(id), stun.BindingSuccess,
				stun.XORMappedAddress{IP: net.IPv4(198, 51, 100, 1), Port: port})
			if err == nil {
				_, _ = conn.WriteToUDP(response.Raw, client)
			}
		}
	}()
	return conn.LocalAddr().String(), seen
}

func TestProbeSTUNMappings(t *testing.T) {
	for _, tc := range []struct {
		name string
		port int
		want string
	}{
		{"same", 4321, "映射一致"},
		{"different", 4322, "映射随目标变化"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, seenFirst := localSTUN(t, 4321, true)
			second, seenSecond := localSTUN(t, tc.port, true)
			identity, service, notes := probeSTUN(context.Background(), []string{first, second})
			if identity.NATType == nil || *identity.NATType != tc.want || service.OK == nil || !*service.OK || service.RTTMS == nil || len(notes) != 0 {
				t.Fatalf("unexpected probe: identity=%+v service=%+v notes=%v", identity, service, notes)
			}
			if a, b := <-seenFirst, <-seenSecond; a != b {
				t.Fatalf("different source ports: %d and %d", a, b)
			}
		})
	}
}

func TestProbeSTUNRejectsWrongTransactionAndHonorsDeadline(t *testing.T) {
	first, _ := localSTUN(t, 4321, true)
	second, _ := localSTUN(t, 4321, false)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	identity, service, notes := probeSTUN(ctx, []string{first, second})
	if identity.NATType != nil || service.OK == nil || !*service.OK || len(notes) == 0 {
		t.Fatalf("accepted invalid transaction: identity=%+v service=%+v notes=%v", identity, service, notes)
	}
	if time.Since(start) > time.Second {
		t.Fatal("probe ignored deadline")
	}
}

func TestProbeNetworkAndWhoAmI(t *testing.T) {
	first, _ := localSTUN(t, 4321, true)
	second, _ := localSTUN(t, 4321, true)
	previous := probeSTUNServers
	probeSTUNServers = []string{first, second}
	t.Cleanup(func() { probeSTUNServers = previous })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/whoami" || r.Header.Get("X-LanLink-Version") != "1" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"ip":"198.51.100.2","country":"JP","asOrganization":"测试运营商"}`)
	}))
	defer server.Close()
	hub := New(server.URL)
	defer hub.Close()
	if err := hub.SetPolicy("direct"); err != nil {
		t.Fatal(err)
	}
	diagnosis := hub.Diagnose()
	if diagnosis.Services.Signal.OK == nil || !*diagnosis.Services.Signal.OK || diagnosis.Services.TURN.OK != nil || !strings.Contains(strings.Join(diagnosis.Suggestions, "\n"), "当前为「仅直连」") {
		t.Fatalf("仅直连不应执行 TURN 分配诊断：%+v", diagnosis)
	}
	identity, services, notes := probeNetwork(context.Background(), server.URL, nil)
	if identity.PublicIP == nil || *identity.PublicIP != "198.51.100.2" || identity.Country == nil || *identity.Country != "JP" || identity.Org == nil || *identity.Org != "测试运营商" || identity.NATType == nil || services.Signal.OK == nil || !*services.Signal.OK || services.Signal.RTTMS == nil || services.STUN.OK == nil || !*services.STUN.OK || services.TURN.OK != nil || len(notes) != 0 {
		t.Fatalf("unexpected network probe: identity=%+v services=%+v notes=%v", identity, services, notes)
	}
	_, services, notes = probeNetwork(context.Background(), "", nil)
	if services.Signal.OK != nil || len(notes) != 0 {
		t.Fatalf("empty signal should be skipped: %+v %v", services, notes)
	}
}

func TestWhoAmIBoundedHTTP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, strings.Repeat("x", 64*1024+1))
	}))
	defer server.Close()
	if _, err := transport.WhoAmI(context.Background(), server.URL); err == nil || !strings.Contains(err.Error(), "大小限制") {
		t.Fatalf("expected bounded response error, got %v", err)
	}
	if _, err := transport.WhoAmI(context.Background(), "http://example.com"); err == nil {
		t.Fatal("public HTTP signal must be rejected")
	}
}

func TestWhoAmINullAndCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ip":null,"country":null,"asOrganization":null}`)
	}))
	defer server.Close()
	identity, err := transport.WhoAmI(context.Background(), server.URL)
	if err != nil || identity.PublicIP != nil || identity.Country != nil || identity.Org != nil {
		t.Fatalf("null identity: %+v, %v", identity, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := transport.WhoAmI(ctx, server.URL); err == nil {
		t.Fatal("canceled request unexpectedly succeeded")
	}
}
