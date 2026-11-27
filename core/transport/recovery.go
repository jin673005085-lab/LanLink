package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pion/webrtc/v4"
)

func (r *Room) signalLost(ws *websocket.Conn, err error) {
	r.mu.Lock()
	if r.ws != ws {
		r.mu.Unlock()
		return
	}
	r.ws = nil
	r.signalRTT = 0
	r.mu.Unlock()
	ws.CloseNow()
	if r.ctx.Err() == nil {
		r.cfg.Log(DiagnosticPrefix+"信令断开，开始恢复（%s）", DiagnosticCause(err))
		r.cfg.Log("信令连接已断开，正在恢复；已建立的 P2P 继续工作：%v", err)
	}
}

func (r *Room) resumeSignal() bool {
	delay := time.Second
	for {
		timer := time.NewTimer(delay)
		select {
		case <-r.ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		handshake, cancel := context.WithTimeout(r.ctx, 20*time.Second)
		ws, joined, err := r.dialSignal(handshake, true)
		cancel()
		if err != nil {
			var status *responseStatusError
			if errors.As(err, &status) && (status.status == 401 || status.status == 404 || status.status == 409) {
				r.mu.Lock()
				r.signalExpired = true
				r.mu.Unlock()
				r.cfg.Log("旧信令会话已失效，已有 P2P 继续；需要新成员或坏链路恢复时请重新建房：%v", err)
				return false
			}
			r.cfg.Log("恢复信令失败，%s 后重试：%v", delay, err)
			if delay < 15*time.Second {
				delay *= 2
				if delay > 15*time.Second {
					delay = 15 * time.Second
				}
			}
			continue
		}
		// 离线前未发出的候选与 SDP 由重新协商代替，避免旧消息污染新会话。
	drain:
		for {
			select {
			case <-r.send:
			default:
				break drain
			}
		}
		r.mu.Lock()
		if r.ctx.Err() != nil {
			r.mu.Unlock()
			ws.CloseNow()
			return false
		}
		r.ws = ws
		r.mu.Unlock()
		if err := r.reconcilePeers(joined.Peers); err != nil {
			r.fail(err)
			return false
		}
		if r.cfg.VLAN {
			if err := r.setVLAN(joined); err != nil {
				r.fail(err)
				return false
			}
		}
		r.mu.RLock()
		peers := make([]*peer, 0, len(r.peers))
		for _, p := range r.peers {
			peers = append(peers, p)
		}
		r.mu.RUnlock()
		for _, p := range peers {
			if p.pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
				r.recoverPeer(p)
			}
		}
		r.cfg.Log(DiagnosticPrefix + "信令已恢复，原成员身份与 P2P 连接保持")
		return true
	}
}

func (r *Room) reconcilePeers(infos []PeerInfo) error {
	listed := make(map[string]bool, len(infos))
	for _, info := range infos {
		listed[info.ID] = true
	}
	r.mu.Lock()
	var removed []*peer
	for id, p := range r.peers {
		p.listed = listed[id]
		if !p.listed && p.pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
			r.detachPeer(id)
			removed = append(removed, p)
		}
	}
	r.mu.Unlock()
	for _, p := range removed {
		go p.pc.Close()
	}
	for _, info := range infos {
		if err := r.addPeer(info); err != nil {
			return err
		}
	}
	return nil
}

func (r *Room) dialSignal(ctx context.Context, resume bool) (*websocket.Conn, message, error) {
	var ws *websocket.Conn
	var joined message
	err := signalAttempt(ctx, "WebSocket 入房", 20*time.Second, func(attempt context.Context) (err error) {
		ws, joined, err = r.dialSignalOnce(attempt, resume)
		return err
	})
	return ws, joined, err
}

func (r *Room) dialSignalOnce(ctx context.Context, resume bool) (*websocket.Conn, message, error) {
	var joined message
	u, _ := url.Parse(r.endpoint + "/ws")
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	q := u.Query()
	q.Set("role", r.cfg.Role)
	q.Set("room", r.cfg.Room)
	q.Set("v", "1")
	if r.cfg.VLAN {
		q.Set("vlan", "1")
		for _, octet := range r.cfg.VLANExclusions {
			q.Add("vlanExclude", strconv.Itoa(int(octet)))
		}
	}
	headers := http.Header{}
	if resume {
		q.Set("resume", r.self)
		headers.Set("Authorization", "Bearer "+r.token)
	} else if r.cfg.Role == "host" {
		headers.Set("Authorization", "Bearer "+r.cfg.HostToken)
	}
	u.RawQuery = q.Encode()
	client := *r.cfg.SignalClient.http()
	client.Timeout = 0 // The handshake context owns both HTTP upgrade and the first room message.
	ws, response, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{HTTPClient: &client, HTTPHeader: headers})
	if err != nil {
		if response != nil && response.Body != nil {
			data, _ := io.ReadAll(io.LimitReader(response.Body, 1024))
			response.Body.Close()
			return nil, joined, responseError(response.StatusCode, data)
		}
		if r.cfg.SignalClient != nil {
			return nil, joined, r.cfg.SignalClient.connectionError(err)
		}
		return nil, joined, fmt.Errorf("无法连接信令，请检查房间码、房主状态和域名：%w", err)
	}
	if stage, ok := ctx.Value(signalStageKey{}).(*atomic.Value); ok {
		stage.Store("读取首帧")
	}
	ws.SetReadLimit(128 * 1024)
	if err = wsjson.Read(ctx, ws, &joined); err != nil {
		ws.CloseNow()
		return nil, joined, fmt.Errorf("读取入房响应失败：%w", err)
	}
	if joined.Type == "error" {
		ws.CloseNow()
		return nil, joined, fmt.Errorf("加入房间失败：%s", joined.Message)
	}
	if joined.Version != protocolVersion || joined.Type != "join" || joined.Self == "" || joined.Host == "" || len(joined.Token) < 32 || len(joined.Peers) > 7 {
		ws.CloseNow()
		return nil, joined, fmt.Errorf("入房响应缺少成员身份或临时凭证")
	}
	if resume && (joined.Self != r.self || joined.Host != r.host || joined.Token != r.token) {
		ws.CloseNow()
		return nil, joined, fmt.Errorf("恢复响应的成员身份不匹配，请重新加入房间")
	}
	return ws, joined, nil
}
