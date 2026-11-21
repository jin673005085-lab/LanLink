package transport

import (
	"fmt"
	"strings"
	"time"

	"github.com/coder/websocket/wsjson"
	"github.com/pion/ice/v4"
	"github.com/pion/transport/v5/stdnet"
	"github.com/pion/webrtc/v4"
)

const controlLabel = "lanlink/control/v1"
const directSDPAttribute = "lanlink-direct-only"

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
	var settings webrtc.SettingEngine
	if r.cfg.VLAN {
		systemNet, err := stdnet.NewNet()
		if err != nil {
			r.mu.Unlock()
			return fmt.Errorf("读取本机网络接口失败：%w", err)
		}
		settings.SetNet(vlanICENet{Net: systemNet})
	}
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(settings)).NewPeerConnection(config)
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
			// ICE restart 会在 SDP 入队前开始收集，避免新候选被远端按旧 SDP 丢弃。
			p.mu.Lock()
			r.enqueue(message{Type: "ice", To: info.ID, Candidate: &candidate})
			p.mu.Unlock()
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
		if r.cfg.DirectOnly && relayCandidate(m.Candidate.Candidate) {
			return nil
		}
		if p.pc.RemoteDescription() == nil {
			if len(p.pending) >= 128 {
				return fmt.Errorf("ICE 候选数量超限")
			}
			p.pending = append(p.pending, *m.Candidate)
			return nil
		}
		if err := p.pc.AddICECandidate(*m.Candidate); err != nil {
			return fmt.Errorf("添加 ICE 候选失败：%w", err)
		}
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
		for _, c := range p.pending {
			if err := p.pc.AddICECandidate(c); err != nil {
				return fmt.Errorf("应用待处理 ICE 失败：%w", err)
			}
		}
		p.pending = nil
		if m.Type == "offer" {
			answer, err := p.pc.CreateAnswer(nil)
			if err != nil {
				return err
			}
			if err = p.pc.SetLocalDescription(answer); err != nil {
				return err
			}
			r.enqueue(message{Type: "answer", To: m.From, SDP: &answer})
		}
	default:
		return fmt.Errorf("未知信令类型：%s", m.Type)
	}
	return nil
}

func (r *Room) checkDirectPolicy(desc *webrtc.SessionDescription) error {
	// 未承诺仅直连的对端可以从中继地址发起检查，产生未显式通告的 prflx 候选。
	marked := false
	for line := range strings.SplitSeq(desc.SDP, "\n") {
		if strings.TrimSuffix(line, "\r") == "a="+directSDPAttribute {
			marked = true
			break
		}
	}
	if r.cfg.DirectOnly != marked {
		return fmt.Errorf("连接策略不匹配。仅直连需要双方使用支持该策略的版本并选择「仅直连」")
	}
	if r.cfg.DirectOnly {
		parsed, err := desc.Unmarshal()
		if err != nil {
			return fmt.Errorf("读取远端 SDP 失败：%w", err)
		}
		for _, media := range parsed.MediaDescriptions {
			for _, attr := range media.Attributes {
				if attr.IsICECandidate() && relayCandidate(attr.Value) {
					return fmt.Errorf("仅直连拒绝了对端的 TURN 中继候选")
				}
			}
		}
	}
	return nil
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
			r.enqueue(message{Type: "offer", To: p.info.ID, SDP: sdp})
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
	r.enqueue(message{Type: "offer", To: p.info.ID, SDP: &offer})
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
	r.cfg.Log(DiagnosticPrefix+"成员 %s 已连通，路径：%s（%s ↔ %s）", PeerTag(p.info.ID), path, local, remote)
}
