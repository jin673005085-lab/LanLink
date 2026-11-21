package portforward

import (
	"fmt"
	"net"
	"strconv"
)

// ParseLocalAddress accepts numeric IPv4 loopback addresses only. A guest may
// explicitly bind the wildcard address; acceptTCP still checks local sources.
// No DNS resolution is used, so a hostname cannot change into a remote target.
func ParseLocalAddress(address string, allowWildcard bool) (string, int, error) {
	host, text, err := net.SplitHostPort(address)
	if err != nil {
		return "", 0, fmt.Errorf("请使用 IPv4:端口 格式，例如 127.0.0.1:25565")
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.To4() == nil || (!ip.IsLoopback() && !(allowWildcard && ip.IsUnspecified())) {
		return "", 0, fmt.Errorf("地址必须为 IPv4 回环地址（127.x.x.x）%s", wildcardHint(allowWildcard))
	}
	for _, c := range text {
		if c < '0' || c > '9' {
			return "", 0, fmt.Errorf("端口必须为 1–65535 的数字")
		}
	}
	port, err := strconv.Atoi(text)
	if err != nil || !validPort(port) {
		return "", 0, fmt.Errorf("端口必须为 1–65535")
	}
	return ip.To4().String(), port, nil
}

func wildcardHint(allowed bool) string {
	if allowed {
		return "，或显式使用 0.0.0.0 接收本机 MC 发现连接"
	}
	return ""
}

func normalizeConfig(cfg Config) (Config, error) {
	if cfg.Protocol != "" {
		if cfg.Protocol != "tcp" && cfg.Protocol != "udp" {
			return cfg, fmt.Errorf("手动隧道协议必须为 tcp 或 udp")
		}
		if !validPort(cfg.TargetPort) {
			return cfg, fmt.Errorf("手动隧道目标端口必须为 1–65535")
		}
		if cfg.Discovery || cfg.AutoTarget {
			return cfg, fmt.Errorf("手动隧道不能启用 Minecraft 发现；请使用单独的默认服务")
		}
		if cfg.Role == "host" {
			if cfg.Target != "" {
				_, port, err := ParseLocalAddress(cfg.Target, false)
				if err != nil || port != cfg.TargetPort {
					return cfg, fmt.Errorf("房主目标地址必须是与目标端口一致的本机回环地址")
				}
			}
			cfg.TCPPort = cfg.TargetPort
			if cfg.Protocol == "udp" {
				cfg.UDPPort = cfg.TargetPort
			} else {
				cfg.UDPPort = 0
			}
		}
	} else if cfg.TargetPort != 0 {
		return cfg, fmt.Errorf("指定目标端口时必须指定手动隧道协议")
	}
	if cfg.AutoTarget && (cfg.Role != "host" || !cfg.Discovery || cfg.Target != "") {
		return cfg, fmt.Errorf("自动选择游戏目标仅适用于开启 Minecraft 发现且未指定目标的房主")
	}
	if cfg.Target != "" {
		ip, port, err := ParseLocalAddress(cfg.Target, false)
		if err != nil {
			return cfg, fmt.Errorf("房主游戏目标无效：%w", err)
		}
		cfg.Target, cfg.TCPPort = net.JoinHostPort(ip, strconv.Itoa(port)), port
	} else {
		cfg.Target = net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.TCPPort))
	}
	if cfg.Listen != "" {
		ip, port, err := ParseLocalAddress(cfg.Listen, true)
		if err != nil {
			return cfg, fmt.Errorf("访客监听地址无效：%w", err)
		}
		cfg.Listen, cfg.ListenPort = net.JoinHostPort(ip, strconv.Itoa(port)), port
	} else {
		ip := "127.0.0.1"
		if cfg.Discovery {
			ip = "0.0.0.0"
		}
		cfg.Listen = net.JoinHostPort(ip, strconv.Itoa(cfg.ListenPort))
	}
	return cfg, nil
}
