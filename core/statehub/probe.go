package statehub

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/pion/stun/v4"
	"lanlink/core/transport"
)

var probeSTUNServers = transport.DefaultSTUNServers()

// probeNetwork leaves unavailable measurements unset; TURN requires a separate credentialed check.
func probeNetwork(ctx context.Context, address string, signalClient *transport.SignalClient) (Identity, Services, []string) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	type signalResult struct {
		identity transport.Identity
		service  ServiceProbe
		err      error
	}
	signal := make(chan signalResult, 1)
	go func() {
		if address == "" {
			signal <- signalResult{}
			return
		}
		start := time.Now()
		identity, err := signalClient.WhoAmI(ctx, address)
		ok := err == nil
		service := ServiceProbe{OK: &ok}
		if ok {
			ms := float64(time.Since(start)) / float64(time.Millisecond)
			service.RTTMS = &ms
		}
		signal <- signalResult{identity, service, err}
	}()

	type stunResult struct {
		identity Identity
		service  ServiceProbe
		notes    []string
	}
	stunDone := make(chan stunResult, 1)
	go func() {
		identity, service, notes := probeSTUN(ctx, probeSTUNServers)
		stunDone <- stunResult{identity, service, notes}
	}()
	s, n := <-signal, <-stunDone
	n.identity.PublicIP, n.identity.Country, n.identity.Org = s.identity.PublicIP, s.identity.Country, s.identity.Org
	if s.err != nil {
		n.notes = append(n.notes, fmt.Sprintf("信令服务探测失败：%v", s.err))
	}
	return n.identity, Services{Signal: s.service, STUN: n.service}, n.notes
}

type stunTransaction struct {
	address *net.UDPAddr
	request *stun.Message
	sent    time.Time
	mapped  *stun.XORMappedAddress
}

func probeSTUN(ctx context.Context, servers []string) (Identity, ServiceProbe, []string) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	identity := Identity{}
	service := ServiceProbe{}
	var notes []string
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero})
	if err != nil {
		ok := false
		service.OK = &ok
		return identity, service, []string{fmt.Sprintf("无法创建 STUN 探测套接字：%v", err)}
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	txns := make([]stunTransaction, len(servers))
	for i, server := range servers {
		host, portText, err := net.SplitHostPort(server)
		if err != nil {
			notes = append(notes, fmt.Sprintf("STUN 地址无效：%s", server))
			continue
		}
		port, err := strconv.Atoi(portText)
		if err != nil || port < 1 || port > 65535 {
			notes = append(notes, fmt.Sprintf("STUN 端口无效：%s", server))
			continue
		}
		ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host)
		if err != nil || len(ips) == 0 {
			notes = append(notes, fmt.Sprintf("无法解析 STUN 地址：%s", server))
			continue
		}
		addr := &net.UDPAddr{IP: ips[0], Port: port}
		if identity.LANIP == nil {
			if route, err := net.DialUDP("udp4", nil, addr); err == nil {
				ip := route.LocalAddr().(*net.UDPAddr).IP
				if !ip.IsUnspecified() && !ip.IsLoopback() {
					value := ip.String()
					identity.LANIP = &value
				}
				_ = route.Close()
			}
		}
		request, err := stun.Build(stun.TransactionID, stun.BindingRequest)
		if err != nil {
			notes = append(notes, "无法创建 STUN 请求")
			continue
		}
		txns[i] = stunTransaction{address: addr, request: request}
	}
	deadline, _ := ctx.Deadline()
	buf := make([]byte, 65535)
	remaining := 0
	for i := range txns {
		if txns[i].request != nil {
			remaining++
		}
	}
	var firstRTT *float64
	for remaining > 0 && ctx.Err() == nil {
		for i := range txns {
			t := &txns[i]
			if t.request != nil && t.mapped == nil && time.Since(t.sent) >= 500*time.Millisecond {
				t.sent = time.Now()
				_, _ = conn.WriteToUDP(t.request.Raw, t.address)
			}
		}
		readDeadline := time.Now().Add(500 * time.Millisecond)
		if deadline.Before(readDeadline) {
			readDeadline = deadline
		}
		_ = conn.SetReadDeadline(readDeadline)
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			if e, ok := err.(net.Error); ok && e.Timeout() && time.Now().Before(deadline) {
				continue
			}
			break
		}
		msg := &stun.Message{Raw: append([]byte(nil), buf[:n]...)}
		if msg.Decode() != nil || msg.Type != stun.BindingSuccess {
			continue
		}
		for i := range txns {
			t := &txns[i]
			if t.request == nil || t.mapped != nil || msg.TransactionID != t.request.TransactionID || !from.IP.Equal(t.address.IP) || from.Port != t.address.Port {
				continue
			}
			var mapped stun.XORMappedAddress
			if mapped.GetFrom(msg) != nil || mapped.IP.To4() == nil || mapped.Port < 1 || mapped.Port > 65535 {
				continue
			}
			t.mapped = &mapped
			remaining--
			if firstRTT == nil {
				ms := float64(time.Since(t.sent)) / float64(time.Millisecond)
				firstRTT = &ms
			}
			break
		}
	}
	ok := firstRTT != nil
	service.OK, service.RTTMS = &ok, firstRTT
	if len(txns) == 2 && txns[0].mapped != nil && txns[1].mapped != nil {
		value := "映射一致"
		if txns[0].mapped.Port != txns[1].mapped.Port || !txns[0].mapped.IP.Equal(txns[1].mapped.IP) {
			value = "映射随目标变化"
		}
		// shortcut: two mappings do not reveal NAT filtering behavior; use RFC 5780 tests for full classification.
		identity.NATType = &value
	} else {
		notes = append(notes, "STUN 探测未获得两个有效映射，无法判断映射是否一致")
	}
	return identity, service, notes
}
