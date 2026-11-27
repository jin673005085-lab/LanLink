package statehub

import (
	"context"
	"fmt"
	"runtime"
	"sort"
	"time"

	"github.com/pion/webrtc/v4"
	"lanlink/core/service/vlan"
	"lanlink/core/transport"
)

type rates struct{ up, down float64 }
type rateSample struct {
	end time.Time
	rates
}
type metricHistory struct {
	at     time.Time
	total  transport.GameBytes
	recent []rateSample
}

func rateDelta(current, previous uint64, elapsed float64) float64 {
	if current < previous {
		return 0
	}
	return float64(current-previous) / elapsed
}

func (m *metricHistory) update(now, start time.Time, total transport.GameBytes) Traffic {
	if m.at.IsZero() {
		m.at = start
	}
	elapsed := now.Sub(m.at).Seconds()
	if elapsed >= 0.5 {
		m.recent = append(m.recent, rateSample{now, rates{rateDelta(total.Up, m.total.Up, elapsed), rateDelta(total.Down, m.total.Down, elapsed)}})
		m.at, m.total = now, total
	}
	cutoff := now.Add(-time.Minute)
	for len(m.recent) != 0 && !m.recent[0].end.After(cutoff) {
		m.recent = m.recent[1:]
	}
	var peak, current rates
	for _, sample := range m.recent {
		peak.up = max(peak.up, sample.up)
		peak.down = max(peak.down, sample.down)
		current = sample.rates
	}
	return Traffic{UpBPS: &current.up, DownBPS: &current.down, UpPeak: &peak.up, DownPeak: &peak.down, UpTotal: ptr(float64(total.Up)), DownTotal: ptr(float64(total.Down))}
}

func ptr[T any](value T) *T { return &value }

func millis(d time.Duration) *float64 {
	if d <= 0 {
		return nil
	}
	return ptr(float64(d) / float64(time.Millisecond))
}

func probeLoss(peer transport.PeerStats) *float64 {
	if peer.Probes == 0 {
		return nil
	}
	return ptr(100 * float64(peer.Missed) / float64(peer.Probes))
}

func quality(signalRTT time.Duration, peers []Peer) *string {
	score, measured := 100, false
	for _, p := range peers {
		if p.Conn == nil || *p.Conn == "connecting" {
			continue
		}
		measured = true
		peerScore := 100
		if *p.Conn == "relay" {
			peerScore -= 15
		}
		if p.Loss != nil {
			peerScore -= int(min(*p.Loss*8, 70))
		}
		score = min(score, peerScore)
	}
	if !measured {
		return nil
	}
	switch {
	case signalRTT >= 250*time.Millisecond:
		score -= 35
	case signalRTT >= 120*time.Millisecond:
		score -= 20
	case signalRTT >= 60*time.Millisecond:
		score -= 10
	}
	switch {
	case score >= 85:
		return ptr("good")
	case score >= 60:
		return ptr("fair")
	default:
		return ptr("poor")
	}
}

// Sample computes a fresh state:update payload without holding the hub lock while reading Pion.
func (h *StateHub) Sample() Snapshot {
	h.sampleMu.Lock()
	defer h.sampleMu.Unlock()
	h.mu.Lock()
	session := h.session
	var room *transport.Room
	if session != nil {
		room = session.room
	}
	h.mu.Unlock()
	var stats transport.RoomStats
	var vlanState transport.VLANState
	if room != nil {
		stats = room.Stats()
		vlanState = room.VLANState()
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	now := time.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	s := Snapshot{Status: "idle", Me: h.identity, Services: h.services, FailReason: h.lastError, LANDiscovery: Discovery{Enabled: h.discovery, Detected: nil}, Room: RoomSnapshot{Members: []Peer{}}, Resource: Resource{CoreMemMB: ptr(float64(ms.Alloc) / (1 << 20))}}
	s.VLAN = VLAN{Enabled: h.settings.VLAN, Members: []VLANMember{}}
	if s.VLAN.Enabled {
		s.VLAN.IfaceName = vlan.InterfaceName
	}
	if h.lastError != "" {
		s.Status = "failed"
	}
	if h.session == nil {
		return s
	}
	s.Room.Code, s.Room.Role = h.session.code, h.session.role
	s.Status = "signaling"
	if session != h.session || room == nil {
		return s
	}
	s.UptimeSec = int64(now.Sub(session.joinedAt).Seconds())
	s.SelfID, s.HostID = ptr(room.SelfID()), ptr(room.HostID())
	if vlanState.IP.IsValid() {
		s.Room.VirtualIP = vlanState.IP.String()
		s.VLAN.MyIP, s.VLAN.Subnet = s.Room.VirtualIP, vlanState.Subnet.String()
	}
	s.Services.Signal = ServiceProbe{OK: ptr(stats.SignalUp), RTTMS: millis(stats.SignalRTT)}
	s.Status = "punching"
	if !stats.SignalUp {
		s.Status = "reconnecting"
	} else if len(stats.Peers) == 0 && session.role == "host" {
		s.Status = "connected"
	}
	total := stats.Retired
	activity := make(map[string]transport.GameBytes, len(session.tunnels))
	var host *Peer
	for _, raw := range stats.Peers {
		total.Add(raw.Total)
		history := session.peerStats[raw.ID]
		sample := history.update(now, session.joinedAt, raw.Total)
		session.peerStats[raw.ID] = history
		member := Peer{ID: raw.ID, Name: raw.ID, Role: raw.Role, Status: "punching", Conn: ptr("connecting"), Up: sample.UpBPS, Down: sample.DownBPS}
		if ip := vlanState.Peers[raw.ID]; ip.IsValid() {
			member.VirtualIP = ip.String()
		}
		switch raw.State {
		case webrtc.PeerConnectionStateConnected:
			member.Status = "connected"
			member.RTTMS, member.Loss = millis(raw.RTT), probeLoss(raw)
			if raw.Route != "" {
				member.Conn = ptr(raw.Route)
			}
			if raw.Route == "relay" {
				s.Services.TURN.OK = ptr(true)
			}
			s.Status = "connected"
		case webrtc.PeerConnectionStateDisconnected, webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			member.Status = "reconnecting"
			if s.Status != "connected" {
				s.Status = "reconnecting"
			}
		}
		for _, ch := range raw.Channels {
			if id := tunnelIDForChannel(ch.Label); id != "" {
				b := activity[id]
				b.Add(ch.GameBytes)
				activity[id] = b
			}
		}
		if member.ID == room.HostID() {
			host = &member
		}
		s.Room.Members = append(s.Room.Members, member)
	}
	live := make(map[string]bool, len(s.Room.Members))
	for _, member := range s.Room.Members {
		live[member.ID] = true
	}
	for id := range session.peerStats {
		if !live[id] {
			delete(session.peerStats, id)
		}
	}
	sort.Slice(s.Room.Members, func(i, j int) bool { return s.Room.Members[i].ID < s.Room.Members[j].ID })
	for _, member := range s.Room.Members {
		if member.VirtualIP != "" {
			s.VLAN.Members = append(s.VLAN.Members, VLANMember{ID: member.ID, IP: member.VirtualIP, RTTMS: member.RTTMS, Loss: member.Loss})
		}
	}
	s.Traffic = session.stats.update(now, session.joinedAt, total)
	s.Me.Quality = quality(stats.SignalRTT, s.Room.Members)
	for _, id := range tunnelIDs(session) {
		entry := session.tunnels[id]
		t := Tunnel{ID: id, Proto: entry.config.Proto, TargetPort: entry.config.TargetPort, Enabled: entry.service != nil}
		if session.role == "guest" {
			t.LocalPort = entry.config.LocalPort
			if host != nil && t.Enabled {
				t.Peer, t.Conn, t.RTT = host.Name, host.Conn, host.RTTMS
			}
		}
		if id == minecraftID && h.discovery {
			if t.Enabled {
				s.LANDiscovery.Detected = entry.service.DetectedWorlds()
			}
			t.TargetPort = 0
			if len(s.LANDiscovery.Detected) > 0 {
				t.TargetPort = s.LANDiscovery.Detected[0].Port
			}
		}
		history := session.tunnelStats[id]
		sample := history.update(now, session.joinedAt, activity[id])
		session.tunnelStats[id] = history
		if t.Enabled {
			t.Up, t.Down = sample.UpBPS, sample.DownBPS
		}
		s.Tunnels = append(s.Tunnels, t)
	}
	return s
}

func (h *StateHub) refreshNetwork() { h.diagnose(false) }

func (h *StateHub) Diagnose() Diagnosis {
	d := h.diagnose(true)
	status := func(p ServiceProbe) string {
		if p.OK == nil {
			return "未测"
		}
		if *p.OK {
			return "通过"
		}
		return "失败"
	}
	h.record(true, "联机诊断", fmt.Sprintf("本机网络测试　信令 %s，STUN %s，TURN 分配 %s", status(d.Services.Signal), status(d.Services.STUN), status(d.Services.TURN)))
	return d
}

func (h *StateHub) diagnose(active bool) Diagnosis {
	h.probeMu.Lock()
	defer h.probeMu.Unlock()
	h.mu.Lock()
	address, probedAt, signalClient, strategy := h.settings.SignalDomain, h.probedAt, h.signalClient, h.settings.Strategy
	var room *transport.Room
	if h.session != nil {
		room = h.session.room
	}
	identity, services, suggestions := h.identity, h.services, h.suggestions
	h.mu.Unlock()
	if active || time.Since(probedAt) > 2*time.Second {
		var measured Services
		identity, measured, suggestions = probeNetwork(h.ctx, address, signalClient)
		measured.TURN = services.TURN
		services = measured
		h.mu.Lock()
		if h.settings.SignalDomain == address && h.signalClient == signalClient {
			h.identity, h.services, h.suggestions, h.probedAt = identity, services, suggestions, time.Now()
		}
		h.mu.Unlock()
	}
	if !active {
		return Diagnosis{}
	}
	suggestions = append([]string{}, suggestions...)
	services.TURN = ServiceProbe{}
	switch {
	case strategy == "tcp":
		suggestions = append(suggestions, "跨网使用纯 TCP 直连时，需要房主的 TCP 监听端口可从公网访问。")
	case address == "":
		suggestions = append(suggestions, "请在网络设置中填写房主提供的信令域名，再重新诊断。")
	case services.Signal.OK == nil || !*services.Signal.OK:
		suggestions = append(suggestions, "信令不可达，暂未测试 TURN。请检查信令域名与 HTTPS 网络。使用本地代理时，请确认代理已启动并在网络页保存端口。")
	case strategy == "direct":
		suggestions = append(suggestions, "当前为「仅直连」，游戏只走成员间的直接连接。")
	default:
		ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
		var elapsed time.Duration
		var err error
		if room != nil {
			elapsed, err = room.ProbeTURN(ctx)
		} else {
			elapsed, err = signalClient.ProbeTURN(ctx, address)
		}
		cancel()
		services.TURN.OK = ptr(err == nil)
		if err != nil {
			suggestions = append(suggestions, "TURN 测试失败："+err.Error()+"。请检查本机到 TURN 的出站网络，或请房主检查 Worker 配置与配额。")
		} else {
			services.TURN.RTTMS = ptr(float64(elapsed) / float64(time.Millisecond))
			suggestions = append(suggestions, "TURN 已取得中继地址。要验证与朋友的中继链路，请双方退出房间，切到「仅中继」再重新建房测试。")
		}
	}
	if strategy == "tcp" {
		suggestions = append(suggestions, "STUN 的 UDP 映射不能验证 TCP 入站，请从另一条网络测试 TCP 端口。")
	} else if identity.NATType == nil {
		suggestions = append(suggestions, "如两个 STUN 未能都返回，请检查网络是否允许出站 UDP 3478，可换热点复查。")
	} else if strategy == "direct" {
		suggestions = append(suggestions, "请在联机诊断中对照实际 ICE 套接字的 STUN 映射与对端回应数。")
	} else if *identity.NATType == "映射随目标变化" {
		suggestions = append(suggestions, "两次映射不同，直连可能困难。建议先用自动策略，让 LanLink 在需要时使用 TURN。")
	} else {
		suggestions = append(suggestions, "两次映射一致。建议先用自动策略，和朋友实际连一次确认直连。")
	}
	h.mu.Lock()
	if h.settings.SignalDomain == address && h.signalClient == signalClient {
		h.services.TURN = services.TURN
	}
	h.mu.Unlock()
	return Diagnosis{NATType: identity.NATType, Services: services, Suggestions: suggestions}
}
