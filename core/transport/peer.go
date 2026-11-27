package transport

import (
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/coder/websocket/wsjson"
	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

const controlLabel = "lanlink/control/v1"
const directSDPAttribute = "lanlink-direct-only"
const tcpSDPAttribute = "lanlink-direct-tcp"

func (r *Room) addPeer(info PeerInfo) error {
	if info.ID == "" || info.ID == r.self || (info.Role != "host" && info.Role != "guest") || (info.Role == "host" && info.ID != r.host) {
		return fmt.Errorf("服务端成员身份无效")
	}
	r.mu.Lock()
	if err := r.ctx.Err(); err != nil {
		r.mu.Unlock()
		return err
	}
	if r.peers[info.ID] != nil {
		r.peers[info.ID].listed = true
		r.mu.Unlock()
		return nil
	}
	count := 0
	for _, p := range r.peers {
		if p.listed {
			count++
		}
	}
	if count >= 7 {
		r.mu.Unlock()
		return fmt.Errorf("房间人数超过 8 人限制")
	}
	config := webrtc.Configuration{ICEServers: r.servers}
	if r.cfg.RelayOnly {
		config.ICETransportPolicy = webrtc.ICETransportPolicyRelay
	}
	if r.network == nil {
		network, err := newICENetwork(r.ctx, r.cfg, r.servers)
		if err != nil {
			r.mu.Unlock()
			return err
		}
		r.network = network
	}
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(r.network.settings)).NewPeerConnection(config)
	if err != nil {
		r.mu.Unlock()
		return fmt.Errorf("初始化 WebRTC 失败：%w", err)
	}
	p := &peer{info: info, pc: pc, listed: true}
	r.peers[info.ID] = p
	r.mu.Unlock()
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil {
			candidate := c.ToJSON()
			frag := candidateFragment(candidate)
			p.mu.Lock()
			defer p.mu.Unlock()
			if frag == "" || p.localFrag != frag {
				return
			}
			candidate.UsernameFragment = &frag
			r.enqueue(message{Type: "ice", To: info.ID, Candidate: &candidate})
			if r.cfg.DirectOnly && !r.cfg.TCPOnly {
				switch c.Typ {
				case webrtc.ICECandidateTypeHost:
					go r.gatherMapped(p, *c, candidate, DefaultSTUNServers())
				case webrtc.ICECandidateTypeSrflx:
					r.cfg.Log(DiagnosticPrefix+"成员 %s 直连备用 UDP %d：已取得 STUN 映射", PeerTag(info.ID), c.RelatedPort)
				}
			}
		}
	})
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if dc.Label() == controlLabel {
			r.attachControl(p, dc)
			return
		}
		if dc.Label() == streamLabel {
			if r.cfg.OnStream != nil && validStream(dc) {
				r.cfg.OnStream(info, dc)
			} else {
				_ = dc.Close()
			}
			return
		}
		if r.cfg.OnChannel != nil {
			r.cfg.OnChannel(info, dc)
		} else {
			_ = dc.Close()
		}
	})
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		r.cfg.Log(DiagnosticPrefix+"成员 %s：%s", PeerTag(info.ID), state.String())
		switch state {
		case webrtc.PeerConnectionStateConnecting:
			r.logSlowICE(p)
		case webrtc.PeerConnectionStateConnected:
			r.logRoute(p)
		case webrtc.PeerConnectionStateFailed:
			r.cfg.Log(DiagnosticPrefix+"成员 %s 建链失败：ICE %s，DTLS %s", PeerTag(info.ID), pc.ICEConnectionState(), pc.SCTP().Transport().State())
			r.dropUnlisted(p)
		case webrtc.PeerConnectionStateClosed:
			r.dropUnlisted(p)
		}
	})
	pc.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) {
		if state == webrtc.ICEConnectionStateFailed || state == webrtc.ICEConnectionStateDisconnected {
			if r.dropUnlisted(p) {
				return
			}
			r.recoverPeer(p)
		}
	})
	// ID 决定唯一 offer 方，避免多人同时入房时发生 offer 冲突。
	if r.self < info.ID {
		dc, channelErr := pc.CreateDataChannel(controlLabel, nil)
		if channelErr != nil {
			return channelErr
		}
		r.attachControl(p, dc)
		if err = r.offer(p, false); err != nil {
			return err
		}
	}
	return nil
}

func (r *Room) dropUnlisted(p *peer) bool {
	r.mu.Lock()
	remove := !p.listed && r.peers[p.info.ID] == p
	if remove {
		r.detachPeer(p.info.ID)
	}
	r.mu.Unlock()
	if remove {
		go p.pc.Close()
	}
	return remove
}

func (r *Room) readLoop() {
	for {
		r.mu.RLock()
		ws := r.ws
		r.mu.RUnlock()
		if ws == nil {
			if !r.resumeSignal() {
				return
			}
			continue
		}
		var m message
		if err := wsjson.Read(r.ctx, ws, &m); err != nil {
			r.signalLost(ws, err)
			continue
		}
		if m.Version != protocolVersion {
			r.fail(fmt.Errorf("信令协议版本不支持，请更新客户端"))
			return
		}
		if err := r.handle(m); err != nil {
			if m.From != "" && (m.Type == "offer" || m.Type == "answer" || m.Type == "ice") {
				r.cfg.Log("成员 %s 的信令无效，已关闭该成员连接：%v", m.From, err)
				r.mu.Lock()
				p := r.peers[m.From]
				r.detachPeer(m.From)
				r.mu.Unlock()
				if p != nil {
					go p.pc.Close()
				}
				continue
			}
			r.fail(err)
			return
		}
	}
}

func (r *Room) handle(m message) error {
	if m.Type == "error" {
		return fmt.Errorf("信令服务：%s", m.Message)
	}
	if m.Type == "vlan" {
		if r.cfg.VLAN {
			return r.setVLAN(m)
		}
		return nil
	}
	if m.Type == "join" {
		if m.Peer == nil {
			return fmt.Errorf("成员加入消息缺少身份")
		}
		if err := r.addPeer(*m.Peer); err != nil {
			return err
		}
		r.mu.RLock()
		p := r.peers[m.Peer.ID]
		r.mu.RUnlock()
		if p != nil && p.pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
			r.recoverPeer(p)
		}
		return nil
	}
	if m.Type == "leave" {
		r.mu.Lock()
		p := r.peers[m.From]
		if m.Reason == "timeout" && p != nil && p.pc.ConnectionState() == webrtc.PeerConnectionStateConnected {
			p.listed = false
			r.mu.Unlock()
			r.cfg.Log("成员 %s 暂时离开信令，保留仍连通的 P2P", m.From)
			return nil
		}
		r.detachPeer(m.From)
		r.mu.Unlock()
		if p != nil {
			go p.pc.Close()
		}
		if m.From == r.host {
			return fmt.Errorf("房主已离开，房间已关闭")
		}
		return nil
	}
	r.mu.RLock()
	p := r.peers[m.From]
	r.mu.RUnlock()
	if p == nil {
		return fmt.Errorf("信令来自未知成员")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	switch m.Type {
	case "ice":
		if m.Candidate == nil {
			return fmt.Errorf("ICE 消息格式无效")
		}
		if r.cfg.TCPOnly && !tcp4Candidate(m.Candidate.Candidate) {
			return nil
		}
		if r.cfg.DirectOnly && !r.cfg.TCPOnly && relayCandidate(m.Candidate.Candidate) {
			return nil
		}
		if err := p.incoming.add(*m.Candidate, p.pc.AddICECandidate); err != nil {
			return err
		}
		if addr, port, _, mapped := predictableCandidate(m.Candidate.Candidate); mapped {
			if p.remoteMapped == nil {
				p.remoteMapped = map[string]map[int]bool{}
			}
			if p.remoteMapped[addr] == nil {
				p.remoteMapped[addr] = map[int]bool{}
			}
			p.remoteMapped[addr][port] = true
		}
		// Only widen ports for candidates that belong to the generation the
		// peer connection is actually using; a queued candidate would attach to
		// a transport that does not exist yet. Automatic mode is left alone so a
		// working TURN session never pays for dozens of extra checks.
		if r.cfg.DirectOnly && !r.cfg.TCPOnly && !r.cfg.DisablePredict && candidateFragment(*m.Candidate) == p.incoming.current {
			r.predictRemote(p, *m.Candidate)
		}
		return nil

	case "offer", "answer":
		if m.SDP == nil || m.SDP.Type.String() != m.Type || len(m.SDP.SDP) > 96*1024 {
			return fmt.Errorf("SDP 消息格式无效")
		}
		if (m.Type == "offer") != (m.From < r.self) {
			return fmt.Errorf("成员发送了冲突的 SDP")
		}
		if m.Type == "answer" && p.pc.SignalingState() == webrtc.SignalingStateStable {
			return nil // 恢复信令时可能收到同一协商的迟到回答。
		}
		if err := r.checkDirectPolicy(m.SDP); err != nil {
			return err
		}
		if err := p.pc.SetRemoteDescription(*m.SDP); err != nil {
			return fmt.Errorf("应用远端 SDP 失败：%w", err)
		}
		if err := p.incoming.activate(sdpFragment(m.SDP.SDP), p.pc.AddICECandidate); err != nil {
			return err
		}
		if m.Type == "offer" {
			answer, err := p.pc.CreateAnswer(nil)
			if err != nil {
				return err
			}
			if err = p.pc.SetLocalDescription(answer); err != nil {
				return err
			}
			r.sendDescription(p, &answer)
		}
	default:
		return fmt.Errorf("未知信令类型：%s", m.Type)
	}
	return nil
}

func (r *Room) directAttribute() string {
	if r.cfg.TCPOnly {
		return tcpSDPAttribute
	}
	if r.cfg.DirectOnly {
		return directSDPAttribute
	}
	return ""
}

func (r *Room) checkDirectPolicy(desc *webrtc.SessionDescription) error {
	// A peer using TURN can create a peer-reflexive candidate without advertising relay.
	marked := ""
	for line := range strings.SplitSeq(desc.SDP, "\n") {
		attr := strings.TrimSuffix(strings.TrimPrefix(line, "a="), "\r")
		if strings.HasPrefix(line, "a=") && (attr == directSDPAttribute || attr == tcpSDPAttribute) {
			if marked != "" && marked != attr {
				return fmt.Errorf("对端 SDP 包含冲突的直连策略")
			}
			marked = attr
		}
	}
	if r.directAttribute() != marked {
		return fmt.Errorf("连接策略不匹配。请两端选择相同的连接策略（UDP 仅直连、TCP 仅直连或自动）")
	}
	if r.cfg.DirectOnly {
		parsed, err := desc.Unmarshal()
		if err != nil {
			return fmt.Errorf("读取远端 SDP 失败：%w", err)
		}
		for _, media := range parsed.MediaDescriptions {
			for _, attr := range media.Attributes {
				if !attr.IsICECandidate() {
					continue
				}
				if relayCandidate(attr.Value) {
					return fmt.Errorf("仅直连拒绝了对端的 TURN 中继候选")
				}
				if r.cfg.TCPOnly && !tcp4Candidate(attr.Value) {
					return fmt.Errorf("纯 TCP 直连拒绝了对端 SDP 中的非 IPv4 TCP 候选")
				}
			}
		}
	}
	return nil
}

func tcp4Candidate(candidate string) bool {
	c, err := ice.UnmarshalCandidate(strings.TrimPrefix(candidate, "candidate:"))
	return err == nil && c.NetworkType() == ice.NetworkTypeTCP4 && c.Type() != ice.CandidateTypeRelay &&
		(c.TCPType() == ice.TCPTypeActive || c.TCPType() == ice.TCPTypePassive) && usableICEIP(net.ParseIP(c.Address()))
}

// predictRemote widens a peer's reachable endpoint into adjacent ports. The
// caller holds p.mu, which also serializes AddICECandidate against restarts.
func (r *Room) predictRemote(p *peer, base webrtc.ICECandidateInit) {
	if p.predictedCount >= predictPeerLimit {
		return
	}
	if p.predicted == nil {
		p.predicted = map[string]bool{}
	}
	added := 0
	for _, candidate := range predictCandidates(base) {
		addr, port, _, ok := predictableCandidate(candidate.Candidate)
		if !ok {
			continue
		}
		key := predictionKey(addr, port)
		if p.predicted[key] {
			continue
		}
		p.predicted[key] = true
		p.predictedCount++
		if err := p.pc.AddICECandidate(candidate); err != nil {
			continue
		}
		added++
	}
	if added > 0 {
		r.cfg.Log(DiagnosticPrefix+"成员 %s 映射端口预测：新增 %d 个候选（共 %d）", PeerTag(p.info.ID), added, p.predictedCount)
	}
}

func relayCandidate(candidate string) bool {
	c, err := ice.UnmarshalCandidate(strings.TrimPrefix(candidate, "candidate:"))
	return err == nil && c.Type() == ice.CandidateTypeRelay
}

func (r *Room) offer(p *peer, restart bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return r.offerLocked(p, restart)
}

func (r *Room) offerLocked(p *peer, restart bool) error {
	if p.pc.SignalingState() == webrtc.SignalingStateHaveLocalOffer {
		if sdp := p.pc.LocalDescription(); sdp != nil {
			r.sendDescription(p, sdp)
		}
		return nil
	}
	if p.pc.SignalingState() != webrtc.SignalingStateStable {
		return nil
	}
	offer, err := p.pc.CreateOffer(&webrtc.OfferOptions{ICERestart: restart})
	if err != nil {
		return fmt.Errorf("生成连接协商失败：%w", err)
	}
	if err = p.pc.SetLocalDescription(offer); err != nil {
		return fmt.Errorf("应用连接协商失败：%w", err)
	}
	r.sendDescription(p, &offer)
	return nil
}

func (r *Room) retryOffer(p *peer) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch p.pc.SignalingState() {
	case webrtc.SignalingStateHaveLocalOffer:
		return true, r.offerLocked(p, false)
	case webrtc.SignalingStateStable:
		// 正在检查的 ICE 会话可能仍在等待 TURN 候选，重启会清空这轮检查。
		state := p.pc.ICEConnectionState()
		if state == webrtc.ICEConnectionStateDisconnected || state == webrtc.ICEConnectionStateFailed {
			return true, r.offerLocked(p, true)
		}
	}
	return false, nil
}

func (r *Room) recoverPeer(p *peer) {
	if r.self > p.info.ID {
		return
	} // ID 较小的一端统一发起 ICE restart，避免双方争抢 offer。
	p.mu.Lock()
	if p.recovering {
		p.mu.Unlock()
		return
	}
	p.recovering = true
	p.mu.Unlock()
	go func() {
		defer func() { p.mu.Lock(); p.recovering = false; p.mu.Unlock() }()
		delay := 2 * time.Second
		for {
			timer := time.NewTimer(delay)
			select {
			case <-r.ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			r.mu.RLock()
			current, online, expired := r.peers[p.info.ID] == p, r.ws != nil, r.signalExpired
			r.mu.RUnlock()
			state := p.pc.ConnectionState()
			if !current || expired || state == webrtc.PeerConnectionStateClosed || state == webrtc.PeerConnectionStateConnected {
				return
			}
			if online {
				attempted, err := r.retryOffer(p)
				if !attempted {
					continue
				}
				if err != nil {
					r.cfg.Log("成员 %s 重连协商失败：%v", p.info.ID, err)
				} else {
					r.cfg.Log("成员 %s 已重试连接协商", p.info.ID)
				}
			}
			if delay < 30*time.Second {
				delay *= 2
				if delay > 30*time.Second {
					delay = 30 * time.Second
				}
			}
		}
	}()
}

func (r *Room) logRoute(p *peer) {
	pair := selectedPair(p)
	if pair == nil {
		return
	}
	path := "P2P 直连"
	if isRelay(pair) {
		path = "Cloudflare TURN 中继"
	} else if isPrivateEndpoint(pair.Remote.Address) {
		// Both ends inside one routed private network: no traversal happened,
		// which is easy to mistake for a successful hole punch.
		path = "同一内网直连（未经 NAT 穿透）"
	}
	local, remote := pair.Local.Typ.String(), pair.Remote.Typ.String()
	if selected, ok := p.pc.SCTP().Transport().ICETransport().GetSelectedCandidatePairStats(); ok {
		stats := p.pc.GetStats()
		if c, ok := stats[selected.LocalCandidateID].(webrtc.ICECandidateStats); ok {
			local = iceCandidateKind(c)
		}
		if c, ok := stats[selected.RemoteCandidateID].(webrtc.ICECandidateStats); ok {
			remote = iceCandidateKind(c)
		}
	}
	r.cfg.Log(DiagnosticPrefix+"成员 %s 已连通，路径：%s（%s ↔ %s，%s，%s:%d ↔ %s:%d）", PeerTag(p.info.ID), path, local, remote,
		strings.ToUpper(pair.Local.Protocol.String()), pair.Local.Address, pair.Local.Port, pair.Remote.Address, pair.Remote.Port)
}
