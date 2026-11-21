//go:build windows

package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"

	"github.com/pion/webrtc/v4"
	"lanlink/core/service"
	"lanlink/core/service/portforward"
	"lanlink/core/service/vlan"
	"lanlink/core/transport"
)

var defaultSignalURL = transport.DefaultSignalURL

func main() {
	log.SetFlags(log.Ltime)
	if err := run(); err != nil {
		log.Printf("LanLink：%v", err)
		os.Exit(1)
	}
}

func run() error {
	base := defaultSignalURL
	if env := os.Getenv("LANLINK_SIGNAL_URL"); env != "" {
		base = env
	}
	opts, err := parseOptions(os.Args[1:], base)
	if err != nil {
		if err == flag.ErrHelp {
			usage()
			return nil
		}
		return err
	}
	signalClient, err := transport.NewSignalClient(opts.ProxyPort)
	if err != nil {
		return err
	}
	cfg := opts.Service
	cfg.Log = log.Printf
	roomCode := opts.Room
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var exclusions []uint8
	var virtualLAN *vlan.Service
	if opts.VLAN {
		if err := vlan.CheckAdministrator(); err != nil {
			return err
		}
		exclusions, err = vlan.LocalExclusions()
		if err != nil {
			return err
		}
		virtualLAN, err = vlan.New(log.Printf)
		if err != nil {
			return err
		}
		defer virtualLAN.Close()
	}
	var token string
	if cfg.Role == "host" {
		var err error
		roomCode, token, err = signalClient.CreateRoom(ctx, opts.SignalURL)
		if err != nil {
			return err
		}
	}
	var svc service.Service
	ready := make(chan struct{})
	// 建连后由 defer 先发送 leave，再取消传输，避免 Ctrl+C 被当成意外掉线。
	transportCtx, cancelTransport := context.WithCancel(context.Background())
	defer cancelTransport()
	stopConnecting := context.AfterFunc(ctx, cancelTransport)
	transportConfig := transport.Config{SignalURL: opts.SignalURL, SignalClient: signalClient, Room: roomCode, Role: cfg.Role, HostToken: token, RelayOnly: opts.RelayOnly, Log: log.Printf, OnChannel: func(peer transport.PeerInfo, dc *webrtc.DataChannel) {
		select {
		case <-ready:
			service.Dispatch(peer, dc, svc)
		case <-ctx.Done():
			_ = dc.Close()
		}
	}}
	if virtualLAN != nil {
		transportConfig.VLAN = true
		transportConfig.VLANExclusions = exclusions
		transportConfig.OnStream = virtualLAN.Handle
		transportConfig.OnChannel = nil
	}
	room, err := transport.Connect(transportCtx, transportConfig)
	stopConnecting()
	if err != nil {
		return err
	}
	defer room.Close()
	if virtualLAN != nil {
		if err := virtualLAN.Attach(room); err != nil {
			return err
		}
		log.Printf("房间码：%s，游戏请连接对方虚拟 IP。按 Ctrl+C 退出", roomCode)
		return waitRoom(ctx, room)
	}
	started, err := portforward.Start(ctx, room, cfg)
	if err == nil {
		svc = started
	}
	close(ready)
	if err != nil {
		return err
	}
	defer svc.Close()
	if cfg.Role == "host" && cfg.AutoTarget {
		log.Printf("房间码：%s。请仅分享给可信朋友。TCP 端口由本机 Minecraft Java 公告决定", roomCode)
	} else if cfg.Role == "host" {
		target := cfg.Target
		if target == "" {
			target = fmt.Sprintf("127.0.0.1:%d", cfg.TCPPort)
		}
		log.Printf("房间码：%s；请仅分享给可信朋友。本机目标 TCP %s", roomCode, target)
	} else {
		address := cfg.Listen
		if address == "" || strings.HasPrefix(address, "0.0.0.0:") {
			address = fmt.Sprintf("127.0.0.1:%d", cfg.ListenPort)
		}
		log.Printf("游戏请连接 %s；按 Ctrl+C 退出", address)
		if cfg.Listen != "" && !strings.HasPrefix(cfg.Listen, "0.0.0.0:") && cfg.Discovery {
			log.Printf("已按要求仅监听回环地址；MC 自动发现可能不可用，请直接连接上述地址，或使用 --listen 0.0.0.0:%d", cfg.ListenPort)
		}
	}
	return waitRoom(ctx, room)
}

func waitRoom(ctx context.Context, room *transport.Room) error {
	select {
	case <-ctx.Done():
		return nil
	case <-room.Done():
		return room.Err()
	}
}

func usage() {
	fmt.Println(`LanLink — Windows 局域网联机

房主：lanlink.exe host --signal https://lanlink.example.com
访客：lanlink.exe join 123456 --signal https://lanlink.example.com --listen 0.0.0.0:25565

--vlan：启用虚拟局域网（两端均开启，需要管理员权限）。使用对方虚拟 IP 和游戏原端口。
--proxy-port 7897：通过 127.0.0.1:7897 HTTP 代理接通信令。
--signal 地址：Worker HTTPS 根域名；也可使用 LANLINK_SIGNAL_URL 或编译默认值。
--target 地址：房主本机 IPv4 回环游戏地址（启用 MC 发现时自动选择，否则默认 127.0.0.1:25565）。
--listen 地址：访客监听 IPv4:端口；也兼容仅填端口（默认 25565）。
UDP：两端加 --udp，使用配置端口；房主自动发现模式下 UDP 默认 25565，可用 --udp 19132 指定。
MC Java 点击“对局域网开放”即可自动识别 TCP 游戏端口。--target 或 --tcp 可固定目标。
显式回环监听不会扩大范围；MC 自动发现请用 --listen 0.0.0.0:25565（仅允许本机来源）。
--mc=false 关闭 MC 发现；--interface 网卡名 指定 MC 组播网卡。
兼容旧房主 --tcp 端口；不能与 --target 同时使用。
--force-relay 强制 Cloudflare TURN；兼容旧参数 -relay-only 和 join -room 123456。
连通后显示直连/中继及双方 ping RTT；ICE 失败自动重连。
信令短暂中断时保留已建立的 P2P，并尝试恢复信令；按 Ctrl+C 退出。`)
}
