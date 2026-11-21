package portforward

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"lanlink/core/transport"
)

func TestManualRoutingAndUDPOnly(t *testing.T) {
	hn, gn := peerPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tcpServer, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcpServer.Close()
	go func() {
		for {
			c, e := tcpServer.Accept()
			if e != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	udpServer, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer udpServer.Close()
	go func() {
		b := make([]byte, 1024)
		for {
			n, a, e := udpServer.ReadFromUDP(b)
			if e != nil {
				return
			}
			_, _ = udpServer.WriteToUDP(b[:n], a)
		}
	}()
	tcpPort := tcpServer.Addr().(*net.TCPAddr).Port
	udpPort := udpServer.LocalAddr().(*net.UDPAddr).Port
	hostTCP, err := Start(ctx, hn, Config{Role: "host", Protocol: "tcp", TargetPort: tcpPort})
	if err != nil {
		t.Fatal(err)
	}
	defer hostTCP.Close()
	otherPort := tcpPort%65535 + 1
	hostOther, err := Start(ctx, hn, Config{Role: "host", Protocol: "tcp", TargetPort: otherPort})
	if err != nil {
		t.Fatal(err)
	}
	defer hostOther.Close()
	hostUDP, err := Start(ctx, hn, Config{Role: "host", Protocol: "udp", TargetPort: udpPort})
	if err != nil {
		t.Fatal(err)
	}
	defer hostUDP.Close()
	legacy, err := Start(ctx, hn, Config{Role: "host", TCPPort: tcpPort})
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	hn.pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		for _, s := range []*Service{legacy, hostTCP, hostOther, hostUDP} {
			if s.Matches(hn.other, dc) {
				s.Handle(hn.other, dc)
				return
			}
		}
		_ = dc.Close()
	})
	guestTCP, err := Start(ctx, gn, Config{Role: "guest", Protocol: "tcp", TargetPort: tcpPort, ListenPort: freeTCPPort(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer guestTCP.Close()
	occupiedTCP, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupiedTCP.Close()
	guestUDP, err := Start(ctx, gn, Config{Role: "guest", Protocol: "udp", TargetPort: udpPort, ListenPort: occupiedTCP.Addr().(*net.TCPAddr).Port})
	if err != nil {
		t.Fatalf("UDP-only unexpectedly binds TCP: %v", err)
	}
	defer guestUDP.Close()
	if guestUDP.listener != nil || guestTCP.udp != nil {
		t.Fatal("unexpected listener for protocol")
	}
	c, err := net.DialTimeout("tcp4", guestTCP.listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err = c.Write([]byte("tcp echo")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 8)
	if _, err = io.ReadFull(c, buf); err != nil || string(buf) != "tcp echo" {
		t.Fatalf("TCP: %q %v", buf, err)
	}
	uc, err := net.DialUDP("udp4", nil, guestUDP.udp.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer uc.Close()
	_ = uc.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err = uc.Write([]byte("udp echo")); err != nil {
		t.Fatal(err)
	}
	if _, err = io.ReadFull(uc, buf); err != nil || string(buf) != "udp echo" {
		t.Fatalf("UDP: %q %v", buf, err)
	}
	id := "0123456789abcdef0123456789abcdef"
	wrongPort := otherPort
	unordered, retries := false, uint16(0)
	for _, tc := range []struct {
		label                        string
		opts                         *webrtc.DataChannelInit
		wantTCP, wantUDP, wantLegacy bool
	}{
		{manualPrefix("tcp", tcpPort) + id, nil, true, false, false},
		{manualPrefix("tcp", wrongPort) + id, nil, false, false, false},
		{manualPrefix("udp", udpPort) + id, nil, false, false, false},
		{manualPrefix("udp", udpPort) + id, &webrtc.DataChannelInit{Ordered: &unordered, MaxRetransmits: &retries}, false, true, false},
		{tcpPrefix + id, nil, false, false, true},
		{manualPrefix("tcp", tcpPort) + id + "x", nil, false, false, false},
	} {
		dc, e := gn.pc.CreateDataChannel(tc.label, tc.opts)
		if e != nil {
			t.Fatal(e)
		}
		if hostTCP.Matches(hn.other, dc) != tc.wantTCP || hostUDP.Matches(hn.other, dc) != tc.wantUDP || legacy.Matches(hn.other, dc) != tc.wantLegacy {
			t.Errorf("wrong routing for %s", tc.label)
		}
		if hostOther.Matches(hn.other, dc) != (tc.label == manualPrefix("tcp", otherPort)+id) {
			t.Errorf("wrong second TCP routing for %s", tc.label)
		}
		if hostTCP.Matches(transport.PeerInfo{ID: "guest", Role: "host"}, dc) {
			t.Error("accepted wrong peer role")
		}
		_ = dc.Close()
	}
}

func TestManualConfigValidation(t *testing.T) {
	hn, _ := peerPair(t)
	for _, cfg := range []Config{
		{Role: "host", Protocol: "sctp", TargetPort: 1234},
		{Role: "host", Protocol: "tcp", TargetPort: 0},
		{Role: "host", Protocol: "udp", TargetPort: 1234, Target: "127.0.0.1:1235"},
		{Role: "host", Protocol: "tcp", TargetPort: 1234, Target: "192.0.2.1:1234"},
		{Role: "host", Protocol: "tcp", TargetPort: 1234, Discovery: true},
		{Role: "host", TargetPort: 1234, TCPPort: 1234},
	} {
		if s, err := Start(context.Background(), hn, cfg); err == nil {
			s.Close()
			t.Errorf("accepted invalid config %+v", cfg)
		}
	}
}
