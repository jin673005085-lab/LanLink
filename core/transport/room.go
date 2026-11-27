package transport

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pion/webrtc/v4"
)

type Config struct {
	SignalURL     string
	SignalClient  *SignalClient
	Room          string
	Role          string
	HostToken     string
	RelayOnly     bool
	DirectOnly    bool
	TCPOnly       bool
	TCPPublicIPv4 string
	IPv4Only      bool
	ICEPort       int
	// Predict expands the peer's mapped endpoint into nearby ports so checks
	// leave before the peer's NAT filter closes. On unless DisablePredict.
	DisablePredict bool
	// DisableUPnP turns off automatic gateway port mapping.
	DisableUPnP    bool
	VLAN           bool
	VLANExclusions []uint8
	OnChannel      func(PeerInfo, *webrtc.DataChannel)
	// OnStream must install receive handlers synchronously; an unhandled stream is closed.
	OnStream func(PeerInfo, *webrtc.DataChannel)
	Log      func(string, ...any)
}

type peer struct {
	info                                PeerInfo
	pc                                  *webrtc.PeerConnection
	mu                                  sync.Mutex // 串行处理 SDP 协商与待应用候选。
	incoming                            candidateQueue
	localFrag                           string
	mapped                              []webrtc.ICECandidateInit
	recovering                          bool
	control                             *webrtc.DataChannel
	listed                              bool
	probeMu                             sync.Mutex
	rtt                                 time.Duration
	probeIndex, probeCount, probeMissed uint64
	probeOutcomes                       [30]bool
	predicted                           map[string]bool
	predictedCount                      int
	// remoteMapped 记录对端通过信令通告的真实映射端口（不含本地预测出来的），
	// 同一 IP 的多个端口就是对端为对称型 NAT 的证据。
	remoteMapped map[string]map[int]bool
}

type Room struct {
	ctx                         context.Context
	cancel                      context.CancelFunc
	cfg                         Config
	vlan                        VLANState
	vlanChanged                 chan struct{}
	ws                          *websocket.Conn
	signalExpired               bool
	signalRTT                   time.Duration
	retired                     GameBytes
	self, host, token, endpoint string
	mu                          sync.RWMutex
	peers                       map[string]*peer
	network                     *iceNetwork
	servers                     []webrtc.ICEServer
	send                        chan message
	done                        chan struct{}
	err                         error
	once                        sync.Once
}

func Connect(ctx context.Context, cfg Config) (*Room, error) {
	base, err := signalBase(cfg.SignalURL)
	if err != nil {
		return nil, err
	}
	if !validRoom(cfg.Room) || (cfg.Role != "host" && cfg.Role != "guest") {
		return nil, fmt.Errorf("请输入六位数字房间码和有效角色")
	}
	if cfg.ICEPort < 0 || cfg.ICEPort > 65535 {
		return nil, fmt.Errorf("ICE 端口须在 1–65535 之间")
	}
	if cfg.TCPOnly {
		cfg.DirectOnly, cfg.IPv4Only = true, true
		if err := ValidateTCPPublicIPv4(cfg.TCPPublicIPv4); err != nil {
			return nil, err
		}
	}
	if cfg.DirectOnly && cfg.RelayOnly {
		return nil, fmt.Errorf("仅直连和仅中继不能同时启用")
	}
	if cfg.Role == "host" && cfg.HostToken == "" {
		return nil, fmt.Errorf("缺少房主创建房间时的临时凭证")
	}
	if cfg.Log == nil {
		cfg.Log = func(string, ...any) {}
	}
	rctx, cancel := context.WithCancel(ctx)
	r := &Room{ctx: rctx, cancel: cancel, cfg: cfg, endpoint: base.String(), peers: make(map[string]*peer), send: make(chan message, 256), done: make(chan struct{})}

	cfg.Log(DiagnosticPrefix + "正在通过 WebSocket 加入房间")
	ws, joined, err := r.dialSignal(rctx, false)
	if err != nil {
		cancel()
		return nil, err
	}
	r.ws, r.self, r.host, r.token = ws, joined.Self, joined.Host, joined.Token
	cfg.Log(DiagnosticPrefix+"信令已接通，本端 %s，已有对端 %d", PeerTag(joined.Self), len(joined.Peers))
	if cfg.VLAN {
		if err = r.setVLAN(joined); err != nil {
			r.Close()
			return nil, err
		}
	}
	var creds credentials
	if cfg.TCPOnly || cfg.DirectOnly {
		// Bind the fixed port and ask the gateway for a mapping before any peer
		// arrives: a mapping that appears mid-negotiation is too late to help.
		if cfg.DirectOnly {
			r.servers = []webrtc.ICEServer{stunICEServer()}
		}
		r.network, err = newICENetwork(rctx, cfg, r.servers)
		if err != nil {
			r.Close()
			return nil, err
		}
	} else {
		cfg.Log(DiagnosticPrefix + "正在申请 TURN 中继凭证")
		creds, err = r.fetchCredentials(rctx)
		if err != nil {
			ws.CloseNow()
			cancel()
			return nil, err
		}
		r.servers = creds.ICEServers
		cfg.Log(DiagnosticPrefix+"TURN 凭证已取得，有效期 %d 秒", creds.TTL)
	}
	go r.writeLoop()
	for _, info := range joined.Peers {
		if err = r.addPeer(info); err != nil {
			r.fail(err)
			return nil, err
		}
	}
	go r.readLoop()
	go r.heartbeatLoop()
	if !cfg.DirectOnly {
		go r.refreshLoop(creds.TTL)
	}
	go func() { <-rctx.Done(); r.Close() }()
	cfg.Log("已加入房间 %s，身份：%s", cfg.Room, cfg.Role)
	return r, nil
}

func (r *Room) SelfID() string        { return r.self }
func (r *Room) HostID() string        { return r.host }
func (r *Room) Done() <-chan struct{} { return r.done }
func (r *Room) Err() error            { r.mu.RLock(); defer r.mu.RUnlock(); return r.err }
func (r *Room) Close() {
	r.mu.RLock()
	ws := r.ws
	r.mu.RUnlock()
	if ws != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = wsjson.Write(ctx, ws, message{Version: protocolVersion, Type: "leave"})
		cancel()
	}
	r.fail(nil)
}
func (r *Room) Peers() []PeerInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	list := make([]PeerInfo, 0, len(r.peers))
	for _, p := range r.peers {
		list = append(list, p.info)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	return list
}

func (r *Room) Open(ctx context.Context, id, label string, opts *webrtc.DataChannelInit) (*webrtc.DataChannel, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-r.done:
		return nil, fmt.Errorf("房间已关闭")
	default:
	}
	if len(label) > 128 {
		return nil, fmt.Errorf("通道名称过长")
	}
	r.mu.RLock()
	p := r.peers[id]
	expired := r.signalExpired
	r.mu.RUnlock()
	if p == nil {
		return nil, fmt.Errorf("目标成员尚未加入房间")
	}
	state := p.pc.ConnectionState()
	if state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateClosed {
		if expired {
			return nil, fmt.Errorf("旧信令会话已失效，请重新建房恢复成员连接")
		}
		return nil, fmt.Errorf("成员连接暂不可用，正在尝试自动重连，请稍后重试")
	}
	dc, err := p.pc.CreateDataChannel(label, opts)
	if err != nil {
		return nil, fmt.Errorf("创建游戏通道失败：%w", err)
	}
	return dc, nil
}

func (r *Room) fail(err error) {
	r.once.Do(func() {
		r.cancel()
		r.mu.Lock()
		r.err = err
		pcs := make([]*webrtc.PeerConnection, 0, len(r.peers))
		for _, p := range r.peers {
			pcs = append(pcs, p.pc)
		}
		ws := r.ws
		r.ws = nil
		r.mu.Unlock()
		if ws != nil {
			ws.CloseNow()
		}
		if r.network != nil {
			if r.network.mapper != nil {
				_ = r.network.mapper.Close()
			}
			if r.network.mux != nil {
				_ = r.network.mux.Close()
			}
			if r.network.tcpMux != nil {
				_ = r.network.tcpMux.Close()
			}
		}
		close(r.done)
		for _, pc := range pcs {
			go pc.Close()
		}
	})
}

func (r *Room) enqueue(m message) {
	m.Version = protocolVersion
	if r.cfg.DirectOnly && m.SDP != nil {
		sdp := *m.SDP
		sdp.SDP += "a=" + r.directAttribute() + "\r\n"
		m.SDP = &sdp
	}
	r.mu.RLock()
	ws := r.ws
	r.mu.RUnlock()
	if ws == nil {
		return
	}
	select {
	case r.send <- m:
	case <-r.ctx.Done():
	default:
		r.signalLost(ws, fmt.Errorf("信令发送队列已满"))
	}
}
func (r *Room) writeLoop() {
	for {
		select {
		case <-r.ctx.Done():
			return
		case m := <-r.send:
			r.mu.RLock()
			ws := r.ws
			r.mu.RUnlock()
			if ws == nil {
				continue
			}
			ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
			err := wsjson.Write(ctx, ws, m)
			cancel()
			if err != nil {
				r.signalLost(ws, err)
			}
		}
	}
}

// Waiting for a pong must not block offers and ICE candidates queued for this socket.
func (r *Room) heartbeatLoop() {
	ticker := time.NewTimer(0)
	defer ticker.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-ticker.C:
			ticker.Reset(10 * time.Second)
		}
		r.mu.RLock()
		ws := r.ws
		r.mu.RUnlock()
		if ws == nil {
			continue
		}
		ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
		started := time.Now()
		err := ws.Ping(ctx)
		cancel()
		if err != nil {
			r.signalLost(ws, err)
			continue
		}
		r.mu.Lock()
		if r.ws == ws {
			r.signalRTT = time.Since(started)
		}
		r.mu.Unlock()
	}
}

func (r *Room) fetchCredentials(ctx context.Context) (credentials, error) {
	var c credentials
	if err := r.cfg.SignalClient.requestJSON(ctx, http.MethodPost, r.endpoint+"/turn-credentials", r.token, map[string]any{"v": protocolVersion, "room": r.cfg.Room}, &c); err != nil {
		return c, fmt.Errorf("获取短期 TURN 凭证失败：%w", err)
	}
	if c.Version != protocolVersion || c.TTL != 3600 || len(c.ICEServers) > 16 {
		return c, fmt.Errorf("TURN 凭证有效期或服务器列表无效")
	}
	hasTURN := false
	for _, server := range c.ICEServers {
		for _, u := range server.URLs {
			if strings.HasPrefix(u, "turn:") || strings.HasPrefix(u, "turns:") {
				if server.Username == "" || server.Credential == nil {
					return c, fmt.Errorf("TURN 响应缺少用户名或临时密码")
				}
				hasTURN = true
			}
		}
	}
	if !hasTURN {
		return c, fmt.Errorf("服务端未配置 Cloudflare TURN，请先完成 Worker 配置")
	}
	c.ICEServers = append(c.ICEServers, stunICEServer())
	return c, nil
}

func stunICEServer() webrtc.ICEServer {
	urls := DefaultSTUNServers()
	for i := range urls {
		urls[i] = "stun:" + urls[i]
	}
	return webrtc.ICEServer{URLs: urls}
}

func (r *Room) refreshLoop(ttl int) {
	timer := time.NewTimer(time.Duration(ttl/2) * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-timer.C:
		}
		r.mu.RLock()
		expired := r.signalExpired
		r.mu.RUnlock()
		if expired {
			return
		}
		c, err := r.fetchCredentials(r.ctx)
		if err != nil {
			r.cfg.Log("刷新 TURN 凭证失败，30 秒后重试：%v", err)
			timer.Reset(30 * time.Second)
			continue
		}
		r.mu.Lock()
		r.servers = c.ICEServers
		peers := make([]*peer, 0, len(r.peers))
		for _, p := range r.peers {
			peers = append(peers, p)
		}
		r.mu.Unlock()
		for _, p := range peers {
			p.mu.Lock()
			config := p.pc.GetConfiguration()
			config.ICEServers = c.ICEServers
			if err := p.pc.SetConfiguration(config); err != nil {
				r.cfg.Log("更新成员 TURN 配置失败：%v", err)
			}
			p.mu.Unlock()
		}
		timer.Reset(time.Duration(c.TTL/2) * time.Second)
	}
}

// DefaultSTUNServers returns the same endpoints used for ICE and NAT diagnostics.
func DefaultSTUNServers() []string {
	return []string{"stun.miwifi.com:3478", "stun.cloudflare.com:3478"}
}
