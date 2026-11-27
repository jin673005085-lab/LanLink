package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/wailsapp/wails/v2/pkg/runtime"
	"lanlink/core/service/vlan"
	"lanlink/core/statehub"
	"lanlink/core/transport"
)

type Bridge struct {
	hub        *statehub.StateHub
	proxyFile  string
	mode       string
	mu         sync.Mutex
	appContext context.Context
}

func newBridge(real bool) *Bridge {
	mode := "mock"
	if real {
		mode = "real"
	}
	address := os.Getenv("LANLINK_SIGNAL_URL")
	if address == "" {
		address = transport.DefaultSignalURL
	}
	return &Bridge{mode: mode, hub: statehub.New(address)}
}

func (b *Bridge) startup(ctx context.Context) {
	b.mu.Lock()
	b.appContext = ctx
	b.mu.Unlock()
	if b.mode == "real" {
		if err := b.restoreProxyPort(); err != nil {
			log.Print(err)
		}
		if err := b.restoreNetwork(); err != nil {
			log.Print(err)
		}
		if err := b.restoreVLANNoiseFilter(); err != nil {
			log.Print(err)
		}
		go b.hub.Run(ctx, func(s statehub.Snapshot) { runtime.EventsEmit(ctx, "state:update", s) })
	}
}

func (b *Bridge) shutdown(context.Context)       { b.hub.Close() }
func (b *Bridge) GetMode() string                { return b.mode }
func (b *Bridge) GetState() statehub.Snapshot    { return b.hub.Sample() }
func (b *Bridge) GetSettings() statehub.Settings { return b.hub.Settings() }
func (b *Bridge) GetRecords() statehub.Records   { return b.hub.Records() }
func (b *Bridge) GetCapabilities() map[string]any {
	return map[string]any{
		"addTunnel": true, "toggleTunnel": true, "removeTunnel": true, "diagnose": true,
		"directOnly": true, "disableTurn": false, "customStun": false, "discoveryWhileConnected": false,
		"details": "发现和网络设置可在离开房间后修改。手动隧道需要双方配置相同的协议和目标端口。",
	}
}

func (b *Bridge) requireReal() error {
	if b.mode != "real" {
		return fmt.Errorf("当前为演示模式，请正常启动 LanLink")
	}
	return nil
}

func (b *Bridge) CreateRoom() error {
	if err := b.requireReal(); err != nil {
		return err
	}
	return b.hub.CreateRoom()
}
func (b *Bridge) JoinRoom(code string) error {
	if err := b.requireReal(); err != nil {
		return err
	}
	return b.hub.JoinRoom(code)
}
func (b *Bridge) Leave() error {
	if err := b.requireReal(); err != nil {
		return err
	}
	return b.hub.Leave()
}
func (b *Bridge) SetPolicy(policy string) error {
	if err := b.requireReal(); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.hub.SetPolicy(policy); err != nil {
		return err
	}
	return b.saveNetwork()
}
func (b *Bridge) AddTunnel(input string) error {
	if err := b.requireReal(); err != nil {
		return err
	}
	var cfg statehub.TunnelConfig
	if err := decode(input, &cfg); err != nil {
		return err
	}
	return b.hub.AddTunnel(cfg)
}
func (b *Bridge) RemoveTunnel(id string) error {
	if err := b.requireReal(); err != nil {
		return err
	}
	return b.hub.RemoveTunnel(id)
}
func (b *Bridge) Diagnose() (statehub.Diagnosis, error) {
	if err := b.requireReal(); err != nil {
		return statehub.Diagnosis{}, err
	}
	return b.hub.Diagnose(), nil
}

func (b *Bridge) DiagnoseVLAN() (vlan.Diagnosis, error) {
	if err := b.requireReal(); err != nil {
		return vlan.Diagnosis{}, err
	}
	return b.hub.DiagnoseVLAN(), nil
}

func (b *Bridge) Action(name, input string) error {
	if err := b.requireReal(); err != nil {
		return err
	}
	switch name {
	case "settings":
		var v struct {
			SignalDomain    *string   `json:"signalDomain"`
			IPv4Only        *bool     `json:"ipv4Only"`
			ICEPort         *int      `json:"icePort"`
			TCPPublicIPv4   *string   `json:"tcpPublicIpv4"`
			ProxyPort       *int      `json:"proxyPort"`
			STUN            *[]string `json:"stun"`
			Strategy        *string   `json:"strategy"`
			TURN            *bool     `json:"turn"`
			VLAN            *bool     `json:"vlan"`
			VLANNoiseFilter *bool     `json:"vlanNoiseFilter"`
		}
		if err := decode(input, &v); err != nil {
			return err
		}
		if v.SignalDomain == nil || v.STUN == nil || v.Strategy == nil || v.TURN == nil {
			return fmt.Errorf("设置缺少必填字段")
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		current := b.hub.Settings()
		port := current.ProxyPort
		vlanEnabled := current.VLAN
		if v.VLAN != nil {
			vlanEnabled = *v.VLAN
		}
		if v.ProxyPort != nil {
			port = *v.ProxyPort
		}
		filter := current.VLANNoiseFilter
		if v.VLANNoiseFilter != nil {
			filter = *v.VLANNoiseFilter
		}
		only4, icePort := current.IPv4Only, current.ICEPort
		if v.IPv4Only != nil {
			only4 = *v.IPv4Only
		}
		if v.ICEPort != nil {
			icePort = *v.ICEPort
		}
		tcpPublic := current.TCPPublicIPv4
		if v.TCPPublicIPv4 != nil {
			tcpPublic = *v.TCPPublicIPv4
		}
		if err := b.hub.SetSettings(statehub.Settings{TCPPublicIPv4: tcpPublic, IPv4Only: only4, ICEPort: icePort, SignalDomain: *v.SignalDomain, ProxyPort: port, STUN: *v.STUN, Strategy: *v.Strategy, TURN: *v.TURN, VLAN: vlanEnabled, VLANNoiseFilter: filter}); err != nil {
			return err
		}
		if v.ProxyPort != nil && b.proxyFile != "" {
			if err := saveProxyPort(b.proxyFile, port); err != nil {
				return err
			}
		}
		if v.VLANNoiseFilter != nil {
			if err := b.saveVLANNoiseFilter(filter); err != nil {
				return err
			}
		}
		return b.saveNetwork()
	case "vlanNoiseFilter", "discovery":
		var v struct {
			Enabled *bool `json:"enabled"`
		}
		if err := decode(input, &v); err != nil {
			return err
		}
		if v.Enabled == nil {
			return fmt.Errorf("缺少 enabled")
		}
		if name == "discovery" {
			return b.hub.SetDiscovery(*v.Enabled)
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		b.hub.SetVLANNoiseFilter(*v.Enabled)
		return b.saveVLANNoiseFilter(*v.Enabled)
	case "toggleTunnel":
		var v struct {
			ID      string `json:"id"`
			Enabled *bool  `json:"enabled"`
		}
		if err := decode(input, &v); err != nil {
			return err
		}
		if v.ID == "" || v.Enabled == nil {
			return fmt.Errorf("请输入隧道编号和开关状态")
		}
		return b.hub.ToggleTunnel(v.ID, *v.Enabled)
	default:
		return fmt.Errorf("未知操作：%s", name)
	}
}
func (b *Bridge) ExportFile(name, content string) error {
	if filepath.Base(name) != name || !strings.HasSuffix(name, ".json") || len(content) > 16<<20 || !json.Valid([]byte(content)) {
		return fmt.Errorf("导出文件名或内容无效")
	}
	b.mu.Lock()
	ctx := b.appContext
	b.mu.Unlock()
	if ctx == nil {
		return fmt.Errorf("应用窗口尚未就绪")
	}
	path, err := runtime.SaveFileDialog(ctx, runtime.SaveDialogOptions{
		Title: "导出 LanLink 记录", DefaultFilename: name,
		Filters: []runtime.FileFilter{{DisplayName: "JSON 文件", Pattern: "*.json"}},
	})
	if err != nil {
		return fmt.Errorf("无法打开保存对话框：%w", err)
	}
	if path == "" {
		return nil
	}
	if err := os.WriteFile(path, []byte(transport.RedactPublicIPs(content)), 0600); err != nil {
		return fmt.Errorf("无法保存记录：%w", err)
	}
	return nil
}

func decode(input string, dst any) error {
	decoder := json.NewDecoder(strings.NewReader(input))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return fmt.Errorf("输入 JSON 无效：%w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("输入 JSON 必须只包含一个对象")
	}
	return nil
}
