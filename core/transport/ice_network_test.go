package transport

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/pion/ice/v4"
	"github.com/pion/stun/v4"
	pionnet "github.com/pion/transport/v5"
	"github.com/pion/webrtc/v4"
)

func TestICEInterfaceFamiliesAndFallback(t *testing.T) {
	iface := func(name string, addresses ...string) *pionnet.Interface {
		i := pionnet.NewInterface(net.Interface{Name: name, Flags: net.FlagUp})
		for _, addr := range addresses {
			ip, n, err := net.ParseCIDR(addr)
			if err != nil {
				t.Fatal(err)
			}
			n.IP = ip
			i.AddAddress(n)
		}
		return i
	}
	wifi := iface("WLAN", "192.168.1.10/24", "fe80::1/64", "fd01::2/64", "169.254.8.5/16")
	vm := iface("vEtHeRnEt (WSL)", "172.20.1.1/24", "2001:db8::2/64")
	vlan := iface("LANLINK", "10.26.1.1/24")
	for _, tc := range []struct{ only4, public6, want6 bool }{{false, false, false}, {false, true, true}, {true, true, false}} {
		card := wifi
		if tc.public6 {
			card = iface("WLAN", "192.168.1.10/24", "2001:db8::1/64")
		}
		names, excluded, fallback := selectICEInterfaces([]*pionnet.Interface{card, vm, vlan}, tc.only4)
		if fallback || len(names) != 1+btoi(tc.want6) || names[netip.MustParseAddr("192.168.1.10")] != "WLAN" || !slices.Contains(excluded, vm.Name) || !slices.Contains(excluded, vlan.Name) {
			t.Fatalf("%+v: %v %v", tc, names, excluded)
		}
	}
	names, _, fallback := selectICEInterfaces([]*pionnet.Interface{vm, vlan}, true)
	if !fallback || len(names) != 1 || names[netip.MustParseAddr("172.20.1.1")] != vm.Name {
		t.Fatalf("unsafe fallback: %v", names)
	}
}
func btoi(value bool) int {
	if value {
		return 1
	}
	return 0
}

func TestCandidateQueueAcrossRestart(t *testing.T) {
	var q candidateQueue
	var applied []string
	apply := func(c webrtc.ICECandidateInit) error { applied = append(applied, candidateFragment(c)); return nil }
	cand := func(frag string) webrtc.ICECandidateInit {
		return webrtc.ICECandidateInit{Candidate: "candidate:1 1 udp 1 192.0.2.2 4242 typ srflx raddr 10.0.0.1 rport 1234 ufrag " + frag}
	}
	add := func(frag string) {
		if err := q.add(cand(frag), apply); err != nil {
			t.Fatal(err)
		}
	}
	activate := func(frag string) {
		if err := q.activate(frag, apply); err != nil {
			t.Fatal(err)
		}
	}
	add("first")
	activate("first")
	add("next")
	add("first")
	activate("next")
	add("first")
	add("next")
	if !slices.Equal(applied, []string{"first", "first", "next", "next"}) || len(q.pending) != 0 || q.stale != 1 {
		t.Fatalf("%v %+v", applied, q)
	}
	for _, kind := range []string{"srflx", "prflx"} {
		if relayCandidate("candidate:1 1 udp 1 192.0.2.1 3456 typ " + kind) {
			t.Fatal(kind)
		}
	}
}

func TestFixedMuxFallbackAndReflexiveMapping(t *testing.T) {
	ip := netip.MustParseAddr("127.0.0.1")
	names := map[netip.Addr]string{ip: "fixture"}
	occupied, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip.AsSlice()})
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	preferred := occupied.LocalAddr().(*net.UDPAddr).Port
	mux, sockets, actual, err := bindICEMux(names, preferred)
	if err != nil {
		t.Fatal(err)
	}
	defer mux.Close()
	if actual == preferred || actual == 0 {
		t.Fatalf("bad fallback %d", actual)
	}
	var servers []string
	sources := make(chan int, 2)
	for _, port := range []int{44000, 44001} {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip.AsSlice()})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		servers = append(servers, conn.LocalAddr().String())
		go func() {
			buf := make([]byte, 2048)
			n, src, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			m := stun.Message{Raw: buf[:n]}
			if m.Decode() != nil {
				return
			}
			reply, err := stun.Build(stun.BindingSuccess, stun.NewTransactionIDSetter(m.TransactionID), stun.XORMappedAddress{IP: net.IPv4(203, 0, 113, 42), Port: port})
			if err == nil {
				sources <- src.Port
				_, _ = conn.WriteToUDP(reply.Raw, src)
			}
		}()
	}
	frag := "one"
	p := &peer{info: PeerInfo{ID: "other"}, localFrag: frag}
	var logs strings.Builder
	r := &Room{ctx: context.Background(), ws: &websocket.Conn{}, network: &iceNetwork{sockets: sockets, names: names}, send: make(chan message, 2), cfg: Config{Log: func(s string, args ...any) { fmt.Fprintf(&logs, s, args...) }}}
	r.gatherMapped(p, webrtc.ICECandidate{Address: ip.String(), Port: uint16(actual), Component: 1}, webrtc.ICECandidateInit{UsernameFragment: &frag}, servers)
	if len(r.send) != 2 || !strings.Contains(logs.String(), "外部端口随 STUN 目标变化") || strings.Contains(logs.String(), "203.0.113.42") {
		t.Fatalf("sent=%d logs=%s", len(r.send), logs.String())
	}
	for range servers {
		m := <-r.send
		c, err := ice.UnmarshalCandidate(strings.TrimPrefix(m.Candidate.Candidate, "candidate:"))
		if err != nil || c.Type() != ice.CandidateTypeServerReflexive || c.RelatedAddress().Port != actual || candidateFragment(*m.Candidate) != frag {
			t.Fatal(m.Candidate, err)
		}
		if port := <-sources; port != actual {
			t.Fatalf("STUN source %d, mux %d", port, actual)
		}
	}
	if err := mux.Close(); err != nil {
		t.Fatal(err)
	}
	reused, _, port, err := bindICEMux(names, actual)
	if err != nil || port != actual {
		t.Fatal(port, err)
	}
	defer reused.Close()
}

func TestDirectICERestartChangesBothGenerations(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	h := newRecoveryHarness(t)
	connect := func(role string) *Room {
		r, err := Connect(ctx, Config{SignalURL: h.base, Room: "123456", Role: role, HostToken: recoveryToken, DirectOnly: true, IPv4Only: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(r.Close)
		return r
	}
	host, guest := connect("host"), connect("guest")
	await(t, ctx, func() bool { peers := host.Stats().Peers; return len(peers) == 1 && peers[0].Route == "direct" }, "initial direct connection")
	host.mu.RLock()
	p := host.peers[guest.self]
	host.mu.RUnlock()
	p.mu.Lock()
	oldL, oldR := p.localFrag, p.incoming.current
	p.mu.Unlock()
	if err := host.offer(p, true); err != nil {
		t.Fatal(err)
	}
	await(t, ctx, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.localFrag != oldL && p.incoming.current != oldR && p.pc.ICEConnectionState() == webrtc.ICEConnectionStateConnected
	}, "ICE restart did not reconnect with new credentials")
}

func TestFixedMuxDataChannelThroughMappedPort(t *testing.T) {
	mappedDataChannel(t, false)
}

func TestDirectFallbackWhenPreferredPortDropsPeerUDP(t *testing.T) {
	mappedDataChannel(t, true)
}

type stunOnlyPacketConn struct {
	net.PacketConn
	server  string
	dropped atomic.Int32
}

func (c *stunOnlyPacketConn) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		n, from, err := c.PacketConn.ReadFrom(b)
		if err != nil || from.String() == c.server {
			return n, from, err
		}
		c.dropped.Add(1)
	}
}

func (c *stunOnlyPacketConn) WriteTo(b []byte, to net.Addr) (int, error) {
	if to.String() != c.server {
		return len(b), nil
	}
	return c.PacketConn.WriteTo(b, to)
}

// Exchange only mapped endpoints, so a host-to-host shortcut cannot pass.
func mappedDataChannel(t *testing.T, blockPreferred bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ip := netip.MustParseAddr("127.0.0.1")
	names := map[netip.Addr]string{ip: "loopback fixture"}
	var pcs [2]*webrtc.PeerConnection
	var inside [2]netip.AddrPort
	var network *iceNetwork
	var blocked *stunOnlyPacketConn
	server, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip.AsSlice()})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	for i := range pcs {
		var mux *ice.MultiUDPMuxDefault
		var sockets map[netip.Addr]*ice.UniversalUDPMuxDefault
		if blockPreferred && i == 0 {
			conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip.AsSlice()})
			if err != nil {
				t.Fatal(err)
			}
			// Expose only net.PacketConn so the mux cannot bypass the filter via UDPConn methods.
			blocked = &stunOnlyPacketConn{PacketConn: conn, server: server.LocalAddr().String()}
			socket := ice.NewUniversalUDPMuxDefault(ice.UniversalUDPMuxParams{UDPConn: blocked})
			mux = ice.NewMultiUDPMuxDefault(socket)
			sockets = map[netip.Addr]*ice.UniversalUDPMuxDefault{ip: socket}
		} else {
			mux, sockets, _, err = bindICEMux(names, 0)
			if err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() { _ = mux.Close() })
		inside[i] = sockets[ip].LocalAddr().(*net.UDPAddr).AddrPort()
		if i == 0 {
			network = &iceNetwork{mux: mux, sockets: sockets, names: names}
		}
		var se webrtc.SettingEngine
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		se.SetIncludeLoopbackCandidate(true)
		se.SetIPFilter(func(candidate net.IP) bool { return candidate.Equal(ip.AsSlice()) })
		configureDirectICE(&se)
		se.SetICEUDPMux(mux)
		cfg := webrtc.Configuration{}
		if blockPreferred && i == 0 {
			cfg.ICEServers = []webrtc.ICEServer{{URLs: []string{"stun:" + server.LocalAddr().String()}}}
		}
		pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pc.Close() })
		pcs[i] = pc
	}
	gateway, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip.AsSlice()})
	if err != nil {
		t.Fatal(err)
	}
	defer gateway.Close()
	external := gateway.LocalAddr().(*net.UDPAddr)
	const droppedChecks = 12
	var checks atomic.Int32
	go func() {
		buf := make([]byte, 65535)
		for {
			n, src, err := gateway.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			var dest netip.AddrPort
			switch src {
			case inside[0]:
				dest = inside[1]
			case inside[1]:
				// Model a path that drops more checks than the default ICE retry budget.
				if stun.IsMessage(buf[:n]) && checks.Add(1) <= droppedChecks && !blockPreferred {
					continue
				}
				dest = inside[0]
			default:
				continue
			}
			_, _ = gateway.WriteToUDPAddrPort(buf[:n], dest)
		}
	}()
	go func() {
		buf := make([]byte, 1500)
		for {
			n, src, err := server.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			m := stun.Message{Raw: buf[:n]}
			if m.Decode() != nil || m.Type != stun.BindingRequest {
				continue
			}
			mapped := src
			if src == inside[0] {
				mapped = external.AddrPort()
			}
			reply, err := stun.Build(stun.BindingSuccess, stun.NewTransactionIDSetter(m.TransactionID), stun.XORMappedAddress{IP: mapped.Addr().AsSlice(), Port: int(mapped.Port())})
			if err == nil {
				_, _ = server.WriteToUDPAddrPort(reply.Raw, src)
			}
		}
	}()
	got := make(chan string, 1)
	pcs[1].OnDataChannel(func(dc *webrtc.DataChannel) {
		dc.OnMessage(func(msg webrtc.DataChannelMessage) { got <- string(msg.Data) })
	})
	dc, err := pcs[0].CreateDataChannel("mapped", nil)
	if err != nil {
		t.Fatal(err)
	}
	dc.OnOpen(func() { _ = dc.SendText("via mapping") })
	candidates := make(chan *webrtc.ICECandidate, 2)
	pcs[0].OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil {
			candidates <- c
		}
	})
	for i, pc := range pcs {
		var desc webrtc.SessionDescription
		if i == 0 {
			desc, err = pc.CreateOffer(nil)
		} else {
			desc, err = pc.CreateAnswer(nil)
		}
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(desc.SDP, "a=candidate:") {
			t.Fatal("unexpected host candidate in SDP")
		}
		if err = pc.SetLocalDescription(desc); err != nil {
			t.Fatal(err)
		}
		if err = pcs[1-i].SetRemoteDescription(desc); err != nil {
			t.Fatal(err)
		}
	}
	var host, fallback *webrtc.ICECandidate
	for host == nil || (blockPreferred && fallback == nil) {
		select {
		case c := <-candidates:
			switch c.Typ {
			case webrtc.ICECandidateTypeHost:
				host = c
			case webrtc.ICECandidateTypeSrflx:
				fallback = c
			}
		case <-ctx.Done():
			t.Fatalf("missing ICE candidates: host=%v fallback=%v", host, fallback)
		}
	}
	init := host.ToJSON()
	frag := candidateFragment(init)
	if frag == "" {
		t.Fatal("no ufrag")
	}
	init.UsernameFragment = &frag
	r := Room{ctx: ctx, network: network, send: make(chan message, 1), ws: &websocket.Conn{}, cfg: Config{Log: t.Logf}}
	r.gatherMapped(&peer{localFrag: frag}, *host, init, []string{server.LocalAddr().String()})
	select {
	case m := <-r.send:
		if err = pcs[1].AddICECandidate(*m.Candidate); err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("no mapped candidate")
	}
	if blockPreferred {
		await(t, ctx, func() bool { return blocked.dropped.Load() > 0 }, "no peer checks reached the blocked preferred socket")
		if fallback.RelatedPort == host.Port || fallback.Port == host.Port {
			t.Fatalf("fallback reused preferred UDP port %d", host.Port)
		}
		if err := pcs[1].AddICECandidate(fallback.ToJSON()); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case msg := <-got:
		if msg != "via mapping" {
			t.Fatal(msg)
		}
	case <-ctx.Done():
		t.Fatalf("no data through mapped port after %d STUN packets", checks.Load())
	}
	if blockPreferred {
		pair, err := pcs[0].SCTP().Transport().ICETransport().GetSelectedCandidatePair()
		if err != nil || pair == nil || pair.Local.Typ != webrtc.ICECandidateTypeSrflx || pair.Local.Port != fallback.Port {
			t.Fatalf("data did not use the fallback port %d: %v, %v", fallback.Port, pair, err)
		}
	}
}
