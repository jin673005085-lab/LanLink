//go:build windows

package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"time"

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
	if len(os.Args) > 1 && os.Args[1] == "nat" {
		return runNAT(os.Args[2:])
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
	transportConfig := transport.Config{SignalURL: opts.SignalURL, SignalClient: signalClient, Room: roomCode, Role: cfg.Role, HostToken: token, RelayOnly: opts.RelayOnly, DisableUPnP: opts.NoUPnP, DisablePredict: opts.NoPredict, Log: log.Printf, OnChannel: func(peer transport.PeerInfo, dc *webrtc.DataChannel) {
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

// runNAT prints the local NAT behaviour that decides whether a cross-network
// direct session is possible, and whether the gateway can forward a port.
func runNAT(args []string) error {
	fs := flag.NewFlagSet("nat", flag.ContinueOnError)
	fs.SetOutput(os.Stdout)
	port := fs.Int("port", transport.DefaultICEPort, "探测用的本地 UDP 端口（0 表示由系统分配）")
	servers := fs.String("stun", strings.Join(transport.DefaultSTUNServers(), ","), "STUN 列表，逗号分隔")
	skipGateway := fs.Bool("no-gateway", false, "跳过网关端口映射探测")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	local, err := transport.LocalIPv4For()
	if err != nil {
		return err
	}
	fmt.Printf("默认路由网卡地址：%s\n\n", local)
	list := []string{}
	for _, item := range strings.Split(*servers, ",") {
		if item = strings.TrimSpace(item); item != "" {
			list = append(list, item)
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	report := transport.ProbeNATMapping(probeCtx, local, *port, list)
	cancel()
	fmt.Print(transport.FormatNATReport(report))
	fmt.Println()
	if v6, err := transport.LocalIPv6For(); err == nil {
		probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		reach := transport.ProbeIPv6(probeCtx, "")
		cancel()
		if reach == nil {
			fmt.Printf("公网 IPv6：%s（可出网）——这条路径不需要 NAT 穿透，两端都有 IPv6 时优先使用\n", v6)
		} else {
			fmt.Printf("公网 IPv6：%s，但出网探测失败（%v）\n", v6, reach)
		}
	} else {
		fmt.Println("公网 IPv6：无。若宽带支持，开启路由器 IPv6 可直接绕开对称 NAT")
	}
	if *skipGateway {
		return nil
	}
	fmt.Println()
	mapper := transport.NewNATMapper(ctx, local, log.Printf)
	defer mapper.Close()
	if !mapper.Available() {
		fmt.Println("网关端口映射：不可用（路由器未开启 UPnP，或上级还有一层 NAT）")
		fmt.Println("  建议在路由器管理页开启 UPnP；小米路由器在「高级设置 → 安全 / 防火墙」内。")
		return nil
	}
	mapping, mapErr := mapper.Map(ctx, "udp", netip.AddrPortFrom(local, uint16(*port)), *port, 10*time.Minute)
	if mapErr != nil {
		fmt.Printf("网关端口映射：失败（%v）\n", mapErr)
		return nil
	}
	fmt.Printf("网关端口映射：成功 %s\n", mapping)
	if !mapping.External.Addr().IsUnspecified() {
		fmt.Printf("  对外可用端点：%s\n", mapping.External)
	} else {
		fmt.Println("  上级还有一层 NAT，对外端点以 STUN 结果为准")
	}
	return nil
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
信令短暂中断时保留已建立的 P2P，并尝试恢复信令；按 Ctrl+C 退出。

lanlink.exe nat [--port 42820]：只测网络，不进房间。
  打印本机 NAT 的映射行为（是否随目的地变化）、对外端口，以及路由器能否自动开端口。
  异网连不上时先跑这一条，结论直接说明问题是「能打洞」还是「必须中继」。`)
}
