package statehub

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/pion/webrtc/v4"
	"lanlink/core/service"
	"lanlink/core/service/portforward"
	"lanlink/core/transport"
)

func tunnelID(proto string, port int) string { return proto + "/" + strconv.Itoa(port) }

func tunnelIDForChannel(label string) string {
	if strings.HasPrefix(label, "lanlink/pf/tcp/v2/") {
		return minecraftID
	}
	manual, ok := strings.CutPrefix(label, "lanlink/pf/manual/v1/")
	if !ok {
		return ""
	}
	index := strings.LastIndexByte(manual, '/')
	if index < 0 {
		return ""
	}
	return manual[:index]
}

func (h *StateHub) handle(s *roomSession, peer transport.PeerInfo, dc *webrtc.DataChannel) {
	h.mu.Lock()
	var target service.Service
	if h.session == s {
		for _, tunnel := range s.tunnels {
			if tunnel.service != nil && tunnel.service.Matches(peer, dc) {
				target = tunnel.service
				break
			}
		}
	}
	h.mu.Unlock()
	service.Dispatch(peer, dc, target)
}

func (h *StateHub) AddTunnel(cfg TunnelConfig) error {
	if cfg.Proto != "tcp" && cfg.Proto != "udp" {
		return fmt.Errorf("请选择 TCP 或 UDP")
	}
	if cfg.TargetPort < 1 || cfg.TargetPort > 65535 {
		return fmt.Errorf("目标端口必须在 1–65535 之间")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.session
	if s == nil || s.room == nil {
		return fmt.Errorf("请先创建或加入房间")
	}
	if s.vlan != nil {
		return fmt.Errorf("虚拟局域网房间请使用成员虚拟 IP 和游戏原端口，无需添加隧道")
	}
	if s.role == "guest" {
		if cfg.LocalPort < 1 || cfg.LocalPort > 65535 {
			return fmt.Errorf("本地端口必须在 1–65535 之间")
		}
		if cfg.Peer != "" && cfg.Peer != s.room.HostID() {
			return fmt.Errorf("隧道只能连接房主")
		}
	} else {
		cfg.LocalPort = 0
	}
	id := tunnelID(cfg.Proto, cfg.TargetPort)
	if _, exists := s.tunnels[id]; exists {
		return fmt.Errorf("已有同协议和目标端口的隧道")
	}
	if len(s.tunnels) >= 17 {
		return fmt.Errorf("每个房间最多配置 16 条手动隧道")
	}
	svc, err := h.startTunnel(s, id, cfg)
	if err != nil {
		return err
	}
	s.tunnels[id] = tunnelEntry{config: cfg, service: svc}
	h.record(true, "已添加隧道", id)
	return nil
}

func (h *StateHub) startTunnel(s *roomSession, id string, cfg TunnelConfig) (*portforward.Service, error) {
	if id == minecraftID {
		return portforward.Start(s.ctx, s.room, minecraftConfig(s.role, h.discovery, h.sessionLog(s)))
	}
	return portforward.Start(s.ctx, s.room, portforward.Config{Role: s.role, Protocol: cfg.Proto, TargetPort: cfg.TargetPort, ListenPort: cfg.LocalPort, Log: h.sessionLog(s)})
}

func (h *StateHub) RemoveTunnel(id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if id == minecraftID {
		return fmt.Errorf("内置 Minecraft 隧道可停用")
	}
	s, tunnel, err := h.findTunnel(id)
	if err != nil {
		return err
	}
	if tunnel.service != nil {
		tunnel.service.Close()
	}
	delete(s.tunnels, id)
	delete(s.tunnelStats, id)
	h.record(true, "已删除隧道", id)
	return nil
}

func (h *StateHub) ToggleTunnel(id string, enabled bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, tunnel, err := h.findTunnel(id)
	if err != nil {
		return err
	}
	if enabled == (tunnel.service != nil) {
		return nil
	}
	if enabled {
		tunnel.service, err = h.startTunnel(s, id, tunnel.config)
		if err != nil {
			return err
		}
	} else {
		tunnel.service.Close()
		tunnel.service = nil
	}
	s.tunnels[id] = tunnel
	h.record(true, "隧道状态已更新", id)
	return nil
}

func (h *StateHub) findTunnel(id string) (*roomSession, tunnelEntry, error) {
	if s := h.session; s != nil {
		if entry, ok := s.tunnels[id]; ok {
			return s, entry, nil
		}
	}
	return nil, tunnelEntry{}, fmt.Errorf("找不到指定隧道")
}
