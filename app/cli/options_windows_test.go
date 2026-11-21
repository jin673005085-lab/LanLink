//go:build windows

package main

import (
	"errors"
	"flag"
	"reflect"
	"strings"
	"testing"

	"lanlink/core/service/portforward"
)

func TestParseOptions(t *testing.T) {
	const base = "https://lanlink.example.com"
	tests := []struct {
		name string
		args []string
		want options
	}{
		{"target address", []string{"host", "--target", "127.0.0.2:25566", "--udp"}, options{SignalURL: base, Service: portforward.Config{Role: "host", Target: "127.0.0.2:25566", TCPPort: 25566, UDPPort: 25566, Discovery: true}}},
		{"listen address", []string{"join", "123456", "--listen", "127.0.0.1:25566", "--udp"}, options{SignalURL: base, Room: "123456", Service: portforward.Config{Role: "guest", Listen: "127.0.0.1:25566", ListenPort: 25566, UDPPort: 1, Discovery: true}}},
		{"wildcard discovery", []string{"join", "123456", "--listen", "0.0.0.0:25565"}, options{SignalURL: base, Room: "123456", Service: portforward.Config{Role: "guest", Listen: "0.0.0.0:25565", ListenPort: 25565, Discovery: true}}},
		{"udp disabled", []string{"host", "--target=127.0.0.1:25565", "--udp=false"}, options{SignalURL: base, Service: portforward.Config{Role: "host", Target: "127.0.0.1:25565", TCPPort: 25565, Discovery: true}}},
		{"udp disabled legacy", []string{"host", "--udp", "0"}, options{SignalURL: base, Service: portforward.Config{Role: "host", TCPPort: 25565, Discovery: true, AutoTarget: true}}},
		{"host defaults to discovering TCP target", []string{"host"}, options{SignalURL: base, Service: portforward.Config{Role: "host", TCPPort: 25565, Discovery: true, AutoTarget: true}}},
		{"host auto target keeps fixed UDP port", []string{"host", "--udp"}, options{SignalURL: base, Service: portforward.Config{Role: "host", TCPPort: 25565, UDPPort: 25565, Discovery: true, AutoTarget: true}}},
		{"no MC uses fixed default", []string{"host", "--mc=false"}, options{SignalURL: base, Service: portforward.Config{Role: "host", TCPPort: 25565}}},
		{"room before flags", []string{"join", "001234", "--signal", "http://127.0.0.1:8787", "--force-relay", "--listen", "12345", "--mc=false"}, options{SignalURL: "http://127.0.0.1:8787", Room: "001234", RelayOnly: true, Service: portforward.Config{Role: "guest", ListenPort: 12345}}},
		{"room after flags", []string{"join", "--force-relay", "--udp", "--interface", "WLAN", "123456"}, options{SignalURL: base, Room: "123456", RelayOnly: true, Service: portforward.Config{Role: "guest", ListenPort: 25565, UDPPort: 1, Discovery: true, Interface: "WLAN"}}},
		{"flags around room", []string{"join", "-listen", "19132", "123456", "-udp", "-mc=false"}, options{SignalURL: base, Room: "123456", Service: portforward.Config{Role: "guest", ListenPort: 19132, UDPPort: 1}}},
		{"legacy", []string{"join", "-room", "123456", "-relay-only"}, options{SignalURL: base, Room: "123456", RelayOnly: true, Service: portforward.Config{Role: "guest", ListenPort: 25565, Discovery: true}}},
		{"end of flags", []string{"join", "--", "123456"}, options{SignalURL: base, Room: "123456", Service: portforward.Config{Role: "guest", ListenPort: 25565, Discovery: true}}},
		{"literal flag marker as value", []string{"join", "--interface", "--", "123456", "--force-relay"}, options{SignalURL: base, Room: "123456", RelayOnly: true, Service: portforward.Config{Role: "guest", ListenPort: 25565, Discovery: true, Interface: "--"}}},
		{"host custom ports", []string{"host", "--tcp", "51234", "--udp", "19132", "--force-relay"}, options{SignalURL: base, RelayOnly: true, Service: portforward.Config{Role: "host", TCPPort: 51234, UDPPort: 19132, Discovery: true}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseOptions(tt.args, base)
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %#v, %v; want %#v", got, err, tt.want)
			}
		})
	}
}

func TestParseOptionsRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		args []string
		text string
	}{
		{[]string{"host", "--target", "192.168.1.2:25565"}, "回环地址"},
		{[]string{"host", "--target", "localhost:25565"}, "回环地址"},
		{[]string{"host", "--target", "127.0.0.1:0"}, "端口"},
		{[]string{"host", "--target="}, "不能为空"},
		{[]string{"host", "--target", "127.0.0.1:25565", "--tcp", "25565"}, "不能同时"},
		{[]string{"join", "123456", "--listen", "192.168.1.2:25565"}, "回环地址"},
		{[]string{"join", "123456", "--listen", "[::1]:25565"}, "IPv4"},
		{[]string{"join", "123456", "--udp=19132"}, "模式开关"},
		{[]string{"serve"}, "未知命令"},
		{[]string{"host", "123456"}, "额外的位置参数"},
		{[]string{"join", "123456", "654321"}, "额外的位置参数"},
		{[]string{"join", "123456", "--room", "123456"}, "房间码重复"},
		{[]string{"join", "-room", "123456", "654321"}, "房间码重复"},
		{[]string{"join", "12345"}, "六位数字房间码"},
		{[]string{"join", "１２３４５６"}, "六位数字房间码"},
		{[]string{"join", "12345a"}, "六位数字房间码"},
		{[]string{"join"}, "六位数字房间码"},
		{[]string{"join", "123456", "--unknown"}, "参数无效"},
		{[]string{"join", "123456", "--signal"}, "参数无效"},
		{[]string{"join", "--", "123456", "--force-relay"}, "额外的位置参数"},
		{[]string{"join", "123456", "--listen", "0"}, "监听端口"},
		{[]string{"host", "--tcp", "65536"}, "游戏端口"},
		{[]string{"host", "--udp", "-1"}, "游戏端口"},
		{[]string{"host", "--force-relay", "--relay-only=false"}, "值冲突"},
		{[]string{"host", "--signal="}, "缺少 --signal"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			_, err := parseOptions(tt.args, "https://lanlink.example.com")
			if err == nil || !strings.Contains(err.Error(), tt.text) {
				t.Fatalf("got %v; want error containing %q", err, tt.text)
			}
		})
	}
	for _, args := range [][]string{nil, {"help"}, {"host", "--help"}, {"join", "123456", "-h"}} {
		if _, err := parseOptions(args, ""); !errors.Is(err, flag.ErrHelp) {
			t.Fatalf("%v: expected help, got %v", args, err)
		}
	}
}
