package portforward

import (
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"
	"golang.org/x/net/ipv4"
)

// Minecraft stops parsing the port at [/AD]; the suffix prevents same-PC relay loops.
const mcRelaySuffix = "[LanLink]"

// guestAnnouncement retains at most the last valid message for one channel.
type guestAnnouncement struct {
	mu   sync.Mutex
	data []byte
	seen time.Time
}

func (a *guestAnnouncement) set(data []byte, seen time.Time) {
	a.mu.Lock()
	a.data, a.seen = data, seen
	a.mu.Unlock()
}

func (a *guestAnnouncement) current(now time.Time) []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.data) == 0 || now.Sub(a.seen) >= mcExpiry {
		a.data = nil
		return nil
	}
	return a.data
}

func (s *Service) startGuestDiscovery() error {
	if _, err := discoveryInterfaces(s.iface); err != nil {
		return fmt.Errorf("无法选择 Minecraft 公告网卡：%w", err)
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero})
	if err != nil {
		return fmt.Errorf("无法创建 Minecraft 本机公告端口：%w", err)
	}
	packet := ipv4.NewPacketConn(conn)
	if err = packet.SetMulticastLoopback(true); err != nil {
		_ = conn.Close()
		return fmt.Errorf("无法启用本机组播回环：%w", err)
	}
	if err = packet.SetMulticastTTL(0); err != nil {
		_ = conn.Close()
		return fmt.Errorf("无法限制 Minecraft 公告为本机组播：%w", err)
	}
	s.multicast = conn
	return nil
}

func (s *Service) receiveDiscovery(peer string, dc *webrtc.DataChannel) {
	ch := s.attach(peer, dc)
	if ch == nil {
		return
	}
	s.mu.Lock()
	existing := s.discovery[peer]
	accepted := ch.ctx.Err() == nil && (existing == nil || existing.ctx.Err() != nil)
	if accepted {
		s.discovery[peer] = ch
	}
	s.mu.Unlock()
	if !accepted {
		ch.close()
		return
	}

	latest := &ch.announcement
	updated := make(chan struct{}, 1)
	invalid := make(chan struct{}, 1)
	ch.onMessage(func(message webrtc.DataChannelMessage) {
		packet, ok := rewriteAnnouncement(message.Data, 0, s.cfg.ListenPort)
		if message.IsString || !ok {
			select {
			case invalid <- struct{}{}:
			default:
			}
			return
		}
		latest.set(packet, time.Now())
		select {
		case updated <- struct{}{}:
		default:
		}
	})

	go func() {

		ticker := time.NewTicker(mcInterval)
		defer ticker.Stop()
		first := true
		for {
			select {
			case <-ch.ctx.Done():
				return
			case <-invalid:
				ch.close()
				return
			case <-updated:
				if !first {
					continue
				}
				first = false
			case <-ticker.C:
			}
			if latest.current(time.Now()) == nil {
				first = true
				continue
			}
			s.broadcastGuestAnnouncement(peer, ch, latest)
		}
	}()
}

func (s *Service) broadcastGuestAnnouncement(peer string, ch *session, latest *guestAnnouncement) {
	interfaces, err := discoveryInterfaces(s.iface)
	if err != nil {
		if ch.ctx.Err() == nil {
			s.log("无法读取 Minecraft 公告网卡：%v", err)
		}
		return
	}
	s.announcementMu.Lock()
	defer s.announcementMu.Unlock()
	packet := ipv4.NewPacketConn(s.multicast)
	for i := range interfaces {
		s.mu.Lock()
		current := s.discovery[peer] == ch && ch.ctx.Err() == nil
		s.mu.Unlock()
		data := latest.current(time.Now())
		if !current || data == nil {
			return
		}
		iface := &interfaces[i]
		if err := packet.SetMulticastInterface(iface); err != nil {
			s.log("无法选择 Minecraft 公告网卡 %q：%v", iface.Name, err)
			continue
		}
		if _, err := s.multicast.WriteToUDP(guestBroadcastPacket(data), multicastAddress); err != nil && ch.ctx.Err() == nil {
			s.log("无法在网卡 %q 重播 Minecraft 本机公告：%v", iface.Name, err)
		}
	}
}

func guestBroadcastPacket(data []byte) []byte {
	packet := make([]byte, 0, len(data)+len(mcRelaySuffix))
	packet = append(packet, data...)
	return append(packet, mcRelaySuffix...)
}
