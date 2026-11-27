//go:build windows

package main

import (
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"lanlink/core/service/portforward"
)

type options struct {
	SignalURL string
	Room      string
	ProxyPort int
	RelayOnly bool
	VLAN      bool
	NoUPnP    bool
	NoPredict bool
	Service   portforward.Config
}

func parseOptions(args []string, defaultSignal string) (options, error) {
	var opts options
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		return opts, flag.ErrHelp
	}
	role := args[0]
	if role != "host" && role != "join" {
		return opts, fmt.Errorf("未知命令 %q，请使用 host 或 join", role)
	}
	fs := flag.NewFlagSet(role, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.SignalURL, "signal", defaultSignal, "信令 HTTPS 根地址")
	fs.IntVar(&opts.ProxyPort, "proxy-port", 0, "本机信令 HTTP 代理端口")
	fs.BoolVar(&opts.RelayOnly, "force-relay", false, "强制 Cloudflare TURN")
	fs.BoolVar(&opts.VLAN, "vlan", false, "启用 Windows 虚拟局域网")
	fs.BoolVar(&opts.NoUPnP, "no-upnp", false, "不向路由器申请自动端口映射")
	fs.BoolVar(&opts.NoPredict, "no-predict", false, "关闭对端映射端口预测")
	var legacyRelay bool
	var udp udpOption
	fs.BoolVar(&legacyRelay, "relay-only", false, "兼容旧版强制中继参数")
	fs.BoolVar(&opts.Service.Discovery, "mc", true, "转发 MC Java 发现公告")
	fs.StringVar(&opts.Service.Interface, "interface", "", "MC 组播网卡名")
	fs.Var(&udp, "udp", "启用不可靠 UDP 转发；房主兼容 --udp 19132")
	opts.Service.Role = "host"
	var listen string
	if role == "host" {
		fs.StringVar(&opts.Service.Target, "target", "", "房主本机游戏地址，例如 127.0.0.1:25565")
		fs.IntVar(&opts.Service.TCPPort, "tcp", 25565, "兼容旧版本机 TCP 游戏端口")
	} else {
		opts.Service.Role = "guest"
		fs.StringVar(&opts.Room, "room", "", "六位数字房间码")
		fs.StringVar(&listen, "listen", "25565", "访客监听地址或端口，例如 127.0.0.1:25565")
	}
	var positional []string
	for remaining := args[1:]; len(remaining) != 0; {
		if remaining[0] == "--" {
			positional = append(positional, remaining[1:]...)
			break
		}
		if !strings.HasPrefix(remaining[0], "-") || remaining[0] == "-" {
			positional = append(positional, remaining[0])
			remaining = remaining[1:]
			continue
		}
		n := 1
		name, _, hasValue := strings.Cut(strings.TrimLeft(remaining[0], "-"), "=")
		if f := fs.Lookup(name); f != nil && !hasValue {
			boolean, ok := f.Value.(interface{ IsBoolFlag() bool })
			if !ok || !boolean.IsBoolFlag() {
				n = min(2, len(remaining))
			}
		}
		if name == "udp" && role == "host" && !hasValue && len(remaining) > 1 {
			// 兼容旧版 --udp 19132；--udp 自身仍然是布尔开关。
			if _, err := strconv.Atoi(remaining[1]); err == nil {
				if err := fs.Parse([]string{remaining[0] + "=" + remaining[1]}); err != nil {
					return opts, fmt.Errorf("参数无效：%w", err)
				}
				remaining = remaining[2:]
				continue
			}
		}
		if err := fs.Parse(remaining[:n]); err != nil {
			if err == flag.ErrHelp {
				return opts, err
			}
			return opts, fmt.Errorf("参数无效：%w", err)
		}
		remaining = remaining[n:]
	}
	seen := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	if seen["force-relay"] && seen["relay-only"] && opts.RelayOnly != legacyRelay {
		return opts, fmt.Errorf("--force-relay 与 -relay-only 的值冲突，请只保留一个")
	}
	opts.RelayOnly = opts.RelayOnly || legacyRelay
	if role == "join" && len(positional) == 1 {
		if seen["room"] {
			return opts, fmt.Errorf("房间码重复，请使用 join 六位码 或 join -room 六位码")
		}
		opts.Room = positional[0]
	} else if len(positional) != 0 {
		return opts, fmt.Errorf("不支持额外的位置参数：%s", strings.Join(positional, " "))
	}
	if opts.SignalURL == "" {
		return opts, fmt.Errorf("缺少 --signal，请填写已部署 Worker 的 HTTPS 自定义域名")
	}
	if opts.VLAN && (seen["target"] || seen["listen"] || seen["tcp"] || seen["udp"] || seen["mc"] || seen["interface"]) {
		return opts, fmt.Errorf("--vlan 模式请用虚拟 IP 连接游戏，不能与端口转发参数混用")
	}
	cfg := &opts.Service
	if role == "host" {
		cfg.AutoTarget = cfg.Discovery && !seen["target"] && !seen["tcp"]
		if seen["target"] && seen["tcp"] {
			return opts, fmt.Errorf("--target 与 --tcp 不能同时使用")
		}
		if cfg.Target != "" {
			if _, port, err := portforward.ParseLocalAddress(cfg.Target, false); err != nil {
				return opts, fmt.Errorf("房主游戏目标无效：%w", err)
			} else {
				cfg.TCPPort = port
			}
		} else if seen["target"] {
			return opts, fmt.Errorf("房主游戏目标不能为空")
		}
		if cfg.TCPPort < 1 || cfg.TCPPort > 65535 {
			return opts, fmt.Errorf("游戏端口必须为 1–65535")
		}
		if udp.enabled {
			cfg.UDPPort = cfg.TCPPort
		}
		if udp.port != 0 {
			cfg.UDPPort = udp.port
		}
	} else {
		if strings.Contains(listen, ":") {
			_, port, err := portforward.ParseLocalAddress(listen, true)
			if err != nil {
				return opts, fmt.Errorf("访客监听地址无效：%w", err)
			}
			cfg.Listen, cfg.ListenPort = listen, port
		} else {
			port, err := strconv.Atoi(listen)
			if err != nil || port < 1 || port > 65535 {
				return opts, fmt.Errorf("监听端口必须为 1–65535")
			}
			cfg.ListenPort = port
		}
		if len(opts.Room) != 6 || strings.IndexFunc(opts.Room, func(r rune) bool { return r < '0' || r > '9' }) != -1 {
			return opts, fmt.Errorf("请输入六位数字房间码和 1–65535 的监听端口")
		}
		if udp.port != 0 {
			return opts, fmt.Errorf("访客 --udp 是模式开关，端口请用 --listen 指定")
		}
		if udp.enabled {
			cfg.UDPPort = 1
		}
	}
	return opts, nil
}

// udpOption 同时支持 --udp、--udp=false 与旧版房主 --udp=19132。
type udpOption struct {
	enabled bool
	port    int
}

func (u *udpOption) String() string   { return strconv.FormatBool(u.enabled) }
func (u *udpOption) IsBoolFlag() bool { return true }
func (u *udpOption) Set(value string) error {
	if value == "true" || value == "false" {
		u.enabled, u.port = value == "true", 0
		return nil
	}
	port, err := strconv.Atoi(value)
	if err != nil || port < 0 || port > 65535 {
		return fmt.Errorf("UDP 游戏端口必须为 1–65535，或使用 --udp/--udp=false")
	}
	u.enabled, u.port = port != 0, port
	return nil
}
