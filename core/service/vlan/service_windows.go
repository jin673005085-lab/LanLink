//go:build windows

package vlan

import (
	"context"
	"fmt"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4"
	"lanlink/core/service"
	"lanlink/core/transport"
)

const sendBudget = 128 * MTU

var _ service.Service = (*Service)(nil)

type device interface {
	Configure(netip.Addr) error
	Read(context.Context) ([]byte, error)
	Write([]byte) error
	Close() error
}

type Service struct {
	dev    device
	log    func(string, ...any)
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu              sync.Mutex
	started, closed bool
	state           transport.VLANState
	noiseFilter     bool
	channels        map[string]*webrtc.DataChannel

	fromDevice, sent, injected, writeFailed, noChannel, sendFailed, filtered atomic.Uint64
}

func New(log func(string, ...any)) (*Service, error) {
	dev, err := newAdapter()
	if err != nil {
		return nil, err
	}
	return newService(dev, log), nil
}

func newService(dev device, log func(string, ...any)) *Service {
	if log == nil {
		log = func(string, ...any) {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{dev: dev, log: log, ctx: ctx, cancel: cancel, done: make(chan struct{}), noiseFilter: true, channels: make(map[string]*webrtc.DataChannel)}
}

func (s *Service) SetNoiseFilter(enabled bool) {
	s.mu.Lock()
	s.noiseFilter = enabled
	s.mu.Unlock()
}

func (s *Service) Attach(room *transport.Room) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.started {
		return fmt.Errorf("虚拟网卡已关闭或已加入房间")
	}
	if err := room.Err(); err != nil {
		return err
	}
	state, changed := room.WatchVLAN()
	if !state.IP.IsValid() {
		return fmt.Errorf("房间尚未分配虚拟 IP")
	}
	if err := s.dev.Configure(state.IP); err != nil {
		return err
	}
	s.state = state
	s.started = true
	go s.run(room, changed)
	s.log(transport.DiagnosticPrefix+"网卡已就绪，虚拟 IP %s，网段 %s，MTU %d，降噪 %t", state.IP, state.Subnet, MTU, s.noiseFilter)
	return nil
}

func (s *Service) Close() {
	s.mu.Lock()
	cleanup := !s.closed && !s.started
	s.closed = true
	s.cancel()
	s.mu.Unlock()
	if cleanup {
		s.cleanup()
	}
	<-s.done
}

func (s *Service) cleanup() {
	s.mu.Lock()
	s.closed = true
	channels := s.channels
	s.channels = nil
	s.mu.Unlock()
	for _, dc := range channels {
		_ = dc.Close()
	}
	if err := s.dev.Close(); err != nil {
		s.log("虚拟网卡清理失败：%v", err)
	}
	close(s.done)
}

func (s *Service) run(room *transport.Room, changed <-chan struct{}) {
	reader := make(chan error, 1)
	go func() { reader <- s.read() }()
	defer func() {
		s.cancel()
		<-reader
		s.cleanup()
	}()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	report := time.NewTicker(15 * time.Second)
	defer report.Stop()
	defer s.logTraffic()
	for {
		s.openChannels(room)
		select {
		case <-s.ctx.Done():
			return
		case <-room.Done():
			return
		case err := <-reader:
			// Leave the completion token for deferred teardown.
			reader <- err
			if err != nil && s.ctx.Err() == nil {
				s.log(transport.DiagnosticPrefix+"读取虚拟网卡失败（%s）", transport.DiagnosticCause(err))
				s.log("读取虚拟网卡失败：%v", err)
				room.Close()
			}
			return
		case <-tick.C:
		case <-report.C:
			s.logTraffic()
		case <-changed:
			var next transport.VLANState
			next, changed = room.WatchVLAN()
			if err := s.apply(next); err != nil {
				s.log(transport.DiagnosticPrefix+"切换虚拟网段失败（%s）", transport.DiagnosticCause(err))
				s.log("切换虚拟网段失败：%v", err)
				room.Close()
				return
			}
		}
	}
}

func (s *Service) apply(next transport.VLANState) error {
	s.mu.Lock()
	moved := next.IP != s.state.IP
	if moved {
		if err := s.dev.Configure(next.IP); err != nil {
			s.mu.Unlock()
			return err
		}
	}
	s.state = next
	var retired []*webrtc.DataChannel
	for id, dc := range s.channels {
		if !next.Peers[id].IsValid() {
			retired = append(retired, dc)
			delete(s.channels, id)
		}
	}
	s.mu.Unlock()
	for _, dc := range retired {
		_ = dc.Close()
	}
	if moved {
		s.log(transport.DiagnosticPrefix+"虚拟网段已切换到 %s，本机虚拟 IP %s，请用新 IP 重新连接游戏", next.Subnet, next.IP)
	}
	return nil
}

func (s *Service) openChannels(room *transport.Room) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	for id := range s.state.Peers {
		if room.SelfID() >= id {
			continue
		}
		dc := s.channels[id]
		if dc != nil && dc.ReadyState() != webrtc.DataChannelStateClosed {
			continue
		}
		dc, err := room.OpenStream(id, false)
		if err == nil {
			s.bind(id, dc)
		}
	}
}

func (s *Service) Matches(_ transport.PeerInfo, dc *webrtc.DataChannel) bool {
	return dc != nil && !dc.Ordered() && dc.MaxRetransmits() != nil && *dc.MaxRetransmits() == 0 && dc.MaxPacketLifeTime() == nil
}

func (s *Service) Handle(peer transport.PeerInfo, dc *webrtc.DataChannel) {
	s.mu.Lock()
	old := s.channels[peer.ID]
	if !s.Matches(peer, dc) || s.closed || (old != nil && old.ReadyState() != webrtc.DataChannelStateClosed) {
		s.mu.Unlock()
		if dc != nil {
			_ = dc.Close()
		}
		return
	}
	s.bind(peer.ID, dc)
	s.mu.Unlock()
}

func (s *Service) bind(id string, dc *webrtc.DataChannel) {
	s.channels[id] = dc
	dc.OnOpen(func() {
		s.log(transport.DiagnosticPrefix+"成员 %s 的 IP 数据通道已打开", transport.PeerTag(id))
	})
	dc.OnMessage(func(message webrtc.DataChannelMessage) {
		packet := message.Data
		if message.IsString || len(packet) == 0 {
			return
		}
		marked := packet[0] == groupFrame
		var origin netip.Addr
		if marked {
			if len(packet) < 5 {
				return
			}
			origin = netip.AddrFrom4([4]byte(packet[1:5]))
			packet = packet[5:]
		}
		src, dst, ok := packetIPs(packet)
		if !ok {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed || s.channels[id] != dc || !s.state.IP.Is4() || src != s.state.Peers[id] {
			return
		}
		if marked {
			if origin != src || !groupDestination(dst, s.state.IP) || (s.noiseFilter && noisyUDP(packet)) {
				return
			}
		} else if dst != s.state.IP {
			return
		}
		// The authenticated peer is the origin. Incoming frames only enter Wintun.
		if err := s.dev.Write(packet); err != nil {
			s.writeFailed.Add(1)
		} else {
			s.injected.Add(1)
		}
	})
}

func (s *Service) read() error {
	for s.ctx.Err() == nil {
		packet, err := s.dev.Read(s.ctx)
		if err != nil {
			return err
		}
		src, dst, ok := packetIPs(packet)
		if !ok {
			continue
		}
		s.mu.Lock()
		if s.closed || src != s.state.IP {
			// A packet reinjected from another member is never a local packet.
			s.mu.Unlock()
			continue
		}
		s.fromDevice.Add(1)
		if groupDestination(dst, src) {
			if s.noiseFilter && noisyUDP(packet) {
				s.filtered.Add(1)
				s.mu.Unlock()
				continue
			}
			channels := make([]*webrtc.DataChannel, 0, len(s.state.Peers))
			for id := range s.state.Peers {
				channels = append(channels, s.channels[id])
			}
			s.mu.Unlock()
			if len(channels) == 0 {
				s.noChannel.Add(1)
			} else {
				origin := src.As4()
				frame := []byte{groupFrame, origin[0], origin[1], origin[2], origin[3]}
				frame = append(frame, packet...)
				for _, dc := range channels {
					s.sendPacket(dc, frame)
				}
			}
			continue
		}
		var channel *webrtc.DataChannel
		for id, ip := range s.state.Peers {
			if dst == ip {
				channel = s.channels[id]
				break
			}
		}
		s.mu.Unlock()
		s.sendPacket(channel, packet)
	}
	return nil
}

func (s *Service) sendPacket(dc *webrtc.DataChannel, data []byte) {
	if dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
		s.noChannel.Add(1)
		return
	}
	if dc.BufferedAmount()+uint64(len(data)) > sendBudget || dc.Send(data) != nil {
		s.sendFailed.Add(1)
		return
	}
	s.sent.Add(1)
}

func (s *Service) logTraffic() {
	s.mu.Lock()
	peers, open := len(s.state.Peers), 0
	for id := range s.state.Peers {
		if dc := s.channels[id]; dc != nil && dc.ReadyState() == webrtc.DataChannelStateOpen {
			open++
		}
	}
	s.mu.Unlock()
	s.log(transport.DiagnosticPrefix+"虚拟网卡累计包数　通道 %d/%d，本机发出 %d，交给通道 %d，写入本机 %d，写入失败 %d，无可用通道 %d，拥塞或发送失败 %d，出站降噪 %d", open, peers, s.fromDevice.Load(), s.sent.Load(), s.injected.Load(), s.writeFailed.Load(), s.noChannel.Load(), s.sendFailed.Load(), s.filtered.Load())
}
