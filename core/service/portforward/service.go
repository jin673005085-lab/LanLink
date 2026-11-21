package portforward

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"lanlink/core/service"
	"lanlink/core/transport"

	"github.com/pion/webrtc/v4"
)

const (
	tcpPrefix       = "lanlink/pf/tcp/v2/"
	udpPrefix       = "lanlink/pf/udp/"
	mcLabel         = "lanlink/pf/mc/v1"
	maxChannels     = 256
	maxPeerChannels = 64
	maxUDPSize      = 65507
)

type Network interface {
	HostID() string
	SelfID() string
	Peers() []transport.PeerInfo
	Open(context.Context, string, string, *webrtc.DataChannelInit) (*webrtc.DataChannel, error)
}

type Config struct {
	// Target and Listen are numeric local IPv4:port addresses. Empty values
	// preserve the legacy TCPPort/ListenPort configuration.
	Target string
	// Protocol selects an explicit manual tunnel ("tcp" or "udp"); empty keeps legacy behavior.
	Protocol   string
	TargetPort int
	Listen     string
	Role       string
	TCPPort    int
	UDPPort    int
	ListenPort int
	Discovery  bool
	AutoTarget bool // Host TCP port comes from a fresh local Minecraft announcement.
	Interface  string
	Log        func(string, ...any)
}

type Service struct {
	ctx       context.Context
	cancel    context.CancelFunc
	network   Network
	cfg       Config
	mu        sync.Mutex
	sessions  map[*webrtc.DataChannel]*session
	listener  net.Listener
	udp       *net.UDPConn
	multicast *net.UDPConn
	iface     *net.Interface
	udpFlows  map[string]*udpFlow
	discovery map[string]*session
	tcpSlots  chan struct{}
	localIPs  map[string]struct{}

	announcementMu       sync.Mutex
	hostAnnouncement     []byte
	hostAnnouncementPort int
	hostAnnouncementAt   time.Time
}

var _ service.Service = (*Service)(nil)

func Start(ctx context.Context, network Network, cfg Config) (*Service, error) {
	var err error
	cfg, err = normalizeConfig(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.Role != "host" && cfg.Role != "guest" {
		return nil, fmt.Errorf("端口转发角色必须为 host 或 guest")
	}
	if cfg.Role == "host" && cfg.Protocol != "udp" && !validPort(cfg.TCPPort) || cfg.Role == "guest" && !validPort(cfg.ListenPort) {
		return nil, fmt.Errorf("TCP 端口必须在 1–65535 之间")
	}
	if cfg.UDPPort < 0 || cfg.UDPPort > 65535 {
		return nil, fmt.Errorf("UDP 端口必须为 0（关闭）或 1–65535")
	}
	if network == nil {
		return nil, fmt.Errorf("尚未连接房间")
	}
	serviceCtx, cancel := context.WithCancel(ctx)
	s := &Service{ctx: serviceCtx, cancel: cancel, network: network, cfg: cfg,
		sessions: make(map[*webrtc.DataChannel]*session), udpFlows: make(map[string]*udpFlow), discovery: make(map[string]*session), tcpSlots: make(chan struct{}, maxPeerChannels)}
	if cfg.Interface != "" {
		var err error
		s.iface, err = net.InterfaceByName(cfg.Interface)
		if err != nil {
			cancel()
			return nil, fmt.Errorf("找不到网卡 %q：%w", cfg.Interface, err)
		}
	}
	if cfg.Role == "guest" {
		var err error
		listenIP, _, _ := net.SplitHostPort(cfg.Listen)
		if listenIP == "0.0.0.0" {
			s.localIPs, err = localIPv4Addresses()
			if err != nil {
				cancel()
				return nil, fmt.Errorf("无法读取本机 IPv4 地址：%w", err)
			}
		}
		if cfg.Protocol != "udp" {
			s.listener, err = net.Listen("tcp4", cfg.Listen)
			if err != nil {
				cancel()
				return nil, fmt.Errorf("无法监听本机 TCP 端口 %d：%w", cfg.ListenPort, err)
			}
		}
		if cfg.Protocol == "udp" || cfg.Protocol == "" && cfg.UDPPort != 0 {
			udpIP := net.ParseIP(listenIP)
			if udpIP.IsUnspecified() {
				udpIP = net.IPv4(127, 0, 0, 1)
			}
			s.udp, err = net.ListenUDP("udp4", &net.UDPAddr{IP: udpIP, Port: cfg.ListenPort})
			if err != nil {
				s.Close()
				return nil, fmt.Errorf("无法监听本机 UDP 端口 %d：%w", cfg.ListenPort, err)
			}
		}
	}
	if cfg.Discovery {
		if err := s.startDiscovery(); err != nil {
			s.Close()
			return nil, err
		}
	}
	go func() { <-s.ctx.Done(); s.Close() }()
	if s.listener != nil {
		go s.acceptTCP()
	}
	if s.udp != nil {
		go s.readUDP()
	}
	return s, nil
}

func validPort(port int) bool { return port >= 1 && port <= 65535 }

func localIPv4Addresses() (map[string]struct{}, error) {
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	ips := make(map[string]struct{})
	for _, address := range addresses {
		if network, ok := address.(*net.IPNet); ok && network.IP.To4() != nil {
			ips[network.IP.String()] = struct{}{}
		}
	}
	return ips, nil
}

func localTCPSource(address net.Addr, localIPs map[string]struct{}) bool {
	tcp, ok := address.(*net.TCPAddr)
	if !ok {
		return false
	}
	if tcp.IP.IsLoopback() {
		return true
	}
	_, local := localIPs[tcp.IP.String()]
	return local
}

func (s *Service) log(format string, args ...any) {
	if s.cfg.Log != nil {
		s.cfg.Log(format, args...)
	}
}

func (s *Service) Close() {
	s.cancel()
	if s.listener != nil {
		_ = s.listener.Close()
	}
	if s.udp != nil {
		_ = s.udp.Close()
	}
	if s.multicast != nil {
		_ = s.multicast.Close()
	}
	s.mu.Lock()
	channels := make([]*session, 0, len(s.sessions))
	for _, ch := range s.sessions {
		channels = append(channels, ch)
	}
	s.mu.Unlock()
	for _, ch := range channels {
		ch.close()
	}
}

// Matches reports whether this service owns a channel, including peer and reliability checks.
// Dispatch synchronously to exactly one matching service; close unmatched channels.
func (s *Service) Matches(peer transport.PeerInfo, dc *webrtc.DataChannel) bool {
	if s.ctx.Err() != nil || dc == nil {
		return false
	}
	label := dc.Label()
	if s.cfg.Role == "guest" {
		return peer.ID == s.network.HostID() && peer.Role == "host" && label == mcLabel && s.cfg.Discovery && reliable(dc)
	}
	if s.cfg.Role != "host" || peer.Role != "guest" {
		return false
	}
	if s.cfg.Protocol != "" {
		prefix := manualPrefix(s.cfg.Protocol, s.cfg.TargetPort)
		return validLabel(label, prefix) && (s.cfg.Protocol == "tcp" && reliable(dc) || s.cfg.Protocol == "udp" && unreliable(dc))
	}
	return validLabel(label, tcpPrefix) && reliable(dc) || validLabel(label, udpPrefix) && s.cfg.UDPPort != 0 && unreliable(dc)
}

func (s *Service) Handle(peer transport.PeerInfo, dc *webrtc.DataChannel) {
	if !s.Matches(peer, dc) {
		s.log("已拒绝成员 %s 的未授权业务通道", peer.ID)
		if dc != nil {
			_ = dc.Close()
		}
		return
	}
	if s.cfg.Role == "guest" {
		s.receiveDiscovery(peer.ID, dc)
	} else if s.cfg.Protocol == "udp" || s.cfg.Protocol == "" && validLabel(dc.Label(), udpPrefix) {
		s.hostUDP(peer.ID, dc)
	} else {
		s.hostTCP(peer.ID, dc)
	}
}

func manualPrefix(protocol string, port int) string {
	return "lanlink/pf/manual/v1/" + protocol + "/" + strconv.Itoa(port) + "/"
}

func (s *Service) tunnelLabel(protocol, legacyPrefix string) (string, error) {
	if s.cfg.Protocol != "" {
		return channelLabel(manualPrefix(protocol, s.cfg.TargetPort))
	}
	return channelLabel(legacyPrefix)
}

func validLabel(label, prefix string) bool {
	if !strings.HasPrefix(label, prefix) || len(label) != len(prefix)+32 {
		return false
	}
	_, err := hex.DecodeString(label[len(prefix):])
	return err == nil
}

func reliable(dc *webrtc.DataChannel) bool {
	return dc.Ordered() && dc.MaxRetransmits() == nil && dc.MaxPacketLifeTime() == nil
}

func unreliable(dc *webrtc.DataChannel) bool {
	return !dc.Ordered() && dc.MaxRetransmits() != nil && *dc.MaxRetransmits() == 0 && dc.MaxPacketLifeTime() == nil
}

func channelLabel(prefix string) (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", fmt.Errorf("无法生成连接编号：%w", err)
	}
	return prefix + hex.EncodeToString(id[:]), nil
}

type session struct {
	announcement guestAnnouncement
	ctx          context.Context
	cancel       context.CancelFunc
	dc           *webrtc.DataChannel
	wake         chan struct{}
	once         sync.Once
	sendMu       sync.Mutex
	callbacks    *channelCallbacks
	release      func()
	peer         string
}

func (s *Service) attach(peer string, dc *webrtc.DataChannel) *session {
	s.mu.Lock()
	count := 0
	for _, ch := range s.sessions {
		if ch.peer == peer {
			count++
		}
	}
	if s.ctx.Err() != nil || len(s.sessions) >= maxChannels || count >= maxPeerChannels {
		s.mu.Unlock()
		s.log("成员 %s 的转发连接数已达上限", peer)
		_ = dc.Close()
		return nil
	}
	ctx, cancel := context.WithCancel(s.ctx)
	ch := &session{ctx: ctx, cancel: cancel, dc: dc, wake: make(chan struct{}, 1), peer: peer}
	ch.release = func() {
		s.mu.Lock()
		delete(s.sessions, dc)
		if s.discovery[peer] == ch {
			delete(s.discovery, peer)
		}
		s.mu.Unlock()
	}
	h := &channelCallbacks{}
	ch.callbacks = h
	h.onClose = ch.close
	h.onError = func(err error) { s.log("转发通道异常：%v", err); ch.close() }
	h.onLow = func() {
		select {
		case ch.wake <- struct{}{}:
		default:
		}
	}
	s.sessions[dc] = ch
	s.mu.Unlock()
	// Install each Pion callback only ONCE. OnOpen/OnClose setters reset
	// Pion's internal sync.Once and must not be called concurrently with firing.
	dc.SetBufferedAmountLowThreshold(256 * 1024)
	dc.OnBufferedAmountLow(func() { h.event(eventLow) })
	dc.OnMessage(h.message)
	dc.OnOpen(func() { h.event(eventOpen) })
	dc.OnClose(func() { h.event(eventClose) })
	dc.OnError(h.failure)
	go func() { <-ctx.Done(); ch.close() }()
	return ch
}

func (ch *session) close() {
	ch.once.Do(func() {
		ch.cancel()
		ch.callbacks.clear()
		ch.release()
		_ = ch.dc.Close()
	})
}

func (ch *session) send(data []byte) error {
	ch.sendMu.Lock()
	defer ch.sendMu.Unlock()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	for ch.dc.BufferedAmount() > 512*1024 {
		select {
		case <-ch.ctx.Done():
			return ch.ctx.Err()
		case <-ch.wake:
		case <-timer.C:
			return fmt.Errorf("转发通道拥塞超过 30 秒")
		}
	}
	if err := ch.ctx.Err(); err != nil {
		return err
	}
	return ch.dc.Send(data)
}

func (ch *session) onMessage(fn func(webrtc.DataChannelMessage)) {
	h := ch.callbacks
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.closed {
		h.onMessage = fn
	}
}

func onOpen(ch *session, fn func()) {
	var once sync.Once
	start := func() {
		once.Do(func() {
			go func() {
				if ch.ctx.Err() == nil {
					fn()
				}
			}()
		})
	}
	h := ch.callbacks
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.onOpen = start
	h.mu.Unlock()
	if ch.dc.ReadyState() == webrtc.DataChannelStateOpen {
		start()
	}
}
