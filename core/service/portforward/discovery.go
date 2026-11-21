package portforward

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"lanlink/core/transport"

	"github.com/pion/webrtc/v4"
	"golang.org/x/net/ipv4"
)

const (
	mcInterval = 1500 * time.Millisecond
	mcExpiry   = 6 * time.Second
)

var multicastAddress = &net.UDPAddr{IP: net.IPv4(224, 0, 2, 60), Port: 4445}

func discoveryInterfaces(selected *net.Interface) ([]net.Interface, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("无法读取本机网卡：%w", err)
	}
	var result []net.Interface
	for _, iface := range interfaces {
		if selected != nil && iface.Index != selected.Index || iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagMulticast == 0 {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			if selected != nil {
				return nil, fmt.Errorf("无法读取公告网卡地址：%w", err)
			}
			continue
		}
		for _, address := range addresses {
			if network, ok := address.(*net.IPNet); ok && network.IP.To4() != nil {
				result = append(result, iface)
				break
			}
		}
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("没有可用的 IPv4 组播网卡，请检查网卡状态")
	}
	return result, nil
}

func (s *Service) startDiscovery() error {
	if s.cfg.Role != "host" {
		return s.startGuestDiscovery()
	}
	interfaces, err := discoveryInterfaces(s.iface)
	if err != nil {
		return err
	}
	localIPs, err := localIPv4Addresses()
	if err != nil {
		return fmt.Errorf("无法读取本机 IPv4 地址：%w", err)
	}
	// ListenMulticastUDP creates a reusable socket on Windows and joins the first group.
	var conn *net.UDPConn
	var joined int
	for i := range interfaces {
		iface := &interfaces[i]
		if conn == nil {
			conn, err = net.ListenMulticastUDP("udp4", iface, multicastAddress)
		} else {
			err = ipv4.NewPacketConn(conn).JoinGroup(iface, multicastAddress)
		}
		if err != nil {
			s.log("无法在网卡 %s 接收 Minecraft 公告：%v", iface.Name, err)
			continue
		}
		joined++
	}
	if joined == 0 {
		return fmt.Errorf("无法监听 Minecraft 局域网公告，请检查网卡和防火墙：%w", err)
	}
	if err = ipv4.NewPacketConn(conn).SetMulticastLoopback(true); err != nil {
		_ = conn.Close()
		return fmt.Errorf("无法接收本机 Minecraft 组播公告：%w", err)
	}
	s.multicast = conn
	if s.cfg.AutoTarget {
		s.log("等待 Minecraft 局域网世界公告，请先在游戏中对局域网开放世界")
	}
	go s.relayAnnouncements(localIPs)
	return nil
}

func localDiscoverySource(address *net.UDPAddr, localIPs map[string]struct{}) bool {
	if address == nil || address.IP.To4() == nil {
		return false
	}
	if address.IP.IsLoopback() {
		return true
	}
	_, ok := localIPs[address.IP.String()]
	return ok
}

func (s *Service) gameTarget() (string, bool) {
	if !s.cfg.AutoTarget {
		return s.cfg.Target, true
	}
	s.announcementMu.Lock()
	defer s.announcementMu.Unlock()
	if !validPort(s.hostAnnouncementPort) || time.Since(s.hostAnnouncementAt) > mcExpiry {
		return "", false
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(s.hostAnnouncementPort)), true
}

func (s *Service) acceptHostAnnouncement(data []byte, source *net.UDPAddr, localIPs map[string]struct{}) bool {
	if !localDiscoverySource(source, localIPs) {
		return false
	}
	_, port, ok := parseAnnouncement(data)
	if !ok || !s.cfg.AutoTarget && port != s.cfg.TCPPort {
		return false
	}
	now := time.Now()
	s.announcementMu.Lock()
	active := validPort(s.hostAnnouncementPort) && now.Sub(s.hostAnnouncementAt) <= mcExpiry
	if s.cfg.AutoTarget && active && s.hostAnnouncementPort != port {
		s.announcementMu.Unlock()
		return false
	}
	changed := !active || s.hostAnnouncementPort != port
	s.hostAnnouncementPort, s.hostAnnouncementAt = port, now
	s.hostAnnouncement = append(s.hostAnnouncement[:0], data...)
	s.announcementMu.Unlock()
	if changed && s.cfg.AutoTarget {
		s.log("已发现 Minecraft 局域网世界，游戏目标：127.0.0.1:%d", port)
	}
	return true
}

func (s *Service) relayAnnouncements(localIPs map[string]struct{}) {
	go func() {
		buffer := make([]byte, 2049)
		for {
			n, source, err := s.multicast.ReadFromUDP(buffer)
			if err != nil {
				return
			}
			s.acceptHostAnnouncement(buffer[:n], source, localIPs)
		}
	}()
	ticker := time.NewTicker(mcInterval)
	defer ticker.Stop()
	pending := make(map[string]chan struct{})
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		}
		s.announcementMu.Lock()
		expired := s.hostAnnouncementPort != 0 && time.Since(s.hostAnnouncementAt) > mcExpiry
		if expired {
			s.hostAnnouncementPort = 0
			s.hostAnnouncement = nil
		}
		active := s.hostAnnouncementPort != 0
		s.announcementMu.Unlock()
		if expired && s.cfg.AutoTarget {
			s.log("Minecraft 局域网世界公告已过期，请确认世界仍对局域网开放")
		}
		if !active {
			continue
		}
		peers := s.network.Peers()
		present := make(map[string]bool, len(peers))
		for _, peer := range peers {
			if peer.Role == "guest" && peer.ID != s.network.SelfID() {
				present[peer.ID] = true
				if pending[peer.ID] == nil {
					pending[peer.ID] = make(chan struct{}, 1)
				}
				slot := pending[peer.ID]
				select {
				case slot <- struct{}{}:
					go func() { defer func() { <-slot }(); s.sendAnnouncement(peer) }()
				default:
				}
			}
		}
		for id, slot := range pending {
			if !present[id] && len(slot) == 0 {
				delete(pending, id)
			}
		}
	}
}

func (s *Service) currentAnnouncement() []byte {
	s.announcementMu.Lock()
	defer s.announcementMu.Unlock()
	if !validPort(s.hostAnnouncementPort) || time.Since(s.hostAnnouncementAt) > mcExpiry {
		return nil
	}
	return append([]byte(nil), s.hostAnnouncement...)
}

// World is a fresh Minecraft announcement on the local side of the service.
type World struct {
	MOTD string `json:"motd"`
	Port int    `json:"port"`
}

func (s *Service) DetectedWorlds() []World {
	worlds := []World{}
	add := func(data []byte) {
		motd, port, ok := parseAnnouncement(data)
		if ok {
			worlds = append(worlds, World{MOTD: motd, Port: port})
		}
	}
	if s.cfg.Role == "host" {
		add(s.currentAnnouncement())
		return worlds
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for _, ch := range s.discovery {
		if ch.ctx.Err() == nil {
			add(ch.announcement.current(now))
		}
	}
	return worlds
}

func (s *Service) sendAnnouncement(peer transport.PeerInfo) {
	s.mu.Lock()
	ch := s.discovery[peer.ID]
	s.mu.Unlock()
	if ch == nil || ch.ctx.Err() != nil {
		ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
		dc, err := s.network.Open(ctx, peer.ID, mcLabel, nil)
		cancel()
		if err != nil {
			s.log("无法转发 Minecraft 公告：%v", err)
			return
		}
		ch = s.attach(peer.ID, dc)
		if ch == nil {
			return
		}
		s.mu.Lock()
		if ch.ctx.Err() != nil {
			s.mu.Unlock()
			return
		}
		s.discovery[peer.ID] = ch
		s.mu.Unlock()
		ch.onMessage(func(webrtc.DataChannelMessage) { ch.close() })
		onOpen(ch, func() {
			s.sendCurrentAnnouncement(ch)
		})
		return
	}
	s.sendCurrentAnnouncement(ch)
}

func (s *Service) sendCurrentAnnouncement(ch *session) {
	if ch.ctx.Err() != nil || ch.dc.ReadyState() != webrtc.DataChannelStateOpen || !ch.sendMu.TryLock() {
		return
	}
	defer ch.sendMu.Unlock()
	packet := s.currentAnnouncement()
	if len(packet) == 0 || ch.dc.BufferedAmount() >= 64*1024 {
		return
	}
	if err := ch.dc.Send(packet); err != nil {
		ch.close()
	}
}

func parseAnnouncement(data []byte) (motd string, port int, ok bool) {
	if len(data) > 2048 {
		return "", 0, false
	}
	text, ok := strings.CutPrefix(string(data), "[MOTD]")
	if !ok {
		return "", 0, false
	}
	motd, tail, ok := strings.Cut(text, "[/MOTD][AD]")
	if !ok || strings.Contains(motd, "[AD]") || strings.Contains(motd, "[/MOTD]") {
		return "", 0, false
	}
	portText, ok := strings.CutSuffix(tail, "[/AD]")
	if !ok || len(portText) == 0 || len(portText) > 5 {
		return "", 0, false
	}
	for _, ch := range portText {
		if ch < '0' || ch > '9' {
			return "", 0, false
		}
	}
	port, err := strconv.Atoi(portText)
	if err != nil || !validPort(port) {
		return "", 0, false
	}
	return motd, port, true
}

func rewriteAnnouncement(data []byte, expectedPort, localPort int) ([]byte, bool) {
	motd, port, ok := parseAnnouncement(data)
	if !ok || !validPort(localPort) || expectedPort != 0 && port != expectedPort {
		return nil, false
	}
	return []byte("[MOTD]" + motd + "[/MOTD][AD]" + strconv.Itoa(localPort) + "[/AD]"), true
}
