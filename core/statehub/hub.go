package statehub

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"
	"lanlink/core/service"
	"lanlink/core/service/portforward"
	"lanlink/core/transport"
)

const minecraftID = "minecraft"

type TunnelConfig struct {
	Proto      string `json:"proto"`
	LocalPort  int    `json:"localPort"`
	TargetPort int    `json:"targetPort"`
	Peer       string `json:"peer"`
}

type tunnelEntry struct {
	config  TunnelConfig
	service tunnelService
}

type tunnelService interface {
	service.Service
	DetectedWorlds() []portforward.World
}

type vlanService interface {
	service.Service
	Attach(*transport.Room) error
	SetNoiseFilter(bool)
}

type roomSession struct {
	ctx         context.Context
	cancel      context.CancelFunc
	ready       chan struct{}
	role, code  string
	room        *transport.Room
	vlan        vlanService
	joinedAt    time.Time
	tunnels     map[string]tunnelEntry
	stats       metricHistory
	peerStats   map[string]metricHistory
	tunnelStats map[string]metricHistory
}

// StateHub owns one desktop session and exposes the same snapshot to every consumer.
type StateHub struct {
	ctx          context.Context
	cancel       context.CancelFunc
	mu           sync.Mutex
	sampleMu     sync.Mutex
	probeMu      sync.Mutex
	settings     Settings
	signalClient *transport.SignalClient
	discovery    bool
	session      *roomSession
	lastError    string
	identity     Identity
	services     Services
	suggestions  []string
	probedAt     time.Time
	recordsMu    sync.Mutex
	records      Records
	sequence     uint64
}

func New(address string) *StateHub {
	ctx, cancel := context.WithCancel(context.Background())
	return &StateHub{ctx: ctx, cancel: cancel, settings: Settings{SignalDomain: address, ICEPort: transport.DefaultICEPort, STUN: transport.DefaultSTUNServers(), Strategy: "auto", TURN: true, VLANNoiseFilter: true}, discovery: true}
}

func (h *StateHub) Close() {
	_ = h.Leave()
	h.cancel()
}

func (h *StateHub) Run(ctx context.Context, emit func(Snapshot)) {
	go h.refreshNetwork()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.ctx.Done():
			return
		case <-ticker.C:
			emit(h.Sample())
		}
	}
}

func (h *StateHub) Settings() Settings {
	h.mu.Lock()
	defer h.mu.Unlock()
	settings := h.settings
	settings.STUN = slices.Clone(settings.STUN)
	return settings
}

func (h *StateHub) SetSettings(settings Settings) error {
	address, err := transport.NormalizeSignalURL(settings.SignalDomain)
	if err != nil {
		return err
	}
	if settings.ICEPort < 0 || settings.ICEPort > 65535 {
		return fmt.Errorf("ICE 端口必须为 1–65535")
	}
	if settings.ICEPort == 0 {
		settings.ICEPort = transport.DefaultICEPort
	}
	settings.TCPPublicIPv4 = strings.TrimSpace(settings.TCPPublicIPv4)
	if err := transport.ValidateTCPPublicIPv4(settings.TCPPublicIPv4); err != nil {
		return err
	}
	client, err := transport.NewSignalClient(settings.ProxyPort)
	if err != nil {
		return err
	}
	if len(settings.STUN) != 0 && !slices.Equal(settings.STUN, transport.DefaultSTUNServers()) || !settings.TURN || !validPolicy(settings.Strategy) {
		return fmt.Errorf("连接策略必须为自动、仅直连、纯 TCP 直连或仅中继，STUN 与 TURN 由核心及信令服务配置")
	}
	h.mu.Lock()
	if h.session != nil {
		h.mu.Unlock()
		return fmt.Errorf("请先离开房间，再修改网络设置")
	}
	changed := address != h.settings.SignalDomain || settings.ProxyPort != h.settings.ProxyPort
	if settings.ProxyPort != h.settings.ProxyPort {
		h.signalClient = client
	}
	h.settings = Settings{SignalDomain: address, ProxyPort: settings.ProxyPort, IPv4Only: settings.IPv4Only, ICEPort: settings.ICEPort, TCPPublicIPv4: settings.TCPPublicIPv4, STUN: transport.DefaultSTUNServers(), Strategy: settings.Strategy, TURN: true, VLAN: settings.VLAN, VLANNoiseFilter: settings.VLANNoiseFilter}
	if changed {
		h.identity, h.services, h.suggestions, h.probedAt = Identity{}, Services{}, nil, time.Time{}
	}
	h.mu.Unlock()
	h.record(true, "设置已更新", "")
	if changed {
		go h.refreshNetwork()
	}
	return nil
}

func (h *StateHub) SetVLANNoiseFilter(enabled bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.settings.VLANNoiseFilter = enabled
	if h.session != nil && h.session.vlan != nil {
		h.session.vlan.SetNoiseFilter(enabled)
	}
}

func validPolicy(policy string) bool {
	return policy == "auto" || policy == "direct" || policy == "tcp" || policy == "relay"
}

func (h *StateHub) SetPolicy(policy string) error {
	if !validPolicy(policy) {
		return fmt.Errorf("连接策略必须为自动、仅直连、纯 TCP 直连或仅中继")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.settings.Strategy == policy {
		return nil
	}
	if h.session != nil {
		return fmt.Errorf("请先离开房间，再修改连接策略")
	}
	h.settings.Strategy = policy
	h.record(true, "连接策略已更新", policy)
	return nil
}

func (h *StateHub) SetDiscovery(enabled bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.session != nil {
		return fmt.Errorf("请先离开房间，再修改发现设置")
	}
	h.discovery = enabled
	return nil
}

func (h *StateHub) CreateRoom() error { return h.connect("host", "") }

func (h *StateHub) JoinRoom(code string) error {
	if len(code) != 6 || strings.IndexFunc(code, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return fmt.Errorf("房间码必须是六位数字")
	}
	return h.connect("guest", code)
}

func (h *StateHub) connect(role, code string) (err error) {
	h.mu.Lock()
	if h.session != nil {
		h.mu.Unlock()
		return fmt.Errorf("请先离开当前房间")
	}
	address, err := transport.NormalizeSignalURL(h.settings.SignalDomain)
	if err != nil {
		h.mu.Unlock()
		return err
	}
	ctx, cancel := context.WithCancel(h.ctx)
	s := &roomSession{ctx: ctx, cancel: cancel, ready: make(chan struct{}), role: role, code: code, tunnels: make(map[string]tunnelEntry), peerStats: make(map[string]metricHistory), tunnelStats: make(map[string]metricHistory)}
	h.session, h.lastError = s, ""
	settings, discovery, signalClient := h.settings, h.discovery, h.signalClient
	h.mu.Unlock()
	defer close(s.ready)
	var room *transport.Room
	var vlanService vlanService
	defer func() {
		if err != nil {
			if errors.Is(err, context.Canceled) {
				err = fmt.Errorf("连接已取消：%w", err)
			}
			h.roomEnded(s, err)
			if room != nil {
				room.Close()
			}
			if vlanService != nil {
				vlanService.Close()
			}
		}
	}()
	h.record(true, "正在连接", role)
	mode := "端口转发"
	if settings.VLAN {
		mode = "虚拟局域网"
	}
	h.record(true, "联机诊断", fmt.Sprintf("开始联机　角色 %s，模式 %s，策略 %s，信令代理 %t", role, mode, settings.Strategy, settings.ProxyPort != 0))
	var exclusions []uint8
	if settings.VLAN {
		h.record(true, "联机诊断", "正在检查管理员权限")
		if err = checkVLANAdministrator(); err != nil {
			return fmt.Errorf("无法启用虚拟局域网：%w", err)
		}
		h.record(true, "联机诊断", "正在检查本机 IPv4 路由冲突")
		if exclusions, err = vlanLocalExclusions(); err != nil {
			return fmt.Errorf("读取本地网段失败：%w", err)
		}
		if ctx.Err() != nil {
			return context.Canceled
		}
		h.record(true, "联机诊断", fmt.Sprintf("正在创建 Wintun 网卡，本机已排除 %d/256 个候选网段", len(exclusions)))
		if vlanService, err = newVLAN(h.sessionLog(s)); err != nil {
			return fmt.Errorf("创建虚拟网卡失败：%w", err)
		}
		if ctx.Err() != nil {
			return context.Canceled
		}
	}
	var token string
	if role == "host" {
		h.record(true, "联机诊断", "正在向信令服务创建房间")
		code, token, err = signalClient.CreateRoom(ctx, address)
		if err != nil {
			return err
		}
		h.mu.Lock()
		s.code = code
		h.mu.Unlock()
	}
	config := transport.Config{SignalURL: address, SignalClient: signalClient, Room: code, Role: role, HostToken: token, IPv4Only: settings.IPv4Only, ICEPort: settings.ICEPort, RelayOnly: settings.Strategy == "relay", DirectOnly: settings.Strategy == "direct", TCPOnly: settings.Strategy == "tcp", VLAN: settings.VLAN, VLANExclusions: exclusions, Log: h.sessionLog(s), OnChannel: func(peer transport.PeerInfo, dc *webrtc.DataChannel) {
		select {
		case <-s.ready:
			h.handle(s, peer, dc)
		case <-ctx.Done():
			_ = dc.Close()
		}
	}}
	if role == "host" {
		config.TCPPublicIPv4 = settings.TCPPublicIPv4
	}
	if vlanService != nil {
		config.OnStream = vlanService.Handle
		config.OnChannel = nil
	}
	room, err = transport.Connect(ctx, config)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return context.Canceled
	}
	if vlanService != nil {
		vlanService.SetNoiseFilter(settings.VLANNoiseFilter)
		h.record(true, "联机诊断", "正在配置虚拟 IP、路由和防火墙")
		if err = vlanService.Attach(room); err != nil {
			return fmt.Errorf("启用虚拟局域网失败：%w", err)
		}
	}
	h.mu.Lock()
	if h.session != s || ctx.Err() != nil {
		h.mu.Unlock()
		return context.Canceled
	}
	select {
	case <-room.Done():
		h.mu.Unlock()
		if err = room.Err(); err == nil {
			err = fmt.Errorf("房间已关闭")
		}
		return err
	default:
	}
	if vlanService != nil {
		vlanService.SetNoiseFilter(h.settings.VLANNoiseFilter)
		s.vlan = vlanService
	} else {
		h.record(true, "联机诊断", "正在启动本机游戏端口转发")
		svc, err := portforward.Start(ctx, room, minecraftConfig(role, discovery, h.sessionLog(s)))
		if err != nil {
			h.mu.Unlock()
			return err
		}
		s.tunnels[minecraftID] = tunnelEntry{config: TunnelConfig{Proto: "tcp", LocalPort: 25565, TargetPort: 25565}, service: svc}
	}
	s.room, s.joinedAt = room, time.Now()
	h.record(true, "联机诊断", "本机房间服务已就绪，等待与对端连通")
	h.record(true, "已加入房间", code)
	h.mu.Unlock()
	go func() { <-room.Done(); h.roomEnded(s, room.Err()) }()
	return nil
}

func minecraftConfig(role string, discovery bool, log func(string, ...any)) portforward.Config {
	return portforward.Config{Role: role, TCPPort: 25565, ListenPort: 25565, Discovery: discovery, AutoTarget: role == "host" && discovery, Log: log}
}

func (h *StateHub) roomEnded(s *roomSession, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.session != s {
		return
	}
	s.closeServices()
	h.session = nil
	s.cancel()
	if err != nil {
		h.lastError = err.Error()
		h.record(true, "联机诊断", "联机结束 · "+transport.DiagnosticCause(err))
		h.record(false, "信令与连接原始错误", h.lastError)
		h.record(true, "连接失败", h.lastError)
	} else {
		h.record(true, "联机诊断", "房间已关闭")
		h.record(true, "房间已关闭", "")
	}
}

func (h *StateHub) Leave() error {
	h.mu.Lock()
	s := h.session
	h.session, h.lastError = nil, ""
	if s != nil {
		s.closeServices()
	}
	h.mu.Unlock()
	if s != nil {
		if s.room != nil {
			s.room.Close()
		}
		s.cancel()
		h.record(true, "联机诊断", "本机已离开房间")
		h.record(true, "已离开房间", "")
	}
	return nil
}

func (s *roomSession) closeServices() {
	if s.vlan != nil {
		s.vlan.Close()
		s.vlan = nil
	}
	for _, tunnel := range s.tunnels {
		if tunnel.service != nil {
			tunnel.service.Close()
		}
	}
}

func (h *StateHub) sessionLog(s *roomSession) func(string, ...any) {
	return func(format string, args ...any) {
		if s.ctx.Err() == nil {
			if safe, ok := strings.CutPrefix(format, transport.DiagnosticPrefix); ok {
				h.record(true, "联机诊断", fmt.Sprintf(safe, args...))
			}
			h.record(false, "核心", fmt.Sprintf(format, args...))
		}
	}
}

func (h *StateHub) record(event bool, title, detail string) {
	h.recordsMu.Lock()
	defer h.recordsMu.Unlock()
	h.sequence++
	r := Record{ID: fmt.Sprint(h.sequence), Time: time.Now().Format("2006-01-02T15:04:05.000Z07:00"), Title: title, Detail: detail}
	list := &h.records.Logs
	if event {
		list = &h.records.Events
	}
	if len(*list) >= 300 {
		copy(*list, (*list)[1:])
		*list = (*list)[:299]
	}
	*list = append(*list, r)
}

func (h *StateHub) Records() Records {
	h.recordsMu.Lock()
	defer h.recordsMu.Unlock()
	return Records{Events: append([]Record{}, h.records.Events...), Logs: append([]Record{}, h.records.Logs...)}
}

func tunnelIDs(s *roomSession) []string {
	ids := make([]string, 0, len(s.tunnels))
	for id := range s.tunnels {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
