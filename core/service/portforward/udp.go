package portforward

import (
	"context"
	"fmt"
	"net"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4"
)

const udpIdle = 60 * time.Second

type udpFlow struct {
	address *net.UDPAddr
	packets chan []byte
	last    atomic.Int64
}

func (s *Service) readUDP() {
	buffer := make([]byte, 65536)
	for {
		n, address, err := s.udp.ReadFromUDP(buffer)
		if err != nil {
			return
		}
		if n > maxUDPSize {
			continue
		}
		key := address.String()
		s.mu.Lock()
		flow := s.udpFlows[key]
		if flow == nil && len(s.udpFlows) < maxPeerChannels {
			flow = &udpFlow{address: address, packets: make(chan []byte, 8)}
			flow.last.Store(time.Now().UnixNano())
			s.udpFlows[key] = flow
			go s.guestUDP(key, flow)
		}
		s.mu.Unlock()
		if flow == nil {
			continue
		}
		flow.last.Store(time.Now().UnixNano())
		packet := append([]byte{}, buffer[:n]...)
		select {
		case flow.packets <- packet:
		default:
		}
	}
}

func (s *Service) guestUDP(key string, flow *udpFlow) {
	defer func() {
		s.mu.Lock()
		if s.udpFlows[key] == flow {
			delete(s.udpFlows, key)
		}
		s.mu.Unlock()
	}()
	label, err := s.tunnelLabel("udp", udpPrefix)
	if err != nil {
		s.log("%v", err)
		return
	}
	ordered, retries := false, uint16(0)
	ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
	dc, err := s.network.Open(ctx, s.network.HostID(), label, &webrtc.DataChannelInit{Ordered: &ordered, MaxRetransmits: &retries})
	cancel()
	if err != nil {
		s.log("无法建立 UDP 通道：%v", err)
		return
	}
	ch := s.attach(s.network.HostID(), dc)
	if ch == nil {
		return
	}
	defer ch.close()
	ch.onMessage(func(message webrtc.DataChannelMessage) {
		if message.IsString || len(message.Data) > maxUDPSize {
			ch.close()
			return
		}
		flow.last.Store(time.Now().UnixNano())
		if _, err := s.udp.WriteToUDP(message.Data, flow.address); err != nil && ch.ctx.Err() == nil {
			s.log("无法返回本机 UDP 数据：%v", err)
		}
	})
	onOpen(ch, func() {
		for {
			select {
			case <-ch.ctx.Done():
				return
			case packet := <-flow.packets:
				if err := ch.sendUDP(packet); err != nil {
					ch.close()
					return
				}
			}
		}
	})
	s.waitUDPIdle(ch, &flow.last)
}

func (s *Service) hostUDP(peer string, dc *webrtc.DataChannel) {
	ch := s.attach(peer, dc)
	if ch == nil {
		return
	}
	packets := make(chan []byte, 8)
	var last atomic.Int64
	last.Store(time.Now().UnixNano())
	ch.onMessage(func(message webrtc.DataChannelMessage) {
		if message.IsString || len(message.Data) > maxUDPSize {
			ch.close()
			return
		}
		last.Store(time.Now().UnixNano())
		packet := append([]byte{}, message.Data...)
		select {
		case packets <- packet:
		default:
		}
	})
	onOpen(ch, func() {
		defer ch.close()
		targetIP, _, _ := net.SplitHostPort(s.cfg.Target)
		conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.ParseIP(targetIP), Port: s.cfg.UDPPort})
		if err != nil {
			s.log("无法连接房主 UDP 端口 %d：%v", s.cfg.UDPPort, err)
			return
		}
		defer conn.Close()
		go func() { <-ch.ctx.Done(); _ = conn.Close() }()
		go func() {
			buffer := make([]byte, 65536)
			for {
				n, readErr := conn.Read(buffer)
				if readErr != nil {
					ch.close()
					return
				}
				if n > maxUDPSize {
					continue
				}
				last.Store(time.Now().UnixNano())
				if err := ch.sendUDP(buffer[:n]); err != nil {
					ch.close()
					return
				}
			}
		}()
		for {
			select {
			case <-ch.ctx.Done():
				return
			case packet := <-packets:
				if _, err := conn.Write(packet); err != nil {
					s.log("无法发送到房主 UDP 游戏端口：%v", err)
					return
				}
			}
		}
	})
	go func() { s.waitUDPIdle(ch, &last); ch.close() }()
}

func (s *Service) waitUDPIdle(ch *session, last *atomic.Int64) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	opening := time.NewTimer(20 * time.Second)
	defer opening.Stop()
	for {
		select {
		case <-ch.ctx.Done():
			return
		case <-opening.C:
			// Local UDP keepalives must not extend the opening deadline.
			if ch.dc.ReadyState() != webrtc.DataChannelStateOpen {
				return
			}
		case <-ticker.C:
			if time.Since(time.Unix(0, last.Load())) >= udpIdle {
				return
			}
		}
	}
}

func (ch *session) sendUDP(packet []byte) error {
	if len(packet) > maxUDPSize {
		return fmt.Errorf("UDP 数据报超过 %d 字节", maxUDPSize)
	}
	ch.sendMu.Lock()
	defer ch.sendMu.Unlock()
	if err := ch.ctx.Err(); err != nil {
		return err
	}
	if ch.dc.BufferedAmount() > 256*1024 {
		return nil
	}
	return ch.dc.Send(packet)
}
