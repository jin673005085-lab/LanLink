package transport

import (
	"context"
	"fmt"
	"time"

	"github.com/coder/websocket/wsjson"
	"github.com/pion/webrtc/v4"
)

// ProbeTURN opens a short-lived authenticated session only on explicit request.
func ProbeTURN(ctx context.Context, signalURL string) (time.Duration, error) {
	return (*SignalClient)(nil).ProbeTURN(ctx, signalURL)
}

func (c *SignalClient) ProbeTURN(ctx context.Context, signalURL string) (time.Duration, error) {
	base, err := signalBase(signalURL)
	if err != nil {
		return 0, err
	}
	code, hostToken, err := c.CreateRoom(ctx, signalURL)
	if err != nil {
		return 0, fmt.Errorf("无法创建 TURN 诊断会话：%w", err)
	}
	r := &Room{endpoint: base.String(), cfg: Config{SignalClient: c, Room: code, Role: "host", HostToken: hostToken}}
	ws, joined, err := r.dialSignal(ctx, false)
	if err != nil {
		return 0, fmt.Errorf("无法建立诊断信令连接：%w", err)
	}
	r.token = joined.Token
	creds, err := r.fetchCredentials(ctx)
	// Clean up even if credential issuance timed out.
	leave, cancel := context.WithTimeout(context.Background(), time.Second)
	_ = wsjson.Write(leave, ws, message{Version: protocolVersion, Type: "leave"})
	cancel()
	_ = ws.CloseNow()
	if err != nil {
		return 0, err
	}
	return probeRelayCandidate(ctx, creds.ICEServers)
}

func (r *Room) ProbeTURN(ctx context.Context) (time.Duration, error) {
	r.mu.RLock()
	servers := r.servers
	r.mu.RUnlock()
	return probeRelayCandidate(ctx, servers)
}

// Pion tests the configured TURN transports, and closing the isolated ICE agent frees the allocation.
func probeRelayCandidate(ctx context.Context, servers []webrtc.ICEServer) (time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	start := time.Now()
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{ICEServers: servers, ICETransportPolicy: webrtc.ICETransportPolicyRelay})
	if err != nil {
		return 0, fmt.Errorf("无法初始化 TURN 探测")
	}
	defer pc.Close()
	relay := make(chan time.Duration, 1)
	done := webrtc.GatheringCompletePromise(pc)
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil && c.Typ == webrtc.ICECandidateTypeRelay {
			select {
			case relay <- time.Since(start):
			default:
			}
		}
	})
	if _, err := pc.CreateDataChannel("turn-probe", nil); err != nil {
		return 0, fmt.Errorf("无法启动 TURN 分配测试")
	}
	offer, err := pc.CreateOffer(nil)
	if err == nil {
		err = pc.SetLocalDescription(offer)
	}
	if err != nil {
		return 0, fmt.Errorf("无法启动 TURN 候选收集")
	}
	select {
	case elapsed := <-relay:
		return elapsed, nil
	case <-done:
		select {
		case elapsed := <-relay:
			return elapsed, nil
		default:
		}
	case <-ctx.Done():
	}
	return 0, fmt.Errorf("未取得 TURN 中继地址，请检查临时凭证、出站网络或 Worker 的 TURN 配置")
}
